# Tracewell Demo Runbook

6 beats, about 8 minutes on AWS EKS (or `kind` locally).

## Recommended: use the interactive runner (`docs/demo.sh`)

On Robbie's Mac (the machine with EKS `kubectl` access), open 3 terminal panes from the repo root:

```bash
./docs/demo.sh grafana    # Pane 1: tunnels to Grafana running inside EKS -> http://localhost:3300
./docs/demo.sh watch      # Pane 2: live pods + HPA loop (every 2s)
./docs/demo.sh            # Pane 3: preflight + interactive Beats 1..6 (or ./docs/demo.sh 1..6)
```

`docs/demo.sh` auto-discovers `GATEWAY_URL` and `WEB_URL` from `kubectl`, checks tools/deps, and pauses before each beat.

## Manual env vars (if running commands by hand)

```bash
export GATEWAY_URL="http://<gateway-nlb-host>:8080"   # kind/compose: http://localhost:8080
export WEB_URL="http://<web-nlb-host>"                # EKS uses port 80; kind/compose: http://localhost:3000
export GRAFANA_URL="http://localhost:3300"            # kubectl -n tracewell port-forward svc/grafana 3300:3000
export NS="tracewell"
```

## Pre-flight (5 min before demo)

1. Confirm pods, PVCs, and HPAs are healthy:
   ```bash
   kubectl -n "$NS" get pods,pvc,hpa
   ```
2. Open 4 browser tabs:
   - `$WEB_URL/demo`, which signs in as `dev@tracewell.local` automatically (project `proj_dev`) and opens `/overview`
   - `$WEB_URL/integrity`
   - `$WEB_URL/alerts`
   - `$GRAFANA_URL` (Tracewell dashboard, last 15m, 5s auto-refresh)
3. Keep 2 terminal panes ready: Pane 1 for commands, Pane 2 running `watch -n 2 "kubectl -n $NS get pods,hpa"`.

---

## Beat 1: HTTP + gRPC ingest, async evals, and Redis cache (Eugene + Lucas)

Send 5 traces via Python HTTP and 5 via TypeScript gRPC through Envoy:

```bash
(cd sdk/python && TRACEWELL_HOST="$GATEWAY_URL" TRACEWELL_API_KEY=tw_dev_localkey \
  uv run python ../../examples/chatbot.py --fake --count 5)

(cd examples && TRACEWELL_HOST="$GATEWAY_URL" TRACEWELL_API_KEY=tw_dev_localkey \
  npx tsx chatbot.ts --grpc --fake --count 5)
```

Verify cache miss then hit through Envoy:

```bash
FROM=$(date -u -v-1H +%Y-%m-%dT%H:%M:00Z)
TO=$(date -u +%Y-%m-%dT%H:%M:00Z)
curl -sI -H 'Authorization: Bearer tw_dev_localkey' "$GATEWAY_URL/v1/metrics?from=$FROM&to=$TO&bucket=1m" | grep -i x-cache
curl -sI -H 'Authorization: Bearer tw_dev_localkey' "$GATEWAY_URL/v1/metrics?from=$FROM&to=$TO&bucket=1m" | grep -i x-cache
```

Expected:
- 10 new traces appear in `$WEB_URL/traces` within ~2s with `latency`, `empty_completion`, `pii`, `toxicity` (and `llm_judge` if key is set) scores.
- First `curl` prints `x-cache: MISS`, second prints `x-cache: HIT`.

---

## Beat 2: Noisy-neighbor rate limiting and tenant isolation (Eugene + Lucas)

Flood `proj_demo` at 500 req/s (over the 200 req/s per-project limit) while probing `proj_dev` at 10 req/s:

```bash
k6 run -e BASE_URL="$GATEWAY_URL" -e SCENARIO=noisy_neighbor loadtest/k6.js
```

Expected:
- `proj_demo` receives `429` responses (visible in k6 output and Grafana).
- `proj_dev` stays 100% `202` with p95 latency under 100 ms.
- Grab any `proj_demo` trace ID (`curl -s -H 'Authorization: Bearer tw_demo_otherkey' "$GATEWAY_URL/v1/traces?limit=1" | jq -r '.traces[0].traceId'`) and open `$WEB_URL/traces/<id>` while logged in as `dev@tracewell.local` -> returns HTTP `404`.

