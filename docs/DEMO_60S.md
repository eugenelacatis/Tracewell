# Tracewell 60-second demo

This version targets 60 seconds so the final video stays well under the 90-second limit. It cuts the slow autoscaling and chaos waits and focuses on the four business problems Tracewell solves: cost and safety visibility, tenant isolation, provable data completeness, and real-time spend alerts.

## Before you press Record

Run the prep command first so there is zero waiting on camera:

```bash
./docs/demo.sh quick-prep
```

That runs preflight, clears any leftover eval or alerter lag, and prints your EKS URLs. Then do two quick checks:

1. Open `<WEB_URL>/demo` once to sign in automatically as `proj_dev`, and keep three browser tabs open: `/traces`, `/integrity`, and `/alerts` (plus Slack visible on the side).
2. In `/alerts`, confirm a `cost_usd` rule is enabled (threshold `0`, window `60s`, cooldown `60s`, channel `slack`) and wait 30 seconds once so the alerter has loaded it.

## Recording flow (60 seconds)

Start screen recording, then run:

```bash
./docs/demo.sh quick
```

If you prefer pressing Enter instead of auto-timed holds, run `QUICK_MODE=pause ./docs/demo.sh quick`.

### 0:00 to 0:10, the problem and live ingest

Start on `/traces` while Step 1 runs (it sends 3 Python HTTP traces and 3 TypeScript gRPC traces in parallel, then checks the Redis cache).

Say: "Regular web monitoring only tells you if an API returned 200 OK. An AI feature can return 200 OK while burning through your token budget, leaking a customer's SSN, or sending a toxic reply. We built Tracewell on AWS to catch those issues in the background without slowing down the app. Right now Python and TypeScript SDKs are sending live traffic, and repeat dashboard reads hit Redis."

### 0:10 to 0:22, cost and safety scores

Refresh `/traces` and point to the 6 new traces with token cost, latency, and automatic PII and toxicity scores.

Say: "Within about two seconds the traces show up with dollar cost, latency, and background safety checks for PII and toxicity. The chatbot never waits on these checks."

### 0:22 to 0:34, noisy neighbor and tenant isolation

Show the terminal as Step 2 runs a 5-second burst: `proj_demo` hammers the API at 500 req/s over its 200 req/s cap, while `proj_dev` sends 10 req/s. Point to the 429s on `proj_demo`, 100% 202s on `proj_dev`, and the `HTTP 404` cross-tenant check.

Say: "Next, one customer floods the platform at 500 requests per second against a 200 per second limit. They get throttled with 429s while our normal customer stays at 100% success. And when one tenant requests another tenant's trace ID, the server returns 404 so data stays private."

### 0:34 to 0:48, provable completeness

Step 3 injects a 5-batch sequence where batch `#3` fails into the dead-letter queue, holds for 8 seconds, then replays it. Refresh `/integrity` during the hold to show `Open gaps: 1`, `DLQ: 1`, and the red `#3` badge. Refresh again after replay to show `Open gaps: 0` and green `contiguous`.

Say: "Most monitoring tools silently drop logs during an outage, which breaks your billing and error numbers. Tracewell numbers every batch in sequence. Batch 3 failed into the dead-letter queue, so Integrity flags the exact missing number. One replay command brings it back to zero gaps with no duplicates."

### 0:48 to 1:00, Slack cost alert

Switch to Slack (the traces from Step 1 triggered the cost rule in the background) and click the deep link to open `/traces` filtered to that window, or show the fired event in `/alerts`.

Say: "Finally, those first traces tripped our spend rule and sent a Slack alert. Clicking the link jumps straight to the exact time window in the dashboard so an engineer can see what caused the spike."

## Tuning flags

If the cluster is slightly slower or you want more time to click Refresh:

```bash
QUICK_MODE=pause ./docs/demo.sh quick
QUICK_FLOOD_DURATION=4s QUICK_HOLD_TRACES=5 QUICK_HOLD_GAP=10 ./docs/demo.sh quick
```
