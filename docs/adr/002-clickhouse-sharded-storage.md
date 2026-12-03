# ADR 002: ClickHouse 2x2 sharded and replicated storage

- Status: Accepted (Track B, Round 3)
- Date: 2026-12-03
- Scope: analytical storage for `traces`, `spans`, `evals`, and `ingest_batches`

## Context

Tracewell stores append-heavy telemetry (traces, nested spans with prompts and completions, evaluator scores, and batch receipts) and queries it for time-series rollups (`p50`/`p95` latency, error rate, spend by model) plus trace lookups by `trace_id`. Postgres handles our low-volume transactional metadata (orgs, users, API keys, alert rules), though running analytical quantile rollups and high-volume span inserts on Postgres would contend with auth and alert-rule reads.

We also need the analytical store to demonstrate horizontal sharding and replica fault tolerance on Kubernetes, and to absorb duplicate writes from Kafka's at-least-once delivery without a separate deduplication database.

## Decision

1. Use ClickHouse for telemetry (`tracewell.traces`, `tracewell.spans`, `tracewell.evals`, `tracewell.ingest_batches`) and keep Postgres 16 strictly for metadata.
2. On Kubernetes (`kind` and EKS), deploy a 2-shard x 2-replica ClickHouse cluster (`4` pods) coordinated by 3 ClickHouse Keeper nodes via the Altinity operator (`deploy/migrations/clickhouse-cluster/001_cluster.sql`).
3. Back every local table with `ReplicatedReplacingMergeTree(ingested_at)` (single-node `ReplacingMergeTree(ingested_at)` on Docker Compose) and expose cluster-wide `Distributed` tables with the same names so `writer-svc` and `query-svc` run identical SQL on compose and Kubernetes.
4. Choose sharding keys to keep related rows together:
   - `traces`, `spans`, and `evals` shard by `sipHash64(trace_id)` so a trace and its spans and evals live on the same shard.
   - `ingest_batches` shards by `sipHash64(sdk_instance_id)` so one SDK process's entire `batch_seq` sequence stays on one shard for gap checks.
5. Set `distributed_foreground_insert = 1` in `writer-svc` so an `INSERT` returns only after the target shard writes the block, rather than after local async queueing.
6. Require `FINAL` on all reads and `GLOBAL IN` on any subquery joining two `Distributed` tables (such as filtering `traces` by `model` in `spans` on `GET /v1/metrics`).

## Alternatives considered

- Postgres with TimescaleDB. Familiar SQL and one fewer database to run, yet sharding and multi-replica failover are more complex to operate in open-source TimescaleDB than ClickHouse's native `ReplicatedReplacingMergeTree` + `Distributed` setup.
- Single-node ClickHouse on Kubernetes. Far less RAM, though losing the single pod would halt both writes and reads during the chaos demo and would not show sharding.
- Async distributed inserts (`distributed_foreground_insert = 0`). Faster insert return times, yet `writer-svc` would commit Kafka offsets before rows reached the target shard, breaking durability if the receiving node crashed.

## Consequences

Good:
- Losing 1 ClickHouse replica pod mid-load leaves that shard serving reads and writes from its surviving replica, with zero replica drift once the killed pod rejoins.
- Duplicate inserts from SDK retries, writer crashes, or `dlq-replay` collapse cleanly under `ReplacingMergeTree` + `FINAL`.
- Columnar compression keeps prompt, completion, and rollup queries fast.

Costs and limits:
- Every query must remember `FINAL` and `GLOBAL IN` across distributed tables, or ClickHouse either returns duplicate rows or rejects the query on the 2x2 cluster.
- `FINAL` adds merge overhead at read time on unmerged parts, which we offset on the dashboard with `query-svc`'s 10-second Redis cache.
- Four ClickHouse pods plus 3 Keeper pods require 7 persistent volumes and add noticeable cluster memory overhead compared to a single node.
