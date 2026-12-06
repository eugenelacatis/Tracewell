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

Track B owns everything that runs Tracewell rather than what Tracewell does: `docker-compose.yml`, the Kubernetes and Helm files in `deploy/`, the CI workflows, the k6 load test and the chaos script. The aim is to show, with real failures, that the replication and sharding choices hold. Design decisions are in ADRs [001](adr/001-kafka-event-backbone.md), [002](adr/002-clickhouse-sharded-storage.md) and [004](adr/004-self-hosted-operators-on-eks.md); how to run everything is in [`services/infra.md`](services/infra.md).

### 3.1 One Stack, Three Targets

The same services run in three places, and only the addresses and the storage layout change.

| | Compose (daily development) | kind (local cluster) | AWS EKS (final demo) |
|---|---|---|---|
| Kafka | 1 broker, replication factor 1 | 3 brokers (Strimzi, KRaft), factor 3, `min.insync.replicas=2` | same as kind |
| ClickHouse | 1 node | 2 shards x 2 replicas + 3 Keeper nodes (Altinity operator) | same as kind |
| Postgres, Redis | 1 each | 1 each (Helm chart) | 1 each (Helm chart) |
| Apps | built locally | built locally, loaded into kind | `linux/amd64` images from GHCR |
| Reached through | `localhost` ports | `localhost:8080` (gateway), `:3000` (web), `:3300` (Grafana) | two Network Load Balancers |
| Autoscaling | none | HPA on `ingest` and `evals` | same as kind |

Services read all configuration from environment variables, so a service doesn't know which target it is on. Table names are the same in all three: compose uses a plain `ReplacingMergeTree`, while the cluster puts a `Distributed` table over replicated local tables under the same name.

### 3.2 Kafka: a Replicated Event Log

Ingest writes to Kafka and returns `202` once the write is acknowledged by all in-sync replicas. It never writes to ClickHouse, so the writer, the evaluators and the alerter each consume at their own pace.

The settings below are for kind and EKS; compose runs a single broker with factor 1 and the same topic names.

| Setting | Value | Reason |
|---|---|---|
| Brokers | 3, KRaft, each broker and controller | no ZooKeeper to run; one broker can be lost |
| Topics | `traces.raw`, `evals.results`, `traces.dlq`: 6 partitions, factor 3, `min.insync.replicas=2` | with `acks=all`, one lost broker causes no failed write |
| Key | `project_id` | one project stays in one partition and in order |
| Topic creation | only from `KafkaTopic` resources | a stray client can't create a topic |
| Message size | `traces.raw` 6 MiB, `traces.dlq` 8 MiB | ingest accepts bodies up to 5 MB |

**Trade-offs.** Keying by project means one tenant can't use more than one partition's throughput, so the per-project rate limit in ingest (200 requests per second by default) is what protects the partition. A consumer group can use at most 6 members, which is why the evals HPA stops at 6. Losing two of three brokers stops writes: ingest returns a 5xx and the SDKs retry for about 15 seconds before dropping the batch (see [ADR 003](adr/003-at-least-once-and-completeness.md)).

### 3.3 ClickHouse: 2 Shards x 2 Replicas

Every table is a `ReplicatedReplacingMergeTree` on each replica with a `Distributed` table over it, and a 3-node Keeper coordinates replication.

- **Shard key `sipHash64(trace_id)`.** All rows of one trace land on one shard. This matters for correctness, not only balance: a `ReplacingMergeTree` removes duplicates only inside one shard, and Kafka redelivers messages, so a redelivered row must reach the shard that holds the original or `FINAL` would count it twice.
- **Writer rule.** The writer inserts into the `Distributed` table with `distributed_foreground_insert = 1`. The insert returns only when the shard has the rows, so "commit the Kafka offset only after the write is durable" stays true.
- **Keeper with 3 nodes** keeps a majority when one pod is lost. If it loses two, the replicated tables turn read-only; inserts fail, the writer retries and dead-letters, and Kafka holds the data meanwhile.

**Trade-offs.** Reads need `FINAL`, whose cost grows with the data. Replication is asynchronous, so a replica can briefly lag. A query over one project asks both shards, and only trace detail reads a single shard. Resharding is manual: adding a shard does not move existing rows.

### 3.4 Autoscaling (HPA)

`ingest` scales from 1 to 4 replicas and `evals` from 2 to 6, both at 60% CPU, using metrics-server. The maximum of 6 for `evals` equals the number of `traces.raw` partitions, since a seventh replica would get no partition.

Three details matter:
- **The percentage is of the CPU request**, which is 50m. Sixty percent is about 30m, so the HPAs scale under light load. That suits a demo, but it is not a capacity figure and is not reported as one.
- **The Helm chart leaves `replicas` unset** for these two Deployments (`autoscaled: true`), so a `helm upgrade` doesn't reset what the HPA chose.
- **A new `evals` pod must be ready quickly.** Track C pre-bakes the Detoxify weights into the image (Section 4.2), and the pod limit is 1536Mi because the model is killed at 512Mi.

