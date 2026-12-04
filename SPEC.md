# Engineering Specification: `wilma-hub`

**Runtime:** Go 1.24+ | ConnectRPC (Protobuf + HTTP/JSON) | PostgreSQL 16+ (primary `Store` adapter, SQLite-swappable interface) | `pressly/goose/v3` migrations | OpenAI-compatible 3-tier LLM routing (LiteLLM recommended) | OpenTelemetry Go SDK (`OTLP` / `Prometheus` / `StatsD` / `None`) | Telegram & Slack Bot APIs

**Domain Language:** Canonical terms in this specification follow [GLOSSARY.md](./GLOSSARY.md). Architectural trade-offs are recorded in [docs/adr/](./docs/adr/).

---

## 1. Core Objectives & Invariants

Build a self-hosted, open-source, zero-PII Go service (`wilma-hub`) that continuously ingests school data from Finland's Wilma platform across one or more **Wilma Accounts** and **Students**, persists normalized structured history through a swappable `Store` seam, translates and triages Finnish school content into one or more target languages via an **OpenAI-compatible** three-tier LLM pipeline, delivers scheduled **Daily Digests**, **Urgent Alerts**, and **Monthly Reports** to configurable **Delivery Targets** (Telegram / Slack), exports **Document Artifacts** atomically to a local drop-folder, and exposes a Protobuf / HTTP+JSON / iCal API for **Home Assistant**, public-transit commute widgets, and **Grafana** analytics.

### Mandatory Invariants

1. **Read-First Wilma Access with Opt-In Mark-as-Read ([ADR-0001](./docs/adr/0001-read-first-wilma-access-with-opt-in-mark-read.md)):**
   - Background sync exclusively consumes `WilmaReader`—making unsolicited mutations in Wilma structurally impossible.
   - `wilma-hub` never sends replies, submits absence explanations, or signs up for `Event Invitations` on a guardian's behalf.
   - A separate narrow `WilmaWriter` interface exposes only `MarkMessageRead`, invoked strictly when an authorized guardian explicitly records an `Acknowledgment` **and** `mark_read_on_ack` is enabled for that `Wilma Account` (default `false`).
2. **Service-Only Control & Consumer Surface ([ADR-0002](./docs/adr/0002-connectrpc-service-without-cli.md)):**
   - No operational CLI subcommands. All manual syncs, historical backfills, configuration updates, and downstream consumer queries run over a single `:8080` ConnectRPC (Protobuf + HTTP/JSON) + HTTP server.
3. **Database-Backed Live Configuration Without Restarts ([ADR-0003](./docs/adr/0003-database-backed-live-config-with-env-secret-refs.md)):**
   - Runtime configuration (LLM models & prompts, target languages, cron/calendar schedules, quiet hours, `Delivery Targets`, per-`Student` metadata overrides, document path template, telemetry domain-gauge toggle) lives in `Store` and hot-reloads in memory via `WatchConfig(ctx)` without restarting the process.
   - Raw credentials are **never** stored in plaintext in the database; config rows reference environment-variable names (e.g., `password_env`, `api_key_env`, `bot_token_env`).
4. **OpenAI-Compatible Three-Tier LLM Routing ([ADR-0004](./docs/adr/0004-openai-compatible-three-tier-llm-routing.md)):**
   - All LLM calls (`decision`, `flash` / optional `translation`, and `thinking`) route through a single OpenAI-compatible HTTP seam with per-tier model names configured in the database (LiteLLM recommended; also compatible with OpenRouter, vLLM, Ollama). Zero cloud-vendor AI SDKs in this repository.
5. **Multi-Language First:**
   - Households can configure one or multiple target languages (e.g., `["en", "it"]` or `["ru"]`). Each `Delivery Target` receives notifications in its own language, and API queries accept an optional `language` parameter.
   - Translation is always context-aware LLM translation (never generic machine translation) backed by a database `translation_cache` for recurring Finnish subjects/classes and lesson-note labels.
6. **Orthogonal, Idempotent Processing State:**
   - Every free-text and structured item tracks independent processing timestamps (`screened_at`, `analyzed_at`, `urgent_alert_sent_at`, `digest_sent_at`, `acked_at`, `exported_at`) so any phase can be retried, backfilled, or reanalyzed via RPC without duplicate alerts.
7. **Zero PII or Hardcoded Deployment Details:**
   - Because `sergeybataev/wilma-hub` is a public repository, no personal names, municipal tenant URLs, school addresses, chat IDs, or credentials may appear anywhere in source, fixtures, or example configs.
8. **Deterministic Grade Normalization:**
   - Raw Finnish grades and verbal assessments are always stored verbatim alongside deterministic `Normalized Score` columns (`grade_numeric` on `4.0–10.0`, `score_pct` on `0.0–100.0`). Verbal-only or pass/fail evaluations keep numeric fields `NULL` so trend averages remain unskewed.

---

## 2. Deep-Module Architecture & Seams

The codebase is organized into **six deep modules** coordinated by a central `orchestrator` and exposed via a thin `api` transport layer. Each seam exists only where concrete adapters genuinely vary.

