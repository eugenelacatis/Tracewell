# ADR 003: At-least-once delivery with idempotent storage and batch-sequence completeness

- Status: Accepted (Track A, Round 3)
- Date: 2026-12-01
- Scope: write path, from the SDKs through `ingest-svc`, Kafka and `writer-svc` to ClickHouse

## Context

A trace goes through three hops before anyone can see it: SDK → `ingest-svc` (HTTP or gRPC, behind
Envoy), `ingest-svc` → Kafka `traces.raw`, and `writer-svc` → ClickHouse. Any hop can fail partway:
a client times out after the server already accepted the request, a writer crashes between inserting
rows and committing its offset, ClickHouse restarts mid-insert. Tracewell's pitch (`docs/PLAN.md`) is
that we can show no trace was lost under failure, so we need two properties:

1. **No silent loss.** A trace either ends up stored or is somewhere we can see and recover.
2. **No double counting.** Retries and redeliveries must not inflate trace counts or cost.

The hops don't share a transaction: an HTTP client, a Kafka cluster and a ClickHouse cluster have no
common coordinator.

A separate question concerns the per-project rate limit in `ingest-svc`, which keeps its counters in
Redis: what should ingest do when Redis is down?

## Decision

### 1. At-least-once delivery on every hop

- **SDK → ingest.** The SDK batches traces and retries a batch on network errors, 429 and 5xx, up to
  6 attempts with backoff (0.5s to 8s, honouring `Retry-After`). A retry resends the exact same bytes,
  with the same `idempotency_key` and `batch_seq`.
- **ingest → Kafka.** `ingest-svc` answers `202` only after Kafka has acked the write to all in-sync
  replicas (`acks=all`, idempotent producer). A `202` therefore means the batch is durable in
  `traces.raw`. Anything short of that is a 5xx and the SDK retries.
- **Kafka → ClickHouse.** `writer-svc` commits a `traces.raw` offset only after the rows are inserted
  (with `distributed_foreground_insert = 1`, so on the cluster "inserted" means on the shard). Or it
  commits after the message has been acked into `traces.dlq`. A crash at any point before the commit
  means Kafka redelivers. An insert is tried 3 times (waits of 2s and 5s, sized to ride out a
  ClickHouse restart) before the message is dead-lettered, never dropped.

### 2. Make duplicates harmless instead of preventing them

Every ClickHouse table is a `ReplacingMergeTree` whose sort key is made of ids carried in the message
itself:

| Table | Sort key |
|---|---|
| `traces` | `project_id, start_time, trace_id` |
| `spans` | `project_id, trace_id, span_id` |
| `evals` | `project_id, trace_id, span_id, evaluator` |
| `ingest_batches` | `project_id, sdk_instance_id, batch_seq` (`idempotency_key` is `sdk_instance_id:batch_seq`) |

A redelivered or retried batch produces rows with identical keys. Reads use `FINAL`, which collapses
them, so the read side sees each trace once however many times it was delivered. At-least-once
delivery plus idempotent storage gives effectively-once results at read time.

### 3. Prove completeness with batch sequence numbers

Dedupe hides duplicates but says nothing about loss. Each SDK process picks a random
`sdk_instance_id` and numbers its batches `1, 2, 3, ...` (`batch_seq`). The writer records every
stored batch in `ingest_batches`, and `query-svc`'s `GET /v1/integrity` reports, per instance, which
numbers below the highest one seen are missing.

A missing number is a batch that was sent but isn't stored. It is either waiting in `traces.dlq` or
was lost before ingest acknowledged it. The `dlq-replay` CLI closes the first case: it republishes
dead letters to their source topic, and dedupe makes replaying the same message twice safe.

### 4. `ingest-svc` fails open when Redis is down

If the Redis rate-limit check errors (200ms dial and 100ms read/write timeouts, no retries), `ingest-svc` logs it and accepts the
request. Redis is not part of `/readyz`, so a Redis outage doesn't take ingest pods out of rotation.
The API-key lookup is the opposite: if Postgres is unreachable and the key isn't in the 60s cache,
ingest returns `503`.

## Alternatives considered

**Two-phase commit across Kafka and ClickHouse.** Rejected.
- ClickHouse can't take part in a distributed transaction with Kafka.
- Kafka's transactions only cover read-process-write inside Kafka; the ClickHouse sink falls outside.
- Even with a coordinator, the first hop is an SDK retrying over HTTP. When a response is lost, the
  client can't tell "not received" from "received", so duplicates arrive at the edge whatever happens
  downstream.
