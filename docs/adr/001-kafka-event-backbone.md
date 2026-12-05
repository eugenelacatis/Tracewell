# ADR 001: Kafka as the event backbone between ingest and everything downstream

- Status: Accepted (Track B, Round 3). Measured on one broker in compose; the 3-broker results are pending
  the kind and EKS runs (see Evidence).
- Date: 2026-12-03
- Scope: the topics `traces.raw`, `evals.results` and `traces.dlq`, and the Kafka cluster that carries them
  (Strimzi on kind and EKS, one broker in compose)

## Context

`ingest-svc` receives batches from the SDKs. Three consumers need every batch: `writer-svc` (stores it in
ClickHouse), the eval workers (score it) and the alerter (watch it against rules). The eval results then
need storing too.

These parts differ a lot:
- **Speed.** Ingest answers in milliseconds. ClickHouse prefers fewer, larger inserts. The evaluators are
  CPU-heavy (the evals pod needs a 1536Mi limit because Detoxify and PyTorch are killed at 512Mi).
- **Failure.** Each can be down or slow while the others are fine. Tracewell's goal is to show that a trace
  survives that (ADR 003).
- **Load.** It arrives in bursts, and the demo adds more on purpose (the k6 test, then the HPAs).

The questions are what sits between ingest and the consumers, how its data is split up, and how many copies
of it exist.

## Decision

1. **Kafka is the only path from ingest to its consumers.** Ingest replies `202` once Kafka has acked the
   write (`acks=all`, idempotent producer) and never talks to ClickHouse. Each consumer is its own group
   (`writer`, `evals`, `alerter` on `traces.raw`; `writer` on `evals.results`) with its own offsets, so a slow
   group falls behind without slowing the others. A message that fails 3 times goes to `traces.dlq`. ADR 003
   covers the delivery rules.
2. **Key by `project_id`, 6 partitions, on all three topics.** One project's traces always use one partition,
   so they stay in order for the alerter's per-project windows. A consumer group can have at most 6 active
   members, which is why the evals HPA stops at 6 replicas. The 12 load-test tenants (`proj_load_61` to `72`)
   were picked so that exactly 2 of them hash to each partition. That keeps every evals replica busy.
3. **3 brokers, replication factor 3, `min.insync.replicas=2`** on kind and EKS. Strimzi runs them in KRaft
   mode, each as controller and broker, with no ZooKeeper. Topics exist only as `KafkaTopic` resources
   (`auto.create.topics.enable: false`). With `acks=all`, one broker can be lost without a failed write or an
   unavailable partition. Compose runs one broker with factor 1 and the same topic names, so services don't
   change.
4. **Watch lag, not only up or down.** The Kafka exporter feeds Prometheus, and Grafana's "Consumer lag" panel
   shows each group falling behind and catching up. That is what the HPA beat and the chaos demo show.

## Alternatives considered

- **Ingest writes straight to ClickHouse.** The simplest design, but ingest would be down whenever ClickHouse
  is, ClickHouse would get many small inserts, and the evals and alerter would need their own copy of the
  stream, by polling ClickHouse or by ingest writing twice.
- **A work queue (SQS, RabbitMQ).** A queue deletes a message once it's consumed, so three consumers need
  three queues and ingest has to publish to each. There is also no replay. Per-project order would need extra
  features (FIFO groups). Redis is already in the stack, but ADR 003 treats it as droppable (ingest fails open
  when it is down), so it can't be the durable log.
- **Postgres as a queue (outbox).** It's already there, but it is the auth store, and it has no consumer-group
  offsets or partitions.
- **Key by `trace_id`.** It spreads a busy project over every partition, but one project's spans would reach
  every alerter instance, and per-project order is gone.
- **More partitions (12 or 24).** More possible consumers, but the demo has 12 tenants, and a topic's
  partition count can't be lowered later. 6 matches the evals HPA maximum.
- **Managed Kafka (MSK).** Decided in ADR 004.

## Consequences

Good:
- Ingest keeps accepting traces while ClickHouse, the evaluators or the alerter are down. Messages wait in
  Kafka and the lag drains afterwards. The chaos demo is built to show exactly that.
- A slow or crashed consumer doesn't affect the others, and a group can be given more replicas without
  coordination, up to 6.
- Messages can be read again within the retention period. `dlq-replay` depends on that.

Costs and limits:
- **One project, one partition.** A single tenant is capped by one partition's throughput. The guard is the
  per-project rate limit in ingest (200 requests/s by default), which rejects the excess with `429` before it
  reaches Kafka.
- **At most 6 consumers per group.** Extra replicas would sit idle.
- **6 partitions are fixed in practice.** Adding partitions changes which partition a project maps to, which
  breaks the per-project order of messages already in the topic.
- **Heavy to run.** Three brokers each request 512Mi and are limited to 768Mi, plus the Strimzi operator and
  the exporter. On kind this is one of the largest parts of the cluster's memory.
- **Losing two of the three brokers stops writes.** Ingest returns a 5xx, and the SDKs retry for about 15
  seconds, then drop (ADR 003).
- **Duplicates.** Delivery is at-least-once, so every consumer must be idempotent (ADR 003).
- **Message sizes** are raised per topic (`traces.raw` 6 MiB, `traces.dlq` 8 MiB), because ingest accepts up to
  5 MB.
- **Retention and disk are not tuned.** Retention is the Kafka default (7 days), so a consumer that is down
  longer loses messages. Each broker has a 2Gi volume, enough for the demo and not sized for sustained load.

## Evidence

Measured on the local compose stack (one broker, factor 1), with the commands in `docs/services/infra.md`.

| Claim | Scenario | Result |
|---|---|---|
| 12 tenants give 2 per partition | Kafka's murmur2 partitioner recomputed over `proj_load_61` to `72` and 6 partitions | 0: 67, 69; 1: 62, 65; 2: 66, 70; 3: 68, 71; 4: 61, 72; 5: 63, 64. Same as `docs/contracts/postgres_round3.sql` |
| Load spreads over all 6 partitions | k6 `fanout_load` (20s at 300 requests/s) plus a 15s `noisy_neighbor` run | Offsets went from 0 to 998, 998, 998, 4155, 998 and 1150. Each of the 4 partitions with only load tenants got exactly 996 traces (2 tenants x 498) plus 2 setup traces. The other two also hold the traffic of `proj_demo` and `proj_dev` |
| `202` means the message is in Kafka | 100 traces sent through the chaos script's sender | Exactly 100 messages on `traces.raw` |

Not measured yet (kind needs the cluster started; EKS comes on Saturday, Dec 5):

| Claim | Planned check |
|---|---|
| Losing one broker loses nothing | `deploy/scripts/chaos-demo.sh` deletes `tracewell-dual-role-1` while sending 500 traces, expecting `count() FINAL == 500` |
| Lag rises under load and drains | k6 `fanout_load` while watching "Consumer lag" in Grafana and `kubectl get hpa` |
| 3 brokers, factor 3, `min.insync.replicas=2` as configured | `kafka-topics.sh --describe --topic traces.raw` on the cluster |
