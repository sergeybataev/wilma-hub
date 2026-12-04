package wilma

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
)

var (
	reStudentHref  = regexp.MustCompile(`/!(\d+)(?:/|$)`)
	reFinnishDate  = regexp.MustCompile(`(\d{1,2})\.(\d{1,2})\.(\d{4})`)
	reShortFiDate  = regexp.MustCompile(`^(\d{1,2})\.(\d{1,2})\.$`)
	reClockTime    = regexp.MustCompile(`(?i)klo\s*(\d{1,2})[:.](\d{2})`)
	reISOStart     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}`)
	reAttClass     = regexp.MustCompile(`\bat-tp(?:\d+|-other)\b`)
	reAttLegend    = regexp.MustCompile(`\bat-tp\d+\b`)
	reLevelClass   = regexp.MustCompile(`\blevel(\d+)\b`)
	reCourseCode   = regexp.MustCompile(`^([A-ZÅÄÖ0-9]+_[A-Za-zÅÄÖåäö0-9.]*)\s+(.*)$`)
	rePrintoutHref = regexp.MustCompile(`^(?:https?://[^/]+)?(/(?:![^/]+/)?printouts/(\d+)\.pdf)(?:[?#].*)?$`)
	reNewsID       = regexp.MustCompile(`/news/(\d+)`)
	rePublished    = regexp.MustCompile(`(?i)(?:julkaistu|publicerad|published)\s*:?\s*(\d{1,2}\.\d{1,2}\.(?:\d{4})?)`)
	reSpaces       = regexp.MustCompile(`[ \t]+`)
	reMultiNL      = regexp.MustCompile(`\n{3,}`)
)

type overviewPayload struct {
	Schedule      []ScheduleLesson
	UpcomingExams []Exam
	GradedExams   []Exam
	Homework      []HomeworkItem
}

func parseLoginFormFields(htmlStr string) map[string]string {
	out := make(map[string]string)
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
	if err != nil {
		return out
	}
	doc.Find("form input[name]").Each(func(_ int, s *goquery.Selection) {
		typ, _ := s.Attr("type")
		if strings.EqualFold(typ, "hidden") {
			name, _ := s.Attr("name")
			val, _ := s.Attr("value")
			if name != "" {
				out[name] = val
			}
		}
	})
	return out
}

func parseStudentsFromRolesJSON(body []byte) []StudentInfo {
	var raw any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil
	}
	var roles []any
	switch v := raw.(type) {
	case []any:
		roles = v
	case map[string]any:
		if p, ok := v["payload"].([]any); ok {
			roles = p
		} else if p, ok := v["Payload"].([]any); ok {
			roles = p
		}
	}
	seen := make(map[string]bool)
	var out []StudentInfo
	for _, item := range roles {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		typ := strings.ToLower(fmt.Sprint(firstMapVal(m, "Type", "type", "RoleType", "roleType")))
		if typ == "passwd" || typ == "7" {
			continue
		}
		slug := strings.TrimSpace(fmt.Sprint(firstMapVal(m, "slug", "Slug")))
		num := extractStudentNumber(slug)
		if num == "" || seen[num] {
			continue
		}
		seen[num] = true
		name := strings.TrimSpace(fmt.Sprint(firstMapVal(m, "Name", "name", "Caption", "caption")))
		if name == "" || name == "<nil>" {
			name = num
		}
		role := "guardian"
		if typ == "student" {
			role = "student"
		}
		out = append(out, StudentInfo{
			StudentNumber: num,
			Name:          name,
			Role:          role,
		})
	}
	return out
}

func parseStudentsFromHomeHTML(htmlStr, pageURL string) []StudentInfo {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
	if err != nil {
		return nil
	}
	nav := map[string]bool{
		"messages": true, "viestit": true, "schedule": true, "lukujärjestys": true,
		"gradebook": true, "assessments": true, "exams": true, "attendance": true,
		"poissaolot": true, "printouts": true, "news": true,
	}
	byNum := make(map[string]StudentInfo)
	var order []string
	doc.Find("a[href]").Each(func(_ int, s *goquery.Selection) {
		href, _ := s.Attr("href")
		num := extractStudentNumber(href)
		if num == "" {
			return
		}
		if _, exists := byNum[num]; !exists {
			byNum[num] = StudentInfo{StudentNumber: num, Name: num, Role: "guardian"}
			order = append(order, num)
		}
		clone := s.Clone()
		clone.Find("small, span.lem").Remove()
		txt := compactText(clone.Text())
		if txt == "" {
			return
		}
		for _, w := range strings.Fields(strings.ToLower(txt)) {
			if nav[strings.Trim(w, "()")] {
				return
			}
		}
		if byNum[num].Name == num {
			st := byNum[num]
			st.Name = txt
			byNum[num] = st
		}
	})
	if len(order) == 0 {
		if num := extractStudentNumber(pageURL); num != "" {
			return []StudentInfo{{StudentNumber: num, Name: num, Role: "guardian"}}
		}
	}
	out := make([]StudentInfo, 0, len(order))
	for _, num := range order {
		out = append(out, byNum[num])
	}
	return out
}

