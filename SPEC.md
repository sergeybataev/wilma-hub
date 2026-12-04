# Engineering Specification: `wilma-hub`

**Runtime:** Go 1.24+ | ConnectRPC (Protobuf + HTTP/JSON) | PostgreSQL 16+ (primary `Store` adapter, SQLite-swappable interface) | LiteLLM (OpenAI-compatible 3-tier LLM routing) | OpenTelemetry Go SDK (`OTLP` / `Prometheus` / `StatsD` / `None`) | Telegram & Slack Bot APIs

**Domain Language:** Canonical terms in this specification follow [GLOSSARY.md](./GLOSSARY.md). Architectural trade-offs are recorded in [docs/adr/](./docs/adr/).

---

## 1. Core Objectives & Invariants

Build a self-hosted, open-source, zero-PII Go service (`wilma-hub`) that continuously ingests school data from Finland's Wilma platform across one or more **Wilma Accounts** and **Students**, persists normalized structured history through a swappable `Store` seam, translates and triages free-text communications via a three-tier **LiteLLM** pipeline, delivers scheduled **Daily Digests**, **Urgent Alerts**, and **Monthly Reports** to configurable **Delivery Targets** (Telegram / Slack), exports **Document Artifacts** atomically to a local drop-folder, and exposes a Protobuf / HTTP+JSON / iCal API for **Home Assistant**, public-transit commute widgets, and **Grafana** analytics.

### Mandatory Invariants

1. **Strictly Read-Only Against Wilma ([ADR-0001](./docs/adr/0001-strictly-read-only-wilma-access.md)):**
   - `wilma-hub` never marks messages read, submits absence explanations, signs up for `Event Invitations`, or sends replies in Wilma.
   - Guardian coordination happens purely via local database-backed `Acknowledgment` state and copy-pasteable Finnish reply drafts.
2. **Service-Only Control & Consumer Surface ([ADR-0002](./docs/adr/0002-connectrpc-service-without-cli.md)):**
   - No operational CLI subcommands (`fetch`, `screen`, etc.). All manual triggers, backfills, configuration updates, and downstream consumer queries run over a single `:8080` ConnectRPC (Protobuf + HTTP/JSON) + HTTP server.
3. **Database-Backed Live Configuration Without Restarts ([ADR-0003](./docs/adr/0003-database-backed-live-config-with-env-secret-refs.md)):**
   - Runtime configuration (3-tier LLM models, target language, cron/calendar schedules, quiet hours, `Delivery Targets`, per-`Student` metadata overrides, document path template, telemetry domain-gauge toggle) lives in `Store` and hot-reloads in memory via `WatchConfig(ctx)` without restarting the process.
   - Raw credentials are **never** stored in plaintext in the database; config rows reference environment-variable names (e.g., `password_env`, `api_key_env`, `bot_token_env`).
4. **100% LiteLLM Three-Tier Routing ([ADR-0004](./docs/adr/0004-litellm-only-three-tier-llm-routing.md)):**
   - Every LLM call—`decision`, `flash`, and `thinking`—routes through a single OpenAI-compatible LiteLLM client with per-tier configurable model names. Zero vendor-specific cloud AI SDKs in this repository.
5. **Orthogonal, Idempotent Processing State:**
   - Every free-text item (`School Message`, `Bulletin`) and structured item (`Exam`, `Lesson Note`, `Document Artifact`) tracks independent timestamps (`screened_at`, `analyzed_at`, `urgent_alert_sent_at`, `digest_sent_at`, `acked_at`, `exported_at`) so any phase can be retried, backfilled, or reanalyzed cleanly via RPC without duplicate alerts.
6. **Zero PII or Hardcoded Deployment Details:**
   - Because `sergeybataev/wilma-hub` is a public repository, no personal names, municipal tenant URLs, school addresses, chat IDs, or credentials may ever appear in source, tests, or example configs.
7. **Deterministic Grade Normalization:**
   - Raw Finnish grades and verbal assessments are always stored verbatim alongside deterministic `Normalized Score` columns (`grade_numeric` on `4.0–10.0`, `score_pct` on `0.0–100.0`). Verbal-only or pass/fail evaluations keep numeric fields `NULL` so Grafana trend averages are never distorted.

---

## 2. Deep-Module Architecture & Seams

The codebase is organized into **six deep modules** coordinated by a central `orchestrator` and exposed via a thin `api` transport layer. Each seam exists only where concrete adapters genuinely vary (production vs. alternative backend vs. deterministic test fake).

