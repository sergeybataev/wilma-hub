package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sergeybataev/wilma-hub/internal/config"
	"github.com/sergeybataev/wilma-hub/internal/documents"
	"github.com/sergeybataev/wilma-hub/internal/intelligence"
	"github.com/sergeybataev/wilma-hub/internal/notifier"
	"github.com/sergeybataev/wilma-hub/internal/scheduler"
	"github.com/sergeybataev/wilma-hub/internal/store"
	"github.com/sergeybataev/wilma-hub/internal/telemetry"
	"github.com/sergeybataev/wilma-hub/internal/wilma"
)

// SyncOptions controls a manual or scheduled sync/backfill run.
type SyncOptions struct {
	AccountID       string
	StudentID       string
	Profile         wilma.SyncProfile
	Entities        []wilma.EntityKind
	FromDate        string
	ToDate          string
	RunIntelligence bool
}

// SyncReport summarizes the outcome of a Sync call.
type SyncReport struct {
	AccountsSynced    int
	StudentsSynced    int
	NewMessages       int
	NewBulletins      int
	NewExams          int
	NewGrades         int
	NewLessonNotes    int
	NewHomework       int
	DocumentsExported int
	UrgentAlertsSent  int
	Warnings          []string
}

// DigestOptions controls a Daily Digest delivery run.
type DigestOptions struct {
	Date      string
	StudentID string
	TargetID  string
	DryRun    bool
	Force     bool
}

// DigestPreview holds rendered digest output for dry runs and diagnostics.
type DigestPreview struct {
	TargetID     string
	Language     string
	RenderedText string
}

// DigestResult reports delivery counts and previews.
type DigestResult struct {
	TargetsDelivered int
	ItemsIncluded    int
	Previews         []DigestPreview
}

// MonthlyReportOptions controls a Monthly Report generation & delivery run.
type MonthlyReportOptions struct {
	Year      int
	Month     time.Month
	StudentID string
	Language  string
	DryRun    bool
	Force     bool
}

// MonthlyReportResult summarizes generated and delivered Monthly Reports.
type MonthlyReportResult struct {
	ReportsGenerated int
	TargetsDelivered int
	Reports          []store.MonthlyReport
}

// Orchestrator coordinates all six deep modules, live config reloads, and scheduled jobs.
type Orchestrator struct {
	store            store.Store
	reader           wilma.WilmaReader
	writer           wilma.WilmaWriter // optional; used only when mark_read_on_ack=true
	llm              intelligence.LLMClient
	notifiers        map[string]notifier.Notifier
	telemetry        *telemetry.Recorder
	studentOverrides map[string]store.StudentMetadata
	logger           *slog.Logger
	version          string

	mu            sync.RWMutex
	cfg           config.RuntimeConfig
	cfgVersion    int64
	docSink       documents.DocumentSink
	nextSync      time.Time
	nextDigest    time.Time
	nextMonthly   time.Time
	interactiveCancel context.CancelFunc
	schedCancel       context.CancelFunc
}

// New constructs an Orchestrator with all dependencies injected via seams.
func New(
	st store.Store,
	reader wilma.WilmaReader,
	writer wilma.WilmaWriter,
	llm intelligence.LLMClient,
	notifiers []notifier.Notifier,
	tel *telemetry.Recorder,
	overrides map[string]store.StudentMetadata,
	version string,
	logger *slog.Logger,
) *Orchestrator {
	if logger == nil {
		logger = slog.Default()
	}
	nm := make(map[string]notifier.Notifier, len(notifiers))
	for _, n := range notifiers {
		if n != nil {
			nm[n.Kind()] = n
		}
	}
	return &Orchestrator{
		store:            st,
		reader:           reader,
		writer:           writer,
		llm:              llm,
		notifiers:        nm,
		telemetry:        tel,
		studentOverrides: overrides,
		logger:           logger,
		version:          version,
		cfg:              config.DefaultRuntimeConfig(),
		docSink:          documents.NoopSink{},
	}
}

// Start loads live configuration, begins watching for DB config changes, and runs the scheduler.
func (o *Orchestrator) Start(ctx context.Context) error {
	if err := o.ReloadConfig(ctx, "startup"); err != nil {
		return err
	}
	watchCh, stopWatch, err := o.store.WatchConfig(ctx)
	if err != nil {
		o.logger.Warn("WatchConfig unavailable; live reload via ConfigService RPC still works", "err", err)
	} else {
		go func() {
			defer stopWatch()
			for {
				select {
				case <-ctx.Done():
					return
				case <-watchCh:
					// Debounce rapid multi-table updates.
					select {
					case <-ctx.Done():
						return
					case <-time.After(250 * time.Millisecond):
					}
					if err := o.ReloadConfig(ctx, "watch"); err != nil {
						o.logger.Error("live config reload failed", "err", err)
					}
				}
			}
		}()
	}
	return nil
}

