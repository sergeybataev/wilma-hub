package sqlstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sergeybataev/wilma-hub/internal/config"
	"github.com/sergeybataev/wilma-hub/internal/grades"
	"github.com/sergeybataev/wilma-hub/internal/store"
	"github.com/sergeybataev/wilma-hub/internal/wilma"
)

// Dialect selects SQL placeholder and timestamp/boolean formatting.
type Dialect string

const (
	DialectPostgres Dialect = "postgres"
	DialectSQLite   Dialect = "sqlite"
)

// ConfigWatcher optionally provides external DB-driven change notifications (e.g. Postgres LISTEN/NOTIFY).
type ConfigWatcher func(ctx context.Context) (<-chan struct{}, func(), error)

// DBStore implements store.Store on top of standard database/sql for both PostgreSQL and SQLite.
type DBStore struct {
	db              *sql.DB
	dialect         Dialect
	externalWatcher ConfigWatcher

	mu       sync.Mutex
	watchers map[chan struct{}]struct{}
}

// New creates a new DBStore using an already-opened *sql.DB.
func New(db *sql.DB, dialect Dialect, externalWatcher ConfigWatcher) *DBStore {
	return &DBStore{
		db:              db,
		dialect:         dialect,
		externalWatcher: externalWatcher,
		watchers:        make(map[chan struct{}]struct{}),
	}
}

// DB exposes the underlying *sql.DB for migrations and test fixtures.
func (s *DBStore) DB() *sql.DB { return s.db }

func (s *DBStore) q(query string) string {
	if s.dialect != DialectPostgres {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 16)
	idx := 1
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(idx))
			idx++
		} else {
			b.WriteByte(query[i])
		}
	}
	return b.String()
}