```text
                ┌───────────────────────────────────────────────────────┐
                │            ConnectRPC + HTTP Server (:8080)           │
                │  • AdminService   (Sync, Digest, Report, Reanalyze)   │
                │  • ConfigService  (Get/Update live runtime config)    │
                │  • SchoolService  (DayPlan, Schedule, Summary, Exams) │
                │  • HTTP Helpers   (/healthz, /readyz, /metrics, .ics) │
                └──────────────────────────┬────────────────────────────┘
                                           │
                               ┌───────────▼───────────┐
                               │     orchestrator      │
                               │  • Scheduler (cron +  │
                               │    monthly cal rules) │
                               │  • Config live reload │
                               │  • Sync/Triage/Notify │
                               └──┬──┬──┬──┬──┬─────┬──┘
                                  │  │  │  │  │     │
        ┌─────────────────────────┘  │  │  │  │     └──────────────────────┐
        ▼                            ▼  │  ▼  ▼                            ▼
┌──────────────┐          ┌────────────┐│┌──────────────┐        ┌──────────────────┐
│ WilmaSource  │          │   Store    │││  LLMClient   │        │   DocumentSink   │
├──────────────┤          ├────────────┤│├──────────────┤        ├──────────────────┤
│ • Native Go  │          │ • Postgres │││ • LiteLLM    │        │ • Local FS       │
│   HTTP/TOTP  │          │   (primary)│││   3-tier     │        │   atomic writer  │
│ • Fake       │          │ • SQLite   │││   OpenAI API │        │ • Noop (off)     │
│   (tests)    │          │   (drop-in)│││ • Fake       │        └──────────────────┘
└──────────────┘          │ • Memory   │││   (tests)    │
                          └────────────┘│└──────────────┘
                                        │
                 ┌──────────────────────┴────────────────────┐
                 ▼                                           ▼
        ┌──────────────────┐                       ┌──────────────────┐
        │    Notifier      │                       │    Telemetry     │
        ├──────────────────┤                       ├──────────────────┤
        │ • Telegram       │                       │ • OTel OTLP      │
        │ • Slack          │                       │ • Prometheus     │
        │ • Multi-target   │                       │ • StatsD         │
        │   router         │                       │ • None           │
        └──────────────────┘                       └──────────────────┘
```

### Module Interfaces (Seams)

#### 2.1 `internal/wilma` — `WilmaSource` Seam
Hides municipal Wilma session cookies, `formkey` extraction, RFC 6238 TOTP MFA, automatic re-authentication on expired sessions, rate limiting, HTML scraping fallbacks, and multi-student switching behind one small interface:

```go
type WilmaSource interface {
    DiscoverStudents(ctx context.Context, acct AccountCredentials) ([]StudentInfo, error)
    FetchSnapshot(ctx context.Context, acct AccountCredentials, studentNumber string, opts FetchOptions) (*StudentSnapshot, error)
    DownloadDocument(ctx context.Context, acct AccountCredentials, studentNumber string, ref DocumentRef) (*DownloadedDocument, error)
}
```

- **What `FetchSnapshot` ingests (all 7 Wilma entities):**
  1. `Schedule Lessons` (current week + next week; detects same-day cancellations/time shifts against previously stored lessons).
  2. `School Messages` (inbox + archive window, full thread replies, and embedded `Event Invitations` with sign-up slots & deadlines).
  3. `Bulletins` (active, pinned, and recent archived notices + attachment metadata).
  4. `Exams` (upcoming exam calendar + past exams + exam grades, verbal grades, `seen` status).
  5. `Course Assessments` (*Suoritukset* gradebook hierarchy: subject → syllabus/course rows, credits, dates, grades).
  6. `Homework` (*Läksyt* items by date & subject).
  7. `Lesson Notes` (*Tuntimerkinnät* attendance, lateness, equipment notes, positive feedback + teacher comment).
  8. `Document Artifact` references (bulletin PDFs + *Tulosteet* printout listings; binaries downloaded lazily only for unseen/changed refs via `DownloadDocument`).
- **Session Pooling:** One authenticated `http.Client` + cookie jar per `Wilma Account`, shared across all `Students` under that account, refreshed transparently on HTTP 302-to-login or 401.

#### 2.2 `internal/store` — `Store` Seam
Hides SQL dialect details, schema migrations, idempotent upserts, config hot-reload notifications, and analytical projections behind a clean Go interface:

```go
type Store interface {
    // Lifecycle & live config
    Migrate(ctx context.Context) error
    SeedBootstrap(ctx context.Context, cfg BootstrapConfig, overwrite bool) error
    LoadConfig(ctx context.Context) (*RuntimeConfig, error)
    SaveRuntimeConfig(ctx context.Context, cfg RuntimeConfig) error
    WatchConfig(ctx context.Context) (<-chan struct{}, func(), error)

    // Account, student, target & schedule management
    ListAccounts(ctx context.Context) ([]WilmaAccount, error)
    UpsertAccount(ctx context.Context, acct WilmaAccount) error
    UpsertStudents(ctx context.Context, accountID string, students []Student) error
    ListStudents(ctx context.Context) ([]Student, error)
    UpdateStudentMetadata(ctx context.Context, studentID string, meta StudentMetadata) error
    ListDeliveryTargets(ctx context.Context) ([]DeliveryTarget, error)
    UpsertDeliveryTarget(ctx context.Context, target DeliveryTarget) error

    // School entity ingestion & queries
    UpsertSnapshot(ctx context.Context, studentID string, snap *wilma.StudentSnapshot) (*DiffSummary, error)
    GetSchedule(ctx context.Context, studentID string, from, to time.Time) ([]ScheduleLesson, error)
    GetDayPlan(ctx context.Context, studentID string, date time.Time, now time.Time) (*DayPlan, error)
    ListUpcomingExams(ctx context.Context, studentID string, from time.Time, days int) ([]Exam, error)
    ListRecentGrades(ctx context.Context, studentID string, since time.Time) ([]Exam, []CourseAssessment, error)
    ListLessonNotes(ctx context.Context, studentID string, from, to time.Time) ([]LessonNote, error)

    // Orthogonal processing state
    ListPendingScreen(ctx context.Context, limit int) ([]TriageCandidate, error)
    SaveScreenResult(ctx context.Context, res ScreenResult) error
    ListPendingAnalyze(ctx context.Context, limit int) ([]AnalyzeCandidate, error)
    SaveAnalysisResult(ctx context.Context, res AnalysisResult) error
    ListPendingUrgentAlerts(ctx context.Context) ([]UrgentAlertItem, error)
    MarkUrgentAlertSent(ctx context.Context, kind string, id string, sentAt time.Time) error
    BuildDigestWindow(ctx context.Context, studentID string, since time.Time, nextSchoolDay time.Time) (*DigestPayload, error)
    MarkDigestSent(ctx context.Context, run DigestRun) error
    AcknowledgeItem(ctx context.Context, itemKind, itemID, actor string, at time.Time) error

    // Monthly reports & documents
    BuildMonthlyInput(ctx context.Context, studentID string, year int, month time.Month) (*MonthlyInput, error)
    SaveMonthlyReport(ctx context.Context, report MonthlyReport) error
    ListMonthlyReports(ctx context.Context, studentID string, limit int) ([]MonthlyReport, error)
    HasDocumentArtifact(ctx context.Context, studentID, sourceType, sourceID, sha256 string) (bool, error)
    RecordDocumentArtifact(ctx context.Context, doc DocumentArtifact) error

    // Operational stats & optional domain gauges
    GetDomainGaugeSnapshot(ctx context.Context) ([]StudentGaugeSnapshot, error)
    GetServiceStatus(ctx context.Context) (*ServiceStatus, error)
    Close() error
}
```

