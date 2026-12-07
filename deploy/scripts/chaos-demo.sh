#!/usr/bin/env bash
# Chaos demo (beat 5): kill a Kafka broker, a ClickHouse replica and Redis while traces are being sent, then
# prove nothing was lost. Runs on the cluster kubectl points at (kind or EKS).
#
#   t=0s    start sending CHAOS_TRACES tagged traces through the gateway at about CHAOS_RPS per second
#   t=3s    delete 1 Kafka broker pod        -> producers and consumers fail over to the other brokers (RF=3)
#   t=8s    delete 1 ClickHouse replica pod  -> inserts go to that shard's other replica
#   t=13s   delete the Redis pod             -> ingest can't count requests, so it must let them through
#           Side effects on the dashboard (this script never calls query-svc, so its result is unaffected):
#           query-svc's /readyz pings Redis, so it can go unready for a few seconds, and the dashboard's
#           login sessions are kept only in Redis, which has no persistence, so expect to log in again.
#           Don't reload the dashboard while this runs.
# Clients retry like the SDKs do (429 and 5xx: back off and resend the SAME batch), so a retry is a
# duplicate message; the writer's dedupe and ReplacingMergeTree turn it back into one row.
#
# Then it checks, and exits 0 only if all of these hold:
#   1. every trace was accepted (202) by ingest
#   2. count() == CHAOS_TRACES in tracewell.traces FINAL for this run's tag (no loss, no duplicates)
#   3. the replicas of every shard hold the same rows for this run (no replica drift)
#   4. ingest_rate_limit_errors_total went up (ingest failed open while Redis was down, instead of dropping)
#   5. deploy/scripts/cluster-proof.sh still passes (sharding and replication are intact)
#
# Needs: kubectl (pointing at the cluster), curl, awk, od. The cluster from deploy/kind/up.sh or
# deploy/eks/up.sh, with the gateway reachable at BASE_URL and the load/dev keys seeded.
#
#   BASE_URL=http://localhost:8080   the gateway. On EKS: http://<gateway NLB hostname>:8080
#   API_KEY=tw_dev_localkey          PROJECT_ID=proj_dev (must be the key's project)
#   CHAOS_TRACES=500  CHAOS_RPS=20   how many traces, and about how fast (20/s => ~25s of sending)
#   NS=tracewell  CH_POD=chi-tracewell-tracewell-0-0-0   (used for queries; it is never one of the pods killed)
#   KAFKA_POD=tracewell-dual-role-1  CH_KILL_POD=chi-tracewell-tracewell-1-1-0
#   RECOVER_TIMEOUT=360  DRAIN_TIMEOUT=180   seconds to wait for pods to come back / for the writer to catch up
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
BASE_URL="${BASE_URL:-http://localhost:8080}"
BASE_URL="${BASE_URL%/}"
API_KEY="${API_KEY:-tw_dev_localkey}"
PROJECT_ID="${PROJECT_ID:-proj_dev}"
TOTAL="${CHAOS_TRACES:-500}"
RPS="${CHAOS_RPS:-20}"
NS="${NS:-tracewell}"
CH_POD="${CH_POD:-chi-tracewell-tracewell-0-0-0}"
KAFKA_POD="${KAFKA_POD:-tracewell-dual-role-1}"
CH_KILL_POD="${CH_KILL_POD:-chi-tracewell-tracewell-1-1-0}"
RECOVER_TIMEOUT="${RECOVER_TIMEOUT:-360}"
DRAIN_TIMEOUT="${DRAIN_TIMEOUT:-180}"
WORKERS=10

for t in kubectl curl awk od; do
  command -v "$t" >/dev/null 2>&1 || { echo "missing tool: $t" >&2; exit 1; }
done
K="kubectl -n $NS"

step() { printf '\n==> %s\n' "$*"; }
q() { $K exec "$CH_POD" -- clickhouse-client -u tracewell --password tracewell --format TSV -q "$1"; }

