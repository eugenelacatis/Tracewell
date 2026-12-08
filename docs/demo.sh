#!/usr/bin/env bash
# Tracewell live demo runner (macOS).
#
# Run from Robbie's machine (the one with EKS kubectl access):
#   ./docs/demo.sh              # preflight + interactive Beats 1..6 (pauses between beats)
#   ./docs/demo.sh quick-prep   # BEFORE recording: preflight + clear evals/alerter lag + checklist
#   ./docs/demo.sh quick        # 60s accelerated business demo (ingest/evals, noisy-neighbor, DLQ gap+replay, alert)
#   ./docs/demo.sh preflight    # check tools, deps, cluster health, and print browser URLs
#   ./docs/demo.sh 1            # jump straight to Beat 1 (or 2, 3, 4, 5, 6)
#   ./docs/demo.sh grafana      # run in a separate tab: port-forward Grafana to localhost:3300
#   ./docs/demo.sh watch        # run in a separate tab: live pods + HPA loop (no brew watch needed)
#   ./docs/demo.sh bg3          # start Beat 3 in the background (after Beat 2's flood ends); skip it with "s" in the main run
#   ./docs/demo.sh bg3-log      # show the background Beat 3's output (before/after offsets)
#   ./docs/demo.sh evals-lag    # print the eval workers' backlog on traces.raw
#   ./docs/demo.sh clear-evals  # skip that backlog now instead of waiting for it to drain
#   ./docs/demo.sh alerter-lag  # print the alerter's backlog on traces.raw
#   ./docs/demo.sh clear-alerter  # skip the alerter's backlog (Beat 6 does this by itself when it is behind)
#
# Optional overrides:
#   ALERTER_LAG_MAX=100   (Beat 6 clears the alerter's backlog when it is above this many messages)
#   NS=tracewell  KUBE_CONTEXT=tracewell-eks  GATEWAY_URL=http://...:8080  WEB_URL=http://...
#   EVALS_LAG_MAX=500  EVALS_WAIT_TIMEOUT=600   (Beat 2's evals-backlog gate)
#   EVALS_GATE=ask      ask wait/clear/skip instead of clearing the backlog automatically
#   BEAT2_FLOOD_DURATION=10s  BEAT2_PROBE_P95_MS=1000   (Beat 2 flood length and the probe's p95 limit)
#   QUICK_MODE=auto|pause  QUICK_FLOOD_DURATION=5s  QUICK_HOLD_TRACES=4  QUICK_HOLD_GAP=8  (60s quick mode tuning)
#   RESULTS_FILE=docs/eks-results.txt  (plain-text log of beat outputs; set empty to disable)
set -euo pipefail

SELF="$(cd "$(dirname "$0")" && pwd)/$(basename "$0")"
cd "$(dirname "$0")/.."

NS="${NS:-tracewell}"
RESULTS_FILE="${RESULTS_FILE-docs/eks-results.txt}"
if [ -z "${KUBE_CONTEXT:-}" ]; then
  if kubectl config get-contexts -o name 2>/dev/null | grep -qx "tracewell-eks"; then
    KUBE_CONTEXT="tracewell-eks"
  else
    KUBE_CONTEXT="$(kubectl config current-context 2>/dev/null || true)"
  fi
fi

BG3_LOG="${TMPDIR:-/tmp}/tracewell-beat3.log"
BG3_PID="${TMPDIR:-/tmp}/tracewell-beat3.pid"

K=(kubectl)
if [ -n "${KUBE_CONTEXT:-}" ]; then
  K+=(--context "$KUBE_CONTEXT")
fi
K+=(-n "$NS")

# Colors (disabled if not a TTY)
if [ -t 1 ]; then
  BOLD=$'\033[1m'
  CYAN=$'\033[36m'
  GREEN=$'\033[32m'
  YELLOW=$'\033[33m'
  RED=$'\033[31m'
  RESET=$'\033[0m'
else
  BOLD="" CYAN="" GREEN="" YELLOW="" RED="" RESET=""
fi

banner() { printf '\n%s============================================================%s\n%s%s%s\n%s============================================================%s\n' "$CYAN" "$RESET" "$BOLD" "$*" "$RESET" "$CYAN" "$RESET"; }
info()   { printf '%s==>%s %s\n' "$GREEN" "$RESET" "$*"; }
cue()    { printf '%s[SHOW IN BROWSER]%s %s\n' "$YELLOW" "$RESET" "$*"; }
warn()   { printf '%s[WARN]%s %s\n' "$RED" "$RESET" "$*" >&2; }