- **PostgreSQL Adapter (`internal/store/postgres`) — Primary:**
  - Uses `pgx/v5/pgxpool`, embedded SQL migrations (`go:embed`), partial indexes on pending processing flags, and a `pg_notify('wilma_config_changed', ...)` trigger on config tables so `WatchConfig` wakes up instantly—even when a row is edited via `psql`.
  - Creates curated read-only Grafana views and supports a dedicated `wilma_ro` PostgreSQL role granted `SELECT` exclusively on non-secret tables/views.
- **SQLite Adapter (`internal/store/sqlite`) — Supported Interface Target:**
  - Same `Store` contract; `WatchConfig` fires via in-process broadcast on `Save*` calls plus optional low-frequency version-column poll.

#### 2.3 `internal/intelligence` — `LLMClient` & Three-Tier Pipeline
Routes all three tiers through a single OpenAI-compatible HTTP client pointed at LiteLLM (`base_url` + `api_key_env`):

| Tier | Config Key | Purpose | Inputs | Structured Output |
| --- | --- | --- | --- | --- |
| **Tier 1: Decision** | `llm.decision_model` | Fast screening of free-text `School Messages` & `Bulletins` | Sender, subject, snippet, invitation metadata, student grade level | `important`, `urgency` (`CRITICAL\|HIGH\|NORMAL\|LOW`), `category`, `needs_reply`, `needs_action`, `confidence`, `escalate_to_flash` |
| **Tier 2: Flash** | `llm.flash_model` | Translation to `target_language`, action extraction, reply drafting, `Lesson Note` sentiment, `Daily Digest` prose | Full Finnish message/bulletin + replies + invitation slots, or batch of lesson notes/homework | `translated_title`, `translated_body`, `summary`, `action_items[]`, `deadline`, `suggested_finnish_reply`, `lesson_note_sentiment`, `digest_highlights` |
| **Tier 3: Thinking** | `llm.thinking_model` | Deep longitudinal per-`Student` `Monthly Report` | Full month of grades, exams, normalized trends vs. prior months, lesson notes breakdown, attendance, homework volume, key teacher messages | `markdown_report`, `overall_trajectory`, `subject_insights[]`, `strengths[]`, `watch_outs[]`, `guardian_recommendations[]` |

- **Escalation Rule (Tier 1 → Tier 2):** A `School Message` or `Bulletin` escalates to Tier 2 when `important || needs_reply || needs_action || urgency IN ('CRITICAL','HIGH') || confidence < 0.80 || has_invitation || translate_all == true` (default `translate_all = true` so guardians always receive readable translations of every message in `target_language`, while Tier 1 keeps urgency/routing fast and consistent!).
- **Strict Structured JSON Output:** Uses OpenAI-compatible `response_format: { type: "json_schema", strict: true }` with schema validation and bounded retries.
- **Preserving School Context:** Prompts instruct Tier 2 & Tier 3 to output in `target_language` while keeping key Finnish domain terms (subject names, exam names, official Finnish grades like `8½`, teacher/room codes) in parentheses where helpful.

#### 2.4 `internal/notifier` — `Notifier` Seam & Multi-Target Router
Decouples notification rendering and delivery from channel specifics:

```go
type Notifier interface {
    Kind() string // "telegram" | "slack"
    SendUrgentAlert(ctx context.Context, target DeliveryTarget, alert UrgentAlertMessage) (ExternalMessageRef, error)
    SendDailyDigest(ctx context.Context, target DeliveryTarget, digest DailyDigestMessage) (ExternalMessageRef, error)
    SendMonthlyReport(ctx context.Context, target DeliveryTarget, report MonthlyReportMessage) (ExternalMessageRef, error)
    StartInteractive(ctx context.Context, handler CommandHandler) error
}
```

- **Telegram Adapter (`internal/notifier/telegram`):**
  - Safe HTML formatting and deterministic chunking under 4096 characters (splitting cleanly at student/section boundaries).
  - Read-only slash commands (`/today`, `/tomorrow`, `/exams`, `/grades`, `/notes`, `/report [student]`), strictly gated by `authorized_user_ids` in `Delivery Target` config.
  - Inline `[✅ Ack / Done]` button on `Actionable Items` (messages needing reply/action, event invitations, unexplained absences): verifies `callback.From.ID` is authorized, records `Acknowledgment` in `Store`, and edits the message badge to show which parent acknowledged it and when—never touching Wilma.