```text
                ┌───────────────────────────────────────────────────────┐
                │            ConnectRPC + HTTP Server (:8080)           │
                │  • AdminService   (Sync/Backfill, Digest, Report)     │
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
     ┌────────────────────────────┘  │  │  │  │     └──────────────────────┐
     ▼                               ▼  │  ▼  ▼                            ▼
┌───────────────────┐     ┌────────────┐│┌────────────────┐     ┌──────────────────┐
│ WilmaReader /     │     │   Store    │││   LLMClient    │     │   DocumentSink   │
│ WilmaWriter       │     ├────────────┤│├────────────────┤     ├──────────────────┤
├───────────────────┤     │ • Postgres │││ • OpenAI-compat│     │ • Local FS       │
│ • Native Go       │     │   (primary)│││   (LiteLLM /   │     │   atomic writer  │
│   HTTP/TOTP       │     │ • SQLite   │││   OpenRouter / │     │ • Noop (off)     │
│ • Session reuse   │     │   (drop-in)│││   Ollama)      │     └──────────────────┘
│ • Fake (tests)    │     │ • Memory   │││ • Fake (tests) │
└───────────────────┘     └────────────┘│└────────────────┘
                                        │
                 ┌──────────────────────┴────────────────────┐
                 ▼                                           ▼
        ┌──────────────────┐                       ┌──────────────────┐
        │    Notifier      │                       │    Telemetry     │
        ├──────────────────┤                       ├──────────────────┤
        │ • Telegram       │                       │ • OTel OTLP      │
        │ • Slack          │                       │ • Prometheus     │
        │ • Multi-target   │                       │ • StatsD         │
        │   & multi-lang   │                       │ • None           │
        └──────────────────┘                       └──────────────────┘
```

### Module Interfaces (Seams)

#### 2.1 `internal/wilma` — `WilmaReader` & Optional `WilmaWriter` Seams
Segregates read ingestion from the single narrow write capability for compile-time safety:

```go
type SyncProfile string

const (
    SyncProfileIncremental SyncProfile = "incremental" // lightweight recurring poll
    SyncProfileBackfill    SyncProfile = "backfill"    // multi-year history + archive + full gradebook
    SyncProfileCustom      SyncProfile = "custom"      // caller-selected entities & date range
)

type EntityKind string

const (
    EntitySchedule    EntityKind = "schedule"
    EntityMessages    EntityKind = "messages"
    EntityBulletins   EntityKind = "bulletins"
    EntityExams       EntityKind = "exams"
    EntityGradebook   EntityKind = "gradebook"
    EntityHomework    EntityKind = "homework"
    EntityLessonNotes EntityKind = "lesson_notes"
    EntityPrintouts   EntityKind = "printouts"
)

type FetchRequest struct {
    Profile  SyncProfile
    Entities []EntityKind // used when Profile == custom; overrides defaults
    From     *time.Time   // e.g., 2022-08-01 for multi-year historical exam/score backfill
    To       *time.Time
}

type WilmaReader interface {
    DiscoverStudents(ctx context.Context, acct AccountCredentials) ([]StudentInfo, error)
    Fetch(ctx context.Context, acct AccountCredentials, studentNumber string, req FetchRequest) (*FetchResult, error)
    DownloadDocument(ctx context.Context, acct AccountCredentials, studentNumber string, ref DocumentRef) (*DownloadedDocument, error)
}

type WilmaWriter interface {
    MarkMessageRead(ctx context.Context, acct AccountCredentials, studentNumber string, messageID int64) error
}
```

- **Targeted & Historical Fetching:**
  - `incremental` (default recurring poll): 2-week `Schedule Lessons`, inbox `School Messages` (full threads + `Event Invitations`), active `Bulletins`, upcoming `Exams` + current-school-year exam grades, `Homework`, recent 14-day `Lesson Notes`, and `Printouts` listing.
  - `backfill`: multi-year past `Exams` & scores (`Kokeet > Menneet` with `from`/`to`), complete `Course Assessments` (*Suoritukset* gradebook), full school-year/ranged `Lesson Notes`, inbox + archive `School Messages`, and archived `Bulletins`.
  - `custom`: allows callers (via `AdminService.TriggerSync`) to fetch **only** specific entities—for example, `entities: ["exams", "gradebook"]` with `from: "2022-08-01"` to backfill historical scores without touching schedules or messages.
- **Session Persistence & Mobile-App Friendliness:**
  - Because every fresh Wilma login invalidates a parent's other active Wilma sessions (browser/phone), the native Go client reuses one authenticated session cookie per `Wilma Account` across polls and across all `Students` under that account, persisting session state (encrypted or in-memory/ephemeral session cache) and re-authenticating only when Wilma expires the session (`302` to login / `401`).
  - Supports RFC 6238 TOTP 2FA when `totp_secret_env` is configured.
- **Single Implementation, Two Interfaces:** One concrete `*wilma.Client` implements both `WilmaReader` and `WilmaWriter` over the shared session pool; the background sync worker receives only `WilmaReader`.

#### 2.2 `internal/store` — `Store` Seam (Migrations Outside Interface)
Schema migrations are operational infrastructure—**not** part of the `Store` interface—managed via **`pressly/goose/v3`** with embedded dialect SQL directories (`migrations/postgres/*.sql`, `migrations/sqlite/*.sql`), run at startup when `AUTO_MIGRATE=true` (default) or independently in an init container. Integration tests seed real databases declaratively using **`go-testfixtures/testfixtures/v3`**.