pause() {
  local prompt="${1:-Press Enter to continue...}"
  printf '\n%s%s%s ' "$BOLD" "$prompt" "$RESET"
  read -r _
}

start_logging() {
  local cmd="${1:-all}"
  if [ -z "$RESULTS_FILE" ]; then
    return 0
  fi
  mkdir -p "$(dirname "$RESULTS_FILE")"
  {
    printf '\n============================================================\n'
    printf 'Tracewell demo run: %s | cmd=%s | context=%s | ns=%s\n' \
      "$(date -u '+%Y-%m-%dT%H:%M:%SZ')" "$cmd" "${KUBE_CONTEXT:-default}" "$NS"
    printf '============================================================\n'
  } >> "$RESULTS_FILE"
  local esc=$'\033'
  exec > >(tee >(sed "s/${esc}\[[0-9;]*m//g" >> "$RESULTS_FILE")) 2>&1
  info "Saving plain-text output to ${RESULTS_FILE}"
}

# Like pause, but typing s (then Enter) skips the beat. Returns 1 when skipped.
pause_skippable() {
  local prompt="$1" answer
  printf '\n%s%s%s ' "$BOLD" "$prompt" "$RESET"
  read -r answer
  case "$answer" in
    s|S) return 1 ;;
    *)   return 0 ;;
  esac
}

discover_urls() {
  if [ -z "${GATEWAY_URL:-}" ]; then
    local gw_host
    gw_host="$("${K[@]}" get svc gateway-lb -o jsonpath='{.status.loadBalancer.ingress[0].hostname}' 2>/dev/null || true)"
    if [ -n "$gw_host" ]; then
      GATEWAY_URL="http://${gw_host}:8080"
    else
      GATEWAY_URL="http://localhost:8080"
    fi
  fi
  if [ -z "${WEB_URL:-}" ]; then
    local web_host
    web_host="$("${K[@]}" get svc web-lb -o jsonpath='{.status.loadBalancer.ingress[0].hostname}' 2>/dev/null || true)"
    if [ -n "$web_host" ]; then
      WEB_URL="http://${web_host}"
    else
      WEB_URL="http://localhost:3000"
    fi
  fi
  GATEWAY_URL="${GATEWAY_URL%/}"
  WEB_URL="${WEB_URL%/}"
}

ensure_ts_deps() {
  if [ ! -d "examples/node_modules" ] || [ ! -d "sdk/ts/node_modules" ]; then
    info "Installing TypeScript SDK and example dependencies (one-time)..."
    (cd sdk/ts && npm install --silent)
    (cd examples && npm install --silent)
  fi
}

cmd_grafana() {
  info "Port-forwarding Grafana on http://localhost:3300 (admin / tracewell)..."
  exec "${K[@]}" port-forward svc/grafana 3300:3000
}

cmd_watch() {
  while true; do
    clear
    printf '%sContext:%s %s   %sNamespace:%s %s   %s%s%s\n\n' \
      "$BOLD" "$RESET" "${KUBE_CONTEXT:-default}" \
      "$BOLD" "$RESET" "$NS" \
      "$CYAN" "$(date '+%H:%M:%S')" "$RESET"
    "${K[@]}" get hpa
    echo
    "${K[@]}" get pods -o wide
    sleep 2
  done
}

# ---- evals backlog ---------------------------------------------------------------------------------------
# Every load run leaves unscored traces on traces.raw. The eval workers then burn the nodes' CPU for minutes,
# which starves the gateway and ingest on the same nodes and makes Beat 2's p95 probe check fail even though
# tenant isolation works. So Beat 2 checks the backlog first and offers to wait or clear it.
EVALS_LAG_MAX="${EVALS_LAG_MAX:-500}"        # lag (messages) at or below this counts as quiet
EVALS_WAIT_TIMEOUT="${EVALS_WAIT_TIMEOUT:-600}"   # seconds to wait for a drain before giving up

# Prints total consumer-group lag of `evals` on traces.raw (an integer), or "?" if Kafka can't be read.
evals_lag() {
  local out
  out="$("${K[@]}" exec tracewell-dual-role-0 -- /opt/kafka/bin/kafka-consumer-groups.sh \
    --bootstrap-server localhost:9092 --describe --group evals 2>/dev/null)" || { echo "?"; return; }
  printf '%s\n' "$out" | awk '$2=="traces.raw" && $6 ~ /^[0-9]+$/ {s+=$6; n++} END{ if (n) print s; else print "?" }'
}