- **Slack Adapter (`internal/notifier/slack`):**
  - Block Kit rendering with safe section splitting, interactive `[Ack / Done]` button action payloads, and read-only slash command support (`/wilma today`, `/wilma tomorrow`, etc.) using the same `CommandHandler` seam.
- **Routing & Quiet Hours:**
  - Each `Delivery Target` specifies: `kind` (`telegram` | `slack`), `destination_id` (chat/channel ID), `token_env`, `student_ids` (empty = all students), `receive_daily_digest`, `receive_urgent_alerts`, `receive_monthly_reports`, `quiet_hours_start`/`end` (suppresses non-`CRITICAL` interrupts overnight and folds them into the morning/next window; `CRITICAL` such as same-day schedule cancellation or unexplained absence during school hours can optionally bypass quiet hours).

#### 2.5 `internal/documents` — `DocumentSink` Seam ([ADR-0005](./docs/adr/0005-paperless-agnostic-document-drop-folder.md))
Exports `Document Artifacts` (bulletin PDFs & Wilma *Tulosteet* printouts) cleanly without knowing about any downstream DMS:

```go
type DocumentSink interface {
    Write(ctx context.Context, meta DocumentMeta, data []byte) (string, error)
}
```

- **Filesystem Adapter:**
  - Renders target path from configurable `documents.path_template`, default:
    `{student_slug}/{date}_{kind}_{title_slug}.pdf` (flat alternative: `{date}_{student_slug}_{kind}_{title_slug}.pdf`).
  - Sanitizes all path components (prevents path traversal, normalizes Finnish `ä`/`ö`/`å` safely).
  - Writes to `.wilmahub-<uuid>.tmp` in the target directory, calls `fsync`, and atomically `os.Rename`s to the final `.pdf` path so watchers like Paperless-ngx's `consume` directory never read a half-written file.
  - Deduplicated in `Store` by `(student_id, source_type, source_id, sha256)`.
- **No-op Adapter:** Used automatically when `documents.dir` is empty.

#### 2.6 `internal/telemetry` — Configurable OpenTelemetry Exporter Seam
Built on the OpenTelemetry Go SDK (`go.opentelemetry.io/otel`) with runtime-selected exporter:

| `telemetry.exporter` | Behavior |
| --- | --- |
| `otlp` *(default)* | Pushes metrics (and optional traces) over OTLP gRPC (`:4317`) or HTTP (`:4318`) to an OpenTelemetry Collector |
| `prometheus` | Exposes OpenMetrics / Prometheus scrape endpoint on `GET /metrics` |
| `statsd` | Pushes counters/histograms/gauges to a StatsD UDP/TCP daemon |
| `none` | No-op meter provider |

- **Operational Metrics (always on when exporter != `none`):**
  - `wilmahub_sync_runs_total{account,status}`
  - `wilmahub_sync_duration_seconds{account}`
  - `wilmahub_llm_requests_total{tier,model,status}`
  - `wilmahub_llm_tokens_total{tier,model,direction}` (`prompt` | `completion`)
  - `wilmahub_llm_duration_seconds{tier,model}`
  - `wilmahub_notifications_total{channel,kind,status}`
  - `wilmahub_documents_exported_total{student,kind,status}`
  - `wilmahub_config_reloads_total{source}`
- **Optional School-State Gauges (`telemetry.export_domain_gauges = true`, live-configurable):**
  - `wilmahub_student_unread_messages{student}`
  - `wilmahub_student_unacked_actionable_items{student}`
  - `wilmahub_student_upcoming_exams_7d{student}`
  - `wilmahub_student_unexplained_absences_30d{student}`
  - `wilmahub_student_latest_grade_numeric{student,subject}`
  - *Note:* These gauges are designed for lightweight Prometheus/OTLP alerting and live status tiles; **PostgreSQL remains the authoritative Grafana datasource** for historical score trends, monthly reports, and drill-downs.

---

## 3. Deterministic Finnish Grade Normalization (`internal/grades`)

Wilma returns grades in diverse Finnish formats across primary and lower-secondary schools. The pure function `grades.Normalize(raw string) NormalizedScore` guarantees deterministic, testable conversion:

| Raw Wilma Input Examples | `grade_numeric` (4.0–10.0) | `score_pct` (0–100) | `grade_kind` |
| --- | :---: | :---: | --- |
| `4`, `5`, `6`, `7`, `8`, `9`, `10` | `4.0` … `10.0` | `NULL` | `numeric` |
| `8+`, `9+` | `8.25`, `9.25` | `NULL` | `numeric` |
| `8½`, `8 1/2`, `8.5`, `8,5` | `8.5` | `NULL` | `numeric` |
| `8-`, `9-`, `10-` | `7.75`, `8.75`, `9.75` | `NULL` | `numeric` |
| `21,5/24`, `18/20`, `45 / 50` | `NULL` | `89.58`, `90.0`, `90.0` | `points` |
| `85%`, `92,5 %` | `NULL` | `85.0`, `92.5` | `percent` |
| `S`, `Hyv`, `Hyl`, `O`, `K` | `NULL` | `NULL` | `pass_fail` |
| Empty / verbal-only text | `NULL` | `NULL` | `verbal` |

- `grade_numeric` is clamped/validated to `[4.0, 10.0]`.
- Both raw `grade_raw` and translated `verbal_grade_translated` are always stored alongside `grade_numeric` and `score_pct`.

---

## 4. Scheduling & Live Configuration Reload

### 4.1 Static Boot Environment Variables (Restart Required)
Only connection, listener, and secret references live in environment variables:

