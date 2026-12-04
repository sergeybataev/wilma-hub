package store

import (
	"context"
	"time"

	"github.com/sergeybataev/wilma-hub/internal/config"
	"github.com/sergeybataev/wilma-hub/internal/wilma"
)

// WilmaAccount is a configured Wilma login stored in the database (secrets by env-var name only).
type WilmaAccount struct {
	ID            string
	Label         string
	BaseURL       string
	Username      string
	PasswordEnv   string
	TOTPSecretEnv string
	MarkReadOnAck bool
	Enabled       bool
	UpdatedAt     time.Time
}

// StudentMetadata holds operator-supplied non-Wilma overrides for Home Assistant / transit widgets.
type StudentMetadata struct {
	Nickname       string `json:"nickname,omitempty"`
	SchoolLabel    string `json:"school_label,omitempty"`
	SchoolAddress  string `json:"school_address,omitempty"`
	CommuteTag     string `json:"commute_tag,omitempty"`
	GradeScaleHint string `json:"grade_scale_hint,omitempty"`
}

// Student represents an individual learner discovered under a Wilma Account.
type Student struct {
	ID            string
	AccountID     string
	StudentNumber string
	FullName      string
	ClassName     string
	Role          string
	Metadata      StudentMetadata
	Active        bool
	LastSeenAt    time.Time
}

// DisplayName returns Nickname if configured, otherwise FullName.
func (s Student) DisplayName() string {
	if s.Metadata.Nickname != "" {
		return s.Metadata.Nickname
	}
	return s.FullName
}

// DeliveryTarget configures a Telegram or Slack destination with its own language & routing.
type DeliveryTarget struct {
	ID                    string
	Kind                  string // "telegram" | "slack"
	Name                  string
	DestinationID         string
	TokenEnv              string
	Language              string
	AuthorizedUserIDs     []string
	StudentIDs            []string // empty = all students
	ReceiveDailyDigest    bool
	ReceiveUrgentAlerts   bool
	ReceiveMonthlyReports bool
	QuietHoursStart       string
	QuietHoursEnd         string
	InteractivePolling    bool
	Enabled               bool
	UpdatedAt             time.Time
}

// MatchesStudent returns true if target receives updates for studentID.
func (t DeliveryTarget) MatchesStudent(studentID string) bool {
	if len(t.StudentIDs) == 0 {
		return true
	}
	for _, id := range t.StudentIDs {
		if id == studentID {
			return true
		}
	}
	return false
}

// ScheduleLesson is a persisted lesson with optional translated subject.
type ScheduleLesson struct {
	StudentID         string
	Date              string
	DayOfWeek         int
	Start             string
	End               string
	Subject           string
	SubjectTranslated string
	SubjectCode       string
	Teacher           string
	TeacherCode       string
	Room              string
	GroupID           int64
	Cancelled         bool
}

// ScheduleOverride records a message-, bulletin-, or manually-derived exception to a Student's timetable on a date.
type ScheduleOverride struct {
	ID                string
	StudentID         string
	Date              string // YYYY-MM-DD
	SourceKind        string // "message" | "bulletin" | "manual"
	SourceID          string
	OverrideStartTime string // HH:MM or ""
	OverrideEndTime   string // HH:MM or ""
	NoSchool          bool
	LocationOverride  string
	Reason            string
	Confidence        float64
	Active            bool
}

// DayPlan is the derived operational view of a Student's school day.
type DayPlan struct {
	Student                Student
	Date                   string
	IsSchoolDay            bool
	FirstLessonStart       string
	LastLessonEnd          string
	NextLesson             *ScheduleLesson
	LessonCount            int
	Lessons                []ScheduleLesson
	UnackedActionableCount int
	HomeworkCount          int
	ExamsToday             []ExamView
	HasScheduleOverride    bool
	ScheduleOverrideReason string
	LocationOverride       string
	ScheduleOverrideSource string
}

// ExamView combines raw Wilma exam data with normalized score and optional translation.
type ExamView struct {
	ID                    string
	StudentID             string
	WilmaID               int64
	Date                  string
	Time                  string
	Name                  string
	NameTranslated        string
	Subject               string
	SubjectTranslated     string
	SubjectCode           string
	TopicRaw              string
	TopicTranslated       string
	Teacher               string
	GradeRaw              string
	GradeNumeric          *float64
	ScorePct              *float64
	GradeKind             string
	VerbalGradeRaw        string
	VerbalGradeTranslated string
	SeenDate              string
}