# Skips every unscored trace: scales evals to 0 (a group must be inactive to be reset; scaling to 0 also
# pauses the HPA), moves the group to the end of traces.raw, then restores the replica count.
# Those traces stay in ClickHouse but never get eval scores. Fine for a demo, not for real data.
cmd_clear_evals() {
  banner "Clear evals backlog"
  local before replicas
  before="$(evals_lag)"
  info "Evals lag before: ${before}"
  replicas="$("${K[@]}" get hpa evals -o jsonpath='{.spec.minReplicas}' 2>/dev/null || true)"
  replicas="${replicas:-2}"

  info "Scaling evals to 0 (HPA is paused while replicas is 0)..."
  "${K[@]}" scale deploy/evals --replicas=0 >/dev/null
  "${K[@]}" wait --for=delete pod -l app=evals --timeout=120s >/dev/null 2>&1 || true
  # Kafka needs a moment to drop the departed members before it allows a reset.
  local i
  for i in 1 2 3 4 5 6; do
    if "${K[@]}" exec tracewell-dual-role-0 -- /opt/kafka/bin/kafka-consumer-groups.sh \
      --bootstrap-server localhost:9092 --group evals --topic traces.raw \
      --reset-offsets --to-latest --execute >/dev/null 2>&1; then
      break
    fi
    sleep 5
  done

  info "Scaling evals back to ${replicas} (the HPA takes over from there)..."
  "${K[@]}" scale deploy/evals --replicas="$replicas" >/dev/null
  "${K[@]}" rollout status deploy/evals --timeout=180s >/dev/null
  info "Evals lag after: $(evals_lag)"
}

# Beat 6 needs the alerter to see the new traces right away. It evaluates 60s windows by each span's own
# start time, so a backlog from Beats 2-4 would be processed too late to count and the alert would never fire.
ALERTER_LAG_MAX="${ALERTER_LAG_MAX:-100}"    # lag (messages) at or below this counts as caught up

# Prints total consumer-group lag of `alerter` on traces.raw (an integer), or "?" if Kafka can't be read.
alerter_lag() {
  local out b
  for b in 0 1 2; do
    if out="$("${K[@]}" exec "tracewell-dual-role-${b}" -- /opt/kafka/bin/kafka-consumer-groups.sh \
      --bootstrap-server localhost:9092 --describe --group alerter 2>/dev/null)"; then
      printf '%s\n' "$out" | awk '$2=="traces.raw" && $6 ~ /^[0-9]+$/ {s+=$6; n++} END{ if (n) print s; else print "?" }'
      return
    fi
  done
  echo "?"
}

# Skips the alerter's backlog: scales it to 0 (a group must be inactive to be reset), moves the group to the
# end of traces.raw, then restores the replica count. Old messages could never fire a 60s alert anyway.
cmd_clear_alerter() {
  banner "Clear alerter backlog"
  local replicas b i done_reset=0
  info "Alerter lag before: $(alerter_lag)"
  replicas="$("${K[@]}" get deploy alerter -o jsonpath='{.spec.replicas}' 2>/dev/null || true)"
  replicas="${replicas:-1}"
  [ "$replicas" -gt 0 ] 2>/dev/null || replicas=1

  info "Scaling alerter to 0..."
  "${K[@]}" scale deploy/alerter --replicas=0 >/dev/null
  "${K[@]}" wait --for=delete pod -l app=alerter --timeout=120s >/dev/null 2>&1 || true
  # Kafka needs a moment to drop the departed member before it allows a reset.
  for i in 1 2 3 4 5 6; do
    for b in 0 1 2; do
      if "${K[@]}" exec "tracewell-dual-role-${b}" -- /opt/kafka/bin/kafka-consumer-groups.sh \
        --bootstrap-server localhost:9092 --group alerter --topic traces.raw \
        --reset-offsets --to-latest --execute >/dev/null 2>&1; then
        done_reset=1
        break 2
      fi
    done
    sleep 5
  done

  info "Scaling alerter back to ${replicas}..."
  "${K[@]}" scale deploy/alerter --replicas="$replicas" >/dev/null
  "${K[@]}" rollout status deploy/alerter --timeout=180s >/dev/null
  if [ "$done_reset" -ne 1 ]; then
    warn "Could not reset the alerter's offsets; the alert may not fire. Check the Kafka brokers."
  fi
  info "Alerter lag after: $(alerter_lag)"
}

