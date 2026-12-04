package notifier

import (
	"context"
	"fmt"
	"html"
	"strings"
	"time"

	"github.com/sergeybataev/wilma-hub/internal/store"
)

// ExternalMessageRef identifies a delivered message in Telegram or Slack.
type ExternalMessageRef struct {
	Channel   string
	MessageID string
}

// UrgentAlertMessage is an immediate out-of-band notification.
type UrgentAlertMessage struct {
	ItemKind         string
	ItemID           string
	StudentName      string
	Urgency          string
	Title            string
	TitleTranslated  string
	Summary          string
	Deadline         string
	SuggestedReplyFI string
	Language         string
}

// DailyDigestMessage bundles all Student sections for one Delivery Target in its target language.
type DailyDigestMessage struct {
	Date     string
	Language string
	Payloads []store.DigestPayload
}

// MonthlyReportMessage is one Student's longitudinal Thinking-model report.
type MonthlyReportMessage struct {
	StudentName  string
	Year         int
	Month        time.Month
	Language     string
	ModelUsed    string
	MarkdownBody string
}

// CommandHandler handles read-only slash commands and [Ack / Done] interactions from Telegram/Slack.
type CommandHandler interface {
	HandleCommand(ctx context.Context, target store.DeliveryTarget, userID, command, args string) (string, error)
	HandleAck(ctx context.Context, target store.DeliveryTarget, userID, itemKind, itemID string) (string, error)
}

// Notifier is the channel-agnostic delivery seam (Telegram, Slack, fake for tests).
type Notifier interface {
	Kind() string
	SendUrgentAlert(ctx context.Context, target store.DeliveryTarget, alert UrgentAlertMessage) (ExternalMessageRef, error)
	SendDailyDigest(ctx context.Context, target store.DeliveryTarget, digest DailyDigestMessage) (ExternalMessageRef, error)
	SendMonthlyReport(ctx context.Context, target store.DeliveryTarget, report MonthlyReportMessage) (ExternalMessageRef, error)
	StartInteractive(ctx context.Context, targets []store.DeliveryTarget, handler CommandHandler) error
}

type digestLabels struct {
	DigestTitle    string
	NextSchoolDay  string
	NoSchool       string
	LessonsWord    string
	SchedException string
	Messages       string
	Bulletins      string
	NewGrades      string
	UpcomingExams  string
	Topic          string
	Homework       string
	LessonNotes    string
	Deadline       string
	Action         string
	DraftReply     string
}

func labelsForLang(lang string) digestLabels {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru":
		return digestLabels{
			DigestTitle:    "Дайджест Wilma",
			NextSchoolDay:  "Следующий учебный день",
			NoSchool:       "Уроков нет (изменение)",
			LessonsWord:    "ур.",
			SchedException: "Изменение расписания",
			Messages:       "Сообщения",
			Bulletins:      "Объявления",
			NewGrades:      "Новые оценки",
			UpcomingExams:  "Ближайшие контрольные",
			Topic:          "Тема",
			Homework:       "Домашние задания",
			LessonNotes:    "Заметки с уроков",
			Deadline:       "Срок",
			Action:         "Действие",
			DraftReply:     "Черновик ответа (FI)",
		}
	default:
		return digestLabels{
			DigestTitle:    "Wilma Daily Digest",
			NextSchoolDay:  "Next school day",
			NoSchool:       "No school (override)",
			LessonsWord:    "lessons",
			SchedException: "Schedule exception",
			Messages:       "Messages",
			Bulletins:      "Bulletins",
			NewGrades:      "New Grades",
			UpcomingExams:  "Upcoming Exams",
			Topic:          "Topic",
			Homework:       "Homework",
			LessonNotes:    "Lesson Notes",
			Deadline:       "Deadline",
			Action:         "Action",
			DraftReply:     "Draft reply (FI)",
		}
	}
}

// withOriginal formats a translated text followed by the original Finnish text in parentheses:
// "Translation (Original)". Returns whichever is non-empty if the other is blank or identical.
func withOriginal(translated, original string) string {
	t := strings.TrimSpace(translated)
	o := strings.TrimSpace(original)
	if t == "" {
		return o
	}
	if o == "" || strings.EqualFold(t, o) || strings.Contains(t, "("+o+")") {
		return t
	}
	return fmt.Sprintf("%s (%s)", t, o)
}