```go
type Store interface {
    // Live configuration
    SeedBootstrap(ctx context.Context, cfg BootstrapConfig, overwrite bool) error
    LoadConfig(ctx context.Context) (*RuntimeConfig, error)
    SaveRuntimeConfig(ctx context.Context, cfg RuntimeConfig) error
    WatchConfig(ctx context.Context) (<-chan struct{}, func(), error)

    // Accounts, students & delivery targets
    ListAccounts(ctx context.Context) ([]WilmaAccount, error)
    UpsertAccount(ctx context.Context, acct WilmaAccount) error
    UpsertStudents(ctx context.Context, accountID string, students []Student) error
    ListStudents(ctx context.Context) ([]Student, error)
    UpdateStudentMetadata(ctx context.Context, studentID string, meta StudentMetadata) error
    ListDeliveryTargets(ctx context.Context) ([]DeliveryTarget, error)
    UpsertDeliveryTarget(ctx context.Context, target DeliveryTarget) error

    // School entities & consumer queries
    UpsertFetchResult(ctx context.Context, studentID string, res *wilma.FetchResult) (*DiffSummary, error)
    GetSchedule(ctx context.Context, studentID string, from, to time.Time) ([]ScheduleLesson, error)
    GetDayPlan(ctx context.Context, studentID string, date time.Time, now time.Time, language string) (*DayPlan, error)
    ListUpcomingExams(ctx context.Context, studentID string, from time.Time, days int, language string) ([]ExamView, error)
    ListRecentGrades(ctx context.Context, studentID string, since time.Time, language string) ([]ExamView, []CourseAssessment, error)
    ListLessonNotes(ctx context.Context, studentID string, from, to time.Time, language string) ([]LessonNoteView, error)

    // Orthogonal triage, multi-language translations & delivery state
    ListPendingScreen(ctx context.Context, limit int) ([]TriageCandidate, error)
    SaveScreenResult(ctx context.Context, res ScreenResult) error
    ListPendingAnalyze(ctx context.Context, languages []string, limit int) ([]AnalyzeCandidate, error)
    SaveAnalysisResult(ctx context.Context, res AnalysisResult) error
    GetCachedTranslations(ctx context.Context, keys []TranslationCacheKey) (map[TranslationCacheKey]string, error)
    UpsertCachedTranslations(ctx context.Context, entries []TranslationCacheEntry) error
    ListPendingUrgentAlerts(ctx context.Context) ([]UrgentAlertItem, error)
    MarkUrgentAlertSent(ctx context.Context, kind, id string, sentAt time.Time) error
    BuildDigestWindow(ctx context.Context, studentID string, since time.Time, nextSchoolDay time.Time, language string) (*DigestPayload, error)
    MarkDigestSent(ctx context.Context, run DigestRun) error
    AcknowledgeItem(ctx context.Context, itemKind, itemID, actor string, at time.Time) (*AcknowledgedItemInfo, error)

    // Monthly reports & document artifacts
    BuildMonthlyInput(ctx context.Context, studentID string, year int, month time.Month, language string) (*MonthlyInput, error)
    SaveMonthlyReport(ctx context.Context, report MonthlyReport) error
    ListMonthlyReports(ctx context.Context, studentID string, language string, limit int) ([]MonthlyReport, error)
    HasDocumentArtifact(ctx context.Context, studentID, sourceType, sourceID, sha256 string) (bool, error)
    RecordDocumentArtifact(ctx context.Context, doc DocumentArtifact) error

    // Status & optional domain gauges
    GetDomainGaugeSnapshot(ctx context.Context) ([]StudentGaugeSnapshot, error)
    GetServiceStatus(ctx context.Context) (*ServiceStatus, error)
    Close() error
}
```

- **PostgreSQL Adapter (`internal/store/postgres`) — Primary:** `pgx/v5/pgxpool`, partial indexes on pending flags, `pg_notify('wilma_config_changed', ...)` trigger on config tables for instant `WatchConfig` reloads (even on direct SQL edits), and curated `wilma_ro` Grafana views.
- **SQLite Adapter (`internal/store/sqlite`) — Swappable Interface Target:** Same `Store` contract; `WatchConfig` broadcasts in-process on writes plus optional version-number poll.

#### 2.3 `internal/intelligence` — OpenAI-Compatible Three-Tier Pipeline & Context-Aware Translation
Routes all LLM tiers through a single OpenAI-compatible HTTP client (`llm.base_url` + `llm.api_key_env`; LiteLLM recommended):

| Tier | Config Key | Purpose | Structured Output |
| --- | --- | --- | --- |
| **Tier 1: Decision** | `llm.decision_model` | Fast screening of Finnish `School Messages` & `Bulletins` (runs **once** on Finnish source regardless of target language count) | `important`, `urgency` (`CRITICAL\|HIGH\|NORMAL\|LOW`), `category`, `needs_reply`, `needs_action`, `confidence`, `escalate` |
| **Tier 2: Flash / Translation** | `llm.flash_model` *(optional override: `llm.translation_model`)* | Context-aware Finnish → N target languages translation, deadline/action extraction, `Event Invitation` slot summary, copy-pasteable Finnish reply draft, `Lesson Note` sentiment, `Daily Digest` highlights | Per-language `translations[lang]{title, body, summary, action_items[]}`, `deadline`, `suggested_finnish_reply`, `lesson_note_sentiment` |
| **Tier 3: Thinking** | `llm.thinking_model` | Deep longitudinal per-`Student`, per-language `Monthly Report` | `markdown_report`, `overall_trajectory`, `subject_insights[]`, `strengths[]`, `watch_outs[]`, `guardian_recommendations[]` |