```env
HTTP_LISTEN_ADDR=:8080
STORAGE_DRIVER=postgres              # postgres | sqlite
DATABASE_URL=postgres://...          # or SQLite file path
BOOTSTRAP_CONFIG_FILE=/config/bootstrap.yaml   # optional first-boot seed
BOOTSTRAP_OVERWRITE=false            # default: never clobber live DB edits
TELEMETRY_EXPORTER=otlp              # otlp | prometheus | statsd | none
OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector.observability.svc.cluster.local:4317
STATSD_ADDR=                         # used when TELEMETRY_EXPORTER=statsd
LOG_LEVEL=info                       # debug | info | warn | error
```

Secrets (e.g., `WILMA_PASSWORD_MAIN`, `WILMA_TOTP_MAIN`, `LITELLM_API_KEY`, `TELEGRAM_BOT_TOKEN`, `SLACK_BOT_TOKEN`) are injected as environment variables (via Kubernetes `ExternalSecret` or `.env`) and referenced **by name** inside the DB config (`password_env: "WILMA_PASSWORD_MAIN"`).

### 4.2 Dynamic Runtime Configuration (Persisted in `Store`, Live-Reloaded)
Stored in `runtime_config`, `wilma_accounts`, `students`, `delivery_targets`, and `schedule_rules`:

- **Localization:** `target_language` (e.g., `en`, `ru`, `uk`, `sv`, `et`, `fi`), `timezone` (default `Europe/Helsinki`), `preserve_finnish_terms` (`true`).
- **LLM Routing:** `litellm_base_url`, `litellm_api_key_env`, `decision_model`, `flash_model`, `thinking_model`, `translate_all_messages` (`true`), per-tier timeouts & max tokens.
- **Schedules (all timezone-aware & hot-reloaded into the scheduler):**
  - `sync_crons`: list of standard 5-field cron rules (e.g., `["*/30 6-21 * * *", "0 2 * * *"]`).
  - `daily_digest_crons`: list of standard 5-field cron rules (e.g., `["30 18 * * 0-4"]` or `["30 18 * * *"]`).
  - `monthly_report_rule`: supports standard 5-field cron **or** calendar-aware expressions:
    - `day-1 09:00` (1st of month)
    - `first-monday 09:00` (1st Monday of month)
    - `last-friday 18:00` (last Friday of month)
    - Standard 5-field cron (e.g. `0 9 1 * *`)
- **Urgent Alert Policy:** toggles for `alert_on_unexplained_absence`, `alert_on_same_day_schedule_change`, `alert_on_high_urgency_message`, `alert_on_new_grade`.
- **Documents:** `documents_dir`, `documents_path_template`, `export_bulletin_pdfs`, `export_printouts`.
- **Telemetry:** `export_domain_gauges` (`true` | `false`).
- **Per-Student Metadata Overrides (JSONB):** `nickname`, `school_label`, `school_address`, `commute_tag`, `grade_scale_hint` — returned by `SchoolService` so Home Assistant & transit widgets have rich metadata without hardcoding anything in `wilma-hub`.

### 4.3 Live Reload Mechanism
1. On startup, `orchestrator` seeds `BOOTSTRAP_CONFIG_FILE` (if provided) using `ON CONFLICT DO NOTHING`, loads `RuntimeConfig`, and starts `store.WatchConfig(ctx)`.
2. Any update via `ConfigService` RPC—or direct SQL `UPDATE` in PostgreSQL—triggers `NOTIFY wilma_config_changed`.
3. `orchestrator` debounces notifications (250ms), reloads `RuntimeConfig` atomically, swaps the `LLMClient` settings, re-registers cron/monthly jobs, updates `Notifier` routing/quiet-hours, and increments `wilmahub_config_reloads_total` with **zero downtime and zero pod restart**.

---

## 5. PostgreSQL Schema & Grafana Read-Only Views

All tables live in PostgreSQL (and map cleanly to SQLite types in the `Store` interface).

### 5.1 Configuration Tables
- `runtime_config` (`id INT PRIMARY KEY CHECK (id = 1)`, `version BIGINT`, `config_json JSONB`, `updated_at TIMESTAMPTZ`)
- `wilma_accounts` (`id TEXT PRIMARY KEY`, `label TEXT`, `base_url TEXT`, `username TEXT`, `password_env TEXT`, `totp_secret_env TEXT`, `enabled BOOLEAN`, `created_at`, `updated_at`)
- `students` (`id TEXT PRIMARY KEY`, `account_id TEXT REFERENCES wilma_accounts`, `student_number TEXT`, `full_name TEXT`, `class_name TEXT`, `role TEXT`, `metadata_json JSONB`, `active BOOLEAN`, `last_seen_at`, UNIQUE `(account_id, student_number)`)
- `delivery_targets` (`id TEXT PRIMARY KEY`, `kind TEXT`, `name TEXT`, `destination_id TEXT`, `token_env TEXT`, `authorized_user_ids JSONB`, `student_ids JSONB`, `receive_daily_digest BOOLEAN`, `receive_urgent_alerts BOOLEAN`, `receive_monthly_reports BOOLEAN`, `quiet_hours_start TEXT`, `quiet_hours_end TEXT`, `enabled BOOLEAN`, `updated_at`)

*(PostgreSQL attaches an `AFTER INSERT OR UPDATE OR DELETE` trigger on these four tables calling `pg_notify('wilma_config_changed', TG_TABLE_NAME)`.)*