func (s *DBStore) notifyLocal() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.watchers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (s *DBStore) formatTS(t time.Time) any {
	if s.dialect == DialectPostgres {
		return t.UTC()
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func (s *DBStore) formatTSPtr(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return s.formatTS(*t)
}

func parseTS(raw any) time.Time {
	switch v := raw.(type) {
	case time.Time:
		return v.UTC()
	case []byte:
		return parseTSString(string(v))
	case string:
		return parseTSString(v)
	default:
		return time.Time{}
	}
}

func parseTSString(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05",
		"2006-01-02",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func formatDateStr(raw any) string {
	switch v := raw.(type) {
	case time.Time:
		return v.Format("2006-01-02")
	case []byte:
		s := string(v)
		if len(s) >= 10 {
			return s[:10]
		}
		return s
	case string:
		if len(v) >= 10 {
			return v[:10]
		}
		return v
	default:
		return ""
	}
}

func boolArg(d Dialect, v bool) any {
	if d == DialectPostgres {
		return v
	}
	if v {
		return 1
	}
	return 0
}

func (s *DBStore) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }
func (s *DBStore) Close() error                   { return s.db.Close() }

// WatchConfig merges local change broadcasts with optional DB-level notifications (Postgres LISTEN/NOTIFY).
func (s *DBStore) WatchConfig(ctx context.Context) (<-chan struct{}, func(), error) {
	out := make(chan struct{}, 4)
	s.mu.Lock()
	s.watchers[out] = struct{}{}
	s.mu.Unlock()

	var extStop func()
	if s.externalWatcher != nil {
		extCh, stop, err := s.externalWatcher(ctx)
		if err == nil && extCh != nil {
			extStop = stop
			go func() {
				for {
					select {
					case <-ctx.Done():
						return
					case _, ok := <-extCh:
						if !ok {
							return
						}
						select {
						case out <- struct{}{}:
						default:
						}
					}
				}
			}()
		}
	}

	cleanup := func() {
		if extStop != nil {
			extStop()
		}
		s.mu.Lock()
		delete(s.watchers, out)
		s.mu.Unlock()
	}
	return out, cleanup, nil
}

// SeedBootstrap seeds initial runtime config, accounts, and delivery targets without overwriting existing rows unless overwrite=true.
func (s *DBStore) SeedBootstrap(ctx context.Context, cfg config.BootstrapConfig, overwrite bool) error {
	if cfg.Runtime != nil {
		norm := cfg.Runtime.Normalize()
		raw, err := json.Marshal(norm)
		if err != nil {
			return err
		}
		var stmt string
		if overwrite {
			stmt = `INSERT INTO runtime_config (id, version, config_json, updated_at) VALUES (1, 1, ?, ?)
			        ON CONFLICT (id) DO UPDATE SET version = runtime_config.version + 1, config_json = EXCLUDED.config_json, updated_at = EXCLUDED.updated_at`
		} else {
			stmt = `INSERT INTO runtime_config (id, version, config_json, updated_at) VALUES (1, 1, ?, ?)
			        ON CONFLICT (id) DO NOTHING`
		}
		if _, err := s.db.ExecContext(ctx, s.q(stmt), string(raw), s.formatTS(time.Now())); err != nil {
			return fmt.Errorf("seed runtime_config: %w", err)
		}
	} else {
		// Ensure default runtime_config row exists.
		defRaw, _ := json.Marshal(config.DefaultRuntimeConfig())
		_, _ = s.db.ExecContext(ctx, s.q(`INSERT INTO runtime_config (id, version, config_json, updated_at) VALUES (1, 1, ?, ?) ON CONFLICT (id) DO NOTHING`), string(defRaw), s.formatTS(time.Now()))
	}

	for _, a := range cfg.Accounts {
		enabled := true
		if a.Enabled != nil {
			enabled = *a.Enabled
		}
		if overwrite {
			if err := s.UpsertAccount(ctx, store.WilmaAccount{
				ID:            a.ID,
				Label:         a.Label,
				BaseURL:       a.BaseURL,
				Username:      a.Username,
				PasswordEnv:   a.PasswordEnv,
				TOTPSecretEnv: a.TOTPSecretEnv,
				MarkReadOnAck: a.MarkReadOnAck,
				Enabled:       enabled,
			}); err != nil {
				return err
			}
		} else {
			stmt := `INSERT INTO wilma_accounts (id, label, base_url, username, password_env, totp_secret_env, mark_read_on_ack, enabled, updated_at)
			         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (id) DO NOTHING`
			if _, err := s.db.ExecContext(ctx, s.q(stmt),
				a.ID, a.Label, a.BaseURL, a.Username, a.PasswordEnv, a.TOTPSecretEnv,
				boolArg(s.dialect, a.MarkReadOnAck), boolArg(s.dialect, enabled), s.formatTS(time.Now())); err != nil {
				return fmt.Errorf("seed account %q: %w", a.ID, err)
			}
		}
	}

	for _, t := range cfg.DeliveryTargets {
		boolVal := func(p *bool, def bool) bool {
			if p == nil {
				return def
			}
			return *p
		}
		lang := strings.ToLower(strings.TrimSpace(t.Language))
		if lang == "" {
			lang = "en"
		}
		dt := store.DeliveryTarget{
			ID:                    t.ID,
			Kind:                  strings.ToLower(t.Kind),
			Name:                  t.Name,
			DestinationID:         t.DestinationID,
			TokenEnv:              t.TokenEnv,
			Language:              lang,
			AuthorizedUserIDs:     t.AuthorizedUserIDs,
			StudentIDs:            t.StudentIDs,
			ReceiveDailyDigest:    boolVal(t.ReceiveDailyDigest, true),
			ReceiveUrgentAlerts:   boolVal(t.ReceiveUrgentAlerts, true),
			ReceiveMonthlyReports: boolVal(t.ReceiveMonthlyReports, true),
			QuietHoursStart:       t.QuietHoursStart,
			QuietHoursEnd:         t.QuietHoursEnd,
			InteractivePolling:    boolVal(t.InteractivePolling, true),
			Enabled:               boolVal(t.Enabled, true),
		}
		if overwrite {
			if err := s.UpsertDeliveryTarget(ctx, dt); err != nil {
				return err
			}
		} else {
			authJSON, _ := json.Marshal(nonNilSlice(dt.AuthorizedUserIDs))
			stuJSON, _ := json.Marshal(nonNilSlice(dt.StudentIDs))
			stmt := `INSERT INTO delivery_targets
			         (id, kind, name, destination_id, token_env, language, authorized_user_ids, student_ids,
			          receive_daily_digest, receive_urgent_alerts, receive_monthly_reports,
			          quiet_hours_start, quiet_hours_end, interactive_polling, enabled, updated_at)
			         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (id) DO NOTHING`
			if _, err := s.db.ExecContext(ctx, s.q(stmt),
				dt.ID, dt.Kind, dt.Name, dt.DestinationID, dt.TokenEnv, dt.Language,
				string(authJSON), string(stuJSON),
				boolArg(s.dialect, dt.ReceiveDailyDigest),
				boolArg(s.dialect, dt.ReceiveUrgentAlerts),
				boolArg(s.dialect, dt.ReceiveMonthlyReports),
				dt.QuietHoursStart, dt.QuietHoursEnd,
				boolArg(s.dialect, dt.InteractivePolling),
				boolArg(s.dialect, dt.Enabled),
				s.formatTS(time.Now()),
			); err != nil {
				return fmt.Errorf("seed delivery_target %q: %w", dt.ID, err)
			}
		}
	}
	return nil
}

func (s *DBStore) LoadConfig(ctx context.Context) (config.RuntimeConfig, int64, error) {
	var ver int64
	var raw string
	err := s.db.QueryRowContext(ctx, s.q(`SELECT version, config_json FROM runtime_config WHERE id = 1`)).Scan(&ver, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return config.DefaultRuntimeConfig(), 0, nil
	}
	if err != nil {
		return config.DefaultRuntimeConfig(), 0, err
	}
	cfg := config.DefaultRuntimeConfig()
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return cfg, ver, fmt.Errorf("unmarshal runtime_config: %w", err)
	}
	return cfg.Normalize(), ver, nil
}

func (s *DBStore) SaveRuntimeConfig(ctx context.Context, cfg config.RuntimeConfig) (int64, error) {
	norm := cfg.Normalize()
	raw, err := json.Marshal(norm)
	if err != nil {
		return 0, err
	}
	stmt := `INSERT INTO runtime_config (id, version, config_json, updated_at) VALUES (1, 1, ?, ?)
	         ON CONFLICT (id) DO UPDATE SET version = runtime_config.version + 1, config_json = EXCLUDED.config_json, updated_at = EXCLUDED.updated_at`
	if _, err := s.db.ExecContext(ctx, s.q(stmt), string(raw), s.formatTS(time.Now())); err != nil {
		return 0, err
	}
	var ver int64
	_ = s.db.QueryRowContext(ctx, s.q(`SELECT version FROM runtime_config WHERE id = 1`)).Scan(&ver)
	s.notifyLocal()
	return ver, nil
}

func (s *DBStore) ListAccounts(ctx context.Context) ([]store.WilmaAccount, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT id, label, base_url, username, password_env, totp_secret_env, mark_read_on_ack, enabled, updated_at FROM wilma_accounts ORDER BY id`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.WilmaAccount
	for rows.Next() {
		var a store.WilmaAccount
		var upd any
		if err := rows.Scan(&a.ID, &a.Label, &a.BaseURL, &a.Username, &a.PasswordEnv, &a.TOTPSecretEnv, &a.MarkReadOnAck, &a.Enabled, &upd); err != nil {
			return nil, err
		}
		a.UpdatedAt = parseTS(upd)
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *DBStore) UpsertAccount(ctx context.Context, a store.WilmaAccount) error {
	if a.ID == "" {
		a.ID = uuid.NewString()
	}
	stmt := `INSERT INTO wilma_accounts (id, label, base_url, username, password_env, totp_secret_env, mark_read_on_ack, enabled, updated_at)
	         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	         ON CONFLICT (id) DO UPDATE SET
	           label = EXCLUDED.label,
	           base_url = EXCLUDED.base_url,
	           username = EXCLUDED.username,
	           password_env = EXCLUDED.password_env,
	           totp_secret_env = EXCLUDED.totp_secret_env,
	           mark_read_on_ack = EXCLUDED.mark_read_on_ack,
	           enabled = EXCLUDED.enabled,
	           updated_at = EXCLUDED.updated_at`
	_, err := s.db.ExecContext(ctx, s.q(stmt),
		a.ID, a.Label, a.BaseURL, a.Username, a.PasswordEnv, a.TOTPSecretEnv,
		boolArg(s.dialect, a.MarkReadOnAck), boolArg(s.dialect, a.Enabled), s.formatTS(time.Now()))
	if err == nil {
		s.notifyLocal()
	}
	return err
}

func (s *DBStore) UpsertStudents(ctx context.Context, accountID string, discovered []wilma.StudentInfo, overrides map[string]store.StudentMetadata) ([]store.Student, error) {
	now := s.formatTS(time.Now())
	for _, st := range discovered {
		id := accountID + ":" + st.StudentNumber
		role := st.Role
		if role == "" {
			role = "guardian"
		}
		meta := store.StudentMetadata{}
		if overrides != nil {
			if ov, ok := overrides[st.StudentNumber]; ok {
				meta = ov
			}
		}
		metaBytes, _ := json.Marshal(meta)
		stmt := `INSERT INTO students (id, account_id, student_number, full_name, class_name, role, metadata_json, active, last_seen_at)
		         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		         ON CONFLICT (account_id, student_number) DO UPDATE SET
		           full_name = EXCLUDED.full_name,
		           class_name = CASE WHEN EXCLUDED.class_name <> '' THEN EXCLUDED.class_name ELSE students.class_name END,
		           role = EXCLUDED.role,
		           active = EXCLUDED.active,
		           last_seen_at = EXCLUDED.last_seen_at`
		if _, err := s.db.ExecContext(ctx, s.q(stmt), id, accountID, st.StudentNumber, st.Name, st.ClassName, role, string(metaBytes), boolArg(s.dialect, true), now); err != nil {
			return nil, fmt.Errorf("upsert student %s: %w", st.StudentNumber, err)
		}
		// Apply non-empty bootstrap override fields if metadata is still empty.
		if overrides != nil {
			if ov, ok := overrides[st.StudentNumber]; ok {
				existing, err := s.GetStudent(ctx, id)
				if err == nil && existing != nil && existing.Metadata == (store.StudentMetadata{}) {
					_ = s.UpdateStudentMetadata(ctx, existing.ID, ov)
				}
			}
		}
	}
	all, err := s.ListStudents(ctx)
	if err != nil {
		return nil, err
	}
	var out []store.Student
	for _, st := range all {
		if st.AccountID == accountID {
			out = append(out, st)
		}
	}
	return out, nil
}

func (s *DBStore) ListStudents(ctx context.Context) ([]store.Student, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT id, account_id, student_number, full_name, class_name, role, metadata_json, active, last_seen_at FROM students ORDER BY id`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.Student
	for rows.Next() {
		st, err := scanStudent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

func (s *DBStore) GetStudent(ctx context.Context, studentID string) (*store.Student, error) {
	row := s.db.QueryRowContext(ctx, s.q(`SELECT id, account_id, student_number, full_name, class_name, role, metadata_json, active, last_seen_at FROM students WHERE id = ?`), studentID)
	st, err := scanStudent(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &st, nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanStudent(sc scanner) (store.Student, error) {
	var st store.Student
	var metaRaw string
	var seen any
	if err := sc.Scan(&st.ID, &st.AccountID, &st.StudentNumber, &st.FullName, &st.ClassName, &st.Role, &metaRaw, &st.Active, &seen); err != nil {
		return st, err
	}
	_ = json.Unmarshal([]byte(metaRaw), &st.Metadata)
	st.LastSeenAt = parseTS(seen)
	return st, nil
}

func (s *DBStore) UpdateStudentMetadata(ctx context.Context, studentID string, meta store.StudentMetadata) error {
	b, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, s.q(`UPDATE students SET metadata_json = ? WHERE id = ?`), string(b), studentID)
	if err == nil {
		s.notifyLocal()
	}
	return err
}

func (s *DBStore) ListDeliveryTargets(ctx context.Context) ([]store.DeliveryTarget, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT id, kind, name, destination_id, token_env, language, authorized_user_ids, student_ids,
	    receive_daily_digest, receive_urgent_alerts, receive_monthly_reports, quiet_hours_start, quiet_hours_end, interactive_polling, enabled, updated_at
	    FROM delivery_targets ORDER BY id`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.DeliveryTarget
	for rows.Next() {
		var t store.DeliveryTarget
		var authRaw, stuRaw string
		var upd any
		if err := rows.Scan(&t.ID, &t.Kind, &t.Name, &t.DestinationID, &t.TokenEnv, &t.Language, &authRaw, &stuRaw,
			&t.ReceiveDailyDigest, &t.ReceiveUrgentAlerts, &t.ReceiveMonthlyReports,
			&t.QuietHoursStart, &t.QuietHoursEnd, &t.InteractivePolling, &t.Enabled, &upd); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(authRaw), &t.AuthorizedUserIDs)
		_ = json.Unmarshal([]byte(stuRaw), &t.StudentIDs)
		t.UpdatedAt = parseTS(upd)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *DBStore) UpsertDeliveryTarget(ctx context.Context, dt store.DeliveryTarget) error {
	if dt.ID == "" {
		dt.ID = uuid.NewString()
	}
	if dt.Language == "" {
		dt.Language = "en"
	}
	authJSON, _ := json.Marshal(nonNilSlice(dt.AuthorizedUserIDs))
	stuJSON, _ := json.Marshal(nonNilSlice(dt.StudentIDs))
	stmt := `INSERT INTO delivery_targets
	         (id, kind, name, destination_id, token_env, language, authorized_user_ids, student_ids,
	          receive_daily_digest, receive_urgent_alerts, receive_monthly_reports,
	          quiet_hours_start, quiet_hours_end, interactive_polling, enabled, updated_at)
	         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	         ON CONFLICT (id) DO UPDATE SET
	           kind = EXCLUDED.kind,
	           name = EXCLUDED.name,
	           destination_id = EXCLUDED.destination_id,
	           token_env = EXCLUDED.token_env,
	           language = EXCLUDED.language,
	           authorized_user_ids = EXCLUDED.authorized_user_ids,
	           student_ids = EXCLUDED.student_ids,
	           receive_daily_digest = EXCLUDED.receive_daily_digest,
	           receive_urgent_alerts = EXCLUDED.receive_urgent_alerts,
	           receive_monthly_reports = EXCLUDED.receive_monthly_reports,
	           quiet_hours_start = EXCLUDED.quiet_hours_start,
	           quiet_hours_end = EXCLUDED.quiet_hours_end,
	           interactive_polling = EXCLUDED.interactive_polling,
	           enabled = EXCLUDED.enabled,
	           updated_at = EXCLUDED.updated_at`
	_, err := s.db.ExecContext(ctx, s.q(stmt),
		dt.ID, strings.ToLower(dt.Kind), dt.Name, dt.DestinationID, dt.TokenEnv, strings.ToLower(dt.Language),
		string(authJSON), string(stuJSON),
		boolArg(s.dialect, dt.ReceiveDailyDigest),
		boolArg(s.dialect, dt.ReceiveUrgentAlerts),
		boolArg(s.dialect, dt.ReceiveMonthlyReports),
		dt.QuietHoursStart, dt.QuietHoursEnd,
		boolArg(s.dialect, dt.InteractivePolling),
		boolArg(s.dialect, dt.Enabled),
		s.formatTS(time.Now()),
	)
	if err == nil {
		s.notifyLocal()
	}
	return err
}

func (s *DBStore) UpsertFetchResult(ctx context.Context, studentID string, todayDate string, res *wilma.FetchResult) (*store.DiffSummary, error) {
	diff := &store.DiffSummary{}
	now := s.formatTS(time.Now())
	todayT, err := time.Parse("2006-01-02", todayDate)
	if err != nil {
		todayT = time.Now().UTC()
	}
	historicalCutoff := todayT.AddDate(0, 0, -7).Format("2006-01-02")
	silentNotifAt := func(itemDate string) any {
		if res.IsBackfill {
			return now
		}
		if itemDate != "" && itemDate < historicalCutoff {
			return now
		}
		return nil
	}

	if res.ClassName != "" {
		_, _ = s.db.ExecContext(ctx, s.q(`UPDATE students SET class_name = ? WHERE id = ?`), res.ClassName, studentID)
	}

	// 1. Schedule lessons + same-day diff detection
	if res.FetchedEntities[wilma.EntitySchedule] && len(res.Schedule) > 0 {
		prevToday, _ := s.GetSchedule(ctx, studentID, todayDate, todayDate, "")
		prevMap := make(map[string]store.ScheduleLesson, len(prevToday))
		for _, l := range prevToday {
			if !l.Cancelled {
				prevMap[fmt.Sprintf("%s|%d", l.Start, l.GroupID)] = l
			}
		}

		// Mark lessons in range as potentially updated; track active keys for today.
		newTodayKeys := make(map[string]bool)
		for _, l := range res.Schedule {
			stmt := `INSERT INTO schedule_lessons (student_id, lesson_date, start_time, end_time, day_of_week, subject, subject_code, teacher, teacher_code, room, group_id, cancelled, first_seen_at, updated_at)
			         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			         ON CONFLICT (student_id, lesson_date, start_time, group_id) DO UPDATE SET
			           end_time = EXCLUDED.end_time,
			           day_of_week = EXCLUDED.day_of_week,
			           subject = EXCLUDED.subject,
			           subject_code = EXCLUDED.subject_code,
			           teacher = EXCLUDED.teacher,
			           teacher_code = EXCLUDED.teacher_code,
			           room = EXCLUDED.room,
			           cancelled = EXCLUDED.cancelled,
			           updated_at = EXCLUDED.updated_at`
			if _, err := s.db.ExecContext(ctx, s.q(stmt),
				studentID, l.Date, l.Start, l.End, l.DayOfWeek, l.Subject, l.SubjectCode, l.Teacher, l.TeacherCode, l.Room, l.GroupID,
				boolArg(s.dialect, false), now, now); err != nil {
				return diff, fmt.Errorf("upsert schedule_lesson: %w", err)
			}
			if l.Date == todayDate {
				k := fmt.Sprintf("%s|%d", l.Start, l.GroupID)
				newTodayKeys[k] = true
				if len(prevMap) > 0 {
					if _, existed := prevMap[k]; !existed {
						diff.SameDayScheduleChange = append(diff.SameDayScheduleChange, store.ScheduleChangeEvent{
							StudentID: studentID,
							Date:      todayDate,
							Detail:    fmt.Sprintf("Added/moved lesson %s-%s %s", l.Start, l.End, l.Subject),
						})
					}
				}
			}
		}
		if len(prevMap) > 0 && res.ScheduleFrom <= todayDate && res.ScheduleTo >= todayDate {
			for k, old := range prevMap {
				if !newTodayKeys[k] {
					_, _ = s.db.ExecContext(ctx, s.q(`UPDATE schedule_lessons SET cancelled = ?, updated_at = ? WHERE student_id = ? AND lesson_date = ? AND start_time = ? AND group_id = ?`),
						boolArg(s.dialect, true), now, studentID, todayDate, old.Start, old.GroupID)
					diff.SameDayScheduleChange = append(diff.SameDayScheduleChange, store.ScheduleChangeEvent{
						StudentID: studentID,
						Date:      todayDate,
						Detail:    fmt.Sprintf("Cancelled/removed lesson %s-%s %s", old.Start, old.End, old.Subject),
					})
				}
			}
		}
	}

	// 2. School Messages
	for _, m := range res.Messages {
		repliesJSON, _ := json.Marshal(nonNilReplies(m.Replies))
		var invArg any
		if m.Invitation != nil {
			b, _ := json.Marshal(m.Invitation)
			invArg = string(b)
		}
		hash := contentHash(m.Subject, m.Body, string(repliesJSON))

		var existingID, existingHash string
		err := s.db.QueryRowContext(ctx, s.q(`SELECT id, content_hash FROM school_messages WHERE student_id = ? AND wilma_id = ?`), studentID, m.WilmaID).Scan(&existingID, &existingHash)
		if errors.Is(err, sql.ErrNoRows) {
			sentAt := m.SentAt
			if sentAt.IsZero() {
				sentAt = time.Now().UTC()
			}
			silentTS := silentNotifAt(sentAt.Format("2006-01-02"))
			stmt := `INSERT INTO school_messages
			         (id, student_id, wilma_id, folder, subject, sender_name, sent_at, unread_in_wilma, body_raw, replies_json, invitation_json, content_hash, digest_sent_at, urgent_alert_sent_at, fetched_at)
			         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
			if _, err := s.db.ExecContext(ctx, s.q(stmt),
				uuid.NewString(), studentID, m.WilmaID, m.Folder, m.Subject, m.SenderName, s.formatTS(sentAt),
				boolArg(s.dialect, m.Unread), m.Body, string(repliesJSON), invArg, hash, silentTS, silentTS, now); err != nil {
				return diff, fmt.Errorf("insert school_message %d: %w", m.WilmaID, err)
			}
			diff.NewMessages++
		} else if err == nil {
			if existingHash != hash && m.Body != "" {
				// New reply or body update: re-queue for screening/translation without resetting ack if untouched.
				stmt := `UPDATE school_messages SET folder = ?, subject = ?, sender_name = ?, unread_in_wilma = ?, body_raw = ?, replies_json = ?, invitation_json = ?, content_hash = ?, screened_at = NULL, fetched_at = ? WHERE id = ?`
				_, _ = s.db.ExecContext(ctx, s.q(stmt), m.Folder, m.Subject, m.SenderName, boolArg(s.dialect, m.Unread), m.Body, string(repliesJSON), invArg, hash, now, existingID)
			} else {
				_, _ = s.db.ExecContext(ctx, s.q(`UPDATE school_messages SET unread_in_wilma = ?, folder = ?, fetched_at = ? WHERE id = ?`), boolArg(s.dialect, m.Unread), m.Folder, now, existingID)
			}
		}
	}

	// 3. Bulletins
	for _, b := range res.Bulletins {
		resJSON, _ := json.Marshal(nonNilResources(b.Resources))
		hash := contentHash(b.Title, b.Subtitle, b.Body)
		var existingID, existingHash string
		err := s.db.QueryRowContext(ctx, s.q(`SELECT id, content_hash FROM bulletins WHERE student_id = ? AND wilma_id = ?`), studentID, b.WilmaID).Scan(&existingID, &existingHash)
		if errors.Is(err, sql.ErrNoRows) {
			pubDate := ""
			if b.PublishedAt != nil && !b.PublishedAt.IsZero() {
				pubDate = b.PublishedAt.Format("2006-01-02")
			}
			silentTS := silentNotifAt(pubDate)
			if b.Archived && silentTS == nil {
				silentTS = now
			}
			stmt := `INSERT INTO bulletins
			         (id, student_id, wilma_id, title, subtitle, author, published_at, pinned, archived, body_raw, resources_json, content_hash, digest_sent_at, urgent_alert_sent_at, fetched_at)
			         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
			if _, err := s.db.ExecContext(ctx, s.q(stmt),
				uuid.NewString(), studentID, b.WilmaID, b.Title, b.Subtitle, b.Author, s.formatTSPtr(b.PublishedAt),
				boolArg(s.dialect, b.Pinned), boolArg(s.dialect, b.Archived), b.Body, string(resJSON), hash, silentTS, silentTS, now); err != nil {
				return diff, fmt.Errorf("insert bulletin %d: %w", b.WilmaID, err)
			}
			diff.NewBulletins++
		} else if err == nil && existingHash != hash && b.Body != "" {
			stmt := `UPDATE bulletins SET title = ?, subtitle = ?, author = ?, pinned = ?, archived = ?, body_raw = ?, resources_json = ?, content_hash = ?, screened_at = NULL, fetched_at = ? WHERE id = ?`
			_, _ = s.db.ExecContext(ctx, s.q(stmt), b.Title, b.Subtitle, b.Author, boolArg(s.dialect, b.Pinned), boolArg(s.dialect, b.Archived), b.Body, string(resJSON), hash, now, existingID)
		}
	}

	// 4. Exams & Exam Grades
	for _, e := range res.Exams {
		if e.Date == "" {
			continue
		}
		norm := grades.Normalize(e.Grade)
		var existingID, existingGrade string
		err := s.db.QueryRowContext(ctx, s.q(`SELECT id, grade_raw FROM exams WHERE student_id = ? AND exam_date = ? AND subject = ? AND name = ?`),
			studentID, e.Date, e.Subject, e.Name).Scan(&existingID, &existingGrade)
		var seenArg any
		if e.SeenDate != "" {
			seenArg = e.SeenDate
		}
		var gradedAt any
		if e.Grade != "" || e.VerbalGrade != "" {
			gradedAt = now
		}
		if errors.Is(err, sql.ErrNoRows) {
			silentTS := silentNotifAt(e.Date)
			stmt := `INSERT INTO exams
			         (id, student_id, wilma_id, exam_date, exam_time, name, subject, subject_code, topic_raw, teacher, grade_raw, grade_numeric, score_pct, grade_kind, verbal_grade_raw, seen_in_wilma_date, graded_at, digest_sent_at, urgent_alert_sent_at, fetched_at)
			         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
			if _, err := s.db.ExecContext(ctx, s.q(stmt),
				uuid.NewString(), studentID, e.WilmaID, e.Date, e.Time, e.Name, e.Subject, e.SubjectCode, e.Topic, e.Teacher,
				e.Grade, norm.GradeNumeric, norm.ScorePct, string(norm.Kind), e.VerbalGrade, seenArg, gradedAt, silentTS, silentTS, now); err != nil {
				return diff, fmt.Errorf("insert exam: %w", err)
			}
			diff.NewExams++
			if e.Grade != "" {
				diff.NewGrades++
			}
		} else if err == nil {
			newlyGraded := existingGrade == "" && e.Grade != ""
			stmt := `UPDATE exams SET
			           exam_time = CASE WHEN ? <> '' THEN ? ELSE exam_time END,
			           topic_raw = CASE WHEN ? <> '' THEN ? ELSE topic_raw END,
			           teacher = CASE WHEN ? <> '' THEN ? ELSE teacher END,
			           grade_raw = CASE WHEN ? <> '' THEN ? ELSE grade_raw END,
			           grade_numeric = COALESCE(?, grade_numeric),
			           score_pct = COALESCE(?, score_pct),
			           grade_kind = CASE WHEN ? <> '' THEN ? ELSE grade_kind END,
			           verbal_grade_raw = CASE WHEN ? <> '' THEN ? ELSE verbal_grade_raw END,
			           seen_in_wilma_date = COALESCE(?, seen_in_wilma_date),
			           graded_at = COALESCE(graded_at, ?),
			           fetched_at = ?
			         WHERE id = ?`
			_, _ = s.db.ExecContext(ctx, s.q(stmt),
				e.Time, e.Time, e.Topic, e.Topic, e.Teacher, e.Teacher,
				e.Grade, e.Grade, norm.GradeNumeric, norm.ScorePct, string(norm.Kind), string(norm.Kind),
				e.VerbalGrade, e.VerbalGrade, seenArg, gradedAt, now, existingID)
			if newlyGraded {
				diff.NewGrades++
			}
		}
	}

	// 5. Course Assessments (Gradebook)
	for _, ca := range res.CourseAssessments {
		norm := grades.Normalize(ca.Grade)
		var compDate any
		if ca.CompletedDate != "" {
			compDate = ca.CompletedDate
		}
		stmt := `INSERT INTO course_assessments
		         (id, student_id, subject_name, course_name, course_code, credits, completed_date, grade_raw, grade_numeric, score_pct, grade_kind, first_seen_at, updated_at)
		         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		         ON CONFLICT (student_id, subject_name, course_name, course_code) DO UPDATE SET
		           credits = EXCLUDED.credits,
		           completed_date = COALESCE(EXCLUDED.completed_date, course_assessments.completed_date),
		           grade_raw = CASE WHEN EXCLUDED.grade_raw <> '' THEN EXCLUDED.grade_raw ELSE course_assessments.grade_raw END,
		           grade_numeric = COALESCE(EXCLUDED.grade_numeric, course_assessments.grade_numeric),
		           score_pct = COALESCE(EXCLUDED.score_pct, course_assessments.score_pct),
		           grade_kind = EXCLUDED.grade_kind,
		           updated_at = EXCLUDED.updated_at`
		if _, err := s.db.ExecContext(ctx, s.q(stmt),
			uuid.NewString(), studentID, ca.SubjectName, ca.CourseName, ca.CourseCode, ca.Credits, compDate,
			ca.Grade, norm.GradeNumeric, norm.ScorePct, string(norm.Kind), now, now); err != nil {
			return diff, fmt.Errorf("upsert course_assessment: %w", err)
		}
	}

	// 6. Homework
	for _, hw := range res.Homework {
		hwText := strings.TrimSpace(hw.Homework)
		if hw.Date == "" || hwText == "" || hwText == "-" {
			continue
		}
		silentTS := silentNotifAt(hw.Date)
		stmt := `INSERT INTO homework_items (id, student_id, homework_date, subject, subject_code, teacher, homework_raw, digest_sent_at, fetched_at)
		         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (student_id, homework_date, subject, homework_raw) DO NOTHING`
		execRes, err := s.db.ExecContext(ctx, s.q(stmt),
			uuid.NewString(), studentID, hw.Date, hw.Subject, hw.SubjectCode, hw.Teacher, hwText, silentTS, now)
		if err == nil {
			if n, _ := execRes.RowsAffected(); n > 0 {
				diff.NewHomework++
			}
		}
	}

	// 7. Lesson Notes
	for _, ln := range res.LessonNotes {
		if ln.Date == "" {
			continue
		}
		sentiment, unexplained := classifyLessonNoteHeuristic(ln.TypeLabel, ln.Note)
		silentTS := silentNotifAt(ln.Date)
		stmt := `INSERT INTO lesson_notes
		         (id, student_id, note_date, start_time, end_time, subject, type_label, type_class, teacher, note_raw, sentiment, is_unexplained_absence, digest_sent_at, urgent_alert_sent_at, fetched_at)
		         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		         ON CONFLICT (student_id, note_date, start_time, subject, type_label, note_raw) DO NOTHING`
		execRes, err := s.db.ExecContext(ctx, s.q(stmt),
			uuid.NewString(), studentID, ln.Date, ln.Start, ln.End, ln.Subject, ln.TypeLabel, ln.TypeClass, ln.Teacher, ln.Note,
			sentiment, boolArg(s.dialect, unexplained), silentTS, silentTS, now)
		if err == nil {
			if n, _ := execRes.RowsAffected(); n > 0 {
				diff.NewLessonNotes++
			}
		}
	}

	return diff, nil
}

func (s *DBStore) UpsertScheduleOverride(ctx context.Context, ov store.ScheduleOverride) error {
	if ov.ID == "" {
		ov.ID = uuid.NewString()
	}
	if ov.Date == "" || ov.StudentID == "" {
		return nil
	}
	now := s.formatTS(time.Now())
	stmt := `INSERT INTO schedule_overrides
	         (id, student_id, override_date, source_kind, source_id, override_start_time, override_end_time, no_school, location_override, reason, confidence, active, created_at, updated_at)
	         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	         ON CONFLICT (student_id, override_date, source_kind, source_id) DO UPDATE SET
	           override_start_time = EXCLUDED.override_start_time,
	           override_end_time = EXCLUDED.override_end_time,
	           no_school = EXCLUDED.no_school,
	           location_override = EXCLUDED.location_override,
	           reason = EXCLUDED.reason,
	           confidence = EXCLUDED.confidence,
	           active = EXCLUDED.active,
	           updated_at = EXCLUDED.updated_at`
	_, err := s.db.ExecContext(ctx, s.q(stmt),
		ov.ID, ov.StudentID, ov.Date, ov.SourceKind, ov.SourceID,
		ov.OverrideStartTime, ov.OverrideEndTime, boolArg(s.dialect, ov.NoSchool),
		ov.LocationOverride, ov.Reason, ov.Confidence, boolArg(s.dialect, ov.Active), now, now)
	return err
}

func (s *DBStore) ListScheduleOverrides(ctx context.Context, studentID, fromDate, toDate string) ([]store.ScheduleOverride, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT id, student_id, override_date, source_kind, source_id, override_start_time, override_end_time, no_school, location_override, reason, confidence, active
		FROM schedule_overrides
		WHERE student_id = ? AND active = ? AND override_date >= ? AND override_date <= ?
		ORDER BY override_date ASC, updated_at DESC`), studentID, boolArg(s.dialect, true), fromDate, toDate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.ScheduleOverride
	for rows.Next() {
		var ov store.ScheduleOverride
		var dt any
		if err := rows.Scan(&ov.ID, &ov.StudentID, &dt, &ov.SourceKind, &ov.SourceID,
			&ov.OverrideStartTime, &ov.OverrideEndTime, &ov.NoSchool, &ov.LocationOverride,
			&ov.Reason, &ov.Confidence, &ov.Active); err != nil {
			return nil, err
		}
		ov.Date = formatDateStr(dt)
		out = append(out, ov)
	}
	return out, rows.Err()
}

func (s *DBStore) RecordSyncRun(ctx context.Context, run store.SyncRun) error {
	if run.ID == "" {
		run.ID = uuid.NewString()
	}
	_, err := s.db.ExecContext(ctx, s.q(`INSERT INTO sync_runs (id, account_id, profile, status, summary_json, started_at, finished_at) VALUES (?, ?, ?, ?, ?, ?, ?)`),
		run.ID, run.AccountID, run.Profile, run.Status, run.SummaryJSON, s.formatTS(run.StartedAt), s.formatTS(run.FinishedAt))
	return err
}

func (s *DBStore) GetSchedule(ctx context.Context, studentID, fromDate, toDate, language string) ([]store.ScheduleLesson, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT l.student_id, l.lesson_date, l.day_of_week, l.start_time, l.end_time,
		       l.subject, COALESCE(tc.translated_text, ''), l.subject_code, l.teacher, l.teacher_code, l.room, l.group_id, l.cancelled
		FROM schedule_lessons l
		LEFT JOIN translation_cache tc ON tc.source_text = l.subject AND tc.language = ? AND tc.context = 'subject'
		WHERE l.student_id = ? AND l.lesson_date >= ? AND l.lesson_date <= ?
		ORDER BY l.lesson_date, l.start_time`), language, studentID, fromDate, toDate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.ScheduleLesson
	for rows.Next() {
		var l store.ScheduleLesson
		var dt any
		if err := rows.Scan(&l.StudentID, &dt, &l.DayOfWeek, &l.Start, &l.End,
			&l.Subject, &l.SubjectTranslated, &l.SubjectCode, &l.Teacher, &l.TeacherCode, &l.Room, &l.GroupID, &l.Cancelled); err != nil {
			return nil, err
		}
		l.Date = formatDateStr(dt)
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *DBStore) GetDayPlan(ctx context.Context, studentID, date string, now time.Time, language string) (*store.DayPlan, error) {
	st, err := s.GetStudent(ctx, studentID)
	if err != nil || st == nil {
		return nil, err
	}
	lessons, err := s.GetSchedule(ctx, studentID, date, date, language)
	if err != nil {
		return nil, err
	}
	plan := &store.DayPlan{
		Student: *st,
		Date:    date,
		Lessons: lessons,
	}
	nowHHMM := now.Format("15:04")
	todayStr := now.Format("2006-01-02")
	for i := range lessons {
		l := lessons[i]
		if l.Cancelled {
			continue
		}
		plan.IsSchoolDay = true
		plan.LessonCount++
		if plan.FirstLessonStart == "" || l.Start < plan.FirstLessonStart {
			plan.FirstLessonStart = l.Start
		}
		if plan.LastLessonEnd == "" || l.End > plan.LastLessonEnd {
			plan.LastLessonEnd = l.End
		}
		if plan.NextLesson == nil {
			if date > todayStr || (date == todayStr && l.End > nowHHMM) {
				cp := l
				plan.NextLesson = &cp
			}
		}
	}

	_ = s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM school_messages WHERE student_id = ? AND (needs_reply = ? OR needs_action = ?) AND acked_at IS NULL`),
		studentID, boolArg(s.dialect, true), boolArg(s.dialect, true)).Scan(&plan.UnackedActionableCount)
	var unackedNotes int
	_ = s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM lesson_notes WHERE student_id = ? AND is_unexplained_absence = ? AND acked_at IS NULL`),
		studentID, boolArg(s.dialect, true)).Scan(&unackedNotes)
	plan.UnackedActionableCount += unackedNotes

	_ = s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM homework_items WHERE student_id = ? AND homework_date >= ?`),
		studentID, date).Scan(&plan.HomeworkCount)

	exams, _ := s.ListUpcomingExams(ctx, studentID, date, 0, language)
	for _, ex := range exams {
		if ex.Date == date {
			plan.ExamsToday = append(plan.ExamsToday, ex)
		}
	}

	// Apply active message/bulletin/manual Schedule Override if present for this date.
	if overrides, err := s.ListScheduleOverrides(ctx, studentID, date, date); err == nil && len(overrides) > 0 {
		ov := overrides[0] // most recently updated active override wins
		plan.HasScheduleOverride = true
		plan.ScheduleOverrideReason = ov.Reason
		plan.LocationOverride = ov.LocationOverride
		plan.ScheduleOverrideSource = ov.SourceKind + ":" + ov.SourceID
		if ov.NoSchool {
			plan.IsSchoolDay = false
			plan.FirstLessonStart = ""
			plan.LastLessonEnd = ""
			plan.NextLesson = nil
			plan.LessonCount = 0
		} else {
			plan.IsSchoolDay = true
			if ov.OverrideStartTime != "" {
				plan.FirstLessonStart = ov.OverrideStartTime
			}
			if ov.OverrideEndTime != "" {
				plan.LastLessonEnd = ov.OverrideEndTime
			}
		}
	}
	return plan, nil
}

func (s *DBStore) ListUpcomingExams(ctx context.Context, studentID, fromDate string, days int, language string) ([]store.ExamView, error) {
	fromT, err := time.Parse("2006-01-02", fromDate)
	if err != nil {
		fromT = time.Now().UTC()
	}
	toDate := fromT.AddDate(0, 0, days).Format("2006-01-02")
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT e.id, e.student_id, e.wilma_id, e.exam_date, e.exam_time, e.name, COALESCE(it.translated_title, ''), e.subject, COALESCE(tc.translated_text, ''),
		       e.subject_code, e.topic_raw, COALESCE(it.translated_body, ''), e.teacher, e.grade_raw, e.grade_numeric, e.score_pct,
		       e.grade_kind, e.verbal_grade_raw, COALESCE(it.summary, ''), e.seen_in_wilma_date
		FROM exams e
		LEFT JOIN translation_cache tc ON tc.source_text = e.subject AND tc.language = ? AND tc.context = 'subject'
		LEFT JOIN item_translations it ON it.item_kind = 'exam' AND it.item_id = e.id AND it.language = ?
		WHERE (? = '' OR e.student_id = ?) AND e.exam_date >= ? AND e.exam_date <= ? AND e.grade_raw = ''
		ORDER BY e.exam_date ASC, e.exam_time ASC`), language, language, studentID, studentID, fromDate, toDate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanExamRows(rows)
}

