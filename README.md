# tabclash-api

Go API for the Tabclash application.

## Architecture

The API follows the layered architecture in ADR 0021. These boundaries are mandatory for every change:

- **`cmd/api`** is the composition root: it constructs concrete stores, services, and the server. It contains no business logic.
- **`internal/server`** handles HTTP transport only: routing, middleware, cookies, redirects, request decoding, response encoding, and mapping service errors to HTTP status/envelopes. It declares consumer-side interfaces for the services it uses (for example `AuthService`, `OIDCService`). It must not import `internal/store`, `internal/service/policy`, database drivers, or contain SQL, domain authorization, or business logic. Handlers never inline policy checks.
- **`internal/service`** (root package) holds shared service errors (`ErrUnauthenticated`, `ErrForbidden`, `ErrNotFound`, `ErrValidation`, `ErrConflict`, `ErrMatchTooShort`, `ErrUnavailable`) and the single mapping from `policy.Decision` denials to those errors (`PolicyError`).
- **`internal/service/<area>`** owns its models, business logic, and authorization for its area. Keep `internal/service/auth` cohesive for sessions, OIDC, and current-account views/timezone. `internal/service/ratings` owns incremental group Elo snapshots and leaderboards; `internal/service/engagement` owns private XP, achievements, streaks, recaps, rivalries and notifications; `internal/scheduling` owns the persisted background-job runner. Keep each area's types beside the logic that uses them (for example `groups.BestOf` and groups settings in `internal/service/groups`). Services declare the interfaces they consume, including policy, other services, and realtime brokers. They must not import `net/http`, `internal/httpx`, `internal/server`, `internal/store`, or `pgx`/`pgconn`/SQL drivers. Services take consumer-side interfaces (never concrete `*policy.PolicyService`, `*auth.Service`, or broker types) and map policy denials through `service.PolicyError`.
- **`internal/service/policy`** exposes `PolicyService` and returns pure domain decisions (`Decision`/`DenyReason`). It has no HTTP status/transport concerns, IO, or database access. Only services call it; handlers must not import it.
- **`internal/realtime`** is the Valkey Pub/Sub adapter for multi-replica match SSE fan-out and stream revocation control messages. Services consume their own broker/revoker interfaces and never import this package.
- **`internal/store`** is a flat package with one file per logical app part (`accounts.go`, `ratings.go`, and later files such as `groups.go`, `matches.go`, `notifications.go`). It owns production SQL and maps database constraint errors to shared service errors. Do not add a generic `PostgresStore`, CRUD/repository base, or one store per table. Stores return persistence data and do not encode business rules or HTTP handling. The one documented exception is an operation that must enforce an invariant atomically inside one transaction (for example `MatchesStore.CreateMatch`, `JoinMatch`, `MarkResultPending`, `ConfirmResult`, `CreateDispute`, `ResolveMatch`, `EditMatch`, `ExpireMatch`, `AutoValidateMatch`, `ApplyPendingRatings` may re-check state or live membership and return shared service errors); keep such checks minimal, comment why they are there, and do not move unrelated policy into the store. Use only the minimal `tx.go` `DBTX`/`TxRunner.WithTx` helper when an operation needs multiple statements to commit atomically, and share query helpers (such as `queryMembership`) instead of duplicating rules across store files.
- **`internal/db`** is limited to opening the pool (`OpenConnection`) and schema/seed/store integration tests. Production business SQL does not live here.
- **`internal/httpx`** holds generic HTTP helpers only (`WriteJSON`, `WriteError`, `WriteUnauthorized`, `RequireJSONRequest`, JSON decoding). Do not define generic HTTP helpers inside handlers when they belong in this package. Domain logic must not live here.
- **Dependencies are one-way:** `cmd/api` wires concrete implementations; `internal/server` depends on area service contracts and `internal/httpx`; services depend on shared service errors, other area models they consume, and consumer-side interfaces for behavior (policy, stores, sessions, brokers, group settings rules); stores may depend on area service models (`auth.User`, `groups.Group`, `ratings.RatedMatch`, `engagement.Profile`, …), pure policy domain models (`policy.Membership`, `policy.Role`, `policy.Decision`), and shared service errors, plus `pgx`. Services and handlers must never import `internal/store` or database drivers, and handlers must never import `internal/service/policy`.
- **Tests follow the same seams:** service tests use fakes for consumer store interfaces, server tests use fake service interfaces, and Postgres integration tests live in `internal/db` behind `TEST_DATABASE_URL`. Unit tests must not require a live database.