- **Why LLM Translation Instead of Generic MT:** Finnish school communications rely heavily on educational idioms and abbreviations (`ympäristöoppi`, `käsityö`, `tuntimerkintä`, `koealue`, `tukiopetus`, `arviointikeskustelu`, `vvt`, course/teacher codes).
  - **Configurable Prompt & School Glossary:** `llm.prompts.translation` and `llm.preserve_finnish_terms: true` live in `Store` and reload live so households can tune style and preserve key Finnish subject/grade terms in parentheses.
  - **Two-Layer Translation Design:**
    1. **Free-text items** (`School Messages`, `Bulletins`, `Exam` topics/verbal grades, `Homework`, `Lesson Note` comments) are translated by `translation_model` (defaulting to `flash_model`) into **all configured `languages` in a single structured JSON call** (sending the Finnish source once rather than N times) and stored in `item_translations`.
    2. **Recurring structured labels** (subject/class names like `Ympäristöoppi`, `Kuvataide`, `Liikunta`, and lesson-note type labels like `Myöhästyminen`, `Luvaton poissaolo`) are translated **once** by the LLM and cached in `translation_cache` keyed by `(source_text, language, context)`—giving zero repeated token spend, 100% consistent translations across Telegram, Slack, Grafana, Home Assistant, and `.ics`, and manual DB overrides when desired.

#### 2.4 `internal/notifier` — `Notifier` Seam & Multi-Target / Multi-Language Router
```go
type Notifier interface {
    Kind() string // "telegram" | "slack"
    SendUrgentAlert(ctx context.Context, target DeliveryTarget, alert UrgentAlertMessage) (ExternalMessageRef, error)
    SendDailyDigest(ctx context.Context, target DeliveryTarget, digest DailyDigestMessage) (ExternalMessageRef, error)
    SendMonthlyReport(ctx context.Context, target DeliveryTarget, report MonthlyReportMessage) (ExternalMessageRef, error)
    StartInteractive(ctx context.Context, handler CommandHandler) error
}
```

- **Per-Target Language & Student Routing:** Each `Delivery Target` configures `language` (e.g., `"en"` for one guardian, `"it"` for another, or `"ru"` for a household group), `student_ids` (empty = all), `receive_daily_digest`, `receive_urgent_alerts`, `receive_monthly_reports`, `authorized_user_ids`, and `quiet_hours_start`/`end`.
- **Telegram & Slack Adapters:**
  - Safe message chunking (Telegram `<4096` HTML chars; Slack Block Kit section limits).
  - Authorized read-only commands (`/today`, `/tomorrow`, `/exams`, `/grades`, `/notes`, `/report [student]`) rendered in that target's configured `language`.
  - Inline `[✅ Ack / Done]` button on `Actionable Items`: records local `Acknowledgment` in `Store`, updates the message badge, and—only if `mark_read_on_ack=true` on the item's `Wilma Account`—calls `WilmaWriter.MarkMessageRead`.

#### 2.5 `internal/documents` — `DocumentSink` Seam ([ADR-0005](./docs/adr/0005-paperless-agnostic-document-drop-folder.md))
```go
type DocumentSink interface {
    Write(ctx context.Context, meta DocumentMeta, data []byte) (string, error)
}
```
- **Filesystem Adapter:** Renders `{student_slug}/{date}_{kind}_{title_slug}.pdf` (configurable via `documents.path_template`), sanitizes paths/Finnish characters, writes to `.wilmahub-<uuid>.tmp` + `fsync` + atomic `os.Rename`, and deduplicates in `Store` by `(student_id, source_type, source_id, sha256)`. Clean no-op when `documents.dir` is empty.

#### 2.6 `internal/telemetry` — Configurable OpenTelemetry Exporter Seam
Built on the OpenTelemetry Go SDK (`go.opentelemetry.io/otel`):
- `TELEMETRY_EXPORTER`: `otlp` *(default: gRPC `:4317` / HTTP `:4318`)* | `prometheus` *(OpenMetrics `/metrics`)* | `statsd` | `none`.
- **Operational metrics** (always on when exporter != `none`): `wilmahub_sync_runs_total`, `wilmahub_sync_duration_seconds`, `wilmahub_llm_requests_total`, `wilmahub_llm_tokens_total`, `wilmahub_llm_duration_seconds`, `wilmahub_notifications_total`, `wilmahub_documents_exported_total`, `wilmahub_config_reloads_total`.
- **Optional live school-state gauges** (`telemetry.export_domain_gauges` live-configurable in `Store`): `wilmahub_student_unread_messages`, `wilmahub_student_unacked_actionable_items`, `wilmahub_student_upcoming_exams_7d`, `wilmahub_student_unexplained_absences_30d`, `wilmahub_student_latest_grade_numeric`.

---

## 3. Deterministic Finnish Grade Normalization (`internal/grades`)

Pure function `grades.Normalize(raw string) NormalizedScore`:

| Raw Wilma Input Examples | `grade_numeric` (4.0–10.0) | `score_pct` (0–100) | `grade_kind` |
| --- | :---: | :---: | --- |
| `4` … `10` | `4.0` … `10.0` | `NULL` | `numeric` |
| `8+`, `9+` | `8.25`, `9.25` | `NULL` | `numeric` |
| `8½`, `8 1/2`, `8.5`, `8,5` | `8.5` | `NULL` | `numeric` |
| `8-`, `9-`, `10-` | `7.75`, `8.75`, `9.75` | `NULL` | `numeric` |
| `21,5/24`, `18/20` | `NULL` | `89.58`, `90.0` | `points` |
| `85%`, `92,5 %` | `NULL` | `85.0`, `92.5` | `percent` |
| `S`, `Hyv`, `Hyl`, `O`, `K` | `NULL` | `NULL` | `pass_fail` |
| Empty / verbal-only text | `NULL` | `NULL` | `verbal` |