func (s *DBStore) ListRecentGrades(ctx context.Context, studentID, sinceDate, language string) ([]store.ExamView, []store.CourseAssessment, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT e.id, e.student_id, e.wilma_id, e.exam_date, e.exam_time, e.name, COALESCE(it.translated_title, ''), e.subject, COALESCE(tc.translated_text, ''),
		       e.subject_code, e.topic_raw, COALESCE(it.translated_body, ''), e.teacher, e.grade_raw, e.grade_numeric, e.score_pct,
		       e.grade_kind, e.verbal_grade_raw, COALESCE(it.summary, ''), e.seen_in_wilma_date
		FROM exams e
		LEFT JOIN translation_cache tc ON tc.source_text = e.subject AND tc.language = ? AND tc.context = 'subject'
		LEFT JOIN item_translations it ON it.item_kind = 'exam' AND it.item_id = e.id AND it.language = ?
		WHERE (? = '' OR e.student_id = ?) AND e.grade_raw <> '' AND (? = '' OR e.exam_date >= ?)
		ORDER BY e.exam_date DESC`), language, language, studentID, studentID, sinceDate, sinceDate)
	if err != nil {
		return nil, nil, err
	}
	exams, err := scanExamRows(rows)
	rows.Close()
	if err != nil {
		return nil, nil, err
	}

	cRows, err := s.db.QueryContext(ctx, s.q(`
		SELECT c.id, c.student_id, c.subject_name, COALESCE(tc.translated_text, ''), c.course_name, c.course_code,
		       c.credits, c.completed_date, c.grade_raw, c.grade_numeric, c.score_pct, c.grade_kind
		FROM course_assessments c
		LEFT JOIN translation_cache tc ON tc.source_text = c.subject_name AND tc.language = ? AND tc.context = 'subject'
		WHERE (? = '' OR c.student_id = ?) AND c.grade_raw <> ''
		ORDER BY c.completed_date DESC, c.subject_name ASC`), language, studentID, studentID)
	if err != nil {
		return exams, nil, err
	}
	defer cRows.Close()
	var courses []store.CourseAssessment
	for cRows.Next() {
		var ca store.CourseAssessment
		var comp any
		var gn, sp sql.NullFloat64
		if err := cRows.Scan(&ca.ID, &ca.StudentID, &ca.SubjectName, &ca.SubjectTranslated, &ca.CourseName, &ca.CourseCode,
			&ca.Credits, &comp, &ca.GradeRaw, &gn, &sp, &ca.GradeKind); err != nil {
			return exams, nil, err
		}
		ca.CompletedDate = formatDateStr(comp)
		if gn.Valid {
			v := gn.Float64
			ca.GradeNumeric = &v
		}
		if sp.Valid {
			v := sp.Float64
			ca.ScorePct = &v
		}
		courses = append(courses, ca)
	}
	return exams, courses, cRows.Err()
}

func scanExamRows(rows *sql.Rows) ([]store.ExamView, error) {
	var out []store.ExamView
	for rows.Next() {
		var e store.ExamView
		var dt, seen any
		var gn, sp sql.NullFloat64
		if err := rows.Scan(&e.ID, &e.StudentID, &e.WilmaID, &dt, &e.Time, &e.Name, &e.NameTranslated, &e.Subject, &e.SubjectTranslated,
			&e.SubjectCode, &e.TopicRaw, &e.TopicTranslated, &e.Teacher, &e.GradeRaw, &gn, &sp, &e.GradeKind,
			&e.VerbalGradeRaw, &e.VerbalGradeTranslated, &seen); err != nil {
			return nil, err
		}
		e.Date = formatDateStr(dt)
		e.SeenDate = formatDateStr(seen)
		if gn.Valid {
			v := gn.Float64
			e.GradeNumeric = &v
		}
		if sp.Valid {
			v := sp.Float64
			e.ScorePct = &v
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *DBStore) ListLessonNotes(ctx context.Context, studentID, fromDate, toDate, language string) ([]store.LessonNoteView, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT n.id, n.student_id, n.note_date, n.start_time, n.end_time,
		       n.subject, COALESCE(ts.translated_text, ''),
		       n.type_label, COALESCE(tt.translated_text, ''), n.type_class, n.teacher,
		       n.note_raw, COALESCE(it.translated_body, ''), n.sentiment, n.is_unexplained_absence, (n.acked_at IS NOT NULL)
		FROM lesson_notes n
		LEFT JOIN translation_cache ts ON ts.source_text = n.subject AND ts.language = ? AND ts.context = 'subject'
		LEFT JOIN translation_cache tt ON tt.source_text = n.type_label AND tt.language = ? AND tt.context = 'lesson_note_type'
		LEFT JOIN item_translations it ON it.item_kind = 'lesson_note' AND it.item_id = n.id AND it.language = ?
		WHERE (? = '' OR n.student_id = ?) AND (? = '' OR n.note_date >= ?) AND (? = '' OR n.note_date <= ?)
		ORDER BY n.note_date DESC, n.start_time DESC`),
		language, language, language, studentID, studentID, fromDate, fromDate, toDate, toDate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.LessonNoteView
	for rows.Next() {
		var ln store.LessonNoteView
		var dt any
		if err := rows.Scan(&ln.ID, &ln.StudentID, &dt, &ln.Start, &ln.End,
			&ln.Subject, &ln.SubjectTranslated, &ln.TypeLabel, &ln.TypeLabelTranslated, &ln.TypeClass,
			&ln.Teacher, &ln.NoteRaw, &ln.NoteTranslated, &ln.Sentiment, &ln.IsUnexplainedAbsence, &ln.Acknowledged); err != nil {
			return nil, err
		}
		ln.Date = formatDateStr(dt)
		out = append(out, ln)
	}
	return out, rows.Err()
}