# One id per run. TAG marks this run's traces, so the count ignores every other trace in the project.
RUN24="$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')"
TAG="chaos-${RUN24:0:8}"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

step "Preflight (context: $(kubectl config current-context))"
for pod in "$KAFKA_POD" "$CH_POD" "$CH_KILL_POD"; do
  $K get pod "$pod" >/dev/null 2>&1 || { echo "pod $pod not found in namespace $NS (override with KAFKA_POD / CH_POD / CH_KILL_POD)" >&2; exit 1; }
done
[ -n "$($K get pods -l app=redis -o name)" ] || { echo "no redis pod (label app=redis) in namespace $NS" >&2; exit 1; }
[ -n "$($K get pods -l app=ingest -o name)" ] || { echo "no ingest pods (label app=ingest) in namespace $NS" >&2; exit 1; }
echo "run tag: $TAG   traces: $TOTAL   gateway: $BASE_URL   project: $PROJECT_ID"

# ---- helpers ---------------------------------------------------------------------------------------------

# "<pod> <ingest_rate_limit_errors_total>" for every ingest pod. The counter lives in each pod, so it is
# compared per pod before and after, not summed (the HPA may add or remove pods during the run).
ingest_errors() {
  local pod v
  for pod in $($K get pods -l app=ingest -o name); do
    v="$($K exec "$pod" -- wget -qO- http://127.0.0.1:8081/metrics 2>/dev/null \
         | awk '/^ingest_rate_limit_errors_total/ { print $2; f = 1 } END { if (!f) print 0 }' || true)"
    echo "${pod#pod/} ${v:-0}"
  done
}

# "<uid> <ready>" for the pods that match the given `kubectl get pods` arguments.
pod_states() {
  $K get pods "$@" -o jsonpath='{range .items[*]}{.metadata.uid} {.status.containerStatuses[0].ready}{"\n"}{end}' 2>/dev/null || true
}

# Waits until the pod(s) with the old uid are gone and a replacement is Ready.
wait_replaced() { # <old uid> <kubectl get pods args...>
  local old="$1"; shift
  local deadline=$((SECONDS + RECOVER_TIMEOUT)) states
  while [ "$SECONDS" -lt "$deadline" ]; do
    states="$(pod_states "$@")"
    # Every line must end in "true": a pod that has no container status yet prints an empty ready field.
    if [ -n "$states" ] && ! grep -q "^$old " <<<"$states" && ! grep -qv ' true$' <<<"$states"; then return 0; fi
    sleep 3
  done
  return 1
}

# ---- the traffic -----------------------------------------------------------------------------------------

# Body i is written once and resent unchanged on a retry: the same start_time and trace_id is what lets
# ClickHouse's ReplacingMergeTree collapse a duplicate into one row.
make_body() { # <i>
  local i="$1" now tid sid
  now="$(date -u +%Y-%m-%dT%H:%M:%S.000000Z)"
  tid="$(printf '%s%08x' "$RUN24" "$i")"                # 32 hex
  sid="$(printf '%s%08x' "${RUN24:0:8}" "$i")"          # 16 hex
  cat > "$WORK/body-$i.json" <<JSON
{"idempotencyKey":"$TAG:$i","sdkInstanceId":"${RUN24}00000000","batchSeq":"$i","traces":[{"traceId":"$tid","sessionId":"chaos","userId":"chaos","name":"chaos demo","tags":["chaos-demo","$TAG"],"startTime":"$now","endTime":"$now","spans":[{"spanId":"$sid","traceId":"$tid","parentSpanId":"","name":"chaos.step","kind":"SPAN_KIND_CHAIN","startTime":"$now","endTime":"$now","status":"STATUS_OK","metadata":{}}]}]}
JSON
}