---

## Beat 3: 12-tenant fan-out across 6 partitions and HPA scale-out (Robbie + Rosnita)

Check starting offsets across all 6 `traces.raw` partitions, then run `fanout_load`:

```bash
kubectl -n "$NS" exec tracewell-dual-role-0 -- \
  /opt/kafka/bin/kafka-get-offsets.sh --bootstrap-server localhost:9092 --topic traces.raw

k6 run -e BASE_URL="$GATEWAY_URL" -e SCENARIO=fanout_load loadtest/k6.js
```

Re-run `kafka-get-offsets.sh` after load finishes.

Expected:
- All 6 partitions advance evenly (2 seeded load tenants per partition).
- Pane 2 shows `kubectl get hpa` scaling `ingest` and `evals` replicas up as CPU rises.
- Grafana shows consumer lag rise under load and drain back to `0`.

---

## Beat 4: Chaos test (kill Kafka broker, ClickHouse replica, and Redis mid-load) (Robbie)

Run the chaos script against 500 tagged traces:

```bash
BASE_URL="$GATEWAY_URL" bash deploy/scripts/chaos-demo.sh
```

Timeline inside the script:
- `t=3s`: deletes 1 Kafka broker (`tracewell-dual-role-1`, RF=3 failover).
- `t=8s`: deletes 1 ClickHouse replica (`chi-tracewell-tracewell-1-1-0`).
- `t=13s`: deletes `redis` (`ingest-svc` fails open and increments `ingest_rate_limit_errors_total`; `query-svc` serves directly from ClickHouse).

Expected:
- Script exits `0`: `500/500` traces stored in ClickHouse (`FINAL`), zero replica drift, `ingest_rate_limit_errors_total > 0`, and `deploy/scripts/cluster-proof.sh` passes.

---

## Beat 5: Provable completeness and DLQ replay (Lucas + Eugene)

Inject a 5-batch sequence where batches 1, 2, 4, 5 go to `traces.raw` and batch 3 goes to `traces.dlq`:

```bash
kubectl -n "$NS" exec deploy/writer -- /dlq-replay inject-demo-gap
```

1. Open `$WEB_URL/integrity` and click **Refresh**.
   - Expected: `Open gaps: 1`, `DLQ messages: 1`, and a red `#3` badge on the injected SDK instance.
2. Inspect and replay the DLQ:
   ```bash
   kubectl -n "$NS" exec deploy/writer -- /dlq-replay inspect
   kubectl -n "$NS" exec deploy/writer -- /dlq-replay replay
   ```
3. Click **Refresh** on `$WEB_URL/integrity`.
   - Expected: `Open gaps: 0`, `DLQ messages: 0`, badge turns green `contiguous`, and ClickHouse `FINAL` keeps zero duplicate rows.

---

## Beat 6: Sliding-window cost alert and Slack deep link (Rosnita + Eugene)

1. In `$WEB_URL/alerts`, create (or enable) a `cost_usd` rule with threshold `0`, window `60s`, cooldown `60s`, channel `slack`, and the team Slack webhook URL.
2. Wait ~30s for `alerter` to reload Postgres rules, then send 2 traces:
   ```bash
   (cd sdk/python && TRACEWELL_HOST="$GATEWAY_URL" TRACEWELL_API_KEY=tw_dev_localkey \
     uv run python ../../examples/chatbot.py --fake --count 2)
   ```

Expected:
- Slack message arrives within ~40s (`alerter` evaluates every 10s).
- Clicking the link opens `$WEB_URL/traces?from=...&to=...` filtered to the firing window.
- The fired event appears in `$WEB_URL/alerts` under alert history.

---

## Post-demo teardown (Robbie, right after Monday class)

```bash
bash deploy/eks/down.sh
```

Verify zero lingering EC2 nodes, NLBs, or EBS volumes in the AWS console.
