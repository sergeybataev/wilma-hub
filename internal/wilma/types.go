package wilma

import (
	"context"
	"time"
)

// SyncProfile controls how much history Fetch retrieves from Wilma.
type SyncProfile string

const (
	SyncProfileIncremental SyncProfile = "incremental"
	SyncProfileBackfill    SyncProfile = "backfill"
	SyncProfileCustom      SyncProfile = "custom"
)

// EntityKind identifies an individual Wilma data domain that can be fetched selectively.
type EntityKind string

const (
	EntitySchedule    EntityKind = "schedule"
	EntityMessages    EntityKind = "messages"
	EntityBulletins   EntityKind = "bulletins"
	EntityExams       EntityKind = "exams"
	EntityGradebook   EntityKind = "gradebook"
	EntityHomework    EntityKind = "homework"
	EntityLessonNotes EntityKind = "lesson_notes"
	EntityPrintouts   EntityKind = "printouts"
)

// AccountCredentials holds resolved runtime credentials for a Wilma Account.
type AccountCredentials struct {
	AccountID  string
	BaseURL    string
	Username   string
	Password   string
	TOTPSecret string
}

// FetchRequest configures a scoped read against a Student in Wilma.
type FetchRequest struct {
	Profile  SyncProfile
	Entities []EntityKind
	From     *time.Time
	To       *time.Time
	// MaxMessageBodies caps full-thread fetches per sync to keep incremental polls fast (0 = default).
	MaxMessageBodies int
	// MaxBulletinBodies caps full-bulletin fetches per sync (0 = default).
	MaxBulletinBodies int
}

// StudentInfo describes a Student discovered under a Wilma Account.
type StudentInfo struct {
	StudentNumber string
	Name          string
	ClassName     string
	Role          string // "guardian" | "student"
}

// ScheduleLesson represents one timed instructional session.
type ScheduleLesson struct {
	Date        string // YYYY-MM-DD
	DayOfWeek   int
	Start       string // HH:MM
	End         string // HH:MM
	Subject     string
	SubjectCode string
	Teacher     string
	TeacherCode string
	Room        string
	GroupID     int64
}

// MessageReply represents one reply in a School Message thread.
type MessageReply struct {
	ID         int64     `json:"id"`
	SentAt     time.Time `json:"sent_at"`
	SenderName string    `json:"sender_name"`
	Content    string    `json:"content"`
}

// InvitationSlot represents a bookable time slot in an Event Invitation.
type InvitationSlot struct {
	ID          string `json:"id"`
	Start       string `json:"start,omitempty"`
	End         string `json:"end,omitempty"`
	EnrollEnd   string `json:"enroll_end,omitempty"`
	Info        string `json:"info,omitempty"`
	Subject     string `json:"subject,omitempty"`
	Selected    bool   `json:"selected"`
	PeopleCount int    `json:"people_count"`
	MaxPeople   int    `json:"max_people"`
}

// Invitation captures Event Invitation (Tapahtumakutsu) metadata on a School Message.
type Invitation struct {
	MustApply bool             `json:"must_apply"`
	CanDecline bool            `json:"can_decline"`
	Declined  bool             `json:"declined"`
	Slots     []InvitationSlot `json:"slots,omitempty"`
}

// SchoolMessage represents a message and its thread replies.
type SchoolMessage struct {
	WilmaID    int64
	Folder     string
	Subject    string
	SenderName string
	SentAt     time.Time
	Unread     bool
	ReplyCount int
	Body       string
	Replies    []MessageReply
	Invitation *Invitation
}

// BulletinResource represents a link or file attached to a Bulletin.
type BulletinResource struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	URL         string `json:"url"`
	AuthContext string `json:"auth_context"` // "wilma" | "external"
	FileName    string `json:"file_name,omitempty"`
}

// Bulletin represents a school or class notice (Tiedote).
type Bulletin struct {
	WilmaID     int64
	Title       string
	Subtitle    string
	Author      string
	PublishedAt *time.Time
	Pinned      bool
	Archived    bool
	Body        string
	Resources   []BulletinResource
}

// Exam represents an upcoming or past exam (Koe) with optional grade & verbal feedback.
type Exam struct {
	WilmaID     int64
	Date        string // YYYY-MM-DD
	Time        string // HH:MM
	Name        string
	Subject     string
	SubjectCode string
	Topic       string
	Teacher     string
	Grade       string
	VerbalGrade string
	SeenDate    string // YYYY-MM-DD
}

// CourseAssessment represents a flattened row from Wilma's gradebook (Suoritukset).
type CourseAssessment struct {
	SubjectName   string
	CourseName    string
	CourseCode    string
	Credits       string
	CompletedDate string // YYYY-MM-DD
	Grade         string
}

// HomeworkItem represents a home study item (Läksy).
type HomeworkItem struct {
	Date        string // YYYY-MM-DD
	Subject     string
	SubjectCode string
	Teacher     string
	Homework    string
}

// LessonNote represents a classroom annotation (Tuntimerkintä).
type LessonNote struct {
	Date      string // YYYY-MM-DD
	Start     string // HH:MM
	End       string // HH:MM
	Subject   string
	TypeLabel string
	TypeClass string
	Teacher   string
	Note      string
}

// DocumentRef references a downloadable Bulletin attachment or Printout (Tuloste).
type DocumentRef struct {
	SourceType  string // "bulletin_attachment" | "printout"
	SourceID    string
	Title       string
	FileName    string
	URL         string
	AuthContext string // "wilma" | "external"
}

// DownloadedDocument holds downloaded binary bytes for a DocumentRef.
type DownloadedDocument struct {
	Ref         DocumentRef
	FileName    string
	ContentType string
	Data        []byte
}

// FetchResult contains the entities retrieved during a single Fetch call.
type FetchResult struct {
	StudentNumber     string
	ClassName         string
	IsBackfill        bool
	FetchedEntities   map[EntityKind]bool
	Schedule          []ScheduleLesson
	ScheduleFrom      string
	ScheduleTo        string
	Messages          []SchoolMessage
	Bulletins         []Bulletin
	Exams             []Exam
	CourseAssessments []CourseAssessment
	Homework          []HomeworkItem
	LessonNotes       []LessonNote
	Documents         []DocumentRef
	Warnings          []string
	FetchedAt         time.Time
}

// WilmaReader is the read-only seam used by background sync and backfill workers.
type WilmaReader interface {
	DiscoverStudents(ctx context.Context, acct AccountCredentials) ([]StudentInfo, error)
	Fetch(ctx context.Context, acct AccountCredentials, studentNumber string, req FetchRequest) (*FetchResult, error)
	DownloadDocument(ctx context.Context, acct AccountCredentials, studentNumber string, ref DocumentRef) (*DownloadedDocument, error)
}

// WilmaWriter is the separate, narrow opt-in write seam invoked only on explicit guardian Ack.
type WilmaWriter interface {
	MarkMessageRead(ctx context.Context, acct AccountCredentials, studentNumber string, messageID int64) error
}
