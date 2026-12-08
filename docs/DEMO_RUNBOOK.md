# Tracewell Demo Runbook

> For the 60-second recorded version (under the 90-second cap), use [docs/DEMO_60S.md](DEMO_60S.md) with `./docs/demo.sh quick-prep` and `./docs/demo.sh quick`.

6 beats (~8 minutes) on AWS EKS, driven by [docs/demo.sh](demo.sh) from Robbie's Mac (the machine with EKS `kubectl` access). Every Tracewell service runs on AWS EKS; the Mac only sends client traffic to the public Gateway NLB and runs `kubectl` against the EKS control plane.

## 5 minutes before the demo

1. Pull the branch and run preflight:
   ```bash
   ./docs/demo.sh preflight
   ```
   This checks CLI tools (`kubectl`, `k6`, `uv`, `node`, `npx`, `jq`, `curl`), installs TypeScript SDK dependencies if missing, switches `kubectl` to `tracewell-eks`, verifies pods and HPAs are healthy, and prints the exact EKS URLs.
2. Open 3 terminal panes from the repo root:
   ```bash
   ./docs/demo.sh grafana    # Pane 1: tunnels Grafana from EKS to http://localhost:3300 (admin / tracewell)
   ./docs/demo.sh watch      # Pane 2: refreshes pods and HPA every 2s
   ./docs/demo.sh            # Pane 3: runs preflight, then pauses before each beat (or jump via ./docs/demo.sh 1..6)
   ```
3. Open 4 browser tabs using the URLs printed by `preflight`:
   - `<WEB_URL>/demo` (signs in automatically as `dev@tracewell.local` / `proj_dev` and opens `/overview`)
   - `<WEB_URL>/integrity`
   - `<WEB_URL>/alerts`
   - `http://localhost:3300` (Grafana Tracewell dashboard, last 15m, 5s auto-refresh)

---

## Beat 1: HTTP + gRPC ingest, async evals, and Redis cache (Eugene + Lucas)

- **Run:** Press Enter in `./docs/demo.sh` (or `./docs/demo.sh 1`)
- **What the script runs:** Sends 5 traces via Python HTTP (`examples/chatbot.py`), sends 5 traces via TypeScript HTTP/2 gRPC (`examples/chatbot.ts --grpc`), and calls `GET /v1/metrics` twice through Envoy to check `X-Cache`.
- **Show on screen:**
  - Terminal prints `x-cache: MISS` on request 1 and `x-cache: HIT` on request 2.
  - `<WEB_URL>/traces` shows 10 new traces within ~2s with async `latency`, `empty_completion`, `pii`, and `toxicity` scores (plus `llm_judge` if an Anthropic key is set).

---

## Beat 2: Noisy-neighbor rate limiting and tenant isolation (Eugene + Lucas)

- **Run:** Press Enter (or `./docs/demo.sh 2`)
- **Before it floods:** the script checks the eval workers' backlog on `traces.raw`. Earlier load runs leave unscored traces, and scoring them uses the nodes' CPU, which slows the gateway. If the lag is above 500 it clears the backlog automatically (skips scoring those traces) and waits 20 s. Set `EVALS_GATE=ask` to be asked to wait, clear or skip instead. Check it any time with `./docs/demo.sh evals-lag`, and clear it with `./docs/demo.sh clear-evals`. Don't rehearse Beat 2 repeatedly: each run leaves about 8k unscored traces.
- **What the script runs:** Runs `k6` (`SCENARIO=noisy_neighbor` in `loadtest/k6.js`), flooding `proj_demo` at 500 req/s (over the 200 req/s per-project limit) while probing `proj_dev` at 10 req/s, then fetches one `proj_demo` trace ID and prints its dashboard URL.
- **Show on screen:**
  - k6 output and Grafana show `429` rejections on `proj_demo`, while `proj_dev` stays 100% `202` with 0 failures. The flood runs for 10 s, and the probe's p95 limit is 1 s on EKS: every `202` already waits for the Kafka `acks=all` ack, so a 100 ms limit only holds on loopback. Say "never throttled, never failed" and not "under 100 ms".
  - Open the printed `<WEB_URL>/traces/<id>` link while signed in as `proj_dev` — returns HTTP `404` (cross-tenant isolation).

---

## Beat 3: 12-tenant fan-out across 6 partitions and HPA scale-out (Robbie + Rosnita)

