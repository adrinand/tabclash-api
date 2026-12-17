# tabclash-api

Go API for Tabclash. The HTTP contract and product docs live in the project vault (`Architecture/API Contract.md`); this repo implements the service, schema migrations, and local tooling.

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

`xc dev` starts Postgres, waits for it to be healthy, applies the tern migrations, loads the local seed, then builds and runs the API in Compose in the foreground. Check it from another terminal:

```bash
curl http://localhost:8080/api/health
# {"status":"ok"}
```

The default API port is `8080` (`PORT` in `.env`). Stop the stack with `Ctrl-C`; `xc down` removes the containers. The named `postgres_data` volume keeps database data across restarts and `xc down`; remove it with `docker compose down -v` to start fresh.

You can also start the containers directly:

```bash
docker compose up --build
```

Then apply migrations and seed from another terminal with `xc migrate` and `xc seed`.

## Migrations and seed

Migrations are plain SQL files in `migrations/` using tern single-file format (`---- create above / drop below ----`). The API binary and image contain no migration code or SQL and never migrate on startup. Local development, tests, and CI use the same pinned `tern` v2.4.3 CLI and SQL files. Production migrations are applied manually with tern over SSH before deploying the API (ADR 0020); down sections are for local development and tests only, and breaking schema changes use expand/contract.

`scripts/seed.sql` is idempotent local-only data with four users, a `Demo Group` with owner/admin/member memberships, and one invite link (`local-dev-invite`). Never apply it to shared or production databases.

## Configuration

Copy `.env.example` to `.env` for local defaults. Compose reads `.env` for ports and database credentials and passes an in-network `DATABASE_URL` to the API container; the host `xc migrate` and `xc run` tasks load `.env` and derive a localhost `DATABASE_URL` from the `POSTGRES_*` values unless `DATABASE_URL` is explicitly set.

| Variable | Default | Purpose |
| --- | --- | --- |
| `DATABASE_URL` | derived locally | Postgres connection string; Compose sets the in-network URL and host `xc` tasks derive `localhost` from `POSTGRES_*` |
| `PORT` | `8080` | API listen port; Compose maps this host port to container port 8080 |
| `ENV` | `dev` | `dev`, `test` or `prod` |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `REQUEST_TIMEOUT` | `10s` | Per-request timeout and server read timeout |
| `SHUTDOWN_TIMEOUT` | `10s` | Graceful shutdown timeout |
| `SESSION_TTL` | `720h` | Session lifetime |
| `SESSION_REFRESH_INTERVAL` | `1h` | Minimum interval between sliding session refreshes |
| `POSTGRES_USER` / `POSTGRES_PASSWORD` / `POSTGRES_DB` / `POSTGRES_PORT` | `tabclash` / `tabclash` / `tabclash` / `5432` | Local Compose database credentials and host port |
| `TEST_DATABASE_URL` | unset | Optional Postgres integration test database; name must end in `_test` |

## Endpoints

- `GET /api/health` — liveness/readiness check
- `GET /metrics` — Prometheus metrics

## Tests

`xc test` runs the unit tests; the Postgres integration tests (schema, constraints and seed) run when `TEST_DATABASE_URL` points at a `*_test` database and `tern` is on `PATH`. Create the test database once in Compose, then run:

```bash
docker compose exec db createdb -U tabclash tabclash_test
TEST_DATABASE_URL="postgres://tabclash:tabclash@localhost:5432/tabclash_test?sslmode=disable" xc test
```

The tests reset the schema with tern and refuse to run unless the database name ends in `_test`. CI creates and runs against its own Postgres service automatically.

## Tasks

### db
Start Postgres in the background and wait for its healthcheck.
Run: once
```
docker compose up -d --wait db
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
Start the full local stack (Postgres + API) with migrations and seed data.
Requires: db, migrate, seed
```
docker compose up --build
```

### run
Run the API on the host with `go run` against the Compose Postgres database.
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
Run the Go test suite. Postgres integration tests run when `TEST_DATABASE_URL` points at a `*_test` database and `tern` is on `PATH`.
```
go test -race -count=1 ./...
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
