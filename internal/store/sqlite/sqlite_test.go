package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-testfixtures/testfixtures/v3"

	"github.com/sergeybataev/wilma-hub/internal/config"
	"github.com/sergeybataev/wilma-hub/internal/store"
	"github.com/sergeybataev/wilma-hub/internal/store/sqlite"
	"github.com/sergeybataev/wilma-hub/internal/wilma"
)

func TestSQLiteStore_GooseFixturesAndLiveConfig(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	st, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := store.RunMigrations(ctx, "sqlite", st.DB()); err != nil {
		t.Fatalf("goose migrations failed: %v", err)
	}

	fixtures, err := testfixtures.New(
		testfixtures.Database(st.DB()),
		testfixtures.Dialect("sqlite"),
		testfixtures.Directory(filepath.Join("..", "..", "..", "testdata", "fixtures")),
	)
	if err != nil {
		t.Fatalf("testfixtures init failed: %v", err)
	}
	if err := fixtures.Load(); err != nil {
		t.Fatalf("testfixtures load failed: %v", err)
	}

	students, err := st.ListStudents(ctx)
	if err != nil || len(students) != 1 || students[0].DisplayName() != "Alex" {
		t.Fatalf("unexpected students: %+v err=%v", students, err)
	}

	// Verify WatchConfig fires on SaveRuntimeConfig
	watchCh, stop, err := st.WatchConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	cfg := config.DefaultRuntimeConfig()
	cfg.Languages = []string{"en", "it"}
	ver, err := st.SaveRuntimeConfig(ctx, cfg)
	if err != nil || ver < 1 {
		t.Fatalf("SaveRuntimeConfig failed: ver=%d err=%v", ver, err)
	}
	select {
	case <-watchCh:
	case <-time.After(time.Second):
		t.Fatal("expected WatchConfig notification after SaveRuntimeConfig")
	}

	// Verify UpsertFetchResult + multi-language translation cache + DayPlan
	snap := &wilma.FetchResult{
		StudentNumber: "10001",
		ScheduleFrom:  "2026-12-04",
		ScheduleTo:    "2026-12-04",
		FetchedEntities: map[wilma.EntityKind]bool{
			wilma.EntitySchedule: true,
			wilma.EntityExams:    true,
			wilma.EntityMessages: true,
		},
		Schedule: []wilma.ScheduleLesson{
			{Date: "2026-12-04", DayOfWeek: 5, Start: "08:15", End: "09:00", Subject: "Matematiikka", GroupID: 1},
			{Date: "2026-12-04", DayOfWeek: 5, Start: "09:15", End: "10:00", Subject: "Liikunta", GroupID: 2},
		},
		Exams: []wilma.Exam{
			{Date: "2026-12-01", Subject: "Matematiikka", Name: "Koe 2", Grade: "9½"},
		},
		Messages: []wilma.SchoolMessage{
			{WilmaID: 99, Folder: "inbox", Subject: "Retkipäivä", SenderName: "Teacher A", SentAt: time.Now().UTC(), Body: "Muistakaa eväät."},
		},
	}
	diff, err := st.UpsertFetchResult(ctx, "acct-1:10001", "2026-12-04", snap)
	if err != nil {
		t.Fatalf("UpsertFetchResult: %v", err)
	}
	if diff.NewExams != 1 || diff.NewGrades != 1 || diff.NewMessages != 1 {
		t.Fatalf("unexpected diff: %+v", diff)
	}

	if err := st.UpsertCachedTranslations(ctx, []store.TranslationCacheEntry{
		{Key: store.TranslationCacheKey{SourceText: "Matematiikka", Language: "en", Context: "subject"}, TranslatedText: "Mathematics", ModelUsed: "test"},
		{Key: store.TranslationCacheKey{SourceText: "Matematiikka", Language: "it", Context: "subject"}, TranslatedText: "Matematica", ModelUsed: "test"},
	}); err != nil {
		t.Fatal(err)
	}

	planEN, err := st.GetDayPlan(ctx, "acct-1:10001", "2026-12-04", time.Date(2026, 12, 4, 7, 30, 0, 0, time.UTC), "en")
	if err != nil {
		t.Fatal(err)
	}
	if !planEN.IsSchoolDay || planEN.FirstLessonStart != "08:15" || planEN.LastLessonEnd != "10:00" || planEN.Lessons[0].SubjectTranslated != "Mathematics" {
		t.Fatalf("unexpected EN day plan: %+v", planEN)
	}
	planIT, err := st.GetDayPlan(ctx, "acct-1:10001", "2026-12-04", time.Date(2026, 12, 4, 7, 30, 0, 0, time.UTC), "it")
	if err != nil || planIT.Lessons[0].SubjectTranslated != "Matematica" {
		t.Fatalf("unexpected IT day plan: %+v err=%v", planIT, err)
	}

	// Verify BuildMonthlyInput loads prior monthly reports for longitudinal trend comparison.
	if err := st.SaveMonthlyReport(ctx, store.MonthlyReport{
		StudentID:      "acct-1:10001",
		Year:           2026,
		Month:          time.November,
		Language:       "en",
		ModelUsed:      "gemini-4-hydrogen",
		MarkdownBody:   "# Nov report",
		StructuredJSON: `{"overall_trajectory":"improving","strengths":["Math"],"watch_outs":["Reading speed"],"guardian_recommendations":["Read 15 min/day"]}`,
		CreatedAt:      time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	mi, err := st.BuildMonthlyInput(ctx, "acct-1:10001", 2026, time.December, "en")
	if err != nil {
		t.Fatal(err)
	}
	if len(mi.PriorMonthlyReports) != 1 || mi.PriorMonthlyReports[0].OverallTrajectory != "improving" || len(mi.PriorMonthlyReports[0].WatchOuts) != 1 {
		t.Fatalf("expected 1 prior monthly report in MonthlyInput, got %+v", mi.PriorMonthlyReports)
	}
}
