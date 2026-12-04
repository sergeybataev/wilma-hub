package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"connectrpc.com/connect"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"

	wilmav1 "github.com/sergeybataev/wilma-hub/gen/wilma/v1"
	"github.com/sergeybataev/wilma-hub/gen/wilma/v1/wilmav1connect"
	"github.com/sergeybataev/wilma-hub/internal/config"
	"github.com/sergeybataev/wilma-hub/internal/orchestrator"
	"github.com/sergeybataev/wilma-hub/internal/store"
	"github.com/sergeybataev/wilma-hub/internal/telemetry"
	"github.com/sergeybataev/wilma-hub/internal/wilma"
)

// Server exposes ConnectRPC (Protobuf + HTTP/JSON) services plus plain HTTP health, metrics, iCal, and day-plan endpoints.
type Server struct {
	store store.Store
	orch  *orchestrator.Orchestrator
	tel   *telemetry.Recorder
}

// NewHandler wires all ConnectRPC and plain HTTP handlers into a single h2c-enabled http.Handler.
func NewHandler(st store.Store, orch *orchestrator.Orchestrator, tel *telemetry.Recorder) http.Handler {
	srv := &Server{store: st, orch: orch, tel: tel}
	mux := http.NewServeMux()

	p1, h1 := wilmav1connect.NewAdminServiceHandler(srv)
	p2, h2 := wilmav1connect.NewConfigServiceHandler(srv)
	p3, h3 := wilmav1connect.NewSchoolServiceHandler(srv)
	mux.Handle(p1, h1)
	mux.Handle(p2, h2)
	mux.Handle(p3, h3)

	mux.HandleFunc("GET /healthz", srv.handleHealthz)
	mux.HandleFunc("GET /readyz", srv.handleReadyz)
	if tel != nil && tel.PrometheusHandler() != nil {
		mux.Handle("GET /metrics", tel.PrometheusHandler())
	}
	mux.HandleFunc("GET /api/v1/students", srv.handleListStudentsHTTP)
	mux.HandleFunc("GET /api/v1/students/{student_id}/schedule.ics", srv.handleScheduleICS)
	mux.HandleFunc("GET /api/v1/students/{student_id}/day-plan", srv.handleDayPlanHTTP)

	return h2c.NewHandler(mux, &http2.Server{})
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ping(r.Context()); err != nil {
		http.Error(w, "store unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ready"}`))
}

func (s *Server) handleListStudentsHTTP(w http.ResponseWriter, r *http.Request) {
	resp, err := s.ListStudents(r.Context(), connect.NewRequest(&wilmav1.ListStudentsRequest{}))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, resp.Msg)
}

func (s *Server) handleDayPlanHTTP(w http.ResponseWriter, r *http.Request) {
	studentID := r.PathValue("student_id")
	date := r.URL.Query().Get("date")
	lang := r.URL.Query().Get("lang")
	resp, err := s.GetDayPlan(r.Context(), connect.NewRequest(&wilmav1.GetDayPlanRequest{
		StudentId: studentID,
		Date:      date,
		Language:  lang,
	}))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if len(resp.Msg.Plans) == 1 {
		writeJSON(w, resp.Msg.Plans[0])
		return
	}
	writeJSON(w, resp.Msg)
}

func (s *Server) handleScheduleICS(w http.ResponseWriter, r *http.Request) {
	studentID := r.PathValue("student_id")
	st, err := s.findStudent(r.Context(), studentID)
	if err != nil || st == nil {
		http.Error(w, "student not found", http.StatusNotFound)
		return
	}
	cfg, _ := s.orch.RuntimeConfig()
	lang := r.URL.Query().Get("lang")
	if lang == "" {
		lang = cfg.DefaultLanguage()
	}
	now := time.Now().UTC()
	from := now.AddDate(0, 0, -7).Format("2006-01-02")
	to := now.AddDate(0, 0, 30).Format("2006-01-02")
	lessons, err := s.store.GetSchedule(r.Context(), st.ID, from, to, lang)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	exams, _ := s.store.ListUpcomingExams(r.Context(), st.ID, now.Format("2006-01-02"), 60, lang)
	ics := RenderICal(*st, lessons, exams, cfg.Timezone)
	w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(ics))
}

// --- AdminService ---

func (s *Server) TriggerSync(ctx context.Context, req *connect.Request[wilmav1.TriggerSyncRequest]) (*connect.Response[wilmav1.TriggerSyncResponse], error) {
	entities := make([]wilma.EntityKind, 0, len(req.Msg.Entities))
	for _, e := range req.Msg.Entities {
		entities = append(entities, wilma.EntityKind(strings.ToLower(strings.TrimSpace(e))))
	}
	rep, err := s.orch.Sync(ctx, orchestrator.SyncOptions{
		AccountID:       req.Msg.AccountId,
		StudentID:       req.Msg.StudentId,
		Profile:         wilma.SyncProfile(strings.ToLower(req.Msg.Profile)),
		Entities:        entities,
		FromDate:        req.Msg.FromDate,
		ToDate:          req.Msg.ToDate,
		RunIntelligence: req.Msg.RunIntelligence,
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(&wilmav1.TriggerSyncResponse{
		AccountsSynced:    int32(rep.AccountsSynced),
		StudentsSynced:    int32(rep.StudentsSynced),
		NewMessages:       int32(rep.NewMessages),
		NewBulletins:      int32(rep.NewBulletins),
		NewExams:          int32(rep.NewExams),
		NewGrades:         int32(rep.NewGrades),
		NewLessonNotes:    int32(rep.NewLessonNotes),
		NewHomework:       int32(rep.NewHomework),
		DocumentsExported: int32(rep.DocumentsExported),
		UrgentAlertsSent:  int32(rep.UrgentAlertsSent),
		Warnings:          rep.Warnings,
	}), nil
}

func (s *Server) TriggerDigest(ctx context.Context, req *connect.Request[wilmav1.TriggerDigestRequest]) (*connect.Response[wilmav1.TriggerDigestResponse], error) {
	res, err := s.orch.SendDailyDigests(ctx, orchestrator.DigestOptions{
		Date:      req.Msg.Date,
		StudentID: req.Msg.StudentId,
		TargetID:  req.Msg.TargetId,
		DryRun:    req.Msg.DryRun,
		Force:     req.Msg.Force,
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	previews := make([]*wilmav1.DigestPreview, 0, len(res.Previews))
	for _, p := range res.Previews {
		previews = append(previews, &wilmav1.DigestPreview{
			TargetId:     p.TargetID,
			Language:     p.Language,
			RenderedText: p.RenderedText,
		})
	}
	return connect.NewResponse(&wilmav1.TriggerDigestResponse{
		TargetsDelivered: int32(res.TargetsDelivered),
		ItemsIncluded:    int32(res.ItemsIncluded),
		Previews:         previews,
	}), nil
}

func (s *Server) TriggerMonthlyReport(ctx context.Context, req *connect.Request[wilmav1.TriggerMonthlyReportRequest]) (*connect.Response[wilmav1.TriggerMonthlyReportResponse], error) {
	res, err := s.orch.GenerateMonthlyReports(ctx, orchestrator.MonthlyReportOptions{
		Year:      int(req.Msg.Year),
		Month:     time.Month(req.Msg.Month),
		StudentID: req.Msg.StudentId,
		Language:  req.Msg.Language,
		DryRun:    req.Msg.DryRun,
		Force:     req.Msg.Force,
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	out := make([]*wilmav1.MonthlyReportSummary, 0, len(res.Reports))
	for _, r := range res.Reports {
		st, _ := s.store.GetStudent(ctx, r.StudentID)
		name := r.StudentID
		if st != nil {
			name = st.DisplayName()
		}
		out = append(out, &wilmav1.MonthlyReportSummary{
			StudentId:    r.StudentID,
			StudentName:  name,
			Year:         int32(r.Year),
			Month:        int32(r.Month),
			Language:     r.Language,
			ModelUsed:    r.ModelUsed,
			MarkdownBody: r.MarkdownBody,
		})
	}
	return connect.NewResponse(&wilmav1.TriggerMonthlyReportResponse{
		ReportsGenerated: int32(res.ReportsGenerated),
		TargetsDelivered: int32(res.TargetsDelivered),
		Reports:          out,
	}), nil
}

func (s *Server) Reanalyze(ctx context.Context, req *connect.Request[wilmav1.ReanalyzeRequest]) (*connect.Response[wilmav1.ReanalyzeResponse], error) {
	if err := s.store.ResetForReanalyze(ctx, req.Msg.Kind, req.Msg.SinceDate, req.Msg.ForceRescreen, req.Msg.ForceReanalyze); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	sc, an, err := s.orch.RunIntelligence(ctx, 100)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(&wilmav1.ReanalyzeResponse{
		ScreenedCount: int32(sc),
		AnalyzedCount: int32(an),
	}), nil
}

func (s *Server) AcknowledgeItem(ctx context.Context, req *connect.Request[wilmav1.AcknowledgeItemRequest]) (*connect.Response[wilmav1.AcknowledgeItemResponse], error) {
	info, marked, err := s.orch.AcknowledgeItem(ctx, req.Msg.ItemKind, req.Msg.ItemId, req.Msg.Actor)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(&wilmav1.AcknowledgeItemResponse{
		Acknowledged:      true,
		MarkedReadInWilma: marked,
		AcknowledgedAt:    info.AcknowledgedAt.Format(time.RFC3339),
	}), nil
}

func (s *Server) GetStatus(ctx context.Context, _ *connect.Request[wilmav1.GetStatusRequest]) (*connect.Response[wilmav1.GetStatusResponse], error) {
	st, err := s.store.GetServiceStatus(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	cfg, ver := s.orch.RuntimeConfig()
	nSync, nDig, nMon := s.orch.ScheduleSnapshot()
	lastSync := ""
	if st.LastSyncAt != nil {
		lastSync = st.LastSyncAt.Format(time.RFC3339)
	}
	fmtOpt := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.Format(time.RFC3339)
	}
	return connect.NewResponse(&wilmav1.GetStatusResponse{
		Version:                s.orch.Version(),
		ConfigVersion:          ver,
		Timezone:               cfg.Timezone,
		Languages:              cfg.Languages,
		AccountsCount:          int32(st.AccountsCount),
		StudentsCount:          int32(st.StudentsCount),
		TargetsCount:           int32(st.TargetsCount),
		PendingScreenCount:     int32(st.PendingScreenCount),
		PendingAnalyzeCount:    int32(st.PendingAnalyzeCount),
		UnackedActionableCount: int32(st.UnackedActionableCount),
		LastSyncAt:             lastSync,
		NextSyncAt:             fmtOpt(nSync),
		NextDigestAt:           fmtOpt(nDig),
		NextMonthlyReportAt:    fmtOpt(nMon),
	}), nil
}

// --- ConfigService ---

func (s *Server) GetConfig(ctx context.Context, _ *connect.Request[wilmav1.GetConfigRequest]) (*connect.Response[wilmav1.GetConfigResponse], error) {
	cfg, ver, err := s.store.LoadConfig(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	accts, err := s.store.ListAccounts(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	tgts, err := s.store.ListDeliveryTargets(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	pAccts := make([]*wilmav1.WilmaAccountProto, 0, len(accts))
	for _, a := range accts {
		pAccts = append(pAccts, &wilmav1.WilmaAccountProto{
			Id:            a.ID,
			Label:         a.Label,
			BaseUrl:       a.BaseURL,
			Username:      a.Username,
			PasswordEnv:   a.PasswordEnv,
			TotpSecretEnv: a.TOTPSecretEnv,
			MarkReadOnAck: a.MarkReadOnAck,
			Enabled:       a.Enabled,
		})
	}
	pTgts := make([]*wilmav1.DeliveryTargetProto, 0, len(tgts))
	for _, t := range tgts {
		pTgts = append(pTgts, deliveryTargetToProto(t))
	}
	return connect.NewResponse(&wilmav1.GetConfigResponse{
		Version:         ver,
		Runtime:         runtimeConfigToProto(cfg),
		Accounts:        pAccts,
		DeliveryTargets: pTgts,
	}), nil
}

func (s *Server) UpdateRuntimeConfig(ctx context.Context, req *connect.Request[wilmav1.UpdateRuntimeConfigRequest]) (*connect.Response[wilmav1.UpdateRuntimeConfigResponse], error) {
	cfg := runtimeConfigFromProto(req.Msg.Runtime)
	ver, err := s.store.SaveRuntimeConfig(ctx, cfg)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	_ = s.orch.ReloadConfig(ctx, "rpc")
	return connect.NewResponse(&wilmav1.UpdateRuntimeConfigResponse{
		Version: ver,
		Runtime: runtimeConfigToProto(cfg.Normalize()),
	}), nil
}

func (s *Server) UpsertAccount(ctx context.Context, req *connect.Request[wilmav1.UpsertAccountRequest]) (*connect.Response[wilmav1.UpsertAccountResponse], error) {
	a := req.Msg.Account
	if err := s.store.UpsertAccount(ctx, store.WilmaAccount{
		ID:            a.Id,
		Label:         a.Label,
		BaseURL:       a.BaseUrl,
		Username:      a.Username,
		PasswordEnv:   a.PasswordEnv,
		TOTPSecretEnv: a.TotpSecretEnv,
		MarkReadOnAck: a.MarkReadOnAck,
		Enabled:       a.Enabled,
	}); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	_ = s.orch.ReloadConfig(ctx, "rpc")
	return connect.NewResponse(&wilmav1.UpsertAccountResponse{Account: a}), nil
}

func (s *Server) UpdateStudentMetadata(ctx context.Context, req *connect.Request[wilmav1.UpdateStudentMetadataRequest]) (*connect.Response[wilmav1.UpdateStudentMetadataResponse], error) {
	m := req.Msg.Metadata
	err := s.store.UpdateStudentMetadata(ctx, req.Msg.StudentId, store.StudentMetadata{
		Nickname:       m.Nickname,
		SchoolLabel:    m.SchoolLabel,
		SchoolAddress:  m.SchoolAddress,
		CommuteTag:     m.CommuteTag,
		GradeScaleHint: m.GradeScaleHint,
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(&wilmav1.UpdateStudentMetadataResponse{
		StudentId: req.Msg.StudentId,
		Metadata:  m,
	}), nil
}

func (s *Server) UpsertDeliveryTarget(ctx context.Context, req *connect.Request[wilmav1.UpsertDeliveryTargetRequest]) (*connect.Response[wilmav1.UpsertDeliveryTargetResponse], error) {
	t := req.Msg.Target
	err := s.store.UpsertDeliveryTarget(ctx, store.DeliveryTarget{
		ID:                    t.Id,
		Kind:                  t.Kind,
		Name:                  t.Name,
		DestinationID:         t.DestinationId,
		TokenEnv:              t.TokenEnv,
		Language:              t.Language,
		AuthorizedUserIDs:     t.AuthorizedUserIds,
		StudentIDs:            t.StudentIds,
		ReceiveDailyDigest:    t.ReceiveDailyDigest,
		ReceiveUrgentAlerts:   t.ReceiveUrgentAlerts,
		ReceiveMonthlyReports: t.ReceiveMonthlyReports,
		QuietHoursStart:       t.QuietHoursStart,
		QuietHoursEnd:         t.QuietHoursEnd,
		InteractivePolling:    t.InteractivePolling,
		Enabled:               t.Enabled,
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	_ = s.orch.ReloadConfig(ctx, "rpc")
	return connect.NewResponse(&wilmav1.UpsertDeliveryTargetResponse{Target: t}), nil
}

func (s *Server) ReloadConfig(ctx context.Context, _ *connect.Request[wilmav1.ReloadConfigRequest]) (*connect.Response[wilmav1.ReloadConfigResponse], error) {
	if err := s.orch.ReloadConfig(ctx, "rpc"); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	_, ver := s.orch.RuntimeConfig()
	return connect.NewResponse(&wilmav1.ReloadConfigResponse{Version: ver, Reloaded: true}), nil
}

// --- SchoolService ---

func (s *Server) ListStudents(ctx context.Context, _ *connect.Request[wilmav1.ListStudentsRequest]) (*connect.Response[wilmav1.ListStudentsResponse], error) {
	students, err := s.store.ListStudents(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	out := make([]*wilmav1.StudentProto, 0, len(students))
	for _, st := range students {
		out = append(out, studentToProto(st))
	}
	return connect.NewResponse(&wilmav1.ListStudentsResponse{Students: out}), nil
}

func (s *Server) GetDayPlan(ctx context.Context, req *connect.Request[wilmav1.GetDayPlanRequest]) (*connect.Response[wilmav1.GetDayPlanResponse], error) {
	cfg, _ := s.orch.RuntimeConfig()
	loc, _ := time.LoadLocation(cfg.Timezone)
	if loc == nil {
		loc = time.UTC
	}
	now := time.Now().In(loc)
	date := req.Msg.Date
	if date == "" {
		date = now.Format("2006-01-02")
	}
	lang := req.Msg.Language
	if lang == "" {
		lang = cfg.DefaultLanguage()
	}
	students, err := s.selectStudents(ctx, req.Msg.StudentId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	plans := make([]*wilmav1.DayPlanProto, 0, len(students))
	for _, st := range students {
		p, err := s.store.GetDayPlan(ctx, st.ID, date, now, lang)
		if err != nil || p == nil {
			continue
		}
		plans = append(plans, dayPlanToProto(*p))
	}
	return connect.NewResponse(&wilmav1.GetDayPlanResponse{Plans: plans}), nil
}

func (s *Server) GetSchedule(ctx context.Context, req *connect.Request[wilmav1.GetScheduleRequest]) (*connect.Response[wilmav1.GetScheduleResponse], error) {
	cfg, _ := s.orch.RuntimeConfig()
	lang := req.Msg.Language
	if lang == "" {
		lang = cfg.DefaultLanguage()
	}
	from := req.Msg.FromDate
	to := req.Msg.ToDate
	if from == "" {
		from = time.Now().UTC().Format("2006-01-02")
	}
	if to == "" {
		to = from
	}
	students, err := s.selectStudents(ctx, req.Msg.StudentId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	var out []*wilmav1.StudentScheduleProto
	for _, st := range students {
		lessons, err := s.store.GetSchedule(ctx, st.ID, from, to, lang)
		if err != nil {
			continue
		}
		out = append(out, &wilmav1.StudentScheduleProto{
			Student: studentToProto(st),
			Lessons: lessonsToProto(lessons),
		})
	}
	return connect.NewResponse(&wilmav1.GetScheduleResponse{Schedules: out}), nil
}

func (s *Server) GetSummary(ctx context.Context, req *connect.Request[wilmav1.GetSummaryRequest]) (*connect.Response[wilmav1.GetSummaryResponse], error) {
	cfg, _ := s.orch.RuntimeConfig()
	loc, _ := time.LoadLocation(cfg.Timezone)
	if loc == nil {
		loc = time.UTC
	}
	now := time.Now().In(loc)
	date := req.Msg.Date
	if date == "" {
		date = now.Format("2006-01-02")
	}
	lang := req.Msg.Language
	if lang == "" {
		lang = cfg.DefaultLanguage()
	}
	students, err := s.selectStudents(ctx, req.Msg.StudentId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	var out []*wilmav1.StudentSummaryProto
	for _, st := range students {
		plan, _ := s.store.GetDayPlan(ctx, st.ID, date, now, lang)
		msgs, _ := s.store.ListRecentMessages(ctx, st.ID, 10, lang)
		hws, _ := s.store.ListRecentHomework(ctx, st.ID, 10, lang)
		exams, _ := s.store.ListUpcomingExams(ctx, st.ID, date, 14, lang)
		notes, _ := s.store.ListLessonNotes(ctx, st.ID, now.AddDate(0, 0, -14).Format("2006-01-02"), date, lang)
		ss := &wilmav1.StudentSummaryProto{
			Student:        studentToProto(st),
			RecentMessages: messagesToProto(msgs),
			RecentHomework: homeworkToProto(hws),
			UpcomingExams:  examsToProto(exams),
			RecentNotes:    notesToProto(notes),
		}
		if plan != nil {
			ss.DayPlan = dayPlanToProto(*plan)
		}
		out = append(out, ss)
	}
	return connect.NewResponse(&wilmav1.GetSummaryResponse{Summaries: out}), nil
}

func (s *Server) ListUpcomingExams(ctx context.Context, req *connect.Request[wilmav1.ListUpcomingExamsRequest]) (*connect.Response[wilmav1.ListUpcomingExamsResponse], error) {
	cfg, _ := s.orch.RuntimeConfig()
	lang := req.Msg.Language
	if lang == "" {
		lang = cfg.DefaultLanguage()
	}
	days := int(req.Msg.Days)
	if days <= 0 {
		days = 30
	}
	stuID := s.resolveStudentID(ctx, req.Msg.StudentId)
	exams, err := s.store.ListUpcomingExams(ctx, stuID, time.Now().UTC().Format("2006-01-02"), days, lang)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(&wilmav1.ListUpcomingExamsResponse{Exams: examsToProto(exams)}), nil
}

func (s *Server) ListGrades(ctx context.Context, req *connect.Request[wilmav1.ListGradesRequest]) (*connect.Response[wilmav1.ListGradesResponse], error) {
	cfg, _ := s.orch.RuntimeConfig()
	lang := req.Msg.Language
	if lang == "" {
		lang = cfg.DefaultLanguage()
	}
	stuID := s.resolveStudentID(ctx, req.Msg.StudentId)
	exams, courses, err := s.store.ListRecentGrades(ctx, stuID, req.Msg.SinceDate, lang)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	pCourses := make([]*wilmav1.CourseAssessmentProto, 0, len(courses))
	for _, c := range courses {
		pc := &wilmav1.CourseAssessmentProto{
			Id:                c.ID,
			StudentId:         c.StudentID,
			SubjectName:       c.SubjectName,
			SubjectTranslated: c.SubjectTranslated,
			CourseName:        c.CourseName,
			CourseCode:        c.CourseCode,
			Credits:           c.Credits,
			CompletedDate:     c.CompletedDate,
			GradeRaw:          c.GradeRaw,
			GradeKind:         c.GradeKind,
		}
		if c.GradeNumeric != nil {
			pc.GradeNumeric = *c.GradeNumeric
			pc.HasGradeNumeric = true
		}
		if c.ScorePct != nil {
			pc.ScorePct = *c.ScorePct
			pc.HasScorePct = true
		}
		pCourses = append(pCourses, pc)
	}
	return connect.NewResponse(&wilmav1.ListGradesResponse{
		ExamGrades:        examsToProto(exams),
		CourseAssessments: pCourses,
	}), nil
}

func (s *Server) ListLessonNotes(ctx context.Context, req *connect.Request[wilmav1.ListLessonNotesRequest]) (*connect.Response[wilmav1.ListLessonNotesResponse], error) {
	cfg, _ := s.orch.RuntimeConfig()
	lang := req.Msg.Language
	if lang == "" {
		lang = cfg.DefaultLanguage()
	}
	stuID := s.resolveStudentID(ctx, req.Msg.StudentId)
	notes, err := s.store.ListLessonNotes(ctx, stuID, req.Msg.FromDate, req.Msg.ToDate, lang)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(&wilmav1.ListLessonNotesResponse{Notes: notesToProto(notes)}), nil
}

func (s *Server) ListMonthlyReports(ctx context.Context, req *connect.Request[wilmav1.ListMonthlyReportsRequest]) (*connect.Response[wilmav1.ListMonthlyReportsResponse], error) {
	stuID := s.resolveStudentID(ctx, req.Msg.StudentId)
	reps, err := s.store.ListMonthlyReports(ctx, stuID, req.Msg.Language, int(req.Msg.Limit))
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	out := make([]*wilmav1.MonthlyReportProto, 0, len(reps))
	for _, r := range reps {
		out = append(out, &wilmav1.MonthlyReportProto{
			Id:             r.ID,
			StudentId:      r.StudentID,
			Year:           int32(r.Year),
			Month:          int32(r.Month),
			Language:       r.Language,
			ModelUsed:      r.ModelUsed,
			MarkdownBody:   r.MarkdownBody,
			StructuredJson: r.StructuredJSON,
			CreatedAt:      r.CreatedAt.Format(time.RFC3339),
		})
	}
	return connect.NewResponse(&wilmav1.ListMonthlyReportsResponse{Reports: out}), nil
}

// --- Helpers & Proto Mappers ---

func (s *Server) findStudent(ctx context.Context, idOrNumber string) (*store.Student, error) {
	if st, err := s.store.GetStudent(ctx, idOrNumber); err == nil && st != nil {
		return st, nil
	}
	all, err := s.store.ListStudents(ctx)
	if err != nil {
		return nil, err
	}
	for _, st := range all {
		if st.StudentNumber == idOrNumber || strings.EqualFold(st.Metadata.Nickname, idOrNumber) {
			cp := st
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *Server) resolveStudentID(ctx context.Context, idOrNumber string) string {
	if idOrNumber == "" {
		return ""
	}
	if st, err := s.findStudent(ctx, idOrNumber); err == nil && st != nil {
		return st.ID
	}
	return idOrNumber
}

func (s *Server) selectStudents(ctx context.Context, idOrNumber string) ([]store.Student, error) {
	if idOrNumber != "" {
		st, err := s.findStudent(ctx, idOrNumber)
		if err != nil || st == nil {
			return nil, err
		}
		return []store.Student{*st}, nil
	}
	return s.store.ListStudents(ctx)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func studentToProto(st store.Student) *wilmav1.StudentProto {
	return &wilmav1.StudentProto{
		Id:             st.ID,
		AccountId:      st.AccountID,
		StudentNumber:  st.StudentNumber,
		FullName:       st.FullName,
		DisplayName:    st.DisplayName(),
		ClassName:      st.ClassName,
		Role:           st.Role,
		SchoolLabel:    st.Metadata.SchoolLabel,
		SchoolAddress:  st.Metadata.SchoolAddress,
		CommuteTag:     st.Metadata.CommuteTag,
		GradeScaleHint: st.Metadata.GradeScaleHint,
		Active:         st.Active,
	}
}

func lessonsToProto(in []store.ScheduleLesson) []*wilmav1.ScheduleLessonProto {
	out := make([]*wilmav1.ScheduleLessonProto, 0, len(in))
	for _, l := range in {
		out = append(out, lessonToProto(l))
	}
	return out
}

func lessonToProto(l store.ScheduleLesson) *wilmav1.ScheduleLessonProto {
	return &wilmav1.ScheduleLessonProto{
		Date:              l.Date,
		DayOfWeek:         int32(l.DayOfWeek),
		Start:             l.Start,
		End:               l.End,
		Subject:           l.Subject,
		SubjectTranslated: l.SubjectTranslated,
		SubjectCode:       l.SubjectCode,
		Teacher:           l.Teacher,
		TeacherCode:       l.TeacherCode,
		Room:              l.Room,
		GroupId:           l.GroupID,
		Cancelled:         l.Cancelled,
	}
}

func dayPlanToProto(p store.DayPlan) *wilmav1.DayPlanProto {
	dp := &wilmav1.DayPlanProto{
		Student:                studentToProto(p.Student),
		Date:                   p.Date,
		IsSchoolDay:            p.IsSchoolDay,
		FirstLessonStart:       p.FirstLessonStart,
		LastLessonEnd:          p.LastLessonEnd,
		LessonCount:            int32(p.LessonCount),
		Lessons:                lessonsToProto(p.Lessons),
		UnackedActionableCount: int32(p.UnackedActionableCount),
		HomeworkCount:          int32(p.HomeworkCount),
		ExamsToday:             examsToProto(p.ExamsToday),
		HasScheduleOverride:    p.HasScheduleOverride,
		ScheduleOverrideReason: p.ScheduleOverrideReason,
		LocationOverride:       p.LocationOverride,
		ScheduleOverrideSource: p.ScheduleOverrideSource,
	}
	if p.NextLesson != nil {
		dp.NextLesson = lessonToProto(*p.NextLesson)
	}
	return dp
}

func examsToProto(in []store.ExamView) []*wilmav1.ExamProto {
	out := make([]*wilmav1.ExamProto, 0, len(in))
	for _, e := range in {
		pe := &wilmav1.ExamProto{
			Id:                    e.ID,
			StudentId:             e.StudentID,
			Date:                  e.Date,
			Time:                  e.Time,
			Name:                  e.Name,
			Subject:               e.Subject,
			SubjectTranslated:     e.SubjectTranslated,
			SubjectCode:           e.SubjectCode,
			Topic:                 e.TopicRaw,
			TopicTranslated:       e.TopicTranslated,
			Teacher:               e.Teacher,
			GradeRaw:              e.GradeRaw,
			GradeKind:             e.GradeKind,
			VerbalGrade:           e.VerbalGradeRaw,
			VerbalGradeTranslated: e.VerbalGradeTranslated,
		}
		if e.GradeNumeric != nil {
			pe.GradeNumeric = *e.GradeNumeric
			pe.HasGradeNumeric = true
		}
		if e.ScorePct != nil {
			pe.ScorePct = *e.ScorePct
			pe.HasScorePct = true
		}
		out = append(out, pe)
	}
	return out
}

func notesToProto(in []store.LessonNoteView) []*wilmav1.LessonNoteProto {
	out := make([]*wilmav1.LessonNoteProto, 0, len(in))
	for _, n := range in {
		out = append(out, &wilmav1.LessonNoteProto{
			Id:                   n.ID,
			StudentId:            n.StudentID,
			Date:                 n.Date,
			Start:                n.Start,
			End:                  n.End,
			Subject:              n.Subject,
			SubjectTranslated:    n.SubjectTranslated,
			TypeLabel:            n.TypeLabel,
			TypeLabelTranslated:  n.TypeLabelTranslated,
			TypeClass:            n.TypeClass,
			Teacher:              n.Teacher,
			NoteRaw:              n.NoteRaw,
			NoteTranslated:       n.NoteTranslated,
			Sentiment:            n.Sentiment,
			IsUnexplainedAbsence: n.IsUnexplainedAbsence,
			Acknowledged:         n.Acknowledged,
		})
	}
	return out
}

func homeworkToProto(in []store.HomeworkView) []*wilmav1.HomeworkProto {
	out := make([]*wilmav1.HomeworkProto, 0, len(in))
	for _, h := range in {
		out = append(out, &wilmav1.HomeworkProto{
			Id:                 h.ID,
			StudentId:          h.StudentID,
			Date:               h.Date,
			Subject:            h.Subject,
			SubjectTranslated:  h.SubjectTranslated,
			Teacher:            h.Teacher,
			HomeworkRaw:        h.HomeworkRaw,
			HomeworkTranslated: h.HomeworkTranslated,
		})
	}
	return out
}

func messagesToProto(in []store.MessageView) []*wilmav1.MessageSummaryProto {
	out := make([]*wilmav1.MessageSummaryProto, 0, len(in))
	for _, m := range in {
		out = append(out, &wilmav1.MessageSummaryProto{
			Id:                m.ID,
			StudentId:         m.StudentID,
			WilmaId:           m.WilmaID,
			SenderName:        m.SenderName,
			SentAt:            m.SentAt.Format(time.RFC3339),
			Subject:           m.Subject,
			TranslatedSubject: m.TranslatedSubject,
			Summary:           m.Summary,
			Urgency:           m.Urgency,
			NeedsReply:        m.NeedsReply,
			NeedsAction:       m.NeedsAction,
			Deadline:          m.Deadline,
			SuggestedReplyFi:  m.SuggestedReplyFI,
			Acknowledged:      m.Acknowledged,
		})
	}
	return out
}

func runtimeConfigToProto(c config.RuntimeConfig) *wilmav1.RuntimeConfigProto {
	return &wilmav1.RuntimeConfigProto{
		Languages:                 c.Languages,
		Timezone:                  c.Timezone,
		PreserveFinnishTerms:      c.PreserveFinnishTerms,
		LlmBaseUrl:                c.LLMBaseURL,
		LlmApiKeyEnv:              c.LLMAPIKeyEnv,
		DecisionModel:             c.DecisionModel,
		FlashModel:                c.FlashModel,
		TranslationModel:          c.TranslationModel,
		ThinkingModel:             c.ThinkingModel,
		TranslateAllMessages:      c.TranslateAllMessages,
		TranslationPromptExtra:    c.TranslationPromptExtra,
		MonthlyReportPromptExtra:  c.MonthlyReportPromptExtra,
		SyncCrons:                 c.SyncCrons,
		DailyDigestCrons:          c.DailyDigestCrons,
		MonthlyReportRule:         c.MonthlyReportRule,
		AlertOnUnexplainedAbsence: c.AlertOnUnexplainedAbsence,
		AlertOnSameDayScheduleChange: c.AlertOnSameDaySchedChange,
		AlertOnHighUrgencyMessage: c.AlertOnHighUrgencyMessage,
		AlertOnNewGrade:           c.AlertOnNewGrade,
		DocumentsDir:              c.DocumentsDir,
		DocumentsPathTemplate:     c.DocumentsPathTemplate,
		ExportBulletinPdfs:        c.ExportBulletinPDFs,
		ExportPrintouts:           c.ExportPrintouts,
		ExportDomainGauges:        c.ExportDomainGauges,
	}
}

func runtimeConfigFromProto(p *wilmav1.RuntimeConfigProto) config.RuntimeConfig {
	if p == nil {
		return config.DefaultRuntimeConfig()
	}
	return config.RuntimeConfig{
		Languages:                 p.Languages,
		Timezone:                  p.Timezone,
		PreserveFinnishTerms:      p.PreserveFinnishTerms,
		LLMBaseURL:                p.LlmBaseUrl,
		LLMAPIKeyEnv:              p.LlmApiKeyEnv,
		DecisionModel:             p.DecisionModel,
		FlashModel:                p.FlashModel,
		TranslationModel:          p.TranslationModel,
		ThinkingModel:             p.ThinkingModel,
		TranslateAllMessages:      p.TranslateAllMessages,
		TranslationPromptExtra:    p.TranslationPromptExtra,
		MonthlyReportPromptExtra:  p.MonthlyReportPromptExtra,
		SyncCrons:                 p.SyncCrons,
		DailyDigestCrons:          p.DailyDigestCrons,
		MonthlyReportRule:         p.MonthlyReportRule,
		AlertOnUnexplainedAbsence: p.AlertOnUnexplainedAbsence,
		AlertOnSameDaySchedChange: p.AlertOnSameDayScheduleChange,
		AlertOnHighUrgencyMessage: p.AlertOnHighUrgencyMessage,
		AlertOnNewGrade:           p.AlertOnNewGrade,
		DocumentsDir:              p.DocumentsDir,
		DocumentsPathTemplate:     p.DocumentsPathTemplate,
		ExportBulletinPDFs:        p.ExportBulletinPdfs,
		ExportPrintouts:           p.ExportPrintouts,
		ExportDomainGauges:        p.ExportDomainGauges,
	}.Normalize()
}

func deliveryTargetToProto(t store.DeliveryTarget) *wilmav1.DeliveryTargetProto {
	return &wilmav1.DeliveryTargetProto{
		Id:                    t.ID,
		Kind:                  t.Kind,
		Name:                  t.Name,
		DestinationId:         t.DestinationID,
		TokenEnv:              t.TokenEnv,
		Language:              t.Language,
		AuthorizedUserIds:     t.AuthorizedUserIDs,
		StudentIds:            t.StudentIDs,
		ReceiveDailyDigest:    t.ReceiveDailyDigest,
		ReceiveUrgentAlerts:   t.ReceiveUrgentAlerts,
		ReceiveMonthlyReports: t.ReceiveMonthlyReports,
		QuietHoursStart:       t.QuietHoursStart,
		QuietHoursEnd:         t.QuietHoursEnd,
		InteractivePolling:    t.InteractivePolling,
		Enabled:               t.Enabled,
	}
}