// ReloadConfig refreshes RuntimeConfig from Store and atomically restarts scheduler & interactive pollers.
func (o *Orchestrator) ReloadConfig(ctx context.Context, source string) error {
	cfg, ver, err := o.store.LoadConfig(ctx)
	if err != nil {
		return fmt.Errorf("load runtime config: %w", err)
	}
	targets, err := o.store.ListDeliveryTargets(ctx)
	if err != nil {
		return fmt.Errorf("load delivery targets: %w", err)
	}

	sink := documents.NewFilesystemSink(cfg.DocumentsDir, cfg.DocumentsPathTemplate)

	o.mu.Lock()
	o.cfg = cfg
	o.cfgVersion = ver
	o.docSink = sink
	if o.schedCancel != nil {
		o.schedCancel()
	}
	schedCtx, schedCancel := context.WithCancel(ctx)
	o.schedCancel = schedCancel

	if o.interactiveCancel != nil {
		o.interactiveCancel()
	}
	intCtx, intCancel := context.WithCancel(ctx)
	o.interactiveCancel = intCancel
	o.mu.Unlock()

	if o.telemetry != nil {
		o.telemetry.RecordConfigReload(ctx, source)
		o.refreshGauges(ctx)
	}

	for _, n := range o.notifiers {
		_ = n.StartInteractive(intCtx, targets, o)
	}
	go o.runScheduler(schedCtx, cfg)

	o.logger.Info("runtime config loaded", "source", source, "version", ver, "languages", cfg.Languages, "timezone", cfg.Timezone, "decision_model", cfg.DecisionModel, "flash_model", cfg.FlashModel, "thinking_model", cfg.ThinkingModel)
	return nil
}

// RuntimeConfig returns a snapshot of the active RuntimeConfig and version.
func (o *Orchestrator) RuntimeConfig() (config.RuntimeConfig, int64) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.cfg, o.cfgVersion
}

// ScheduleSnapshot returns the next scheduled fire times for status reporting.
func (o *Orchestrator) ScheduleSnapshot() (nextSync, nextDigest, nextMonthly time.Time) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.nextSync, o.nextDigest, o.nextMonthly
}

// Version returns the service build version string.
func (o *Orchestrator) Version() string { return o.version }

func (o *Orchestrator) runScheduler(ctx context.Context, cfg config.RuntimeConfig) {
	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		loc = time.UTC
	}
	var syncRules, digestRules []scheduler.Rule
	for _, expr := range cfg.SyncCrons {
		if r, err := scheduler.ParseCron(expr, loc); err == nil {
			syncRules = append(syncRules, r)
		} else {
			o.logger.Warn("ignoring invalid sync cron", "expr", expr, "err", err)
		}
	}
	for _, expr := range cfg.DailyDigestCrons {
		if r, err := scheduler.ParseCron(expr, loc); err == nil {
			digestRules = append(digestRules, r)
		} else {
			o.logger.Warn("ignoring invalid daily digest cron", "expr", expr, "err", err)
		}
	}
	var monthlyRule scheduler.Rule
	if strings.TrimSpace(cfg.MonthlyReportRule) != "" {
		if r, err := scheduler.ParseMonthlyRule(cfg.MonthlyReportRule, loc); err == nil {
			monthlyRule = r
		} else {
			o.logger.Warn("ignoring invalid monthly_report_rule", "rule", cfg.MonthlyReportRule, "err", err)
		}
	}

	nextEarliest := func(rules []scheduler.Rule, after time.Time) time.Time {
		var best time.Time
		for _, r := range rules {
			n := r.Next(after)
			if !n.IsZero() && (best.IsZero() || n.Before(best)) {
				best = n
			}
		}
		return best
	}

	now := time.Now().In(loc)
	nSync := nextEarliest(syncRules, now)
	nDig := nextEarliest(digestRules, now)
	var nMon time.Time
	if monthlyRule != nil {
		nMon = monthlyRule.Next(now)
	}
	o.mu.Lock()
	o.nextSync, o.nextDigest, o.nextMonthly = nSync, nDig, nMon
	o.mu.Unlock()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case t := <-ticker.C:
			cur := t.In(loc)
			if !nSync.IsZero() && !cur.Before(nSync) {
				nSync = nextEarliest(syncRules, cur)
				o.mu.Lock()
				o.nextSync = nSync
				o.mu.Unlock()
				go func() {
					if _, err := o.Sync(ctx, SyncOptions{Profile: wilma.SyncProfileIncremental, RunIntelligence: true}); err != nil {
						o.logger.Error("scheduled sync failed", "err", err)
					}
				}()
			}
			if !nDig.IsZero() && !cur.Before(nDig) {
				nDig = nextEarliest(digestRules, cur)
				o.mu.Lock()
				o.nextDigest = nDig
				o.mu.Unlock()
				go func() {
					if _, err := o.SendDailyDigests(ctx, DigestOptions{Date: cur.Format("2006-01-02")}); err != nil {
						o.logger.Error("scheduled daily digest failed", "err", err)
					}
				}()
			}
			if monthlyRule != nil && !nMon.IsZero() && !cur.Before(nMon) {
				nMon = monthlyRule.Next(cur)
				o.mu.Lock()
				o.nextMonthly = nMon
				o.mu.Unlock()
				prev := cur.AddDate(0, -1, 0)
				go func(y int, mo time.Month) {
					if _, err := o.GenerateMonthlyReports(ctx, MonthlyReportOptions{Year: y, Month: mo}); err != nil {
						o.logger.Error("scheduled monthly report failed", "err", err)
					}
				}(prev.Year(), prev.Month())
			}
		}
	}
}