- We need idempotency anyway, and once we have it, 2PC adds latency and a coordinator that can block
  without fixing anything.

**Exactly-once by deduping in the writer** (remember seen `idempotency_key`s). Rejected. That memory
would have to be shared across writer instances, survive restarts and be trimmed safely. The table
engine already gives the same result with no extra state.

**At-most-once (commit before insert, no SDK retries).** Rejected: cheaper, but every crash or restart
loses data silently, which is exactly what the project sets out to rule out.

**Fail closed when Redis is down.** Rejected. The rate limit protects fairness between tenants, not
correctness. Rejecting all traffic during a Redis blip would turn a cache outage into data loss for
every tenant (SDK retries only last about 15s). Envoy's gateway-wide local limit (1000 req/s) still
caps total load while Redis is down. Auth is the exception: accepting an unknown key would write data
under the wrong project, so it fails closed.

## Consequences

Good:
- The write path survives a crashed writer, a restarted ClickHouse and SDK retries with neither loss
  nor double counting (see Evidence).
- Loss that does happen after the SDK numbers a batch shows up as a gap in `/v1/integrity` instead of
  silently. Gaps waiting in the DLQ can be healed with `dlq-replay`.
- No coordinator, no cross-system locks: each hop scales and fails independently.

Costs and limits:
- **`FINAL` costs work on every read.** ClickHouse merges duplicate rows at query time until
  background merges catch up.
- **Duplicates reach consumers that don't dedupe.** A redelivered or replayed `traces.raw` message is
  seen again by the alerter, which counts it twice if its spans are still inside a rule's window. The
  eval workers run their evaluators again; their results dedupe in the `evals` table.
- **Completeness has blind spots.**
  - The SDK assigns `batch_seq` when it sends a batch. Traces dropped earlier (buffer full at 10,000,
    or the process dying with traces queued) never get a number.
  - If the last batch of a process is lost, nothing comes after it to reveal the gap.
  - A gap from a batch the SDK gave up on can be seen but not recovered: it never reached Kafka.
- **A message that can never be stored** (for example one that doesn't decode) is dead-lettered by
  every consumer of `traces.raw`: the writer, the alerter and the eval workers. `dlq-replay` skips
  such messages rather than replaying them, which would multiply them, and leaves them in
  `traces.dlq` for inspection.
- **`dlq-replay` commits under group `dlq-replayer` without being a group member.** Kafka keeps those
  offsets for 7 days after the last commit (`offsets.retention.minutes`). After that, a replay starts
  over, which dedupes in ClickHouse but reaches the alerter again.
- **While Redis is down, per-project limits aren't enforced.** One tenant can use more than its share
  of ingest, up to Envoy's global limit.

## Evidence

All measured against the local compose stack. Details in `docs/services/writer.md`,
`docs/services/ingest.md` and the Round 1 to 3 handoff notes.

| Scenario | Result |
|---|---|
| `kill -9` writer-svc while sending 100 traces | 100/100 stored, 0 duplicates, `batch_seq` 1 to 14 with no gaps. The partitions resumed after the 45s session timeout. |
| ClickHouse restart (~3s) with the Round 1 retry window (~1.5s) | 7 of 100 traces went to the DLQ, which is why the window became ~7s (2s, 5s). The longer window has not been re-measured against a restart. |
| Rewind `dlq-replayer` and replay the same batch again | Raw `traces` rows went from 5 to 6; `traces FINAL` stayed at 5 |
| `dlq-replay inject-demo-gap`, then `replay` | `ingest_batches` `[1,2,4,5]` with `dlqMessages = 1`, then `[1,2,3,4,5]` with `dlqMessages = 0` (Prometheus, contract query) |
| Undecodable message on `traces.raw`, full stack minus evals | 2 DLQ copies (writer, alerter); `replay` skipped both and added no copies |
| Per-project limit 5 req/s, 20 concurrent requests (HTTP and gRPC) | 5 accepted, 15 rate-limited (HTTP `429`, gRPC `RESOURCE_EXHAUSTED`, both with `retry-after: 1`) |
| Redis stopped, same 20 requests | All 20 accepted, `ingest_rate_limit_errors_total` +20, `/readyz` 200. The limit returned as soon as Redis did. |
| 500 SDK instances at once through Envoy | 400 rate-limited and retried; 500/500 stored in about 2.6s |
| Envoy's own 1000 req/s limit triggered during the example runs | HTTP got 429 without `Retry-After`; gRPC got `UNAVAILABLE`. The SDK retried both and stored 15/15 traces with no warnings. |
