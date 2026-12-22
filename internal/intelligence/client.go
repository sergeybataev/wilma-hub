package intelligence

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/sergeybataev/wilma-hub/internal/config"
	"github.com/sergeybataev/wilma-hub/internal/store"
)

// Usage captures token counts returned by the OpenAI-compatible gateway.
type Usage struct {
	PromptTokens     int64
	CompletionTokens int64
}

// ScreenOutput is the structured result from Tier 1 (decision) screening.
type ScreenOutput struct {
	Important   bool    `json:"important"`
	Urgency     string  `json:"urgency"` // CRITICAL | HIGH | NORMAL | LOW
	Category    string  `json:"category"`
	NeedsReply  bool    `json:"needs_reply"`
	NeedsAction bool    `json:"needs_action"`
	Confidence  float64 `json:"confidence"`
	Escalate    bool    `json:"escalate"`
	RawJSON     string  `json:"-"`
	ModelUsed   string  `json:"-"`
	Usage       Usage   `json:"-"`
}

// LangTranslation is one target language's translation & summary for an item.
type LangTranslation struct {
	Title       string   `json:"title"`
	Body        string   `json:"body"`
	Summary     string   `json:"summary"`
	ActionItems []string `json:"action_items"`
}

// ExtractedScheduleOverride captures a message- or bulletin-announced exception to a Student's timetable.
type ExtractedScheduleOverride struct {
	Date       string  `json:"date"`       // YYYY-MM-DD
	StartTime  string  `json:"start_time"` // HH:MM or ""
	EndTime    string  `json:"end_time"`   // HH:MM or ""
	NoSchool   bool    `json:"no_school"`
	Location   string  `json:"location"`
	Reason     string  `json:"reason"`
	Confidence float64 `json:"confidence"`
}

// AnalyzeOutput is the structured multi-language output from Tier 2 (flash / translation).
type AnalyzeOutput struct {
	Urgency              string                      `json:"urgency"`
	Category             string                      `json:"category"`
	NeedsReply           bool                        `json:"needs_reply"`
	NeedsAction          bool                        `json:"needs_action"`
	Deadline             string                      `json:"deadline"` // YYYY-MM-DD or ""
	SuggestedReplyFI     string                      `json:"suggested_reply_fi"`
	Sentiment            string                      `json:"sentiment"` // positive|neutral|concern|absence
	IsUnexplainedAbsence *bool                       `json:"is_unexplained_absence,omitempty"`
	ScheduleOverrides    []ExtractedScheduleOverride `json:"schedule_overrides,omitempty"`
	Translations         map[string]LangTranslation  `json:"translations"`
	ModelUsed            string                      `json:"-"`
	Usage                Usage                       `json:"-"`
}

// MonthlyReportOutput is the structured output from Tier 3 (thinking).
type MonthlyReportOutput struct {
	MarkdownReport          string   `json:"markdown_report"`
	OverallTrajectory       string   `json:"overall_trajectory"`
	Strengths               []string `json:"strengths"`
	WatchOuts               []string `json:"watch_outs"`
	GuardianRecommendations []string `json:"guardian_recommendations"`
	RawJSON                 string   `json:"-"`
	ModelUsed               string   `json:"-"`
	Usage                   Usage    `json:"-"`
}

// LLMClient is the OpenAI-compatible three-tier intelligence seam.
type LLMClient interface {
	Screen(ctx context.Context, cfg config.RuntimeConfig, cand store.TriageCandidate) (*ScreenOutput, error)
	Analyze(ctx context.Context, cfg config.RuntimeConfig, cand store.AnalyzeCandidate) (*AnalyzeOutput, error)
	TranslateLabels(ctx context.Context, cfg config.RuntimeConfig, keys []store.TranslationCacheKey) ([]store.TranslationCacheEntry, Usage, error)
	GenerateMonthlyReport(ctx context.Context, cfg config.RuntimeConfig, input store.MonthlyInput) (*MonthlyReportOutput, error)
}

