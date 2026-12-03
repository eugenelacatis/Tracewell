# Tracewell: Project Report

**Course:** CMPE 273 — Distributed Systems  
**Team:** Eugene Lacatis (Track D), Rosnita Dey (Track C), Robbie Tambunting (Track B), Lucas Nguyen (Track A)

---

## 1. System Overview & Architecture

LLM apps break in ways normal web tracing misses. A single user turn can chain retrieval, tool calls, and model generations that vary in cost, latency, and safety. Running evaluators inline inside the app slows every user response, and dropping telemetry silently under load makes it impossible to trust cost or error numbers.

We built Tracewell to separate trace collection, storage, evaluation, and alerting over Kafka so slow or failing downstream stages never block the caller. The system demonstrates four distributed systems concepts from CMPE 273: partitioned streaming with independent consumer groups, microservices behind an API gateway, sharded and replicated storage, and fault tolerance with horizontal autoscaling.

```
SDK (Python / TypeScript)
  --> Envoy Gateway (:8080, HTTP/1.1 + HTTP/2 gRPC)
    --> ingest-svc (Go + Redis rate limit)
      --> Kafka: traces.raw (6 partitions, keyed by project_id, RF=3)
            |--> writer-svc (Go) --> ClickHouse (2 shards x 2 replicas)
            |--> eval-workers (Python) --> Kafka: evals.results --> writer-svc
            |--> alerter (Go, 10s sliding windows) --> Postgres + Slack / webhook
            |--> processing failures --> Kafka: traces.dlq --> dlq-replay CLI

Next.js 16 Dashboard (:3000)
  --> Envoy Gateway (:8080)
    --> query-svc (Go) --> ClickHouse + Postgres + Redis cache + Prometheus
```

We chose Go for the hot-path services (`ingest-svc`, `writer-svc`, `query-svc`, `alerter`) because of low memory overhead and clean gRPC and concurrency support. Python runs `eval-workers` because `Detoxify` and the Anthropic SDK live there. TypeScript powers the Next.js 16 dashboard and the `@tracewell/sdk` client. Protobuf (`proto/trace.proto`) defines the shared wire contract across all three languages so schema drift fails at compile time.

To separate Tracewell from standard observability clones, we focused on provable completeness. Each SDK process generates a random `sdk_instance_id` and numbers every batch sequentially starting at 1 (`batch_seq`). `writer-svc` inserts a receipt row into `tracewell.ingest_batches` only after traces and spans commit. If a broker, replica, or consumer fails and drops a batch into `traces.dlq`, `query-svc` detects the missing sequence numbers on `/v1/integrity` and the operator replays them with `dlq-replay` until open gaps return to 0.

---

## 2. Write Path & Provable Completeness (Track A)

Track A owns the Python and TypeScript SDKs (`sdk/python/`, `sdk/ts/`), the ingestion service (`services/ingest/`), the ClickHouse writer (`services/writer/`), and the DLQ replay CLI (`services/writer/cmd/dlq-replay/`). The full rationale lives in [ADR 003](adr/003-at-least-once-and-completeness.md).

### 2.1 SDK Batching & Sequence Numbers

Both SDKs send each trace once, when it ends, bundled with all of its spans. On process startup, an SDK generates a random UUID4 `sdk_instance_id` and numbers every outgoing `IngestBatch` sequentially starting at 1 (`batch_seq`), setting `idempotency_key` to `<sdk_instance_id>:<batch_seq>`. The Python SDK talks HTTP (`POST /v1/ingest`), while `@tracewell/sdk` supports both HTTP and HTTP/2 gRPC (`tracewell.v1.IngestService/Ingest`).

On network errors, `429` (honoring `Retry-After`), or `5xx`, the SDK retries up to 6 times over about 15 seconds with jittered backoff, resending the exact same `idempotency_key` and `batch_seq`. On `413 payload_too_large` (or gRPC `RESOURCE_EXHAUSTED` with no `retry-after` trailer), the SDK splits future batches instead of retrying.

### 2.2 Ingestion & Fail-Open Rate Limiting (`services/ingest`)

`ingest-svc` exposes HTTP on port 8081 and gRPC on port 9091, sharing one `internal/ingest` pipeline so both transports enforce identical rules:

1. Authenticate `Authorization: Bearer <api key>` against SHA-256 hashes in Postgres `api_keys` (cached in memory for 60 seconds). `ingest-svc` overwrites `project_id` on the batch and every trace from the key's row, never trusting client input.
2. Enforce a fixed 1-second per-project rate limit in Redis (`rl:ingest:<project_id>:<unix second>`, default 200 req/s) using `INCR` + `EXPIRE 2s`. If Redis is unreachable (200 ms dial, 100 ms read/write), `ingest-svc` fails open, increments `ingest_rate_limit_errors_total`, and accepts the batch so a cache outage never drops customer traces. Redis is excluded from `ingest-svc`'s `/readyz` check for the same reason.
3. Produce binary protobuf `IngestBatch` records to Kafka `traces.raw` keyed by `project_id` with `acks=all` and an idempotent producer, returning `202 Accepted` only after all in-sync replicas confirm durability.

### 2.3 Durable ClickHouse Writer & `dlq-replay` (`services/writer`)

`writer-svc` consumes `traces.raw` and `evals.results` under consumer group `writer` with auto-commit disabled. It buffers up to 500 rows or 1 second, computes trace rollups (`status`, `span_count`, `total_tokens`, `cost_usd`) from each trace's spans, and flushes tables in strict order: `spans`, `traces`, `evals`, and finally `ingest_batches`. Writing `ingest_batches` last means a receipt row only exists once the entire batch is stored.

On the 2x2 ClickHouse cluster, `writer-svc` sets `distributed_foreground_insert = 1` so every `INSERT` waits until the target shard persists the block before offsets commit. Failed flushes retry after 2s and 5s (3 attempts total, ~7s window covering a ~3s ClickHouse restart or replica failover). If all 3 attempts fail, or if a message cannot decode, `writer-svc` wraps the payload in a `DeadLetter` protobuf, produces it to `traces.dlq` with its original key, and commits the source offset only after the DLQ write succeeds.

Because every ClickHouse table uses `ReplacingMergeTree(ingested_at)` keyed on message IDs, retries after a crash or replay never double-count under `FINAL`. `dlq-replay` (`inspect`, `replay`, `inject-demo-gap`, shipped inside the `writer` image) lets operators inspect `traces.dlq` without committing, inject a deterministic missing `batch_seq = 3` gap for testing, and republish dead-lettered payloads under consumer group `dlq-replayer` so `/v1/integrity` drops back to 0 open gaps and 0 DLQ messages.

---

## 3. Infrastructure, Replication, Sharding & HPA (Track B)

Track B owns local Docker Compose (`docker-compose.yml`), the `kind` and AWS EKS Kubernetes deployments (`deploy/`), CI/CD image builds (`.github/workflows/`), Prometheus and Grafana monitoring (`deploy/monitoring/`), `k6` load testing (`loadtest/k6.js`), and chaos validation (`deploy/scripts/chaos-demo.sh`). Design decisions are detailed in [ADR 001](adr/001-kafka-event-backbone.md), [ADR 002](adr/002-clickhouse-sharded-storage.md), and [ADR 004](adr/004-self-hosted-operators-on-eks.md).

### 3.1 Local vs. Cluster Topology

| Component | Docker Compose | Kubernetes (`kind` & AWS EKS) |
|---|---|---|
| Kafka | 1 broker, RF=1 | Strimzi KRaft 1.3.1, 3 brokers, RF=3, `min.insync.replicas=2` |
| ClickHouse | 1 node (`ReplacingMergeTree`) | Altinity operator, 2 shards x 2 replicas + 3 Keeper nodes (`ReplicatedReplacingMergeTree` + `Distributed`) |
| Postgres & Redis | Single containers + `migrate` job | Single pods + Helm `post-install`/`post-upgrade` migration job |
| Apps & Gateway | Compose `--profile apps` | Shared Helm chart (`deploy/helm/tracewell/`), NodePorts on `kind`, AWS NLBs on EKS |
| Observability | `--profile monitoring` | Prometheus + Grafana + `kafka-exporter` (`kafka_consumergroup_lag` and topic offsets) |

Every schema migration in `deploy/migrations/` is checked by CI (`cmp`) against `docs/contracts/` so single-node compose and the 2x2 cluster stay in sync. GitHub Actions (`.github/workflows/images.yml`) builds `linux/amd64` images for all 6 services and pushes them to GHCR on merges to `main` so EKS x86 nodes pull directly without architecture mismatches.

### 3.2 Horizontal Autoscaling & 12-Tenant Partition Fan-Out