# Beat 6 gate. Caught up -> continue. Backlog -> clear it automatically so nothing can stall on stage.
ensure_alerter_caught_up() {
  local lag
  lag="$(alerter_lag)"
  if [ "$lag" = "?" ]; then
    warn "Could not read the alerter's lag (are the Kafka brokers running?). Continuing anyway."
    return
  fi
  info "Alerter backlog: ${lag} messages (caught up is <= ${ALERTER_LAG_MAX})"
  if [ "$lag" -le "$ALERTER_LAG_MAX" ]; then
    return
  fi
  warn "The alerter is still working through earlier load, so it would see the new traces too late to alert."
  cmd_clear_alerter
}

# Beat 2 gate. Quiet -> continue. Backlog -> ask: wait for the drain, clear it, or skip.
ensure_evals_quiet() {
  local lag
  lag="$(evals_lag)"
  if [ "$lag" = "?" ]; then
    warn "Could not read evals lag (is tracewell-dual-role-0 running?). Continuing anyway."
    return
  fi
  info "Evals backlog: ${lag} messages (quiet is <= ${EVALS_LAG_MAX})"
  if [ "$lag" -le "$EVALS_LAG_MAX" ]; then
    return
  fi

  warn "The eval workers are still scoring earlier traces. That load slows the gateway."
  if [ "${EVALS_GATE:-auto}" != "ask" ]; then
    # Default: no prompt, so nothing can stall on stage. Skipping the scoring of old rehearsal traces is fine.
    cmd_clear_evals
    info "Letting the cluster settle for 20s..."
    sleep 20
    return
  fi
  local choice
  printf '%s[w]%sait for it to drain, %s[c]%slear it (skips scoring those traces), or %s[s]%skip this check? ' \
    "$BOLD" "$RESET" "$BOLD" "$RESET" "$BOLD" "$RESET"
  read -r choice
  case "${choice:-w}" in
    c|C) cmd_clear_evals ;;
    s|S) warn "Skipping the check; Beat 2 may fail its p95 threshold." ;;
    *)
      local waited=0
      while [ "$lag" != "?" ] && [ "$lag" -gt "$EVALS_LAG_MAX" ]; do
        if [ "$waited" -ge "$EVALS_WAIT_TIMEOUT" ]; then
          warn "Still ${lag} behind after ${EVALS_WAIT_TIMEOUT}s. Run './docs/demo.sh clear-evals' to skip the backlog."
          return
        fi
        printf '  lag %s ...\r' "$lag"
        sleep 10
        waited=$((waited + 10))
        lag="$(evals_lag)"
      done
      info "Evals caught up (lag ${lag})."
      ;;
  esac
}

cmd_preflight() {
  banner "Pre-flight Check"

  local missing=()
  for tool in kubectl k6 uv node npx jq curl; do
    if ! command -v "$tool" >/dev/null 2>&1; then
      missing+=("$tool")
    fi
  done
  if [ "${#missing[@]}" -gt 0 ]; then
    warn "Missing tools: ${missing[*]}"
    warn "Install on macOS with: brew install ${missing[*]}"
    exit 1
  fi
  info "All required CLI tools found (kubectl, k6, uv, node, npx, jq, curl)."

  local current_ctx
  current_ctx="$(kubectl config current-context 2>/dev/null || true)"
  if [ -n "${KUBE_CONTEXT:-}" ] && [ "$current_ctx" != "$KUBE_CONTEXT" ]; then
    warn "Active kubectl context is '${current_ctx}', switching to '${KUBE_CONTEXT}' so chaos-demo.sh targets EKS..."
    kubectl config use-context "$KUBE_CONTEXT"
  fi

  discover_urls
  ensure_ts_deps

  info "Cluster context : ${KUBE_CONTEXT:-default} (namespace: ${NS})"
  info "Gateway URL     : ${GATEWAY_URL}"
  info "Dashboard URL   : ${WEB_URL}"

  local web_code
  web_code="$(curl -s -o /dev/null -m 5 -w '%{http_code}' "${WEB_URL}/" || echo "000")"
  info "Dashboard HTTP  : ${web_code}"

  echo
  info "Pods & HPAs:"
  "${K[@]}" get hpa
  echo
  "${K[@]}" get pods --no-headers | grep -v -E 'Running|Completed' || info "All pods are Running or Completed."

  echo
  cue "Open these 4 browser tabs before starting:"
  printf '  1. Overview  : %s/demo\n' "$WEB_URL"
  printf '  2. Integrity : %s/integrity\n' "$WEB_URL"
  printf '  3. Alerts    : %s/alerts\n' "$WEB_URL"
  printf '  4. Grafana   : http://localhost:3300  (run in another tab: ./docs/demo.sh grafana)\n'
  echo
  cue "Open a second terminal pane for live pods + HPA:"
  printf '  ./docs/demo.sh watch\n'
}