// OpenAICompatClient calls any OpenAI-compatible gateway (LiteLLM recommended).
type OpenAICompatClient struct {
	http *http.Client
}

// NewOpenAICompatClient creates an OpenAI-compatible client with generous timeout for thinking models.
func NewOpenAICompatClient() *OpenAICompatClient {
	return &OpenAICompatClient{
		http: &http.Client{Timeout: 300 * time.Second},
	}
}

func (c *OpenAICompatClient) chatJSON(ctx context.Context, cfg config.RuntimeConfig, model, systemPrompt, userPrompt string, maxTokens int) (string, Usage, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.LLMBaseURL), "/")
	if baseURL == "" {
		return "", Usage{}, fmt.Errorf("llm_base_url is not configured")
	}
	endpoint := baseURL + "/chat/completions"
	if !strings.HasSuffix(baseURL, "/v1") && !strings.Contains(baseURL, "/chat/completions") {
		endpoint = baseURL + "/v1/chat/completions"
	}
	apiKey, _ := config.ResolveEnv(cfg.LLMAPIKeyEnv)

	reqBody := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": userPrompt},
		},
		"response_format": map[string]string{"type": "json_object"},
		"max_tokens":      maxTokens,
	}
	rawReq, err := json.Marshal(reqBody)
	if err != nil {
		return "", Usage{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawReq))
	if err != nil {
		return "", Usage{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return "", Usage{}, fmt.Errorf("llm request (%s): %w", model, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", Usage{}, err
	}
	if resp.StatusCode >= 400 {
		return "", Usage{}, fmt.Errorf("llm %s HTTP %d: %s", model, resp.StatusCode, truncate(string(body), 300))
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", Usage{}, fmt.Errorf("decode llm response: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return "", Usage{}, fmt.Errorf("llm %s returned zero choices", model)
	}
	content := extractJSON(parsed.Choices[0].Message.Content)
	return content, Usage{
		PromptTokens:     parsed.Usage.PromptTokens,
		CompletionTokens: parsed.Usage.CompletionTokens,
	}, nil
}

// Screen runs Tier 1 fast triage on the Finnish original.
// When decision_model starts with "gemini-decision" and GEMINI_API_KEY is set, it calls
// Google AI Studio's direct /v1beta/decisions endpoint (zero output tokens).
func (c *OpenAICompatClient) Screen(ctx context.Context, cfg config.RuntimeConfig, cand store.TriageCandidate) (*ScreenOutput, error) {
	model := strings.TrimSpace(cfg.DecisionModel)
	if model == "" {
		model = cfg.FlashModel
	}
	if strings.HasPrefix(model, "gemini-decision") {
		if apiKey, err := config.ResolveEnv("GEMINI_API_KEY"); err == nil && strings.TrimSpace(apiKey) != "" {
			return c.screenGoogleDecisions(ctx, model, strings.TrimSpace(apiKey), cand)
		}
	}
	sys := `You are a fast Stage 1 triage classifier for Finnish school communications (Wilma).
Evaluate the message or bulletin and return STRICT JSON only with keys:
{"important":bool,"urgency":"CRITICAL|HIGH|NORMAL|LOW","category":"schedule|exam|absence|event|health|general|admin","needs_reply":bool,"needs_action":bool,"confidence":0.0-1.0,"escalate":bool}
Mark CRITICAL only for same-day urgent emergencies, unexplained absences, or immediate guardian response required today.
Mark HIGH for teacher messages requiring action/reply, event sign-ups with deadlines, or important schedule/exam changes.`

	user := fmt.Sprintf("Kind: %s\nStudent: %s (%s)\nSender: %s\nHasEventInvitation: %v\nTitle: %s\nBody:\n%s",
		cand.ItemKind, cand.StudentName, cand.ClassName, cand.Sender, cand.HasInvitation, cand.Title, truncate(cand.Body, 2500))

	content, usage, err := c.chatJSON(ctx, cfg, model, sys, user, 1024)
	if err != nil {
		return nil, err
	}
	var out ScreenOutput
	if err := json.Unmarshal([]byte(content), &out); err != nil {
		return nil, fmt.Errorf("parse screen JSON: %w (raw=%s)", err, truncate(content, 200))
	}
	out.Urgency = normalizeUrgency(out.Urgency)
	out.RawJSON = content
	out.ModelUsed = model
	out.Usage = usage
	return &out, nil
}

const googleDecisionsEndpoint = "https://generativelanguage.googleapis.com/v1beta/decisions"

func (c *OpenAICompatClient) screenGoogleDecisions(ctx context.Context, model, apiKey string, cand store.TriageCandidate) (*ScreenOutput, error) {
	input := fmt.Sprintf("Kind: %s\nStudent: %s (%s)\nSender: %s\nHasEventInvitation: %v\nTitle: %s\nBody:\n%s",
		cand.ItemKind, cand.StudentName, cand.ClassName, cand.Sender, cand.HasInvitation, cand.Title, truncate(cand.Body, 2500))

	reqBody := map[string]any{
		"model": model,
		"input": input,
		"questions": map[string]any{
			"important": map[string]any{
				"type":         "noul",
				"instructions": "Should a parent read, reply to, or act on this Finnish school (Wilma) message? False if pure generic admin/newsletter boilerplate.",
			},
			"critical": map[string]any{
				"type":         "noul",
				"instructions": "Is this a same-day urgent emergency, unexplained absence, or immediate guardian response required today?",
			},
			"high_urgency": map[string]any{
				"type":         "noul",
				"instructions": "Is this a teacher message requiring action/reply, event sign-up with a deadline, or important schedule/exam change?",
			},
			"category": map[string]any{
				"type":         "choice",
				"instructions": "Select the single best category for this Finnish school message.",
				"criteria": map[string]string{
					"schedule": "Timetable changes, cancelled/moved lessons, alternate meeting times or locations",
					"exam":     "Tests, exams, quizzes, grading notices, homework deadlines",
					"absence":  "Student absences, sick leave, tardiness, unexplained absences",
					"event":    "School trips, parent evenings, celebrations, invitations, sign-ups",
					"health":   "School nurse, doctor, dentist, vaccinations, wellbeing",
					"general":  "General teacher updates, classroom news, reminders",
					"admin":    "Administrative notices, Wilma system messages, forms, policies",
				},
			},
			"needs_reply": map[string]any{
				"type":         "noul",
				"instructions": "Does the teacher or school expect a written reply in Wilma?",
			},
			"needs_action": map[string]any{
				"type":         "noul",
				"instructions": "Must a parent take an external action (sign up, pay, bring equipment, return form, RSVP)?",
			},
		},
	}

	rawReq, err := json.Marshal(reqBody)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, googleDecisionsEndpoint, bytes.NewReader(rawReq))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", apiKey)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("google decisions (%s): %w", model, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("google decisions %s HTTP %d: %s", model, resp.StatusCode, truncate(string(body), 300))
	}

	var parsed struct {
		Answers map[string]struct {
			Type          string             `json:"type"`
			Noul          float64            `json:"noul"`
			Choice        string             `json:"choice"`
			Probabilities map[string]float64 `json:"probabilities"`
			Confidence    float64            `json:"confidence"`
		} `json:"answers"`
		Usage struct {
			TotalInputTokens  int64 `json:"total_input_tokens"`
			TotalOutputTokens int64 `json:"total_output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode google decisions response: %w", err)
	}
	if len(parsed.Answers) == 0 {
		return nil, fmt.Errorf("google decisions %s returned 0 answers", model)
	}

	imp := parsed.Answers["important"].Noul
	crit := parsed.Answers["critical"].Noul
	high := parsed.Answers["high_urgency"].Noul
	reply := parsed.Answers["needs_reply"].Noul
	action := parsed.Answers["needs_action"].Noul
	cat := parsed.Answers["category"].Choice
	if cat == "" {
		cat = "general"
	}

	urgency := "LOW"
	switch {
	case crit >= 0.70:
		urgency = "CRITICAL"
	case high >= 0.60:
		urgency = "HIGH"
	case imp >= 0.50 || reply >= 0.50 || action >= 0.50:
		urgency = "NORMAL"
	}

	conf := imp
	if 1.0-imp > conf {
		conf = 1.0 - imp
	}
	out := &ScreenOutput{
		Important:   imp >= 0.50 || reply >= 0.50 || action >= 0.50 || crit >= 0.70,
		Urgency:     urgency,
		Category:    cat,
		NeedsReply:  reply >= 0.50,
		NeedsAction: action >= 0.50,
		Confidence:  conf,
		Escalate:    conf < 0.80 || urgency == "CRITICAL" || urgency == "HIGH",
		RawJSON:     string(body),
		ModelUsed:   model,
		Usage: Usage{
			PromptTokens:     parsed.Usage.TotalInputTokens,
			CompletionTokens: parsed.Usage.TotalOutputTokens,
		},
	}
	return out, nil
}

// Analyze runs Tier 2 context-aware Finnish translation (all requested languages in one call) and structured extraction.
func (c *OpenAICompatClient) Analyze(ctx context.Context, cfg config.RuntimeConfig, cand store.AnalyzeCandidate) (*AnalyzeOutput, error) {
	model := cfg.EffectiveTranslationModel()
	langs := cand.MissingLanguages
	if len(langs) == 0 {
		langs = cfg.Languages
	}
	preserve := ""
	if cfg.PreserveFinnishTerms {
		preserve = "Keep important Finnish school terms, subject names, or official grades (e.g. '8½', 'tuntimerkintä', 'vanhempainilta') in parentheses when helpful for clarity."
	}
	extra := ""
	if strings.TrimSpace(cfg.TranslationPromptExtra) != "" {
		extra = "\nAdditional household instructions:\n" + strings.TrimSpace(cfg.TranslationPromptExtra)
	}

	sys := fmt.Sprintf(`You are an expert Finnish school translator and parent assistant for Finland's Wilma platform.
Translate the Finnish school item accurately with full Finnish educational context into ALL of these target language codes: %s.
%s%s
Return STRICT JSON only:
{
  "urgency": "CRITICAL|HIGH|NORMAL|LOW",
  "category": "schedule|exam|absence|event|health|general|admin",
  "needs_reply": true/false,
  "needs_action": true/false,
  "deadline": "YYYY-MM-DD or empty string",
  "suggested_reply_fi": "short polite Finnish reply draft if needs_reply is true, else empty string",
  "sentiment": "positive|neutral|concern|absence (required for lesson_note, else empty)",
  "schedule_overrides": [
    {
      "date": "YYYY-MM-DD (resolve relative words like huomenna/perjantaina using SentDate)",
      "start_time": "HH:MM if school starts at a different time, else empty string",
      "end_time": "HH:MM if school ends at a different time, else empty string",
      "no_school": false,
      "location": "alternate meeting location if not the usual school, else empty string",
      "reason": "short explanation in the primary target language",
      "confidence": 0.0-1.0
    }
  ],
  "translations": {
    "<lang_code>": {
      "title": "translated title",
      "body": "natural full translation",
      "summary": "concise 1-2 sentence summary for busy parents",
      "action_items": ["concrete parent action item 1"]
    }
  }
}
Leave schedule_overrides as [] unless the text explicitly changes school start/end time, cancels school, or sets a special meeting location on a specific date.`, strings.Join(langs, ", "), preserve, extra)

	user := fmt.Sprintf("Kind: %s\nStudent: %s (%s)\nSender: %s\nSentDate: %s\nTitle: %s\nBody:\n%s\nExtraContext:\n%s",
		cand.ItemKind, cand.StudentName, cand.ClassName, cand.Sender, cand.SentDate, cand.Title, truncate(cand.Body, 5000), truncate(cand.ExtraContext, 2000))

	content, usage, err := c.chatJSON(ctx, cfg, model, sys, user, 8192)
	if err != nil {
		return nil, err
	}
	var out AnalyzeOutput
	if err := json.Unmarshal([]byte(content), &out); err != nil {
		return nil, fmt.Errorf("parse analyze JSON: %w (raw=%s)", err, truncate(content, 200))
	}
	out.Urgency = normalizeUrgency(out.Urgency)
	out.ModelUsed = model
	out.Usage = usage
	return &out, nil
}

// TranslateLabels batch-translates recurring Finnish subject names and lesson-note labels for translation_cache.
func (c *OpenAICompatClient) TranslateLabels(ctx context.Context, cfg config.RuntimeConfig, keys []store.TranslationCacheKey) ([]store.TranslationCacheEntry, Usage, error) {
	if len(keys) == 0 {
		return nil, Usage{}, nil
	}
	model := cfg.EffectiveTranslationModel()
	// Group by language for compact prompts.
	byLang := make(map[string][]store.TranslationCacheKey)
	for _, k := range keys {
		byLang[k.Language] = append(byLang[k.Language], k)
	}

	var entries []store.TranslationCacheEntry
	var totalUsage Usage
	const batchSize = 20
	for lang, group := range byLang {
		type reqItem struct {
			Source  string `json:"source"`
			Context string `json:"context"`
		}
		for start := 0; start < len(group); start += batchSize {
			end := start + batchSize
			if end > len(group) {
				end = len(group)
			}
			chunk := group[start:end]
			items := make([]reqItem, 0, len(chunk))
			for _, k := range chunk {
				items = append(items, reqItem{Source: k.SourceText, Context: k.Context})
			}
			itemsJSON, _ := json.Marshal(items)
			sys := fmt.Sprintf(`Translate Finnish school subject names and Wilma lesson-note labels into target language %q.
Return STRICT JSON: {"items":[{"source":"...","context":"...","translated":"..."}]}. Keep translations concise and natural for Finnish basic education.`, lang)

			content, u, err := c.chatJSON(ctx, cfg, model, sys, string(itemsJSON), 4096)
			totalUsage.PromptTokens += u.PromptTokens
			totalUsage.CompletionTokens += u.CompletionTokens
			if err != nil {
				return entries, totalUsage, err
			}
			var resp struct {
				Items []struct {
					Source     string `json:"source"`
					Context    string `json:"context"`
					Translated string `json:"translated"`
				} `json:"items"`
			}
			if err := json.Unmarshal([]byte(content), &resp); err != nil {
				return entries, totalUsage, fmt.Errorf("parse label translations: %w", err)
			}
			for _, it := range resp.Items {
				if strings.TrimSpace(it.Source) == "" || strings.TrimSpace(it.Translated) == "" {
					continue
				}
				entries = append(entries, store.TranslationCacheEntry{
					Key:            store.TranslationCacheKey{SourceText: it.Source, Language: lang, Context: it.Context},
					TranslatedText: strings.TrimSpace(it.Translated),
					ModelUsed:      model,
				})
			}
		}
	}
	return entries, totalUsage, nil
}

// GenerateMonthlyReport runs Tier 3 (thinking model) longitudinal analysis for one Student and one language.
func (c *OpenAICompatClient) GenerateMonthlyReport(ctx context.Context, cfg config.RuntimeConfig, input store.MonthlyInput) (*MonthlyReportOutput, error) {
	model := strings.TrimSpace(cfg.ThinkingModel)
	if model == "" {
		model = cfg.FlashModel
	}
	extra := ""
	if strings.TrimSpace(cfg.MonthlyReportPromptExtra) != "" {
		extra = "\nAdditional instructions:\n" + strings.TrimSpace(cfg.MonthlyReportPromptExtra)
	}
	sys := fmt.Sprintf(`You are an insightful Finnish education coach writing a monthly school progress report for parents in language %q.
Analyze grades (4-10 scale and/or point ratios and verbal assessments), exam performance, lesson notes, attendance, homework cadence, and teacher messages.
If prior_monthly_reports are provided, explicitly compare longitudinal trends across months (progress on previous watch-outs, recurring strengths, and follow-up on prior recommendations).
When referencing Finnish school terms or subject/exam names, put the Finnish original in parentheses after the translation.
Be constructive, specific, and concise.%s
Return STRICT JSON only:
{
  "markdown_report": "Well-structured Markdown report with headings: Overview, Academic Performance, Longitudinal Trends, Classroom & Attendance, Strengths, Watch-Outs, Action Plan for Next Month",
  "overall_trajectory": "improving|steady|needs_attention|insufficient_data",
  "strengths": ["..."],
  "watch_outs": ["..."],
  "guardian_recommendations": ["..."]
}`, input.Language, extra)

	type compactExam struct {
		Date         string   `json:"date"`
		Subject      string   `json:"subject"`
		Name         string   `json:"name,omitempty"`
		GradeRaw     string   `json:"grade_raw,omitempty"`
		GradeNumeric *float64 `json:"grade_numeric,omitempty"`
		ScorePct     *float64 `json:"score_pct,omitempty"`
		Verbal       string   `json:"verbal,omitempty"`
	}
	type compactCourse struct {
		Subject       string   `json:"subject"`
		CourseName    string   `json:"course_name,omitempty"`
		CompletedDate string   `json:"completed_date,omitempty"`
		GradeRaw      string   `json:"grade_raw"`
		GradeNumeric  *float64 `json:"grade_numeric,omitempty"`
		ScorePct      *float64 `json:"score_pct,omitempty"`
	}
	type compactNote struct {
		Date        string `json:"date"`
		Subject     string `json:"subject,omitempty"`
		Type        string `json:"type,omitempty"`
		Sentiment   string `json:"sentiment,omitempty"`
		Unexplained bool   `json:"unexplained_absence,omitempty"`
		Note        string `json:"note,omitempty"`
	}
	type compactMessage struct {
		Date        string `json:"date"`
		Sender      string `json:"sender,omitempty"`
		Subject     string `json:"subject"`
		Summary     string `json:"summary,omitempty"`
		Urgency     string `json:"urgency,omitempty"`
		Category    string `json:"category,omitempty"`
		NeedsReply  bool   `json:"needs_reply,omitempty"`
		NeedsAction bool   `json:"needs_action,omitempty"`
	}
	payload := struct {
		Student             string                      `json:"student"`
		Class               string                      `json:"class,omitempty"`
		School              string                      `json:"school,omitempty"`
		Year                int                         `json:"year"`
		Month               int                         `json:"month"`
		Language            string                      `json:"language"`
		HomeworkCount       int                         `json:"homework_count"`
		PriorMonthAvg       *float64                    `json:"prior_month_avg,omitempty"`
		PriorMonthlyReports []store.PriorMonthlySummary `json:"prior_monthly_reports,omitempty"`
		Exams               []compactExam               `json:"exams"`
		CourseAssessments   []compactCourse             `json:"recent_course_assessments,omitempty"`
		LessonNotes         []compactNote               `json:"lesson_notes,omitempty"`
		Messages            []compactMessage            `json:"messages,omitempty"`
	}{
		Student:             input.Student.DisplayName(),
		Class:               input.Student.ClassName,
		School:              input.Student.Metadata.SchoolLabel,
		Year:                input.Year,
		Month:               int(input.Month),
		Language:            input.Language,
		HomeworkCount:       input.HomeworkCount,
		PriorMonthAvg:       input.PriorMonthAvg,
		PriorMonthlyReports: input.PriorMonthlyReports,
	}
	for _, ex := range input.Exams {
		subj := ex.Subject
		if ex.SubjectTranslated != "" && ex.SubjectTranslated != ex.Subject {
			subj = fmt.Sprintf("%s (%s)", ex.SubjectTranslated, ex.Subject)
		}
		verbal := ex.VerbalGradeTranslated
		if verbal == "" {
			verbal = ex.VerbalGradeRaw
		}
		payload.Exams = append(payload.Exams, compactExam{
			Date:         ex.Date,
			Subject:      subj,
			Name:         ex.Name,
			GradeRaw:     ex.GradeRaw,
			GradeNumeric: ex.GradeNumeric,
			ScorePct:     ex.ScorePct,
			Verbal:       truncate(verbal, 200),
		})
	}
	for _, ca := range input.CourseAssessments {
		subj := ca.SubjectName
		if ca.SubjectTranslated != "" && ca.SubjectTranslated != ca.SubjectName {
			subj = fmt.Sprintf("%s (%s)", ca.SubjectTranslated, ca.SubjectName)
		}
		payload.CourseAssessments = append(payload.CourseAssessments, compactCourse{
			Subject:       subj,
			CourseName:    ca.CourseName,
			CompletedDate: ca.CompletedDate,
			GradeRaw:      ca.GradeRaw,
			GradeNumeric:  ca.GradeNumeric,
			ScorePct:      ca.ScorePct,
		})
	}
	for _, ln := range input.LessonNotes {
		subj := ln.Subject
		if ln.SubjectTranslated != "" {
			subj = ln.SubjectTranslated
		}
		typ := ln.TypeLabel
		if ln.TypeLabelTranslated != "" {
			typ = ln.TypeLabelTranslated
		}
		note := ln.NoteTranslated
		if note == "" {
			note = ln.NoteRaw
		}
		payload.LessonNotes = append(payload.LessonNotes, compactNote{
			Date:        ln.Date,
			Subject:     subj,
			Type:        typ,
			Sentiment:   ln.Sentiment,
			Unexplained: ln.IsUnexplainedAbsence,
			Note:        truncate(note, 200),
		})
	}
	for _, m := range input.Messages {
		subj := m.TranslatedSubject
		if subj == "" {
			subj = m.Subject
		}
		sum := m.Summary
		if sum == "" {
			sum = truncate(m.BodyRaw, 220)
		}
		payload.Messages = append(payload.Messages, compactMessage{
			Date:        m.SentAt.Format("2006-01-02"),
			Sender:      m.SenderName,
			Subject:     truncate(subj, 140),
			Summary:     truncate(sum, 240),
			Urgency:     m.Urgency,
			Category:    m.Category,
			NeedsReply:  m.NeedsReply,
			NeedsAction: m.NeedsAction,
		})
	}

	dataJSON, _ := json.Marshal(payload)
	content, usage, err := c.chatJSON(ctx, cfg, model, sys, string(dataJSON), 8192)
	if err != nil {
		return nil, err
	}
	var out MonthlyReportOutput
	if err := json.Unmarshal([]byte(content), &out); err != nil {
		return nil, fmt.Errorf("parse monthly report JSON: %w", err)
	}
	out.RawJSON = content
	out.ModelUsed = model
	out.Usage = usage
	return &out, nil
}

func extractJSON(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		if idx := strings.Index(s, "\n"); idx >= 0 {
			s = s[idx+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
	}
	s = strings.TrimSpace(s)
	if start := strings.IndexByte(s, '{'); start >= 0 {
		if end := strings.LastIndexByte(s, '}'); end > start {
			return s[start : end+1]
		}
	}
	return s
}

func normalizeUrgency(u string) string {
	switch strings.ToUpper(strings.TrimSpace(u)) {
	case "CRITICAL", "HIGH", "NORMAL", "LOW":
		return strings.ToUpper(strings.TrimSpace(u))
	default:
		return "NORMAL"
	}
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
