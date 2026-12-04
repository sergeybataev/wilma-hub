-- +goose Up
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS runtime_config (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    version BIGINT NOT NULL DEFAULT 1,
    config_json JSONB NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS wilma_accounts (
    id TEXT PRIMARY KEY,
    label TEXT NOT NULL DEFAULT '',
    base_url TEXT NOT NULL,
    username TEXT NOT NULL,
    password_env TEXT NOT NULL,
    totp_secret_env TEXT NOT NULL DEFAULT '',
    mark_read_on_ack BOOLEAN NOT NULL DEFAULT FALSE,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS students (
    id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES wilma_accounts(id) ON DELETE CASCADE,
    student_number TEXT NOT NULL,
    full_name TEXT NOT NULL,
    class_name TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL DEFAULT 'guardian',
    metadata_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    active BOOLEAN NOT NULL DEFAULT TRUE,
    last_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (account_id, student_number)
);

CREATE TABLE IF NOT EXISTS delivery_targets (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('telegram', 'slack')),
    name TEXT NOT NULL DEFAULT '',
    destination_id TEXT NOT NULL,
    token_env TEXT NOT NULL,
    language TEXT NOT NULL DEFAULT 'en',
    authorized_user_ids JSONB NOT NULL DEFAULT '[]'::jsonb,
    student_ids JSONB NOT NULL DEFAULT '[]'::jsonb,
    receive_daily_digest BOOLEAN NOT NULL DEFAULT TRUE,
    receive_urgent_alerts BOOLEAN NOT NULL DEFAULT TRUE,
    receive_monthly_reports BOOLEAN NOT NULL DEFAULT TRUE,
    quiet_hours_start TEXT NOT NULL DEFAULT '',
    quiet_hours_end TEXT NOT NULL DEFAULT '',
    interactive_polling BOOLEAN NOT NULL DEFAULT TRUE,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS schedule_lessons (
    student_id TEXT NOT NULL REFERENCES students(id) ON DELETE CASCADE,
    lesson_date DATE NOT NULL,
    start_time TEXT NOT NULL,
    end_time TEXT NOT NULL,
    day_of_week SMALLINT NOT NULL DEFAULT 0,
    subject TEXT NOT NULL DEFAULT '',
    subject_code TEXT NOT NULL DEFAULT '',
    teacher TEXT NOT NULL DEFAULT '',
    teacher_code TEXT NOT NULL DEFAULT '',
    room TEXT NOT NULL DEFAULT '',
    group_id BIGINT NOT NULL DEFAULT 0,
    cancelled BOOLEAN NOT NULL DEFAULT FALSE,
    first_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (student_id, lesson_date, start_time, group_id)
);
CREATE INDEX IF NOT EXISTS idx_schedule_lessons_student_date ON schedule_lessons (student_id, lesson_date);

CREATE TABLE IF NOT EXISTS school_messages (
    id TEXT PRIMARY KEY,
    student_id TEXT NOT NULL REFERENCES students(id) ON DELETE CASCADE,
    wilma_id BIGINT NOT NULL,
    folder TEXT NOT NULL DEFAULT 'inbox',
    subject TEXT NOT NULL DEFAULT '',
    sender_name TEXT NOT NULL DEFAULT '',
    sent_at TIMESTAMPTZ NOT NULL,
    unread_in_wilma BOOLEAN NOT NULL DEFAULT FALSE,
    body_raw TEXT NOT NULL DEFAULT '',
    replies_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    invitation_json JSONB,
    content_hash TEXT NOT NULL DEFAULT '',
    screened_at TIMESTAMPTZ,
    screen_result_json JSONB,
    urgency TEXT NOT NULL DEFAULT 'NORMAL',
    category TEXT NOT NULL DEFAULT '',
    needs_reply BOOLEAN NOT NULL DEFAULT FALSE,
    needs_action BOOLEAN NOT NULL DEFAULT FALSE,
    deadline DATE,
    suggested_reply_fi TEXT NOT NULL DEFAULT '',
    urgent_alert_sent_at TIMESTAMPTZ,
    digest_sent_at TIMESTAMPTZ,
    acked_at TIMESTAMPTZ,
    acked_by TEXT NOT NULL DEFAULT '',
    marked_read_in_wilma_at TIMESTAMPTZ,
    fetched_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (student_id, wilma_id)
);
CREATE INDEX IF NOT EXISTS idx_school_messages_pending_screen ON school_messages (sent_at DESC) WHERE screened_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_school_messages_student_sent ON school_messages (student_id, sent_at DESC);

CREATE TABLE IF NOT EXISTS bulletins (
    id TEXT PRIMARY KEY,
    student_id TEXT NOT NULL REFERENCES students(id) ON DELETE CASCADE,
    wilma_id BIGINT NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    subtitle TEXT NOT NULL DEFAULT '',
    author TEXT NOT NULL DEFAULT '',
    published_at TIMESTAMPTZ,
    pinned BOOLEAN NOT NULL DEFAULT FALSE,
    archived BOOLEAN NOT NULL DEFAULT FALSE,
    body_raw TEXT NOT NULL DEFAULT '',
    resources_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    content_hash TEXT NOT NULL DEFAULT '',
    screened_at TIMESTAMPTZ,
    screen_result_json JSONB,
    urgency TEXT NOT NULL DEFAULT 'NORMAL',
    needs_action BOOLEAN NOT NULL DEFAULT FALSE,
    deadline DATE,
    urgent_alert_sent_at TIMESTAMPTZ,
    digest_sent_at TIMESTAMPTZ,
    acked_at TIMESTAMPTZ,
    acked_by TEXT NOT NULL DEFAULT '',
    fetched_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (student_id, wilma_id)
);
CREATE INDEX IF NOT EXISTS idx_bulletins_pending_screen ON bulletins (fetched_at DESC) WHERE screened_at IS NULL;

CREATE TABLE IF NOT EXISTS exams (
    id TEXT PRIMARY KEY,
    student_id TEXT NOT NULL REFERENCES students(id) ON DELETE CASCADE,
    wilma_id BIGINT NOT NULL DEFAULT 0,
    exam_date DATE NOT NULL,
    exam_time TEXT NOT NULL DEFAULT '',
    name TEXT NOT NULL DEFAULT '',
    subject TEXT NOT NULL DEFAULT '',
    subject_code TEXT NOT NULL DEFAULT '',
    topic_raw TEXT NOT NULL DEFAULT '',
    teacher TEXT NOT NULL DEFAULT '',
    grade_raw TEXT NOT NULL DEFAULT '',
    grade_numeric NUMERIC(4,2),
    score_pct NUMERIC(5,2),
    grade_kind TEXT NOT NULL DEFAULT '',
    verbal_grade_raw TEXT NOT NULL DEFAULT '',
    seen_in_wilma_date DATE,
    graded_at TIMESTAMPTZ,
    digest_sent_at TIMESTAMPTZ,
    urgent_alert_sent_at TIMESTAMPTZ,
    fetched_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (student_id, exam_date, subject, name)
);
CREATE INDEX IF NOT EXISTS idx_exams_student_date ON exams (student_id, exam_date DESC);

CREATE TABLE IF NOT EXISTS course_assessments (
    id TEXT PRIMARY KEY,
    student_id TEXT NOT NULL REFERENCES students(id) ON DELETE CASCADE,
    subject_name TEXT NOT NULL,
    course_name TEXT NOT NULL,
    course_code TEXT NOT NULL DEFAULT '',
    credits TEXT NOT NULL DEFAULT '',
    completed_date DATE,
    grade_raw TEXT NOT NULL DEFAULT '',
    grade_numeric NUMERIC(4,2),
    score_pct NUMERIC(5,2),
    grade_kind TEXT NOT NULL DEFAULT '',
    first_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (student_id, subject_name, course_name, course_code)
);
CREATE INDEX IF NOT EXISTS idx_course_assessments_student ON course_assessments (student_id, completed_date DESC);

CREATE TABLE IF NOT EXISTS homework_items (
    id TEXT PRIMARY KEY,
    student_id TEXT NOT NULL REFERENCES students(id) ON DELETE CASCADE,
    homework_date DATE NOT NULL,
    subject TEXT NOT NULL DEFAULT '',
    subject_code TEXT NOT NULL DEFAULT '',
    teacher TEXT NOT NULL DEFAULT '',
    homework_raw TEXT NOT NULL,
    digest_sent_at TIMESTAMPTZ,
    fetched_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (student_id, homework_date, subject, homework_raw)
);
CREATE INDEX IF NOT EXISTS idx_homework_student_date ON homework_items (student_id, homework_date DESC);

CREATE TABLE IF NOT EXISTS lesson_notes (
    id TEXT PRIMARY KEY,
    student_id TEXT NOT NULL REFERENCES students(id) ON DELETE CASCADE,
    note_date DATE NOT NULL,
    start_time TEXT NOT NULL DEFAULT '',
    end_time TEXT NOT NULL DEFAULT '',
    subject TEXT NOT NULL DEFAULT '',
    type_label TEXT NOT NULL DEFAULT '',
    type_class TEXT NOT NULL DEFAULT '',
    teacher TEXT NOT NULL DEFAULT '',
    note_raw TEXT NOT NULL DEFAULT '',
    sentiment TEXT NOT NULL DEFAULT '',
    is_unexplained_absence BOOLEAN NOT NULL DEFAULT FALSE,
    urgent_alert_sent_at TIMESTAMPTZ,
    digest_sent_at TIMESTAMPTZ,
    acked_at TIMESTAMPTZ,
    acked_by TEXT NOT NULL DEFAULT '',
    fetched_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (student_id, note_date, start_time, subject, type_label, note_raw)
);
CREATE INDEX IF NOT EXISTS idx_lesson_notes_student_date ON lesson_notes (student_id, note_date DESC);

CREATE TABLE IF NOT EXISTS item_translations (
    item_kind TEXT NOT NULL,
    item_id TEXT NOT NULL,
    language TEXT NOT NULL,
    content_hash TEXT NOT NULL DEFAULT '',
    translated_title TEXT NOT NULL DEFAULT '',
    translated_body TEXT NOT NULL DEFAULT '',
    summary TEXT NOT NULL DEFAULT '',
    action_items_json JSONB NOT NULL DEFAULT '[]'::jsonb,
    model_used TEXT NOT NULL DEFAULT '',
    analyzed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (item_kind, item_id, language)
);

CREATE TABLE IF NOT EXISTS translation_cache (
    source_text TEXT NOT NULL,
    language TEXT NOT NULL,
    context TEXT NOT NULL DEFAULT 'general',
    translated_text TEXT NOT NULL,
    model_used TEXT NOT NULL DEFAULT '',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (source_text, language, context)
);

CREATE TABLE IF NOT EXISTS document_artifacts (
    id TEXT PRIMARY KEY,
    student_id TEXT NOT NULL REFERENCES students(id) ON DELETE CASCADE,
    source_type TEXT NOT NULL,
    source_id TEXT NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    file_name TEXT NOT NULL DEFAULT '',
    content_type TEXT NOT NULL DEFAULT '',
    sha256 TEXT NOT NULL,
    exported_path TEXT NOT NULL DEFAULT '',
    exported_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (student_id, source_type, source_id, sha256)
);

CREATE TABLE IF NOT EXISTS monthly_reports (
    id TEXT PRIMARY KEY,
    student_id TEXT NOT NULL REFERENCES students(id) ON DELETE CASCADE,
    report_year INTEGER NOT NULL,
    report_month INTEGER NOT NULL CHECK (report_month BETWEEN 1 AND 12),
    language TEXT NOT NULL DEFAULT 'en',
    model_used TEXT NOT NULL DEFAULT '',
    markdown_body TEXT NOT NULL,
    structured_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    delivered_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (student_id, report_year, report_month, language)
);

CREATE TABLE IF NOT EXISTS digest_runs (
    id TEXT PRIMARY KEY,
    target_id TEXT NOT NULL,
    digest_date DATE NOT NULL,
    language TEXT NOT NULL DEFAULT 'en',
    item_count INTEGER NOT NULL DEFAULT 0,
    external_ref TEXT NOT NULL DEFAULT '',
    sent_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS sync_runs (
    id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL,
    profile TEXT NOT NULL DEFAULT 'incremental',
    status TEXT NOT NULL DEFAULT 'ok',
    summary_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ
);

-- Live config reload trigger
CREATE OR REPLACE FUNCTION notify_wilma_config_changed() RETURNS trigger AS $$
BEGIN
    PERFORM pg_notify('wilma_config_changed', TG_TABLE_NAME);
    RETURN COALESCE(NEW, OLD);
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_runtime_config_changed ON runtime_config;
CREATE TRIGGER trg_runtime_config_changed
    AFTER INSERT OR UPDATE OR DELETE ON runtime_config
    FOR EACH STATEMENT EXECUTE FUNCTION notify_wilma_config_changed();

DROP TRIGGER IF EXISTS trg_wilma_accounts_changed ON wilma_accounts;
CREATE TRIGGER trg_wilma_accounts_changed
    AFTER INSERT OR UPDATE OR DELETE ON wilma_accounts
    FOR EACH STATEMENT EXECUTE FUNCTION notify_wilma_config_changed();

DROP TRIGGER IF EXISTS trg_students_changed ON students;
CREATE TRIGGER trg_students_changed
    AFTER INSERT OR UPDATE OR DELETE ON students
    FOR EACH STATEMENT EXECUTE FUNCTION notify_wilma_config_changed();

DROP TRIGGER IF EXISTS trg_delivery_targets_changed ON delivery_targets;
CREATE TRIGGER trg_delivery_targets_changed
    AFTER INSERT OR UPDATE OR DELETE ON delivery_targets
    FOR EACH STATEMENT EXECUTE FUNCTION notify_wilma_config_changed();

-- Curated read-only views for Grafana (wilma_ro)
CREATE OR REPLACE VIEW v_monthly_grades AS
WITH all_grades AS (
    SELECT
        e.student_id,
        date_trunc('month', e.exam_date::timestamp)::date AS month_start,
        e.subject,
        e.grade_numeric,
        e.score_pct,
        'exam'::text AS source_kind
    FROM exams e
    WHERE e.grade_raw <> ''
    UNION ALL
    SELECT
        c.student_id,
        date_trunc('month', COALESCE(c.completed_date, c.first_seen_at::date)::timestamp)::date AS month_start,
        c.subject_name AS subject,
        c.grade_numeric,
        c.score_pct,
        'course'::text AS source_kind
    FROM course_assessments c
    WHERE c.grade_raw <> ''
)
SELECT
    g.student_id,
    COALESCE(NULLIF(s.metadata_json->>'nickname', ''), s.full_name) AS student_name,
    g.month_start,
    g.subject,
    g.source_kind,
    COUNT(*) AS assessment_count,
    ROUND(AVG(g.grade_numeric)::numeric, 2) AS avg_grade,
    MIN(g.grade_numeric) AS min_grade,
    MAX(g.grade_numeric) AS max_grade,
    ROUND(AVG(g.score_pct)::numeric, 2) AS avg_score_pct
FROM all_grades g
JOIN students s ON s.id = g.student_id
GROUP BY g.student_id, student_name, g.month_start, g.subject, g.source_kind;

CREATE OR REPLACE VIEW v_monthly_lesson_notes AS
SELECT
    n.student_id,
    COALESCE(NULLIF(s.metadata_json->>'nickname', ''), s.full_name) AS student_name,
    date_trunc('month', n.note_date::timestamp)::date AS month_start,
    COALESCE(NULLIF(n.sentiment, ''), 'neutral') AS sentiment,
    n.type_label,
    n.is_unexplained_absence,
    COUNT(*) AS note_count
FROM lesson_notes n
JOIN students s ON s.id = n.student_id
GROUP BY n.student_id, student_name, month_start, sentiment, n.type_label, n.is_unexplained_absence;

CREATE OR REPLACE VIEW v_exam_timeline AS
SELECT
    e.id,
    e.student_id,
    COALESCE(NULLIF(s.metadata_json->>'nickname', ''), s.full_name) AS student_name,
    e.exam_date,
    e.exam_time,
    e.subject,
    e.name,
    e.teacher,
    e.grade_raw,
    e.grade_numeric,
    e.score_pct,
    e.grade_kind,
    e.verbal_grade_raw,
    (e.exam_date >= CURRENT_DATE AND e.grade_raw = '') AS is_upcoming
FROM exams e
JOIN students s ON s.id = e.student_id;

CREATE OR REPLACE VIEW v_monthly_reports AS
SELECT
    r.id,
    r.student_id,
    COALESCE(NULLIF(s.metadata_json->>'nickname', ''), s.full_name) AS student_name,
    make_date(r.report_year, r.report_month, 1) AS report_month_date,
    r.report_year,
    r.report_month,
    r.language,
    r.model_used,
    r.markdown_body,
    r.structured_json,
    r.created_at
FROM monthly_reports r
JOIN students s ON s.id = r.student_id;

CREATE OR REPLACE VIEW v_daily_schedule AS
SELECT
    l.student_id,
    COALESCE(NULLIF(s.metadata_json->>'nickname', ''), s.full_name) AS student_name,
    l.lesson_date,
    MIN(l.start_time) FILTER (WHERE NOT l.cancelled) AS first_lesson_start,
    MAX(l.end_time) FILTER (WHERE NOT l.cancelled) AS last_lesson_end,
    COUNT(*) FILTER (WHERE NOT l.cancelled) AS lesson_count,
    STRING_AGG(l.subject, ', ' ORDER BY l.start_time) FILTER (WHERE NOT l.cancelled) AS subjects_summary
FROM schedule_lessons l
JOIN students s ON s.id = l.student_id
GROUP BY l.student_id, student_name, l.lesson_date;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP VIEW IF EXISTS v_daily_schedule;
DROP VIEW IF EXISTS v_monthly_reports;
DROP VIEW IF EXISTS v_exam_timeline;
DROP VIEW IF EXISTS v_monthly_lesson_notes;
DROP VIEW IF EXISTS v_monthly_grades;
DROP TRIGGER IF EXISTS trg_delivery_targets_changed ON delivery_targets;
DROP TRIGGER IF EXISTS trg_students_changed ON students;
DROP TRIGGER IF EXISTS trg_wilma_accounts_changed ON wilma_accounts;
DROP TRIGGER IF EXISTS trg_runtime_config_changed ON runtime_config;
DROP FUNCTION IF EXISTS notify_wilma_config_changed();
DROP TABLE IF EXISTS sync_runs;
DROP TABLE IF EXISTS digest_runs;
DROP TABLE IF EXISTS monthly_reports;
DROP TABLE IF EXISTS document_artifacts;
DROP TABLE IF EXISTS translation_cache;
DROP TABLE IF EXISTS item_translations;
DROP TABLE IF EXISTS lesson_notes;
DROP TABLE IF EXISTS homework_items;
DROP TABLE IF EXISTS course_assessments;
DROP TABLE IF EXISTS exams;
DROP TABLE IF EXISTS bulletins;
DROP TABLE IF EXISTS school_messages;
DROP TABLE IF EXISTS schedule_lessons;
DROP TABLE IF EXISTS delivery_targets;
DROP TABLE IF EXISTS students;
DROP TABLE IF EXISTS wilma_accounts;
DROP TABLE IF EXISTS runtime_config;
-- +goose StatementEnd
