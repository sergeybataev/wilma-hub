-- +goose Up
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS runtime_config (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    version INTEGER NOT NULL DEFAULT 1,
    config_json TEXT NOT NULL,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS wilma_accounts (
    id TEXT PRIMARY KEY,
    label TEXT NOT NULL DEFAULT '',
    base_url TEXT NOT NULL,
    username TEXT NOT NULL,
    password_env TEXT NOT NULL,
    totp_secret_env TEXT NOT NULL DEFAULT '',
    mark_read_on_ack INTEGER NOT NULL DEFAULT 0,
    enabled INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS students (
    id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL REFERENCES wilma_accounts(id) ON DELETE CASCADE,
    student_number TEXT NOT NULL,
    full_name TEXT NOT NULL,
    class_name TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL DEFAULT 'guardian',
    metadata_json TEXT NOT NULL DEFAULT '{}',
    active INTEGER NOT NULL DEFAULT 1,
    last_seen_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (account_id, student_number)
);

CREATE TABLE IF NOT EXISTS delivery_targets (
    id TEXT PRIMARY KEY,
    kind TEXT NOT NULL CHECK (kind IN ('telegram', 'slack')),
    name TEXT NOT NULL DEFAULT '',
    destination_id TEXT NOT NULL,
    token_env TEXT NOT NULL,
    language TEXT NOT NULL DEFAULT 'en',
    authorized_user_ids TEXT NOT NULL DEFAULT '[]',
    student_ids TEXT NOT NULL DEFAULT '[]',
    receive_daily_digest INTEGER NOT NULL DEFAULT 1,
    receive_urgent_alerts INTEGER NOT NULL DEFAULT 1,
    receive_monthly_reports INTEGER NOT NULL DEFAULT 1,
    quiet_hours_start TEXT NOT NULL DEFAULT '',
    quiet_hours_end TEXT NOT NULL DEFAULT '',
    interactive_polling INTEGER NOT NULL DEFAULT 1,
    enabled INTEGER NOT NULL DEFAULT 1,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS schedule_lessons (
    student_id TEXT NOT NULL REFERENCES students(id) ON DELETE CASCADE,
    lesson_date TEXT NOT NULL,
    start_time TEXT NOT NULL,
    end_time TEXT NOT NULL,
    day_of_week INTEGER NOT NULL DEFAULT 0,
    subject TEXT NOT NULL DEFAULT '',
    subject_code TEXT NOT NULL DEFAULT '',
    teacher TEXT NOT NULL DEFAULT '',
    teacher_code TEXT NOT NULL DEFAULT '',
    room TEXT NOT NULL DEFAULT '',
    group_id INTEGER NOT NULL DEFAULT 0,
    cancelled INTEGER NOT NULL DEFAULT 0,
    first_seen_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (student_id, lesson_date, start_time, group_id)
);

CREATE TABLE IF NOT EXISTS school_messages (
    id TEXT PRIMARY KEY,
    student_id TEXT NOT NULL REFERENCES students(id) ON DELETE CASCADE,
    wilma_id INTEGER NOT NULL,
    folder TEXT NOT NULL DEFAULT 'inbox',
    subject TEXT NOT NULL DEFAULT '',
    sender_name TEXT NOT NULL DEFAULT '',
    sent_at TEXT NOT NULL,
    unread_in_wilma INTEGER NOT NULL DEFAULT 0,
    body_raw TEXT NOT NULL DEFAULT '',
    replies_json TEXT NOT NULL DEFAULT '[]',
    invitation_json TEXT,
    content_hash TEXT NOT NULL DEFAULT '',
    screened_at TEXT,
    screen_result_json TEXT,
    urgency TEXT NOT NULL DEFAULT 'NORMAL',
    category TEXT NOT NULL DEFAULT '',
    needs_reply INTEGER NOT NULL DEFAULT 0,
    needs_action INTEGER NOT NULL DEFAULT 0,
    deadline TEXT,
    suggested_reply_fi TEXT NOT NULL DEFAULT '',
    urgent_alert_sent_at TEXT,
    digest_sent_at TEXT,
    acked_at TEXT,
    acked_by TEXT NOT NULL DEFAULT '',
    marked_read_in_wilma_at TEXT,
    fetched_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (student_id, wilma_id)
);

CREATE TABLE IF NOT EXISTS bulletins (
    id TEXT PRIMARY KEY,
    student_id TEXT NOT NULL REFERENCES students(id) ON DELETE CASCADE,
    wilma_id INTEGER NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    subtitle TEXT NOT NULL DEFAULT '',
    author TEXT NOT NULL DEFAULT '',
    published_at TEXT,
    pinned INTEGER NOT NULL DEFAULT 0,
    archived INTEGER NOT NULL DEFAULT 0,
    body_raw TEXT NOT NULL DEFAULT '',
    resources_json TEXT NOT NULL DEFAULT '[]',
    content_hash TEXT NOT NULL DEFAULT '',
    screened_at TEXT,
    screen_result_json TEXT,
    urgency TEXT NOT NULL DEFAULT 'NORMAL',
    needs_action INTEGER NOT NULL DEFAULT 0,
    deadline TEXT,
    urgent_alert_sent_at TEXT,
    digest_sent_at TEXT,
    acked_at TEXT,
    acked_by TEXT NOT NULL DEFAULT '',
    fetched_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (student_id, wilma_id)
);

CREATE TABLE IF NOT EXISTS exams (
    id TEXT PRIMARY KEY,
    student_id TEXT NOT NULL REFERENCES students(id) ON DELETE CASCADE,
    wilma_id INTEGER NOT NULL DEFAULT 0,
    exam_date TEXT NOT NULL,
    exam_time TEXT NOT NULL DEFAULT '',
    name TEXT NOT NULL DEFAULT '',
    subject TEXT NOT NULL DEFAULT '',
    subject_code TEXT NOT NULL DEFAULT '',
    topic_raw TEXT NOT NULL DEFAULT '',
    teacher TEXT NOT NULL DEFAULT '',
    grade_raw TEXT NOT NULL DEFAULT '',
    grade_numeric REAL,
    score_pct REAL,
    grade_kind TEXT NOT NULL DEFAULT '',
    verbal_grade_raw TEXT NOT NULL DEFAULT '',
    seen_in_wilma_date TEXT,
    graded_at TEXT,
    digest_sent_at TEXT,
    urgent_alert_sent_at TEXT,
    fetched_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (student_id, exam_date, subject, name)
);

CREATE TABLE IF NOT EXISTS course_assessments (
    id TEXT PRIMARY KEY,
    student_id TEXT NOT NULL REFERENCES students(id) ON DELETE CASCADE,
    subject_name TEXT NOT NULL,
    course_name TEXT NOT NULL,
    course_code TEXT NOT NULL DEFAULT '',
    credits TEXT NOT NULL DEFAULT '',
    completed_date TEXT,
    grade_raw TEXT NOT NULL DEFAULT '',
    grade_numeric REAL,
    score_pct REAL,
    grade_kind TEXT NOT NULL DEFAULT '',
    first_seen_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (student_id, subject_name, course_name, course_code)
);

CREATE TABLE IF NOT EXISTS homework_items (
    id TEXT PRIMARY KEY,
    student_id TEXT NOT NULL REFERENCES students(id) ON DELETE CASCADE,
    homework_date TEXT NOT NULL,
    subject TEXT NOT NULL DEFAULT '',
    subject_code TEXT NOT NULL DEFAULT '',
    teacher TEXT NOT NULL DEFAULT '',
    homework_raw TEXT NOT NULL,
    digest_sent_at TEXT,
    fetched_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (student_id, homework_date, subject, homework_raw)
);

CREATE TABLE IF NOT EXISTS lesson_notes (
    id TEXT PRIMARY KEY,
    student_id TEXT NOT NULL REFERENCES students(id) ON DELETE CASCADE,
    note_date TEXT NOT NULL,
    start_time TEXT NOT NULL DEFAULT '',
    end_time TEXT NOT NULL DEFAULT '',
    subject TEXT NOT NULL DEFAULT '',
    type_label TEXT NOT NULL DEFAULT '',
    type_class TEXT NOT NULL DEFAULT '',
    teacher TEXT NOT NULL DEFAULT '',
    note_raw TEXT NOT NULL DEFAULT '',
    sentiment TEXT NOT NULL DEFAULT '',
    is_unexplained_absence INTEGER NOT NULL DEFAULT 0,
    urgent_alert_sent_at TEXT,
    digest_sent_at TEXT,
    acked_at TEXT,
    acked_by TEXT NOT NULL DEFAULT '',
    fetched_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (student_id, note_date, start_time, subject, type_label, note_raw)
);

CREATE TABLE IF NOT EXISTS item_translations (
    item_kind TEXT NOT NULL,
    item_id TEXT NOT NULL,
    language TEXT NOT NULL,
    content_hash TEXT NOT NULL DEFAULT '',
    translated_title TEXT NOT NULL DEFAULT '',
    translated_body TEXT NOT NULL DEFAULT '',
    summary TEXT NOT NULL DEFAULT '',
    action_items_json TEXT NOT NULL DEFAULT '[]',
    model_used TEXT NOT NULL DEFAULT '',
    analyzed_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (item_kind, item_id, language)
);

CREATE TABLE IF NOT EXISTS translation_cache (
    source_text TEXT NOT NULL,
    language TEXT NOT NULL,
    context TEXT NOT NULL DEFAULT 'general',
    translated_text TEXT NOT NULL,
    model_used TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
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
    exported_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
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
    structured_json TEXT NOT NULL DEFAULT '{}',
    delivered_at TEXT,
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (student_id, report_year, report_month, language)
);

CREATE TABLE IF NOT EXISTS digest_runs (
    id TEXT PRIMARY KEY,
    target_id TEXT NOT NULL,
    digest_date TEXT NOT NULL,
    language TEXT NOT NULL DEFAULT 'en',
    item_count INTEGER NOT NULL DEFAULT 0,
    external_ref TEXT NOT NULL DEFAULT '',
    sent_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS sync_runs (
    id TEXT PRIMARY KEY,
    account_id TEXT NOT NULL,
    profile TEXT NOT NULL DEFAULT 'incremental',
    status TEXT NOT NULL DEFAULT 'ok',
    summary_json TEXT NOT NULL DEFAULT '{}',
    started_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    finished_at TEXT
);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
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