## Requirements

- Go 1.27.5 (see `go.mod`)
- Docker with Docker Compose
- `xc` v0.9.0 task runner: `go install github.com/joerdav/xc/cmd/xc@v0.9.0`
- `tern` v2.4.3 migration CLI: `go install github.com/jackc/tern/v2@v2.4.3`
- `staticcheck` v0.8.2: `go install honnef.co/go/tools/cmd/staticcheck@v0.8.2`
- `gosec` v2.30.0: `go install github.com/securego/gosec/v2/cmd/gosec@v2.30.0`

Ensure `$(go env GOPATH)/bin` is on your `PATH`. Every task below is also a plain shell command in the `## Tasks` section.

## Quick start

```bash
cp .env.example .env
xc dev
```

`xc dev` starts Postgres and Valkey, waits for both healthchecks, applies the tern migrations, loads the local seed, then builds and runs the API in Compose in the foreground. Check it from another terminal:

```bash
curl http://localhost:8080/api/health
# {"status":"ok"}
```

The default API port is `8080` (`PORT` in `.env`). Stop the stack with `Ctrl-C`; `xc down` removes the containers. The named `postgres_data` volume keeps database data across restarts and `xc down`; Valkey runs without persistence for local SSE fan-out. Remove Postgres data with `docker compose down -v` to start fresh.

You can also start the containers directly:

```bash
docker compose up --build
```

Then apply migrations and seed from another terminal with `xc migrate` and `xc seed`.

## Migrations and seed

Migrations are plain SQL files in `migrations/` using tern single-file format (`---- create above / drop below ----`). The API binary and image contain no migration code or SQL and never migrate on startup. Local development, tests, and CI use the same pinned `tern` v2.4.3 CLI and SQL files. Production migrations are applied manually with tern over SSH before deploying the API (ADR 0020); down sections are for local development and tests only, and breaking schema changes use expand/contract.

`scripts/seed.sql` is idempotent local-only data with four users, a `Demo Group` with owner/admin/member memberships, and one invite link (`local-dev-invite`). Never apply it to shared or production databases.

## Configuration

Copy `.env.example` to `.env` for local defaults. Compose reads `.env` for ports and credentials, passes an in-network `DATABASE_URL` (`db:5432`) and `VALKEY_URL` (`valkey:6379`) to the API container, and starts Valkey as a required sidecar; the host `xc migrate` and `xc run` tasks load `.env` and derive a localhost `DATABASE_URL` from the `POSTGRES_*` values unless `DATABASE_URL` is explicitly set.

