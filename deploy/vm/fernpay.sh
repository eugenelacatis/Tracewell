#!/usr/bin/env bash
# Controls the Fernpay demo app on the VM. It only spends Claude API credit while it's running and in use.
#   deploy/vm/fernpay.sh ubuntu@1.2.3.4 start | stop | seed [count] | trigger <scenario> | logs
set -euo pipefail
TARGET="${1:?usage: fernpay.sh user@host start|stop|seed|trigger|logs}"
ACTION="${2:?usage: fernpay.sh user@host start|stop|seed|trigger|logs}"
SSH=(ssh -o StrictHostKeyChecking=accept-new)
[ -n "${SSH_KEY:-}" ] && SSH+=(-i "$SSH_KEY")

DC='docker compose -p fernpay -f deploy/vm/fernpay.compose.yml --env-file .env'
case "$ACTION" in
  start)   remote="$DC up -d --build --wait" ;;
  stop)    remote="$DC down" ;;
  logs)    remote="$DC logs --tail 50 fernpay" ;;
  seed)    count="${3:-30}"
           [[ "$count" =~ ^[0-9]+$ ]] || { echo "count must be a number" >&2; exit 1; }
           remote="$DC exec -T fernpay fernpay-traffic seed --count $count" ;;
  trigger) scenario="${3:?which scenario: happy, normal, pii_leak, runaway_loop or abusive}"
           [[ "$scenario" =~ ^[a-z_]+$ ]] || { echo "unknown scenario" >&2; exit 1; }
           remote="$DC exec -T fernpay fernpay-traffic trigger $scenario" ;;
  *) echo "unknown action $ACTION" >&2; exit 1 ;;
esac
"${SSH[@]}" "$TARGET" "cd ~/tracewell && sg docker -c '$remote'"