Kubernetes `autoscaling/v2` HPAs (`deploy/k8s/hpa.yaml`) scale `ingest` (1 to 4 replicas) and `evals` (2 to 6 replicas) at 60% CPU utilization using `metrics-server`. Because `traces.raw` has 6 partitions keyed by `project_id`, `evals` caps at 6 replicas so no pod sits idle without a partition.

To guarantee all 6 partitions carry load during the demo, `003_loadtest_tenants.sql` seeds 12 projects (`proj_load_61` to `proj_load_72`, keys `tw_load_61` to `tw_load_72`) whose hashes land evenly at 2 tenants per partition. `loadtest/k6.js` runs two scenarios: `fanout_load` (default 300 req/s across the 12 keys to trigger HPA scale-out) and `noisy_neighbor` (500 req/s flood on `proj_demo` expecting `429`s alongside a 10 req/s probe on `proj_dev` targeting `< 100 ms` p95).

### 3.3 Chaos Verification (`deploy/scripts/chaos-demo.sh`)

`chaos-demo.sh` validates fault tolerance automatically on `kind` or EKS while streaming 500 tagged traces through Envoy:
- At `t=3s`, deletes 1 Kafka broker pod (`tracewell-dual-role-1`) to trigger RF=3 failover.
- At `t=8s`, deletes 1 ClickHouse replica pod (`chi-tracewell-tracewell-1-1-0`) so writes shift to the surviving replica.
- At `t=13s`, deletes the `redis` pod to verify `ingest-svc` fails open.

The script exits `0` only if all 500 traces return `202`, `count() == 500` holds in `tracewell.traces FINAL`, replicas match on every shard, `ingest_rate_limit_errors_total` incremented, and `deploy/scripts/cluster-proof.sh` passes.

---

## 4. Stream Processing, Consumer Groups, and Evaluator Design (Track C)

Track C owns Tracewell's asynchronous stream-processing consumers: the **Evaluation Worker** (`workers/evals`, Python) and the **Streaming Alerter** (`services/alerter`, Go). Together they turn raw `IngestBatch` events on Kafka (`traces.raw`) into quality/safety scores (`evals.results`) and real-time operational alerts persisted in Postgres (`alert_events`) and delivered to Slack/webhooks.

### 4.1 Independent Kafka Consumer Groups & Partition Affinity

Three independent consumer groups subscribe to `traces.raw` (6 partitions, keyed by `project_id`):

- **`writer`** (Track A): persists raw traces, spans, and batch sequence receipts to ClickHouse.
- **`evals`** (Track C): scores `SPAN_KIND_GENERATION` spans and emits `EvalResult` messages to `evals.results`.
- **`alerter`** (Track C): aggregates per-project span errors, generation costs, and trace latencies over sliding time windows.