func (s *DBStore) ListRecentMessages(ctx context.Context, studentID string, limit int, language string) ([]store.MessageView, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT m.id, m.student_id, m.wilma_id, m.folder, m.sender_name, m.sent_at, m.subject,
		       COALESCE(it.translated_title, ''), m.body_raw, COALESCE(it.translated_body, ''), COALESCE(it.summary, ''),
		       m.urgency, m.category, m.needs_reply, m.needs_action, m.deadline, m.suggested_reply_fi,
		       COALESCE(it.action_items_json, '[]'), (m.acked_at IS NOT NULL)
		FROM school_messages m
		LEFT JOIN item_translations it ON it.item_kind = 'message' AND it.item_id = m.id AND it.language = ?
		WHERE (? = '' OR m.student_id = ?)
		ORDER BY m.sent_at DESC LIMIT ?`), language, studentID, studentID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.MessageView
	for rows.Next() {
		var mv store.MessageView
		var sent, dl any
		var actsRaw string
		if err := rows.Scan(&mv.ID, &mv.StudentID, &mv.WilmaID, &mv.Folder, &mv.SenderName, &sent, &mv.Subject,
			&mv.TranslatedSubject, &mv.BodyRaw, &mv.TranslatedBody, &mv.Summary, &mv.Urgency, &mv.Category,
			&mv.NeedsReply, &mv.NeedsAction, &dl, &mv.SuggestedReplyFI, &actsRaw, &mv.Acknowledged); err != nil {
			return nil, err
		}
		mv.SentAt = parseTS(sent)
		mv.Deadline = formatDateStr(dl)
		_ = json.Unmarshal([]byte(actsRaw), &mv.ActionItems)
		out = append(out, mv)
	}
	return out, rows.Err()
}

func (s *DBStore) ListRecentHomework(ctx context.Context, studentID string, limit int, language string) ([]store.HomeworkView, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT h.id, h.student_id, h.homework_date, h.subject, COALESCE(tc.translated_text, ''), h.teacher, h.homework_raw, COALESCE(it.translated_body, '')
		FROM homework_items h
		LEFT JOIN translation_cache tc ON tc.source_text = h.subject AND tc.language = ? AND tc.context = 'subject'
		LEFT JOIN item_translations it ON it.item_kind = 'homework' AND it.item_id = h.id AND it.language = ?
		WHERE (? = '' OR h.student_id = ?)
		ORDER BY h.homework_date DESC LIMIT ?`), language, language, studentID, studentID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.HomeworkView
	for rows.Next() {
		var h store.HomeworkView
		var dt any
		if err := rows.Scan(&h.ID, &h.StudentID, &dt, &h.Subject, &h.SubjectTranslated, &h.Teacher, &h.HomeworkRaw, &h.HomeworkTranslated); err != nil {
			return nil, err
		}
		h.Date = formatDateStr(dt)
		out = append(out, h)
	}
	return out, rows.Err()
}

