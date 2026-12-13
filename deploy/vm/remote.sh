#!/usr/bin/env bash
# Runs on the server, from the repo root, once .env is in place. up.sh calls this; it is safe to re-run.
#   COMPOSE_PROJECT=tracewell  compose project name
#   ENV_FILE=.env             settings and secrets (up.sh writes it)
set -euo pipefail
cd "$(dirname "$0")/../.."
ENV_FILE="${ENV_FILE:-.env}"
[ -f "$ENV_FILE" ] || { echo "no $ENV_FILE here; run deploy/vm/up.sh from your machine" >&2; exit 1; }

# Read single values without executing the file.
env_value() { sed -n "s/^$1=//p" "$ENV_FILE" | head -1 | sed "s/^'\(.*\)'$/\1/"; }
DOMAIN="$(env_value DOMAIN)"
SCHEME="$(env_value SCHEME)"
FERNPAY_KEY="$(env_value FERNPAY_API_KEY)"

dc() {
  docker compose -p "${COMPOSE_PROJECT:-tracewell}" -f docker-compose.yml -f deploy/vm/compose.prod.yml \
    --env-file "$ENV_FILE" --profile apps --profile monitoring "$@"
}

echo "==> building and starting the stack (the first build takes 15-20 minutes)"
dc up -d --build --wait

echo "==> Fernpay tenant, seed credentials off, 90-day retention"
# The passwords go in on stdin as psql \set lines, so they never appear in a process list.
{
  printf "\\\\set admin_password '%s'\n" "$(env_value FERNPAY_ADMIN_PASSWORD)"
  printf "\\\\set guest_password '%s'\n" "$(env_value FERNPAY_GUEST_PASSWORD)"
  printf "\\\\set fernpay_key '%s'\n" "$FERNPAY_KEY"
  cat deploy/vm/tenant.sql
} | dc exec -T -e PGPASSWORD=tracewell postgres psql -h 127.0.0.1 -U tracewell -d tracewell -q -v ON_ERROR_STOP=1
dc exec -T clickhouse clickhouse-client -u tracewell --password tracewell --multiquery < deploy/vm/ttl.sql

echo "==> checking the public addresses"
check() { # <name> <expected status> <url> [curl args...]
  local name=$1 want=$2 url=$3 got=""
  shift 3
  for _ in $(seq 1 30); do
    got="$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 --resolve "${url_host}:${port}:127.0.0.1" "$@" "$url" || true)"
    [ "$got" = "$want" ] && { echo "    ok   $name ($got)"; return 0; }
    sleep 2
  done
  echo "    FAIL $name: got ${got:-nothing}, want $want ($url)" >&2
  return 1
}
port=443; [ "$SCHEME" = http ] && port=80
# Certificates take a few seconds on the first run; --resolve checks this machine's Caddy.
url_host="app.$DOMAIN";     check "dashboard"            200 "$SCHEME://$url_host/"
url_host="app.$DOMAIN";     check "guest sign-in"        307 "$SCHEME://$url_host/demo"
url_host="grafana.$DOMAIN"; check "grafana dashboard, no login" 200 "$SCHEME://$url_host/api/dashboards/uid/tracewell"
url_host="grafana.$DOMAIN"; check "grafana admin needs login"   403 "$SCHEME://$url_host/api/admin/settings"
url_host="api.$DOMAIN";     check "api needs a session"  401 "$SCHEME://$url_host/v1/me"
url_host="api.$DOMAIN";     check "repo's dev key is off" 401 "$SCHEME://$url_host/v1/ingest" \
  -X POST -H 'Authorization: Bearer tw_dev_localkey' -H 'Content-Type: application/json' -d '{}'
url_host="api.$DOMAIN";     check "repo's dev login off"  401 "$SCHEME://$url_host/v1/auth/login" \
  -X POST -H 'Content-Type: application/json' -d '{"email":"dev@tracewell.local","password":"tracewell"}'
url_host="fernpay.$DOMAIN"; check "fernpay wants a password" 401 "$SCHEME://$url_host/"
echo "==> done"