beat_1() {
  discover_urls
  ensure_ts_deps
  banner "Beat 1: HTTP + gRPC Ingest, Async Evals, and Redis Cache"

  info "Sending 5 traces via Python SDK (HTTP)..."
  (cd sdk/python && TRACEWELL_HOST="$GATEWAY_URL" TRACEWELL_API_KEY=tw_dev_localkey \
    uv run python ../../examples/chatbot.py --fake --count 5)

  info "Sending 5 traces via TypeScript SDK (HTTP/2 gRPC)..."
  (cd examples && TRACEWELL_HOST="$GATEWAY_URL" TRACEWELL_API_KEY=tw_dev_localkey \
    npx tsx chatbot.ts --grpc --fake --count 5)

  info "Checking Redis query cache (first = MISS, second = HIT)..."
  local from_ts to_ts
  from_ts="$(date -u -v-1H +%Y-%m-%dT%H:%M:00Z)"
  to_ts="$(date -u +%Y-%m-%dT%H:%M:00Z)"
  printf '  Request 1: '
  curl -sI -H 'Authorization: Bearer tw_dev_localkey' \
    "${GATEWAY_URL}/v1/metrics?from=${from_ts}&to=${to_ts}&bucket=1m" | grep -i '^x-cache:' || true
  printf '  Request 2: '
  curl -sI -H 'Authorization: Bearer tw_dev_localkey' \
    "${GATEWAY_URL}/v1/metrics?from=${from_ts}&to=${to_ts}&bucket=1m" | grep -i '^x-cache:' || true

  echo
  cue "Open ${WEB_URL}/traces — show 10 new traces with latency, empty_completion, pii, and toxicity scores."
}

beat_2() {
  discover_urls
  banner "Beat 2: Noisy-Neighbor Rate Limiting & Tenant Isolation"

  ensure_evals_quiet

  # A short flood: the 429s and the untouched probe show up in 10s, and about 2k traces get through instead of
  # 6k, so far less eval/ClickHouse work lands on the same 3 nodes. The probe's limit is 1s, not 100 ms: on EKS
  # every 202 already waits for the Kafka acks=all ack (~40 ms median) plus the trip from this laptop, so what
  # this beat proves is "never throttled, never failed, still fast", not a 100 ms SLO (loopback only).
  info "Flooding proj_demo at 500 req/s (limit 200 req/s) while probing proj_dev at 10 req/s..."
  # k6 exits non-zero when a threshold trips. Under 'set -e' that would kill the whole demo, so don't let it.
  if ! k6 run -e BASE_URL="$GATEWAY_URL" -e SCENARIO=noisy_neighbor \
      -e FLOOD_DURATION="${BEAT2_FLOOD_DURATION:-10s}" -e PROBE_P95_MS="${BEAT2_PROBE_P95_MS:-1000}" \
      loadtest/k6.js; then
    warn "k6 reported a failed threshold (see the proj_dev lines above). Carrying on with the demo."
  fi

  info "Fetching a proj_demo trace ID to prove cross-tenant 404..."
  local demo_trace_id
  demo_trace_id="$(curl -s -H 'Authorization: Bearer tw_demo_otherkey' "${GATEWAY_URL}/v1/traces?limit=1" | jq -r '.traces[0].traceId // empty')"

  echo
  cue "In Grafana: point out the 429 spike on proj_demo while proj_dev stayed 100% 202 (0 failures, never throttled)."
  if [ -n "$demo_trace_id" ]; then
    cue "Open this proj_demo URL while signed in as proj_dev (expect HTTP 404):"
    printf '  %s/traces/%s\n' "$WEB_URL" "$demo_trace_id"
  else
    warn "Could not fetch a proj_demo trace ID from ${GATEWAY_URL}/v1/traces."
  fi
}