### 5.2 School Entity & Processing Tables
- `schedule_lessons` (`student_id`, `lesson_date DATE`, `start_time TIME`, `end_time TIME`, `subject`, `subject_code`, `teacher`, `teacher_code`, `room`, `group_id`, `cancelled BOOLEAN`, `first_seen_at`, `updated_at`, PRIMARY KEY `(student_id, lesson_date, start_time, group_id)`)
- `school_messages` (`id UUID PRIMARY KEY`, `student_id`, `wilma_id BIGINT`, `folder`, `subject`, `sender_name`, `sent_at`, `unread_in_wilma BOOLEAN`, `body_raw`, `replies_json JSONB`, `invitation_json JSONB`, `content_hash TEXT`, `screened_at`, `screen_result_json JSONB`, `analyzed_at`, `translated_subject`, `translated_body`, `summary`, `urgency`, `category`, `needs_reply BOOLEAN`, `needs_action BOOLEAN`, `deadline DATE`, `suggested_reply_fi`, `action_items_json JSONB`, `urgent_alert_sent_at`, `digest_sent_at`, `acked_at`, `acked_by`, UNIQUE `(student_id, wilma_id)`)
- `bulletins` (`id UUID PRIMARY KEY`, `student_id`, `wilma_id BIGINT`, `title`, `subtitle`, `author`, `published_at`, `pinned BOOLEAN`, `archived BOOLEAN`, `body_raw`, `resources_json JSONB`, `content_hash TEXT`, `screened_at`, `screen_result_json JSONB`, `analyzed_at`, `translated_title`, `translated_body`, `summary`, `urgency`, `needs_action BOOLEAN`, `deadline DATE`, `action_items_json JSONB`, `urgent_alert_sent_at`, `digest_sent_at`, `acked_at`, `acked_by`, UNIQUE `(student_id, wilma_id)`)
- `exams` (`id UUID PRIMARY KEY`, `student_id`, `wilma_id BIGINT`, `exam_date DATE`, `exam_time TIME`, `name`, `subject`, `subject_code`, `topic_raw`, `topic_translated`, `teacher`, `grade_raw`, `grade_numeric NUMERIC(4,2)`, `score_pct NUMERIC(5,2)`, `grade_kind TEXT`, `verbal_grade_raw`, `verbal_grade_translated`, `seen_in_wilma_date DATE`, `graded_at`, `analyzed_at`, `digest_sent_at`, `urgent_alert_sent_at`, UNIQUE `(student_id, wilma_id, exam_date, name)`)
- `course_assessments` (`id UUID PRIMARY KEY`, `student_id`, `subject_name`, `course_name`, `course_code`, `credits`, `completed_date DATE`, `grade_raw`, `grade_numeric NUMERIC(4,2)`, `score_pct NUMERIC(5,2)`, `grade_kind TEXT`, `first_seen_at`, `updated_at`, UNIQUE `(student_id, subject_name, course_name, COALESCE(course_code, ''))`)
- `homework_items` (`id UUID PRIMARY KEY`, `student_id`, `homework_date DATE`, `subject`, `subject_code`, `teacher`, `homework_raw`, `homework_translated`, `analyzed_at`, `digest_sent_at`, UNIQUE `(student_id, homework_date, subject, homework_raw)`)
- `lesson_notes` (`id UUID PRIMARY KEY`, `student_id`, `note_date DATE`, `start_time TIME`, `end_time TIME`, `subject`, `type_label`, `type_class`, `teacher`, `note_raw`, `note_translated`, `sentiment TEXT` [`positive|neutral|concern|absence`], `is_unexplained_absence BOOLEAN`, `analyzed_at`, `urgent_alert_sent_at`, `digest_sent_at`, `acked_at`, `acked_by`, UNIQUE `(student_id, note_date, COALESCE(start_time, '00:00'), subject, type_label, COALESCE(note_raw, ''))`)
- `document_artifacts` (`id UUID PRIMARY KEY`, `student_id`, `source_type TEXT` [`bulletin_attachment|printout`], `source_id TEXT`, `title`, `file_name`, `content_type`, `sha256 TEXT`, `exported_path TEXT`, `exported_at TIMESTAMPTZ`, UNIQUE `(student_id, source_type, source_id, sha256)`)
- `monthly_reports` (`id UUID PRIMARY KEY`, `student_id`, `report_year INT`, `report_month INT`, `model_used TEXT`, `target_language TEXT`, `markdown_body TEXT`, `structured_json JSONB`, `delivered_at TIMESTAMPTZ`, `created_at TIMESTAMPTZ`, UNIQUE `(student_id, report_year, report_month)`)
- `digest_runs` (`id UUID PRIMARY KEY`, `target_id TEXT`, `digest_date DATE`, `item_count INT`, `external_ref TEXT`, `sent_at TIMESTAMPTZ`)

### 5.3 Curated Read-Only Grafana Views (`wilma_ro` Role)
PostgreSQL migrations create views tailored for Grafana panels (zero custom Grafana plugin required):

1. **`v_monthly_grades`**: Per-student, per-month, per-subject `AVG(grade_numeric)`, `MIN`, `MAX`, `AVG(score_pct)`, `COUNT(*)` across `exams` and `course_assessments`.
2. **`v_monthly_lesson_notes`**: Per-student, per-month counts grouped by `sentiment` (`positive`, `neutral`, `concern`, `absence`) and raw `type_label`.
3. **`v_exam_timeline`**: Chronological exam list with `exam_date`, `subject`, `grade_raw`, `grade_numeric`, `score_pct`, `verbal_grade_translated`, and upcoming indicator.
4. **`v_monthly_reports`**: Per-student monthly report Markdown + extracted trajectory/strengths/watch-outs for Grafana Text/Table panels.
5. **`v_daily_schedule`**: Flattened `Day Plan` projection (`student_id`, `lesson_date`, `first_lesson_start`, `last_lesson_end`, `lesson_count`, `subjects_summary`).