func (s *DBStore) ListPendingScreen(ctx context.Context, limit int) ([]store.TriageCandidate, error) {
	if limit <= 0 {
		limit = 50
	}
	var out []store.TriageCandidate

	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT m.id, m.student_id, s.full_name, s.class_name, m.sender_name, m.subject, m.body_raw, (m.invitation_json IS NOT NULL), m.content_hash
		FROM school_messages m JOIN students s ON s.id = m.student_id
		WHERE m.screened_at IS NULL AND (m.subject <> '' OR m.body_raw <> '')
		ORDER BY m.sent_at DESC LIMIT ?`), limit)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c store.TriageCandidate
		c.ItemKind = "message"
		if err := rows.Scan(&c.ItemID, &c.StudentID, &c.StudentName, &c.ClassName, &c.Sender, &c.Title, &c.Body, &c.HasInvitation, &c.ContentHash); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, c)
	}
	rows.Close()

	if len(out) < limit {
		bRows, err := s.db.QueryContext(ctx, s.q(`
			SELECT b.id, b.student_id, s.full_name, s.class_name, b.author, b.title, b.body_raw, b.content_hash
			FROM bulletins b JOIN students s ON s.id = b.student_id
			WHERE b.screened_at IS NULL AND (b.title <> '' OR b.body_raw <> '')
			ORDER BY b.fetched_at DESC LIMIT ?`), limit-len(out))
		if err != nil {
			return out, err
		}
		for bRows.Next() {
			var c store.TriageCandidate
			c.ItemKind = "bulletin"
			if err := bRows.Scan(&c.ItemID, &c.StudentID, &c.StudentName, &c.ClassName, &c.Sender, &c.Title, &c.Body, &c.ContentHash); err != nil {
				bRows.Close()
				return out, err
			}
			out = append(out, c)
		}
		bRows.Close()
	}
	return out, nil
}

func (s *DBStore) SaveScreenResult(ctx context.Context, res store.ScreenResult) error {
	ts := s.formatTS(res.ScreenedAt)
	if res.ItemKind == "message" {
		_, err := s.db.ExecContext(ctx, s.q(`UPDATE school_messages SET screened_at = ?, screen_result_json = ?, urgency = ?, category = ?, needs_reply = ?, needs_action = ? WHERE id = ?`),
			ts, res.RawJSON, res.Urgency, res.Category, boolArg(s.dialect, res.NeedsReply), boolArg(s.dialect, res.NeedsAction), res.ItemID)
		return err
	}
	_, err := s.db.ExecContext(ctx, s.q(`UPDATE bulletins SET screened_at = ?, screen_result_json = ?, urgency = ?, needs_action = ? WHERE id = ?`),
		ts, res.RawJSON, res.Urgency, boolArg(s.dialect, res.NeedsAction), res.ItemID)
	return err
}

func (s *DBStore) ListPendingAnalyze(ctx context.Context, languages []string, limit int) ([]store.AnalyzeCandidate, error) {
	if limit <= 0 {
		limit = 30
	}
	if len(languages) == 0 {
		languages = []string{"en"}
	}
	var out []store.AnalyzeCandidate

	existingLangs := func(kind, id, hash string) map[string]bool {
		m := make(map[string]bool)
		rows, err := s.db.QueryContext(ctx, s.q(`SELECT language, content_hash FROM item_translations WHERE item_kind = ? AND item_id = ?`), kind, id)
		if err != nil {
			return m
		}
		defer rows.Close()
		for rows.Next() {
			var lang, ch string
			if rows.Scan(&lang, &ch) == nil {
				if hash == "" || ch == hash {
					m[lang] = true
				}
			}
		}
		return m
	}

	missingFor := func(kind, id, hash string) []string {
		have := existingLangs(kind, id, hash)
		var miss []string
		for _, l := range languages {
			if !have[l] {
				miss = append(miss, l)
			}
		}
		return miss
	}

	var msgCands, bulCands, noteCands, hwCands, examCands []store.AnalyzeCandidate

	// 1. Screened messages
	mRows, err := s.db.QueryContext(ctx, s.q(`
		SELECT m.id, m.student_id, s.full_name, s.class_name, m.sender_name, m.sent_at, m.subject, m.body_raw, m.replies_json, m.content_hash
		FROM school_messages m JOIN students s ON s.id = m.student_id
		WHERE m.screened_at IS NOT NULL
		ORDER BY m.sent_at DESC LIMIT ?`), limit*2)
	if err == nil {
		for mRows.Next() {
			var id, stuID, stuName, cls, sender, subj, body, replies, ch string
			var sentAt any
			if mRows.Scan(&id, &stuID, &stuName, &cls, &sender, &sentAt, &subj, &body, &replies, &ch) != nil {
				continue
			}
			sentDate := ""
			if ts := parseTS(sentAt); !ts.IsZero() {
				sentDate = ts.Format("2006-01-02 (Monday)")
			}
			msgCands = append(msgCands, store.AnalyzeCandidate{
				ItemKind: "message", ItemID: id, StudentID: stuID, StudentName: stuName, ClassName: cls,
				Sender: sender, SentDate: sentDate, Title: subj, Body: body, ExtraContext: replies, ContentHash: ch,
			})
		}
		mRows.Close()
	}

	// 2. Screened bulletins
	bRows, err := s.db.QueryContext(ctx, s.q(`
		SELECT b.id, b.student_id, s.full_name, s.class_name, b.author, b.published_at, b.title, b.body_raw, b.content_hash
		FROM bulletins b JOIN students s ON s.id = b.student_id
		WHERE b.screened_at IS NOT NULL
		ORDER BY COALESCE(b.published_at, b.fetched_at) DESC LIMIT ?`), limit*2)
	if err == nil {
		for bRows.Next() {
			var id, stuID, stuName, cls, author, title, body, ch string
			var pubAt any
			if bRows.Scan(&id, &stuID, &stuName, &cls, &author, &pubAt, &title, &body, &ch) != nil {
				continue
			}
			sentDate := ""
			if ts := parseTS(pubAt); !ts.IsZero() {
				sentDate = ts.Format("2006-01-02 (Monday)")
			}
			bulCands = append(bulCands, store.AnalyzeCandidate{
				ItemKind: "bulletin", ItemID: id, StudentID: stuID, StudentName: stuName, ClassName: cls,
				Sender: author, SentDate: sentDate, Title: title, Body: body, ContentHash: ch,
			})
		}
		bRows.Close()
	}

	// 3. Lesson notes with teacher text
	nRows, err := s.db.QueryContext(ctx, s.q(`
		SELECT n.id, n.student_id, s.full_name, s.class_name, n.teacher, n.type_label, n.note_raw
		FROM lesson_notes n JOIN students s ON s.id = n.student_id
		WHERE n.note_raw <> ''
		ORDER BY n.note_date DESC LIMIT ?`), limit*2)
	if err == nil {
		for nRows.Next() {
			var id, stuID, stuName, cls, teacher, lbl, note string
			if nRows.Scan(&id, &stuID, &stuName, &cls, &teacher, &lbl, &note) != nil {
				continue
			}
			noteCands = append(noteCands, store.AnalyzeCandidate{
				ItemKind: "lesson_note", ItemID: id, StudentID: stuID, StudentName: stuName, ClassName: cls,
				Sender: teacher, Title: lbl, Body: note, ContentHash: contentHash(lbl, note),
			})
		}
		nRows.Close()
	}

	// 4. Homework (skip trivial "-" placeholders)
	hRows, err := s.db.QueryContext(ctx, s.q(`
		SELECT h.id, h.student_id, s.full_name, s.class_name, h.teacher, h.subject, h.homework_raw
		FROM homework_items h JOIN students s ON s.id = h.student_id
		WHERE h.homework_raw <> '' AND h.homework_raw <> '-'
		ORDER BY h.homework_date DESC LIMIT ?`), limit*2)
	if err == nil {
		for hRows.Next() {
			var id, stuID, stuName, cls, teacher, subj, hw string
			if hRows.Scan(&id, &stuID, &stuName, &cls, &teacher, &subj, &hw) != nil {
				continue
			}
			hwCands = append(hwCands, store.AnalyzeCandidate{
				ItemKind: "homework", ItemID: id, StudentID: stuID, StudentName: stuName, ClassName: cls,
				Sender: teacher, Title: subj, Body: hw, ContentHash: contentHash(subj, hw),
			})
		}
		hRows.Close()
	}

	// 5. Upcoming & recent exams (translate exam names, topics, and verbal grades)
	examSince := time.Now().UTC().AddDate(0, 0, -21).Format("2006-01-02")
	eRows, err := s.db.QueryContext(ctx, s.q(`
		SELECT e.id, e.student_id, s.full_name, s.class_name, e.teacher, e.name, e.topic_raw, e.verbal_grade_raw
		FROM exams e JOIN students s ON s.id = e.student_id
		WHERE (e.name <> '' OR e.topic_raw <> '' OR e.verbal_grade_raw <> '') AND e.exam_date >= ?
		ORDER BY e.exam_date DESC LIMIT ?`), examSince, limit*2)
	if err == nil {
		for eRows.Next() {
			var id, stuID, stuName, cls, teacher, name, topic, verbal string
			if eRows.Scan(&id, &stuID, &stuName, &cls, &teacher, &name, &topic, &verbal) != nil {
				continue
			}
			examCands = append(examCands, store.AnalyzeCandidate{
				ItemKind: "exam", ItemID: id, StudentID: stuID, StudentName: stuName, ClassName: cls,
				Sender: teacher, Title: name, Body: topic, ExtraContext: verbal, ContentHash: contentHash(name, topic, verbal),
			})
		}
		eRows.Close()
	}

	// Interleave candidates round-robin across all 5 entity kinds so messages never starve
	// bulletins, homework, upcoming exams, or lesson notes.
	buckets := [][]store.AnalyzeCandidate{msgCands, bulCands, hwCands, examCands, noteCands}
	idx := make([]int, len(buckets))
	for len(out) < limit {
		progressed := false
		for b := range buckets {
			for idx[b] < len(buckets[b]) {
				c := buckets[b][idx[b]]
				idx[b]++
				if miss := missingFor(c.ItemKind, c.ItemID, c.ContentHash); len(miss) > 0 {
					c.MissingLanguages = miss
					out = append(out, c)
					progressed = true
					break
				}
			}
			if len(out) >= limit {
				break
			}
		}
		if !progressed {
			break
		}
	}

	return out, nil
}

func (s *DBStore) SaveAnalysisResult(ctx context.Context, res store.AnalysisResult) error {
	for _, tr := range res.Translations {
		actsJSON, _ := json.Marshal(nonNilSlice(tr.ActionItems))
		stmt := `INSERT INTO item_translations
		         (item_kind, item_id, language, content_hash, translated_title, translated_body, summary, action_items_json, model_used, analyzed_at)
		         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		         ON CONFLICT (item_kind, item_id, language) DO UPDATE SET
		           content_hash = EXCLUDED.content_hash,
		           translated_title = EXCLUDED.translated_title,
		           translated_body = EXCLUDED.translated_body,
		           summary = EXCLUDED.summary,
		           action_items_json = EXCLUDED.action_items_json,
		           model_used = EXCLUDED.model_used,
		           analyzed_at = EXCLUDED.analyzed_at`
		if _, err := s.db.ExecContext(ctx, s.q(stmt),
			tr.ItemKind, tr.ItemID, tr.Language, tr.ContentHash, tr.TranslatedTitle, tr.TranslatedBody, tr.Summary,
			string(actsJSON), tr.ModelUsed, s.formatTS(tr.AnalyzedAt)); err != nil {
			return fmt.Errorf("upsert item_translation: %w", err)
		}
	}

	for _, ov := range res.ScheduleOverrides {
		if ov.StudentID == "" {
			ov.StudentID = res.StudentID
		}
		if ov.SourceKind == "" {
			ov.SourceKind = res.ItemKind
		}
		if ov.SourceID == "" {
			ov.SourceID = res.ItemID
		}
		_ = s.UpsertScheduleOverride(ctx, ov)
	}

	var dlArg any
	if res.Deadline != "" {
		dlArg = res.Deadline
	}
	switch res.ItemKind {
	case "message":
		stmt := `UPDATE school_messages SET
		           urgency = CASE WHEN ? <> '' THEN ? ELSE urgency END,
		           category = CASE WHEN ? <> '' THEN ? ELSE category END,
		           needs_reply = ?,
		           needs_action = ?,
		           deadline = COALESCE(?, deadline),
		           suggested_reply_fi = CASE WHEN ? <> '' THEN ? ELSE suggested_reply_fi END
		         WHERE id = ?`
		_, err := s.db.ExecContext(ctx, s.q(stmt),
			res.Urgency, res.Urgency, res.Category, res.Category,
			boolArg(s.dialect, res.NeedsReply), boolArg(s.dialect, res.NeedsAction),
			dlArg, res.SuggestedReplyFI, res.SuggestedReplyFI, res.ItemID)
		return err
	case "bulletin":
		stmt := `UPDATE bulletins SET
		           urgency = CASE WHEN ? <> '' THEN ? ELSE urgency END,
		           needs_action = ?,
		           deadline = COALESCE(?, deadline)
		         WHERE id = ?`
		_, err := s.db.ExecContext(ctx, s.q(stmt), res.Urgency, res.Urgency, boolArg(s.dialect, res.NeedsAction), dlArg, res.ItemID)
		return err
	case "lesson_note":
		if res.Sentiment != "" {
			if res.IsUnexplainedAbsence != nil {
				_, err := s.db.ExecContext(ctx, s.q(`UPDATE lesson_notes SET sentiment = ?, is_unexplained_absence = ? WHERE id = ?`),
					res.Sentiment, boolArg(s.dialect, *res.IsUnexplainedAbsence), res.ItemID)
				return err
			}
			_, err := s.db.ExecContext(ctx, s.q(`UPDATE lesson_notes SET sentiment = ? WHERE id = ?`), res.Sentiment, res.ItemID)
			return err
		}
	}
	return nil
}

func (s *DBStore) ResetForReanalyze(ctx context.Context, kind, sinceDate string, forceRescreen, forceReanalyze bool) error {
	if forceRescreen {
		if kind == "" || kind == "all" || kind == "messages" {
			_, _ = s.db.ExecContext(ctx, s.q(`UPDATE school_messages SET screened_at = NULL WHERE (? = '' OR sent_at >= ?)`), sinceDate, sinceDate)
		}
		if kind == "" || kind == "all" || kind == "bulletins" {
			_, _ = s.db.ExecContext(ctx, s.q(`UPDATE bulletins SET screened_at = NULL`))
		}
	}
	if forceReanalyze {
		if kind == "" || kind == "all" {
			_, _ = s.db.ExecContext(ctx, s.q(`DELETE FROM item_translations`))
		} else {
			itemKind := strings.TrimSuffix(kind, "s")
			_, _ = s.db.ExecContext(ctx, s.q(`DELETE FROM item_translations WHERE item_kind = ?`), itemKind)
		}
	}
	return nil
}

func (s *DBStore) GetCachedTranslations(ctx context.Context, keys []store.TranslationCacheKey) (map[store.TranslationCacheKey]string, error) {
	out := make(map[store.TranslationCacheKey]string)
	for _, k := range keys {
		var val string
		err := s.db.QueryRowContext(ctx, s.q(`SELECT translated_text FROM translation_cache WHERE source_text = ? AND language = ? AND context = ?`),
			k.SourceText, k.Language, k.Context).Scan(&val)
		if err == nil {
			out[k] = val
		}
	}
	return out, nil
}

func (s *DBStore) UpsertCachedTranslations(ctx context.Context, entries []store.TranslationCacheEntry) error {
	now := s.formatTS(time.Now())
	for _, e := range entries {
		stmt := `INSERT INTO translation_cache (source_text, language, context, translated_text, model_used, updated_at)
		         VALUES (?, ?, ?, ?, ?, ?)
		         ON CONFLICT (source_text, language, context) DO UPDATE SET
		           translated_text = EXCLUDED.translated_text,
		           model_used = EXCLUDED.model_used,
		           updated_at = EXCLUDED.updated_at`
		if _, err := s.db.ExecContext(ctx, s.q(stmt), e.Key.SourceText, e.Key.Language, e.Key.Context, e.TranslatedText, e.ModelUsed, now); err != nil {
			return err
		}
	}
	return nil
}

func (s *DBStore) ListUntranslatedLabels(ctx context.Context, languages []string) ([]store.TranslationCacheKey, error) {
	var missing []store.TranslationCacheKey
	seen := make(map[store.TranslationCacheKey]bool)

	collect := func(query, ctxKind string) {
		rows, err := s.db.QueryContext(ctx, s.q(query))
		if err != nil {
			return
		}
		var labels []string
		for rows.Next() {
			var lbl string
			if rows.Scan(&lbl) == nil && strings.TrimSpace(lbl) != "" {
				labels = append(labels, strings.TrimSpace(lbl))
			}
		}
		rows.Close()
		for _, lbl := range labels {
			for _, lang := range languages {
				k := store.TranslationCacheKey{SourceText: lbl, Language: lang, Context: ctxKind}
				if seen[k] {
					continue
				}
				var exists int
				_ = s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM translation_cache WHERE source_text = ? AND language = ? AND context = ?`),
					k.SourceText, k.Language, k.Context).Scan(&exists)
				if exists == 0 {
					seen[k] = true
					missing = append(missing, k)
				}
			}
		}
	}

	collect(`SELECT DISTINCT subject FROM schedule_lessons WHERE subject <> ''`, "subject")
	collect(`SELECT DISTINCT subject FROM exams WHERE subject <> ''`, "subject")
	collect(`SELECT DISTINCT subject_name FROM course_assessments WHERE subject_name <> ''`, "subject")
	collect(`SELECT DISTINCT subject FROM homework_items WHERE subject <> ''`, "subject")
	collect(`SELECT DISTINCT type_label FROM lesson_notes WHERE type_label <> ''`, "lesson_note_type")
	return missing, nil
}