| Variable | Default | Purpose |
| --- | --- | --- |
| `DATABASE_URL` | derived locally | Postgres connection string; Compose sets the in-network URL and host `xc` tasks derive `localhost` from `POSTGRES_*` |
| `VALKEY_URL` | `redis://localhost:6379/0` in `.env`; `redis://valkey:6379/0` in Compose | Required Valkey connection URL for SSE fan-out and revocation |
| `PORT` | `8080` | API listen port; Compose maps this host port to container port 8080 |
| `ENV` | `dev` | `dev`, `test` or `prod` |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `REQUEST_TIMEOUT` | `10s` | Per-request timeout and server read timeout |
| `SHUTDOWN_TIMEOUT` | `10s` | Graceful shutdown timeout |
| `SESSION_TTL` | `720h` | Session lifetime |
| `SESSION_REFRESH_INTERVAL` | `1h` | Minimum interval between sliding session refreshes |
| `PUBLIC_APP_URL` | `https://tabclash.party` | Base URL for derived OIDC callbacks (`{PUBLIC_APP_URL}/auth/callback/{provider}`); `.env.example` sets `http://localhost:5173` locally |
| `GOOGLE_CLIENT_ID` / `GOOGLE_CLIENT_SECRET` | unset / unset | Google OIDC client; leave ID and secret blank to disable sign-in locally. Redirect URI is derived from `PUBLIC_APP_URL` |
| `GOOGLE_ISSUER_URL` | `https://accounts.google.com` | Optional Google OIDC issuer override |
| `SLACK_CLIENT_ID` / `SLACK_CLIENT_SECRET` | unset / unset | Slack OIDC client (identity scopes only); leave ID and secret blank to disable locally. Redirect URI is derived from `PUBLIC_APP_URL` |
| `SLACK_ISSUER_URL` | `https://slack.com` | Optional Slack OIDC issuer override |
| `POSTGRES_USER` / `POSTGRES_PASSWORD` / `POSTGRES_DB` / `POSTGRES_PORT` | `tabclash` / `tabclash` / `tabclash` / `5432` | Local Compose database credentials and host port |
| `VALKEY_PORT` | `6379` | Host port exposed for local Valkey (Compose API still uses `valkey:6379`) |
| `SSE_MAX_STREAMS_PER_MATCH` | `64` | Per-replica active stream cap for one match (`503` beyond) |
| `SSE_MAX_STREAMS_PER_USER` | `8` | Per-replica active stream cap for one authenticated user (`503` beyond) |
| `JOB_POLL_INTERVAL` | `5s` | Background job poller interval |
| `JOB_LOCK_TIMEOUT` | `5m` | Stale job lock timeout before requeue |
| `JOB_MAX_ATTEMPTS` | `10` | Maximum attempts before a job fails permanently |
| `JOB_RETRY_BACKOFF` | `30s` | Retry backoff base (multiplied by attempt) |
| `MATCH_REMINDER_AFTER` | `6h` | Open-match reminder delay |
| `MATCH_EXPIRY_AFTER` | `72h` | Open-match expiry delay |
| `RESULT_AUTO_VALIDATE_AFTER` | `24h` | Pending-result default validation delay |
| `TEST_DATABASE_URL` | unset | Optional Postgres integration test database; name must end in `_test` |
| `TEST_VALKEY_URL` | unset | Optional Valkey integration test URL (for multi-replica broker tests) |

## Match and rating lifecycle

A match becomes final when its score is agreed by opponent confirmation, 24-hour auto-validation while still pending (disputed results do not auto-validate), or eligible-manager dispute resolution/edit. Managers are the group's current owner and admin memberships. If any manager did not participate in the match, only non-participating managers may resolve or edit it; if every manager participated, only the owner may. Non-members get `404` and ordinary members get `403`. Final `valid` and `voided` matches are immutable: no edits, disputes, voids or reinstatements afterward. Agreed rated matches are applied to per-player `rating_snapshots` incrementally in agreement-time order by the scheduled `rating_apply` job; leaderboards read snapshots only.

## Endpoints

