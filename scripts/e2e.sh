#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."

compose=(docker compose -p tabclash-api-e2e)

cleanup() {
  "${compose[@]}" down --volumes --remove-orphans >/dev/null 2>&1 || true
}
trap cleanup EXIT

if ! command -v tern >/dev/null 2>&1; then
  echo "e2e: tern is required on PATH (go install github.com/jackc/tern/v2@v2.4.3)" >&2
  exit 1
fi

export POSTGRES_USER=tabclash
export POSTGRES_PASSWORD=tabclash
export POSTGRES_DB=tabclash_e2e
export POSTGRES_PORT=0
export VALKEY_PORT=0
export PORT=0
export ENV=test
export LOG_LEVEL=info
export REQUEST_TIMEOUT=10s
export SHUTDOWN_TIMEOUT=10s
export SESSION_TTL=720h
export SESSION_REFRESH_INTERVAL=1h
export PUBLIC_APP_URL=http://localhost
export GOOGLE_CLIENT_ID=
export GOOGLE_CLIENT_SECRET=
export SLACK_CLIENT_ID=
export SLACK_CLIENT_SECRET=
export JOB_POLL_INTERVAL=200ms
export JOB_RETRY_BACKOFF=1s
export RESULT_AUTO_VALIDATE_AFTER=5s

"${compose[@]}" up -d --wait db valkey

db_port=$("${compose[@]}" port db 5432)
db_port=${db_port##*:}
database_url="postgres://tabclash:tabclash@127.0.0.1:${db_port}/tabclash_e2e?sslmode=disable"

tern migrate --migrations migrations --conn-string "$database_url"

"${compose[@]}" up -d --build --wait api

api_port=$("${compose[@]}" port api 8080)
api_port=${api_port##*:}

set +e
E2E_BASE_URL="http://127.0.0.1:${api_port}" \
E2E_DATABASE_URL="$database_url" \
  go test -count=1 -v ./e2e "$@"
status=$?
set -e

if [ "$status" -ne 0 ]; then
  echo "E2E failed; API logs:" >&2
  "${compose[@]}" logs api >&2 || true
fi

exit "$status"