// Sync runs ingestion for one or all Wilma Accounts, exports PDFs, and optionally runs intelligence + urgent alerts.
func (o *Orchestrator) Sync(ctx context.Context, opts SyncOptions) (*SyncReport, error) {
	cfg, _ := o.RuntimeConfig()
	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		loc = time.UTC
	}
	todayStr := time.Now().In(loc).Format("2006-01-02")

	accounts, err := o.store.ListAccounts(ctx)
	if err != nil {
		return nil, err
	}
	profile := opts.Profile
	if profile == "" {
		profile = wilma.SyncProfileIncremental
	}

	var fromPtr, toPtr *time.Time
	if opts.FromDate != "" {
		if t, err := time.ParseInLocation("2006-01-02", opts.FromDate, loc); err == nil {
			fromPtr = &t
		}
	}
	if opts.ToDate != "" {
		if t, err := time.ParseInLocation("2006-01-02", opts.ToDate, loc); err == nil {
			toPtr = &t
		}
	}

	report := &SyncReport{}
	var schedChanges []store.ScheduleChangeEvent

	for _, acct := range accounts {
		if !acct.Enabled {
			continue
		}
		if opts.AccountID != "" && acct.ID != opts.AccountID {
			continue
		}
		started := time.Now().UTC()
		creds, err := resolveAccountCreds(acct)
		if err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("account %s credentials: %v", acct.ID, err))
			if o.telemetry != nil {
				o.telemetry.RecordSync(ctx, acct.ID, "error", time.Since(started))
			}
			continue
		}

		discovered, err := o.reader.DiscoverStudents(ctx, creds)
		if err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("account %s discover: %v", acct.ID, err))
			if o.telemetry != nil {
				o.telemetry.RecordSync(ctx, acct.ID, "error", time.Since(started))
			}
			continue
		}
		students, err := o.store.UpsertStudents(ctx, acct.ID, discovered, o.studentOverrides)
		if err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("account %s upsert students: %v", acct.ID, err))
			continue
		}
		report.AccountsSynced++

		for _, st := range students {
			if opts.StudentID != "" && st.ID != opts.StudentID && st.StudentNumber != opts.StudentID {
				continue
			}
			fetchRes, err := o.reader.Fetch(ctx, creds, st.StudentNumber, wilma.FetchRequest{
				Profile:  profile,
				Entities: opts.Entities,
				From:     fromPtr,
				To:       toPtr,
			})
			if err != nil {
				report.Warnings = append(report.Warnings, fmt.Sprintf("student %s fetch: %v", st.DisplayName(), err))
				continue
			}
			report.Warnings = append(report.Warnings, fetchRes.Warnings...)
			if profile == wilma.SyncProfileBackfill {
				fetchRes.IsBackfill = true
			}
			diff, err := o.store.UpsertFetchResult(ctx, st.ID, todayStr, fetchRes)
			if err != nil {
				report.Warnings = append(report.Warnings, fmt.Sprintf("student %s persist: %v", st.DisplayName(), err))
				continue
			}
			report.StudentsSynced++
			report.NewMessages += diff.NewMessages
			report.NewBulletins += diff.NewBulletins
			report.NewExams += diff.NewExams
			report.NewGrades += diff.NewGrades
			report.NewLessonNotes += diff.NewLessonNotes
			report.NewHomework += diff.NewHomework
			schedChanges = append(schedChanges, diff.SameDayScheduleChange...)

			// Export new Document Artifacts atomically if enabled.
			if cfg.DocumentsDir != "" && len(fetchRes.Documents) > 0 {
				exported := o.exportDocuments(ctx, cfg, creds, st, todayStr, fetchRes.Documents)
				report.DocumentsExported += exported
			}
		}

		sumBytes, _ := json.Marshal(report)
		_ = o.store.RecordSyncRun(ctx, store.SyncRun{
			AccountID:   acct.ID,
			Profile:     string(profile),
			Status:      "ok",
			SummaryJSON: string(sumBytes),
			StartedAt:   started,
			FinishedAt:  time.Now().UTC(),
		})
		if o.telemetry != nil {
			o.telemetry.RecordSync(ctx, acct.ID, "ok", time.Since(started))
		}
	}

	if opts.RunIntelligence {
		_, _, err := o.RunIntelligence(ctx, 50)
		if err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("intelligence: %v", err))
		}
		if profile != wilma.SyncProfileBackfill {
			sent, err := o.DispatchUrgentAlerts(ctx, schedChanges)
			if err != nil {
				report.Warnings = append(report.Warnings, fmt.Sprintf("urgent alerts: %v", err))
			}
			report.UrgentAlertsSent = sent
		}
	}

	o.refreshGauges(ctx)
	return report, nil
}

func (o *Orchestrator) exportDocuments(ctx context.Context, cfg config.RuntimeConfig, creds wilma.AccountCredentials, st store.Student, date string, refs []wilma.DocumentRef) int {
	o.mu.RLock()
	sink := o.docSink
	o.mu.RUnlock()
	exported := 0
	for _, ref := range refs {
		if ref.SourceType == "bulletin_attachment" && !cfg.ExportBulletinPDFs {
			continue
		}
		if ref.SourceType == "printout" && !cfg.ExportPrintouts {
			continue
		}
		dl, err := o.reader.DownloadDocument(ctx, creds, st.StudentNumber, ref)
		if err != nil || dl == nil || len(dl.Data) == 0 {
			continue
		}
		sha := documents.SHA256Hex(dl.Data)
		exists, err := o.store.HasDocumentArtifact(ctx, st.ID, ref.SourceType, ref.SourceID, sha)
		if err != nil || exists {
			continue
		}
		outPath, err := sink.Write(ctx, documents.DocumentMeta{
			StudentSlug: st.DisplayName(),
			Date:        date,
			Kind:        ref.SourceType,
			Title:       ref.Title,
			FileName:    dl.FileName,
		}, dl.Data)
		if err != nil {
			o.logger.Warn("document write failed", "student", st.DisplayName(), "source_id", ref.SourceID, "err", err)
			if o.telemetry != nil {
				o.telemetry.RecordDocument(ctx, st.DisplayName(), ref.SourceType, "error")
			}
			continue
		}
		if outPath != "" {
			_ = o.store.RecordDocumentArtifact(ctx, store.DocumentArtifact{
				StudentID:    st.ID,
				SourceType:   ref.SourceType,
				SourceID:     ref.SourceID,
				Title:        ref.Title,
				FileName:     dl.FileName,
				ContentType:  dl.ContentType,
				SHA256:       sha,
				ExportedPath: outPath,
				ExportedAt:   time.Now().UTC(),
			})
			exported++
			if o.telemetry != nil {
				o.telemetry.RecordDocument(ctx, st.DisplayName(), ref.SourceType, "ok")
			}
		}
	}
	return exported
}

