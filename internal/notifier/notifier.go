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

// RenderDigestHTML renders a DailyDigestMessage into clean Telegram-safe HTML (or plain text if escapeHTML=false).
func RenderDigestHTML(d DailyDigestMessage) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<b>Wilma Daily Digest — %s</b>\n", html.EscapeString(d.Date))

	for _, p := range d.Payloads {
		fmt.Fprintf(&b, "\n<b>%s</b>", html.EscapeString(p.Student.DisplayName()))
		if p.Student.ClassName != "" {
			fmt.Fprintf(&b, " (%s)", html.EscapeString(p.Student.ClassName))
		}
		b.WriteString("\n")

		// Next school day schedule
		if p.NextDayPlan != nil && (p.NextDayPlan.IsSchoolDay || p.NextDayPlan.HasScheduleOverride) {
			if p.NextDayPlan.HasScheduleOverride && !p.NextDayPlan.IsSchoolDay {
				fmt.Fprintf(&b, "Next school day (%s): <b>No school (override)</b> — %s\n",
					html.EscapeString(p.NextDayPlan.Date), html.EscapeString(p.NextDayPlan.ScheduleOverrideReason))
			} else {
				fmt.Fprintf(&b, "Next school day (%s): <b>%s–%s</b> (%d lessons)",
					html.EscapeString(p.NextDayPlan.Date),
					html.EscapeString(p.NextDayPlan.FirstLessonStart),
					html.EscapeString(p.NextDayPlan.LastLessonEnd),
					p.NextDayPlan.LessonCount)
				if p.NextDayPlan.HasScheduleOverride {
					fmt.Fprintf(&b, " [Schedule exception: %s]", html.EscapeString(p.NextDayPlan.ScheduleOverrideReason))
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
			b.WriteString("\n<b>Messages:</b>\n")
			for _, m := range p.Messages {
				title := m.TranslatedSubject
				if title == "" {
					title = m.Subject
				}
				badge := urgencyEmoji(m.Urgency)
				fmt.Fprintf(&b, "%s <b>%s</b> (%s)\n", badge, html.EscapeString(title), html.EscapeString(m.SenderName))
				if m.Summary != "" {
					fmt.Fprintf(&b, "  %s\n", html.EscapeString(m.Summary))
				}
				if m.Deadline != "" {
					fmt.Fprintf(&b, "  Deadline: <b>%s</b>\n", html.EscapeString(m.Deadline))
				}
				for _, act := range m.ActionItems {
					fmt.Fprintf(&b, "  • Action: %s\n", html.EscapeString(act))
				}
				if m.NeedsReply && m.SuggestedReplyFI != "" {
					fmt.Fprintf(&b, "  Draft reply (FI): <code>%s</code>\n", html.EscapeString(m.SuggestedReplyFI))
				}
			}
		}

		// Bulletins
		if len(p.Bulletins) > 0 {
			b.WriteString("\n<b>Bulletins:</b>\n")
			for _, bl := range p.Bulletins {
				title := bl.TranslatedTitle
				if title == "" {
					title = bl.Title
				}
				fmt.Fprintf(&b, "• <b>%s</b>\n", html.EscapeString(title))
				if bl.Summary != "" {
					fmt.Fprintf(&b, "  %s\n", html.EscapeString(bl.Summary))
				}
			}
		}

		// New Grades
		if len(p.NewGrades) > 0 {
			b.WriteString("\n<b>New Grades:</b>\n")
			for _, g := range p.NewGrades {
				subj := g.SubjectTranslated
				if subj == "" {
					subj = g.Subject
				}
				fmt.Fprintf(&b, "• %s — %s: <b>%s</b> (%s)\n", html.EscapeString(subj), html.EscapeString(g.Name), html.EscapeString(g.GradeRaw), html.EscapeString(g.Date))
				if g.VerbalGradeTranslated != "" {
					fmt.Fprintf(&b, "  %s\n", html.EscapeString(g.VerbalGradeTranslated))
				} else if g.VerbalGradeRaw != "" {
					fmt.Fprintf(&b, "  %s\n", html.EscapeString(g.VerbalGradeRaw))
				}
			}
		}

		// Upcoming Exams
		if len(p.UpcomingExams) > 0 {
			b.WriteString("\n<b>Upcoming Exams:</b>\n")
			for _, ex := range p.UpcomingExams {
				subj := ex.SubjectTranslated
				if subj == "" {
					subj = ex.Subject
				}
				when := ex.Date
				if ex.Time != "" {
					when += " " + ex.Time
				}
				fmt.Fprintf(&b, "• %s — %s (%s)\n", html.EscapeString(when), html.EscapeString(subj), html.EscapeString(ex.Name))
				if ex.TopicTranslated != "" {
					fmt.Fprintf(&b, "  Topic: %s\n", html.EscapeString(ex.TopicTranslated))
				}
			}
		}

		// Homework
		if len(p.Homework) > 0 {
			b.WriteString("\n<b>Homework:</b>\n")
			for _, hw := range p.Homework {
				subj := hw.SubjectTranslated
				if subj == "" {
					subj = hw.Subject
				}
				txt := hw.HomeworkTranslated
				if txt == "" {
					txt = hw.HomeworkRaw
				}
				fmt.Fprintf(&b, "• %s (%s): %s\n", html.EscapeString(subj), html.EscapeString(hw.Date), html.EscapeString(txt))
			}
		}

		// Lesson Notes
		if len(p.LessonNotes) > 0 {
			b.WriteString("\n<b>Lesson Notes:</b>\n")
			for _, ln := range p.LessonNotes {
				lbl := ln.TypeLabelTranslated
				if lbl == "" {
					lbl = ln.TypeLabel
				}
				subj := ln.SubjectTranslated
				if subj == "" {
					subj = ln.Subject
				}
				note := ln.NoteTranslated
				if note == "" {
					note = ln.NoteRaw
				}
				line := fmt.Sprintf("• %s %s %s — %s", ln.Date, ln.Start, subj, lbl)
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
	var b strings.Builder
	fmt.Fprintf(&b, "%s <b>[%s] %s</b>\n", urgencyEmoji(a.Urgency), html.EscapeString(a.Urgency), html.EscapeString(a.StudentName))
	fmt.Fprintf(&b, "<b>%s</b>\n", html.EscapeString(a.Title))
	if a.Summary != "" {
		fmt.Fprintf(&b, "\n%s\n", html.EscapeString(a.Summary))
	}
	if a.Deadline != "" {
		fmt.Fprintf(&b, "\nDeadline: <b>%s</b>\n", html.EscapeString(a.Deadline))
	}
	if a.SuggestedReplyFI != "" {
		fmt.Fprintf(&b, "\nDraft reply (FI):\n<code>%s</code>\n", html.EscapeString(a.SuggestedReplyFI))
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