- **Run:** Press Enter (or `./docs/demo.sh 3`)
- **To save time (optional):** Beat 3's load takes a while for the HPAs to react. Once Beat 2's flood has finished (its two yellow cues have printed), run `./docs/demo.sh bg3` in a spare pane. It runs Beat 3 in the background, so it overlaps with your Beat 2 talking. Then, at the "Start Beat 3" prompt in the main run, type `s` + Enter to skip it. Show the before/after offsets with `./docs/demo.sh bg3-log`. Don't start `bg3` before Beat 2's flood ends: the two loads would interfere, and Beat 2's evals-backlog check would clear Beat 3's backlog.
- **What the script runs:** Reads `traces.raw` partition offsets from Kafka (`tracewell-dual-role-0`), runs `k6` (`SCENARIO=fanout_load`) across 12 seeded tenants (2 per partition), and prints partition offsets again after load finishes.
- **Show on screen:**
  - Terminal before/after offsets confirm all 6 partitions advanced evenly.
  - Pane 2 (`./docs/demo.sh watch`) shows `ingest` and `evals` HPAs scaling pod replicas up.
  - Grafana shows consumer-group lag rise under load and drain back to `0`.

---

## Beat 4: Chaos test — kill Kafka broker, ClickHouse replica, and Redis mid-load (Robbie)

- **Run:** Press Enter (or `./docs/demo.sh 4`)
- **What the script runs:** Runs `deploy/scripts/chaos-demo.sh`, sending 500 tagged traces at 20 req/s while deleting 1 Kafka broker at `t=3s`, 1 ClickHouse replica at `t=8s`, and Redis at `t=13s`, then verifies ClickHouse counts, replica parity, fail-open metrics, and `deploy/scripts/cluster-proof.sh`.
- **Show on screen:**
  - Do not refresh the dashboard while Redis is restarting (demo mode re-signs in automatically afterward).
  - Terminal exits `0`: `500/500` traces stored under `FINAL`, zero replica drift, `ingest_rate_limit_errors_total > 0` (ingest failed open), and `cluster-proof.sh` passes.

---

## Beat 5: Provable completeness and DLQ replay (Lucas + Eugene)

- **Run:** Press Enter (or `./docs/demo.sh 5`) — **this beat pauses in the middle.**
- **Part A (inject gap):** The script runs `kubectl exec deploy/writer -- /dlq-replay inject-demo-gap` (batches 1, 2, 4, 5 go to `traces.raw`; batch 3 goes to `traces.dlq`), then pauses.
  - **Show on screen:** Refresh `<WEB_URL>/integrity` — shows `Open gaps: 1`, `DLQ messages: 1`, and a red `#3` badge on the injected SDK instance.
- **Part B (replay):** Press Enter. The script runs `/dlq-replay inspect` followed by `/dlq-replay replay`.
  - **Show on screen:** Refresh `<WEB_URL>/integrity` — `Open gaps: 0`, `DLQ messages: 0`, badge turns green `contiguous`, and ClickHouse `FINAL` holds zero duplicates.

---

## Beat 6: Sliding-window cost alert and Slack deep link (Rosnita + Eugene)

- **Run:** Press Enter (or `./docs/demo.sh 6`) — **pauses before sending traces.**
- **Part A (enable rule):** In `<WEB_URL>/alerts`, create or enable a `cost_usd` rule (threshold `0`, window `60s`, cooldown `60s`, channel `slack`, team webhook URL) and wait ~30s for `alerter` to reload rules from Postgres.
- **Part B (trigger alert):** Press Enter. The script sends 2 traces via `examples/chatbot.py`.
- **Show on screen:**
  - Slack receives the alert within ~10–40s.
  - Click the Slack link to open `<WEB_URL>/traces?from=...&to=...` filtered to the firing window, and show the recorded event under `<WEB_URL>/alerts`.

---

## Post-demo teardown (Robbie, right after class)

```bash
bash deploy/eks/down.sh
```

Verify zero lingering EC2 nodes, NLBs, or EBS volumes in the AWS console.

---

## Reference: script flags and overrides

`docs/demo.sh` accepts optional env overrides if you need to target `kind`, `compose`, or a specific NLB directly:

```bash
NS=tracewell KUBE_CONTEXT=tracewell-eks GATEWAY_URL=http://<gateway-lb>:8080 WEB_URL=http://<web-lb> ./docs/demo.sh <beat>
```

To inspect the exact underlying commands for any beat, read [docs/demo.sh](demo.sh).