// RunIntelligence runs recurring label cache translation, Stage 1 screening, and Stage 2 multi-language analysis.
func (o *Orchestrator) RunIntelligence(ctx context.Context, limit int) (screened, analyzed int, err error) {
	if o.llm == nil {
		return 0, 0, nil
	}
	cfg, _ := o.RuntimeConfig()

	// 1. Translate uncached recurring subject/lesson-note labels in batch first so schedules/exams/Grafana get localized immediately.
	// Always include "en" for English dashboards/APIs alongside configured household languages.
	labelLangs := append([]string(nil), cfg.Languages...)
	hasEN := false
	for _, l := range labelLangs {
		if strings.EqualFold(l, "en") {
			hasEN = true
			break
		}
	}
	if !hasEN {
		labelLangs = append(labelLangs, "en")
	}
	missingLabels, err := o.store.ListUntranslatedLabels(ctx, labelLangs)
	if err == nil && len(missingLabels) > 0 {
		t0 := time.Now()
		entries, usage, lErr := o.llm.TranslateLabels(ctx, cfg, missingLabels)
		if o.telemetry != nil {
			status := "ok"
			if lErr != nil {
				status = "error"
			}
			o.telemetry.RecordLLM(ctx, "translation", cfg.EffectiveTranslationModel(), status, time.Since(t0), usage.PromptTokens, usage.CompletionTokens)
		}
		if lErr != nil {
			o.logger.Warn("translate labels failed", "count", len(missingLabels), "err", lErr)
		}
		if len(entries) > 0 {
			if err := o.store.UpsertCachedTranslations(ctx, entries); err != nil {
				o.logger.Warn("save cached label translations failed", "count", len(entries), "err", err)
			}
		}
	}

	const maxWorkers = 4
	var writeMu sync.Mutex

	// 2. Stage 1 Decision screening (bounded parallel LLM calls, serialized DB writes).
	pendingScreen, err := o.store.ListPendingScreen(ctx, limit)
	if err != nil {
		return 0, 0, err
	}
	if len(pendingScreen) > 0 {
		sem := make(chan struct{}, maxWorkers)
		var wg sync.WaitGroup
		for _, cand := range pendingScreen {
			if ctx.Err() != nil {
				break
			}
			wg.Add(1)
			sem <- struct{}{}
			go func(cand store.TriageCandidate) {
				defer wg.Done()
				defer func() { <-sem }()
				t0 := time.Now()
				res, sErr := o.llm.Screen(ctx, cfg, cand)
				if o.telemetry != nil {
					status := "ok"
					var pt, ct int64
					model := cfg.DecisionModel
					if sErr != nil {
						status = "error"
					} else if res != nil {
						pt, ct, model = res.Usage.PromptTokens, res.Usage.CompletionTokens, res.ModelUsed
					}
					o.telemetry.RecordLLM(ctx, "decision", model, status, time.Since(t0), pt, ct)
				}
				if sErr != nil {
					o.logger.Warn("stage 1 screen failed", "kind", cand.ItemKind, "id", cand.ItemID, "err", sErr)
					return
				}
				writeMu.Lock()
				saveErr := o.store.SaveScreenResult(ctx, store.ScreenResult{
					ItemKind:    cand.ItemKind,
					ItemID:      cand.ItemID,
					Important:   res.Important,
					Urgency:     res.Urgency,
					Category:    res.Category,
					NeedsReply:  res.NeedsReply,
					NeedsAction: res.NeedsAction,
					Confidence:  res.Confidence,
					Escalate:    res.Escalate,
					RawJSON:     res.RawJSON,
					ScreenedAt:  time.Now().UTC(),
				})
				if saveErr == nil {
					screened++
				}
				writeMu.Unlock()
				if saveErr != nil {
					o.logger.Warn("save screen result failed", "err", saveErr)
				}
			}(cand)
		}
		wg.Wait()
	}

	// 3. Stage 2 Multi-language translation & structured extraction (bounded parallel LLM calls, serialized DB writes).
	pendingAnalyze, err := o.store.ListPendingAnalyze(ctx, cfg.Languages, limit)
	if err != nil {
		return screened, 0, err
	}
	if len(pendingAnalyze) > 0 {
		sem := make(chan struct{}, maxWorkers)
		var wg sync.WaitGroup
		for _, cand := range pendingAnalyze {
			if ctx.Err() != nil {
				break
			}
			wg.Add(1)
			sem <- struct{}{}
			go func(cand store.AnalyzeCandidate) {
				defer wg.Done()
				defer func() { <-sem }()
				t0 := time.Now()
				res, aErr := o.llm.Analyze(ctx, cfg, cand)
				if o.telemetry != nil {
					status := "ok"
					var pt, ct int64
					model := cfg.EffectiveTranslationModel()
					if aErr != nil {
						status = "error"
					} else if res != nil {
						pt, ct, model = res.Usage.PromptTokens, res.Usage.CompletionTokens, res.ModelUsed
					}
					o.telemetry.RecordLLM(ctx, "flash", model, status, time.Since(t0), pt, ct)
				}
				if aErr != nil {
					o.logger.Warn("stage 2 analyze failed", "kind", cand.ItemKind, "id", cand.ItemID, "err", aErr)
					return
				}
				now := time.Now().UTC()
				var translations []store.ItemTranslation
				for lang, tr := range res.Translations {
					translations = append(translations, store.ItemTranslation{
						ItemKind:        cand.ItemKind,
						ItemID:          cand.ItemID,
						Language:        strings.ToLower(lang),
						ContentHash:     cand.ContentHash,
						TranslatedTitle: tr.Title,
						TranslatedBody:  tr.Body,
						Summary:         tr.Summary,
						ActionItems:     tr.ActionItems,
						ModelUsed:       res.ModelUsed,
						AnalyzedAt:      now,
					})
				}
				var overrides []store.ScheduleOverride
				if cand.ItemKind == "message" || cand.ItemKind == "bulletin" {
					for _, ov := range res.ScheduleOverrides {
						if len(ov.Date) != 10 || ov.Confidence < 0.75 {
							continue
						}
						if ov.StartTime == "" && ov.EndTime == "" && !ov.NoSchool && ov.Location == "" {
							continue
						}
						overrides = append(overrides, store.ScheduleOverride{
							StudentID:         cand.StudentID,
							Date:              ov.Date,
							SourceKind:        cand.ItemKind,
							SourceID:          cand.ItemID,
							OverrideStartTime: ov.StartTime,
							OverrideEndTime:   ov.EndTime,
							NoSchool:          ov.NoSchool,
							LocationOverride:  ov.Location,
							Reason:            ov.Reason,
							Confidence:        ov.Confidence,
							Active:            true,
						})
					}
				}
				writeMu.Lock()
				saveErr := o.store.SaveAnalysisResult(ctx, store.AnalysisResult{
					ItemKind:             cand.ItemKind,
					ItemID:               cand.ItemID,
					StudentID:            cand.StudentID,
					Urgency:              res.Urgency,
					Category:             res.Category,
					NeedsReply:           res.NeedsReply,
					NeedsAction:          res.NeedsAction,
					Deadline:             res.Deadline,
					SuggestedReplyFI:     res.SuggestedReplyFI,
					Sentiment:            res.Sentiment,
					IsUnexplainedAbsence: res.IsUnexplainedAbsence,
					ScheduleOverrides:    overrides,
					Translations:         translations,
				})
				if saveErr == nil {
					analyzed++
				}
				writeMu.Unlock()
				if saveErr != nil {
					o.logger.Warn("save analysis failed", "err", saveErr)
				}
			}(cand)
		}
		wg.Wait()
	}
	return screened, analyzed, nil
}