beat_3() {
  discover_urls
  banner "Beat 3: 12-Tenant Fan-Out Across 6 Partitions & HPA Scale-Out"

  info "Kafka traces.raw offsets BEFORE load:"
  "${K[@]}" exec tracewell-dual-role-0 -- \
    /opt/kafka/bin/kafka-get-offsets.sh --bootstrap-server localhost:9092 --topic traces.raw

  info "Running k6 fanout_load across 12 seeded tenants (2 per partition)..."
  k6 run -e BASE_URL="$GATEWAY_URL" -e SCENARIO=fanout_load loadtest/k6.js

  info "Kafka traces.raw offsets AFTER load:"
  "${K[@]}" exec tracewell-dual-role-0 -- \
    /opt/kafka/bin/kafka-get-offsets.sh --bootstrap-server localhost:9092 --topic traces.raw

  info "HPA status AFTER fanout_load:"
  "${K[@]}" get hpa

  echo
  cue "In Pane 2 (./docs/demo.sh watch): show ingest and evals HPA scaling up."
  cue "In Grafana: show consumer-group lag rise under load and drain back to 0."
}

# Runs Beat 3 in the background so you can talk through Beat 2's results while its load runs. Start it only
# after Beat 2's flood has finished (running them together muddies Beat 2 and its evals-backlog gate would
# clear Beat 3's backlog). Skip Beat 3 in the main run with "s" at its prompt.
cmd_bg3() {
  if [ -f "$BG3_PID" ] && kill -0 "$(cat "$BG3_PID")" 2>/dev/null; then
    warn "Beat 3 is already running in the background (pid $(cat "$BG3_PID")). Follow it with: tail -f ${BG3_LOG}"
    return 1
  fi
  nohup "$SELF" 3 >"$BG3_LOG" 2>&1 &
  echo $! >"$BG3_PID"
  info "Beat 3 started in the background (pid $!). Log: ${BG3_LOG}"
  info "Watch the HPAs in Pane 2. Show the before/after offsets with: ./docs/demo.sh bg3-log"
}

cmd_bg3_log() {
  if [ ! -f "$BG3_LOG" ]; then
    warn "No background Beat 3 log yet. Start it with: ./docs/demo.sh bg3"
    return 1
  fi
  if [ -f "$BG3_PID" ] && kill -0 "$(cat "$BG3_PID")" 2>/dev/null; then
    info "Beat 3 is still running. Showing the log so far:"
  else
    info "Beat 3 has finished. Log:"
  fi
  cat "$BG3_LOG"
}

beat_4() {
  discover_urls
  banner "Beat 4: Chaos Test (Kill Kafka Broker, ClickHouse Replica & Redis Mid-Load)"

  warn "Reminder: do NOT refresh the dashboard while Redis is killed (demo mode auto-re-signs in afterward)."
  info "Running deploy/scripts/chaos-demo.sh (500 tagged traces)..."
  BASE_URL="$GATEWAY_URL" NS="$NS" bash deploy/scripts/chaos-demo.sh

  echo
  cue "Point out the exit-0 summary: 500/500 stored in ClickHouse FINAL, 0 replica drift, ingest_rate_limit_errors_total > 0, cluster-proof passed."
}

beat_5() {
  discover_urls
  banner "Beat 5: Provable Completeness & DLQ Replay"

  info "Injecting 5-batch sequence with batch #3 sent to traces.dlq..."
  "${K[@]}" exec deploy/writer -- /dlq-replay inject-demo-gap

  echo
  cue "Open ${WEB_URL}/integrity and click Refresh — show Open gaps: 1, DLQ messages: 1, and red #3 badge."
  pause "Press Enter once you've shown the gap to inspect and replay the DLQ..."

  info "Inspecting traces.dlq..."
  "${K[@]}" exec deploy/writer -- /dlq-replay inspect

  info "Replaying traces.dlq..."
  "${K[@]}" exec deploy/writer -- /dlq-replay replay

  echo
  cue "Click Refresh on ${WEB_URL}/integrity — show Open gaps: 0, DLQ messages: 0, green contiguous badge."
}