send_one() { # <i>: retries 429/5xx/network errors like the SDKs do; 400/401/413 are final
  local i="$1" code attempt delay=0.5
  make_body "$i"
  for attempt in 1 2 3 4 5 6 7 8; do
    code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 -X POST "$BASE_URL/v1/ingest" \
              -H 'Content-Type: application/json' -H "Authorization: Bearer $API_KEY" \
              --data-binary "@$WORK/body-$i.json" 2>/dev/null || true)"
    case "$code" in
      202) echo "202 $attempt" > "$WORK/result-$i"; sleep "$PACE"; return 0 ;;
      400|401|413) echo "$code $attempt" > "$WORK/result-$i"; return 0 ;;
    esac
    sleep "$delay"
    [ "$delay" = "4" ] || delay="$(awk -v d="$delay" 'BEGIN { d *= 2; if (d > 4) d = 4; print d }')"
  done
  echo "${code:-000} 8" > "$WORK/result-$i"
}
PACE="$(awk -v w="$WORKERS" -v r="$RPS" 'BEGIN { printf "%.3f", w / r }')" # each worker waits this after a success
export -f make_body send_one
export WORK RUN24 TAG BASE_URL API_KEY PACE

# ---- the chaos -------------------------------------------------------------------------------------------

chaos() {
  sleep 3
  $K get pod "$KAFKA_POD" -o jsonpath='{.metadata.uid}' > "$WORK/uid-kafka"
  echo "[t+3s]  deleting Kafka broker $KAFKA_POD"
  $K delete pod "$KAFKA_POD" --wait=false >/dev/null

  sleep 5
  $K get pod "$CH_KILL_POD" -o jsonpath='{.metadata.uid}' > "$WORK/uid-ch"
  echo "[t+8s]  deleting ClickHouse replica $CH_KILL_POD"
  $K delete pod "$CH_KILL_POD" --wait=false >/dev/null

  sleep 5
  $K get pods -l app=redis -o jsonpath='{.items[0].metadata.uid}' > "$WORK/uid-redis"
  echo "[t+13s] deleting redis (query-svc goes briefly unready and dashboard sessions are probably lost)"
  $K delete pod -l app=redis --wait=false >/dev/null
}

step "Baseline: ingest_rate_limit_errors_total per ingest pod"
ingest_errors | tee "$WORK/errors-before"

step "Sending $TOTAL traces (~$((TOTAL / RPS))s) while deleting a broker, a replica and redis"
chaos &
CHAOS_PID=$!
seq 1 "$TOTAL" | xargs -P "$WORKERS" -I{} bash -c 'send_one "$1"' _ {}
wait "$CHAOS_PID"

accepted=0; rejected=0; retried=0
for i in $(seq 1 "$TOTAL"); do
  read -r code attempts < "$WORK/result-$i" 2>/dev/null || { code=none; attempts=0; }
  if [ "$code" = 202 ]; then accepted=$((accepted + 1)); [ "$attempts" -gt 1 ] && retried=$((retried + 1)); else rejected=$((rejected + 1)); fi
done
echo "ingest accepted $accepted of $TOTAL ($retried needed at least one retry, $rejected never got a 202)"

step "Ingest fail-open evidence (while Redis was down)"
ingest_errors > "$WORK/errors-after"
cat "$WORK/errors-after"
# Sum of increases per pod. A pod that is new since the baseline counts from 0; a pod that is gone is ignored.
errors_delta="$(awk 'NR == FNR { b[$1] = $2; next } { d += $2 - (($1 in b) ? b[$1] : 0) } END { print d + 0 }' \
                  "$WORK/errors-before" "$WORK/errors-after")"
echo "ingest_rate_limit_errors_total increased by $errors_delta"

step "Waiting for the killed pods to be replaced and Ready (up to ${RECOVER_TIMEOUT}s each)"
recovered=1
wait_replaced "$(cat "$WORK/uid-kafka")" --field-selector "metadata.name=$KAFKA_POD" && echo "kafka broker $KAFKA_POD: back" || { echo "kafka broker $KAFKA_POD: NOT back"; recovered=0; }
wait_replaced "$(cat "$WORK/uid-ch")" --field-selector "metadata.name=$CH_KILL_POD" && echo "clickhouse $CH_KILL_POD: back" || { echo "clickhouse $CH_KILL_POD: NOT back"; recovered=0; }
wait_replaced "$(cat "$WORK/uid-redis")" -l app=redis && echo "redis: back" || { echo "redis: NOT back"; recovered=0; }

