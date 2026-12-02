# ADR 003: At-least-once delivery, idempotent storage and batch-sequence completeness

- Status: Accepted (Track A, Round 3)
- Date: 2026-12-01
- Scope: the write path, from the SDKs through `ingest-svc` and Kafka to `writer-svc` and ClickHouse

## Context

A trace crosses three hops before it can be queried: SDK → `ingest-svc` (behind Envoy), `ingest-svc`
→ Kafka `traces.raw`, and `writer-svc` → ClickHouse. Any hop can fail partway. A client can time out
after the server accepted its request. A writer can crash between inserting rows and committing its
offset. ClickHouse can restart mid-insert.

Tracewell's goal is to show that no trace is lost under failure, without counting any trace twice.
The three systems share no transaction coordinator.

Separately, `ingest-svc` keeps per-project rate-limit counters in Redis and must decide what to do
when Redis is down.

## Decision

1. **At-least-once delivery on every hop.**
   - The SDK retries a batch on network errors, 429 and 5xx (6 attempts over about 15s, honouring
     `Retry-After`), resending the same bytes, `idempotency_key` and `batch_seq`.
   - `ingest-svc` replies `202` only after Kafka has acked the write to all in-sync replicas
     (`acks=all`, idempotent producer).
   - `writer-svc` commits an offset only after the rows are inserted (on the shard, via
     `distributed_foreground_insert = 1`), or after the message is acked into `traces.dlq`. That
     happens after 3 failed insert attempts, 2s and 5s apart. The window was widened from 1.5s after
     a ~3s ClickHouse restart sent 7 of 100 traces to the DLQ; the new window is not yet re-measured.
2. **Make duplicates harmless instead of preventing them.** Every ClickHouse table is a
   `ReplacingMergeTree` keyed on ids from the message:
   - `traces`: `project_id, start_time, trace_id`
   - `spans`: `project_id, trace_id, span_id`
   - `evals`: `project_id, trace_id, span_id, evaluator`
   - `ingest_batches`: `project_id, sdk_instance_id, batch_seq`

   A redelivered batch yields identical keys, and reads use `FINAL`, so each trace is counted once
   however often it was delivered.
3. **Detect loss with batch sequence numbers.** Each SDK process numbers its batches `1, 2, 3, ...`
   under a random `sdk_instance_id`. `writer-svc` records stored batches in `ingest_batches`, and
   `GET /v1/integrity` reports the numbers missing below each instance's highest. A missing batch is
   either waiting in `traces.dlq`, where `dlq-replay` can republish it safely, or was lost before
   ingest acknowledged it.
4. **Fail open when Redis is down; fail closed when auth is down.**
   - If the rate-limit check errors (200ms dial, 100ms read/write, no retries), ingest logs it, counts
     it in `ingest_rate_limit_errors_total` and accepts the request. Redis is not part of `/readyz`.
   - If Postgres can't resolve an API key that isn't in the 60s cache, ingest returns `503`.

## Alternatives considered

- **Two-phase commit across Kafka and ClickHouse.** ClickHouse can't join a transaction with Kafka,
  and Kafka's transactions only cover read-process-write within Kafka. More importantly, the first hop
  is an SDK retrying over HTTP: after a lost response the client can't tell "not received" from
  "received", so duplicates arrive at the edge anyway. Since we need idempotency regardless, 2PC would
  add latency and a blocking coordinator without removing it.
- **Dedupe in the writer** by remembering seen `idempotency_key`s. That state would have to be shared
  across writers, survive restarts and be trimmed safely. The table engine gives the same result with
  no extra state.
- **At-most-once** (commit before insert, no SDK retries). Cheaper, but every crash loses data
  silently, which is what the project sets out to rule out.
- **Fail closed on Redis.** The rate limit protects fairness, not correctness. Rejecting all traffic
  during a Redis outage would turn a cache failure into data loss for every tenant, since SDK retries
  last only about 15s. Envoy's gateway-wide limit (1000 req/s) still caps total load. Auth fails closed
  because accepting an unknown key would store data under the wrong project.

## Consequences

Good:
- A crashed writer, a restarted ClickHouse or a retrying SDK causes neither loss nor double counting.
- Loss of a numbered batch shows up in `/v1/integrity`; gaps sitting in the DLQ are recoverable
  with `dlq-replay`.
- There is no coordinator or cross-system lock, so each hop scales and fails independently.

Costs and limits:
- `FINAL` makes ClickHouse merge duplicates at read time until background merges catch up.
- Consumers that don't dedupe see redeliveries. The alerter counts a redelivered batch again while its
  spans are inside a rule's window. The eval workers re-run evaluators, but their results dedupe.
- Completeness has blind spots:
  - traces dropped before they get a number (SDK buffer full at 10,000, or the process dying with
    traces queued);
  - the loss of a process's last batch;
  - batches the SDK gave up on, which can be seen but not recovered.
- A message no consumer can decode is dead-lettered by all three `traces.raw` consumers. `dlq-replay`
  skips such messages rather than multiplying them.
- `dlq-replay` commits as group `dlq-replayer` without joining it, and Kafka keeps those offsets
  7 days after the last commit. After that a replay starts over: deduped in ClickHouse, but the
  alerter sees it again.
- While Redis is down, only Envoy's global limit applies.

## Evidence

Measured on the local compose stack; details in `docs/services/{ingest,writer}.md`.

| Decision | Scenario | Result |
|---|---|---|
| 1 | `kill -9` writer-svc while sending 100 traces | 100/100 stored, 0 duplicates, `batch_seq` 1 to 14 with no gaps |
| 2 | Same batch replayed twice | Raw `traces` rows 5 to 6, `traces FINAL` stays 5 |
| 3 | `dlq-replay inject-demo-gap`, then `replay` | `[1,2,4,5]` and `dlqMessages = 1`, then `[1,2,3,4,5]` and `0` |
| 4 | Redis stopped, 20 requests | All accepted, `ingest_rate_limit_errors_total` +20, `/readyz` 200 |