---

## 4. Scheduling & Live Configuration Reload

### 4.1 Static Boot Environment Variables (Restart Required)
```env
HTTP_LISTEN_ADDR=:8080
STORAGE_DRIVER=postgres              # postgres | sqlite
DATABASE_URL=postgres://...          # or SQLite file path
AUTO_MIGRATE=true                    # run pressly/goose migrations on boot
BOOTSTRAP_CONFIG_FILE=/config/bootstrap.yaml   # optional first-boot seed
BOOTSTRAP_OVERWRITE=false            # default: never clobber live DB edits
TELEMETRY_EXPORTER=otlp              # otlp | prometheus | statsd | none
OTEL_EXPORTER_OTLP_ENDPOINT=http://otel-collector.observability.svc.cluster.local:4317
STATSD_ADDR=                         # used when TELEMETRY_EXPORTER=statsd
LOG_LEVEL=info
```

Secrets (`WILMA_PASSWORD_*`, `WILMA_TOTP_*`, `LLM_API_KEY`, `TELEGRAM_BOT_TOKEN`, `SLACK_BOT_TOKEN`) are injected via env vars and referenced **by env-var name** in DB config.

### 4.2 Dynamic Runtime Configuration (In `Store`, Live-Reloaded)
- **Localization:** `languages` (ordered list, e.g. `["en", "it"]`; first is default), `timezone` (default `Europe/Helsinki`), `preserve_finnish_terms` (`true`).
- **LLM Routing & Prompts:** `llm.base_url`, `llm.api_key_env`, `llm.decision_model`, `llm.flash_model`, `llm.translation_model` (optional override, defaults to `flash_model`), `llm.thinking_model`, `llm.translate_all_messages` (`true`), `llm.prompts.translation`, `llm.prompts.monthly_report`, per-tier timeouts & token limits.
- **Schedules (timezone-aware & hot-reloaded):**
  - `sync_crons`: e.g., `["*/30 6-21 * * *", "0 2 * * *"]`
  - `daily_digest_crons`: e.g., `["30 18 * * 0-4"]` or `["30 18 * * *"]`
  - `monthly_report_rule`: standard 5-field cron **or** calendar-aware rules (`day-1 09:00`, `first-monday 09:00`, `last-friday 18:00`)
- **Account Behavior:** per-account `mark_read_on_ack` (`false` default).
- **Urgent Alert Policy:** `alert_on_unexplained_absence`, `alert_on_same_day_schedule_change`, `alert_on_high_urgency_message`, `alert_on_new_grade`.
- **Documents & Telemetry:** `documents_dir`, `documents_path_template`, `export_bulletin_pdfs`, `export_printouts`, `export_domain_gauges`.
- **Per-Student Metadata Overrides (JSONB):** `nickname`, `school_label`, `school_address`, `commute_tag`, `grade_scale_hint`.

### 4.3 Live Reload Mechanism
Any update via `ConfigService` RPC—or direct SQL `UPDATE` in PostgreSQL—fires `NOTIFY wilma_config_changed` (or in-process broadcast on SQLite). `orchestrator` debounces (250ms) and atomically reloads LLM settings, prompts, languages, schedules, and notifier routing without dropping traffic or restarting pods.

---

## 5. Storage Schema & Why Grafana Queries SQL

### 5.1 Why Grafana Connects to SQL (`Store`) Instead of Prometheus
- **Prometheus / OTLP / Thanos** are optimized for continuous live time-series (`now()`). They are ill-suited for **backdated discrete school events** (e.g., multi-year exam backfills, or a teacher grading an exam two weeks after its date), **rich text/Markdown** (translated verbal assessments, monthly reports, teacher notes), and exact monthly `GROUP BY subject, month` aggregations.
- **SQL (`Store` — PostgreSQL primary, or SQLite via Grafana SQLite datasource)** handles backdated history, multi-year trends, and text panels natively.
- **Prometheus / OTLP / StatsD** complements SQL for **operational monitoring and live alerting gauges**.

### 5.2 Core Tables (Managed by `pressly/goose/v3`)
- **Configuration:**
  - `runtime_config` (`id INT PRIMARY KEY CHECK (id = 1)`, `version BIGINT`, `config_json JSONB`, `updated_at`)
  - `wilma_accounts` (`id`, `label`, `base_url`, `username`, `password_env`, `totp_secret_env`, `mark_read_on_ack BOOLEAN`, `enabled BOOLEAN`, `updated_at`)
  - `students` (`id`, `account_id`, `student_number`, `full_name`, `class_name`, `role`, `metadata_json JSONB`, `active BOOLEAN`, `last_seen_at`, UNIQUE `(account_id, student_number)`)
  - `delivery_targets` (`id`, `kind`, `name`, `destination_id`, `token_env`, `language TEXT`, `authorized_user_ids JSONB`, `student_ids JSONB`, `receive_daily_digest`, `receive_urgent_alerts`, `receive_monthly_reports`, `quiet_hours_start`, `quiet_hours_end`, `enabled`, `updated_at`)