- `GET /api/health` — liveness/readiness check
- `GET /metrics` — Prometheus metrics
- `GET /api/me` — current user, linked identities, and display `timezone` (session cookie)
- `DELETE /api/me` — delete and anonymize the current account; requires a session created within the last 5 minutes (session cookie, no body; confirmation is in the client)
- `PUT /api/me/timezone` — set an IANA timezone with `{"timezone":"Europe/Madrid"}`; empty falls back to `UTC` (session cookie, JSON body)
- `GET /api/me/xp` — private account-level XP total, level (`floor(sqrt(xp/100))+1`), progress, next-level threshold, and recent gains (session cookie)
- `GET /api/me/achievements` — full achievement catalog with permanent unlock state/timestamps and live owner progress (session cookie)
- `GET /api/me/streak` — current/longest weekly streak in the user's local Monday-Sunday weeks, plus `at_risk` and `current_week_has_match` (session cookie)
- `GET /api/me/recap` — in-app weekly recap for the current local week, or `?week=YYYY-MM-DD`; returns `has_matches` and matches, W/L, XP, rating deltas, achievements, best win and nemesis changes (session cookie)
- `GET /api/users/{id}/profile` — profile card; viewers see only unlocked achievements, the owner sees all with live progress; 404 for outsiders (session cookie)
- `GET /api/notifications` — list recent in-app notifications with unread state; optional `limit` 1-100 default 20 (session cookie)
- `POST /api/notifications/{id}/read` — mark an in-app notification read, 204 (session cookie, no body, JSON request header)
- `POST /api/auth/logout` — revoke the current session (session cookie)
- `POST /api/auth/logout-all` — revoke every session for the user (session cookie)
- `GET /api/auth/google/start` — begin Google OIDC sign-in
- `GET /api/auth/google/callback` — complete Google OIDC sign-in
- `GET /api/auth/slack/start` — begin Slack OIDC sign-in
- `GET /api/auth/slack/callback` — complete Slack OIDC sign-in
- `POST /api/auth/merge/confirm` — confirm a pending account merge with `{"merge_token":"..."}`; attaches the identity, consumes the token, and sets the session cookie
- `POST /api/auth/merge/decline` — decline a pending account merge with `{"merge_token":"..."}`; discards the token without linking the identity
- `POST /api/groups` — create a group with `{"name":"...","description":"..."}`, its owner membership, and its invite token (session cookie, JSON body)
- `GET /api/groups` — list the caller's live groups with their role (session cookie)
- `GET /api/groups/{id}` — group detail and settings with the caller's role, plus `invite` (`{"active":true,"token":"..."}` or `null`) for admins/owners and for all members when `invite_policy` is `members`; 404 for non-members and deleted groups (session cookie)
- `PATCH /api/groups/{id}` — partial update of name, description, and per-sport settings (`enabled`, `best_of`: `"any"` or an odd number); admin or owner only (session cookie, JSON body)
- `DELETE /api/groups/{id}` — soft delete the group and remove its invite token; owner only (session cookie, no body)
- `POST /api/groups/{id}/invites` — return the group's invite token, or replace it in place with `{"regenerate":true}`; issues a fresh token if disabled; admin or owner only regardless of `invite_policy` (session cookie, optional JSON body)
- `DELETE /api/groups/{id}/invites` — remove the group's invite token; admin or owner only (session cookie, no body)
- `POST /api/invites/{token}/join` — idempotently join a group via its invite token; new joiners become members (session cookie, no body)
- `GET /api/groups/{id}/members` — list members with roles, owner first (session cookie)
- `PATCH /api/groups/{id}/members/{uid}` — promote or demote a non-owner member with `{"role":"admin"|"member"}`; admin or owner only (session cookie, JSON body)
- `DELETE /api/groups/{id}/members/{uid}` — remove a non-owner member, or leave the group by passing your own user ID; admins/owners for others, any non-owner for self (session cookie, no body)
- `POST /api/groups/{id}/transfer` — transfer ownership to an existing admin with `{"user_id":"..."}`; owner only (session cookie, JSON body)
- `POST /api/groups/{id}/matches` — create a group match lobby with `{"sport":"foosball|table_tennis","format":"singles|doubles","best_of":1,"friendly":false}`; creator is on Team A, remaining slots stay open, `friendly` defaults false; respects enabled sports, per-sport `best_of` and `match_creation` (`members` or `admins`) (session cookie, JSON body)
- `GET /api/groups/{id}/matches` — list the group's matches with cursor pagination (`limit` 1-100 default 20, `cursor`) and filters `sport`, `format`, `state` (`open|expired|pending|disputed|valid|voided`), `player`; returns `{matches, next_cursor}` without `events`; includes `revision` and `submitted_by`; group member only (session cookie)
- `GET /api/groups/{id}/leaderboards?sport=&format=` — ranked group leaderboard entries (`rank`, `user_id`, `name`, `avatar`, `rating`, `matches_played`, `wins`, `win_rate`, `recent_form` newest-first W/L) read directly from persisted rating snapshots for group members with at least 5 agreed rated matches; tiebreak rating desc, matches desc, name asc (session cookie)
- `GET /api/groups/{id}/rivalries?sport=&format=` — the signed-in member's private top 3 rivals (meetings, wins, losses, last_played) and nemesis (min 3 meetings) for one group/sport/format (session cookie)
- `GET /api/me/matches` — list matches the caller participated in within groups they currently belong to, same cursor pagination and list item shape, no filters (session cookie)
- `GET /api/matches/{id}` — match detail including `revision`, `submitted_by`, `friendly`, `has_open_dispute`, `open_dispute`, participants, open slots, event timeline, participant-only `head_to_head`, and viewer eligibility flags `can_resolve` / `can_edit` computed with the conflict-of-interest policy independent of match state (detail only; never in list items or SSE snapshots); current group member only (session cookie)
- `GET /api/matches/{id}/stream` — authenticated Server-Sent Events (`text/event-stream`) stream for live `open`, `pending`, and `disputed` matches; sends a jittered `retry` hint, an immediate initial `match_updated` compact snapshot, then updates with `match_id`, `state`, `revision`, and compact `match` fields (`score`, `submitted_by`, `submitted_at`, participant `user_id`/`name`/`side`, `open_slots`, `has_open_dispute`, compact `events`); `match` is `null` as a refetch fallback, and event payload data (including dispute reasons), avatars, `head_to_head`, and confirmation fields are omitted; terminal `valid`/`voided`/`expired` snapshots are sent then the stream closes, and non-live matches return `409`; heartbeats are sent every 15 seconds; lifetimes are jittered (27–30 minutes for `open`; 45–60 seconds for `pending`/`disputed`, with an open stream entering non-open closing within 60 seconds of that transition); caps are 64 per match and 8 per user per replica (configurable); Valkey loss closes local streams and returns `503` for new ones; logout/membership/group revocation closes streams and active open streams recheck session and membership every 5 minutes (session cookie)
- `POST /api/matches/{id}/join` — current group member claims an open slot with `{"side":"A"|"B"}`; joining is acceptance and idempotent for an existing participant (returns current detail without event/publish); unknown match or non-member returns `404`; invalid side `400`; non-open or full side `409`; successful join returns match detail and publishes a snapshot (session cookie, JSON body)
- `POST /api/matches/{id}/result` — submit `{"final":[10,7]}` for best-of-1 or `{"final":[2,1],"games":[[11,9],[11,13],[11,7]]}` for best-of-N; validates targets/leads/series length and blocks until the global minimum duration since the latest lobby join elapsed (foosball 60s, table tennis 120s), returning 409 `match_too_short`; moves `open → pending`, returns `{match:{id,state:"pending"},preview:null}`; any participant with a full roster (session cookie, JSON body)
- `POST /api/matches/{id}/confirm` — opposing participant confirms a pending result, moving it `pending → valid`, recording `confirmed_by`/`confirmed_at`, and awarding the explicit-confirmation XP/achievement path; idempotent for the same confirmer (session cookie, no body, JSON request header)
- `POST /api/matches/{id}/dispute` — opposing participant disputes a pending result with optional `{"reason":"..."}` (max 500 chars), moving it `pending → disputed` and blocking auto-validation; returns `{match:{id,state:"disputed"},dispute}`; agreed results are immutable (session cookie, optional JSON body)
- `POST /api/matches/{id}/resolve` — an eligible group manager resolves a disputed match with `{"resolution":"valid"|"voided"}` (also accepts common aliases): if any current owner/admin did not play, only non-participating managers may act; if every manager played, only the owner may; non-members `404`, ordinary members/denied managers `403`; moves `disputed → valid` (agreed, immutable; triggers incremental rating application and engagement when rated) or `disputed → voided` (terminal, never rated); returns `{match,preview:null}` (session cookie, JSON body)
- `PATCH /api/matches/{id}` — an eligible group manager (same conflict-of-interest rule as resolve) edits a pending or disputed match `{"score":{...},"state":"pending"|"valid"|"voided"}` (at least one field; score/state finalization agrees or voids the result); agreed matches are immutable and participants never change (session cookie, JSON body)
## Tests