// RenderDigestHTML renders a DailyDigestMessage into clean Telegram-safe HTML.
func RenderDigestHTML(d DailyDigestMessage) string {
	lbl := labelsForLang(d.Language)
	var b strings.Builder
	fmt.Fprintf(&b, "<b>%s — %s</b>\n", html.EscapeString(lbl.DigestTitle), html.EscapeString(d.Date))

	for _, p := range d.Payloads {
		fmt.Fprintf(&b, "\n<b>%s</b>", html.EscapeString(p.Student.DisplayName()))
		if p.Student.ClassName != "" {
			fmt.Fprintf(&b, " (%s)", html.EscapeString(p.Student.ClassName))
		}
		b.WriteString("\n")

		// Next school day schedule
		if p.NextDayPlan != nil && (p.NextDayPlan.IsSchoolDay || p.NextDayPlan.HasScheduleOverride) {
			if p.NextDayPlan.HasScheduleOverride && !p.NextDayPlan.IsSchoolDay {
				fmt.Fprintf(&b, "%s (%s): <b>%s</b> — %s\n",
					html.EscapeString(lbl.NextSchoolDay),
					html.EscapeString(p.NextDayPlan.Date),
					html.EscapeString(lbl.NoSchool),
					html.EscapeString(p.NextDayPlan.ScheduleOverrideReason))
			} else {
				fmt.Fprintf(&b, "%s (%s): <b>%s–%s</b> (%d %s)",
					html.EscapeString(lbl.NextSchoolDay),
					html.EscapeString(p.NextDayPlan.Date),
					html.EscapeString(p.NextDayPlan.FirstLessonStart),
					html.EscapeString(p.NextDayPlan.LastLessonEnd),
					p.NextDayPlan.LessonCount,
					html.EscapeString(lbl.LessonsWord))
				if p.NextDayPlan.HasScheduleOverride {
					fmt.Fprintf(&b, " [%s: %s]", html.EscapeString(lbl.SchedException), html.EscapeString(p.NextDayPlan.ScheduleOverrideReason))
				}
				if p.NextDayPlan.LocationOverride != "" {
					fmt.Fprintf(&b, " @ %s", html.EscapeString(p.NextDayPlan.LocationOverride))
				}
				b.WriteString("\n")
			}
			var subjList []string
			for _, l := range p.NextDayPlan.Lessons {
				if l.Cancelled {
					continue
				}
				subj := l.SubjectTranslated
				if subj == "" {
					subj = l.Subject
				}
				entry := fmt.Sprintf("%s %s", l.Start, subj)
				if l.Room != "" {
					entry += " [" + l.Room + "]"
				}
				subjList = append(subjList, entry)
			}
			if len(subjList) > 0 {
				fmt.Fprintf(&b, "  %s\n", html.EscapeString(strings.Join(subjList, " • ")))
			}
		}

		// Messages
		if len(p.Messages) > 0 {
			fmt.Fprintf(&b, "\n<b>%s:</b>\n", html.EscapeString(lbl.Messages))
			for _, m := range p.Messages {
				title := withOriginal(m.TranslatedSubject, m.Subject)
				badge := urgencyEmoji(m.Urgency)
				if m.SenderName != "" {
					fmt.Fprintf(&b, "%s <b>%s</b> — %s\n", badge, html.EscapeString(title), html.EscapeString(m.SenderName))
				} else {
					fmt.Fprintf(&b, "%s <b>%s</b>\n", badge, html.EscapeString(title))
				}
				if m.Summary != "" {
					fmt.Fprintf(&b, "  %s\n", html.EscapeString(m.Summary))
				}
				if m.Deadline != "" {
					fmt.Fprintf(&b, "  %s: <b>%s</b>\n", html.EscapeString(lbl.Deadline), html.EscapeString(m.Deadline))
				}
				for _, act := range m.ActionItems {
					fmt.Fprintf(&b, "  • %s: %s\n", html.EscapeString(lbl.Action), html.EscapeString(act))
				}
				if m.NeedsReply && m.SuggestedReplyFI != "" {
					fmt.Fprintf(&b, "  %s: <code>%s</code>\n", html.EscapeString(lbl.DraftReply), html.EscapeString(m.SuggestedReplyFI))
				}
			}
		}

		// Bulletins
		if len(p.Bulletins) > 0 {
			fmt.Fprintf(&b, "\n<b>%s:</b>\n", html.EscapeString(lbl.Bulletins))
			for _, bl := range p.Bulletins {
				title := withOriginal(bl.TranslatedTitle, bl.Title)
				fmt.Fprintf(&b, "• <b>%s</b>\n", html.EscapeString(title))
				if bl.Summary != "" {
					fmt.Fprintf(&b, "  %s\n", html.EscapeString(bl.Summary))
				}
			}
		}

		// New Grades
		if len(p.NewGrades) > 0 {
			fmt.Fprintf(&b, "\n<b>%s:</b>\n", html.EscapeString(lbl.NewGrades))
			for _, g := range p.NewGrades {
				subj := withOriginal(g.SubjectTranslated, g.Subject)
				examName := withOriginal(g.NameTranslated, g.Name)
				if examName != "" {
					fmt.Fprintf(&b, "• %s — %s: <b>%s</b> [%s]\n", html.EscapeString(subj), html.EscapeString(examName), html.EscapeString(g.GradeRaw), html.EscapeString(g.Date))
				} else {
					fmt.Fprintf(&b, "• %s: <b>%s</b> [%s]\n", html.EscapeString(subj), html.EscapeString(g.GradeRaw), html.EscapeString(g.Date))
				}
				verbal := withOriginal(g.VerbalGradeTranslated, g.VerbalGradeRaw)
				if verbal != "" {
					fmt.Fprintf(&b, "  %s\n", html.EscapeString(verbal))
				}
			}
		}

		// Upcoming Exams
		if len(p.UpcomingExams) > 0 {
			fmt.Fprintf(&b, "\n<b>%s:</b>\n", html.EscapeString(lbl.UpcomingExams))
			for _, ex := range p.UpcomingExams {
				subj := withOriginal(ex.SubjectTranslated, ex.Subject)
				examName := withOriginal(ex.NameTranslated, ex.Name)
				when := ex.Date
				if ex.Time != "" {
					when += " " + ex.Time
				}
				if examName != "" {
					fmt.Fprintf(&b, "• %s — %s — %s\n", html.EscapeString(when), html.EscapeString(subj), html.EscapeString(examName))
				} else {
					fmt.Fprintf(&b, "• %s — %s\n", html.EscapeString(when), html.EscapeString(subj))
				}
				topic := withOriginal(ex.TopicTranslated, ex.TopicRaw)
				if topic != "" {
					fmt.Fprintf(&b, "  %s: %s\n", html.EscapeString(lbl.Topic), html.EscapeString(topic))
				}
			}
		}

		// Homework
		if len(p.Homework) > 0 {
			var hwLines []string
			for _, hw := range p.Homework {
				raw := strings.TrimSpace(hw.HomeworkRaw)
				if raw == "" || raw == "-" {
					continue
				}
				subj := withOriginal(hw.SubjectTranslated, hw.Subject)
				txt := withOriginal(hw.HomeworkTranslated, raw)
				hwLines = append(hwLines, fmt.Sprintf("• %s [%s]: %s\n", html.EscapeString(subj), html.EscapeString(hw.Date), html.EscapeString(txt)))
			}
			if len(hwLines) > 0 {
				fmt.Fprintf(&b, "\n<b>%s:</b>\n", html.EscapeString(lbl.Homework))
				for _, line := range hwLines {
					b.WriteString(line)
				}
			}
		}

		// Lesson Notes
		if len(p.LessonNotes) > 0 {
			fmt.Fprintf(&b, "\n<b>%s:</b>\n", html.EscapeString(lbl.LessonNotes))
			for _, ln := range p.LessonNotes {
				noteType := withOriginal(ln.TypeLabelTranslated, ln.TypeLabel)
				subj := withOriginal(ln.SubjectTranslated, ln.Subject)
				note := withOriginal(ln.NoteTranslated, ln.NoteRaw)
				line := fmt.Sprintf("• %s %s %s — %s", ln.Date, ln.Start, subj, noteType)
				if note != "" {
					line += ": " + note
				}
				fmt.Fprintf(&b, "%s\n", html.EscapeString(line))
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// RenderUrgentAlertHTML formats an UrgentAlertMessage for Telegram HTML.
func RenderUrgentAlertHTML(a UrgentAlertMessage) string {
	lbl := labelsForLang(a.Language)
	var b strings.Builder
	fmt.Fprintf(&b, "%s <b>[%s] %s</b>\n", urgencyEmoji(a.Urgency), html.EscapeString(a.Urgency), html.EscapeString(a.StudentName))
	fmt.Fprintf(&b, "<b>%s</b>\n", html.EscapeString(withOriginal(a.TitleTranslated, a.Title)))
	if a.Summary != "" {
		fmt.Fprintf(&b, "\n%s\n", html.EscapeString(a.Summary))
	}
	if a.Deadline != "" {
		fmt.Fprintf(&b, "\n%s: <b>%s</b>\n", html.EscapeString(lbl.Deadline), html.EscapeString(a.Deadline))
	}
	if a.SuggestedReplyFI != "" {
		fmt.Fprintf(&b, "\n%s:\n<code>%s</code>\n", html.EscapeString(lbl.DraftReply), html.EscapeString(a.SuggestedReplyFI))
	}
	return strings.TrimSpace(b.String())
}

// ChunkText splits long text cleanly on line boundaries under maxLen bytes.
func ChunkText(text string, maxLen int) []string {
	if maxLen <= 0 || len(text) <= maxLen {
		return []string{text}
	}
	var chunks []string
	var cur strings.Builder
	for _, line := range strings.Split(text, "\n") {
		if cur.Len() > 0 && cur.Len()+len(line)+1 > maxLen {
			chunks = append(chunks, cur.String())
			cur.Reset()
		}
		if len(line) > maxLen {
			for len(line) > maxLen {
				chunks = append(chunks, line[:maxLen])
				line = line[maxLen:]
			}
		}
		if cur.Len() > 0 {
			cur.WriteByte('\n')
		}
		cur.WriteString(line)
	}
	if cur.Len() > 0 {
		chunks = append(chunks, cur.String())
	}
	return chunks
}

func urgencyEmoji(u string) string {
	switch strings.ToUpper(u) {
	case "CRITICAL":
		return "🚨"
	case "HIGH":
		return "⚡"
	default:
		return "ℹ️"
	}
}
