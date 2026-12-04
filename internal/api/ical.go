package api

import (
	"fmt"
	"strings"
	"time"

	"github.com/sergeybataev/wilma-hub/internal/store"
)

// RenderICal builds an RFC 5545 iCalendar feed combining a Student's translated Schedule Lessons and upcoming Exams.
func RenderICal(st store.Student, lessons []store.ScheduleLesson, exams []store.ExamView, tzName string) string {
	if tzName == "" {
		tzName = "Europe/Helsinki"
	}
	var b strings.Builder
	b.WriteString("BEGIN:VCALENDAR\r\n")
	b.WriteString("VERSION:2.0\r\n")
	b.WriteString("PRODID:-//wilma-hub//School Schedule//EN\r\n")
	b.WriteString("CALSCALE:GREGORIAN\r\n")
	fmt.Fprintf(&b, "X-WR-CALNAME:%s School\r\n", escapeICS(st.DisplayName()))
	fmt.Fprintf(&b, "X-WR-TIMEZONE:%s\r\n", escapeICS(tzName))

	stamp := time.Now().UTC().Format("20060102T150405Z")
	for _, l := range lessons {
		if l.Cancelled || len(l.Date) != 10 || len(l.Start) < 5 || len(l.End) < 5 {
			continue
		}
		subj := l.SubjectTranslated
		if subj == "" {
			subj = l.Subject
		}
		dt := strings.ReplaceAll(l.Date, "-", "")
		stT := strings.ReplaceAll(l.Start[:5], ":", "") + "00"
		enT := strings.ReplaceAll(l.End[:5], ":", "") + "00"
		b.WriteString("BEGIN:VEVENT\r\n")
		fmt.Fprintf(&b, "UID:lesson-%s-%s-%s-%d@wilma-hub\r\n", st.ID, dt, stT, l.GroupID)
		fmt.Fprintf(&b, "DTSTAMP:%s\r\n", stamp)
		fmt.Fprintf(&b, "DTSTART;TZID=%s:%sT%s\r\n", tzName, dt, stT)
		fmt.Fprintf(&b, "DTEND;TZID=%s:%sT%s\r\n", tzName, dt, enT)
		fmt.Fprintf(&b, "SUMMARY:%s\r\n", escapeICS(subj))
		if l.Room != "" {
			fmt.Fprintf(&b, "LOCATION:%s\r\n", escapeICS(l.Room))
		}
		var desc []string
		if l.Subject != "" && l.Subject != subj {
			desc = append(desc, "Original: "+l.Subject)
		}
		if l.Teacher != "" {
			desc = append(desc, "Teacher: "+l.Teacher)
		}
		if len(desc) > 0 {
			fmt.Fprintf(&b, "DESCRIPTION:%s\r\n", escapeICS(strings.Join(desc, "\n")))
		}
		b.WriteString("END:VEVENT\r\n")
	}

	for _, ex := range exams {
		if len(ex.Date) != 10 {
			continue
		}
		subj := ex.SubjectTranslated
		if subj == "" {
			subj = ex.Subject
		}
		dt := strings.ReplaceAll(ex.Date, "-", "")
		b.WriteString("BEGIN:VEVENT\r\n")
		fmt.Fprintf(&b, "UID:exam-%s@wilma-hub\r\n", ex.ID)
		fmt.Fprintf(&b, "DTSTAMP:%s\r\n", stamp)
		if len(ex.Time) >= 5 {
			stT := strings.ReplaceAll(ex.Time[:5], ":", "") + "00"
			fmt.Fprintf(&b, "DTSTART;TZID=%s:%sT%s\r\n", tzName, dt, stT)
		} else {
			fmt.Fprintf(&b, "DTSTART;VALUE=DATE:%s\r\n", dt)
		}
		fmt.Fprintf(&b, "SUMMARY:%s\r\n", escapeICS(fmt.Sprintf("Exam: %s — %s", subj, ex.Name)))
		topic := ex.TopicTranslated
		if topic == "" {
			topic = ex.TopicRaw
		}
		if topic != "" {
			fmt.Fprintf(&b, "DESCRIPTION:%s\r\n", escapeICS(topic))
		}
		b.WriteString("END:VEVENT\r\n")
	}

	b.WriteString("END:VCALENDAR\r\n")
	return b.String()
}

func escapeICS(s string) string {
	r := strings.NewReplacer("\\", "\\\\", ";", "\\;", ",", "\\,", "\r\n", "\\n", "\n", "\\n")
	return r.Replace(s)
}
