# ADR 002: ClickHouse as a sharded and replicated trace store

- Status: Accepted (Track B, Round 3). No live-cluster measurements are recorded yet (see Evidence).
- Date: 2026-12-03
- Scope: the tables `traces`, `spans`, `evals` and `ingest_batches`, and the ClickHouse `tracewell` cluster
  (2 shards x 2 replicas on kind and EKS, one node in compose)

## Context

Tracewell's data is append-only and written in batches. It is read by analytic queries that are almost always
scoped to one project: a time range, totals of tokens, cost and latency, and the detail of one trace by
`trace_id`. It grows with every LLM call.

What the store has to do:
- grow beyond one node for writes and for storage;
- lose one node without losing writes or reads;
- keep the duplicate handling of ADR 003 working, because Kafka redelivers messages;
- keep the same table names in compose and on the cluster, so no service changes between them.

## Decision

1. **ClickHouse, as 2 shards x 2 replicas, coordinated by a 3-node Keeper.** The Altinity operator runs it as
   a `ClickHouseInstallation` (4 pods, server 24.8) and a `ClickHouseKeeperInstallation` (3 pods, Keeper
   25.8). Keeper is ClickHouse's own replacement for ZooKeeper and holds the replication metadata.
2. **Two tables per name.** `<table>_local` is a `ReplicatedReplacingMergeTree`, one copy on each replica,
   ordered by the ids that identify a row and partitioned by month. `<table>` is a `Distributed` table over
   the local ones, and it is the only name services use.
3. **Shard by `sipHash64(trace_id)`** for `traces`, `spans` and `evals`, so every row of one trace is on the
   same shard. `ingest_batches` shards by `sipHash64(sdk_instance_id)`, so one SDK's batch sequence stays
   together. This matters for two reasons. A `ReplacingMergeTree` only removes duplicates inside one shard, so
   a redelivered row must land where the original is, or `FINAL` would count it twice (ADR 003). And the
   trace-detail query then reads one shard.
4. **The writer inserts into the `Distributed` table with `distributed_foreground_insert = 1`.** The insert
   returns only after the shard has the rows, which keeps the rule "commit the Kafka offset only after the
   write is durable".
5. **Compose keeps one node** with the non-replicated schema (`clickhouse.sql`) under the same table names.
   CI checks that every migration is an exact copy of its contract file.

## Alternatives considered

- **One ClickHouse node everywhere.** Fine for development, and it is what compose does. But a lost node means
  an outage, and there would be nothing to show for replication or sharding.
- **Shard by `project_id`.** It keeps a project's rows together, which makes per-project queries cheap, but one
  heavy tenant would make one shard hot, and with few tenants the split is uneven. Hashing `trace_id` spreads
  the rows evenly. The cost is that a per-project query has to ask both shards.
- **Replicas only (1 shard, 2 or 3 replicas).** Simpler, with no cross-shard queries, but it does not scale
  writes or storage.
- **Shards only (no replicas).** Half the data is unavailable whenever a node is down.
- **ZooKeeper instead of Keeper.** It speaks the same protocol, but it is a separate JVM service. Keeper is a
  small ClickHouse binary (128Mi request) that the operator also supports.
- **Another store (Postgres or TimescaleDB, Elasticsearch).** Not benchmarked. ClickHouse was chosen because
  the queries are SQL aggregates over many rows, which a column store suits, and because it replicates and
  shards natively.
- **3 shards or 3 replicas.** More pods, and each ClickHouse pod requests 512Mi and is limited to 1Gi. kind
  would not hold more.

## Consequences

Good:
- When one ClickHouse pod is lost, the other replica of its shard still serves it, so reads and writes can
  continue. This is the claim the chaos demo is meant to prove.
- Writes spread over two shards, and services use the same names in compose and on the cluster.

Costs and limits:
- **Reads need `FINAL`** to hide duplicates not yet merged. That cost grows with the data (ADR 003).
- **Replication is asynchronous.** A replica can briefly be behind, so comparing replicas needs
  `SYSTEM SYNC REPLICA` first (`cluster-proof.sh` does this).
- **Resharding is manual.** Adding a shard does not move existing rows, so the layout of 2 shards is fixed for
  now.
- **Per-project queries touch both shards** (scatter-gather). Only trace detail reads one.
- **Keeper is a dependency.** If it loses its majority (2 of its 3 pods), the replicated tables turn read-only.
  Inserts then fail, the writer retries and dead-letters (ADR 003), and Kafka keeps the data meanwhile.
- **Heavy to run.** 4 ClickHouse and 3 Keeper pods, each with a small volume (2Gi and 1Gi). There are no
  backups and no TTL, so this is demo data only.
- **Version coupling.** Operator 0.27.4 writes a Keeper setting that Keeper 24.8 rejects, so Keeper runs 25.8
  while the server runs 24.8. The operator version is pinned in the install scripts.
- The credentials are local dev ones (`tracewell` / `tracewell`), and that user may connect from any address.
  This is acceptable only because the Service is ClusterIP, so nothing outside the cluster can reach it.

## Evidence

No measurements for this decision are recorded from a live cluster. Round 2's kind setup was written against
the operators' documentation, and a local kind cluster was created from it, but its results were not recorded.
EKS does not exist yet. What exists today:

- The schema is a contract file (`docs/contracts/clickhouse_cluster.sql`), and CI checks that the migration is
  an exact copy of it.
- CI validates the Kubernetes manifests against their schemas, including the operator resources wherever a
  published schema exists (resources without one are skipped, not checked).

To be measured, with the results to be recorded here after the kind run and the EKS rehearsal (Dec 5):

| Claim | Planned check |
|---|---|
| Rows spread over both shards, replicas hold the same rows | `deploy/scripts/cluster-proof.sh` (inserts 100 rows through `tracewell.traces`, then compares each pod) |
| One lost replica loses nothing | `deploy/scripts/chaos-demo.sh` deletes `chi-tracewell-tracewell-1-1-0` mid-run, expecting 500 of 500 rows and no replica drift |
| Writes work with a replica down | The same run: the writer inserts through the `Distributed` table while the pod is gone |
| Dead letters do not appear because of a replica loss | `dlq-replay inspect` after the chaos run. ADR 003 records 7 of 100 traces dead-lettered during a 3 second ClickHouse restart before the retry window was widened, and that window has not been re-measured |