### 3.5 Load Test and Tenant Isolation

`loadtest/k6.js` sends real `IngestBatch` JSON through `POST /v1/ingest` in two scenarios.

| Scenario | What it does | Passes if |
|---|---|---|
| `fanout_load` | spreads requests evenly over 12 tenants (`proj_load_61` to `72`), 300 requests per second by default | at least 99% of requests get `202` |
| `noisy_neighbor` | floods `proj_demo` at 500 requests per second while a second scenario times `proj_dev` at 10 requests per second | the flood gets `429`s, and the `proj_dev` probe has p95 under 100 ms and no failures |

The tenants are numbered 61 to 72 because those 12 IDs hash, with Kafka's murmur2 partitioner, to exactly 2 per partition (0: 67, 69; 1: 62, 65; 2: 66, 70; 3: 68, 71; 4: 61, 72; 5: 63, 64). Using 01 to 12 would leave a partition empty and an evals replica idle. The Envoy gateway also caps all traffic at 1000 requests per second, so the default rate stays well below it.

**Measured so far** (ingest on a local compose stack with one broker, called directly, not through the gateway or a cluster):

| Check | Result |
|---|---|
| Partitions advanced | all 6, from 0 to 998, 998, 998, 4155, 998 and 1150; the four load-only partitions each got exactly 996 traces (2 tenants x 498) plus 2 preflight traces |
| `fanout_load` | 5,976 requests, 0% failed |
| `noisy_neighbor` flood | 3,156 accepted (about 210 per second, the 200 per second limit) and 4,345 rejected with `429` |
| `noisy_neighbor` probe | p95 2.76 ms against the 100 ms target, 0% failed (loopback on one machine, so this shows the limiter isolates the tenant, not what latency a real network gives) |

### 3.6 Resilience

The table lists each failure we designed for, what should happen, and how far that has been verified.

| Failure | Expected behavior | Mechanism | Verified |
|---|---|---|---|
| Redis down | ingest keeps accepting traces | rate-limit errors are counted and the request passes (fail open) | yes, compose: 20 of 20 requests accepted, `ingest_rate_limit_errors_total` +20 |
| Redis restarted, seen from the dashboard | `query` goes briefly unready; users probably have to log in again | `query`'s `/readyz` pings Redis, and sessions are stored only in Redis, which has no persistence | not tested |
| Writer process killed | no trace lost, none doubled | offset committed only after the insert, duplicates collapse | yes, by Track A (ADR 003): 100 of 100 stored, no duplicates |
| One Kafka broker lost | no failed write, no lost trace | factor 3, `min.insync.replicas=2`, `acks=all` | not yet (needs kind or EKS) |
| One ClickHouse replica lost | reads and writes continue on the other replica | replicated tables, insert through the `Distributed` table | not yet |
| A consumer is slow or down | lag rises, then drains, nothing lost | independent consumer groups on a durable log | not yet |
| Two brokers lost | writes stop; SDKs retry about 15 s, then drop | `min.insync.replicas=2` | by design, not tested |
| Keeper loses its majority | tables read-only; writer retries then dead-letters | replication metadata is in Keeper | by design, not tested |

`deploy/scripts/chaos-demo.sh` runs the unverified rows together. It sends 500 tagged traces through the gateway at about 20 per second while it deletes one Kafka broker (at 3 s), one ClickHouse replica (at 8 s) and the Redis pod (at 13 s). The sender retries like the SDKs, resending the identical batch, so a retry becomes a duplicate that the storage layer must collapse. It exits 0 only if all of these hold:

1. every trace was accepted by ingest;
2. `count()` is exactly 500 in `tracewell.traces FINAL` for this run's tag, so nothing was lost and nothing doubled;
3. the replicas of each shard hold the same rows;
4. `ingest_rate_limit_errors_total` increased, which proves ingest failed open instead of dropping requests;
5. the broker, replica and Redis pod all came back;
6. `deploy/scripts/cluster-proof.sh` still shows that rows are sharded across both shards and replicated within each.

The results of this run on kind and on EKS are reported in Section 6. They are not in this section because the script has so far only had its sending, retry and fail-open logic tested against a compose stack, and no run against a cluster is recorded.

### 3.7 Running on AWS EKS

`deploy/eks/up.sh` creates the cluster and deploys the same chart with `values-eks.yaml`; `deploy/eks/down.sh` removes it.