---

## 6. Protobuf / ConnectRPC & HTTP API Contract (`:8080`)

Defined in `proto/wilma/v1/*.proto` and generated with `buf` + `connectrpc.com/connect`. Every RPC is automatically callable via **gRPC**, **Connect Binary (Protobuf)**, and **Connect JSON (`POST /wilma.v1.<Service>/<Method>`)**.

### 6.1 `wilma.v1.AdminService` (Replaces CLI)
- `TriggerSync(TriggerSyncRequest{account_id?, student_id?, lookback_days?}) → TriggerSyncResponse`
- `TriggerDigest(TriggerDigestRequest{date?, student_id?, target_id?, dry_run?}) → TriggerDigestResponse`
- `TriggerMonthlyReport(TriggerMonthlyReportRequest{year, month, student_id?, dry_run?}) → TriggerMonthlyReportResponse`
- `Reanalyze(ReanalyzeRequest{kind, since, force_rescreen?, force_reanalyze?}) → ReanalyzeResponse`
- `AcknowledgeItem(AcknowledgeItemRequest{item_kind, item_id, actor}) → AcknowledgeItemResponse`
- `GetStatus(GetStatusRequest) → GetStatusResponse` (last sync per account, pending counts, config version, next scheduled runs)

### 6.2 `wilma.v1.ConfigService` (Zero-Restart Live Config)
- `GetConfig(GetConfigRequest) → GetConfigResponse` (returns sanitized config — env var *names*, never resolved secret values)
- `UpdateRuntimeConfig(UpdateRuntimeConfigRequest) → UpdateRuntimeConfigResponse`
- `UpsertAccount(UpsertAccountRequest) → UpsertAccountResponse`
- `UpdateStudentMetadata(UpdateStudentMetadataRequest) → UpdateStudentMetadataResponse`
- `UpsertDeliveryTarget(UpsertDeliveryTargetRequest) → UpsertDeliveryTargetResponse`
- `ReloadConfig(ReloadConfigRequest) → ReloadConfigResponse`

### 6.3 `wilma.v1.SchoolService` (Home Assistant, Transit Widgets, Dashboards)
- `ListStudents(ListStudentsRequest) → ListStudentsResponse` (includes `nickname`, `class_name`, `school_label`, `school_address`, `commute_tag`)
- `GetDayPlan(GetDayPlanRequest{student_id?, date?}) → GetDayPlanResponse`
  - Returns per student: `date`, `is_school_day`, `first_lesson_start`, `last_lesson_end`, `next_lesson`, `lesson_count`, `lessons[]`, `unacked_urgent_count`, `homework_count`, `exams_today[]`
  - **Built directly for:** Home Assistant morning wake-up/TTS automations **and** the upcoming HSL commute widget calculating exact departure times before `first_lesson_start`!
- `GetSchedule(GetScheduleRequest{student_id?, from_date, to_date}) → GetScheduleResponse`
- `GetSummary(GetSummaryRequest{student_id?, date?}) → GetSummaryResponse` (translated daily overview, unread/unacked counts, homework, exams)
- `ListUpcomingExams(ListUpcomingExamsRequest{student_id?, days?}) → ListUpcomingExamsResponse`
- `ListGrades(ListGradesRequest{student_id?, since_date?}) → ListGradesResponse`
- `ListLessonNotes(ListLessonNotesRequest{student_id?, from_date, to_date}) → ListLessonNotesResponse`
- `ListMonthlyReports(ListMonthlyReportsRequest{student_id?, limit?}) → ListMonthlyReportsResponse`

### 6.4 Plain HTTP Endpoints (Same `:8080` Mux)
- `GET /healthz` — liveness probe (`200 OK`)
- `GET /readyz` — readiness probe verifying `Store` connectivity and loaded `RuntimeConfig`
- `GET /metrics` — OpenMetrics/Prometheus scrape endpoint (registered only when `TELEMETRY_EXPORTER=prometheus`)
- `GET /api/v1/students/{student_id}/schedule.ics` — RFC 5545 iCalendar feed of `Schedule Lessons` + upcoming `Exams` (directly subscribable by Home Assistant Local/Remote Calendar, Apple Calendar, Google Calendar)
- `GET /api/v1/students/{student_id}/day-plan?date=YYYY-MM-DD` — lightweight HTTP `GET` JSON projection of `GetDayPlan` for zero-boilerplate Home Assistant `rest:` sensors

---

## 7. Repository Structure

