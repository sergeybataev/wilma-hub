-- +goose Up
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS schedule_overrides (
    id TEXT PRIMARY KEY,
    student_id TEXT NOT NULL REFERENCES students(id) ON DELETE CASCADE,
    override_date DATE NOT NULL,
    source_kind TEXT NOT NULL CHECK (source_kind IN ('message', 'bulletin', 'manual')),
    source_id TEXT NOT NULL,
    override_start_time TEXT NOT NULL DEFAULT '',
    override_end_time TEXT NOT NULL DEFAULT '',
    no_school BOOLEAN NOT NULL DEFAULT FALSE,
    location_override TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT '',
    confidence REAL NOT NULL DEFAULT 1.0,
    active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (student_id, override_date, source_kind, source_id)
);
CREATE INDEX IF NOT EXISTS idx_schedule_overrides_student_date ON schedule_overrides (student_id, override_date) WHERE active = TRUE;

CREATE OR REPLACE VIEW v_daily_schedule AS
WITH base AS (
    SELECT
        l.student_id,
        l.lesson_date,
        MIN(l.start_time) FILTER (WHERE NOT l.cancelled) AS raw_first_start,
        MAX(l.end_time) FILTER (WHERE NOT l.cancelled) AS raw_last_end,
        COUNT(*) FILTER (WHERE NOT l.cancelled) AS lesson_count,
        STRING_AGG(l.subject, ', ' ORDER BY l.start_time) FILTER (WHERE NOT l.cancelled) AS subjects_summary
    FROM schedule_lessons l
    GROUP BY l.student_id, l.lesson_date
),
ov AS (
    SELECT DISTINCT ON (student_id, override_date)
        student_id,
        override_date,
        override_start_time,
        override_end_time,
        no_school,
        location_override,
        reason
    FROM schedule_overrides
    WHERE active = TRUE
    ORDER BY student_id, override_date, updated_at DESC
)
SELECT
    COALESCE(b.student_id, o.student_id) AS student_id,
    COALESCE(NULLIF(s.metadata_json->>'nickname', ''), s.full_name) AS student_name,
    COALESCE(b.lesson_date, o.override_date) AS lesson_date,
    CASE WHEN COALESCE(o.no_school, FALSE) THEN '' ELSE COALESCE(NULLIF(o.override_start_time, ''), b.raw_first_start, '') END AS first_lesson_start,
    CASE WHEN COALESCE(o.no_school, FALSE) THEN '' ELSE COALESCE(NULLIF(o.override_end_time, ''), b.raw_last_end, '') END AS last_lesson_end,
    CASE WHEN COALESCE(o.no_school, FALSE) THEN 0 ELSE COALESCE(b.lesson_count, 0) END AS lesson_count,
    COALESCE(b.subjects_summary, '') AS subjects_summary,
    (o.student_id IS NOT NULL) AS has_schedule_override,
    COALESCE(o.location_override, '') AS location_override,
    COALESCE(o.reason, '') AS schedule_override_reason
FROM base b
FULL OUTER JOIN ov o ON o.student_id = b.student_id AND o.override_date = b.lesson_date
JOIN students s ON s.id = COALESCE(b.student_id, o.student_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS schedule_overrides;
-- +goose StatementEnd