step "Waiting for the writer to store everything (up to ${DRAIN_TIMEOUT}s)"
WHERE="project_id = '$PROJECT_ID' AND has(tags, '$TAG')"
stored=0
deadline=$((SECONDS + DRAIN_TIMEOUT))
while :; do
  stored="$(q "SELECT count() FROM tracewell.traces FINAL WHERE $WHERE" 2>/dev/null || echo 0)"
  echo "  stored: $stored / $TOTAL"
  [ "$stored" = "$TOTAL" ] && break
  [ "$SECONDS" -ge "$deadline" ] && break
  sleep 5
done
raw="$(q "SELECT count() FROM tracewell.traces WHERE $WHERE" 2>/dev/null || echo '?')"
echo "rows without FINAL: $raw (more than $TOTAL just means duplicates not merged yet, FINAL collapses them)"

step "Replica drift for this run's rows"
q "SYSTEM SYNC REPLICA ON CLUSTER tracewell tracewell.traces_local" >/dev/null 2>&1 || true
q "SELECT getMacro('shard') AS shard, hostName() AS pod, count() AS rows
   FROM clusterAllReplicas('tracewell', tracewell.traces_local)
   WHERE $WHERE GROUP BY shard, pod ORDER BY shard, pod" | column -t || true
drift="$(q "SELECT count() FROM (
              SELECT shard, uniqExact(c) AS distinct_counts
              FROM (SELECT getMacro('shard') AS shard, hostName() AS h, count() AS c
                    FROM clusterAllReplicas('tracewell', tracewell.traces_local)
                    WHERE $WHERE GROUP BY shard, h)
              GROUP BY shard HAVING distinct_counts > 1)" 2>/dev/null || echo '?')"
echo "shards whose replicas disagree: $drift"

step "cluster-proof.sh"
if NS="$NS" CH_POD="$CH_POD" bash "$HERE/cluster-proof.sh"; then proof=pass; else proof=fail; fi

# ---- verdict ---------------------------------------------------------------------------------------------

failed=0
verdict() { # <ok: 0|1> <label> <detail>
  if [ "$1" = 1 ]; then printf '  PASS  %-46s %s\n' "$2" "$3"; else printf '  FAIL  %-46s %s\n' "$2" "$3"; failed=1; fi
}
step "Result"
verdict "$([ "$accepted" = "$TOTAL" ] && echo 1 || echo 0)" "all traces accepted by ingest" "$accepted / $TOTAL"
verdict "$([ "$stored" = "$TOTAL" ] && echo 1 || echo 0)" "count() FINAL == $TOTAL in tracewell.traces" "$stored"
verdict "$([ "$drift" = 0 ] && echo 1 || echo 0)" "no replica drift" "$drift shard(s) disagree"
verdict "$(awk -v d="$errors_delta" 'BEGIN { print (d > 0) ? 1 : 0 }')" "ingest failed open (rate limit errors > 0)" "+$errors_delta"
verdict "$([ "$recovered" = 1 ] && echo 1 || echo 0)" "broker, replica and redis all came back" ""
verdict "$([ "$proof" = pass ] && echo 1 || echo 0)" "cluster-proof.sh" "$proof"

if [ "$failed" = 0 ]; then
  echo; echo "PASS: $TOTAL/$TOTAL traces survived losing a broker, a ClickHouse replica and Redis."
  exit 0
fi
echo
echo "FAIL. If stored < $TOTAL, look for dead-lettered messages (retries exhausted): the writer's dlq-replay tool,"
echo "  kubectl -n $NS exec deploy/writer -- /dlq-replay inspect"
exit 1