// DispatchUrgentAlerts sends immediate alerts for unexplained absences, same-day schedule changes, or high-urgency messages.
func (o *Orchestrator) DispatchUrgentAlerts(ctx context.Context, schedChanges []store.ScheduleChangeEvent) (int, error) {
	cfg, _ := o.RuntimeConfig()
	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		loc = time.UTC
	}
	targets, err := o.store.ListDeliveryTargets(ctx)
	if err != nil {
		return 0, err
	}
	now := time.Now().In(loc)
	sent := 0

	// Same-day schedule changes
	if cfg.AlertOnSameDaySchedChange {
		for _, ch := range schedChanges {
			st, _ := o.store.GetStudent(ctx, ch.StudentID)
			stuName := ch.StudentID
			if st != nil {
				stuName = st.DisplayName()
			}
			for _, tgt := range targets {
				if !tgt.Enabled || !tgt.ReceiveUrgentAlerts || !tgt.MatchesStudent(ch.StudentID) {
					continue
				}
				n := o.notifiers[tgt.Kind]
				if n == nil {
					continue
				}
				_, err := n.SendUrgentAlert(ctx, tgt, notifier.UrgentAlertMessage{
					ItemKind:    "schedule",
					StudentName: stuName,
					Urgency:     "CRITICAL",
					Title:       "Same-day schedule change (" + ch.Date + ")",
					Summary:     ch.Detail,
					Language:    tgt.Language,
				})
				if err == nil {
					sent++
					if o.telemetry != nil {
						o.telemetry.RecordNotification(ctx, tgt.Kind, "urgent_alert", "ok")
					}
				}
			}
		}
	}

	items, err := o.store.ListPendingUrgentAlerts(ctx, cfg, cfg.Languages)
	if err != nil {
		return sent, err
	}
	for _, it := range items {
		deliveredAny := false
		for _, tgt := range targets {
			if !tgt.Enabled || !tgt.ReceiveUrgentAlerts || !tgt.MatchesStudent(it.StudentID) {
				continue
			}
			if it.Urgency != "CRITICAL" && scheduler.IsInQuietHours(now, tgt.QuietHoursStart, tgt.QuietHoursEnd, loc) {
				continue
			}
			n := o.notifiers[tgt.Kind]
			if n == nil {
				continue
			}
			lang := tgt.Language
			if lang == "" {
				lang = cfg.DefaultLanguage()
			}
			summary := it.SummaryByLang[lang]
			if summary == "" {
				summary = it.Title
			}
			_, err := n.SendUrgentAlert(ctx, tgt, notifier.UrgentAlertMessage{
				ItemKind:         it.ItemKind,
				ItemID:           it.ItemID,
				StudentName:      it.StudentName,
				Urgency:          it.Urgency,
				Title:            it.Title,
				TitleTranslated:  it.TitleByLang[lang],
				Summary:          summary,
				Deadline:         it.Deadline,
				SuggestedReplyFI: it.SuggestedReplyFI,
				Language:         lang,
			})
			if err != nil {
				o.logger.Warn("urgent alert send failed", "target", tgt.ID, "err", err)
				if o.telemetry != nil {
					o.telemetry.RecordNotification(ctx, tgt.Kind, "urgent_alert", "error")
				}
				continue
			}
			deliveredAny = true
			sent++
			if o.telemetry != nil {
				o.telemetry.RecordNotification(ctx, tgt.Kind, "urgent_alert", "ok")
			}
		}
		if deliveredAny {
			_ = o.store.MarkUrgentAlertSent(ctx, it.ItemKind, it.ItemID, time.Now().UTC())
		}
	}
	return sent, nil
}

