# writer-svc

Track A. Moves data from Kafka into ClickHouse. It consumes `traces.raw` (from ingest-svc) and
`evals.results` (from the eval workers) as consumer group `writer` and inserts into the tables in
`docs/contracts/clickhouse.sql`. It has no API, only health endpoints.

## Endpoints (port 8084)

| Path | Notes |
|---|---|
| `GET /healthz` | `200 ok` while the process is up. |
| `GET /readyz` | `200` when Kafka and ClickHouse both answer within 2s, else `503`. |
| `GET /metrics` | Prometheus. `writer_rows_inserted_total{table}`, `writer_insert_duration_seconds{table}`, `writer_dlq_total{reason}` (`decode` or `insert`), Go runtime metrics. |

## What it writes

For each `IngestBatch` (one Kafka message):

- one `spans` row per span. Enums lose their proto prefix (`SPAN_KIND_GENERATION` -> `GENERATION`,
  `STATUS_ERROR` -> `ERROR`). `params` and `metadata` are stored as protojson, `{}` when unset.
  Generation columns stay empty or zero on spans without a generation. A span is always filed
  under the trace it arrived in, even if its own `trace_id` field says otherwise.
- one `traces` row per trace, with rollups computed from its spans: `status` is `ERROR` if any span
  is `ERROR`, else `OK`; `span_count`; `total_tokens` and `cost_usd` are sums over generation usage.
- one `ingest_batches` row recording `sdk_instance_id`, `batch_seq`, counts and the Kafka
  partition and offset.

For each `EvalResult`: one `evals` row.

## How it works

**Batching.** The writer buffers decoded messages and flushes when the buffer holds 500 rows or the
oldest buffered message is 1s old. A flush runs one `INSERT` per table, in the order spans, traces,
evals, ingest_batches. Because `ingest_batches` goes last, a row there means the whole batch is stored.

**Commit after durable.** Auto-commit is off. Offsets are committed only after a flush succeeds
(or the messages are in the DLQ). If the writer dies anywhere before the commit, Kafka redelivers
from the last commit and the rows are inserted again. That's safe: every table is a
`ReplacingMergeTree`, so identical rows collapse, and readers use `FINAL`. There's no separate dedupe
store. Kafka gives at-least-once delivery, and the table engine turns it into exactly-once at read time.

**Retries and the DLQ.** A failed flush is retried after 2s and then 5s (3 attempts in total).
If all three fail, every message in that flush is sent to `traces.dlq` as a `DeadLetter` (source
topic, partition, offset, original payload, error, `attempts=3`) with its original key, and then
committed. A message that doesn't decode, or has no `project_id`, goes to the DLQ right away with
`attempts=1`, because retrying can't fix it. If producing to the DLQ fails, the writer exits without
committing, so nothing is skipped. On restart it gets the messages again.

