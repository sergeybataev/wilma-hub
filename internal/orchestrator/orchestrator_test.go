package orchestrator_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	wilmav1 "github.com/sergeybataev/wilma-hub/gen/wilma/v1"
	"github.com/sergeybataev/wilma-hub/gen/wilma/v1/wilmav1connect"
	"github.com/sergeybataev/wilma-hub/internal/api"
	"github.com/sergeybataev/wilma-hub/internal/config"
	"github.com/sergeybataev/wilma-hub/internal/intelligence"
	"github.com/sergeybataev/wilma-hub/internal/notifier"
	"github.com/sergeybataev/wilma-hub/internal/orchestrator"
	"github.com/sergeybataev/wilma-hub/internal/store"
	"github.com/sergeybataev/wilma-hub/internal/store/sqlite"
	"github.com/sergeybataev/wilma-hub/internal/telemetry"
	"github.com/sergeybataev/wilma-hub/internal/wilma"
)

type fakeWilma struct {
	mu           sync.Mutex
	markedReadID []int64
}

func (f *fakeWilma) DiscoverStudents(_ context.Context, _ wilma.AccountCredentials) ([]wilma.StudentInfo, error) {
	return []wilma.StudentInfo{{StudentNumber: "42001", Name: "Taylor Example", ClassName: "6B", Role: "guardian"}}, nil
}

func (f *fakeWilma) Fetch(_ context.Context, _ wilma.AccountCredentials, studentNumber string, _ wilma.FetchRequest) (*wilma.FetchResult, error) {
	return &wilma.FetchResult{
		StudentNumber: studentNumber,
		ClassName:     "6B",
		ScheduleFrom:  testFutureDate(),
		ScheduleTo:    testFutureDate(),
		FetchedEntities: map[wilma.EntityKind]bool{
			wilma.EntitySchedule:    true,
			wilma.EntityMessages:    true,
			wilma.EntityExams:       true,
			wilma.EntityLessonNotes: true,
			wilma.EntityPrintouts:   true,
		},
		Schedule: []wilma.ScheduleLesson{
			{Date: testFutureDate(), DayOfWeek: 1, Start: "08:15", End: "09:00", Subject: "Matematiikka", GroupID: 10},
			{Date: testFutureDate(), DayOfWeek: 1, Start: "09:15", End: "10:00", Subject: "Liikunta", GroupID: 11},
		},
		Messages: []wilma.SchoolMessage{
			{
				WilmaID:    777,
				Folder:     "inbox",
				Subject:    "Retkipäivä maanantaina",
				SenderName: "Opettaja A",
				SentAt:     time.Now().UTC().Add(-1 * time.Hour),
				Unread:     true,
				Body:       "Maanantaina 7.12. koulu alkaa poikkeuksellisesti klo 09:00 Kaupunginmuseolla ja päättyy klo 13:00.",
			},
		},
		Exams: []wilma.Exam{
			{Date: "2026-12-02", Subject: "Matematiikka", Name: "Koe 3", Grade: "9+", VerbalGrade: "Hieno työ!"},
		},
		LessonNotes: []wilma.LessonNote{
			{Date: time.Now().UTC().Format("2006-01-02"), Start: "08:00", End: "08:45", Subject: "Matematiikka", TypeLabel: "Selvittämätön poissaolo", TypeClass: "at-tp1", Teacher: "Opettaja A"},
		},
		Documents: []wilma.DocumentRef{
			{SourceType: "printout", SourceID: "55", Title: "Väliarviointi", FileName: "55.pdf", URL: "https://school.example.invalid/printouts/55.pdf", AuthContext: "wilma"},
		},
		FetchedAt: time.Now().UTC(),
	}, nil
}

func (f *fakeWilma) DownloadDocument(_ context.Context, _ wilma.AccountCredentials, _ string, ref wilma.DocumentRef) (*wilma.DownloadedDocument, error) {
	return &wilma.DownloadedDocument{Ref: ref, FileName: ref.FileName, ContentType: "application/pdf", Data: []byte("%PDF-1.7 sample")}, nil
}

func (f *fakeWilma) MarkMessageRead(_ context.Context, _ wilma.AccountCredentials, _ string, messageID int64) error {
	f.mu.Lock()
	f.markedReadID = append(f.markedReadID, messageID)
	f.mu.Unlock()
	return nil
}