`xc test` runs the unit tests; the Postgres integration tests (schema, constraints, seed and store integration tests) run when `TEST_DATABASE_URL` points at a `*_test` database and `tern` is on `PATH`. Valkey broker tests and the DB integration tests that construct the match service also require `TEST_VALKEY_URL`. Create the test database once in Compose, then run:

```bash
docker compose exec db createdb -U tabclash tabclash_test
TEST_DATABASE_URL="postgres://tabclash:tabclash@localhost:5432/tabclash_test?sslmode=disable" \
TEST_VALKEY_URL="redis://localhost:6379/0" xc test
```

The tests reset the schema with tern and refuse to run unless the database name ends in `_test`. CI creates and runs against its own Postgres and Valkey service containers automatically.

## End-to-end tests

`xc e2e` runs the API-only end-to-end suite with Go `testing` against the real HTTP/SSE API container built from the current checkout with the production `Dockerfile`. It uses the same `compose.yaml` stack as local development, overriding only environment values and project name for an isolated ephemeral `tabclash_e2e` database, random localhost ports, disabled OIDC providers, and fast background-job timings. Migrations and tests run with the repo's pinned host tools (`tern` and `go test`). The suite lives in `e2e/` with reusable HTTP and SSE helpers in `e2e/client/`.

```bash
xc e2e
```