// CourseAssessment represents a persisted gradebook row.
type CourseAssessment struct {
	ID                string
	StudentID         string
	SubjectName       string
	SubjectTranslated string
	CourseName        string
	CourseCode        string
	Credits           string
	CompletedDate     string
	GradeRaw          string
	GradeNumeric      *float64
	ScorePct          *float64
	GradeKind         string
}

// HomeworkView combines raw homework with optional translation.
type HomeworkView struct {
	ID                 string
	StudentID          string
	Date               string
	Subject            string
	SubjectTranslated  string
	Teacher            string
	HomeworkRaw        string
	HomeworkTranslated string
}

// LessonNoteView combines raw lesson note with sentiment and optional translation.
type LessonNoteView struct {
	ID                   string
	StudentID            string
	Date                 string
	Start                string
	End                  string
	Subject              string
	SubjectTranslated    string
	TypeLabel            string
	TypeLabelTranslated  string
	TypeClass            string
	Teacher              string
	NoteRaw              string
	NoteTranslated       string
	Sentiment            string
	IsUnexplainedAbsence bool
	Acknowledged         bool
}

// MessageView combines a SchoolMessage with its translated fields for one language.
type MessageView struct {
	ID                string
	StudentID         string
	WilmaID           int64
	Folder            string
	SenderName        string
	SentAt            time.Time
	Subject           string
	TranslatedSubject string
	BodyRaw           string
	TranslatedBody    string
	Summary           string
	Urgency           string
	Category          string
	NeedsReply        bool
	NeedsAction       bool
	Deadline          string
	SuggestedReplyFI  string
	ActionItems       []string
	Acknowledged      bool
}

// BulletinView combines a Bulletin with its translated fields for one language.
type BulletinView struct {
	ID              string
	StudentID       string
	WilmaID         int64
	Title           string
	TranslatedTitle string
	Author          string
	PublishedAt     *time.Time
	BodyRaw         string
	TranslatedBody  string
	Summary         string
	Urgency         string
	NeedsAction     bool
	Deadline        string
	ActionItems     []string
	Acknowledged    bool
}

// DiffSummary summarizes new/changed records persisted by UpsertFetchResult.
type DiffSummary struct {
	NewMessages           int
	NewBulletins          int
	NewExams              int
	NewGrades             int
	NewLessonNotes        int
	NewHomework           int
	SameDayScheduleChange []ScheduleChangeEvent
}

// ScheduleChangeEvent reports a lesson added, time-shifted, or cancelled on the current day.
type ScheduleChangeEvent struct {
	StudentID string
	Date      string
	Detail    string
}

// TriageCandidate is an unscreened free-text School Message or Bulletin.
type TriageCandidate struct {
	ItemKind      string // "message" | "bulletin"
	ItemID        string
	StudentID     string
	StudentName   string
	ClassName     string
	Sender        string
	Title         string
	Body          string
	HasInvitation bool
	ContentHash   string
}

// ScreenResult is Stage 1 (decision) output persisted to the store.
type ScreenResult struct {
	ItemKind    string
	ItemID      string
	Important   bool
	Urgency     string // CRITICAL | HIGH | NORMAL | LOW
	Category    string
	NeedsReply  bool
	NeedsAction bool
	Confidence  float64
	Escalate    bool
	RawJSON     string
	ScreenedAt  time.Time
}

// AnalyzeCandidate is an item needing Stage 2 translation/analysis for one or more languages.
type AnalyzeCandidate struct {
	ItemKind         string // "message" | "bulletin" | "exam" | "homework" | "lesson_note"
	ItemID           string
	StudentID        string
	StudentName      string
	ClassName        string
	Sender           string
	SentDate         string // YYYY-MM-DD (weekday reference for relative dates like "tomorrow")
	Title            string
	Body             string
	ExtraContext     string
	ContentHash      string
	MissingLanguages []string
}

// ItemTranslation holds translated prose for one item and one language.
type ItemTranslation struct {
	ItemKind        string
	ItemID          string
	Language        string
	ContentHash     string
	TranslatedTitle string
	TranslatedBody  string
	Summary         string
	ActionItems     []string
	ModelUsed       string
	AnalyzedAt      time.Time
}

// AnalysisResult bundles Stage 2 multi-language translations and structured fields.
type AnalysisResult struct {
	ItemKind             string
	ItemID               string
	StudentID            string
	Urgency              string
	Category             string
	NeedsReply           bool
	NeedsAction          bool
	Deadline             string // YYYY-MM-DD or ""
	SuggestedReplyFI     string
	Sentiment            string // for lesson_note: positive|neutral|concern|absence
	IsUnexplainedAbsence *bool
	ScheduleOverrides    []ScheduleOverride
	Translations         []ItemTranslation
}