beat_6() {
  discover_urls
  banner "Beat 6: Sliding-Window Cost Alert & Slack Deep Link"

  ensure_alerter_caught_up

  cue "In ${WEB_URL}/alerts, confirm a cost_usd rule is enabled (threshold 0, window 60s, cooldown 60s, channel slack) and wait ~30s for alerter reload."
  pause "Press Enter once the rule is enabled to send 2 traces..."

  info "Sending 2 traces via Python SDK to trigger the cost_usd rule..."
  (cd sdk/python && TRACEWELL_HOST="$GATEWAY_URL" TRACEWELL_API_KEY=tw_dev_localkey \
    uv run python ../../examples/chatbot.py --fake --count 2)

  echo
  cue "Watch Slack (~10-40s) for the alert, click its deep link into ${WEB_URL}/traces?from=...&to=..., and check alert history in ${WEB_URL}/alerts."
}

quick_hold() {
  local secs="$1"
  local label="$2"
  if [ "${QUICK_MODE:-auto}" = "pause" ]; then
    pause "${label} — Press Enter to continue..."
    return
  fi
  if [ "$secs" -le 0 ] 2>/dev/null; then
    return
  fi
  local r
  for ((r = secs; r > 0; r--)); do
    printf '\r%s[NEXT IN %2ds]%s %s   ' "$CYAN" "$r" "$RESET" "$label"
    sleep 1
  done
  printf '\r\033[K'
}

cmd_quick_prep() {
  cmd_preflight
  banner "Quick Demo Prep (Run Before Pressing Record)"
  ensure_evals_quiet
  ensure_alerter_caught_up

  echo
  cue "Pre-recording checklist (do these before hitting Record):"
  printf '  1. Open %s/demo (auto signs in), then keep tabs ready: /traces, /integrity, /alerts + Slack.\n' "$WEB_URL"
  printf '  2. In %s/alerts, enable a cost_usd rule (threshold 0, window 60s, cooldown 60s, channel slack) and wait ~30s once for reload.\n' "$WEB_URL"
  printf '  3. Press Record and run: ./docs/demo.sh quick   (or QUICK_MODE=pause ./docs/demo.sh quick)\n'
}

cmd_quick() {
  local t0=$SECONDS
  discover_urls
  ensure_ts_deps

  banner "60s Business Demo: Step 1/4 — Live Ingest, Evals & Cache"
  info "Sending 3 Python HTTP + 3 TypeScript gRPC traces in parallel (also primes the Slack cost alert)..."
  local py_pid ts_pid py_rc=0 ts_rc=0
  (cd sdk/python && TRACEWELL_HOST="$GATEWAY_URL" TRACEWELL_API_KEY=tw_dev_localkey \
    uv run python ../../examples/chatbot.py --fake --count 3) &
  py_pid=$!
  (cd examples && TRACEWELL_HOST="$GATEWAY_URL" TRACEWELL_API_KEY=tw_dev_localkey \
    npx tsx chatbot.ts --grpc --fake --count 3) &
  ts_pid=$!
  wait "$py_pid" || py_rc=$?
  wait "$ts_pid" || ts_rc=$?
  if [ "$py_rc" -ne 0 ] || [ "$ts_rc" -ne 0 ]; then
    warn "Ingest exited non-zero (python=${py_rc}, ts=${ts_rc}); continuing demo."
  fi

  local from_ts to_ts
  from_ts="$(date -u -v-1H +%Y-%m-%dT%H:%M:00Z)"
  to_ts="$(date -u +%Y-%m-%dT%H:%M:00Z)"
  printf '  Redis cache check -> Req 1: '
  curl -sI -H 'Authorization: Bearer tw_dev_localkey' \
    "${GATEWAY_URL}/v1/metrics?from=${from_ts}&to=${to_ts}&bucket=1m" | grep -i '^x-cache:' | tr -d '\r' || echo "n/a"
  printf '  Redis cache check -> Req 2: '
  curl -sI -H 'Authorization: Bearer tw_dev_localkey' \
    "${GATEWAY_URL}/v1/metrics?from=${from_ts}&to=${to_ts}&bucket=1m" | grep -i '^x-cache:' | tr -d '\r' || echo "n/a"

  cue "Show ${WEB_URL}/traces — 6 new traces with cost, latency, PII & toxicity scores."
  quick_hold "${QUICK_HOLD_TRACES:-4}" "Show /traces before noisy-neighbor burst"

  banner "60s Business Demo: Step 2/4 — Noisy-Neighbor Protection & Tenant Isolation"
  info "5s burst: proj_demo floods 500 req/s (cap 200 -> 429s) while proj_dev probes 10 req/s (100% 202)..."
  if ! k6 run --quiet --no-usage-report -e BASE_URL="$GATEWAY_URL" -e SCENARIO=noisy_neighbor \
      -e FLOOD_DURATION="${QUICK_FLOOD_DURATION:-5s}" -e PROBE_P95_MS="${BEAT2_PROBE_P95_MS:-1000}" \
      loadtest/k6.js; then
    warn "k6 reported a failed threshold; continuing demo."
  fi

  local demo_trace_id cross_code
  demo_trace_id="$(curl -s -H 'Authorization: Bearer tw_demo_otherkey' "${GATEWAY_URL}/v1/traces?limit=1" | jq -r '.traces[0].traceId // empty')"
  if [ -n "$demo_trace_id" ]; then
    cross_code="$(curl -s -o /dev/null -w '%{http_code}' -H 'Authorization: Bearer tw_dev_localkey' "${GATEWAY_URL}/v1/traces/${demo_trace_id}" || echo "000")"
    info "Cross-tenant isolation check (proj_dev -> proj_demo trace ${demo_trace_id}): HTTP ${cross_code}"
    cue "Browser proof URL (returns 404 as proj_dev): ${WEB_URL}/traces/${demo_trace_id}"
  else
    warn "Could not fetch a proj_demo trace ID from ${GATEWAY_URL}/v1/traces."
  fi

  banner "60s Business Demo: Step 3/4 — Provable Completeness & DLQ Replay"
  info "Injecting 5-batch sequence with batch #3 routed to traces.dlq..."
  "${K[@]}" exec deploy/writer -- /dlq-replay inject-demo-gap
  cue "Refresh ${WEB_URL}/integrity — Open gaps: 1, DLQ: 1, red #3 badge."
  quick_hold "${QUICK_HOLD_GAP:-8}" "Show red #3 gap on /integrity before DLQ replay"

  info "Replaying traces.dlq..."
  "${K[@]}" exec deploy/writer -- /dlq-replay replay
  cue "Refresh ${WEB_URL}/integrity — Open gaps: 0, DLQ: 0, green contiguous."

  banner "60s Business Demo: Step 4/4 — Real-Time Slack Cost Alert"
  cue "Show Slack alert (triggered by Step 1's traces) and click its deep link into ${WEB_URL}/traces, or check ${WEB_URL}/alerts."
  info "60s demo script finished in $((SECONDS - t0))s."
}