- **Cluster.** 3 `t3.large` nodes, one in each of 3 availability zones. The stack is about 38 pods, and a node's pod limit (a VPC CNI limit) is 11 on `t3.small`, 17 on `t3.medium` and 35 on `t3.large`. There is no NAT gateway, to save its hourly charge.
- **Storage.** A default `gp3` StorageClass through the EBS CSI driver, with `WaitForFirstConsumer`, so each of the 11 volumes is created in the zone of its pod. EKS's own `gp2` default is switched off first, because two defaults make claims fail.
- **Images.** GitHub Actions builds `linux/amd64` images and pushes them to GHCR on every change to `main`. An image built on Apple Silicon fails on EC2 with `exec format error`.
- **Entry points.** Two Network Load Balancers, for the gateway and the dashboard. They work at layer 4, so HTTP/2 should pass through for gRPC. Only the traffic ports are public; Envoy's admin port stays inside the cluster.
- **Cost control.** The cluster bills by the hour, roughly $0.40 at on-demand prices (an estimate, not measured). Everything is tagged `project=tracewell`, and `down.sh` deletes in dependency order: load balancers first, then Kafka, ClickHouse and every volume while the EBS driver is still running, then the cluster. It then asks AWS directly whether any node, load balancer, EBS volume or CloudFormation stack is left, and exits non-zero if so. Deleting the cluster before the volumes would orphan them and leave them billing.

### 3.8 Limitations and What Is Not Yet Verified

- **No measurements from a live cluster are recorded for Sections 3.2, 3.3 and 3.7.** The kind setup was written against the operators' documentation and a local kind cluster was created from it, but no results from it are recorded here. The EKS cluster is first created on Saturday, Dec 5. What has been checked and recorded is offline: Helm lint, `kubeconform`, `eksctl --dry-run`, shell syntax, and the teardown check against canned AWS responses.
- **The numbers in 3.5 come from one broker on one laptop**, not from the target environment. No throughput limit has been measured.
- **Postgres and Redis are single instances.** Redis loss is absorbed by failing open; Postgres loss makes ingest return `503` for any API key not in its 60 second cache.
- **The public endpoints use plain HTTP**, including the dashboard login. This is acceptable only for a short-lived demo.
- **Data is demo data.** There are no backups, no retention tuning (Kafka keeps the default 7 days) and small volumes (2Gi for Kafka and ClickHouse).
- **Stateful pods are tied to the zone of their EBS volume**, so a lost node's pod can stay pending until a node exists in that zone.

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
- `/overview` (Overview): time-range picker (`15m`, `1h`, `6h`, `24h`), model filter, KPI strip, 4 SVG charts (trace volume, error rate, p95/p50 latency, spend), and evaluator score cards. Request timestamps floor to 10-second boundaries so page reloads within the 10-second TTL share the same Redis cache key and hit `X-Cache: HIT`.
- `/traces` and `/traces/[traceId]`: cursor-paginated trace list (supporting `?from=` and `?to=` windows for Slack alert deep links) and a span waterfall with prompt/completion inspection and unified `0..1` evaluator badges (`>= 0.5` green, `< 0.5` red). Unknown or cross-tenant IDs await the fetch before streaming so `notFound()` returns a real HTTP 404.
- `/sessions` and `/sessions/[sessionId]`: multi-turn conversation list and oldest-first turn timeline.
- `/alerts` and `/settings/api-keys`: alert rule CRUD, fired alert history, one-time API key minting, key revocation, and project creation for org owners.
- `/integrity`: live uncached view of active SDK instances, stored vs. expected batches, open gaps, stored traces, DLQ count, per-group consumer lag, and a per-instance table showing green `contiguous` badges or red missing sequence numbers with a manual Refresh button.

### 5.5 Landing Page and Public Demo Access (Robbie Tambunting)

The tracks overlapped here: Robbie (Track B) built this inside `web/`, with Track D reviewing. The course asked for the deployed app to be usable without an account, so a grader can go from the public URL to live data without a login form.

- **Landing page at `/`.** A single page that explains the completeness check, shows measured results from Sections 3.5 and 3.6, and has one main button. The overview moved to `/overview`. The hero animation plays the integrity check: batch 7 of 12 goes missing, then `dlq-replay` restores it.
- **Guest sign-in instead of removing auth.** Authentication carries tenant isolation, which is one of the concepts we demo (Section 5.2), so it stays. With `WEB_DEMO_MODE=true`, `GET /demo` signs the visitor in on the server as the seeded `org_dev` user, and every redirect that used to go to `/login` goes to `/demo`. A `proj_demo` URL still returns `404`. Because sessions live only in Redis, a Redis restart used to log everyone out; in demo mode the next click silently signs the visitor back in.
- **Fewer controls for a shared account.** API key and project management and sign-out are hidden, and their server actions refuse to run. Alert rules stay editable for the Slack demo.
- **No dead buttons.** The landing page probes `query-svc` through the gateway (1 s timeout, cached 10 s) before it shows the dashboard button. When the probe fails, the button becomes a link to the recorded demo or to the source.

**Trade-off.** Hiding controls doesn't stop a visitor from copying their session cookie and calling the API directly. That's acceptable for a demo that runs for a few days on seed data, but a real deployment would add a `guest` role that `query-svc` enforces on writes.

---

## 6. End-to-End Integration, Chaos Results & Lessons Learned

*(Placeholder — to be filled after Saturday EKS rehearsal.)*