func (s *DBStore) ListPendingUrgentAlerts(ctx context.Context, cfg config.RuntimeConfig, languages []string) ([]store.UrgentAlertItem, error) {
	var out []store.UrgentAlertItem
	nowUTC := time.Now().UTC()
	msgCutoff := s.formatTS(nowUTC.Add(-48 * time.Hour))
	noteCutoff := nowUTC.AddDate(0, 0, -7).Format("2006-01-02")
	examCutoff := nowUTC.AddDate(0, 0, -14).Format("2006-01-02")

	loadTranslations := func(kind, id, fallback string) (titles map[string]string, summaries map[string]string) {
		titles = make(map[string]string)
		summaries = make(map[string]string)
		rows, err := s.db.QueryContext(ctx, s.q(`SELECT language, COALESCE(translated_title, ''), COALESCE(NULLIF(summary, ''), NULLIF(translated_body, ''), translated_title) FROM item_translations WHERE item_kind = ? AND item_id = ?`), kind, id)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var l, title, txt string
				if rows.Scan(&l, &title, &txt) == nil {
					if title != "" {
						titles[l] = title
					}
					if txt != "" {
						summaries[l] = txt
					}
				}
			}
		}
		for _, l := range languages {
			if summaries[l] == "" {
				summaries[l] = fallback
			}
		}
		return titles, summaries
	}

	if cfg.AlertOnHighUrgencyMessage {
		rows, err := s.db.QueryContext(ctx, s.q(`
			SELECT m.id, m.student_id, s.full_name, m.urgency, m.subject, m.deadline, m.suggested_reply_fi
			FROM school_messages m JOIN students s ON s.id = m.student_id
			WHERE m.urgent_alert_sent_at IS NULL AND m.screened_at IS NOT NULL AND m.urgency IN ('CRITICAL', 'HIGH') AND m.sent_at >= ?
			ORDER BY m.sent_at DESC LIMIT 20`), msgCutoff)
		if err == nil {
			for rows.Next() {
				var id, stuID, stuName, urg, subj, reply string
				var dl any
				if rows.Scan(&id, &stuID, &stuName, &urg, &subj, &dl, &reply) == nil {
					out = append(out, store.UrgentAlertItem{
						ItemKind:         "message",
						ItemID:           id,
						StudentID:        stuID,
						StudentName:      stuName,
						Urgency:          urg,
						Title:            subj,
						Deadline:         formatDateStr(dl),
						SuggestedReplyFI: reply,
					})
				}
			}
			rows.Close()
		}
	}

	if cfg.AlertOnUnexplainedAbsence {
		rows, err := s.db.QueryContext(ctx, s.q(`
			SELECT n.id, n.student_id, s.full_name, n.note_date, n.subject, n.type_label, n.note_raw
			FROM lesson_notes n JOIN students s ON s.id = n.student_id
			WHERE n.urgent_alert_sent_at IS NULL AND n.is_unexplained_absence = ? AND n.note_date >= ?
			ORDER BY n.note_date DESC LIMIT 20`), boolArg(s.dialect, true), noteCutoff)
		if err == nil {
			for rows.Next() {
				var id, stuID, stuName, subj, lbl, note string
				var dt any
				if rows.Scan(&id, &stuID, &stuName, &dt, &subj, &lbl, &note) == nil {
					title := fmt.Sprintf("%s — %s (%s)", formatDateStr(dt), lbl, subj)
					out = append(out, store.UrgentAlertItem{
						ItemKind:    "lesson_note",
						ItemID:      id,
						StudentID:   stuID,
						StudentName: stuName,
						Urgency:     "CRITICAL",
						Title:       strings.TrimSpace(title + " " + note),
					})
				}
			}
			rows.Close()
		}
	}

	if cfg.AlertOnNewGrade {
		rows, err := s.db.QueryContext(ctx, s.q(`
			SELECT e.id, e.student_id, s.full_name, e.exam_date, e.subject, e.name, e.grade_raw
			FROM exams e JOIN students s ON s.id = e.student_id
			WHERE e.urgent_alert_sent_at IS NULL AND e.grade_raw <> '' AND e.graded_at IS NOT NULL AND e.exam_date >= ?
			ORDER BY e.exam_date DESC LIMIT 20`), examCutoff)
		if err == nil {
			for rows.Next() {
				var id, stuID, stuName, subj, name, gr string
				var dt any
				if rows.Scan(&id, &stuID, &stuName, &dt, &subj, &name, &gr) == nil {
					title := strings.TrimSpace(fmt.Sprintf("%s %s: %s", subj, name, gr))
					out = append(out, store.UrgentAlertItem{
						ItemKind:    "exam",
						ItemID:      id,
						StudentID:   stuID,
						StudentName: stuName,
						Urgency:     "HIGH",
						Title:       title,
					})
				}
			}
			rows.Close()
		}
	}
	for i := range out {
		out[i].TitleByLang, out[i].SummaryByLang = loadTranslations(out[i].ItemKind, out[i].ItemID, out[i].Title)
	}
	return out, nil
}

func (s *DBStore) MarkUrgentAlertSent(ctx context.Context, itemKind, itemID string, sentAt time.Time) error {
	ts := s.formatTS(sentAt)
	switch itemKind {
	case "message":
		_, err := s.db.ExecContext(ctx, s.q(`UPDATE school_messages SET urgent_alert_sent_at = ? WHERE id = ?`), ts, itemID)
		return err
	case "bulletin":
		_, err := s.db.ExecContext(ctx, s.q(`UPDATE bulletins SET urgent_alert_sent_at = ? WHERE id = ?`), ts, itemID)
		return err
	case "lesson_note":
		_, err := s.db.ExecContext(ctx, s.q(`UPDATE lesson_notes SET urgent_alert_sent_at = ? WHERE id = ?`), ts, itemID)
		return err
	case "exam":
		_, err := s.db.ExecContext(ctx, s.q(`UPDATE exams SET urgent_alert_sent_at = ? WHERE id = ?`), ts, itemID)
		return err
	default:
		return nil
	}
}