The ~7s retry window covers a ClickHouse restart (~3s measured in round 1, when a 1.5s window lost
7 of 100 traces to the DLQ) and a replica pod being replaced on the cluster. While it retries, the
writer stops consuming, so Kafka lag grows but nothing is lost. A longer outage still sends everything
consumed during it to the DLQ, which follows the contract (3 attempts, then DLQ) but needs a replay
afterwards with [`dlq-replay`](#dlq-replay-cli).

**Cluster inserts.** The writer always sets `distributed_foreground_insert = 1`. On the 2x2 cluster
the tables are `Distributed`, and without it an `INSERT` returns once the receiving node has queued the
rows, before the shard has them, so a commit could run ahead of durability
(`docs/contracts/clickhouse_cluster.sql`). On a single node the setting does nothing.

**Rebalances.** The client holds off partition reassignment while uncommitted records are buffered
(`BlockRebalanceOnPoll`), and allows it once the buffer is flushed and committed. That way one
instance never commits offsets for a partition another instance has already taken over. A rebalance
waits at most about one flush: ~1s normally, up to ~8s while ClickHouse inserts are being retried.

**Shutdown.** On SIGTERM the writer stops polling, flushes and commits what's buffered, then leaves
the group, so another instance picks up the partitions immediately. If ClickHouse is failing at that
moment, the retries add up to ~7s, inside Kubernetes' 30s grace period.

**Crash restart.** After `kill -9` the dead instance stays in the group until its session times out
(45s, the franz-go default), and its partitions aren't consumed during that time. Nothing is lost.
The restarted writer catches up once the session expires. A graceful restart
(`docker compose restart writer`) has no such delay.

## DLQ replay CLI

`dlq-replay` (`cmd/dlq-replay`, shipped in the writer image) inspects and replays `traces.dlq`.
writer-svc, the alerter and the eval workers all dead-letter there, keyed by the original message's
key (`project_id`).

| Command | What it does |
|---|---|
| `inspect` | Lists every message: DLQ position, key, `source_topic`, `partition`, `offset`, `attempts`, `error`, and for a `traces.raw` message its `sdk_instance_id` and `batch_seq`. Commits nothing. |
| `replay` | Republishes each payload to its `source_topic` with the original key, waits for `acks=all`, then commits under group `dlq-replayer`. Prints `replayed` or `skipped (<reason>)` per message. |
| `inject-demo-gap` | Demo beat 5. For a new `sdk_instance_id`, sends batch 3 to `traces.dlq` as a `DeadLetter` (`partition`/`offset` `-1`), then batches 1, 2, 4, 5 to `traces.raw`. `/v1/integrity` shows `[3]` missing until `replay` runs. |

Env: `WRITER_KAFKA_BROKERS` (default `localhost:9092`), `TRACEWELL_PROJECT_ID` (default `proj_dev`,
`inject-demo-gap` only). Exit codes: `0` success, `2` wrong number of arguments, `1` any other error.

```
docker compose exec writer /dlq-replay inspect        # compose
kubectl exec deploy/writer -- /dlq-replay replay      # cluster: Kafka has only an internal listener
cd services/writer && go run ./cmd/dlq-replay inspect  # from the host, against compose
```

Behaviour:

- **Bounded runs.** `inspect` and `replay` stop at the end offsets seen at startup. A message that
  fails again after a replay waits for the next run instead of looping.
- **Unstorable messages are skipped.** Anything the writer would reject (not a `DeadLetter`, an
  unknown `source_topic`, a payload that doesn't decode or has no `project_id`) is skipped but
  committed past; replay runs the writer's own checks. Every `traces.raw` consumer dead-letters such
  a message, so replaying it would multiply it. It stays in `traces.dlq` for `inspect`.
- **Commit after ack.** A crash between republish and commit means the next run replays those
  messages again, which dedupes under `FINAL`.
- **`dlqMessages`.** `/v1/integrity` computes it as the `traces.dlq` end offset minus `dlq-replayer`'s
  committed offset, so the group name is fixed. `replay` first commits its starting offset in every
  partition, because kafka-exporter reports `-1` for a partition the group never committed. Messages
  that fail again count again. Kafka drops the group's offsets 7 days after its last commit, and the
  next run then replays everything still retained (deduped when stored).
- **Other consumers see replays.** A replayed `traces.raw` message reaches the eval workers, which
  re-run their evaluators (results dedupe), and the alerter, which doesn't dedupe and counts the spans
  again if they're still inside a rule's window. `inject-demo-gap`'s batch 3 is unaffected: it never
  reached `traces.raw`.
- **One run at a time.** `replay` commits without joining the group, so two concurrent runs would
  republish the same messages.

Verified against compose (2026-12-01), through `docker compose exec writer`:

- `inject-demo-gap` gave `[1,2,4,5]` and `dlqMessages = 1`; `replay` gave `[1,2,3,4,5]` and `0` (the
  contract's PromQL against Prometheus), also starting from a deleted `dlq-replayer` group.
- An undecodable message was dead-lettered by both the writer and the alerter. `replay` skipped both
  copies and `traces.dlq` didn't grow.
- Rewinding `dlq-replayer` and replaying again wrote a batch a second time (raw rows 5 to 6), and
  `traces FINAL` stayed at 5.

## Env vars

| Var | Default |
|---|---|
| `WRITER_HTTP_ADDR` | `:8084` |
| `WRITER_KAFKA_BROKERS` | `localhost:9092` (comma-separated) |
| `WRITER_CLICKHOUSE_DSN` | `clickhouse://tracewell:tracewell@localhost:9000/tracewell` |

The defaults target compose from the host. Inside compose, use `kafka:29092` and the `clickhouse` host
from `docs/contracts/README.md`.

## Run locally

`docker compose up -d` creates the ClickHouse tables (on an empty volume) and the topics (`kafka-init`):

```
docker compose up -d
cd services/writer && go run ./cmd/writer
```

End to end, with ingest-svc also running:

```
cd sdk/python   # 8081 is ingest-svc directly; leave TRACEWELL_HOST unset to go through the gateway on 8080
TRACEWELL_HOST=http://localhost:8081 TRACEWELL_API_KEY=tw_dev_localkey uv run python ../../examples/chatbot.py --fake --count 5
curl -s 'localhost:8123/?user=tracewell&password=tracewell' \
  --data "SELECT count(), sum(cost_usd) FROM tracewell.traces FINAL"
```

Docker, from the repo root:

```
docker build -f services/writer/Dockerfile -t tracewell/writer .
```

## Test

```
cd services/writer
go test ./...                                  # unit tests, no dependencies
go test -tags integration ./internal/store/    # needs compose ClickHouse with the tables; skips if it's down
```

Unit tests: enum mapping, rollups (OK and ERROR traces, token and cost sums, zero-span traces),
the `ingest_batches` row, buffering across messages and row counting, retry (2s, 5s) then success, DLQ
after 3 failures with the original payload/partition/offset/key, undecodable and project-less
messages going straight to the DLQ while good ones are still inserted, and a DLQ failure returning
an error so the caller doesn't commit. The integration test inserts every table twice and checks
that `FINAL` shows one row each, with microsecond timestamps, `duration_ms`, tags and cost intact.
`system.query_log` shows those inserts ran with `distributed_foreground_insert = 1`.

`dlq-replay` unit tests: the replay round trip (payload, topic, key, committed offset), no commit
when the republish fails, skipping but committing past each kind of unstorable record, and
`inject-demo-gap` sending its dead letter first, then 4 raw batches, and nothing more if the dead
letter fails.

Verified by hand (round 1): `kill -9` of the writer while the example sent 100 traces left 23
stored; the restarted writer stored the remaining 77 after the session timeout. Result: 100 in
`FINAL`, 100 raw rows, 100 distinct ids, `batch_seq` 1-14 with no gaps, and `sum(cost_usd)` equal to
what the example printed.