func parseStudentClassHTML(htmlStr string) string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
	if err != nil {
		return ""
	}
	// Typical Wilma front page shows class code in subtitle or .lem / small next to student name.
	if txt := compactText(doc.Find("span.lem, .student-class").First().Text()); txt != "" {
		return txt
	}
	return ""
}

func extractStudentNumber(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || s == "<nil>" {
		return ""
	}
	if _, err := strconv.Atoi(s); err == nil {
		return s
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	if m := reStudentHref.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

func parseOverviewJSON(body []byte, today time.Time) *overviewPayload {
	var raw struct {
		Schedule []struct {
			Day       int      `json:"Day"`
			Start     string   `json:"Start"`
			End       string   `json:"End"`
			DateArray []string `json:"DateArray"`
			Groups    []struct {
				ID           int64  `json:"Id"`
				Caption      string `json:"Caption"`
				ShortCaption string `json:"ShortCaption"`
				FullCaption  string `json:"FullCaption"`
				Teachers     []struct {
					Caption     string `json:"Caption"`
					LongCaption string `json:"LongCaption"`
				} `json:"Teachers"`
			} `json:"Groups"`
		} `json:"Schedule"`
		Groups []struct {
			CourseName string `json:"CourseName"`
			CourseCode string `json:"CourseCode"`
			Teachers   []struct {
				TeacherName string `json:"TeacherName"`
				TeacherCode string `json:"TeacherCode"`
			} `json:"Teachers"`
			Exams []struct {
				ID      int64  `json:"Id"`
				Date    string `json:"Date"`
				Caption string `json:"Caption"`
				Name    string `json:"Name"`
				Topic   string `json:"Topic"`
				Grade   any    `json:"Grade"`
			} `json:"Exams"`
			Homework []struct {
				Date     string `json:"Date"`
				Homework string `json:"Homework"`
			} `json:"Homework"`
		} `json:"Groups"`
		Exams []struct {
			ExamID      int64  `json:"ExamId"`
			ID          int64  `json:"Id"`
			Date        string `json:"Date"`
			Name        string `json:"Name"`
			CourseTitle string `json:"CourseTitle"`
			Course      string `json:"Course"`
			Grade       any    `json:"Grade"`
			Info        string `json:"Info"`
			ExamSeen    string `json:"ExamSeen"`
			Teachers    []struct {
				TeacherName string `json:"TeacherName"`
				TeacherCode string `json:"TeacherCode"`
			} `json:"Teachers"`
		} `json:"Exams"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return &overviewPayload{}
	}
	out := &overviewPayload{}
	todayStr := today.Format("2006-01-02")

	for _, entry := range raw.Schedule {
		for _, dt := range entry.DateArray {
			iso := parseFinnishDateStr(dt)
			if iso == "" {
				continue
			}
			for _, g := range entry.Groups {
				var teacher, tCode string
				if len(g.Teachers) > 0 {
					teacher = g.Teachers[0].LongCaption
					tCode = g.Teachers[0].Caption
				}
				out.Schedule = append(out.Schedule, ScheduleLesson{
					Date:        iso,
					DayOfWeek:   entry.Day,
					Start:       entry.Start,
					End:         entry.End,
					Subject:     firstNonEmpty(g.FullCaption, g.Caption),
					SubjectCode: g.ShortCaption,
					Teacher:     teacher,
					TeacherCode: tCode,
					GroupID:     g.ID,
				})
			}
		}
	}
	sortLessons(out.Schedule)

	for _, g := range raw.Groups {
		var teacher string
		if len(g.Teachers) > 0 {
			teacher = g.Teachers[0].TeacherName
		}
		for _, ex := range g.Exams {
			gradeStr := strings.TrimSpace(anyToString(ex.Grade))
			if gradeStr != "" {
				continue
			}
			iso := parseFinnishDateStr(ex.Date)
			if iso == "" || iso < todayStr {
				continue
			}
			out.UpcomingExams = append(out.UpcomingExams, Exam{
				WilmaID:     ex.ID,
				Date:        iso,
				Name:        firstNonEmpty(ex.Caption, ex.Name),
				Subject:     g.CourseName,
				SubjectCode: g.CourseCode,
				Topic:       strings.TrimSpace(ex.Topic),
				Teacher:     teacher,
			})
		}
		for _, hw := range g.Homework {
			txt := strings.TrimSpace(strings.ReplaceAll(hw.Homework, "\r\n", "\n"))
			if txt == "" {
				continue
			}
			out.Homework = append(out.Homework, HomeworkItem{
				Date:        parseFinnishDateStr(hw.Date),
				Subject:     g.CourseName,
				SubjectCode: g.CourseCode,
				Teacher:     teacher,
				Homework:    txt,
			})
		}
	}

	for _, ex := range raw.Exams {
		gradeStr := strings.TrimSpace(anyToString(ex.Grade))
		if gradeStr == "" {
			continue
		}
		iso := parseFinnishDateStr(ex.Date)
		if iso == "" {
			continue
		}
		id := ex.ExamID
		if id == 0 {
			id = ex.ID
		}
		var teacher string
		if len(ex.Teachers) > 0 {
			teacher = ex.Teachers[0].TeacherName
		}
		code := ""
		if parts := strings.Fields(ex.Course); len(parts) > 0 {
			code = parts[0]
		}
		seen := ""
		if m := reISOStart.FindString(ex.ExamSeen); m != "" {
			seen = m
		}
		out.GradedExams = append(out.GradedExams, Exam{
			WilmaID:     id,
			Date:        iso,
			Name:        strings.TrimSpace(ex.Name),
			Subject:     strings.TrimSpace(ex.CourseTitle),
			SubjectCode: code,
			Topic:       strings.TrimSpace(ex.Info),
			Teacher:     teacher,
			Grade:       gradeStr,
			SeenDate:    seen,
		})
	}
	return out
}

func parseTimetableJSON(body []byte, fromStr, toStr string) []ScheduleLesson {
	var wrapper struct {
		Payload []struct {
			StartAt string   `json:"startAt"`
			EndsAt  string   `json:"endsAt"`
			Dates   []string `json:"dates"`
			Modules []struct {
				ID         int64  `json:"id"`
				Caption    string `json:"caption"`
				CourseName string `json:"courseName"`
				Teachers   []struct {
					Firstname    string `json:"firstname"`
					Lastname     string `json:"lastname"`
					Abbreviation string `json:"abbreviation"`
				} `json:"teachers"`
				Rooms []struct {
					Abbreviation string `json:"abbreviation"`
					Caption      string `json:"caption"`
				} `json:"rooms"`
			} `json:"modules"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(body, &wrapper); err != nil {
		return nil
	}
	var out []ScheduleLesson
	for _, l := range wrapper.Payload {
		start := slicePrefix(l.StartAt, 5)
		end := slicePrefix(l.EndsAt, 5)
		for _, rawDt := range l.Dates {
			dt := slicePrefix(rawDt, 10)
			if len(dt) != 10 || (fromStr != "" && dt < fromStr) || (toStr != "" && dt > toStr) {
				continue
			}
			parsed, err := time.Parse("2006-01-02", dt)
			if err != nil {
				continue
			}
			for _, m := range l.Modules {
				caption := strings.TrimSpace(m.Caption)
				subj := firstNonEmpty(strings.TrimSpace(m.CourseName), caption)
				var tNames, tCodes, rooms []string
				for _, t := range m.Teachers {
					name := strings.TrimSpace(t.Lastname + " " + t.Firstname)
					if name != "" {
						tNames = append(tNames, name)
					}
					if strings.TrimSpace(t.Abbreviation) != "" {
						tCodes = append(tCodes, strings.TrimSpace(t.Abbreviation))
					}
				}
				for _, r := range m.Rooms {
					if rn := firstNonEmpty(strings.TrimSpace(r.Abbreviation), strings.TrimSpace(r.Caption)); rn != "" {
						rooms = append(rooms, rn)
					}
				}
				subjCode := ""
				if fields := strings.Fields(caption); len(fields) > 0 {
					subjCode = fields[0]
				}
				out = append(out, ScheduleLesson{
					Date:        dt,
					DayOfWeek:   int(parsed.Weekday()),
					Start:       start,
					End:         end,
					Subject:     subj,
					SubjectCode: subjCode,
					Teacher:     strings.Join(tNames, ", "),
					TeacherCode: strings.Join(tCodes, ", "),
					Room:        strings.Join(rooms, ", "),
					GroupID:     m.ID,
				})
			}
		}
	}
	sortLessons(out)
	return out
}

func parseExamsCalendarHTML(htmlStr string) []Exam {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
	if err != nil {
		return nil
	}
	var out []Exam
	doc.Find("div.table-responsive.margin-bottom").Each(func(_ int, block *goquery.Selection) {
		table := block.Find("table.table-grey").First()
		rows := table.Find("tr")
		if rows.Length() == 0 {
			return
		}
		firstCells := rows.Eq(0).Find("td")
		if firstCells.Length() < 2 {
			return
		}
		dateText := compactText(firstCells.Eq(0).Text())
		iso := parseFinnishDateStr(dateText)
		if iso == "" {
			return
		}
		examTime := ""
		if m := reClockTime.FindStringSubmatch(dateText); m != nil {
			examTime = fmt.Sprintf("%02s:%s", m[1], m[2])
			if len(m[1]) == 1 {
				examTime = "0" + m[1] + ":" + m[2]
			}
		}
		subjDesc := compactText(firstCells.Eq(1).Text())
		subject := subjDesc
		name := ""
		if idx := strings.Index(subjDesc, ":"); idx >= 0 {
			name = strings.TrimSpace(subjDesc[:idx])
			subject = strings.TrimSpace(subjDesc[idx+1:])
		}
		var teacher, notes string
		rows.Slice(1, rows.Length()).Each(func(_ int, row *goquery.Selection) {
			hdr := strings.ToLower(compactText(row.Find("th").First().Text()))
			td := row.Find("td").First()
			if strings.Contains(hdr, "opettaja") {
				var names []string
				td.Find("a.profile-link").Each(func(_ int, a *goquery.Selection) {
					if t := compactText(a.Text()); t != "" {
						names = append(names, t)
					}
				})
				if len(names) > 0 {
					teacher = strings.Join(names, ", ")
				} else {
					teacher = compactText(td.Text())
				}
			} else if strings.Contains(hdr, "lisätiedot") || strings.Contains(hdr, "notes") {
				notes = compactText(td.Text())
			}
		})
		out = append(out, Exam{
			Date:    iso,
			Time:    examTime,
			Name:    name,
			Subject: subject,
			Topic:   notes,
			Teacher: teacher,
		})
	})
	return out
}

func parsePastExamsHTML(htmlStr string) []Exam {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
	if err != nil {
		return nil
	}
	table := doc.Find("table#examtable").First()
	if table.Length() == 0 {
		table = doc.Find("main table").First()
	}
	if table.Length() == 0 {
		return nil
	}
	var headings []string
	table.Find("tr").First().Find("th").Each(func(_ int, th *goquery.Selection) {
		headings = append(headings, strings.ToLower(compactText(th.Text())))
	})
	colIdx := func(re *regexp.Regexp, fallback int) int {
		for i, h := range headings {
			if re.MatchString(h) {
				return i
			}
		}
		return fallback
	}
	cSeen := colIdx(regexp.MustCompile(`nähty|sedd|seen`), 0)
	cDate := colIdx(regexp.MustCompile(`^pvm|päivä|datum|date`), 1)
	cTeacher := colIdx(regexp.MustCompile(`opettaja|lärare|teacher`), 2)
	cExam := colIdx(regexp.MustCompile(`^(koe|prov|exam)$`), 3)
	cInfo := colIdx(regexp.MustCompile(`lisätied|tilläggs|additional|info`), 4)
	cGrade := colIdx(regexp.MustCompile(`^(arvosana|vitsord|grade)$`), 5)
	cVerbal := colIdx(regexp.MustCompile(`sanallinen|verbal`), 6)

	var out []Exam
	table.Find("tr").Each(func(_ int, row *goquery.Selection) {
		cells := row.ChildrenFiltered("td")
		if cells.Length() < 6 {
			return
		}
		cellText := func(idx int) string {
			if idx < 0 || idx >= cells.Length() {
				return ""
			}
			return compactText(cells.Eq(idx).Text())
		}
		iso := parseFinnishDateStr(cellText(cDate))
		if iso == "" {
			return
		}
		name, subject, code := splitPastExamTitle(cellText(cExam))
		var teachers []string
		if cTeacher >= 0 && cTeacher < cells.Length() {
			cells.Eq(cTeacher).Find("a.profile-link").Each(func(_ int, a *goquery.Selection) {
				title, _ := a.Attr("title")
				if t := compactText(firstNonEmpty(title, a.Text())); t != "" {
					teachers = append(teachers, t)
				}
			})
		}
		teacher := strings.Join(teachers, ", ")
		if teacher == "" {
			teacher = cellText(cTeacher)
		}
		var info, verbal string
		if cInfo >= 0 && cInfo < cells.Length() {
			if h, err := cells.Eq(cInfo).Html(); err == nil {
				info = htmlToText(h)
			}
		}
		if cVerbal >= 0 && cVerbal < cells.Length() {
			if h, err := cells.Eq(cVerbal).Html(); err == nil {
				verbal = htmlToText(h)
			}
		}
		out = append(out, Exam{
			Date:        iso,
			Name:        name,
			Subject:     subject,
			SubjectCode: code,
			Topic:       info,
			Teacher:     teacher,
			Grade:       cellText(cGrade),
			VerbalGrade: verbal,
			SeenDate:    parseFinnishDateStr(cellText(cSeen)),
		})
	})
	return out
}

func splitPastExamTitle(text string) (name, subject, code string) {
	parts := strings.Split(text, " : ")
	if len(parts) >= 3 {
		name = strings.TrimSpace(strings.Join(parts[:len(parts)-2], " : "))
		subject = strings.TrimSpace(parts[len(parts)-1])
		mid := strings.Fields(parts[len(parts)-2])
		if len(mid) > 0 && strings.Contains(mid[len(mid)-1], "_") {
			code = mid[len(mid)-1]
		}
		return
	}
	if len(parts) == 2 {
		fields := strings.Fields(parts[0])
		if len(fields) >= 2 && strings.Contains(fields[0], "_") && strings.Contains(fields[len(fields)-1], "_") {
			return "", strings.TrimSpace(parts[1]), fields[len(fields)-1]
		}
		return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), ""
	}
	return text, "", ""
}

func parseGradebookHTML(htmlStr string) []CourseAssessment {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
	if err != nil {
		return nil
	}
	type stackItem struct {
		depth int
		name  string
	}
	var stack []stackItem
	var out []CourseAssessment
	doc.Find("table tbody tr").Each(func(_ int, row *goquery.Selection) {
		cls, _ := row.Attr("class")
		m := reLevelClass.FindStringSubmatch(cls)
		cells := row.Find("td")
		if m == nil || cells.Length() < 2 {
			return
		}
		depth, _ := strconv.Atoi(m[1])
		cell := func(i int) string {
			if i >= cells.Length() {
				return ""
			}
			return compactText(cells.Eq(i).Text())
		}
		label := cell(0)
		if label == "" {
			return
		}
		courseName := label
		courseCode := ""
		if cm := reCourseCode.FindStringSubmatch(label); cm != nil {
			courseCode = cm[1]
			courseName = cm[2]
		}
		for len(stack) > 0 && stack[len(stack)-1].depth >= depth {
			stack = stack[:len(stack)-1]
		}
		subjectName := courseName
		if len(stack) > 0 {
			subjectName = stack[0].name
		}
		stack = append(stack, stackItem{depth: depth, name: courseName})

		grade := cell(1)
		credits := ""
		dateStr := ""
		if cells.Length() > 3 {
			credits = cell(2)
			dateStr = parseFinnishDateStr(cell(3))
		} else if cells.Length() > 2 {
			dateStr = parseFinnishDateStr(cell(2))
		}
		if grade == "" && dateStr == "" && depth == 1 {
			return
		}
		out = append(out, CourseAssessment{
			SubjectName:   subjectName,
			CourseName:    courseName,
			CourseCode:    courseCode,
			Credits:       credits,
			CompletedDate: dateStr,
			Grade:         grade,
		})
	})
	return out
}

func parseAttendanceHTML(htmlStr string) []LessonNote {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
	if err != nil {
		return nil
	}
	legend := make(map[string]string)
	doc.Find("tr").Each(func(_ int, row *goquery.Selection) {
		cells := row.Find("td")
		if cells.Length() != 2 {
			return
		}
		cls, _ := cells.Eq(0).Attr("class")
		tp := reAttLegend.FindString(cls)
		lbl := compactText(cells.Eq(1).Text())
		if tp != "" && lbl != "" {
			if _, ok := legend[tp]; !ok {
				legend[tp] = lbl
			}
		}
	})

	var out []LessonNote
	doc.Find("table").Each(func(_ int, table *goquery.Selection) {
		var hourMap []int
		table.Find("thead th").Each(func(_ int, th *goquery.Selection) {
			txt := compactText(th.Text())
			h, err := strconv.Atoi(txt)
			if err != nil || h < 0 || h > 23 {
				return
			}
			cs := 1
			if rawCS, ok := th.Attr("colspan"); ok {
				if v, err := strconv.Atoi(rawCS); err == nil && v > 0 {
					cs = v
				}
			}
			for i := 0; i < cs; i++ {
				hourMap = append(hourMap, h)
			}
		})
		if len(hourMap) == 0 {
			return
		}
		table.Find("tbody tr").Each(func(_ int, row *goquery.Selection) {
			cells := row.Find("td")
			if cells.Length() < 3 {
				return
			}
			rowIso := parseFinnishDateStr(compactText(cells.Eq(1).Text()))
			if rowIso == "" {
				return
			}
			gridCol := 0
			for i := 2; i < cells.Length(); i++ {
				cell := cells.Eq(i)
				cs := 1
				if rawCS, ok := cell.Attr("colspan"); ok {
					if v, err := strconv.Atoi(rawCS); err == nil && v > 0 {
						cs = v
					}
				}
				cls, _ := cell.Attr("class")
				tpClass := reAttClass.FindString(cls)
				if tpClass != "" {
					isRemark := tpClass == "at-tp-other"
					title, _ := cell.Attr("title")
					title = strings.TrimSpace(title)
					var cellText string
					if small := cell.Find("small"); small.Length() > 0 {
						cellText = compactText(small.Text())
					} else {
						cl := cell.Clone()
						cl.Find("sup").Remove()
						cellText = compactText(cl.Text())
					}

					var subject, typeLabel, note string
					teacher := ""
					if !isRemark {
						teacher = cellText
					}
					if title != "" {
						rest := title
						if slash := strings.LastIndex(rest, " /"); slash > 0 {
							teacher = strings.TrimSpace(rest[slash+2:])
							rest = strings.TrimSpace(rest[:slash])
						}
						rawParts := strings.Split(rest, ";")
						parts := make([]string, 0, len(rawParts))
						for _, p := range rawParts {
							parts = append(parts, strings.TrimSpace(p))
						}
						known := legend[tpClass]
						labelAt := -1
						if known != "" {
							for idx, p := range parts {
								if p == known {
									labelAt = idx
									break
								}
							}
						}
						if labelAt < 0 {
							if len(parts) > 1 && !strings.ContainsAny(parts[0], " \t") {
								labelAt = 1
							} else {
								labelAt = 0
							}
						}
						subject = strings.Join(parts[:labelAt], "; ")
						if labelAt < len(parts) {
							typeLabel = parts[labelAt]
						}
						if labelAt+1 < len(parts) {
							note = strings.Join(parts[labelAt+1:], "; ")
						}
					}
					if typeLabel == "" {
						if isRemark {
							typeLabel = cellText
						} else {
							typeLabel = firstNonEmpty(legend[tpClass], tpClass)
						}
					}
					var startStr, endStr string
					if gridCol < len(hourMap) && gridCol+cs-1 < len(hourMap) {
						startStr = fmt.Sprintf("%02d:00", hourMap[gridCol])
						endStr = fmt.Sprintf("%02d:45", hourMap[gridCol+cs-1])
					}
					out = append(out, LessonNote{
						Date:      rowIso,
						Start:     startStr,
						End:       endStr,
						Subject:   subject,
						TypeLabel: typeLabel,
						TypeClass: tpClass,
						Teacher:   teacher,
						Note:      note,
					})
				}
				gridCol += cs
			}
		})
	})
	return out
}

func parseMessagesListJSON(body []byte, folder string, loc *time.Location) []SchoolMessage {
	var raw any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil
	}
	var list []any
	switch v := raw.(type) {
	case []any:
		list = v
	case map[string]any:
		if arr, ok := v["Messages"].([]any); ok {
			list = arr
		} else if arr, ok := v["messages"].([]any); ok {
			list = arr
		}
	}
	var out []SchoolMessage
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id := anyToInt64(firstMapVal(m, "Id", "id"))
		if id <= 0 {
			continue
		}
		subj := compactText(anyToString(firstMapVal(m, "Subject", "subject")))
		sender := compactText(anyToString(firstMapVal(m, "Sender", "sender")))
		ts := parseWilmaTimestamp(firstMapVal(m, "TimeStamp", "Time", "time", "SentAt", "Date"), loc)
		unread := anyToInt64(m["Status"]) != 0
		replies := int(anyToInt64(m["Replies"]))
		out = append(out, SchoolMessage{
			WilmaID:    id,
			Folder:     folder,
			Subject:    subj,
			SenderName: sender,
			SentAt:     ts,
			Unread:     unread,
			ReplyCount: replies,
		})
	}
	return out
}