```text
wilma-hub/
├── SPEC.md
├── GLOSSARY.md
├── README.md
├── docs/
│   └── adr/
│       ├── 0001-strictly-read-only-wilma-access.md
│       ├── 0002-connectrpc-service-without-cli.md
│       ├── 0003-database-backed-live-config-with-env-secret-refs.md
│       ├── 0004-litellm-only-three-tier-llm-routing.md
│       └── 0005-paperless-agnostic-document-drop-folder.md
├── proto/
│   └── wilma/v1/
│       ├── admin.proto
│       ├── config.proto
│       └── school.proto
├── gen/                         # Generated Protobuf & ConnectRPC Go stubs (buf)
├── cmd/
│   └── wilma-hub/
│       └── main.go              # Single service entrypoint (no CLI subcommands)
├── internal/
│   ├── config/                  # Static boot env + secret env resolver + bootstrap YAML loader
│   ├── grades/                  # Pure deterministic Finnish grade normalizer (4-10, points, %)
│   ├── scheduler/               # Timezone-aware cron + calendar-aware monthly rule evaluator
│   ├── wilma/                   # WilmaSource seam + native Go HTTP/TOTP client & parsers
│   ├── store/
│   │   ├── store.go             # Store interface & domain models
│   │   ├── postgres/            # Primary pgxpool adapter + embedded migrations + Grafana views + LISTEN/NOTIFY
│   │   └── sqlite/              # Drop-in SQLite adapter (optional single-node deployments)
│   ├── intelligence/            # LiteLLM 3-tier client + prompts + strict JSON schemas
│   ├── notifier/
│   │   ├── notifier.go          # Notifier seam + multi-target router + quiet hours
│   │   ├── telegram/            # Telegram HTML digest, slash commands, Ack callbacks
│   │   └── slack/               # Slack Block Kit digest, slash commands, Ack interactions
│   ├── documents/               # DocumentSink seam + atomic FS drop-folder writer + noop
│   ├── telemetry/               # OTel SDK setup (otlp | prometheus | statsd | none) + domain gauges
│   ├── orchestrator/            # Sync, triage, urgent alert, daily digest, monthly report, live reload
│   └── api/                     # ConnectRPC handlers + /healthz, /readyz, /metrics, .ics, day-plan GET
├── deploy/
│   ├── bootstrap.example.yaml   # Sanitized example config (zero PII)
│   └── grafana/                 # Example Grafana dashboard JSON using wilma_ro SQL views
├── Dockerfile                   # Multi-stage static Go build -> distroless non-root
├── buf.yaml
├── buf.gen.yaml
├── go.mod
└── go.sum
```

---

## 8. Error Handling, Resilience & Verification Strategy

### Resilience
- **Partial-Student Isolation:** A failure fetching one `Wilma Account` or one Wilma subsection (e.g., *Tulosteet* unavailable) logs structured errors, records telemetry, and continues persisting all other data without aborting the sync run.
- **Change Detection Before Re-Triage:** `School Messages` and `Bulletins` hash normalized content (`content_hash`); unchanged items never re-trigger Stage 1/2 LLM calls. New thread replies change `content_hash` and re-queue Stage 2 cleanly.
- **Same-Day Schedule Diffing:** When a `Schedule Lesson` on `today` changes start time or is cancelled compared to the prior snapshot, `UpsertSnapshot` returns a `ScheduleChangeEvent` eligible for an immediate `Urgent Alert`.
- **Graceful Shutdown:** Handles `SIGINT`/`SIGTERM` by draining active HTTP/ConnectRPC requests, stopping the scheduler, flushing OTLP telemetry batches, and closing `Store` connections.

### Testing Strategy (Testing Through Module Seams)
1. **Pure Domain Unit Tests:**
   - `internal/grades`: exhaustive table-driven tests (`8+`, `9½`, `10-`, `21,5/24`, `85%`, `S`, verbal, malformed).
   - `internal/scheduler`: timezone DST transitions (`Europe/Helsinki`), `first-monday`, `last-friday`, `day-1`, and 5-field cron edge cases.
   - `internal/wilma`: anonymized HTML/JSON golden fixtures for Helsinki-style Wilma schedule, messages, invitations, exams, gradebook, lesson notes, and printouts.
   - `internal/documents`: path traversal sanitization, Finnish character slugging, atomic rename, SHA-256 deduplication.
2. **End-to-End Seam Integration Tests:**
   - Wire real `orchestrator` + real `api` (ConnectRPC + `.ics` + `day-plan` HTTP) + ephemeral Postgres (and SQLite) against deterministic fake `WilmaSource`, fake `LLMClient`, and fake `Notifier`.
   - Verify: first sync → Stage 1 screen → Stage 2 translate/extract → `Urgent Alert` on unexplained absence → `Daily Digest` delivery & idempotency (second trigger sends nothing duplicate) → `AcknowledgeItem` updates local state → `Monthly Report` generation & persistence → `UpdateRuntimeConfig` live reload changes model/schedule without restart → `DocumentSink` writes PDF once and skips duplicates.

---

## 9. Deployment Reference (Kubernetes / Homelab)

- **Container:** Multi-arch (`amd64` / `arm64`) distroless image published to `ghcr.io/sergeybataev/wilma-hub`, non-root UID `65532`, read-only root filesystem (writable mount only at `DOCUMENTS_DIR` if document export is enabled).
- **Secrets:** Vaultwarden → ExternalSecrets Operator injects `DATABASE_URL`, `WILMA_PASSWORD_*`, `WILMA_TOTP_*`, `LITELLM_API_KEY`, `TELEGRAM_BOT_TOKEN` (or `SLACK_BOT_TOKEN`).
- **Database:** CloudNativePG database `wilma_hub` with read-write app role and dedicated `wilma_ro` role for Grafana PostgreSQL datasource.
- **Observability:** `TELEMETRY_EXPORTER=otlp` pointed at in-cluster OpenTelemetry Collector (`:4317`).
- **Document Export:** Optional shared PVC mounted at `/data/documents` (watched by Paperless-ngx consume rules via `{student_slug}/{date}_{kind}_{title_slug}.pdf`).
- **Downstream Consumers:**
  - **Grafana:** Connects directly to PostgreSQL (`wilma_ro`) using `v_monthly_grades`, `v_monthly_lesson_notes`, `v_exam_timeline`, and `v_monthly_reports`.
  - **Home Assistant:** Subscribes to `/api/v1/students/{id}/schedule.ics` and polls `/api/v1/students/{id}/day-plan` for wake-up automations and wall-tablet sensors.
  - **Transit Commute Widget (e.g., HSL):** Queries `SchoolService.GetDayPlan` to compute exact live transit departures for each student's real school start/end times.
