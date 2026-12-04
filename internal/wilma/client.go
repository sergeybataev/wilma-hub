package wilma

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	defaultUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36"
	requestTimeout   = 30 * time.Second
	downloadTimeout  = 60 * time.Second
	maxRedirects     = 10
)

var (
	reMFAFormkey = regexp.MustCompile(`id="mfa-formkey"\s+value="([^"]+)"`)
	reLoginFail  = regexp.MustCompile(`(?i)loginfailed`)
	reLoginToken = regexp.MustCompile(`"Wilma2LoginID"\s*:\s*"([^"\s]+)"`)
)

// Client implements both WilmaReader and WilmaWriter using a pooled HTTP session per Wilma Account.
type Client struct {
	mu       sync.Mutex
	sessions map[string]*accountSession
	nowFunc  func() time.Time
}

type accountSession struct {
	mu       sync.Mutex
	baseURL  string
	origin   string
	jar      *cookiejar.Jar
	http     *http.Client
	loggedIn bool
}

// NewClient constructs a pooled native Go Wilma client.
func NewClient() *Client {
	return &Client{
		sessions: make(map[string]*accountSession),
		nowFunc:  time.Now,
	}
}

func (c *Client) getOrCreateSession(acct AccountCredentials) (*accountSession, error) {
	base := strings.TrimRight(strings.TrimSpace(acct.BaseURL), "/")
	if base == "" {
		return nil, errors.New("wilma account base_url is empty")
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("invalid wilma base_url %q", acct.BaseURL)
	}
	origin := u.Scheme + "://" + u.Host
	key := acct.AccountID + "|" + origin + "|" + acct.Username

	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := c.sessions[key]; ok {
		return s, nil
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	s := &accountSession{
		baseURL: base,
		origin:  origin,
		jar:     jar,
		http: &http.Client{
			Jar:     jar,
			Timeout: requestTimeout,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	c.sessions[key] = s
	return s, nil
}

func (s *accountSession) ensureLoggedIn(ctx context.Context, acct AccountCredentials, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loggedIn {
		return nil
	}
	return s.loginLocked(ctx, acct, now)
}

func (s *accountSession) relogin(ctx context.Context, acct AccountCredentials, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	jar, _ := cookiejar.New(nil)
	s.jar = jar
	s.http.Jar = jar
	s.loggedIn = false
	return s.loginLocked(ctx, acct, now)
}

func (s *accountSession) loginLocked(ctx context.Context, acct AccountCredentials, now time.Time) error {
	fields := url.Values{}
	resp, body, _, err := s.rawDo(ctx, http.MethodGet, "/login", nil, "", true)
	if err != nil {
		return fmt.Errorf("get /login: %w", err)
	}
	if resp.StatusCode >= 500 {
		return fmt.Errorf("wilma /login returned HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusOK {
		for k, v := range parseLoginFormFields(string(body)) {
			fields.Set(k, v)
		}
	}

	sessionID := fields.Get("SESSIONID")
	if sessionID == "" {
		tokResp, tokBody, _, err := s.rawDo(ctx, http.MethodGet, "/token", nil, "", true)
		if err != nil {
			return fmt.Errorf("get /token: %w", err)
		}
		if tokResp.StatusCode != http.StatusOK {
			return fmt.Errorf("wilma /token returned HTTP %d", tokResp.StatusCode)
		}
		var tokJSON struct {
			Wilma2LoginID string `json:"Wilma2LoginID"`
		}
		if err := json.Unmarshal(tokBody, &tokJSON); err == nil && tokJSON.Wilma2LoginID != "" {
			sessionID = tokJSON.Wilma2LoginID
		} else if m := reLoginToken.FindSubmatch(tokBody); m != nil {
			sessionID = string(m[1])
		}
		if sessionID == "" {
			return errors.New("wilma /token missing Wilma2LoginID")
		}
	}

	fields.Set("Login", acct.Username)
	fields.Set("Password", acct.Password)
	fields.Set("SESSIONID", sessionID)

	loginResp, loginBody, _, err := s.rawDo(ctx, http.MethodPost, "/login", strings.NewReader(fields.Encode()), "application/x-www-form-urlencoded", false)
	if err != nil {
		return fmt.Errorf("post /login: %w", err)
	}
	if loginResp.StatusCode >= 500 {
		return fmt.Errorf("wilma POST /login returned HTTP %d", loginResp.StatusCode)
	}
	loc := loginResp.Header.Get("Location")
	if reLoginFail.MatchString(loc) {
		return errors.New("wilma login failed: invalid credentials")
	}

	hasSID := s.hasSessionCookie()
	if loginResp.StatusCode >= 300 && loginResp.StatusCode < 400 && hasSID && loc != "" {
		nextURL, parseErr := url.Parse(loc)
		if parseErr == nil {
			baseU, _ := url.Parse(s.baseURL + "/")
			resolved := baseU.ResolveReference(nextURL)
			if resolved.Scheme+"://"+resolved.Host == s.origin {
				_, redirBody, _, redirErr := s.rawDo(ctx, http.MethodGet, resolved.RequestURI(), nil, "", true)
				if redirErr == nil {
					if m := reMFAFormkey.FindSubmatch(redirBody); m != nil {
						if acct.TOTPSecret == "" {
							return errors.New("wilma account requires MFA/TOTP but totp_secret_env is not configured")
						}
						if err := s.submitMFA(ctx, string(m[1]), acct.TOTPSecret, now); err != nil {
							return err
						}
						s.loggedIn = true
						return nil
					}
				}
			}
		}
	}

	if loginResp.StatusCode < 400 && (hasSID || (loginResp.StatusCode < 300 && !strings.Contains(strings.ToLower(string(loginBody)), "loginfailed"))) {
		s.loggedIn = true
		return nil
	}
	return fmt.Errorf("wilma login rejected (HTTP %d, has_cookie=%v)", loginResp.StatusCode, hasSID)
}

func (s *accountSession) submitMFA(ctx context.Context, formkey, secret string, now time.Time) error {
	otp, err := generateTOTP(secret, now)
	if err != nil {
		return err
	}
	payloadBytes, _ := json.Marshal(map[string]string{"otp": otp, "action": "login"})
	form := url.Values{}
	form.Set("formkey", formkey)
	form.Set("payload", string(payloadBytes))
	resp, body, _, err := s.rawDo(ctx, http.MethodPost, "/api/v1/accounts/me/mfa/otp/check", strings.NewReader(form.Encode()), "application/x-www-form-urlencoded;charset=UTF-8", true)
	if err != nil {
		return fmt.Errorf("post mfa check: %w", err)
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("wilma mfa check returned HTTP %d", resp.StatusCode)
	}
	var res struct {
		Success bool `json:"success"`
		Payload struct {
			Success bool `json:"success"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(body, &res); err != nil || (!res.Success && !res.Payload.Success) {
		return errors.New("wilma MFA verification failed")
	}
	return nil
}

func (s *accountSession) hasSessionCookie() bool {
	u, err := url.Parse(s.baseURL)
	if err != nil {
		return false
	}
	for _, c := range s.jar.Cookies(u) {
		if c.Name == "Wilma2SID" && c.Value != "" {
			return true
		}
	}
	return false
}

// rawDo performs a request following same-origin redirects when followSameOrigin is true,
// stopping before redirecting back to /login if stopAtLogin is triggered externally.
func (s *accountSession) rawDo(ctx context.Context, method, reqPath string, body io.Reader, contentType string, followSameOrigin bool) (*http.Response, []byte, string, error) {
	currURL := s.baseURL + reqPath
	if strings.HasPrefix(reqPath, "http://") || strings.HasPrefix(reqPath, "https://") {
		currURL = reqPath
	}

	for hop := 0; hop < maxRedirects; hop++ {
		var rBody io.Reader
		if hop == 0 {
			rBody = body
		}
		req, err := http.NewRequestWithContext(ctx, method, currURL, rBody)
		if err != nil {
			return nil, nil, currURL, err
		}
		req.Header.Set("User-Agent", defaultUserAgent)
		if contentType != "" && hop == 0 {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err := s.http.Do(req)
		if err != nil {
			return nil, nil, currURL, err
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 && followSameOrigin {
			loc := resp.Header.Get("Location")
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if loc == "" {
				return resp, nil, currURL, nil
			}
			currParsed, _ := url.Parse(currURL)
			nextParsed, err := url.Parse(loc)
			if err != nil {
				return resp, nil, currURL, nil
			}
			resolved := currParsed.ResolveReference(nextParsed)
			// Stop before following redirect to login page or external origin.
			if resolved.Scheme+"://"+resolved.Host != s.origin || strings.EqualFold(strings.TrimSuffix(resolved.Path, "/"), "/login") {
				return resp, nil, resolved.String(), nil
			}
			currURL = resolved.String()
			method = http.MethodGet
			continue
		}
		data, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp, data, currURL, readErr
	}
	return nil, nil, currURL, errors.New("too many redirects")
}

func (s *accountSession) authedGet(ctx context.Context, acct AccountCredentials, studentNumber, relPath string, now time.Time) (*http.Response, []byte, string, error) {
	if err := s.ensureLoggedIn(ctx, acct, now); err != nil {
		return nil, nil, "", err
	}
	fullPath := prefixStudentPath(studentNumber, relPath)
	resp, body, finalURL, err := s.rawDo(ctx, http.MethodGet, fullPath, nil, "", true)
	if err != nil {
		return nil, nil, finalURL, err
	}
	if isSessionExpired(resp, finalURL) {
		if err := s.relogin(ctx, acct, now); err != nil {
			return nil, nil, finalURL, err
		}
		resp, body, finalURL, err = s.rawDo(ctx, http.MethodGet, fullPath, nil, "", true)
		if err != nil {
			return nil, nil, finalURL, err
		}
	}
	if resp.StatusCode >= 400 {
		return resp, body, finalURL, fmt.Errorf("wilma HTTP %d at %s", resp.StatusCode, relPath)
	}
	return resp, body, finalURL, nil
}

func isSessionExpired(resp *http.Response, finalURL string) bool {
	if resp == nil {
		return false
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return true
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		if loc := resp.Header.Get("Location"); strings.Contains(strings.ToLower(loc), "/login") {
			return true
		}
	}
	if strings.HasSuffix(strings.ToLower(strings.TrimSuffix(finalURL, "/")), "/login") {
		return true
	}
	return false
}

func prefixStudentPath(studentNumber, relPath string) string {
	if studentNumber == "" || strings.HasPrefix(relPath, "/!") {
		return relPath
	}
	if !strings.HasPrefix(relPath, "/") {
		relPath = "/" + relPath
	}
	return "/!" + studentNumber + relPath
}

// DiscoverStudents authenticates and lists all Students accessible under the Wilma Account.
func (c *Client) DiscoverStudents(ctx context.Context, acct AccountCredentials) ([]StudentInfo, error) {
	sess, err := c.getOrCreateSession(acct)
	if err != nil {
		return nil, err
	}
	now := c.nowFunc()
	if _, body, _, err := sess.authedGet(ctx, acct, "", "/api/v1/accounts/me/roles", now); err == nil {
		if students := parseStudentsFromRolesJSON(body); len(students) > 0 {
			return students, nil
		}
	}
	_, htmlBody, finalURL, err := sess.authedGet(ctx, acct, "", "/", now)
	if err != nil {
		return nil, fmt.Errorf("discover students: %w", err)
	}
	return parseStudentsFromHomeHTML(string(htmlBody), finalURL), nil
}

// Fetch retrieves the requested scope of Wilma entities for a single Student.
func (c *Client) Fetch(ctx context.Context, acct AccountCredentials, studentNumber string, req FetchRequest) (*FetchResult, error) {
	sess, err := c.getOrCreateSession(acct)
	if err != nil {
		return nil, err
	}
	now := c.nowFunc()
	loc, _ := time.LoadLocation("Europe/Helsinki")
	if loc == nil {
		loc = time.UTC
	}
	today := now.In(loc)

	entities := resolveEntities(req)
	res := &FetchResult{
		StudentNumber:   studentNumber,
		FetchedEntities: entities,
		FetchedAt:       now.UTC(),
	}

	// Best-effort front page class name extraction.
	if _, homeBody, _, err := sess.authedGet(ctx, acct, studentNumber, "/", now); err == nil {
		res.ClassName = parseStudentClassHTML(string(homeBody))
	}

	// Overview provides current-week schedule, upcoming exams, graded exams, and homework in one JSON request.
	var overview *overviewPayload
	if entities[EntitySchedule] || entities[EntityExams] || entities[EntityHomework] {
		_, body, _, err := sess.authedGet(ctx, acct, studentNumber, "/overview", now)
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("overview: %v", err))
		} else {
			overview = parseOverviewJSON(body, today)
		}
	}

	// 1. Schedule (2 weeks ahead for incremental, or explicit From/To)
	if entities[EntitySchedule] {
		from := startOfWeekMonday(today)
		to := from.AddDate(0, 0, 13)
		if req.From != nil {
			from = req.From.In(loc)
		}
		if req.To != nil {
			to = req.To.In(loc)
		}
		fromStr := from.Format("2006-01-02")
		toStr := to.Format("2006-01-02")
		res.ScheduleFrom = fromStr
		res.ScheduleTo = toStr

		ttPath := fmt.Sprintf("/api/v1/schedules/timetable?startdate=%s&enddate=%s", fromStr, toStr)
		if _, body, _, err := sess.authedGet(ctx, acct, studentNumber, ttPath, now); err == nil {
			if lessons := parseTimetableJSON(body, fromStr, toStr); len(lessons) > 0 {
				res.Schedule = lessons
			}
		}
		if len(res.Schedule) == 0 && overview != nil {
			res.Schedule = overview.Schedule
		}
	}

	// 2. Homework
	if entities[EntityHomework] && overview != nil {
		res.Homework = overview.Homework
	}

	// 3. Exams & Grades (upcoming + past/historical range)
	if entities[EntityExams] {
		examMap := make(map[string]Exam)
		addExam := func(e Exam) {
			key := fmt.Sprintf("%s|%s|%s", e.Date, strings.ToLower(strings.TrimSpace(e.Subject)), strings.ToLower(strings.TrimSpace(e.Name)))
			if existing, ok := examMap[key]; ok {
				if existing.Grade == "" && e.Grade != "" {
					existing.Grade = e.Grade
				}
				if existing.VerbalGrade == "" && e.VerbalGrade != "" {
					existing.VerbalGrade = e.VerbalGrade
				}
				if existing.Time == "" && e.Time != "" {
					existing.Time = e.Time
				}
				if existing.Topic == "" && e.Topic != "" {
					existing.Topic = e.Topic
				}
				if existing.Teacher == "" && e.Teacher != "" {
					existing.Teacher = e.Teacher
				}
				if existing.SeenDate == "" && e.SeenDate != "" {
					existing.SeenDate = e.SeenDate
				}
				examMap[key] = existing
				return
			}
			examMap[key] = e
		}
		if overview != nil {
			for _, e := range overview.UpcomingExams {
				addExam(e)
			}
			for _, e := range overview.GradedExams {
				addExam(e)
			}
		}
		// Calendar for start times & notes
		if _, calBody, _, err := sess.authedGet(ctx, acct, studentNumber, "/exams/calendar", now); err == nil {
			for _, e := range parseExamsCalendarHTML(string(calBody)) {
				addExam(e)
			}
		}
		// Past exams with grades & verbal feedback (supports multi-year From/To backfill)
		pastPath := "/exams/calendar/past"
		if req.From != nil || req.To != nil || req.Profile == SyncProfileBackfill {
			to := today
			if req.To != nil {
				to = req.To.In(loc)
			}
			from := time.Date(to.Year()-3, 8, 1, 0, 0, 0, 0, loc)
			if req.From != nil {
				from = req.From.In(loc)
			}
			q := url.Values{}
			q.Set("range", "-3")
			q.Set("first", formatFinnishDate(from))
			q.Set("last", formatFinnishDate(to))
			pastPath += "?" + q.Encode()
		}
		if _, pastBody, _, err := sess.authedGet(ctx, acct, studentNumber, pastPath, now); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("past exams: %v", err))
		} else {
			for _, e := range parsePastExamsHTML(string(pastBody)) {
				addExam(e)
			}
		}
		for _, e := range examMap {
			res.Exams = append(res.Exams, e)
		}
	}

	// 4. Gradebook (Suoritukset)
	if entities[EntityGradebook] {
		if _, gbBody, _, err := sess.authedGet(ctx, acct, studentNumber, "/gradebook", now); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("gradebook: %v", err))
		} else {
			res.CourseAssessments = parseGradebookHTML(string(gbBody))
		}
	}

	// 5. Lesson Notes (Tuntimerkinnät)
	if entities[EntityLessonNotes] {
		var attPath string
		switch {
		case req.From != nil || req.To != nil:
			to := today
			if req.To != nil {
				to = req.To.In(loc)
			}
			from := to.AddDate(0, 0, -14)
			if req.From != nil {
				from = req.From.In(loc)
			}
			q := url.Values{}
			q.Set("range", "-3")
			q.Set("first", formatFinnishDate(from))
			q.Set("last", formatFinnishDate(to))
			attPath = "/attendance/view?" + q.Encode()
		case req.Profile == SyncProfileBackfill:
			attPath = "/attendance/view?range=-4"
		default:
			from := today.AddDate(0, 0, -14)
			q := url.Values{}
			q.Set("range", "-3")
			q.Set("first", formatFinnishDate(from))
			q.Set("last", formatFinnishDate(today))
			attPath = "/attendance/view?" + q.Encode()
		}
		if _, attBody, _, err := sess.authedGet(ctx, acct, studentNumber, attPath, now); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("attendance: %v", err))
		} else {
			res.LessonNotes = parseAttendanceHTML(string(attBody))
		}
	}

	// 6. Messages (inbox + appointments, and archive during backfill)
	if entities[EntityMessages] {
		folders := []struct {
			name string
			path string
		}{
			{"inbox", "/messages/list"},
			{"appointments", "/messages/list/appointments"},
		}
		if req.Profile == SyncProfileBackfill {
			folders = append(folders, struct {
				name string
				path string
			}{"archive", "/messages/list/archive"})
		}
		maxBodies := req.MaxMessageBodies
		if maxBodies <= 0 {
			if req.Profile == SyncProfileBackfill {
				maxBodies = 100
			} else {
				maxBodies = 30
			}
		}
		seen := make(map[int64]bool)
		fetchedBodies := 0
		for _, f := range folders {
			_, listBody, _, err := sess.authedGet(ctx, acct, studentNumber, f.path, now)
			if err != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("messages(%s): %v", f.name, err))
				continue
			}
			items := parseMessagesListJSON(listBody, f.name, loc)
			for _, m := range items {
				if seen[m.WilmaID] {
					continue
				}
				seen[m.WilmaID] = true
				if fetchedBodies < maxBodies {
					// Use ?format=json to read thread content & replies cleanly.
					if _, detBody, _, detErr := sess.authedGet(ctx, acct, studentNumber, fmt.Sprintf("/messages/%d?format=json", m.WilmaID), now); detErr == nil {
						if detail := parseMessageDetailJSON(detBody, m.WilmaID, loc); detail != nil {
							if detail.Subject != "" {
								m.Subject = detail.Subject
							}
							if detail.SenderName != "" {
								m.SenderName = detail.SenderName
							}
							if !detail.SentAt.IsZero() {
								m.SentAt = detail.SentAt
							}
							m.Body = detail.Body
							m.Replies = detail.Replies
							m.Invitation = detail.Invitation
						}
					}
					fetchedBodies++
				}
				res.Messages = append(res.Messages, m)
			}
		}
	}

	// 7. Bulletins (News)
	if entities[EntityBulletins] {
		maxBodies := req.MaxBulletinBodies
		if maxBodies <= 0 {
			if req.Profile == SyncProfileBackfill {
				maxBodies = 50
			} else {
				maxBodies = 20
			}
		}
		_, listBody, finalURL, err := sess.authedGet(ctx, acct, studentNumber, "/news", now)
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("news: %v", err))
		} else {
			items := parseNewsList(listBody, loc)
			for i, b := range items {
				if b.Archived && req.Profile != SyncProfileBackfill {
					continue
				}
				if i < maxBodies {
					if _, detBody, detURL, detErr := sess.authedGet(ctx, acct, studentNumber, fmt.Sprintf("/news/%d", b.WilmaID), now); detErr == nil {
						detail := parseNewsDetail(detBody, b.WilmaID, detURL, loc)
						if detail.Title != "" {
							b.Title = detail.Title
						}
						if detail.Subtitle != "" {
							b.Subtitle = detail.Subtitle
						}
						if detail.Author != "" {
							b.Author = detail.Author
						}
						if detail.PublishedAt != nil {
							b.PublishedAt = detail.PublishedAt
						}
						b.Body = detail.Body
						b.Resources = detail.Resources
					}
				}
				for _, r := range b.Resources {
					if isLikelyPDFResource(r) {
						res.Documents = append(res.Documents, DocumentRef{
							SourceType:  "bulletin_attachment",
							SourceID:    fmt.Sprintf("news-%d-%s", b.WilmaID, r.ID),
							Title:       firstNonEmpty(b.Title, r.Label),
							FileName:    r.FileName,
							URL:         r.URL,
							AuthContext: r.AuthContext,
						})
					}
				}
				res.Bulletins = append(res.Bulletins, b)
			}
			_ = finalURL
		}
	}

	// 8. Printouts (Tulosteet)
	if entities[EntityPrintouts] {
		if _, pBody, _, err := sess.authedGet(ctx, acct, studentNumber, "/printouts", now); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("printouts: %v", err))
		} else {
			for _, p := range parsePrintoutsHTML(string(pBody), sess.baseURL) {
				res.Documents = append(res.Documents, p)
			}
		}
	}

	return res, nil
}

// DownloadDocument retrieves binary bytes for a Bulletin attachment or Printout.
func (c *Client) DownloadDocument(ctx context.Context, acct AccountCredentials, studentNumber string, ref DocumentRef) (*DownloadedDocument, error) {
	sess, err := c.getOrCreateSession(acct)
	if err != nil {
		return nil, err
	}
	now := c.nowFunc()
	dlCtx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()

	var data []byte
	var ct string
	if ref.AuthContext == "external" {
		req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, ref.URL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", defaultUserAgent)
		resp, err := (&http.Client{Timeout: downloadTimeout}).Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("external document HTTP %d", resp.StatusCode)
		}
		ct = resp.Header.Get("Content-Type")
		data, err = io.ReadAll(io.LimitReader(resp.Body, 50<<20))
		if err != nil {
			return nil, err
		}
	} else {
		relPath := ref.URL
		if u, err := url.Parse(ref.URL); err == nil && u.Host != "" {
			relPath = u.RequestURI()
		}
		resp, body, _, err := sess.authedGet(dlCtx, acct, studentNumber, relPath, now)
		if err != nil {
			return nil, err
		}
		ct = resp.Header.Get("Content-Type")
		data = body
	}
	if strings.Contains(strings.ToLower(ct), "text/html") {
		return nil, fmt.Errorf("document %q returned HTML instead of binary file", ref.SourceID)
	}
	fileName := ref.FileName
	if fileName == "" {
		if u, err := url.Parse(ref.URL); err == nil {
			fileName = path.Base(u.Path)
		}
	}
	return &DownloadedDocument{
		Ref:         ref,
		FileName:    fileName,
		ContentType: ct,
		Data:        data,
	}, nil
}

// MarkMessageRead implements WilmaWriter: opens the Wilma message page to mark it read.
func (c *Client) MarkMessageRead(ctx context.Context, acct AccountCredentials, studentNumber string, messageID int64) error {
	sess, err := c.getOrCreateSession(acct)
	if err != nil {
		return err
	}
	_, _, _, err = sess.authedGet(ctx, acct, studentNumber, fmt.Sprintf("/messages/%d", messageID), c.nowFunc())
	return err
}

func resolveEntities(req FetchRequest) map[EntityKind]bool {
	out := make(map[EntityKind]bool)
	if len(req.Entities) > 0 {
		for _, e := range req.Entities {
			out[e] = true
		}
		return out
	}
	switch req.Profile {
	case SyncProfileBackfill:
		for _, e := range []EntityKind{
			EntitySchedule, EntityMessages, EntityBulletins,
			EntityExams, EntityGradebook, EntityHomework,
			EntityLessonNotes, EntityPrintouts,
		} {
			out[e] = true
		}
	default: // incremental
		for _, e := range []EntityKind{
			EntitySchedule, EntityMessages, EntityBulletins,
			EntityExams, EntityGradebook, EntityHomework,
			EntityLessonNotes, EntityPrintouts,
		} {
			out[e] = true
		}
	}
	return out
}

func startOfWeekMonday(t time.Time) time.Time {
	wd := int(t.Weekday())
	if wd == 0 {
		wd = 7
	}
	d := t.AddDate(0, 0, -(wd - 1))
	return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, t.Location())
}

func formatFinnishDate(t time.Time) string {
	return fmt.Sprintf("%d.%d.%d", t.Day(), int(t.Month()), t.Year())
}

func isLikelyPDFResource(r BulletinResource) bool {
	low := strings.ToLower(r.FileName + " " + r.URL)
	return strings.Contains(low, ".pdf")
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
