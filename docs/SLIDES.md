# Tracewell Presentation Slide Outline

8 slides covering the four CMPE 273 distributed systems pillars alongside the live EKS demo.

## Slide 1: Tracewell: Distributed LLM Observability with Provable Completeness
- Point: LLM apps need async telemetry that never slows user requests and proves no trace was dropped under failure.
- Team: Eugene Lacatis, Rosnita Dey, Robbie Tambunting, Lucas Nguyen (CMPE 273).
- Image: none (typographic title layout).

## Slide 2: End-to-End Architecture
- Point: One Envoy front door and three independent Kafka consumer groups decouple writes, storage, evaluation, and alerting.
- Visual: Architecture schematic (Python/TS SDKs -> Envoy :8080 -> ingest-svc -> Kafka `traces.raw` 6 partitions RF=3 -> writer-svc / eval-workers / alerter -> ClickHouse 2x2, Postgres, Redis, Next.js dashboard).
- Image: none (built as an SVG schematic on the slide).

## Slide 3: Gateway, Multi-Tenancy & Fail-Open Caching
- Point: Envoy splits HTTP/1.1 and HTTP/2 gRPC on one port, `ingest-svc` isolates noisy tenants at 200 req/s per project, and `query-svc` caches reads for 10s while failing open if Redis dies.
- Data: 500 req/s flood on `proj_demo` gets `429` while `proj_dev` stays under 100 ms p95; cross-tenant URLs return `404`.
- Image: placeholder for Saturday EKS Grafana noisy-neighbor panel (`images/beat2-noisy-neighbor.png`).

## Slide 4: Consumer Groups & Async Evaluators
- Point: Moving 5 evaluators onto the `evals` consumer group keeps slow ML and LLM judge calls off the ingest path, and pre-baked Detoxify weights let HPA scale from 2 to 6 pods without a ~420 MB download stall.
- Data: 12 seeded tenants hash to 2 per partition across all 6 `traces.raw` partitions; `ThreadPoolExecutor(max_workers=5)` overlaps judge I/O while committing offsets only after `acks=all`.
- Image: placeholder for Saturday EKS HPA + partition lag screenshot (`images/beat3-hpa-lag.png`).

## Slide 5: Sliding-Window Alerting & Delivery Durability
- Point: `alerter` computes exact nearest-rank p95, error rate, and cost over 10-second sliding windows, writes `alert_events` to Postgres before webhook delivery, and links straight into the filtered `/traces` window.
- Data: Minimum-sample guards (`>= 5` spans for `error_rate`, `>= 5` traces for `p95_latency_ms`; immediate fire on `cost_usd`), 30s Postgres rule sync, 3x delivery retries.
- Image: placeholder for Slack alert + deep-link screenshot (`images/beat6-slack-alert.png`).

## Slide 6: Replication, Sharding & Chaos Recovery
- Point: Strimzi KRaft (3 brokers, RF=3, `min.insync.replicas=2`) and ClickHouse 2x2 (`ReplicatedReplacingMergeTree` + `Distributed`, 3 Keeper nodes) survive losing a broker, a replica, and Redis mid-load with zero lost traces.
- Data: `500/500` traces stored under `FINAL`, zero replica drift, `ingest_rate_limit_errors_total > 0` during Redis loss.
- Image: placeholder for `chaos-demo.sh` + `cluster-proof.sh` output (`images/beat4-chaos.png`).

## Slide 7: Provable Completeness & DLQ Replay
- Point: Sequential `batch_seq` numbers per `sdk_instance_id` let `/v1/integrity` and `/integrity` pinpoint missing batches alongside live Kafka DLQ offsets, and `dlq-replay` closes gaps back to 0 without duplicates.
- Data: Injected gap on `batch_seq = 3` shows `openGaps = 1` and `dlqMessages = 1`, then `0` and `0` after replay.
- Image: placeholder for `/integrity` before/after replay screenshots (`images/beat5-integrity.png`).

## Slide 8: Results & Engineering Tradeoffs
- Point: Summary of EKS measurements (pending Saturday rehearsal) and three concrete tradeoffs: at-least-once + `FINAL` over two-phase commits, pre-baked 420 MB ML image over cold-start stalls, and in-memory alert windows over cross-restart persistence.
- Image: none (clean comparison table).
