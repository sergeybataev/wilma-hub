# wilma-hub

Self-hosted school intelligence and data hub for Finland's Wilma platform.

## What It Does

- **Multi-account, read-first Wilma ingestion** — supports lightweight incremental polling plus targeted historical backfills (e.g., multi-year exam/gradebook scores) across schedules, messages, thread replies, event invitations (*Tapahtumakutsut*), bulletins (*Tiedotteet*), exams & grades (*Kokeet*), gradebook (*Suoritukset*), homework (*Läksyt*), lesson notes (*Tuntimerkinnät*), and PDF attachments/printouts (*Tulosteet*). Optional opt-in mark-as-read on explicit guardian acknowledgment; never sends unsolicited replies or form submissions.
- **OpenAI-compatible three-tier LLM intelligence** — configurable `decision`, `flash`/`translation`, and `thinking` models (LiteLLM recommended; compatible with OpenRouter, vLLM, Ollama) for fast triage, context-aware Finnish translation into **one or multiple target languages** (with cached subject/label translations), Finnish reply drafting, daily digests, and longitudinal monthly reports.
- **Deterministic Finnish grade normalization** — preserves raw grades & verbal feedback alongside normalized `4.0–10.0` numeric scores and point-ratio percentages for clean Grafana trend dashboards directly over SQL (`PostgreSQL` primary, `SQLite` interface-swappable).
- **Multi-channel, multi-language notifications** — Telegram and Slack adapters with per-target language & student routing, quiet hours, read-only slash commands, and local database-backed `[Ack / Done]` coordination.
- **Paperless-agnostic document drop-folder** — deduplicated, atomic PDF export with customizable path templates.
- **Zero-restart live configuration** — runtime settings stored behind a swappable `Store` interface (`pressly/goose` migrations, PostgreSQL `LISTEN/NOTIFY` live reload) while credentials remain environment-variable references.
- **Consumer-ready API** — ConnectRPC (Protobuf + HTTP/JSON under `proto/wilma/v1/`), `/api/v1/students/{id}/day-plan`, and RFC 5545 `/schedule.ics` feeds for Home Assistant, public-transit commute widgets, and dashboards.
- **Flexible telemetry** — OpenTelemetry-backed metrics exporter configurable as `otlp`, `prometheus`, `statsd`, or `none`.

## Documentation

- [SPEC.md](./SPEC.md) — Full engineering specification, module seams, database schema, and API contract
- [GLOSSARY.md](./GLOSSARY.md) — Canonical domain language
- [docs/adr/](./docs/adr/) — Architectural decision records