run_all() {
  cmd_preflight
  pause "Press Enter to start Beat 1..."
  beat_1
  pause "Press Enter to start Beat 2..."
  beat_2
  if pause_skippable "Press Enter to start Beat 3 (or type s + Enter to skip it if you already ran ./docs/demo.sh bg3)..."; then
    beat_3
  else
    info "Skipped Beat 3. Its output is in ${BG3_LOG} (./docs/demo.sh bg3-log)."
  fi
  pause "Press Enter to start Beat 4..."
  beat_4
  pause "Press Enter to start Beat 5..."
  beat_5
  pause "Press Enter to start Beat 6..."
  beat_6
  banner "Demo Complete! Remember to run: bash deploy/eks/down.sh after class."
}

case "${1:-all}" in
  all)       start_logging all; run_all ;;
  quick-prep) start_logging quick-prep; cmd_quick_prep ;;
  quick)     start_logging quick; cmd_quick ;;
  preflight) start_logging preflight; cmd_preflight ;;
  grafana)   cmd_grafana ;;
  watch)     cmd_watch ;;
  evals-lag) info "Evals lag on traces.raw: $(evals_lag)" ;;
  clear-evals) cmd_clear_evals ;;
  alerter-lag) info "Alerter lag on traces.raw: $(alerter_lag)" ;;
  clear-alerter) cmd_clear_alerter ;;
  bg3)     cmd_bg3 ;;
  bg3-log)   cmd_bg3_log ;;
  1)         start_logging 1; beat_1 ;;
  2)         start_logging 2; beat_2 ;;
  3)         start_logging 3; beat_3 ;;
  4)         start_logging 4; beat_4 ;;
  5)         start_logging 5; beat_5 ;;
  6)         start_logging 6; beat_6 ;;
  -h|--help)
    sed -n '2,18p' "$0"
    ;;
  *)
    echo "Usage: $0 [all|quick-prep|quick|preflight|grafana|watch|evals-lag|clear-evals|alerter-lag|clear-alerter|bg3|bg3-log|1|2|3|4|5|6]" >&2
    exit 1
    ;;
esac
