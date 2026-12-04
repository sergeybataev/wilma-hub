# wilma-hub

Self-hosted school intelligence and data hub for Finland's Wilma platform.

## What It Does

- **Multi-account, strictly read-only Wilma ingestion** — syncs schedules, messages, thread replies, event invitations (*Tapahtumakutsut*), bulletins (*Tiedotteet*), upcoming/past exams & grades (*Kokeet*), gradebook (*Suoritukset*), homework (*Läksyt*), lesson notes (*Tuntimerkinnät*), and PDF attachments/printouts (*Tulosteet*).
- **Three-tier LiteLLM intelligence** — configurable `decision`, `flash`, and `thinking` models for fast triage, multi-language translation into any configured target language, Finnish reply drafting, daily digests, and longitudinal monthly reports.
- **Deterministic Finnish grade normalization** — preserves raw grades & verbal feedback alongside normalized `4.0–10.0` numeric scores and point-ratio percentages for clean Grafana trend dashboards directly over PostgreSQL.
- **Multi-channel notifications** — Telegram and Slack adapters with configurable delivery targets, quiet hours, read-only slash commands, and local database-backed `[Ack / Done]` coordination.
- **Paperless-agnostic document drop-folder** — deduplicated, atomic PDF export with customizable path templates.
- **Zero-restart live configuration** — runtime settings stored behind a swappable `Store` interface (PostgreSQL with `LISTEN/NOTIFY` primary, SQLite-compatible) while credentials stay in environment-variable references.
- **Consumer-ready API** — ConnectRPC (Protobuf + HTTP/JSON), `/api/v1/students/{id}/day-plan`, and RFC 5545 `/schedule.ics` feeds for Home Assistant, public-transit commute widgets, and dashboards.
- **Flexible telemetry** — OpenTelemetry-backed metrics exporter configurable as `otlp`, `prometheus`, `statsd`, or `none`.

## Documentation

- [SPEC.md](./SPEC.md) — Full engineering specification, module seams, database schema, and API contract
- [GLOSSARY.md](./GLOSSARY.md) — Canonical domain language
- [docs/adr/](./docs/adr/) — Architectural decision records
