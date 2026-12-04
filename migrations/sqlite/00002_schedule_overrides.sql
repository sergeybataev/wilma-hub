-- +goose Up
-- +goose StatementBegin
CREATE TABLE IF NOT EXISTS schedule_overrides (
    id TEXT PRIMARY KEY,
    student_id TEXT NOT NULL REFERENCES students(id) ON DELETE CASCADE,
    override_date TEXT NOT NULL,
    source_kind TEXT NOT NULL CHECK (source_kind IN ('message', 'bulletin', 'manual')),
    source_id TEXT NOT NULL,
    override_start_time TEXT NOT NULL DEFAULT '',
    override_end_time TEXT NOT NULL DEFAULT '',
    no_school INTEGER NOT NULL DEFAULT 0,
    location_override TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT '',
    confidence REAL NOT NULL DEFAULT 1.0,
    active INTEGER NOT NULL DEFAULT 1,
    created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (student_id, override_date, source_kind, source_id)
);
CREATE INDEX IF NOT EXISTS idx_schedule_overrides_student_date ON schedule_overrides (student_id, override_date);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS schedule_overrides;
-- +goose StatementEnd