func (s *DBStore) BuildDigestPayload(ctx context.Context, studentID, date, nextSchoolDay, language string, includeAlreadySent bool) (*store.DigestPayload, error) {
	st, err := s.GetStudent(ctx, studentID)
	if err != nil || st == nil {
		return nil, err
	}
	p := &store.DigestPayload{
		Student:  *st,
		Date:     date,
		Language: language,
	}

	digestT, err := time.Parse("2006-01-02", date)
	if err != nil {
		digestT = time.Now().UTC()
	}
	recent7dTS := s.formatTS(digestT.AddDate(0, 0, -7))
	recent7dDate := digestT.AddDate(0, 0, -7).Format("2006-01-02")
	recent14dDate := digestT.AddDate(0, 0, -14).Format("2006-01-02")

	sentFilter := " AND m.digest_sent_at IS NULL"
	if includeAlreadySent {
		sentFilter = ""
	}
	mRows, err := s.db.QueryContext(ctx, s.q(`
		SELECT m.id, m.student_id, m.wilma_id, m.folder, m.sender_name, m.sent_at, m.subject,
		       COALESCE(it.translated_title, ''), m.body_raw, COALESCE(it.translated_body, ''), COALESCE(it.summary, ''),
		       m.urgency, m.category, m.needs_reply, m.needs_action, m.deadline, m.suggested_reply_fi,
		       COALESCE(it.action_items_json, '[]'), (m.acked_at IS NOT NULL)
		FROM school_messages m
		LEFT JOIN item_translations it ON it.item_kind = 'message' AND it.item_id = m.id AND it.language = ?
		WHERE m.student_id = ? AND m.sent_at >= ?`+sentFilter+`
		ORDER BY m.sent_at DESC LIMIT 15`), language, studentID, recent7dTS)
	if err == nil {
		for mRows.Next() {
			var mv store.MessageView
			var sent, dl any
			var actsRaw string
			if mRows.Scan(&mv.ID, &mv.StudentID, &mv.WilmaID, &mv.Folder, &mv.SenderName, &sent, &mv.Subject,
				&mv.TranslatedSubject, &mv.BodyRaw, &mv.TranslatedBody, &mv.Summary, &mv.Urgency, &mv.Category,
				&mv.NeedsReply, &mv.NeedsAction, &dl, &mv.SuggestedReplyFI, &actsRaw, &mv.Acknowledged) == nil {
				mv.SentAt = parseTS(sent)
				mv.Deadline = formatDateStr(dl)
				_ = json.Unmarshal([]byte(actsRaw), &mv.ActionItems)
				p.Messages = append(p.Messages, mv)
			}
		}
		mRows.Close()
	}

	bFilter := " AND b.digest_sent_at IS NULL"
	if includeAlreadySent {
		bFilter = ""
	}
	bRows, err := s.db.QueryContext(ctx, s.q(`
		SELECT b.id, b.student_id, b.wilma_id, b.title, COALESCE(it.translated_title, ''), b.author, b.published_at,
		       b.body_raw, COALESCE(it.translated_body, ''), COALESCE(it.summary, ''), b.urgency, b.needs_action, b.deadline,
		       COALESCE(it.action_items_json, '[]'), (b.acked_at IS NOT NULL)
		FROM bulletins b
		LEFT JOIN item_translations it ON it.item_kind = 'bulletin' AND it.item_id = b.id AND it.language = ?
		WHERE b.student_id = ? AND b.archived = ? AND COALESCE(b.published_at, b.fetched_at) >= ?`+bFilter+`
		ORDER BY COALESCE(b.published_at, b.fetched_at) DESC LIMIT 10`), language, studentID, boolArg(s.dialect, false), recent7dTS)
	if err == nil {
		for bRows.Next() {
			var bv store.BulletinView
			var pub, dl any
			var actsRaw string
			if bRows.Scan(&bv.ID, &bv.StudentID, &bv.WilmaID, &bv.Title, &bv.TranslatedTitle, &bv.Author, &pub,
				&bv.BodyRaw, &bv.TranslatedBody, &bv.Summary, &bv.Urgency, &bv.NeedsAction, &dl, &actsRaw, &bv.Acknowledged) == nil {
				if ts := parseTS(pub); !ts.IsZero() {
					bv.PublishedAt = &ts
				}
				bv.Deadline = formatDateStr(dl)
				_ = json.Unmarshal([]byte(actsRaw), &bv.ActionItems)
				p.Bulletins = append(p.Bulletins, bv)
			}
		}
		bRows.Close()
	}

	// New grades (recent 14 days so historical backfills never spam the digest)
	eFilter := " AND e.digest_sent_at IS NULL"
	if includeAlreadySent {
		eFilter = ""
	}
	eRows, err := s.db.QueryContext(ctx, s.q(`
		SELECT e.id, e.student_id, e.wilma_id, e.exam_date, e.exam_time, e.name, COALESCE(it.translated_title, ''), e.subject, COALESCE(tc.translated_text, ''),
		       e.subject_code, e.topic_raw, COALESCE(it.translated_body, ''), e.teacher, e.grade_raw, e.grade_numeric, e.score_pct,
		       e.grade_kind, e.verbal_grade_raw, COALESCE(it.summary, ''), e.seen_in_wilma_date
		FROM exams e
		LEFT JOIN translation_cache tc ON tc.source_text = e.subject AND tc.language = ? AND tc.context = 'subject'
		LEFT JOIN item_translations it ON it.item_kind = 'exam' AND it.item_id = e.id AND it.language = ?
		WHERE e.student_id = ? AND e.grade_raw <> '' AND e.exam_date >= ?`+eFilter+`
		ORDER BY e.exam_date DESC LIMIT 10`), language, language, studentID, recent14dDate)
	if err == nil {
		p.NewGrades, _ = scanExamRows(eRows)
		eRows.Close()
	}

	p.UpcomingExams, _ = s.ListUpcomingExams(ctx, studentID, date, 14, language)

	hFilter := " AND h.digest_sent_at IS NULL"
	if includeAlreadySent {
		hFilter = ""
	}
	hRows, err := s.db.QueryContext(ctx, s.q(`
		SELECT h.id, h.student_id, h.homework_date, h.subject, COALESCE(tc.translated_text, ''), h.teacher, h.homework_raw, COALESCE(it.translated_body, '')
		FROM homework_items h
		LEFT JOIN translation_cache tc ON tc.source_text = h.subject AND tc.language = ? AND tc.context = 'subject'
		LEFT JOIN item_translations it ON it.item_kind = 'homework' AND it.item_id = h.id AND it.language = ?
		WHERE h.student_id = ? AND h.homework_date >= ? AND h.homework_raw <> '-'`+hFilter+`
		ORDER BY h.homework_date DESC LIMIT 10`), language, language, studentID, recent7dDate)
	if err == nil {
		for hRows.Next() {
			var h store.HomeworkView
			var dt any
			if hRows.Scan(&h.ID, &h.StudentID, &dt, &h.Subject, &h.SubjectTranslated, &h.Teacher, &h.HomeworkRaw, &h.HomeworkTranslated) == nil {
				h.Date = formatDateStr(dt)
				p.Homework = append(p.Homework, h)
			}
		}
		hRows.Close()
	}

	nFilter := " AND n.digest_sent_at IS NULL"
	if includeAlreadySent {
		nFilter = ""
	}
	nRows, err := s.db.QueryContext(ctx, s.q(`
		SELECT n.id, n.student_id, n.note_date, n.start_time, n.end_time,
		       n.subject, COALESCE(ts.translated_text, ''),
		       n.type_label, COALESCE(tt.translated_text, ''), n.type_class, n.teacher,
		       n.note_raw, COALESCE(it.translated_body, ''), n.sentiment, n.is_unexplained_absence, (n.acked_at IS NOT NULL)
		FROM lesson_notes n
		LEFT JOIN translation_cache ts ON ts.source_text = n.subject AND ts.language = ? AND ts.context = 'subject'
		LEFT JOIN translation_cache tt ON tt.source_text = n.type_label AND tt.language = ? AND tt.context = 'lesson_note_type'
		LEFT JOIN item_translations it ON it.item_kind = 'lesson_note' AND it.item_id = n.id AND it.language = ?
		WHERE n.student_id = ? AND n.note_date >= ?`+nFilter+`
		ORDER BY n.note_date DESC LIMIT 15`), language, language, language, studentID, recent7dDate)
	if err == nil {
		for nRows.Next() {
			var ln store.LessonNoteView
			var dt any
			if nRows.Scan(&ln.ID, &ln.StudentID, &dt, &ln.Start, &ln.End,
				&ln.Subject, &ln.SubjectTranslated, &ln.TypeLabel, &ln.TypeLabelTranslated, &ln.TypeClass,
				&ln.Teacher, &ln.NoteRaw, &ln.NoteTranslated, &ln.Sentiment, &ln.IsUnexplainedAbsence, &ln.Acknowledged) == nil {
				ln.Date = formatDateStr(dt)
				p.LessonNotes = append(p.LessonNotes, ln)
			}
		}
		nRows.Close()
	}

	if nextSchoolDay != "" {
		p.NextDayPlan, _ = s.GetDayPlan(ctx, studentID, nextSchoolDay, time.Now(), language)
	}
	return p, nil
}

func (s *DBStore) MarkDigestSent(ctx context.Context, run store.DigestRun) error {
	if run.ID == "" {
		run.ID = uuid.NewString()
	}
	ts := s.formatTS(run.SentAt)
	_, err := s.db.ExecContext(ctx, s.q(`INSERT INTO digest_runs (id, target_id, digest_date, language, item_count, external_ref, sent_at) VALUES (?, ?, ?, ?, ?, ?, ?)`),
		run.ID, run.TargetID, run.DigestDate, run.Language, run.ItemCount, run.ExternalRef, ts)
	if err != nil {
		return err
	}
	for _, id := range run.MessageIDs {
		_, _ = s.db.ExecContext(ctx, s.q(`UPDATE school_messages SET digest_sent_at = COALESCE(digest_sent_at, ?) WHERE id = ?`), ts, id)
	}
	for _, id := range run.BulletinIDs {
		_, _ = s.db.ExecContext(ctx, s.q(`UPDATE bulletins SET digest_sent_at = COALESCE(digest_sent_at, ?) WHERE id = ?`), ts, id)
	}
	for _, id := range run.ExamIDs {
		_, _ = s.db.ExecContext(ctx, s.q(`UPDATE exams SET digest_sent_at = COALESCE(digest_sent_at, ?) WHERE id = ?`), ts, id)
	}
	for _, id := range run.HomeworkIDs {
		_, _ = s.db.ExecContext(ctx, s.q(`UPDATE homework_items SET digest_sent_at = COALESCE(digest_sent_at, ?) WHERE id = ?`), ts, id)
	}
	for _, id := range run.NoteIDs {
		_, _ = s.db.ExecContext(ctx, s.q(`UPDATE lesson_notes SET digest_sent_at = COALESCE(digest_sent_at, ?) WHERE id = ?`), ts, id)
	}
	return nil
}

func (s *DBStore) AcknowledgeItem(ctx context.Context, itemKind, itemID, actor string, at time.Time) (*store.AcknowledgedItemInfo, error) {
	ts := s.formatTS(at)
	info := &store.AcknowledgedItemInfo{ItemKind: itemKind, ItemID: itemID, AcknowledgedAt: at.UTC()}
	switch itemKind {
	case "message":
		if _, err := s.db.ExecContext(ctx, s.q(`UPDATE school_messages SET acked_at = ?, acked_by = ? WHERE id = ?`), ts, actor, itemID); err != nil {
			return nil, err
		}
		_ = s.db.QueryRowContext(ctx, s.q(`SELECT s.account_id, s.student_number, m.wilma_id FROM school_messages m JOIN students s ON s.id = m.student_id WHERE m.id = ?`),
			itemID).Scan(&info.AccountID, &info.StudentNumber, &info.WilmaMessageID)
	case "bulletin":
		_, err := s.db.ExecContext(ctx, s.q(`UPDATE bulletins SET acked_at = ?, acked_by = ? WHERE id = ?`), ts, actor, itemID)
		return info, err
	case "lesson_note":
		_, err := s.db.ExecContext(ctx, s.q(`UPDATE lesson_notes SET acked_at = ?, acked_by = ? WHERE id = ?`), ts, actor, itemID)
		return info, err
	default:
		return nil, fmt.Errorf("unknown item_kind %q", itemKind)
	}
	return info, nil
}

func (s *DBStore) MarkMessageReadInWilma(ctx context.Context, messageID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, s.q(`UPDATE school_messages SET marked_read_in_wilma_at = ?, unread_in_wilma = ? WHERE id = ?`),
		s.formatTS(at), boolArg(s.dialect, false), messageID)
	return err
}