// SendDailyDigests builds and delivers Daily Digests per enabled Delivery Target in each target's configured language.
func (o *Orchestrator) SendDailyDigests(ctx context.Context, opts DigestOptions) (*DigestResult, error) {
	cfg, _ := o.RuntimeConfig()
	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		loc = time.UTC
	}
	dateStr := opts.Date
	if dateStr == "" {
		dateStr = time.Now().In(loc).Format("2006-01-02")
	}
	baseDate, err := time.ParseInLocation("2006-01-02", dateStr, loc)
	if err != nil {
		baseDate = time.Now().In(loc)
		dateStr = baseDate.Format("2006-01-02")
	}
	nextSchool := nextSchoolDayStr(baseDate)

	students, err := o.store.ListStudents(ctx)
	if err != nil {
		return nil, err
	}
	targets, err := o.store.ListDeliveryTargets(ctx)
	if err != nil {
		return nil, err
	}

	res := &DigestResult{}
	var pendingRuns []store.DigestRun
	for _, tgt := range targets {
		if !tgt.Enabled || !tgt.ReceiveDailyDigest {
			continue
		}
		if opts.TargetID != "" && tgt.ID != opts.TargetID {
			continue
		}
		lang := tgt.Language
		if lang == "" {
			lang = cfg.DefaultLanguage()
		}

		var payloads []store.DigestPayload
		var msgIDs, bulIDs, exIDs, hwIDs, noteIDs []string
		itemCount := 0
		for _, st := range students {
			if !st.Active || !tgt.MatchesStudent(st.ID) {
				continue
			}
			if opts.StudentID != "" && st.ID != opts.StudentID && st.StudentNumber != opts.StudentID {
				continue
			}
			p, err := o.store.BuildDigestPayload(ctx, st.ID, dateStr, nextSchool, lang, opts.Force)
			if err != nil || p == nil {
				continue
			}
			cnt := len(p.Messages) + len(p.Bulletins) + len(p.NewGrades) + len(p.Homework) + len(p.LessonNotes)
			hasNextDay := p.NextDayPlan != nil && p.NextDayPlan.IsSchoolDay
			if cnt == 0 && len(p.UpcomingExams) == 0 && !hasNextDay {
				continue
			}
			payloads = append(payloads, *p)
			itemCount += cnt
			for _, m := range p.Messages {
				msgIDs = append(msgIDs, m.ID)
			}
			for _, b := range p.Bulletins {
				bulIDs = append(bulIDs, b.ID)
			}
			for _, g := range p.NewGrades {
				exIDs = append(exIDs, g.ID)
			}
			for _, h := range p.Homework {
				hwIDs = append(hwIDs, h.ID)
			}
			for _, n := range p.LessonNotes {
				noteIDs = append(noteIDs, n.ID)
			}
		}
		if len(payloads) == 0 {
			continue
		}

		msg := notifier.DailyDigestMessage{
			Date:     dateStr,
			Language: lang,
			Payloads: payloads,
		}
		rendered := notifier.RenderDigestHTML(msg)
		res.Previews = append(res.Previews, DigestPreview{
			TargetID:     tgt.ID,
			Language:     lang,
			RenderedText: rendered,
		})
		res.ItemsIncluded += itemCount

		if opts.DryRun {
			continue
		}
		n := o.notifiers[tgt.Kind]
		if n == nil {
			continue
		}
		ref, err := n.SendDailyDigest(ctx, tgt, msg)
		if err != nil {
			o.logger.Error("send daily digest failed", "target", tgt.ID, "err", err)
			if o.telemetry != nil {
				o.telemetry.RecordNotification(ctx, tgt.Kind, "daily_digest", "error")
			}
			continue
		}
		res.TargetsDelivered++
		if o.telemetry != nil {
			o.telemetry.RecordNotification(ctx, tgt.Kind, "daily_digest", "ok")
		}
		pendingRuns = append(pendingRuns, store.DigestRun{
			ID:          uuid.NewString(),
			TargetID:    tgt.ID,
			DigestDate:  dateStr,
			Language:    lang,
			ItemCount:   itemCount,
			ExternalRef: ref.MessageID,
			SentAt:      time.Now().UTC(),
			MessageIDs:  msgIDs,
			BulletinIDs: bulIDs,
			ExamIDs:     exIDs,
			HomeworkIDs: hwIDs,
			NoteIDs:     noteIDs,
		})
	}
	for _, run := range pendingRuns {
		_ = o.store.MarkDigestSent(ctx, run)
	}
	return res, nil
}