// TranslationCacheKey identifies a cached recurring label translation (subject or lesson note type).
type TranslationCacheKey struct {
	SourceText string
	Language   string
	Context    string // "subject" | "lesson_note_type" | "general"
}

// TranslationCacheEntry is a persisted entry in translation_cache.
type TranslationCacheEntry struct {
	Key            TranslationCacheKey
	TranslatedText string
	ModelUsed      string
}

// UrgentAlertItem represents an unsent high-priority event eligible for immediate push.
type UrgentAlertItem struct {
	ItemKind         string // "message" | "bulletin" | "lesson_note" | "exam"
	ItemID           string
	StudentID        string
	StudentName      string
	Urgency          string
	Title            string
	TitleByLang      map[string]string
	SummaryByLang    map[string]string
	Deadline         string
	SuggestedReplyFI string
}

// DigestPayload bundles one Student's items for a Daily Digest in one target language.
type DigestPayload struct {
	Student     Student
	Date        string
	Language    string
	Messages    []MessageView
	Bulletins   []BulletinView
	NewGrades   []ExamView
	UpcomingExams []ExamView
	Homework    []HomeworkView
	LessonNotes []LessonNoteView
	NextDayPlan *DayPlan
}

// DigestRun records a delivered Daily Digest.
type DigestRun struct {
	ID          string
	TargetID    string
	DigestDate  string
	Language    string
	ItemCount   int
	ExternalRef string
	SentAt      time.Time
	MessageIDs  []string
	BulletinIDs []string
	ExamIDs     []string
	HomeworkIDs []string
	NoteIDs     []string
}

// AcknowledgedItemInfo returns Wilma identifiers needed if mark_read_on_ack is enabled.
type AcknowledgedItemInfo struct {
	ItemKind       string
	ItemID         string
	AccountID      string
	StudentNumber  string
	WilmaMessageID int64
	AcknowledgedAt time.Time
}

// PriorMonthlySummary is a compact structured snapshot of an earlier MonthlyReport for longitudinal trend analysis.
type PriorMonthlySummary struct {
	Year                    int        `json:"year"`
	Month                   time.Month `json:"month"`
	OverallTrajectory       string     `json:"overall_trajectory,omitempty"`
	Strengths               []string   `json:"strengths,omitempty"`
	WatchOuts               []string   `json:"watch_outs,omitempty"`
	GuardianRecommendations []string   `json:"guardian_recommendations,omitempty"`
}

// MonthlyInput aggregates one calendar month of records for a Student's Thinking-model report.
type MonthlyInput struct {
	Student             Student
	Year                int
	Month               time.Month
	Language            string
	Exams               []ExamView
	CourseAssessments   []CourseAssessment
	LessonNotes         []LessonNoteView
	Messages            []MessageView
	HomeworkCount       int
	PriorMonthAvg       *float64
	PriorMonthlyReports []PriorMonthlySummary
}

// MonthlyReport is a persisted longitudinal Thinking-model report.
type MonthlyReport struct {
	ID             string
	StudentID      string
	Year           int
	Month          time.Month
	Language       string
	ModelUsed      string
	MarkdownBody   string
	StructuredJSON string
	DeliveredAt    *time.Time
	CreatedAt      time.Time
}

// DocumentArtifact tracks an exported PDF file.
type DocumentArtifact struct {
	ID           string
	StudentID    string
	SourceType   string
	SourceID     string
	Title        string
	FileName     string
	ContentType  string
	SHA256       string
	ExportedPath string
	ExportedAt   time.Time
}

// StudentGaugeSnapshot holds optional live school-state gauge values per Student.
type StudentGaugeSnapshot struct {
	StudentID              string
	StudentName            string
	UnreadMessages         int64
	UnackedActionable      int64
	UpcomingExams7d        int64
	UnexplainedAbsences30d int64
	LatestGradesBySubject  map[string]float64
}

// ServiceStatus summarizes database counts and last sync timestamp.
type ServiceStatus struct {
	ConfigVersion          int64
	AccountsCount          int
	StudentsCount          int
	TargetsCount           int
	PendingScreenCount     int
	PendingAnalyzeCount    int
	UnackedActionableCount int
	LastSyncAt             *time.Time
}

// SyncRun records one account sync execution.
type SyncRun struct {
	ID          string
	AccountID   string
	Profile     string
	Status      string
	SummaryJSON string
	StartedAt   time.Time
	FinishedAt  time.Time
}