Each test resets the database with E2E-owned fixtures. Auth uses direct DB-seeded users and sessions; OIDC providers are disabled, so sign-in itself is not covered. The Compose stack uses an isolated project name and ephemeral volume and is torn down when the run finishes. CI runs the suite on every non-draft pull request against the image built from that PR's checkout.

## Tasks

### db
Start Postgres and Valkey in the background and wait for their healthchecks.
Run: once
```
docker compose up -d --wait db valkey
```

### migrate
Apply forward migrations to the local database with the pinned tern CLI.
Requires: db
Run: once
```
. scripts/env.sh
load_env .env
DATABASE_URL="${DATABASE_URL:-postgres://${POSTGRES_USER:-tabclash}:${POSTGRES_PASSWORD:-tabclash}@localhost:${POSTGRES_PORT:-5432}/${POSTGRES_DB:-tabclash}?sslmode=disable}"
export DATABASE_URL
tern migrate --migrations migrations --conn-string "$DATABASE_URL"
```

### seed
Load the idempotent local seed data into Postgres.
Requires: migrate
Run: once
```
docker compose exec -T db sh -c 'psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' < scripts/seed.sql
```

### dev
Start the full local stack (Postgres + Valkey + API) with migrations and seed data.
Requires: db, migrate, seed
```
docker compose up --build
```

### run
Run the API on the host with `go run` against the Compose Postgres and Valkey services.
Requires: db, migrate
```
. scripts/env.sh
load_env .env
export DATABASE_URL="${DATABASE_URL:-postgres://${POSTGRES_USER:-tabclash}:${POSTGRES_PASSWORD:-tabclash}@localhost:${POSTGRES_PORT:-5432}/${POSTGRES_DB:-tabclash}?sslmode=disable}"
go run ./cmd/api
```

### down
Stop and remove the Compose containers. The Postgres volume is kept.
```
docker compose down
```

### test
Run the Go test suite. Postgres integration tests run when `TEST_DATABASE_URL` points at a `*_test` database and `tern` is on `PATH`; Valkey broker integration tests run when `TEST_VALKEY_URL` is set.
```
go test -race -count=1 ./...
```

### e2e
Run the API-only end-to-end suite against the `compose.yaml` stack built from the current checkout. Requires `tern` on `PATH`.
```
./scripts/e2e.sh
```

### lint
Check formatting, vet, and run the static security and correctness linters.
```
test -z "$(gofmt -l .)"
go vet ./...
staticcheck ./...
gosec -quiet ./...
```

### build
Compile all packages.
```
go build ./...
```