// GenerateMonthlyReports generates Tier 3 Thinking-model longitudinal reports per Student & language, persists them, and delivers them.
func (o *Orchestrator) GenerateMonthlyReports(ctx context.Context, opts MonthlyReportOptions) (*MonthlyReportResult, error) {
	if o.llm == nil {
		return nil, fmt.Errorf("LLMClient not configured")
	}
	cfg, _ := o.RuntimeConfig()
	year, month := opts.Year, opts.Month
	if year == 0 || month == 0 {
		prev := time.Now().UTC().AddDate(0, -1, 0)
		year, month = prev.Year(), prev.Month()
	}
	langs := cfg.Languages
	if opts.Language != "" {
		langs = []string{strings.ToLower(opts.Language)}
	}
	students, err := o.store.ListStudents(ctx)
	if err != nil {
		return nil, err
	}
	targets, err := o.store.ListDeliveryTargets(ctx)
	if err != nil {
		return nil, err
	}

	res := &MonthlyReportResult{}
	for _, st := range students {
		if !st.Active {
			continue
		}
		if opts.StudentID != "" && st.ID != opts.StudentID && st.StudentNumber != opts.StudentID {
			continue
		}
		for _, lang := range langs {
			input, err := o.store.BuildMonthlyInput(ctx, st.ID, year, month, lang)
			if err != nil || input == nil {
				continue
			}
			t0 := time.Now()
			out, err := o.llm.GenerateMonthlyReport(ctx, cfg, *input)
			if o.telemetry != nil {
				status := "ok"
				var pt, ct int64
				model := cfg.ThinkingModel
				if err != nil {
					status = "error"
				} else if out != nil {
					pt, ct, model = out.Usage.PromptTokens, out.Usage.CompletionTokens, out.ModelUsed
				}
				o.telemetry.RecordLLM(ctx, "thinking", model, status, time.Since(t0), pt, ct)
			}
			if err != nil {
				o.logger.Error("monthly report generation failed", "student", st.DisplayName(), "lang", lang, "err", err)
				continue
			}
			report := store.MonthlyReport{
				ID:             uuid.NewString(),
				StudentID:      st.ID,
				Year:           year,
				Month:          month,
				Language:       lang,
				ModelUsed:      out.ModelUsed,
				MarkdownBody:   out.MarkdownReport,
				StructuredJSON: out.RawJSON,
				CreatedAt:      time.Now().UTC(),
			}
			if !opts.DryRun {
				if err := o.store.SaveMonthlyReport(ctx, report); err != nil {
					o.logger.Error("save monthly report failed", "err", err)
					continue
				}
			}
			res.ReportsGenerated++
			res.Reports = append(res.Reports, report)

			if opts.DryRun {
				continue
			}
			for _, tgt := range targets {
				if !tgt.Enabled || !tgt.ReceiveMonthlyReports || !tgt.MatchesStudent(st.ID) {
					continue
				}
				tgtLang := tgt.Language
				if tgtLang == "" {
					tgtLang = cfg.DefaultLanguage()
				}
				if tgtLang != lang {
					continue
				}
				n := o.notifiers[tgt.Kind]
				if n == nil {
					continue
				}
				_, err := n.SendMonthlyReport(ctx, tgt, notifier.MonthlyReportMessage{
					StudentName:  st.DisplayName(),
					Year:         year,
					Month:        month,
					Language:     lang,
					ModelUsed:    out.ModelUsed,
					MarkdownBody: out.MarkdownReport,
				})
				if err == nil {
					res.TargetsDelivered++
					_ = o.store.MarkMonthlyReportDelivered(ctx, report.ID, time.Now().UTC())
					if o.telemetry != nil {
						o.telemetry.RecordNotification(ctx, tgt.Kind, "monthly_report", "ok")
					}
				}
			}
		}
	}
	return res, nil
}

// AcknowledgeItem records local guardian Acknowledgment and optionally calls WilmaWriter.MarkMessageRead when enabled.
func (o *Orchestrator) AcknowledgeItem(ctx context.Context, itemKind, itemID, actor string) (*store.AcknowledgedItemInfo, bool, error) {
	info, err := o.store.AcknowledgeItem(ctx, itemKind, itemID, actor, time.Now().UTC())
	if err != nil {
		return nil, false, err
	}
	markedInWilma := false
	if itemKind == "message" && o.writer != nil && info.WilmaMessageID > 0 && info.AccountID != "" {
		accounts, _ := o.store.ListAccounts(ctx)
		for _, a := range accounts {
			if a.ID == info.AccountID && a.MarkReadOnAck {
				creds, cErr := resolveAccountCreds(a)
				if cErr == nil {
					if wErr := o.writer.MarkMessageRead(ctx, creds, info.StudentNumber, info.WilmaMessageID); wErr == nil {
						_ = o.store.MarkMessageReadInWilma(ctx, itemID, time.Now().UTC())
						markedInWilma = true
					}
				}
				break
			}
		}
	}
	o.refreshGauges(ctx)
	return info, markedInWilma, nil
}

