# booking-kit-companion

[![CI](https://github.com/manustik/booking-kit-companion/actions/workflows/ci.yml/badge.svg)](https://github.com/manustik/booking-kit-companion/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/manustik/booking-kit-companion.svg)](https://pkg.go.dev/github.com/manustik/booking-kit-companion)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

A small Go service (standard library only in the default build) that consumes the **booking-kit**
outbox (`GET /v1/events`) and automates the parts a booking product usually needs next:

- **reminders** before confirmed bookings (configurable lead times, e.g. 24 h and 1 h);
- **signed outbound webhooks** for booking/hold events with optional kind filters
  (`WEBHOOK_EVENTS`), **multiple independent targets** (own URL, secret(s) and event filter per
  target), secret rotation (comma-separated secrets), exponential backoff retries and a persistent
  dead-letter queue (`DLQ`);
- **concurrent delivery workers** (`DELIVERY_WORKERS`) for due webhooks and reminders;
- an **iCalendar feed** (`.ics`) of confirmed bookings for staff calendars;
- a small **JSON admin API** and a self-contained **web dashboard** (`/`) to inspect the
  projection, deliveries, DLQ and reminders, and to retry DLQ items;
- optional **SQLite state backend** (`STATE_BACKEND=sqlite`, compiled in release/Docker builds)
  alongside the default single-file JSON state;
- Prometheus `/metrics` with counters, state gauges and delivery/sync latency histograms.

It is a separate repository on purpose: the Rust kernel stays vertical-neutral and minimal, while
this companion is an automation/ops project that talks to `bookingd` over HTTP.

```text
 bookingd ──GET /v1/events?after=<cursor>──▶ booking-kit-companion ──signed POST──▶ webhook / reminder targets
 (Rust)                                      (Go, one binary)         │
                                                                      ├─ state.json (cursor, bookings, reminders, deliveries)
                                                                      ├─ GET /ical/<token>.ics  (confirmed bookings)
                                                                      └─ GET /api/* (status, DLQ, retry, reminders, ...)
```

## Requirements

- A running `bookingd` with an API key (`BOOKING_API_KEY`) — see
  [booking-kit](https://github.com/manustik/booking-kit).
- Go **1.24+** to build from source. The default build (`go build ./...`, no build tags) uses only
  the Go standard library. The optional SQLite state backend is compiled with `-tags sqlite` and
  adds the pure-Go `modernc.org/sqlite` module (no cgo); Docker images and release binaries are
  built with that tag.

## Quick start

```sh
# from a clone of this repository
go build -o bin/booking-kit-companion ./cmd/booking-kit-companion
# or directly from the module:
# go install github.com/manustik/booking-kit-companion/cmd/booking-kit-companion@latest

export BOOKING_URL=http://127.0.0.1:8080
export BOOKING_API_KEY=bk_live_...            # from `bookingd api-key create`
export WEBHOOK_URL=http://127.0.0.1:9000/events
export WEBHOOK_SECRET=change-me
export REMINDER_URL=http://127.0.0.1:9000/reminders   # optional; empty logs reminders
export REMINDER_SECRET=change-me-too
export ADMIN_TOKEN=change-me-admin
export ICAL_TOKEN=change-me-feed

./bin/booking-kit-companion
```

PowerShell equivalent: set the variables with `$env:BOOKING_URL = '...'` etc., then run
`.\bin\booking-kit-companion.exe`. Every flag can also be passed directly (`-booking-url`, ...); run
with `-h` to list them.

On startup it polls once, then every `POLL_INTERVAL` (default `5s`). Each cycle:

1. fetches events after the persisted cursor and updates the projection (bookings, reminders) and
   the webhook queue **in one atomic state update**;
2. dispatches due webhook deliveries;
3. dispatches due reminders.

Use `-once` to run a single cycle and exit (useful for cron-style runs or CI smoke tests).
Open `http://127.0.0.1:8090/` for the operator dashboard (enter `ADMIN_TOKEN` in the page if one is
configured; it is kept only in the browser tab's `sessionStorage`).

## Docker

Published images are on GitHub Container Registry for every `vX.Y.Z` tag
(`linux/amd64` and `linux/arm64`, built with SBOM + provenance):

- `ghcr.io/manustik/booking-kit-companion:<version>` (`latest` also updated)
- `ghcr.io/manustik/booking-kit-companion-receiver:<version>`

```sh
docker pull ghcr.io/manustik/booking-kit-companion:latest
docker run --rm -p 8090:8090 -v companion-data:/data \
  -e BOOKING_URL=http://host.docker.internal:8080 \
  -e BOOKING_API_KEY=bk_live_... \
  -e WEBHOOK_URL=http://host.docker.internal:9000/events \
  -e WEBHOOK_SECRET=change-me \
  ghcr.io/manustik/booking-kit-companion:latest
```

Or build locally:

```sh
docker build --build-arg VERSION=dev -t booking-kit-companion:dev .
```

The image is a static Go binary (built with `-tags sqlite`) on Alpine, runs as non-root `app`
(UID 10001), persists state in `/data/companion-state.json` by default (set
`STATE_BACKEND=sqlite` and `STATE_FILE=/data/companion-state.sqlite` to use the SQLite backend
instead), exposes `8090` and has a container `HEALTHCHECK` on `/healthz`.
`./booking-kit-companion -version` prints the build version.

### Full local stack (`docker-compose.yml`)

`docker-compose.yml` brings up **PostgreSQL + `bookingd` + companion + the example webhook/reminder
receiver** from published GHCR images (`BOOKINGD_VERSION` defaults to `1.1.0`,
`COMPANION_VERSION` to `0.3.0`):

```sh
cp .env.example .env                    # set secrets (never commit .env)
docker compose pull
docker compose up -d postgres bookingd webhook-receiver
docker compose exec bookingd api-key create --tenant 00000000-0000-4000-8000-000000000001
# copy the printed token into .env as BOOKING_API_KEY
docker compose up -d companion
docker compose logs -f webhook-receiver # signed events and reminders show up here
```

To build everything from local source instead (requires a sibling `../booking-kit` checkout next
to this repo):

```sh
docker compose -f docker-compose.yml -f docker-compose.build.yml up -d --build postgres bookingd webhook-receiver
# ...create the API key as above, then:
docker compose -f docker-compose.yml -f docker-compose.build.yml up -d --build companion
```

Create a resource/schedule/book with `bookingd` (or the `demo/` app from booking-kit pointing to
`http://127.0.0.1:8080`), then watch events arrive at the receiver, inspect
`http://127.0.0.1:8090/api/status` (Bearer `ADMIN_TOKEN`), `/metrics` and
`http://127.0.0.1:8090/ical/<ICAL_TOKEN>.ics`. Stop everything with `docker compose down` (add `-v`
to remove volumes).

The example receiver can also run without Docker:

```sh
WEBHOOK_SECRET=change-me REMINDER_SECRET=change-me \
  go run ./examples/webhook-receiver -listen 127.0.0.1:9000
```

It verifies `X-Booking-Signature` on `/events` and `/reminders`, rejects invalid signatures with
`401`, caps bodies at 1 MiB and logs accepted payloads as JSON; use it as a starting point for
email/push/chat bridges.

## Configuration

Environment variables and matching flags:

| Env var | Flag | Default | Purpose |
|---|---|---|---|
| `BOOKING_URL` | `-booking-url` | `http://127.0.0.1:8080` | `bookingd` base URL |
| `BOOKING_API_KEY` | `-api-key` | — (required) | API key for `GET /v1/events`; prefer the env var |
| `WEBHOOK_URL` | `-webhook-url` | empty (disabled) | Target for signed event webhooks |
| `WEBHOOK_SECRET` | `-webhook-secret` | empty | HMAC-SHA256 secret(s) for `X-Booking-Signature`; comma-separated newest-first for rotation |
| `WEBHOOK_EVENTS` | `-webhook-events` | empty (all) | Comma-separated event kinds or prefixes (`booking.created`, `hold.*`) to deliver (legacy single-target mode) |
| `WEBHOOK_TARGETS_FILE` | `-webhook-targets-file` | empty | JSON file with multiple webhook targets (id, url, secret/secret_env, events); replaces `WEBHOOK_URL` |
| `WEBHOOK_TARGETS` | `-webhook-targets` | empty | Inline JSON array/object with multiple webhook targets (alternative to `WEBHOOK_TARGETS_FILE`) |
| `REMINDER_URL` | `-reminder-url` | empty (logs reminders) | Target for signed reminder payloads |
| `REMINDER_SECRET` | `-reminder-secret` | empty | HMAC-SHA256 secret(s) for reminder signatures (comma-separated for rotation) |
| `REMINDERS` | `-reminders` | `24h,1h` | Comma-separated lead times |
| `DELIVERY_WORKERS` | `-workers` | `4` | Concurrent workers for due webhook/reminder deliveries |
| `LISTEN_ADDR` | `-listen` | `127.0.0.1:8090` | HTTP listen address for `/`, `/api/*`, `/ical*`, `/healthz`, `/metrics` |
| `STATE_BACKEND` | `-state-backend` | `json` | `json` (single file) or `sqlite` (requires a binary built with `-tags sqlite`) |
| `STATE_FILE` | `-state` | `companion-state.json` | State path: JSON file or SQLite database (empty = in-memory JSON) |
| `POLL_INTERVAL` | `-poll-interval` | `5s` | Event polling interval |
| `RETRY_BASE` | `-retry-base` | `30s` | Base of the exponential retry backoff |
| `MAX_ATTEMPTS` | `-max-attempts` | `5` | Attempts before a delivery becomes DLQ / a reminder fails |
| `ADMIN_TOKEN` | `-admin-token` | empty (open) | Bearer token protecting `/api/*` |
| `ICAL_TOKEN` | `-ical-token` | empty | When set, the feed lives at `/ical/<token>.ics`; `/ical.ics` returns 404 |
| `LOG_FORMAT` | `-log-format` | `text` | Structured log format: `text` or `json` |

## Behaviour

### Event ingestion and idempotency

- Polls `GET /v1/events?after=<cursor>&limit=100` (page limit 100) until a short page is returned.
- The last processed `seq` is persisted as the cursor. Reprocessing an already-applied event is a
  no-op, so a crash between state saves cannot duplicate reminders or projection rows.
- Webhook delivery is **at-least-once**: state is saved before sending, so a crash after sending
  and before marking delivered may resend. Consumers should deduplicate by `X-Booking-Delivery`
  (the outbox event id) or the event `id`.
- The JSON state file is written with an atomic temp-file + rename and `0600` permissions. It
  contains raw event payloads (including booking metadata), so treat it as sensitive data and keep
  it on a local disk.
- With `STATE_BACKEND=sqlite` the same state document is stored in a single-row SQLite table
  (`companion_state`), updated inside `BEGIN IMMEDIATE` transactions in WAL mode (`0600` database,
  `busy_timeout=5s`). The SQLite backend allows several processes/containers to share the database
  safely and is built into Docker images and release binaries; default source builds return an
  error for `sqlite` until compiled with `-tags sqlite`.

### Webhooks

- Every event (hold and booking events) is queued when `WEBHOOK_URL` is set, unless
  `WEBHOOK_EVENTS` filters it out. Patterns are exact event kinds or a trailing `*` prefix match
  (for example `booking.*,hold.created`); the cursor still advances past filtered events.
- Due deliveries are sent by up to `DELIVERY_WORKERS` concurrent workers; state updates are
  serialized per delivery id, so retries and DLQ transitions remain consistent.
- The request body is the JSON event exactly as returned by `bookingd` (`seq`, `id`, `tenant_id`,
  `kind`, `booking_id`, `hold_id`, `occurred_at`, `payload`).
- Headers: `Content-Type: application/json`, `User-Agent: booking-kit-companion/0.2`,
  `X-Booking-Event`, `X-Booking-Delivery`, `X-Booking-Event-Seq` and
  `X-Booking-Signature` (see below).
- **Secret rotation**: `WEBHOOK_SECRET` / `REMINDER_SECRET` accept a comma-separated list, newest
  first (for example `new-secret,old-secret`). The companion emits one `sha256=<hex HMAC-SHA256 of
  the raw body>` signature per secret in `X-Booking-Signature`, comma-separated in that order. A
  receiver should accept the request when **any** listed signature matches one of its own active
  secrets (`examples/webhook-receiver` does this), so you can roll the receiver to the new secret
  and then drop the old one from the companion without dropped deliveries. With a single secret the
  header is the traditional single `sha256=<hex>` value.
- A delivery succeeds on any `2xx`. Otherwise it is retried with backoff
  `RETRY_BASE * 2^(attempt-1)` (capped at 1 hour) until `MAX_ATTEMPTS`, then it moves to the DLQ.
- `POST /api/dlq/{id}/retry` moves a DLQ item back to pending with a fresh attempt budget.

#### Multiple webhook targets

Set `WEBHOOK_TARGETS_FILE=/path/to/webhook-targets.json` (or pass the same JSON in
`WEBHOOK_TARGETS`) to deliver events to several destinations, each with its own URL, secret
rotation list and optional event filter. When targets are configured, `WEBHOOK_URL`,
`WEBHOOK_SECRET` and `WEBHOOK_EVENTS` are ignored for webhooks (a warning is logged if
`WEBHOOK_URL` is still set); reminders keep using `REMINDER_URL`/`REMINDER_SECRET`.

See [`examples/webhook-targets.example.json`](examples/webhook-targets.example.json):

```json
{
  "targets": [
    {
      "id": "crm",
      "url": "https://crm.example.test/hooks/booking-kit",
      "secret": "crm-new-secret,crm-old-secret",
      "events": ["booking.created", "booking.rescheduled", "booking.cancelled"]
    },
    {
      "id": "ops",
      "url": "https://ops.example.test/hooks/booking-kit",
      "secret_env": "OPS_WEBHOOK_SECRET",
      "events": ["booking.*", "hold.*"]
    }
  ]
}
```

- A top-level JSON array is also accepted. Per target: `id` (optional, default `target-N`;
  letters/digits/`._-`, unique, max 64 chars), `url` (absolute `http`/`https`), `secret` (inline
  comma-separated newest-first list) **or** `secret_env` (name of an env var holding that list),
  and `events` (exact kinds or trailing `*` prefixes; empty/omitted = every event). Unknown JSON
  fields are rejected so typos fail at startup.
- Keep the file `0600` when it contains inline secrets, or prefer `secret_env` and inject secrets
  from your secret manager/container environment.
- Every matching target gets its own delivery state with ID `<target_id>:<event_id>` (the legacy
  single `WEBHOOK_URL` keeps the historical `<event_id>` ID). Requests carry
  `X-Booking-Target: <id>`, `X-Booking-Delivery`, `X-Booking-Event-ID` (original event id),
  `X-Booking-Event`, `X-Booking-Event-Seq` and `X-Booking-Signature` computed with that target's
  secrets. Deduplicate per target using `X-Booking-Event-ID` (or the body `id`).
- If a target is removed from the configuration while deliveries for it are pending, those
  deliveries move to the DLQ with an explanatory `last_error` instead of retrying forever.
- `GET /api/status` reports `webhook_targets` and `webhook_target_ids`; `GET /api/deliveries` and
  `GET /api/dlq` accept `?target=<id>` to filter, and delivery rows expose `target_id`. The
  dashboard shows the target column and target count.

### Reminders

- For a confirmed `booking.created` or `booking.rescheduled`, a reminder is scheduled at
  `start - offset` for every offset in `REMINDERS` that is still in the future.
- `booking.rescheduled` cancels the old pending reminders and schedules new ones;
  `booking.cancelled`, `booking.completed` and `booking.no_show` cancel pending reminders.
- When a reminder is due:
  - with `REMINDER_URL` set, the companion posts a signed JSON body
    `{"type":"reminder.due","reminder_id","booking_id","offset_seconds","due_at","starts_at","summary"}`
    with `X-Booking-Reminder` and `X-Booking-Signature` headers, retrying like webhooks and marking
    the reminder `failed` after `MAX_ATTEMPTS`;
  - otherwise it logs `reminder due` and marks it `sent`.
- Reminder delivery is intentionally transport-agnostic: point `REMINDER_URL` at your email/push/
  chat bridge.

### iCalendar feed

- `GET /ical.ics` (or `GET /ical/<ICAL_TOKEN>.ics` when `ICAL_TOKEN` is set) returns an RFC 5545
  calendar (`text/calendar`) with one `VEVENT` per confirmed booking, using the earliest allocation
  start and latest allocation end of that booking as `DTSTART`/`DTEND`.
- `SUMMARY` comes from `metadata.service`, `metadata.title` or `metadata.name`, falling back to
  `Booking <first 8 chars of id>`.
- Cancelled/completed/no-show bookings are excluded from the feed.
- The feed is generated from the companion's projection; if the companion starts from a fresh
  state file with an already-advanced `bookingd`, it only knows about future events.

### HTTP endpoints

| Method | Path | Auth | Description |
|---|---|---|---|
| `GET` | `/` or `/dashboard` | none (static page) | Self-contained operator dashboard; it calls `/api/*` from the browser with the admin token | 
| `GET` | `/healthz` | none | `{"status":"ok"}` |
| `GET` | `/metrics` | none | Prometheus text metrics: counters, state gauges and latency histograms |
| `GET` | `/api/status` | admin | Cursor, counts of bookings/reminders/deliveries, enabled features |
| `GET` | `/api/bookings?status=` | admin | Booking projection |
| `GET` | `/api/reminders?status=` | admin | Reminders (`pending`, `sent`, `failed`, `cancelled`) |
| `GET` | `/api/deliveries?status=` | admin | Webhook deliveries without raw bodies |
| `GET` | `/api/dlq` | admin | Deliveries in the dead-letter queue |
| `POST` | `/api/dlq/{id}/retry` | admin | Requeue a DLQ delivery (`404` unknown, `409` not in DLQ) |
| `GET` | `/ical.ics` or `/ical/<token>.ics` | none / token | iCalendar feed of confirmed bookings |

Admin auth is `Authorization: Bearer <ADMIN_TOKEN>` when `ADMIN_TOKEN` is configured. `/api/*` is
open when it is empty (the default listen address is `127.0.0.1` only). Responses are JSON with a
small `{"error":"..."}` shape for failures. `Retry` and all other state mutations are persisted
atomically.

`/metrics` is unauthenticated by design (like `/healthz`); restrict it at the network layer if the
companion is exposed. It reports counters (`booking_companion_events_processed_total`,
`sync_errors_total`, `webhook_delivered_total`, `webhook_failures_total`, `webhook_dlq_total`,
`reminders_sent_total`, `reminder_failures_total`), gauges for cursor, bookings, reminders and
deliveries by status, and histograms (`booking_companion_webhook_delivery_duration_seconds`,
`booking_companion_reminder_delivery_duration_seconds`, `booking_companion_sync_duration_seconds`).

The dashboard at `/` is a single embedded HTML page (no external assets, CSP `default-src 'none'`
with inline styles/scripts only) showing status cards, filterable reminders and deliveries, and
the DLQ with per-item retry buttons. It is publicly readable as static HTML, so restrict the port
or put it behind your reverse proxy if needed; all data endpoints stay protected by `ADMIN_TOKEN`.

## Development

```sh
gofmt -l .            # should print nothing
go vet ./...
go test ./...
go test -race ./...   # Linux/macOS (requires cgo)
go test -tags sqlite ./...   # exercises the optional SQLite state backend

# End-to-end test against a real bookingd binary (also runs in CI):
BOOKINGD_BIN=/path/to/bookingd go test ./integration -count=1 -v
```

The integration test starts a temporary `bookingd` (SQLite), creates a resource, schedule, hold,
confirmed booking, direct booking and cancellation, then runs the companion's sync, signed webhook
delivery, reminder scheduling, iCal and metrics assertions against it.

### Releasing

Push a `vX.Y.Z` tag (for example `v0.3.0`). `.github/workflows/release.yml` builds static binaries
(built with `-tags sqlite`, so they include both state backends) for linux/darwin/windows
(amd64 + arm64 where applicable) with checksums, creates the GitHub Release, and pushes multi-arch
companion + receiver images with semver tags to GHCR. Release binaries are covered by GitHub build
provenance attestations (`gh attestation verify <file> --repo manustik/booking-kit-companion`), and
images are published with SBOM + provenance attestations. The CI workflow checks `integration`
against the released `booking-kit` tag (`v1.1.0`).

Layout:

| Path | Contents |
|---|---|
| `cmd/booking-kit-companion` | CLI/flags, polling loop, graceful shutdown, HTTP server |
| `internal/booking` | `bookingd` event feed client and event/booking JSON shapes |
| `internal/state` | `Backend` interface, JSON file store (atomic writes, `0600`) and optional SQLite store (`-tags sqlite`) |
| `internal/companion` | Event projection, reminders, concurrent webhook retries/DLQ, signing/rotation, histograms/metrics, HTTP handler and embedded `dashboard.html` |
| `internal/ical` | RFC 5545 rendering (escaping, UTF-8-safe 75-octet folding, CRLF) |
| `examples/webhook-receiver` | Example signed webhook/reminder sink (source + tests + Dockerfile) |
| `integration` | End-to-end test against a real `bookingd` (runs when `BOOKINGD_BIN` is set) |
| `Dockerfile`, `docker-compose.yml`, `docker-compose.build.yml`, `.env.example` | Container image, published-image stack and local build override |
| `LICENSE` | Apache-2.0 |

## Limitations

- Run **one active companion** per bookingd feed. The JSON store rewrites the whole file per update
  and assumes a single writer; the optional SQLite backend serializes updates across processes on
  the same disk, but delivery claims are in-process only, so active/active replicas would duplicate
  (at-least-once) deliveries and reminders. For HA or very high event volumes, front the companion
  with leader election or replace `internal/state` plus the dispatcher with a queue-backed worker.
- Event polling is cursor-based (no SSE/WebSocket); `POLL_INTERVAL` controls latency.
- `DELIVERY_WORKERS` (default 4) parallelizes due webhooks and due reminders within one cycle; each
  attempt still uses a 10 s HTTP client timeout and a slow receiver delays that cycle's completion.
- The iCal feed exposes upcoming confirmed bookings known to the companion; protect the URL with
  `ICAL_TOKEN` if it is reachable beyond localhost.
- The dashboard (`/`) is static HTML with inline CSS/JS (no build step, no external assets); it only
  reads `/api/*` and calls the DLQ retry endpoint, so it has no write UI for anything else.

## Security

- Use environment variables for `BOOKING_API_KEY`, `WEBHOOK_SECRET`, `REMINDER_SECRET`,
  `ADMIN_TOKEN` and `ICAL_TOKEN`; never commit them.
- Terminate TLS and add network controls in front of the admin API and webhook/reminder targets.
- Treat the state file (JSON or SQLite, including `-wal`/`-shm` sidecars) as sensitive: it contains
  raw event payloads. Keep it in a `0700` directory; the companion creates JSON files with `0600`
  and tightens SQLite files to `0600` (the directory mode governs on Windows).
- Webhook consumers must verify `X-Booking-Signature` with constant-time comparison (accepting any
  comma-separated signature during rotation) and deduplicate by `X-Booking-Delivery` (or, with
  multiple targets, by `X-Booking-Target` + `X-Booking-Event-ID`).
- **Report vulnerabilities privately**: see [`SECURITY.md`](SECURITY.md) and never open a public
  issue for a security problem.
- Repository hardening: `main` requires PRs, linear history and green checks (`test` on Go 1.24 and
  stable running default and `-tags sqlite` suites with `-race`, `govulncheck`, CodeQL, `docker`,
  `integration`); workflows pin third-party actions to commit SHAs with `persist-credentials:
  false` and minimal `GITHUB_TOKEN` permissions; Dependabot alerts/security updates, secret
  scanning with push protection, private vulnerability reporting, CodeQL code scanning, OpenSSF
  Scorecard (weekly + on push to `main`, SARIF upload) and Dependency Review on PRs are enabled.
  Release binaries carry build provenance attestations and images carry SBOM + provenance.