func parseMessageDetailJSON(body []byte, fallbackID int64, loc *time.Location) *SchoolMessage {
	var raw struct {
		Messages []struct {
			ID          int64  `json:"Id"`
			Subject     string `json:"Subject"`
			TimeStamp   any    `json:"TimeStamp"`
			Folder      string `json:"Folder"`
			Sender      string `json:"Sender"`
			ContentHtml string `json:"ContentHtml"`
			IsEvent     bool   `json:"IsEvent"`
			EventData   any    `json:"EventData"`
			ReplyList   []struct {
				ID          int64  `json:"Id"`
				TimeStamp   any    `json:"TimeStamp"`
				Sender      string `json:"Sender"`
				ContentHtml string `json:"ContentHtml"`
			} `json:"ReplyList"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &raw); err != nil || len(raw.Messages) == 0 {
		return nil
	}
	m := raw.Messages[0]
	id := m.ID
	if id == 0 {
		id = fallbackID
	}
	replies := make([]MessageReply, 0, len(m.ReplyList))
	for _, r := range m.ReplyList {
		replies = append(replies, MessageReply{
			ID:         r.ID,
			SentAt:     parseWilmaTimestamp(r.TimeStamp, loc),
			SenderName: strings.TrimSpace(r.Sender),
			Content:    htmlToText(r.ContentHtml),
		})
	}
	sort.Slice(replies, func(i, j int) bool { return replies[i].SentAt.Before(replies[j].SentAt) })
	var inv *Invitation
	if m.IsEvent && m.EventData != nil {
		inv = parseInvitationData(m.EventData)
	}
	return &SchoolMessage{
		WilmaID:    id,
		Folder:     m.Folder,
		Subject:    compactText(m.Subject),
		SenderName: strings.TrimSpace(m.Sender),
		SentAt:     parseWilmaTimestamp(m.TimeStamp, loc),
		Body:       htmlToText(m.ContentHtml),
		Replies:    replies,
		Invitation: inv,
	}
}

func parseInvitationData(raw any) *Invitation {
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil
	}
	inv := &Invitation{
		MustApply:  anyToBool(firstMapVal(m, "MustApply", "mustApply")),
		CanDecline: anyToBool(firstMapVal(m, "CanDismiss", "AllowDismiss", "canDecline")),
		Declined:   anyToBool(firstMapVal(m, "Dismissed", "declined")),
	}
	if slotsRaw, ok := firstMapVal(m, "Events", "Slots", "events").([]any); ok {
		for _, item := range slotsRaw {
			sm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			inv.Slots = append(inv.Slots, InvitationSlot{
				ID:          anyToString(firstMapVal(sm, "Id", "id")),
				Start:       anyToString(firstMapVal(sm, "Start", "start")),
				End:         anyToString(firstMapVal(sm, "End", "end")),
				EnrollEnd:   anyToString(firstMapVal(sm, "EnrollEnd", "enrollEnd")),
				Info:        anyToString(firstMapVal(sm, "Info", "info")),
				Subject:     anyToString(firstMapVal(sm, "Subject", "subject")),
				Selected:    anyToBool(firstMapVal(sm, "Selected", "selected")),
				PeopleCount: int(anyToInt64(firstMapVal(sm, "PeopleCount", "peopleCount"))),
				MaxPeople:   int(anyToInt64(firstMapVal(sm, "MaxPeople", "maxPeople"))),
			})
		}
	}
	return inv
}

func parseNewsList(body []byte, loc *time.Location) []Bulletin {
	var arr []map[string]any
	if err := json.Unmarshal(body, &arr); err == nil {
		var out []Bulletin
		for _, item := range arr {
			id := anyToInt64(firstMapVal(item, "id", "Id"))
			if id <= 0 {
				continue
			}
			ts := parseWilmaTimestamp(firstMapVal(item, "Published", "published"), loc)
			var pub *time.Time
			if !ts.IsZero() {
				pub = &ts
			}
			out = append(out, Bulletin{
				WilmaID:     id,
				Title:       compactText(anyToString(firstMapVal(item, "Title", "title"))),
				PublishedAt: pub,
			})
		}
		return out
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(body)))
	if err != nil {
		return nil
	}
	seen := make(map[int64]bool)
	var out []Bulletin
	doc.Find("div.well, div.margin-bottom").Each(func(_ int, container *goquery.Selection) {
		link := container.Find("a[href*='/news/']").First()
		href, _ := link.Attr("href")
		m := reNewsID.FindStringSubmatch(href)
		if m == nil {
			return
		}
		id, _ := strconv.ParseInt(m[1], 10, 64)
		if id <= 0 || seen[id] {
			return
		}
		seen[id] = true
		title := compactText(firstNonEmpty(container.Find("h1, h2, h3, h4").First().Text(), link.Text()))
		subtitle := compactText(container.Find("p.sub-text").First().Text())
		author := compactText(container.Find("a.profile-link").First().Text())
		pinned := container.Find(".vismaicon-locked").Length() > 0
		out = append(out, Bulletin{
			WilmaID:  id,
			Title:    title,
			Subtitle: subtitle,
			Author:   author,
			Pinned:   pinned,
		})
	})
	return out
}

func parseNewsDetail(body []byte, newsID int64, pageURL string, loc *time.Location) Bulletin {
	var j map[string]any
	if err := json.Unmarshal(body, &j); err == nil && len(j) > 0 {
		rawContent := anyToString(firstMapVal(j, "content", "Content"))
		ts := parseWilmaTimestamp(firstMapVal(j, "Published", "published"), loc)
		var pub *time.Time
		if !ts.IsZero() {
			pub = &ts
		}
		return Bulletin{
			WilmaID:     newsID,
			Title:       compactText(anyToString(firstMapVal(j, "title", "Title"))),
			Subtitle:    compactText(anyToString(firstMapVal(j, "subtitle", "Subtitle"))),
			Author:      compactText(anyToString(firstMapVal(j, "author", "Author"))),
			PublishedAt: pub,
			Body:        htmlToText(rawContent),
			Resources:   extractLinksFromHTML(rawContent, pageURL),
		}
	}

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(body)))
	if err != nil {
		return Bulletin{WilmaID: newsID}
	}
	title := strings.TrimSuffix(compactText(doc.Find("title").Text()), " - Wilma")
	if title == "" {
		title = compactText(doc.Find("#page-content-area h1, #main-content h1, h1").First().Text())
	}
	subtitle := compactText(doc.Find("p.sub-text, .subtitle").First().Text())
	contentEl := doc.Find("#news-content").First()
	if contentEl.Length() == 0 {
		contentEl = doc.Find(".news-content, .content, .ckeditor, article, .panel-body").First()
	}
	var bodyText string
	var resources []BulletinResource
	if contentEl.Length() > 0 {
		if h, err := contentEl.Html(); err == nil {
			resources = extractLinksFromHTML(h, pageURL)
			bodyText = htmlToText(h)
		}
	}
	var pub *time.Time
	var author string
	if m := rePublished.FindStringSubmatch(doc.Text()); m != nil {
		ts := parseWilmaTimestamp(m[1], loc)
		if !ts.IsZero() {
			pub = &ts
		}
	}
	if a := doc.Find("a.profile-link").First(); a.Length() > 0 {
		t, _ := a.Attr("title")
		author = compactText(firstNonEmpty(t, a.Text()))
	}
	return Bulletin{
		WilmaID:     newsID,
		Title:       title,
		Subtitle:    subtitle,
		Author:      author,
		PublishedAt: pub,
		Body:        bodyText,
		Resources:   resources,
	}
}

func extractLinksFromHTML(htmlStr, pageURL string) []BulletinResource {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
	if err != nil {
		return nil
	}
	baseU, _ := url.Parse(pageURL)
	seen := make(map[string]bool)
	var out []BulletinResource
	doc.Find("a[href]").Each(func(_ int, a *goquery.Selection) {
		rawHref, _ := a.Attr("href")
		rawHref = strings.TrimSpace(rawHref)
		if rawHref == "" || strings.HasPrefix(rawHref, "#") {
			return
		}
		u, err := url.Parse(rawHref)
		if err != nil {
			return
		}
		if baseU != nil {
			u = baseU.ResolveReference(u)
		}
		if u.Scheme != "http" && u.Scheme != "https" {
			return
		}
		if seen[u.String()] {
			return
		}
		seen[u.String()] = true
		authCtx := "external"
		if baseU != nil && strings.EqualFold(u.Host, baseU.Host) {
			authCtx = "wilma"
		}
		fileName := ""
		segs := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(segs) > 0 && strings.Contains(segs[len(segs)-1], ".") {
			fileName = segs[len(segs)-1]
		}
		label := firstNonEmpty(compactText(a.Text()), fileName, u.Host)
		out = append(out, BulletinResource{
			ID:          fmt.Sprintf("resource-%d", len(out)+1),
			Label:       label,
			URL:         u.String(),
			AuthContext: authCtx,
			FileName:    fileName,
		})
	})
	return out
}

func parsePrintoutsHTML(htmlStr, baseURL string) []DocumentRef {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlStr))
	if err != nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []DocumentRef
	doc.Find("a[href]").Each(func(_ int, a *goquery.Selection) {
		href, _ := a.Attr("href")
		m := rePrintoutHref.FindStringSubmatch(strings.TrimSpace(href))
		if m == nil || seen[m[2]] {
			return
		}
		seen[m[2]] = true
		title := firstNonEmpty(compactText(a.Text()), "Printout "+m[2])
		out = append(out, DocumentRef{
			SourceType:  "printout",
			SourceID:    m[2],
			Title:       title,
			FileName:    m[2] + ".pdf",
			URL:         strings.TrimRight(baseURL, "/") + m[1],
			AuthContext: "wilma",
		})
	})
	return out
}

func htmlToText(rawHTML string) string {
	if strings.TrimSpace(rawHTML) == "" {
		return ""
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader("<div>" + rawHTML + "</div>"))
	if err != nil {
		return strings.TrimSpace(rawHTML)
	}
	doc.Find("script, style").Remove()
	doc.Find("br").ReplaceWithHtml("\n")
	doc.Find("p, div, tr, li, h1, h2, h3, h4, h5, h6").Each(func(_ int, s *goquery.Selection) {
		s.AppendHtml("\n")
	})
	txt := strings.ReplaceAll(doc.Text(), "\u00a0", " ")
	lines := strings.Split(txt, "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(reSpaces.ReplaceAllString(lines[i], " "))
	}
	joined := strings.Join(lines, "\n")
	joined = reMultiNL.ReplaceAllString(joined, "\n\n")
	return strings.TrimSpace(joined)
}

func parseFinnishDateStr(s string) string {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) >= 10 && reISOStart.MatchString(trimmed[:10]) {
		return trimmed[:10]
	}
	if m := reFinnishDate.FindStringSubmatch(trimmed); m != nil {
		d, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		y, _ := strconv.Atoi(m[3])
		return fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
	}
	return ""
}

func parseWilmaTimestamp(v any, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	if v == nil {
		return time.Time{}
	}
	switch t := v.(type) {
	case float64:
		sec := int64(t)
		if sec >= 1_000_000_000_000 {
			return time.UnixMilli(sec).UTC()
		}
		return time.Unix(sec, 0).UTC()
	case int64:
		if t >= 1_000_000_000_000 {
			return time.UnixMilli(t).UTC()
		}
		return time.Unix(t, 0).UTC()
	}
	raw := strings.TrimSpace(fmt.Sprint(v))
	if raw == "" || raw == "<nil>" {
		return time.Time{}
	}
	if ts, err := time.Parse(time.RFC3339, raw); err == nil {
		return ts.UTC()
	}
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02 15:04:05", "2.1.2006 15:04", "2.1.2006"} {
		if ts, err := time.ParseInLocation(layout, raw, loc); err == nil {
			return ts.UTC()
		}
	}
	if m := reShortFiDate.FindStringSubmatch(raw); m != nil {
		d, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		now := time.Now().In(loc)
		cand := time.Date(now.Year(), time.Month(mo), d, 0, 0, 0, 0, loc)
		if cand.After(now.AddDate(0, 6, 0)) {
			cand = time.Date(now.Year()-1, time.Month(mo), d, 0, 0, 0, 0, loc)
		}
		return cand.UTC()
	}
	return time.Time{}
}

func sortLessons(lessons []ScheduleLesson) {
	sort.Slice(lessons, func(i, j int) bool {
		if lessons[i].Date != lessons[j].Date {
			return lessons[i].Date < lessons[j].Date
		}
		return lessons[i].Start < lessons[j].Start
	})
}

func compactText(s string) string {
	return strings.TrimSpace(reSpaces.ReplaceAllString(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "), " "))
}

func slicePrefix(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func firstMapVal(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

func anyToString(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func anyToInt64(v any) int64 {
	switch t := v.(type) {
	case float64:
		return int64(t)
	case int64:
		return t
	case int:
		return int64(t)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		return n
	default:
		return 0
	}
}

func anyToBool(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case float64:
		return t != 0
	case string:
		return strings.EqualFold(t, "true") || t == "1"
	default:
		return false
	}
}