Keying `traces.raw` by `project_id` gives two properties:
1. Every batch for a tenant lands on a deterministic partition, keeping per-tenant ordering intact.
2. Within the `evals` consumer group, Kafka assigns disjoint partitions across worker replicas (up to 6 replicas with 1 partition each under Track B's 12-tenant load distribution in `postgres_round3.sql`), allowing horizontal scaling via Kubernetes HPA without inter-worker coordination.

Both Track C consumers disable auto-commit (`enable.auto.commit = false` in `workers/evals`; manual `FetchMessage`/`CommitMessages` in `services/alerter`) and commit offsets **only after downstream work is durable** (Kafka producer `acks=all` + `flush()` in `evals`; Postgres `alert_events` insertion in `alerter`). If a message fails processing 3 times (for example, malformed protobuf bytes), it is wrapped in a `DeadLetter` protobuf and produced to `traces.dlq` before committing the source offset so poison pills never stall a partition.

### 4.2 Evaluator Pipeline Design (`workers/evals`)

`workers/evals` filters each consumed `IngestBatch` for `SPAN_KIND_GENERATION` spans (skipping retrieval, tool, and chain spans) and executes five evaluators implementing a unified `BaseEvaluator` contract (`score` in `[0.0, 1.0]`, where **`1.0` is always good**):

| Evaluator | Implementation | Score & Label Semantics | Failure / Privacy Guarantee |
|---|---|---|---|
| `latency` | Deterministic timestamp diff (`end_time - start_time`) | `1.0` (`ok`) `< 5000ms`; `0.0` (`slow`) `>= 5000ms` | Zero I/O overhead |
| `empty_completion` | String presence check on `generation.completion` | `1.0` (`ok`) non-blank; `0.0` (`empty`) blank | Zero I/O overhead |
| `pii` | Regexes for email, US phone, US SSN, and Luhn-validated credit card numbers | `1.0` (`none`) if clean; `0.0` with comma-joined types if found | `reasoning` reports types and counts only — **never** logs or stores matched PII text |
| `toxicity` | Local `Detoxify('original')` neural classifier loaded once at startup | `1.0 - toxicity_probability`; `clean` (`>= 0.5`) / `toxic` (`< 0.5`) | Runs locally without outbound API calls |
| `llm_judge` | Anthropic SDK (`EVALS_JUDGE_MODEL`, default `claude-haiku-5-5`) with JSON `{score, reasoning}` prompt | `0.0`–`1.0`; `pass` (`>= 0.5`) / `fail` (`< 0.5`) | Disabled cleanly if `EVALS_ANTHROPIC_API_KEY` is empty; configurable `EVALS_JUDGE_SAMPLE_RATE`; retries 3x with backoff and skips span on exhaustion (`evals_judge_errors_total`) instead of polluting `traces.dlq` |

#### Concurrency Without Partition Stalling
Evaluating an LLM span with an external judge API takes hundreds of milliseconds, whereas regex/model scorers take milliseconds. Running evaluators sequentially would limit partition throughput and risk Kafka consumer session timeouts under burst load. `EvalWorker` dispatches evaluators onto a `ThreadPoolExecutor(max_workers=5)` per batch and collects futures before flushing `producer` and committing the offset. Thus, slow `llm_judge` network calls overlap cleanly with local scorers while preserving per-partition offset order.

#### Cold-Start Elimination for HPA Scale-Out (Round 3)
Initially, each new `evals` pod called `Detoxify('original')` on startup and fetched ~420 MB of PyTorch and Hugging Face `bert-base-uncased` assets over the network before passing `/readyz` and consuming messages. Under HPA scale-out, cold pods stalled while partitions remained skewed. Additionally, calling `consumer.list_topics()` from the HTTP health-check thread contended with `librdkafka`'s polling thread and caused `/readyz` hangs.

We resolved both bottlenecks:
1. **`/readyz` non-blocking TCP check**: Replaced `list_topics()` with a 1.0s TCP `socket.create_connection` check (`check_kafka_ready`), isolating health probes from consumer state.
2. **Pre-baked model weights**: `workers/evals/Dockerfile` sets `ENV HF_HOME=/app/.cache/huggingface TORCH_HOME=/app/.cache/torch`, executes `Detoxify('original')` during `docker build`, and enables `ENV HF_HUB_OFFLINE=1` at runtime. New replicas boot offline cleanly without network downloads.

#### Idempotency Under Rebalances
During Kubernetes HPA scale-out (2 to 6 replicas), Kafka triggers a consumer-group rebalance (logged via `on_assign` and `on_revoke` callbacks). Uncommitted in-flight batches may be re-evaluated by the new partition owner, emitting duplicate `EvalResult` messages to `evals.results`. Because ClickHouse `tracewell.evals` uses `ReplacingMergeTree(ingested_at)` (and `ReplicatedReplacingMergeTree` + `Distributed(..., sipHash64(trace_id))` on the 2x2 cluster) with sorting key `(project_id, trace_id, span_id, evaluator)`, queries using `FINAL` automatically collapse duplicates into a single row per `(project_id, trace_id, span_id, evaluator)`.

### 4.3 Stateful Sliding-Window Alerting (`services/alerter`)

`services/alerter` implements project-scoped stateful stream aggregation in Go across three metrics:

| Metric | Window Aggregation | Threshold & Minimum-Sample Guard |
|---|---|---|
| `error_rate` | `error_spans / total_spans` in `[now - windowSeconds, now]` | `value > threshold`, requires **`>= 5` spans** in window |
| `cost_usd` | Sum of generation `usage.cost_usd` in `[now - windowSeconds, now]` | `value > threshold`, **no minimum sample guard** (fires on immediate cost spikes) |
| `p95_latency_ms` | Nearest-rank 95th percentile of raw trace durations (`end_time - start_time`) | `value > threshold`, requires **`>= 5` traces** in window |

#### Design Choices & Tradeoffs
- **Sliding windows vs. tumbling buckets**: Rather than resetting counters on fixed boundary ticks (which miss spikes straddling bucket edges), `WindowTracker` appends timestamped `SpanRecord` and `TraceRecord` entries per project under a `sync.RWMutex`. Evaluation runs both on incoming batches and on a 10-second background ticker over `[now - windowSeconds, now]`, pruning records older than 1 hour. Storing raw trace durations rather than coarse histograms yields exact nearest-rank p95 values with negligible memory footprint per 1-hour window.
- **Minimum-sample guards**: Requiring at least 5 spans for `error_rate` and 5 traces for `p95_latency_ms` prevents single-request cold-start outliers (e.g., 1 failed request = `100%` error rate) from paging operators, whereas `cost_usd` omits the guard so a single runaway generation call still triggers immediately.
- **Database-backed control plane**: `alert_rules` are stored in Postgres (managed via Track D's CRUD API) and polled every 30s (`WHERE enabled = true AND deleted_at IS NULL`). Soft-deleted or disabled rules are removed from memory along with their cooldown state.
- **Delivery durability & deep linking**: When a rule fires outside its `cooldownSeconds` window, the alerter writes the `alert_events` audit row to Postgres **first** (only then starting cooldown), ensuring alert records survive delivery outages. Slack (`{"text": ...}`) and webhook channels retry 3 times with exponential backoff (100ms, 200ms, 400ms) and increment `alerter_delivery_errors_total{channel}` on exhaustion. Slack alerts embed a time-bounded link `<ALERTER_WEB_URL>/traces?from=<RFC3339>&to=<RFC3339>` pointing directly to the EKS or local dashboard.
- **Current limitation (state across restarts)**: Window records and `lastFired` cooldown timestamps reside in process memory; a restart resets windows and cooldown timers (mitigated in production by persisting state in Redis/compacted Kafka state if needed in future work).

---

## 5. Read Path, API Gateway & Dashboard (Track D)

I built the external front door (`gateway/`), the read and multi-tenancy API (`services/query/`), and the Next.js 16 dashboard (`web/`). Every external request, whether from an SDK or the browser, enters through Envoy on port 8080.

### 5.1 Envoy API Gateway (`gateway/envoy.yaml`)

One Envoy listener on port 8080 handles both HTTP/1.1 REST and HTTP/2 gRPC using `codec_type: AUTO`. Routing splits traffic cleanly across three rules:

| Route match | Upstream | Purpose |
|---|---|---|
| `/tracewell.v1.IngestService/` | `ingest:9091` (HTTP/2) | gRPC trace ingestion from `@tracewell/sdk` |
| `POST /v1/ingest` | `ingest:8081` | HTTP trace ingestion from Python and TS SDKs (5 MB buffer limit) |
| `/v1/` | `query:8082` | Auth, tenancy, trace reads, metrics, alerts, and integrity |

Envoy injects `x-request-id` when missing so logs correlate across services, and exposes `/ready` and `/stats/prometheus` on port 9901. A coarse 1,000 req/s local token bucket protects the gateway from runaway traffic. I kept `rate_limited_as_resource_exhausted` off for gRPC so gateway bursts return `UNAVAILABLE` (retryable) rather than `RESOURCE_EXHAUSTED`, which SDKs treat as an oversized payload when no `retry-after` trailer is present. Per-project rate limiting stays inside `ingest-svc` because Envoy does not authenticate API keys or resolve `project_id`.

### 5.2 Authentication, Multi-Tenancy & Query Caching (`services/query`)

`query-svc` accepts two bearer token formats through one middleware (`requireProject`):

1. API keys (`tw_...`) hash via SHA-256 and look up `project_id` in Postgres `api_keys` (cached in memory for 60s, evicted on revocation). The middleware ignores `X-Tracewell-Project` for API keys so a caller cannot override its own project scope.
2. Dashboard sessions (`tws_...`) look up `user_id` in Redis (`sess:<sha256>`, 7-day TTL), require an `X-Tracewell-Project` header (`400` if missing), and check Postgres `memberships` for that project's org. Unauthorized project IDs return `404` instead of `403` so users cannot probe whether another tenant's project exists.

Login (`POST /v1/auth/login`) verifies passwords with `bcrypt` and rate-limits attempts in Redis at 10 per minute per email (`rl:login:<email>:<unix minute>`). Because login and every session route depend on Redis, `/readyz` checks ClickHouse, Postgres, and Redis together.

For ClickHouse reads, every query uses `FINAL` so duplicate rows from Kafka redelivery collapse at read time, and binds timestamps as microsecond integers via `fromUnixTimestamp64Micro(?)`. Trace and session lists use keyset pagination on `(start_time, trace_id)` or `(last_seen, session_id)` instead of `OFFSET`, which degrades on large tables. On `GET /v1/metrics`, filtering by `model` uses `trace_id GLOBAL IN (SELECT trace_id FROM tracewell.spans FINAL ...)` so the subquery stays valid on the 2x2 `Distributed` cluster.

Project-scoped read endpoints (`/v1/traces`, `/v1/sessions`, `/v1/metrics`, `/v1/evals/summary`) cache `200 OK` JSON bodies in Redis for 10 seconds under `qc:<project_id>:<path>:<sha256(sorted query)>`, returning `X-Cache: HIT` or `X-Cache: MISS`. Including `project_id` in the key prevents cross-tenant leaks. If Redis goes down, the cache middleware logs a warning, increments `query_cache_requests_total{result="miss"}`, and serves directly from ClickHouse.

Alert rules, alert events, `/v1/me`, and `/v1/integrity` skip the cache so edits and live DLQ replays show up right away.

### 5.3 Provable Completeness API (`GET /v1/integrity`)

`GET /v1/integrity` scans `tracewell.ingest_batches FINAL` for the active project, grouping by `sdk_instance_id` for the newest 100 instances by `last_seen`. Since each SDK numbers batches from 1, any instance where `max(batch_seq) > count()` has open gaps. ClickHouse only transfers `groupArray(batch_seq)` for instances with a gap (`if(max(batch_seq) > count(), groupArray(batch_seq), emptyArrayUInt64())`), keeping the contiguous path cheap, and `query-svc` computes up to 20 missing sequence numbers per instance.

When `QUERY_PROMETHEUS_URL` is set, `query-svc` runs two instant queries against Prometheus in parallel under a 2-second timeout:

1. Unreplayed DLQ messages: `sum(kafka_topic_partition_current_offset{topic="traces.dlq"}) - (sum(kafka_consumergroup_current_offset{consumergroup="dlq-replayer",topic="traces.dlq"}) or vector(0))`. Using topic offset minus the `dlq-replayer` group offset goes up when a demo gap is injected and drops back to 0 after replay, unlike monotonic counter metrics.
2. Per-group consumer lag: `sum by (consumergroup) (kafka_consumergroup_lag)` for `writer`, `evals`, and `alerter`.

If Prometheus is unset or unreachable, both fields fail open to `null` so ClickHouse completeness data still loads.

### 5.4 Dashboard (`web/`)

The dashboard runs Next.js 16 App Router in standalone mode. Session tokens stay in an `httpOnly` cookie (`tw_session`) and never touch client JavaScript; Server Components and Server Actions in `web/lib/query.ts` attach `Authorization` and `X-Tracewell-Project` on server-to-gateway requests.

Pages cover the full operator loop:
- `/` (Overview): time-range picker (`15m`, `1h`, `6h`, `24h`), model filter, KPI strip, 4 SVG charts (trace volume, error rate, p95/p50 latency, spend), and evaluator score cards. Request timestamps floor to 10-second boundaries so page reloads within the 10-second TTL share the same Redis cache key and hit `X-Cache: HIT`.
- `/traces` and `/traces/[traceId]`: cursor-paginated trace list (supporting `?from=` and `?to=` windows for Slack alert deep links) and a span waterfall with prompt/completion inspection and unified `0..1` evaluator badges (`>= 0.5` green, `< 0.5` red). Unknown or cross-tenant IDs await the fetch before streaming so `notFound()` returns a real HTTP 404.
- `/sessions` and `/sessions/[sessionId]`: multi-turn conversation list and oldest-first turn timeline.
- `/alerts` and `/settings/api-keys`: alert rule CRUD, fired alert history, one-time API key minting, key revocation, and project creation for org owners.
- `/integrity`: live uncached view of active SDK instances, stored vs. expected batches, open gaps, stored traces, DLQ count, per-group consumer lag, and a per-instance table showing green `contiguous` badges or red missing sequence numbers with a manual Refresh button.

---

## 6. End-to-End Integration, Chaos Results & Lessons Learned

*(Placeholder — to be filled after Saturday EKS rehearsal.)*
