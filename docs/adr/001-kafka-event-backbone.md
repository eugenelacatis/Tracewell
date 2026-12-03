# ADR 001: Kafka as the event backbone

- Status: Accepted (Track B, Round 3)
- Date: 2026-12-03
- Scope: event transport between `ingest-svc`, `writer-svc`, `eval-workers`, and `alerter`

## Context

Every LLM trace sent to Tracewell needs three independent things to happen: durable storage in ClickHouse, asynchronous safety and quality scoring in Python, and sliding-window alerting in Go. Doing any of that work inline inside `ingest-svc` would slow down SDK calls whenever ClickHouse stalls, a Detoxify model runs on CPU, or an external judge API takes hundreds of milliseconds.

We also need the write path to survive losing a broker node without dropping acknowledged batches, and we need `eval-workers` to scale horizontally across partitions under load.

## Decision

1. Use Apache Kafka (Strimzi KRaft operator on Kubernetes, single broker on Docker Compose) as the decoupled backbone between ingest and all downstream consumers.
2. Run 3 KRaft brokers on Kubernetes (`kind` and EKS) with replication factor 3 and `min.insync.replicas=2` so one broker can die without interrupting writes or reads.
3. Partition all three topics (`traces.raw`, `evals.results`, `traces.dlq`) into 6 partitions keyed by `project_id`.
   - `ingest-svc` produces binary protobuf `IngestBatch` records with `acks=all` and an idempotent producer, returning HTTP `202` only after all in-sync replicas confirm the write.
   - `writer`, `evals`, and `alerter` run as independent consumer groups on `traces.raw`, committing offsets manually only after their downstream work is durable.
   - Records failing 3 processing attempts go to `traces.dlq` as `DeadLetter` protobuf messages with the original `project_id` key.
4. Set `max.message.bytes` to 6 MiB on `traces.raw` and `traces.dlq` to stay above the 5 MB gateway and ingest payload cap.

## Alternatives considered

- Direct RPC fan-out from `ingest-svc` to ClickHouse, `eval-workers`, and `alerter`. Simpler to deploy, yet any slow evaluator or ClickHouse restart would back-pressure the SDK, and adding a new consumer would require changing `ingest-svc`.
- Redis Streams. Lighter on RAM for a laptop, though it lacks Kafka's mature consumer-group rebalancing, native KRaft replication semantics, and the Strimzi operator story we wanted to demonstrate for CMPE 273.
- RabbitMQ. Good for work queues, whereas Kafka's log retention lets multiple consumer groups read the same `traces.raw` stream independently and lets `dlq-replay` inspect `traces.dlq` from offset 0 without consuming it.

## Consequences

Good:
- `ingest-svc` latency stays isolated from ClickHouse merges, Detoxify inference, and Slack webhook retries.
- Keying by `project_id` keeps per-tenant batch order intact while letting Kubernetes HPA scale `evals` from 2 to 6 replicas (1 partition per pod at max scale).
- Killing 1 of 3 brokers causes a brief leader election and zero lost batches.

Costs and limits:
- Three Kafka brokers plus Strimzi take more cluster RAM and startup time than a single queue.
- Partition skew happens if one tenant sends far more traffic than others, because all of one `project_id`'s batches hash to a single partition. Our 12-tenant load seed (`proj_load_61` to `proj_load_72`) was chosen specifically so those 12 keys hash to 2 tenants per partition across all 6 partitions.
- Consumers must tolerate duplicate deliveries after rebalances or crashes, which we handle with ClickHouse `ReplacingMergeTree` and `FINAL`.