type fakeLLM struct{}

func (fakeLLM) Screen(_ context.Context, cfg config.RuntimeConfig, _ store.TriageCandidate) (*intelligence.ScreenOutput, error) {
	return &intelligence.ScreenOutput{
		Important: true, Urgency: "HIGH", Category: "schedule", NeedsReply: false, NeedsAction: true, Confidence: 0.95, Escalate: true, RawJSON: `{}`, ModelUsed: cfg.DecisionModel,
	}, nil
}

func (fakeLLM) Analyze(_ context.Context, cfg config.RuntimeConfig, cand store.AnalyzeCandidate) (*intelligence.AnalyzeOutput, error) {
	out := &intelligence.AnalyzeOutput{
		Urgency: "HIGH", Category: "schedule", NeedsAction: true,
		Translations: map[string]intelligence.LangTranslation{
			"en": {Title: "Field trip Monday", Body: "School starts at 09:00 at City Museum.", Summary: "Starts 09:00 at City Museum, ends 13:00.", ActionItems: []string{"Pack lunch"}},
			"it": {Title: "Gita lunedì", Body: "La scuola inizia alle 09:00 al Museo Civico.", Summary: "Inizio 09:00 al Museo Civico, fine 13:00.", ActionItems: []string{"Preparare pranzo"}},
		},
		ModelUsed: cfg.EffectiveTranslationModel(),
	}
	if cand.ItemKind == "message" {
		out.ScheduleOverrides = []intelligence.ExtractedScheduleOverride{
			{Date: testFutureDate(), StartTime: "09:00", EndTime: "13:00", Location: "City Museum", Reason: "Field trip Monday", Confidence: 0.95},
		}
	}
	return out, nil
}

func (fakeLLM) TranslateLabels(_ context.Context, cfg config.RuntimeConfig, keys []store.TranslationCacheKey) ([]store.TranslationCacheEntry, intelligence.Usage, error) {
	var entries []store.TranslationCacheEntry
	for _, k := range keys {
		tr := k.SourceText
		if k.SourceText == "Matematiikka" && k.Language == "en" {
			tr = "Mathematics"
		} else if k.SourceText == "Matematiikka" && k.Language == "it" {
			tr = "Matematica"
		}
		entries = append(entries, store.TranslationCacheEntry{Key: k, TranslatedText: tr, ModelUsed: cfg.EffectiveTranslationModel()})
	}
	return entries, intelligence.Usage{}, nil
}

func (fakeLLM) GenerateMonthlyReport(_ context.Context, cfg config.RuntimeConfig, in store.MonthlyInput) (*intelligence.MonthlyReportOutput, error) {
	return &intelligence.MonthlyReportOutput{
		MarkdownReport:    "# Monthly Report (" + in.Language + ")\nGreat progress in Mathematics.",
		OverallTrajectory: "improving",
		RawJSON:           `{"overall_trajectory":"improving"}`,
		ModelUsed:         cfg.ThinkingModel,
	}, nil
}

type fakeNotifier struct {
	mu      sync.Mutex
	digests []notifier.DailyDigestMessage
	alerts  []notifier.UrgentAlertMessage
	reports []notifier.MonthlyReportMessage
}

func (f *fakeNotifier) Kind() string { return "telegram" }
func (f *fakeNotifier) SendUrgentAlert(_ context.Context, _ store.DeliveryTarget, a notifier.UrgentAlertMessage) (notifier.ExternalMessageRef, error) {
	f.mu.Lock()
	f.alerts = append(f.alerts, a)
	f.mu.Unlock()
	return notifier.ExternalMessageRef{Channel: "telegram", MessageID: "a1"}, nil
}
func (f *fakeNotifier) SendDailyDigest(_ context.Context, _ store.DeliveryTarget, d notifier.DailyDigestMessage) (notifier.ExternalMessageRef, error) {
	f.mu.Lock()
	f.digests = append(f.digests, d)
	f.mu.Unlock()
	return notifier.ExternalMessageRef{Channel: "telegram", MessageID: "d1"}, nil
}
func (f *fakeNotifier) SendMonthlyReport(_ context.Context, _ store.DeliveryTarget, r notifier.MonthlyReportMessage) (notifier.ExternalMessageRef, error) {
	f.mu.Lock()
	f.reports = append(f.reports, r)
	f.mu.Unlock()
	return notifier.ExternalMessageRef{Channel: "telegram", MessageID: "r1"}, nil
}
func (f *fakeNotifier) StartInteractive(_ context.Context, _ []store.DeliveryTarget, _ notifier.CommandHandler) error {
	return nil
}

