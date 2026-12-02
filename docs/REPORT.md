# Tracewell: Project Report

**Course:** CMPE 273 — Distributed Systems  
**Team:** Eugene Lacatis (Track D), Rosnita Dey (Track C), Robbie Tambunting (Track B), Lucas Nguyen (Track A)

---

## 1. System Overview & Architecture

*(Placeholder — final cross-track introduction to be merged with Tracks A, B, and D.)*

---

## 2. Write Path & Provable Completeness (Track A)

*(Placeholder — Track A section.)*

---

## 3. Infrastructure, Replication, Sharding & HPA (Track B)

*(Placeholder — Track B section.)*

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

*(Placeholder — Track D section.)*

---

## 6. End-to-End Integration, Chaos Results & Lessons Learned

*(Placeholder — to be filled after Saturday EKS rehearsal.)*