- **School Entities:**
  - `schedule_lessons` (`student_id`, `lesson_date`, `start_time`, `end_time`, `subject`, `subject_code`, `teacher`, `teacher_code`, `room`, `group_id`, `cancelled`, `first_seen_at`, `updated_at`)
  - `schedule_overrides` (`id`, `student_id`, `override_date`, `source_kind` [`message|bulletin|manual`], `source_id`, `override_start_time`, `override_end_time`, `no_school`, `location_override`, `reason`, `confidence`, `active`, `created_at`, `updated_at`, UNIQUE `(student_id, override_date, source_kind, source_id)`) — message- or bulletin-derived timetable exceptions (later start, earlier end, field trip location, no-school day) layered automatically onto `DayPlan` & `v_daily_schedule` without mutating raw timetable rows.
  - `school_messages` (`id`, `student_id`, `wilma_id`, `folder`, `subject`, `sender_name`, `sent_at`, `unread_in_wilma`, `body_raw`, `replies_json`, `invitation_json`, `content_hash`, `screened_at`, `screen_result_json`, `urgency`, `category`, `needs_reply`, `needs_action`, `deadline`, `suggested_reply_fi`, `urgent_alert_sent_at`, `digest_sent_at`, `acked_at`, `acked_by`, `marked_read_in_wilma_at`)
  - `bulletins` (`id`, `student_id`, `wilma_id`, `title`, `subtitle`, `author`, `published_at`, `pinned`, `archived`, `body_raw`, `resources_json`, `content_hash`, `screened_at`, `screen_result_json`, `urgency`, `needs_action`, `deadline`, `urgent_alert_sent_at`, `digest_sent_at`, `acked_at`, `acked_by`)
  - `exams` (`id`, `student_id`, `wilma_id`, `exam_date`, `exam_time`, `name`, `subject`, `subject_code`, `topic_raw`, `teacher`, `grade_raw`, `grade_numeric NUMERIC(4,2)`, `score_pct NUMERIC(5,2)`, `grade_kind`, `verbal_grade_raw`, `seen_in_wilma_date`, `graded_at`, `digest_sent_at`, `urgent_alert_sent_at`)
  - `course_assessments` (`id`, `student_id`, `subject_name`, `course_name`, `course_code`, `credits`, `completed_date`, `grade_raw`, `grade_numeric NUMERIC(4,2)`, `score_pct NUMERIC(5,2)`, `grade_kind`, `first_seen_at`, `updated_at`)
  - `homework_items` (`id`, `student_id`, `homework_date`, `subject`, `subject_code`, `teacher`, `homework_raw`, `digest_sent_at`)
  - `lesson_notes` (`id`, `student_id`, `note_date`, `start_time`, `end_time`, `subject`, `type_label`, `type_class`, `teacher`, `note_raw`, `sentiment`, `is_unexplained_absence`, `urgent_alert_sent_at`, `digest_sent_at`, `acked_at`, `acked_by`)
- **Multi-Language Translations, Reports & Artifacts:**
  - `item_translations` (`item_kind`, `item_id`, `language`, `content_hash`, `translated_title`, `translated_body`, `summary`, `action_items_json`, `model_used`, `analyzed_at`, PRIMARY KEY `(item_kind, item_id, language)`)
  - `translation_cache` (`source_text`, `language`, `context` [`subject|lesson_note_type|general`], `translated_text`, `model_used`, `updated_at`, PRIMARY KEY `(source_text, language, context)`)
  - `document_artifacts` (`id`, `student_id`, `source_type`, `source_id`, `title`, `file_name`, `content_type`, `sha256`, `exported_path`, `exported_at`, UNIQUE `(student_id, source_type, source_id, sha256)`)
  - `monthly_reports` (`id`, `student_id`, `report_year`, `report_month`, `language`, `model_used`, `markdown_body`, `structured_json`, `delivered_at`, `created_at`, UNIQUE `(student_id, report_year, report_month, language)`)
  - `digest_runs` (`id`, `target_id`, `digest_date`, `language`, `item_count`, `external_ref`, `sent_at`)

### 5.3 Curated Read-Only Grafana Views (`wilma_ro` Role on PostgreSQL)
1. **`v_monthly_grades`**: Per-student, per-month, per-subject `AVG(grade_numeric)`, `MIN`, `MAX`, `AVG(score_pct)`, `COUNT(*)` across `exams` and `course_assessments`.
2. **`v_monthly_lesson_notes`**: Per-student, per-month counts grouped by `sentiment` and `type_label` (with cached translations joined by language).
3. **`v_exam_timeline`**: Chronological exam list with `exam_date`, `subject`, `grade_raw`, `grade_numeric`, `score_pct`, and translated verbal feedback.
4. **`v_monthly_reports`**: Per-student, per-language monthly Markdown & structured trajectory insights.
5. **`v_daily_schedule`**: Flattened `Day Plan` projection (`student_id`, `lesson_date`, `first_lesson_start`, `last_lesson_end`, `lesson_count`).

---

## 6. Protobuf / ConnectRPC & HTTP API Contract (`:8080`)

Defined in **`proto/wilma/v1/*.proto`** and generated into **`gen/wilma/v1/`** via **Buf v2** + **`connectrpc.com/connect`**. Every RPC works over gRPC, Connect Binary (Protobuf), and Connect JSON (`POST /wilma.v1.<Service>/<Method>`).