// HandleCommand implements notifier.CommandHandler for read-only slash commands (/today, /tomorrow, /exams, /grades, /notes, /report).
func (o *Orchestrator) HandleCommand(ctx context.Context, target store.DeliveryTarget, _ string, command, _ string) (string, error) {
	cfg, _ := o.RuntimeConfig()
	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		loc = time.UTC
	}
	now := time.Now().In(loc)
	lang := target.Language
	if lang == "" {
		lang = cfg.DefaultLanguage()
	}
	students, err := o.store.ListStudents(ctx)
	if err != nil {
		return "", err
	}
	var matched []store.Student
	for _, st := range students {
		if st.Active && target.MatchesStudent(st.ID) {
			matched = append(matched, st)
		}
	}
	var b strings.Builder
	switch strings.ToLower(command) {
	case "today", "tomorrow":
		d := now
		if command == "tomorrow" {
			d = now.AddDate(0, 0, 1)
		}
		ds := d.Format("2006-01-02")
		fmt.Fprintf(&b, "<b>Schedule (%s)</b>\n", ds)
		for _, st := range matched {
			plan, _ := o.store.GetDayPlan(ctx, st.ID, ds, now, lang)
			if plan == nil || !plan.IsSchoolDay {
				fmt.Fprintf(&b, "\n<b>%s</b>: No lessons\n", html.EscapeString(st.DisplayName()))
				continue
			}
			fmt.Fprintf(&b, "\n<b>%s</b> (%s–%s):\n", html.EscapeString(st.DisplayName()), plan.FirstLessonStart, plan.LastLessonEnd)
			for _, l := range plan.Lessons {
				if l.Cancelled {
					continue
				}
				subj := l.SubjectTranslated
				if subj == "" {
					subj = l.Subject
				}
				fmt.Fprintf(&b, "• %s–%s %s\n", l.Start, l.End, html.EscapeString(subj))
			}
		}
	case "exams":
		b.WriteString("<b>Upcoming Exams (next 30d)</b>\n")
		for _, st := range matched {
			exams, _ := o.store.ListUpcomingExams(ctx, st.ID, now.Format("2006-01-02"), 30, lang)
			fmt.Fprintf(&b, "\n<b>%s</b>:\n", html.EscapeString(st.DisplayName()))
			if len(exams) == 0 {
				b.WriteString("• None scheduled\n")
			}
			for _, ex := range exams {
				subj := ex.SubjectTranslated
				if subj == "" {
					subj = ex.Subject
				}
				fmt.Fprintf(&b, "• %s — %s (%s)\n", ex.Date, html.EscapeString(subj), html.EscapeString(ex.Name))
			}
		}
	case "grades":
		since := now.AddDate(0, -3, 0).Format("2006-01-02")
		b.WriteString("<b>Recent Grades (last 90d)</b>\n")
		for _, st := range matched {
			exams, _, _ := o.store.ListRecentGrades(ctx, st.ID, since, lang)
			fmt.Fprintf(&b, "\n<b>%s</b>:\n", html.EscapeString(st.DisplayName()))
			for i, ex := range exams {
				if i >= 10 {
					break
				}
				subj := ex.SubjectTranslated
				if subj == "" {
					subj = ex.Subject
				}
				fmt.Fprintf(&b, "• %s %s — <b>%s</b>\n", ex.Date, html.EscapeString(subj), html.EscapeString(ex.GradeRaw))
			}
		}
	case "notes":
		from := now.AddDate(0, 0, -14).Format("2006-01-02")
		b.WriteString("<b>Lesson Notes (last 14d)</b>\n")
		for _, st := range matched {
			notes, _ := o.store.ListLessonNotes(ctx, st.ID, from, now.Format("2006-01-02"), lang)
			fmt.Fprintf(&b, "\n<b>%s</b>:\n", html.EscapeString(st.DisplayName()))
			for i, ln := range notes {
				if i >= 10 {
					break
				}
				lbl := ln.TypeLabelTranslated
				if lbl == "" {
					lbl = ln.TypeLabel
				}
				fmt.Fprintf(&b, "• %s %s — %s\n", ln.Date, html.EscapeString(ln.Subject), html.EscapeString(lbl))
			}
		}
	case "report":
		for _, st := range matched {
			reps, _ := o.store.ListMonthlyReports(ctx, st.ID, lang, 1)
			if len(reps) > 0 {
				fmt.Fprintf(&b, "<b>Latest Report — %s (%04d-%02d)</b>\n%s\n\n",
					html.EscapeString(st.DisplayName()), reps[0].Year, int(reps[0].Month), html.EscapeString(reps[0].MarkdownBody))
			}
		}
		if b.Len() == 0 {
			b.WriteString("No monthly reports generated yet.")
		}
	default:
		b.WriteString("Available commands: /today, /tomorrow, /exams, /grades, /notes, /report")
	}
	return strings.TrimSpace(b.String()), nil
}

// HandleAck implements notifier.CommandHandler for [Ack / Done] callbacks.
func (o *Orchestrator) HandleAck(ctx context.Context, _ store.DeliveryTarget, userID, itemKind, itemID string) (string, error) {
	_, marked, err := o.AcknowledgeItem(ctx, itemKind, itemID, userID)
	if err != nil {
		return "", err
	}
	if marked {
		return "Acknowledged & marked read in Wilma", nil
	}
	return "Acknowledged", nil
}

func (o *Orchestrator) refreshGauges(ctx context.Context) {
	if o.telemetry == nil {
		return
	}
	cfg, _ := o.RuntimeConfig()
	if !cfg.ExportDomainGauges {
		o.telemetry.SetDomainGauges(false, nil)
		return
	}
	snaps, err := o.store.GetDomainGaugeSnapshot(ctx)
	if err == nil {
		o.telemetry.SetDomainGauges(true, snaps)
	}
}

func resolveAccountCreds(acct store.WilmaAccount) (wilma.AccountCredentials, error) {
	pass, err := config.ResolveEnv(acct.PasswordEnv)
	if err != nil {
		return wilma.AccountCredentials{}, fmt.Errorf("password_env %q: %w", acct.PasswordEnv, err)
	}
	totp := ""
	if acct.TOTPSecretEnv != "" {
		totp, _ = config.ResolveEnv(acct.TOTPSecretEnv)
	}
	return wilma.AccountCredentials{
		AccountID:  acct.ID,
		BaseURL:    acct.BaseURL,
		Username:   acct.Username,
		Password:   pass,
		TOTPSecret: totp,
	}, nil
}

func nextSchoolDayStr(d time.Time) string {
	next := d.AddDate(0, 0, 1)
	for next.Weekday() == time.Saturday || next.Weekday() == time.Sunday {
		next = next.AddDate(0, 0, 1)
	}
	return next.Format("2006-01-02")
}
