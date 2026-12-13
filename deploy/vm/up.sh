#!/usr/bin/env bash
# Deploys Tracewell to a VM from your machine: installs Docker there, copies this working tree, writes
# the server's .env, builds and starts everything, and checks the public addresses. Safe to re-run.
#
#   deploy/vm/up.sh ubuntu@34.210.12.5
#
#   DOMAIN=example.com   use your own domain (default: <ip>.sslip.io, free, real HTTPS)
#   SSH_KEY=~/.ssh/x     private key to use
#
# Secrets: the Claude key is read from ~/.tracewell.env. Passwords are generated once into
# ~/.tracewell-vm.env (keep it; it holds the logins for the demo). Neither is in the repo.
set -euo pipefail
cd "$(dirname "$0")/../.."

TARGET="${1:?usage: deploy/vm/up.sh user@host}"
HOST="${TARGET#*@}"
KEY_FILE="${KEY_FILE:-$HOME/.tracewell.env}"
SECRETS="${SECRETS:-$HOME/.tracewell-vm.env}"
SSH=(ssh -o StrictHostKeyChecking=accept-new)
[ -n "${SSH_KEY:-}" ] && SSH+=(-i "$SSH_KEY")

[ "$(grep -cE '^ANTHROPIC_API_KEY=sk-ant-[^ ]+$' "$KEY_FILE" 2>/dev/null || true)" = 1 ] \
  || { echo "$KEY_FILE needs one line: ANTHROPIC_API_KEY=sk-ant-..." >&2; exit 1; }

if [ -z "${DOMAIN:-}" ]; then
  [[ "$HOST" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "set DOMAIN=..., or give an IP address" >&2; exit 1; }
  DOMAIN="${HOST//./-}.sslip.io"
fi

if [ ! -f "$SECRETS" ]; then
  umask 077
  secret() { openssl rand -hex 12; }
  cat > "$SECRETS" <<SECRETS_END
FERNPAY_ADMIN_PASSWORD=$(secret)
FERNPAY_GUEST_PASSWORD=$(secret)
GRAFANA_ADMIN_PASSWORD=$(secret)
FERNPAY_BASIC_USER=demo
FERNPAY_BASIC_PASSWORD=$(secret)
FERNPAY_API_KEY=tw_$(openssl rand -hex 16)
SECRETS_END
  echo "created $SECRETS"
fi
chmod 600 "$SECRETS"
secret_value() { sed -n "s/^$1=//p" "$SECRETS"; }

echo "==> preparing $TARGET"
"${SSH[@]}" "$TARGET" 'set -e
  command -v docker >/dev/null || { curl -fsSL https://get.docker.com | sudo sh; }
  command -v rsync >/dev/null || { sudo apt-get update -qq && sudo apt-get install -y -qq rsync; }
  id -nG | grep -qw docker || sudo usermod -aG docker "$USER"
  mkdir -p ~/tracewell'

echo "==> copying the repo"
rsync -az --delete -e "${SSH[*]}" \
  --exclude .git --exclude node_modules --exclude .venv --exclude .next --exclude __pycache__ \
  --exclude .pytest_cache --exclude .ruff_cache --exclude '.env*' --exclude '*.tsbuildinfo' --exclude .DS_Store \
  ./ "$TARGET:tracewell/"

echo "==> writing the server's .env"
# Caddy wants a hash of the Fernpay page's password, not the password.
hash="$(secret_value FERNPAY_BASIC_PASSWORD | "${SSH[@]}" "$TARGET" 'sg docker -c "docker run -i --rm caddy:2.8 caddy hash-password"')"
[[ "$hash" == \$2* ]] || { echo "couldn't hash the Fernpay password" >&2; exit 1; }
{
  echo "DOMAIN=$DOMAIN"
  echo "SCHEME=https"
  echo "COOKIE_SECURE=true"
  grep -vE '^FERNPAY_BASIC_PASSWORD=' "$SECRETS"
  echo "FERNPAY_BASIC_HASH='$hash'"
  grep -E '^ANTHROPIC_API_KEY=' "$KEY_FILE"
} | "${SSH[@]}" "$TARGET" 'umask 077; cat > ~/tracewell/.env'

"${SSH[@]}" "$TARGET" 'cd ~/tracewell && sg docker -c "bash deploy/vm/remote.sh"'

cat <<MSG

Live:
  Dashboard  https://app.$DOMAIN        (visitors sign in automatically as a guest)
  Admin      https://app.$DOMAIN/login  admin@fernpay.example   (password: FERNPAY_ADMIN_PASSWORD)
  Grafana    https://grafana.$DOMAIN    public, read-only; admin to edit (password: GRAFANA_ADMIN_PASSWORD)
  Fernpay    https://fernpay.$DOMAIN    demo  (FERNPAY_BASIC_PASSWORD), after: deploy/vm/fernpay.sh $TARGET start
Passwords are in $SECRETS.
MSG