func (s *DBStore) BuildMonthlyInput(ctx context.Context, studentID string, year int, month time.Month, language string) (*store.MonthlyInput, error) {
	st, err := s.GetStudent(ctx, studentID)
	if err != nil || st == nil {
		return nil, err
	}
	from := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 1, -1)
	fromStr, toStr := from.Format("2006-01-02"), to.Format("2006-01-02")

	in := &store.MonthlyInput{
		Student:  *st,
		Year:     year,
		Month:    month,
		Language: language,
	}

	eRows, err := s.db.QueryContext(ctx, s.q(`
		SELECT e.id, e.student_id, e.wilma_id, e.exam_date, e.exam_time, e.name, COALESCE(it.translated_title, ''), e.subject, COALESCE(tc.translated_text, ''),
		       e.subject_code, e.topic_raw, COALESCE(it.translated_body, ''), e.teacher, e.grade_raw, e.grade_numeric, e.score_pct,
		       e.grade_kind, e.verbal_grade_raw, COALESCE(it.summary, ''), e.seen_in_wilma_date
		FROM exams e
		LEFT JOIN translation_cache tc ON tc.source_text = e.subject AND tc.language = ? AND tc.context = 'subject'
		LEFT JOIN item_translations it ON it.item_kind = 'exam' AND it.item_id = e.id AND it.language = ?
		WHERE e.student_id = ? AND e.exam_date >= ? AND e.exam_date <= ?
		ORDER BY e.exam_date ASC`), language, language, studentID, fromStr, toStr)
	if err == nil {
		in.Exams, _ = scanExamRows(eRows)
		eRows.Close()
	}

	// Recent course assessments up to the end of the report month (last 6 months, capped at 25).
	caSince := from.AddDate(0, -6, 0).Format("2006-01-02")
	_, allCourses, _ := s.ListRecentGrades(ctx, studentID, fromStr, language)
	for _, ca := range allCourses {
		if ca.CompletedDate != "" && (ca.CompletedDate < caSince || ca.CompletedDate > toStr) {
			continue
		}
		in.CourseAssessments = append(in.CourseAssessments, ca)
		if len(in.CourseAssessments) >= 25 {
			break
		}
	}
	in.LessonNotes, _ = s.ListLessonNotes(ctx, studentID, fromStr, toStr, language)

	// Scope messages to the report month (up to 25 messages).
	nextMonth := from.AddDate(0, 1, 0)
	mRows, err := s.db.QueryContext(ctx, s.q(`
		SELECT m.id, m.student_id, m.wilma_id, m.folder, m.sender_name, m.sent_at, m.subject,
		       COALESCE(it.translated_title, ''), m.body_raw, COALESCE(it.translated_body, ''), COALESCE(it.summary, ''),
		       m.urgency, m.category, m.needs_reply, m.needs_action, m.deadline, m.suggested_reply_fi,
		       COALESCE(it.action_items_json, '[]'), (m.acked_at IS NOT NULL)
		FROM school_messages m
		LEFT JOIN item_translations it ON it.item_kind = 'message' AND it.item_id = m.id AND it.language = ?
		WHERE m.student_id = ? AND m.sent_at >= ? AND m.sent_at < ?
		ORDER BY m.sent_at DESC LIMIT 25`), language, studentID, s.formatTS(from), s.formatTS(nextMonth))
	if err == nil {
		for mRows.Next() {
			var mv store.MessageView
			var sent, dl any
			var actsRaw string
			if mRows.Scan(&mv.ID, &mv.StudentID, &mv.WilmaID, &mv.Folder, &mv.SenderName, &sent, &mv.Subject,
				&mv.TranslatedSubject, &mv.BodyRaw, &mv.TranslatedBody, &mv.Summary, &mv.Urgency, &mv.Category,
				&mv.NeedsReply, &mv.NeedsAction, &dl, &mv.SuggestedReplyFI, &actsRaw, &mv.Acknowledged) == nil {
				mv.SentAt = parseTS(sent)
				mv.Deadline = formatDateStr(dl)
				_ = json.Unmarshal([]byte(actsRaw), &mv.ActionItems)
				in.Messages = append(in.Messages, mv)
			}
		}
		mRows.Close()
	}
	_ = s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM homework_items WHERE student_id = ? AND homework_date >= ? AND homework_date <= ?`),
		studentID, fromStr, toStr).Scan(&in.HomeworkCount)

	priorFrom := from.AddDate(0, -1, 0).Format("2006-01-02")
	priorTo := from.AddDate(0, 0, -1).Format("2006-01-02")
	var priorAvg sql.NullFloat64
	_ = s.db.QueryRowContext(ctx, s.q(`SELECT AVG(grade_numeric) FROM exams WHERE student_id = ? AND exam_date >= ? AND exam_date <= ? AND grade_numeric IS NOT NULL`),
		studentID, priorFrom, priorTo).Scan(&priorAvg)
	if priorAvg.Valid {
		v := priorAvg.Float64
		in.PriorMonthAvg = &v
	}

	// Load up to 6 prior monthly reports (strictly before target year/month) for longitudinal trend comparison.
	pRows, err := s.db.QueryContext(ctx, s.q(`
		SELECT report_year, report_month, structured_json
		FROM monthly_reports
		WHERE student_id = ? AND language = ?
		  AND (report_year < ? OR (report_year = ? AND report_month < ?))
		ORDER BY report_year DESC, report_month DESC LIMIT 6`),
		studentID, language, year, year, int(month))
	if err == nil {
		for pRows.Next() {
			var py, pm int
			var raw string
			if pRows.Scan(&py, &pm, &raw) != nil {
				continue
			}
			var parsed struct {
				OverallTrajectory       string   `json:"overall_trajectory"`
				Strengths               []string `json:"strengths"`
				WatchOuts               []string `json:"watch_outs"`
				GuardianRecommendations []string `json:"guardian_recommendations"`
			}
			_ = json.Unmarshal([]byte(raw), &parsed)
			in.PriorMonthlyReports = append(in.PriorMonthlyReports, store.PriorMonthlySummary{
				Year:                    py,
				Month:                   time.Month(pm),
				OverallTrajectory:       parsed.OverallTrajectory,
				Strengths:               parsed.Strengths,
				WatchOuts:               parsed.WatchOuts,
				GuardianRecommendations: parsed.GuardianRecommendations,
			})
		}
		pRows.Close()
	}
	return in, nil
}

func (s *DBStore) SaveMonthlyReport(ctx context.Context, r store.MonthlyReport) error {
	if r.ID == "" {
		r.ID = uuid.NewString()
	}
	stmt := `INSERT INTO monthly_reports (id, student_id, report_year, report_month, language, model_used, markdown_body, structured_json, created_at)
	         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	         ON CONFLICT (student_id, report_year, report_month, language) DO UPDATE SET
	           model_used = EXCLUDED.model_used,
	           markdown_body = EXCLUDED.markdown_body,
	           structured_json = EXCLUDED.structured_json,
	           created_at = EXCLUDED.created_at`
	_, err := s.db.ExecContext(ctx, s.q(stmt),
		r.ID, r.StudentID, r.Year, int(r.Month), r.Language, r.ModelUsed, r.MarkdownBody, r.StructuredJSON, s.formatTS(r.CreatedAt))
	return err
}

func (s *DBStore) MarkMonthlyReportDelivered(ctx context.Context, reportID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, s.q(`UPDATE monthly_reports SET delivered_at = ? WHERE id = ?`), s.formatTS(at), reportID)
	return err
}

func (s *DBStore) ListMonthlyReports(ctx context.Context, studentID, language string, limit int) ([]store.MonthlyReport, error) {
	if limit <= 0 {
		limit = 12
	}
	rows, err := s.db.QueryContext(ctx, s.q(`
		SELECT id, student_id, report_year, report_month, language, model_used, markdown_body, structured_json, delivered_at, created_at
		FROM monthly_reports
		WHERE (? = '' OR student_id = ?) AND (? = '' OR language = ?)
		ORDER BY report_year DESC, report_month DESC LIMIT ?`), studentID, studentID, language, language, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.MonthlyReport
	for rows.Next() {
		var r store.MonthlyReport
		var mo int
		var del, cr any
		if err := rows.Scan(&r.ID, &r.StudentID, &r.Year, &mo, &r.Language, &r.ModelUsed, &r.MarkdownBody, &r.StructuredJSON, &del, &cr); err != nil {
			return nil, err
		}
		r.Month = time.Month(mo)
		if ts := parseTS(del); !ts.IsZero() {
			r.DeliveredAt = &ts
		}
		r.CreatedAt = parseTS(cr)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *DBStore) HasDocumentArtifact(ctx context.Context, studentID, sourceType, sourceID, sha string) (bool, error) {
	var cnt int
	err := s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM document_artifacts WHERE student_id = ? AND source_type = ? AND source_id = ? AND sha256 = ?`),
		studentID, sourceType, sourceID, sha).Scan(&cnt)
	return cnt > 0, err
}

func (s *DBStore) RecordDocumentArtifact(ctx context.Context, doc store.DocumentArtifact) error {
	if doc.ID == "" {
		doc.ID = uuid.NewString()
	}
	stmt := `INSERT INTO document_artifacts (id, student_id, source_type, source_id, title, file_name, content_type, sha256, exported_path, exported_at)
	         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (student_id, source_type, source_id, sha256) DO NOTHING`
	_, err := s.db.ExecContext(ctx, s.q(stmt),
		doc.ID, doc.StudentID, doc.SourceType, doc.SourceID, doc.Title, doc.FileName, doc.ContentType, doc.SHA256, doc.ExportedPath, s.formatTS(doc.ExportedAt))
	return err
}

func (s *DBStore) GetDomainGaugeSnapshot(ctx context.Context) ([]store.StudentGaugeSnapshot, error) {
	students, err := s.ListStudents(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	today := now.Format("2006-01-02")
	plus7 := now.AddDate(0, 0, 7).Format("2006-01-02")
	minus30 := now.AddDate(0, 0, -30).Format("2006-01-02")

	out := make([]store.StudentGaugeSnapshot, 0, len(students))
	for _, st := range students {
		snap := store.StudentGaugeSnapshot{
			StudentID:             st.ID,
			StudentName:           st.DisplayName(),
			LatestGradesBySubject: make(map[string]float64),
		}
		_ = s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM school_messages WHERE student_id = ? AND unread_in_wilma = ?`),
			st.ID, boolArg(s.dialect, true)).Scan(&snap.UnreadMessages)
		_ = s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM school_messages WHERE student_id = ? AND (needs_reply = ? OR needs_action = ?) AND acked_at IS NULL`),
			st.ID, boolArg(s.dialect, true), boolArg(s.dialect, true)).Scan(&snap.UnackedActionable)
		_ = s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM exams WHERE student_id = ? AND exam_date >= ? AND exam_date <= ? AND grade_raw = ''`),
			st.ID, today, plus7).Scan(&snap.UpcomingExams7d)
		_ = s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM lesson_notes WHERE student_id = ? AND is_unexplained_absence = ? AND note_date >= ?`),
			st.ID, boolArg(s.dialect, true), minus30).Scan(&snap.UnexplainedAbsences30d)

		gRows, err := s.db.QueryContext(ctx, s.q(`SELECT subject, grade_numeric FROM exams WHERE student_id = ? AND grade_numeric IS NOT NULL ORDER BY exam_date DESC`), st.ID)
		if err == nil {
			for gRows.Next() {
				var subj string
				var num float64
				if gRows.Scan(&subj, &num) == nil {
					if _, exists := snap.LatestGradesBySubject[subj]; !exists {
						snap.LatestGradesBySubject[subj] = num
					}
				}
			}
			gRows.Close()
		}
		out = append(out, snap)
	}
	return out, nil
}

func (s *DBStore) GetServiceStatus(ctx context.Context) (*store.ServiceStatus, error) {
	st := &store.ServiceStatus{}
	_ = s.db.QueryRowContext(ctx, s.q(`SELECT version FROM runtime_config WHERE id = 1`)).Scan(&st.ConfigVersion)
	_ = s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM wilma_accounts`)).Scan(&st.AccountsCount)
	_ = s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM students WHERE active = ?`), boolArg(s.dialect, true)).Scan(&st.StudentsCount)
	_ = s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM delivery_targets WHERE enabled = ?`), boolArg(s.dialect, true)).Scan(&st.TargetsCount)
	_ = s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM school_messages WHERE screened_at IS NULL`)).Scan(&st.PendingScreenCount)
	var bPending int
	_ = s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM bulletins WHERE screened_at IS NULL`)).Scan(&bPending)
	st.PendingScreenCount += bPending

	_ = s.db.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM school_messages WHERE (needs_reply = ? OR needs_action = ?) AND acked_at IS NULL`),
		boolArg(s.dialect, true), boolArg(s.dialect, true)).Scan(&st.UnackedActionableCount)

	var lastSync any
	if err := s.db.QueryRowContext(ctx, s.q(`SELECT finished_at FROM sync_runs WHERE finished_at IS NOT NULL ORDER BY finished_at DESC LIMIT 1`)).Scan(&lastSync); err == nil {
		if ts := parseTS(lastSync); !ts.IsZero() {
			st.LastSyncAt = &ts
		}
	}
	return st, nil
}

func contentHash(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(strings.TrimSpace(p)))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func classifyLessonNoteHeuristic(typeLabel, note string) (sentiment string, unexplained bool) {
	low := strings.ToLower(typeLabel + " " + note)
	switch {
	case strings.Contains(low, "selvittämätön") || strings.Contains(low, "luvaton") || strings.Contains(low, "unexplained"):
		return "absence", true
	case strings.Contains(low, "poissa") || strings.Contains(low, "sairas") || strings.Contains(low, "absence"):
		return "absence", false
	case strings.Contains(low, "kiitos") || strings.Contains(low, "hyvä") || strings.Contains(low, "hieno") || strings.Contains(low, "positiiv") || strings.Contains(low, "praise"):
		return "positive", false
	case strings.Contains(low, "myöhä") || strings.Contains(low, "unoht") || strings.Contains(low, "häiri") || strings.Contains(low, "tehtäv") || strings.Contains(low, "late"):
		return "concern", false
	default:
		return "neutral", false
	}
}

func nonNilSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilReplies(s []wilma.MessageReply) []wilma.MessageReply {
	if s == nil {
		return []wilma.MessageReply{}
	}
	return s
}

func nonNilResources(s []wilma.BulletinResource) []wilma.BulletinResource {
	if s == nil {
		return []wilma.BulletinResource{}
	}
	return s
}