### 6.1 `wilma.v1.AdminService`
- `TriggerSync(TriggerSyncRequest{account_id?, student_id?, profile?, entities[], from_date?, to_date?}) → TriggerSyncResponse`
- `TriggerDigest(TriggerDigestRequest{date?, student_id?, target_id?, dry_run?}) → TriggerDigestResponse`
- `TriggerMonthlyReport(TriggerMonthlyReportRequest{year, month, student_id?, language?, dry_run?}) → TriggerMonthlyReportResponse`
- `Reanalyze(ReanalyzeRequest{kind, since, languages[], force_rescreen?, force_reanalyze?}) → ReanalyzeResponse`
- `AcknowledgeItem(AcknowledgeItemRequest{item_kind, item_id, actor}) → AcknowledgeItemResponse`
- `GetStatus(GetStatusRequest) → GetStatusResponse`

### 6.2 `wilma.v1.ConfigService` (Zero-Restart Live Config)
- `GetConfig(GetConfigRequest) → GetConfigResponse` (env-var names only; never resolved secrets)
- `UpdateRuntimeConfig(UpdateRuntimeConfigRequest) → UpdateRuntimeConfigResponse`
- `UpsertAccount(UpsertAccountRequest) → UpsertAccountResponse`
- `UpdateStudentMetadata(UpdateStudentMetadataRequest) → UpdateStudentMetadataResponse`
- `UpsertDeliveryTarget(UpsertDeliveryTargetRequest) → UpsertDeliveryTargetResponse`
- `ReloadConfig(ReloadConfigRequest) → ReloadConfigResponse`

### 6.3 `wilma.v1.SchoolService` (Home Assistant, Transit Widgets, Dashboards)
All read RPCs accept optional `language` (defaulting to `runtime_config.languages[0]`):
- `ListStudents(ListStudentsRequest) → ListStudentsResponse`
- `GetDayPlan(GetDayPlanRequest{student_id?, date?, language?}) → GetDayPlanResponse` (`is_school_day`, `first_lesson_start`, `last_lesson_end`, `next_lesson`, `lesson_count`, translated `lessons[]`, `unacked_urgent_count`, `homework_count`, `exams_today[]`, plus student `school_label`/`school_address`/`commute_tag`)
- `GetSchedule(GetScheduleRequest{student_id?, from_date, to_date, language?}) → GetScheduleResponse`
- `GetSummary(GetSummaryRequest{student_id?, date?, language?}) → GetSummaryResponse`
- `ListUpcomingExams(ListUpcomingExamsRequest{student_id?, days?, language?}) → ListUpcomingExamsResponse`
- `ListGrades(ListGradesRequest{student_id?, since_date?, language?}) → ListGradesResponse`
- `ListLessonNotes(ListLessonNotesRequest{student_id?, from_date, to_date, language?}) → ListLessonNotesResponse`
- `ListMonthlyReports(ListMonthlyReportsRequest{student_id?, language?, limit?}) → ListMonthlyReportsResponse`

### 6.4 Plain HTTP Endpoints (Same `:8080` Mux)
- `GET /healthz` — liveness probe (`200 OK`)
- `GET /readyz` — readiness probe verifying `Store` connectivity and loaded `RuntimeConfig`
- `GET /metrics` — OpenMetrics/Prometheus scrape endpoint (registered only when `TELEMETRY_EXPORTER=prometheus`)
- `GET /api/v1/students/{student_id}/schedule.ics?lang=en` — RFC 5545 iCalendar feed of translated `Schedule Lessons` + upcoming `Exams`
- `GET /api/v1/students/{student_id}/day-plan?date=YYYY-MM-DD&lang=en` — lightweight HTTP `GET` JSON projection for Home Assistant `rest:` sensors

---

## 7. Repository Structure

```text
wilma-hub/
├── SPEC.md
├── GLOSSARY.md
├── README.md
├── docs/
│   └── adr/
│       ├── 0001-read-first-wilma-access-with-opt-in-mark-read.md
│       ├── 0002-connectrpc-service-without-cli.md
│       ├── 0003-database-backed-live-config-with-env-secret-refs.md
│       ├── 0004-openai-compatible-three-tier-llm-routing.md
│       └── 0005-paperless-agnostic-document-drop-folder.md
├── proto/
│   └── wilma/v1/
│       ├── admin.proto
│       ├── config.proto
│       └── school.proto
├── gen/
│   └── wilma/v1/                # Generated Protobuf & ConnectRPC Go stubs (buf v2)
├── migrations/
│   ├── postgres/                # pressly/goose SQL migrations + Grafana views
│   └── sqlite/                  # pressly/goose SQLite migrations
├── cmd/
│   └── wilma-hub/
│       └── main.go              # Single service entrypoint (no CLI subcommands)
├── internal/
│   ├── config/                  # Static boot env + secret env resolver + bootstrap YAML loader
│   ├── grades/                  # Pure deterministic Finnish grade normalizer
│   ├── scheduler/               # Timezone-aware cron + calendar-aware monthly rules
│   ├── wilma/                   # WilmaReader / WilmaWriter + native Go HTTP/TOTP client & parsers
│   ├── store/
│   │   ├── store.go             # Store interface & domain models (no Migrate method)
│   │   ├── postgres/            # Primary pgxpool adapter + LISTEN/NOTIFY
│   │   └── sqlite/              # Drop-in SQLite adapter
│   ├── intelligence/            # OpenAI-compatible 3-tier client + prompts + multi-lang schemas
│   ├── notifier/
│   │   ├── notifier.go          # Notifier seam + multi-target / multi-language router
│   │   ├── telegram/            # Telegram HTML digest, slash commands, Ack callbacks
│   │   └── slack/               # Slack Block Kit digest, slash commands, Ack interactions
│   ├── documents/               # DocumentSink seam + atomic FS drop-folder writer + noop
│   ├── telemetry/               # OTel SDK setup (otlp | prometheus | statsd | none) + gauges
│   ├── orchestrator/            # Sync/backfill, triage, urgent alerts, digests, reports, live reload
│   └── api/                     # ConnectRPC handlers + /healthz, /readyz, /metrics, .ics, day-plan GET
├── testdata/
│   ├── wilma/                   # Anonymized Wilma HTML/JSON parser golden fixtures
│   └── fixtures/                # go-testfixtures YAML datasets for Postgres & SQLite tests
├── deploy/
│   ├── bootstrap.example.yaml   # Sanitized example config (zero PII)
│   └── grafana/                 # Example Grafana dashboard JSON using SQL views
├── Dockerfile                   # Multi-stage static Go build -> distroless non-root
├── buf.yaml
├── buf.gen.yaml
├── go.mod
└── go.sum
```

