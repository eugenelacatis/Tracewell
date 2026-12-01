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

`dlq-replay` (`cmd/dlq-replay`) lists and replays `traces.dlq`. writer-svc, the eval workers and the
alerter all write `DeadLetter`s there, each keyed by the original message's key (`project_id`).

| Command | What it does |
|---|---|
| `dlq-replay inspect` | Reads `traces.dlq` from the start and prints one line per message: its DLQ position, key, `source_topic`, `partition`, `offset`, `attempts`, `error`, and for a `traces.raw` message the `sdk_instance_id` and `batch_seq` inside it. Commits nothing. |
| `dlq-replay replay` | Republishes each `DeadLetter.payload` to its `source_topic` with the original key, waits for `acks=all`, then commits the `traces.dlq` offsets under consumer group `dlq-replayer`. Prints `replayed` or `skipped (<reason>)` per message. |
| `dlq-replay inject-demo-gap` | Demo helper (beat 5). For a new random `sdk_instance_id` it sends batches 1, 2, 4, 5 (one trace each) to `traces.raw` and batch 3 to `traces.dlq` as a `DeadLetter` (`partition`/`offset` `-1`, `attempts` `0`). `/v1/integrity` shows `missingSeqs: [3]` until `replay` runs. |

Env: `WRITER_KAFKA_BROKERS` (default `localhost:9092`), `TRACEWELL_PROJECT_ID` (default `proj_dev`,
`inject-demo-gap` only). Exits `0` on success, `2` when not given exactly one argument, `1` on any
other error (including an unknown command).

How it behaves:

- **It stops.** `inspect` and `replay` read up to the end offsets they see at startup, then exit.
  Anything a replay sends back that fails again is dead-lettered within seconds, so a tool that read
  until the topic went quiet could keep replaying it.
- **It skips what can never be stored.** A message that isn't a `DeadLetter`, has an unknown
  `source_topic`, or carries a payload writer-svc would reject (it doesn't decode, or has no
  `project_id`; replay runs the writer's own checks) is printed as `skipped (<reason>)` and not
  republished. writer-svc, the alerter and the eval workers all dead-letter such a message, so
  replaying it would multiply it: up to 3 new copies per copy, per run. Its offset is still committed,
  so it stops counting in `dlqMessages` and doesn't block later runs. It stays in `traces.dlq`, where
  `inspect` shows it.
- **Commit after ack.** Offsets are committed only after the broker acks the republished messages.
  If it stops in between, the next run replays those messages again, which is safe: every ClickHouse
  table is a `ReplacingMergeTree`, so the extra copy collapses under `FINAL`.
- **The group name matters.** query-svc's `/v1/integrity` computes `dlqMessages` as the `traces.dlq`
  end offset minus `dlq-replayer`'s committed offset. kafka-exporter reports `-1` for a partition the
  group has never committed, so `replay` first commits its starting offset in every partition, even
  ones with nothing to replay; otherwise a fresh cluster shows `dlqMessages` above `0` after a full
  replay. A replayed message that fails again (say,
  ClickHouse is still down) is dead-lettered again and counts again, so `dlqMessages` only reaches `0`
  when everything replayed was stored. Kafka forgets the committed offsets of a group with no members
  7 days after its last commit (`offsets.retention.minutes`), after which the next run replays
  everything still retained; that dedupes in ClickHouse.
- **Replay reaches every consumer of the source topic.** A replayed `traces.raw` message goes to the
  writer, the eval workers and the alerter. Stored rows dedupe, including eval results (the `evals`
  table is keyed on trace, span and evaluator), but the eval workers run their evaluators again, and
  the alerter, which doesn't dedupe, counts the spans twice if their `start_time` is still inside a
  rule's window. Neither matters for `inject-demo-gap`, whose batch 3 never reached `traces.raw`.
- **One run at a time.** `replay` reads the partitions directly and commits under `dlq-replayer`;
  it doesn't join the group as a member, so two runs at once aren't kept apart. Both would republish
  the same messages, which dedupe when stored but reach the alerter twice.

Run it:

```
cd services/writer
go run ./cmd/dlq-replay inspect                     # against compose from the host
kubectl exec deploy/writer -- /dlq-replay replay     # on a cluster; the image ships it, with the writer's env
```

On a cluster, Kafka has only an internal listener, so the tool runs inside the writer pod instead of
on a laptop.

Verified by hand against compose (2026-12-01):

- writer-svc dead-letters an undecodable `traces.raw` message within 3s, and with the full stack the
  alerter does too (2 copies; the eval workers would add a third).
- With `dlq-replayer` deleted, `replay` went over all 14 messages: 12 undecodable ones skipped, 2 valid
  batches replayed. `traces.dlq` stayed at 14 and `traces FINAL` didn't change. Before the skip, each
  run doubled the undecodable copies.
- One new undecodable message became 2 DLQ copies and `dlqMessages = 2`. `replay` skipped both,
  `traces.dlq` stayed at 16, and `dlqMessages` (the contract's PromQL against Prometheus) went to `0`.
- `inject-demo-gap` then `replay`, run with `docker compose exec writer /dlq-replay` (the same image
  `kubectl exec` uses): batches `[1,2,4,5]` with `dlqMessages = 1`, then `[1,2,3,4,5]` with `0`.
- Rewinding `dlq-replayer` to the start and replaying wrote a batch a second time (6 raw `traces`
  rows for the instance), and `traces FINAL` stayed at 5.

## Env vars

| Var | Default |
|---|---|
| `WRITER_HTTP_ADDR` | `:8084` |
| `WRITER_KAFKA_BROKERS` | `localhost:9092` (comma-separated) |
| `WRITER_CLICKHOUSE_DSN` | `clickhouse://tracewell:tracewell@localhost:9000/tracewell` |

The defaults target compose from the host. Inside compose, use `kafka:29092` and the `clickhouse` host
from `docs/contracts/README.md`.

## Run locally

Needs the ClickHouse tables and the three topics. Track B's migrations create them. Before those
land, apply `docs/contracts/clickhouse.sql` by hand and create the topics as in
`docs/services/ingest.md`:

```
docker compose exec -T clickhouse clickhouse-client -u tracewell --password tracewell \
  --multiquery < docs/contracts/clickhouse.sql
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

`dlq-replay` unit tests: a replay round trip (each payload goes back to its `source_topic` with the
original key, and the committed offset per partition is the last replayed + 1), no commit and nothing
reported when the republish fails, skipping (but committing past) every kind of record the writer
can't store, a commit with no produce when a whole fetch is skipped, the `inspect` line,
`inject-demo-gap` producing 4 `traces.raw` batches (1, 2, 4, 5) plus 1 dead letter holding batch 3,
with the dead letter sent first, and nothing else sent when the dead letter fails.

Verified by hand (round 1): `kill -9` of the writer while the example sent 100 traces left 23
stored; the restarted writer stored the remaining 77 after the session timeout. Result: 100 in
`FINAL`, 100 raw rows, 100 distinct ids, `batch_seq` 1-14 with no gaps, and `sum(cost_usd)` equal to
what the example printed.
