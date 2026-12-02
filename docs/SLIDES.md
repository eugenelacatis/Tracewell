# Tracewell Presentation Slide Outline (Monday, Dec 7)

Target length: **8 minutes live/recorded demo + architectural walkthrough** covering all four CMPE 273 distributed systems pillars across the 6 demo beats (`docs/PLAN.md`).

---

## Slide 1 — Title & Problem Statement
- **Title**: Tracewell: Distributed LLM Observability with Provable Completeness
- **Team**: Eugene Lacatis, Rosnita Dey, Robbie Tambunting, Lucas Nguyen
- **Problem**: LLM apps emit high-volume multi-span traces where silent telemetry loss, slow inline evaluation, or noisy alert storms break production visibility.
- **Core thesis**: Decouple write, read, evaluation, and alerting over partitioned Kafka topics, enforce multi-tenant isolation, and prove zero trace loss under failure via `batch_seq` gap tracking.

## Slide 2 — End-to-End Architecture
- **Diagram**: SDKs (`py`/`ts`, HTTP + gRPC) -> Envoy Gateway -> `ingest-svc` (Go + Redis limiter) -> Kafka `traces.raw` (6 partitions, keyed by `project_id`, RF=3).
- **Fan-out consumers**:
  - `writer-svc` (Go) -> ClickHouse 2x2 cluster (`ReplicatedReplacingMergeTree` + `Distributed`).
  - `eval-workers` (Python) -> `evals.results` -> `writer-svc`.
  - `alerter` (Go, 10s sliding windows) -> Postgres `alert_events` + Slack/webhook.
- **Control & Read Plane**: Next.js 16 dashboard -> Envoy -> `query-svc` -> ClickHouse + Postgres + Redis cache.
- **Demo Beat 1 cue**: Live trace ingestion (`chatbot.py` HTTP & `chatbot.ts --grpc`) rendering in ~2s with async eval scores and `X-Cache: MISS -> HIT`.

## Slide 3 — Write Path, Rate Limiting & Multi-Tenancy (Tracks A & D)
- **Envoy + `ingest-svc`**: HTTP/1.1 + HTTP/2 gRPC behind Envoy; server-side `project_id` derivation from API key (never client-trusted).
- **Redis Fail-Open Rate Limiting**: Per-project token/counter (`rl:ingest:<project_id>:<sec>`); if Redis goes down, `ingest-svc` increments `ingest_rate_limit_errors_total` and keeps accepting customer traces.
- **Tenant Isolation**: `query-svc` scopes every query by session/key org membership; cross-tenant URLs return `404`.
- **Demo Beat 2 cue**: `k6 noisy_neighbor` (500 RPS on `proj_demo` -> `429 Retry-After`) while `proj_dev` retains `<100ms` p95 ingest latency.

## Slide 4 — Consumer Groups & Async Evaluator Pipeline (Track C)
- **Why decouple via Kafka (`evals` consumer group)**: Running toxicity classifiers and LLM-as-judge calls inline on ingest would spike SDK latency and couple write availability to third-party APIs.
- **5 Normalized Evaluators (`0.0`–`1.0`, higher is good)**:
  - Fast rule-based: `latency`, `empty_completion`, `pii` (email/phone/SSN/Luhn card, zero matched-text leakage).
  - Local ML: `toxicity` (`Detoxify('original')` loaded once at startup, weights pre-baked in Docker for offline <2s HPA scale-out).
  - External AI: `llm_judge` (Anthropic SDK, sampling, 3x retry; errors isolated to `evals_judge_errors_total`, never sent to DLQ).
- **Concurrency & Idempotency**: `ThreadPoolExecutor(max_workers=5)` overlaps judge I/O; manual offset commits only after `acks=all` producer flush; `ReplacingMergeTree` (`ORDER BY (project_id, trace_id, span_id, evaluator)`) deduplicates rebalanced messages under `FINAL`.
- **Demo Beat 3 cue**: 12 load-test tenants (`proj_load_61..72`) hashed cleanly across all 6 `traces.raw` partitions (2 projects/partition); HPA scales `evals` from 2 -> 6 pods as lag spikes and drains cleanly to `0`.

## Slide 5 — Stateful Sliding-Window Alerting & Delivery Durability (Track C)
- **Window Engine (`services/alerter`)**: Evaluates `error_rate`, `cost_usd`, and `p95_latency_ms` every **10 seconds** across trailing `windowSeconds` (exact nearest-rank p95 over raw trace durations, not coarse tumbling buckets).
- **Alert Hygiene**: Minimum-sample guards (`>= 5` spans for `error_rate`, `>= 5` traces for `p95_latency_ms`; immediate fire for `cost_usd`), per-rule cooldown suppression, and 30s Postgres rule sync honoring soft deletes (`deleted_at IS NULL`).
- **Delivery & Audit Durability**: Persist `alert_events` in Postgres *before* delivery; Slack/webhook retries 3x with exponential backoff (`alerter_delivery_errors_total`); EKS-ready deep links (`<ALERTER_WEB_URL>/traces?from=...&to=...`).
- **Demo Beat 6 cue**: Trigger `cost_usd` rule in `/alerts`, receive Slack notification within ~40s, click deep link straight into the EKS `/traces` window.

## Slide 6 — Replication, Sharding & Fault Tolerance (Track B)
- **Kafka Strimzi KRaft**: 3 brokers, RF=3, `min.insync.replicas=2`.
- **ClickHouse 2x2 Cluster**: 2 shards x 2 replicas coordinated by 3 Keeper nodes, sharded by `sipHash64(trace_id)`, foreground inserts (`distributed_foreground_insert=1`).
- **Demo Beat 4 cue**: Chaos test kills 1 Kafka broker, 1 ClickHouse replica, and Redis mid-500-trace load -> `500/500` traces preserved, queries continue serving, shards remain balanced and consistent.

## Slide 7 — Provable Completeness & DLQ Replay (Tracks A & D)
- **How Tracewell proves zero silent loss**: Every SDK assigns `(sdk_instance_id, batch_seq = 1, 2, 3...)`; `writer-svc` records committed batches in `tracewell.ingest_batches` last.
- **`dlq-replay` + `/integrity`**: Detects missing sequence numbers and unreplayed `traces.dlq` messages; replays safely using `acks=all` and ClickHouse `FINAL` deduplication.
- **Demo Beat 5 cue**: Inject gap (`batch_seq = 3` -> `traces.dlq`), inspect `/integrity`, run `dlq-replay replay`, confirm `0` gaps and zero duplicate rows.

## Slide 8 — Results, Tradeoffs & Takeaways
- **Key Metrics Summary**: Throughput, ingest p95 under noisy-neighbor load, HPA scale-out & lag drain time, zero loss across chaos test & replay. *(Insert Saturday EKS measurements)*
- **Engineering Tradeoffs**:
  - At-least-once + idempotent `ReplacingMergeTree` (`FINAL`) vs. costly two-phase commits.
  - Pre-baked ML image weights (~420 MB image delta) vs. multi-minute HPA cold-start stalls.
  - In-memory sliding windows (exact p95, fast) vs. cross-restart state persistence (future work).
- **Q&A**.