---

## 8. Error Handling, Resilience & Verification Strategy

### Resilience
- **Partial-Student & Partial-Entity Isolation:** A failure fetching one `Wilma Account` or one entity subsection (e.g., *Tulosteet* temporarily unavailable) logs structured errors, emits telemetry, and still commits all successfully fetched entities.
- **Content Hashing Before Re-Triage:** `School Messages` and `Bulletins` hash normalized Finnish content (`content_hash`); unchanged items never re-trigger Stage 1/2 LLM calls. New thread replies change `content_hash` and re-queue Stage 2 cleanly.
- **Same-Day Schedule Diffing:** When a `Schedule Lesson` on `today` shifts time or is marked cancelled compared to the prior snapshot, `UpsertFetchResult` emits a `ScheduleChangeEvent` eligible for an immediate `Urgent Alert`.
- **Graceful Shutdown:** Handles `SIGINT`/`SIGTERM` by draining HTTP/ConnectRPC requests, stopping the scheduler, flushing OTLP telemetry batches, and closing `Store` connections.

### Testing Strategy (Testing Through Module Seams)
1. **Pure Domain Unit Tests:**
   - `internal/grades`: exhaustive table-driven tests (`8+`, `9½`, `10-`, `21,5/24`, `85%`, `S`, verbal, malformed).
   - `internal/scheduler`: timezone DST transitions (`Europe/Helsinki`), `first-monday`, `last-friday`, `day-1`, and 5-field cron edge cases.
   - `internal/wilma`: anonymized golden fixtures for schedules, messages, invitations, upcoming/past exams, gradebook, lesson notes, and printouts.
   - `internal/documents`: path sanitization, Finnish character slugging, atomic rename, SHA-256 deduplication.
2. **Real-Database Integration Tests (`pressly/goose/v3` + `go-testfixtures/testfixtures/v3`):**
   - Run `goose` migrations + YAML fixtures against ephemeral PostgreSQL (and SQLite) to verify `Store` queries, `WatchConfig` (`LISTEN/NOTIFY`), Grafana SQL views, and multi-language `item_translations` / `translation_cache` joins.
3. **End-to-End Seam Integration Tests:**
   - Wire real `orchestrator` + real `api` (ConnectRPC + `.ics` + `day-plan` HTTP) + real `Store` against deterministic fake `WilmaReader`/`WilmaWriter`, fake `LLMClient`, and fake `Notifier`.
   - Verify: incremental sync + selective historical score backfill (`entities: ["exams", "gradebook"]`) → Stage 1 screen → Stage 2 multi-language (`["en", "it"]`) translation + `translation_cache` hit on second run → `Urgent Alert` on unexplained absence → per-language `Daily Digest` delivery & idempotency → `AcknowledgeItem` (both with `mark_read_on_ack=false` and `true`) → `Monthly Report` persistence → live `UpdateRuntimeConfig` reload without restart → deduplicated `DocumentSink` export.

---

## 9. Deployment Reference (Kubernetes / Homelab)

- **Container:** Multi-arch (`amd64` / `arm64`) distroless image (`ghcr.io/sergeybataev/wilma-hub`), non-root UID `65532`, read-only rootfs (writable mount only at `DOCUMENTS_DIR` if document export is enabled).
- **Secrets:** Vaultwarden → ExternalSecrets injects `DATABASE_URL`, `WILMA_PASSWORD_*`, `WILMA_TOTP_*`, `LLM_API_KEY`, `TELEGRAM_BOT_TOKEN` / `SLACK_BOT_TOKEN`.
- **Database:** CloudNativePG database `wilma_hub` with read-write app role and dedicated `wilma_ro` role for Grafana PostgreSQL datasource (`goose` runs automatically or via init container).
- **LLM Gateway:** LiteLLM (or any OpenAI-compatible gateway) exposing configured `decision`, `flash`/`translation`, and `thinking` models.
- **Observability:** `TELEMETRY_EXPORTER=otlp` pointed at in-cluster OpenTelemetry Collector (`:4317`).
- **Document Export:** Optional shared PVC mounted at `/data/documents` watched by Paperless-ngx consume rules.
- **Downstream Consumers:**
  - **Grafana:** Queries PostgreSQL (`wilma_ro`) directly via `v_monthly_grades`, `v_monthly_lesson_notes`, `v_exam_timeline`, and `v_monthly_reports`.
  - **Home Assistant:** Subscribes to `/api/v1/students/{id}/schedule.ics` and polls `/api/v1/students/{id}/day-plan`.
  - **Transit Commute Widget:** Queries `SchoolService.GetDayPlan` for exact live departure windows before `first_lesson_start`.