func TestEndToEndSeams_SyncOverrideMultiLangDigestAckAndLiveReload(t *testing.T) {
	ctx := context.Background()
	docsDir := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "e2e.db")

	st, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := store.RunMigrations(ctx, "sqlite", st.DB()); err != nil {
		t.Fatal(err)
	}

	rtCfg := config.DefaultRuntimeConfig()
	rtCfg.Languages = []string{"en", "it"}
	rtCfg.DocumentsDir = docsDir
	if _, err := st.SaveRuntimeConfig(ctx, rtCfg); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertAccount(ctx, store.WilmaAccount{
		ID: "acct-main", BaseURL: "https://school.example.invalid", Username: "u", PasswordEnv: "literal:secret", MarkReadOnAck: true, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	for _, tgt := range []store.DeliveryTarget{
		{ID: "parent-en", Kind: "telegram", DestinationID: "111", TokenEnv: "literal:tok", Language: "en", ReceiveDailyDigest: true, ReceiveUrgentAlerts: true, ReceiveMonthlyReports: true, Enabled: true},
		{ID: "parent-it", Kind: "telegram", DestinationID: "222", TokenEnv: "literal:tok", Language: "it", ReceiveDailyDigest: true, ReceiveUrgentAlerts: true, ReceiveMonthlyReports: true, Enabled: true},
	} {
		if err := st.UpsertDeliveryTarget(ctx, tgt); err != nil {
			t.Fatal(err)
		}
	}

	fw := &fakeWilma{}
	fn := &fakeNotifier{}
	tel, _ := telemetry.New(ctx, config.BootConfig{TelemetryExporter: "none", ServiceName: "wilma-hub-test"})
	orch := orchestrator.New(st, fw, fw, fakeLLM{}, []notifier.Notifier{fn}, tel, nil, "test", nil)
	if err := orch.Start(ctx); err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(api.NewHandler(st, orch, tel))
	defer ts.Close()

	adminCli := wilmav1connect.NewAdminServiceClient(ts.Client(), ts.URL)
	schoolCli := wilmav1connect.NewSchoolServiceClient(ts.Client(), ts.URL)
	cfgCli := wilmav1connect.NewConfigServiceClient(ts.Client(), ts.URL)

	// 1. Trigger sync + intelligence + urgent alerts + document export
	syncResp, err := adminCli.TriggerSync(ctx, connect.NewRequest(&wilmav1.TriggerSyncRequest{
		Profile:         "incremental",
		RunIntelligence: true,
	}))
	if err != nil {
		t.Fatalf("TriggerSync failed: %v", err)
	}
	if syncResp.Msg.StudentsSynced != 1 || syncResp.Msg.DocumentsExported != 1 || syncResp.Msg.UrgentAlertsSent == 0 {
		t.Fatalf("unexpected sync response: %+v", syncResp.Msg)
	}

	// Verify PDF was written atomically, and 2nd sync deduplicates it
	syncResp2, err := adminCli.TriggerSync(ctx, connect.NewRequest(&wilmav1.TriggerSyncRequest{Profile: "incremental"}))
	if err != nil || syncResp2.Msg.DocumentsExported != 0 {
		t.Fatalf("expected 0 duplicate documents on 2nd sync, got %d err=%v", syncResp2.Msg.DocumentsExported, err)
	}
	entries, _ := os.ReadDir(filepath.Join(docsDir, "taylor-example"))
	if len(entries) != 1 {
		t.Fatalf("expected 1 exported pdf file, got %d", len(entries))
	}

	// 2. Verify message-derived ScheduleOverride reflected in GetDayPlan (actual start=09:00, location=City Museum) + Italian subject
	dpResp, err := schoolCli.GetDayPlan(ctx, connect.NewRequest(&wilmav1.GetDayPlanRequest{
		StudentId: "42001",
		Date:      testFutureDate(),
		Language:  "it",
	}))
	if err != nil || len(dpResp.Msg.Plans) != 1 {
		t.Fatalf("GetDayPlan failed: %v", err)
	}
	plan := dpResp.Msg.Plans[0]
	if !plan.HasScheduleOverride || plan.FirstLessonStart != "09:00" || plan.LastLessonEnd != "13:00" || plan.LocationOverride != "City Museum" {
		t.Fatalf("expected schedule override applied to DayPlan, got %+v", plan)
	}
	if plan.Lessons[0].SubjectTranslated != "Matematica" {
		t.Fatalf("expected Italian subject translation 'Matematica', got %q", plan.Lessons[0].SubjectTranslated)
	}

	// 3. Verify plain HTTP /day-plan & /schedule.ics endpoints for Home Assistant / HSL
	httpResp, err := http.Get(ts.URL + "/api/v1/students/42001/day-plan?date="+testFutureDate()+"&lang=en")
	if err != nil || httpResp.StatusCode != 200 {
		t.Fatalf("HTTP day-plan failed: err=%v status=%v", err, httpResp)
	}
	var rawPlan map[string]any
	_ = json.NewDecoder(httpResp.Body).Decode(&rawPlan)
	_ = httpResp.Body.Close()
	if rawPlan["first_lesson_start"] != "09:00" {
		t.Fatalf("HTTP day-plan missing overridden start time: %+v", rawPlan)
	}

	icsResp, err := http.Get(ts.URL + "/api/v1/students/42001/schedule.ics?lang=en")
	if err != nil || icsResp.StatusCode != 200 {
		t.Fatalf("schedule.ics failed: %v", err)
	}
	icsBytes, _ := io.ReadAll(icsResp.Body)
	_ = icsResp.Body.Close()
	if !strings.Contains(string(icsBytes), "BEGIN:VCALENDAR") || !strings.Contains(string(icsBytes), "SUMMARY:Mathematics") {
		t.Fatalf("unexpected ICS output:\n%s", string(icsBytes))
	}

	// 4. Verify multi-language Daily Digest (EN + IT) and idempotency
	digResp, err := adminCli.TriggerDigest(ctx, connect.NewRequest(&wilmav1.TriggerDigestRequest{Date: time.Now().UTC().Format("2006-01-02")}))
	if err != nil || digResp.Msg.TargetsDelivered != 2 {
		t.Fatalf("expected 2 language digests delivered, got %+v err=%v", digResp.Msg, err)
	}

	// 5. Verify AcknowledgeItem records ack AND calls WilmaWriter.MarkMessageRead when mark_read_on_ack=true
	msgs, _ := st.ListRecentMessages(ctx, "acct-main:42001", 5, "en")
	ackResp, err := adminCli.AcknowledgeItem(ctx, connect.NewRequest(&wilmav1.AcknowledgeItemRequest{
		ItemKind: "message", ItemId: msgs[0].ID, Actor: "guardian-1",
	}))
	if err != nil || !ackResp.Msg.Acknowledged || !ackResp.Msg.MarkedReadInWilma {
		t.Fatalf("AcknowledgeItem unexpected: %+v err=%v", ackResp.Msg, err)
	}
	if len(fw.markedReadID) != 1 || fw.markedReadID[0] != 777 {
		t.Fatalf("expected WilmaWriter.MarkMessageRead(777), got %v", fw.markedReadID)
	}

	// 6. Verify Monthly Report generation for both languages
	mrResp, err := adminCli.TriggerMonthlyReport(ctx, connect.NewRequest(&wilmav1.TriggerMonthlyReportRequest{Year: 2026, Month: 12}))
	if err != nil || mrResp.Msg.ReportsGenerated != 2 || mrResp.Msg.TargetsDelivered != 2 {
		t.Fatalf("unexpected monthly report result: %+v err=%v", mrResp.Msg, err)
	}

	// 7. Verify live config update without restart
	curCfg, _ := cfgCli.GetConfig(ctx, connect.NewRequest(&wilmav1.GetConfigRequest{}))
	curCfg.Msg.Runtime.FlashModel = "gemini-3.8-flash"
	updResp, err := cfgCli.UpdateRuntimeConfig(ctx, connect.NewRequest(&wilmav1.UpdateRuntimeConfigRequest{Runtime: curCfg.Msg.Runtime}))
	if err != nil || updResp.Msg.Version <= curCfg.Msg.Version {
		t.Fatalf("UpdateRuntimeConfig failed: %v", err)
	}
	liveCfg, _ := orch.RuntimeConfig()
	if liveCfg.FlashModel != "gemini-3.8-flash" {
		t.Fatalf("expected live reloaded flash model, got %q", liveCfg.FlashModel)
	}
}

type historicalWilma struct{}

func (historicalWilma) DiscoverStudents(_ context.Context, _ wilma.AccountCredentials) ([]wilma.StudentInfo, error) {
	return []wilma.StudentInfo{{StudentNumber: "55001", Name: "Taylor Example", ClassName: "9A", Role: "guardian"}}, nil
}
func (historicalWilma) Fetch(_ context.Context, _ wilma.AccountCredentials, studentNumber string, _ wilma.FetchRequest) (*wilma.FetchResult, error) {
	return &wilma.FetchResult{
		StudentNumber:   studentNumber,
		ClassName:       "9A",
		FetchedEntities: map[wilma.EntityKind]bool{wilma.EntityMessages: true, wilma.EntityExams: true, wilma.EntityHomework: true},
		Messages: []wilma.SchoolMessage{
			{WilmaID: 9001, Folder: "inbox", Subject: "Syksyn liikuntapäivä", SenderName: "Opettaja", SentAt: time.Date(2026, 9, 4, 8, 0, 0, 0, time.UTC), Body: "Liikuntapäivä 4.9."},
		},
		Exams: []wilma.Exam{
			{WilmaID: 9002, Date: "2026-09-10", Subject: "Matematiikka", Name: "Koe 1", Grade: "9+"},
		},
		Homework: []wilma.HomeworkItem{
			{Date: "2026-09-12", Subject: "Biologia", Homework: "Lue kpl 2"},
		},
		FetchedAt: time.Now().UTC(),
	}, nil
}
func (historicalWilma) DownloadDocument(_ context.Context, _ wilma.AccountCredentials, _ string, _ wilma.DocumentRef) (*wilma.DownloadedDocument, error) {
	return nil, nil
}

func TestBackfillSilencesHistoricalNotifications(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "bf.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close()
	if err := store.RunMigrations(ctx, "sqlite", st.DB()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Setenv("TEST_WILMA_PASS", "dummy")
	_ = st.UpsertAccount(ctx, store.WilmaAccount{
		ID: "acct-bf", Label: "Backfill", BaseURL: "https://example.invalid",
		Username: "parent@example.invalid", PasswordEnv: "TEST_WILMA_PASS", Enabled: true,
	})
	_ = st.UpsertDeliveryTarget(ctx, store.DeliveryTarget{
		ID: "tg-bf", Kind: "telegram", Name: "Test", DestinationID: "999",
		Language: "ru", ReceiveDailyDigest: true, ReceiveUrgentAlerts: true, Enabled: true,
	})

	fn := &fakeNotifier{}
	orch := orchestrator.New(st, historicalWilma{}, nil, &fakeLLM{}, []notifier.Notifier{fn}, nil, nil, "test", nil)
	if err := orch.Start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}

	rep, err := orch.Sync(ctx, orchestrator.SyncOptions{Profile: wilma.SyncProfileBackfill, RunIntelligence: true})
	if err != nil {
		t.Fatalf("backfill sync: %v", err)
	}
	if rep.NewMessages != 1 || rep.NewGrades != 1 || rep.NewHomework != 1 {
		t.Fatalf("expected historical data stored in DB, got %+v", rep)
	}
	if rep.UrgentAlertsSent != 0 || len(fn.alerts) != 0 {
		t.Fatalf("expected 0 urgent alerts during backfill, got report=%d alerts=%d", rep.UrgentAlertsSent, len(fn.alerts))
	}

	dig, err := orch.SendDailyDigests(ctx, orchestrator.DigestOptions{Date: "2026-12-10"})
	if err != nil {
		t.Fatalf("send digest: %v", err)
	}
	if dig.TargetsDelivered != 0 || dig.ItemsIncluded != 0 || len(fn.digests) != 0 {
		t.Fatalf("expected 0 digest notifications for historical backfill items, got %+v", dig)
	}
}

func testFutureDate() string { return time.Now().UTC().AddDate(0, 0, 3).Format("2006-01-02") }