// Store is the swappable persistence seam (PostgreSQL primary, SQLite drop-in).
// Schema migrations are intentionally excluded and managed via pressly/goose/v3.
type Store interface {
	SeedBootstrap(ctx context.Context, cfg config.BootstrapConfig, overwrite bool) error
	LoadConfig(ctx context.Context) (config.RuntimeConfig, int64, error)
	SaveRuntimeConfig(ctx context.Context, cfg config.RuntimeConfig) (int64, error)
	WatchConfig(ctx context.Context) (<-chan struct{}, func(), error)

	ListAccounts(ctx context.Context) ([]WilmaAccount, error)
	UpsertAccount(ctx context.Context, acct WilmaAccount) error
	UpsertStudents(ctx context.Context, accountID string, students []wilma.StudentInfo, overrides map[string]StudentMetadata) ([]Student, error)
	ListStudents(ctx context.Context) ([]Student, error)
	GetStudent(ctx context.Context, studentID string) (*Student, error)
	UpdateStudentMetadata(ctx context.Context, studentID string, meta StudentMetadata) error
	ListDeliveryTargets(ctx context.Context) ([]DeliveryTarget, error)
	UpsertDeliveryTarget(ctx context.Context, target DeliveryTarget) error

	UpsertFetchResult(ctx context.Context, studentID string, todayDate string, res *wilma.FetchResult) (*DiffSummary, error)
	UpsertScheduleOverride(ctx context.Context, ov ScheduleOverride) error
	ListScheduleOverrides(ctx context.Context, studentID string, fromDate, toDate string) ([]ScheduleOverride, error)
	RecordSyncRun(ctx context.Context, run SyncRun) error
	GetSchedule(ctx context.Context, studentID string, fromDate, toDate, language string) ([]ScheduleLesson, error)
	GetDayPlan(ctx context.Context, studentID string, date string, now time.Time, language string) (*DayPlan, error)
	ListUpcomingExams(ctx context.Context, studentID string, fromDate string, days int, language string) ([]ExamView, error)
	ListRecentGrades(ctx context.Context, studentID string, sinceDate string, language string) ([]ExamView, []CourseAssessment, error)
	ListLessonNotes(ctx context.Context, studentID string, fromDate, toDate, language string) ([]LessonNoteView, error)
	ListRecentMessages(ctx context.Context, studentID string, limit int, language string) ([]MessageView, error)
	ListRecentHomework(ctx context.Context, studentID string, limit int, language string) ([]HomeworkView, error)

	ListPendingScreen(ctx context.Context, limit int) ([]TriageCandidate, error)
	SaveScreenResult(ctx context.Context, res ScreenResult) error
	ListPendingAnalyze(ctx context.Context, languages []string, limit int) ([]AnalyzeCandidate, error)
	SaveAnalysisResult(ctx context.Context, res AnalysisResult) error
	ResetForReanalyze(ctx context.Context, kind string, sinceDate string, forceRescreen, forceReanalyze bool) error
	GetCachedTranslations(ctx context.Context, keys []TranslationCacheKey) (map[TranslationCacheKey]string, error)
	UpsertCachedTranslations(ctx context.Context, entries []TranslationCacheEntry) error
	ListUntranslatedLabels(ctx context.Context, languages []string) ([]TranslationCacheKey, error)

	ListPendingUrgentAlerts(ctx context.Context, cfg config.RuntimeConfig, languages []string) ([]UrgentAlertItem, error)
	MarkUrgentAlertSent(ctx context.Context, itemKind, itemID string, sentAt time.Time) error
	BuildDigestPayload(ctx context.Context, studentID string, date string, nextSchoolDay string, language string, includeAlreadySent bool) (*DigestPayload, error)
	MarkDigestSent(ctx context.Context, run DigestRun) error
	AcknowledgeItem(ctx context.Context, itemKind, itemID, actor string, at time.Time) (*AcknowledgedItemInfo, error)
	MarkMessageReadInWilma(ctx context.Context, messageID string, at time.Time) error

	BuildMonthlyInput(ctx context.Context, studentID string, year int, month time.Month, language string) (*MonthlyInput, error)
	SaveMonthlyReport(ctx context.Context, report MonthlyReport) error
	MarkMonthlyReportDelivered(ctx context.Context, reportID string, at time.Time) error
	ListMonthlyReports(ctx context.Context, studentID string, language string, limit int) ([]MonthlyReport, error)

	HasDocumentArtifact(ctx context.Context, studentID, sourceType, sourceID, sha256 string) (bool, error)
	RecordDocumentArtifact(ctx context.Context, doc DocumentArtifact) error

	GetDomainGaugeSnapshot(ctx context.Context) ([]StudentGaugeSnapshot, error)
	GetServiceStatus(ctx context.Context) (*ServiceStatus, error)
	Ping(ctx context.Context) error
	Close() error
}
