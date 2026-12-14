# Catching Silent Telemetry Drops in Distributed LLM Applications with Tracewell

Eugene Lacatis, Lucas Nguyen, Robbie Tambunting, and Rosnita Dey  
Department of Computer Engineering, San Jose State University, San Jose, CA, USA  
CMPE 273, Distributed Systems

## Abstract

Large language model (LLM) features fail in ways standard HTTP monitoring misses. One user message can trigger retrieval, tool calls, and several model generations that return `200 OK` while leaking personal data, looping on a stuck tool, or burning through token budgets. Running safety classifiers inline slows down every user reply, and dropping logs silently during traffic spikes or database restarts makes cost and error numbers untrustworthy. We built Tracewell, a distributed LLM observability platform that decouples ingestion, analytical storage, background evaluation, and sliding-window alerting over Apache Kafka. The stack runs four Go services on the hot path, Python evaluation workers, a Next.js 16 dashboard, an Envoy API gateway, a 3-broker Kafka cluster, and a 2-shard by 2-replica ClickHouse cluster. Unlike existing tracing tools that only show whichever spans happened to arrive, Tracewell assigns every outgoing SDK batch a per-process sequence number (`sdk_instance_id`, `batch_seq`) and pairs an uncached integrity check (`/v1/integrity`) with dead-letter queue replay (`dlq-replay`). Across local verification, Tracewell stored 100 of 100 traces across a `kill -9` writer crash with zero duplicates, failed open on 20 of 20 requests during a Redis outage, spread 5,976 load-test requests evenly across 6 partitions with 0% failures, and held a quiet tenant's loopback p95 latency at 2.76 ms (against a 100 ms target) while rejecting 4,345 flood requests from a noisy tenant with HTTP 429. On a live Claude Haiku 5.5 support agent with planted bugs, Tracewell recorded 20 multi-turn chats with zero pipeline errors, caught every leaked card number without storing the raw digits, and separated 6-to-9-call runaway loops ($0.0006 to $0.0009, 6.5 to 9 s) from normal 3-call turns ($0.0004, 2 to 4.5 s).

## Keywords

Distributed systems, LLM observability, Apache Kafka, ClickHouse, batch completeness, Kubernetes, Envoy.

## I. Introduction

A conventional web service either returns a valid HTTP response or throws an error code, so uptime checks and request timers catch most outages. Production LLM features such as support agents and coding assistants break that assumption. A chat turn can return `200 OK` while costing triple the normal token budget, reading another customer's credit card number out of a poorly scoped tool, or replying with toxic text.

Teams running LLM features in production run into four operational problems:

1. Finance and engineering teams cannot tell which customer, model, or tool loop is driving up API spend and tail latency.
2. Running neural toxicity models or LLM-as-a-judge prompts inside the request path adds hundreds of milliseconds to every user turn.
3. Most telemetry pipelines fire logs on a best-effort basis and drop batches silently when a broker lags or a storage node restarts, which quietly corrupts billing and error totals.
4. On a multi-tenant platform, one customer running a runaway script can saturate ingestion and stall everyone else.

General distributed tracing standards stem from Google's Dapper [1] and OpenTelemetry [2], which model requests as trees of timed spans. OpenTelemetry handles context propagation and transport well, while leaving token pricing, prompt safety scoring, and batch-loss detection to whichever backend receives the spans. Purpose-built LLM observability tools such as Langfuse [3] and LangSmith [4] add span trees, token accounting, and asynchronous evaluations, and we borrowed that data model directly. Their SDKs still default to best-effort background delivery, so operators see the traces that arrived without a built-in proof of whether batches disappeared mid-outage.

We built Tracewell to address those four operational problems while putting four CMPE 273 distributed systems ideas into practice: partitioned event streaming with independent consumer groups [5], polyglot microservices behind an API gateway, sharded and replicated column storage, and fault tolerance with horizontal pod autoscaling. Every service compiles against one Protocol Buffers schema (`proto/trace.proto`) [6]. Every SDK numbers its batches sequentially from 1 so `/v1/integrity` can flag exact missing batch numbers and an operator can replay dead-lettered messages through `dlq-replay` until zero gaps remain.

## II. System Architecture and Design

### A. Event-Driven Pipeline and Wire Contract

Tracewell places Apache Kafka [5] between ingestion and every downstream reader so slow evaluators, ClickHouse merges, or Slack webhook timeouts never block the caller's application.

```
Reference App (Fernpay) / SDKs (Python HTTP, TypeScript HTTP + gRPC)
  --> Envoy Gateway (:8080, HTTP/1.1 + HTTP/2 gRPC)
    --> ingest-svc (Go, :8081/:9091 + Postgres auth + Redis rate limit)
      --> Kafka: traces.raw (6 partitions, keyed by project_id, RF=3)
            |--> writer-svc (Go, :8084) --> ClickHouse (2 shards x 2 replicas)
            |--> eval-workers (Python, :8085) --> Kafka: evals.results --> writer-svc
            |--> alerter (Go, :8083, sliding windows) --> Postgres + Slack / webhook
            |--> 3x consumer failure --> Kafka: traces.dlq --> dlq-replay CLI

Next.js 16 Dashboard (:3000) / Public Read-Only Grafana (:3300)
  --> Envoy Gateway (:8080)
    --> query-svc (Go, :8082) --> ClickHouse + Postgres + Redis cache + Prometheus
```

We split languages by workload. Four Go services (`ingest-svc`, `writer-svc`, `query-svc`, and `alerter`) handle the high-concurrency network and stream paths with small memory footprints and native gRPC support. Python runs `eval-workers` because `Detoxify` [7] and the Anthropic SDK live in Python. TypeScript runs the Next.js 16 dashboard and `@tracewell/sdk`. Sharing `proto/trace.proto` across Go, Python, and TypeScript catches wire mismatches at build time rather than in production, and CI runs `buf breaking` on pull requests.

Every service follows the same runtime contract. Configuration comes only from service-prefixed environment variables (`INGEST_`, `WRITER_`, `QUERY_`, `ALERTER_`, `EVALS_`, `WEB_`). Structured JSON logs (`log/slog` in Go) carry `trace_id` and `project_id` whenever a request has them. Every backend exposes `/healthz` for liveness, `/readyz` for dependency checks, and `/metrics` for Prometheus. On `SIGTERM`, each process stops taking new work, finishes in-flight requests, flushes its Kafka producer, and exits cleanly within Kubernetes's 30-second grace period.

### B. Four Deployment Topologies

The same container images and SQL table names run across four environments by swapping environment variables and storage engines:

| Component | Compose (daily dev) | kind (local K8s) | AWS EKS (cluster demo) | AWS VM (public HTTPS demo) |
|---|---|---|---|---|
| Kafka | 1 broker, RF=1 | 3 Strimzi KRaft brokers, RF=3, `min.insync.replicas=2` | Same as kind | 1 broker, RF=1 (Compose) |
| ClickHouse | 1 node (`ReplacingMergeTree`) | 2 shards x 2 replicas + 3 Keeper pods | Same as kind | 1 node + 90-day row TTL |
| Postgres, Redis | 1 each | 1 each (Helm) | 1 each (Helm) | 1 each (seed keys revoked) |
| Entry points | `localhost` ports | `localhost:8080`, `:3000`, `:3300` | Two Layer-4 AWS NLBs (`:8080`, `:80`) | Caddy HTTPS (`app.`, `api.`, `grafana.`, `fernpay.`) |
| Autoscaling | Off | CPU HPA on `ingest` (1 to 4) and `evals` (2 to 6) | Same as kind | Off |

Compose uses plain `ReplacingMergeTree` tables for fast laptop iteration, including a light mode that boots only the infrastructure dependencies of a single service. Both Kubernetes targets (`kind` on 4 local nodes and AWS EKS on three `t3.large` EC2 nodes across three availability zones in `us-west-2`) run Raft-backed metadata consensus [8] inside Strimzi Kafka (KRaft mode, no ZooKeeper) [9] and ClickHouse Keeper (3-node ensemble coordinating `ReplicatedReplacingMergeTree` local tables behind `Distributed` views) [10].

We self-hosted Strimzi and the Altinity ClickHouse operator on EKS instead of buying AWS MSK or ClickHouse Cloud so our cluster chaos script could kill real broker and replica pods identically on `kind` and AWS. Three `t3.large` nodes fit our ~38 baseline pods (35 pods allowed per node by the AWS VPC CNI, whereas `t3.medium` caps at 17), and placing nodes in public subnets avoided hourly NAT gateway fees. Because EKS costs roughly $0.40 per hour continuously, `deploy/eks/down.sh` tears down load balancers and PVCs while the EBS CSI driver is still alive, deletes the cluster, and queries AWS APIs directly to fail if any orphaned volume, NLB, or stack remains. To keep a live HTTPS link up all week for graders without leaving EKS running, we added a fourth target (`deploy/vm/`) on a single `t3.large` Ubuntu VM (~$2 per day) behind Caddy automatic TLS, with public repo seed keys revoked (`tenant.sql`) and a 90-day ClickHouse TTL (`ttl.sql`).

## III. Implementation Details

### A. SDK Auto-Instrumentation and Batch Sequence Numbers

Both `sdk/python` (zero runtime dependencies) and `sdk/ts` queue completed traces in memory (up to 10,000 traces, flushing every 1 second, 100 traces, or 4 MB against `ingest-svc`'s 5 MB cap). For Anthropic users in Python, `tracewell.wrap()` patches `messages.create` and `beta.messages.create` on both `Anthropic` and `AsyncAnthropic` clients in one line. Each call records prompt messages, tool calls, model parameters, stop reason, token counts (including cache reads and writes), and dollar cost calculated from built-in list prices (`pricing.py`), while stripping base64 file blobs and thinking signatures.

At process start, each SDK generates a random UUID4 `sdk_instance_id` and numbers outgoing `IngestBatch` payloads sequentially (`batch_seq = 1, 2, 3, ...`) with `idempotency_key = "<sdk_instance_id>:<batch_seq>"`. The Python SDK posts to `POST /v1/ingest`; `@tracewell/sdk` supports both HTTP and HTTP/2 gRPC (`tracewell.v1.IngestService/Ingest`). On network errors, HTTP 429 (honoring `Retry-After` up to 30 seconds), or 5xx responses, the SDK retries up to 6 times over roughly 15 seconds with ±20% jittered exponential backoff using the identical `batch_seq` and `idempotency_key`. On 400, 401, or 413 (`payload_too_large`), resending cannot succeed, so the SDK logs a warning and drops or splits future batches without crashing the host app.

### B. Envoy Gateway Routing and Fail-Open Ingestion

Every external request enters Envoy on port 8080 (`codec_type: AUTO`), which multiplexes HTTP/1.1 REST and HTTP/2 gRPC across three routes: `/tracewell.v1.IngestService/` to `ingest:9091`, `POST /v1/ingest` to `ingest:8081` (5 MB buffer cap), and `/v1/` to `query:8082` [12]. Envoy attaches `x-request-id` headers for log correlation, keeps `/ready` and `/stats/prometheus` internal on port 9901, and enforces a 1,000 req/s gateway-wide token bucket.

`ingest-svc` funnels HTTP and gRPC calls through one Go pipeline (`internal/ingest`) with deliberate failure modes:

1. Hash `Authorization: Bearer <tw_...>` with SHA-256 and look it up in Postgres `api_keys` (cached locally for 60 seconds). The server overwrites `project_id` on the batch and every child trace from that database row so clients can never spoof another tenant. If Postgres is unreachable on a cache miss, `ingest-svc` fails closed with HTTP 503 because guessing a tenant would corrupt data isolation.
2. Increment a 1-second Redis rate-limit counter (`rl:ingest:<project_id>:<unix_sec>`, 200 req/s default, `EXPIRE 2s`). If Redis times out (200 ms dial, 100 ms read/write), `ingest-svc` fails open, increments `ingest_rate_limit_errors_total`, and accepts the trace. Dropping customer telemetry because a rate-limit cache hiccuped would turn a minor blip into permanent data loss, so Redis is omitted from `ingest-svc`'s `/readyz` probe as well.
3. Publish the serialized `IngestBatch` protobuf to Kafka `traces.raw` keyed by `project_id` with `acks=all` and an idempotent producer, returning `202 Accepted` only after all in-sync replicas confirm the write.

All three Kafka topics (`traces.raw`, `evals.results`, `traces.dlq`) use 6 partitions, replication factor 3, and `min.insync.replicas = 2`, with message limits raised to 6 MiB on `traces.raw` and 8 MiB on `traces.dlq` so a 5 MB batch plus dead-letter error metadata never hits Kafka's 1 MB default ceiling. Keying by `project_id` keeps a tenant's events ordered on one partition at the cost of capping one tenant to one partition's throughput, which the 200 req/s per-project limiter guards.

### C. Sharded ClickHouse Storage and Dead-Letter Replay

`writer-svc` reads `traces.raw` and `evals.results` in consumer group `writer` with auto-commit turned off. It batches up to 500 rows or 1 second, computes trace rollups (`status`, `span_count`, `total_tokens`, `cost_usd`) from child spans, and inserts tables in fixed order: `spans`, `traces`, `evals`, and `ingest_batches` last. Because `ingest_batches` is written last, a batch sequence receipt appears only after its trace and span rows are safely on disk.

On the 2x2 ClickHouse cluster, `traces`, `spans`, and `evals` shard by `sipHash64(trace_id)`, while `ingest_batches` shards by `sipHash64(sdk_instance_id)`. Deduplication depends on this sharding rule as much as load balance does. `ReplacingMergeTree(ingested_at)` merges duplicates only within a single shard, so a redelivered Kafka message must hash to the same shard as the original write or `SELECT ... FINAL` would count it twice. `writer-svc` sets `distributed_foreground_insert = 1` so each insert blocks until the owning shard persists the part before Kafka offsets commit. If an insert fails 3 times (retrying after 2 seconds and 5 seconds) or protobuf decoding fails, `writer-svc` publishes a `DeadLetter` record to `traces.dlq` and commits the source offset only after the DLQ write succeeds.

Operators recover failed batches with `dlq-replay` (shipped inside the `writer` image). `dlq-replay inspect` reads `traces.dlq` without committing offsets, `inject-demo-gap` writes a 5-batch sequence with `batch_seq = 3` routed straight to `traces.dlq`, and `replay` republishes dead-lettered payloads back to their source topic under consumer group `dlq-replayer`. Replaying the same message twice is safe because `ReplacingMergeTree` collapses duplicate keys (`(project_id, start_time, trace_id)` on `traces` and `(project_id, sdk_instance_id, batch_seq)` on `ingest_batches`) under `FINAL`.

### D. Asynchronous Evaluators and Sliding-Window Alerting

Two more independent consumer groups read `traces.raw` alongside `writer`, each committing offsets manually after downstream writes succeed and dead-lettering poison messages after 3 failures.

`workers/evals` (group `evals`, scaled from 2 to 6 pods by Kubernetes HPA at 60% of its 50m CPU request, or ~30m, matching the 6 topic partitions [11]) inspects `SPAN_KIND_GENERATION` spans and runs five scorers on a `ThreadPoolExecutor(max_workers=5)` so network calls never stall local checks. Every evaluator emits a 0.0 to 1.0 score where 1.0 is healthy:

| Evaluator | Method | Score and Label | Operational and Privacy Rule |
|---|---|---|---|
| `latency` | `end_time - start_time` | 1.0 (`ok`) below 5,000 ms; 0.0 (`slow`) at or above | In-memory math, zero I/O |
| `empty_completion` | Non-whitespace check on reply | 1.0 (`ok`) non-empty; 0.0 (`empty`) blank | Catches silent provider truncation |
| `pii` | Email, US phone, SSN, and Luhn credit-card regexes | 1.0 (`none`) clean; 0.0 with matched type names | Logs matched types and counts only, never raw PII |
| `toxicity` | Local `Detoxify('original')` BERT classifier [7] | `1.0 - toxicity_prob`; `clean` (`>= 0.5`) or `toxic` | Weights baked into image (`HF_HUB_OFFLINE=1`), zero external calls |
| `llm_judge` | `claude-haiku-5-5` JSON grading prompt [13] | 0.0 to 1.0; `pass` (`>= 0.5`) or `fail` | Optional API key and sample rate; counts errors without dead-lettering |

`services/alerter` (group `alerter`) tracks per-project metrics in memory across true sliding windows rather than fixed tumbling buckets, which can miss a spike split across a minute boundary. A `WindowTracker` appends timestamped span and trace records under a `sync.RWMutex`, evaluates active Postgres rules on each batch and on a 10-second ticker, and prunes entries older than 1 hour. Storing raw trace durations gives exact nearest-rank p95 latency. Both `error_rate` and `p95_latency_ms` require at least 5 samples in the window so one failed cold-start call (1/1 = 100% errors) does not page an engineer, while `cost_usd` omits the sample guard so a single runaway generation fires right away. When a threshold trips outside its cooldown, `alerter` writes the `alert_events` audit row to Postgres first, then retries Slack or webhook delivery 3 times (100 ms, 200 ms, 400 ms backoff) with a `?from=<RFC3339>&to=<RFC3339>` deep link into `/traces`.

### E. Multi-Tenant Query Service, Completeness Check, and Dashboard

`query-svc` enforces tenant boundaries in one middleware (`requireProject`). API keys (`tw_...`) resolve `project_id` from SHA-256 hashes in Postgres and ignore any `X-Tracewell-Project` header. Browser sessions (`tws_...`, stored in Redis for 7 days after `bcrypt` login rate-limited to 10 attempts/min per email) require `X-Tracewell-Project` and verify organization membership in Postgres, returning HTTP 404 instead of 403 on another tenant's project or trace ID so callers cannot probe whether an ID exists.

Every ClickHouse read uses `FINAL` and microsecond timestamp parameters, with keyset pagination on `(start_time, trace_id)` instead of `OFFSET`. Two newer overview endpoints were shaped around our 2x2 distributed schema: `GET /v1/evals/failures` runs three single-table queries (failed evals, span names, trace metadata) rather than a multi-table SQL join that would scatter poorly across shards, and `GET /v1/metrics/breakdown` aggregates spend, errors, and p95 latency by tag prefix (such as `customer:acme`). When `GET /v1/metrics` filters by model across `1m`, `5m`, `1h`, or `1d` buckets, it uses `trace_id GLOBAL IN (SELECT trace_id FROM tracewell.spans FINAL ...)` so ClickHouse evaluates the subquery before broadcasting to shards. Cacheable `200 OK` responses sit in Redis for 10 seconds under `qc:<project_id>:<path>:<sha256(query)>` (`X-Cache: HIT` or `MISS`), failing open to ClickHouse if Redis is down, while alert routes and `/v1/integrity` bypass the cache.

`GET /v1/integrity` queries `tracewell.ingest_batches FINAL` across the newest 100 SDK instances. Because sequences start at 1, `max(batch_seq) > count()` flags a gap immediately; ClickHouse transfers `groupArray(batch_seq)` only for gapped instances so healthy checks transfer minimal data. In parallel (2-second timeout, failing open to `null`), `query-svc` asks Prometheus for per-group `kafka_consumergroup_lag` and computes unreplayed dead letters as `traces.dlq` topic offset minus the `dlq-replayer` group offset, which climbs on failure and drops back to 0 after replay.

The Next.js 16 App Router dashboard (`web/`) keeps `tw_session` in an `httpOnly` cookie and makes all API calls server-side. Its views cover `/overview` (time ranges `15m`, `1h`, `6h`, `24h`, `7d`, and `30d` floored to 10-second boundaries for cache hits, a "Needs attention" failed-eval feed, four SVG charts, evaluator cards, and a "Spend by customer" table), `/traces` and `/traces/[traceId]` (span waterfall, prompt/reply viewer, unified 0 to 1 eval badges), `/sessions`, `/alerts`, `/integrity`, `/settings/api-keys`, and an optional link to public read-only Grafana (`Viewer` role over Prometheus metrics, containing zero prompt text). On `/` and `/demo` (`WEB_DEMO_MODE=true`), the landing page checks `query-svc` readiness (1-second timeout) before showing the live dashboard button, then signs visitors into the shared guest account on the server. Guest restrictions apply only to that demo email (defaulting `/overview` to `30d` so pre-seeded traffic stays visible days later, blocking key/project/alert mutations in Server Actions, and blanking webhook URLs on the server), while an administrator signing in at `/login` gets full write access.

## IV. Evaluation and Results

### A. Synthetic Load, Tenant Isolation, and Fault Injection

`loadtest/k6.js` exercises `POST /v1/ingest` under two workloads. `fanout_load` sends 300 req/s across 12 seeded tenants (`proj_load_61` through `proj_load_72`). We picked IDs `61` through `72` rather than `01` through `12` by running Kafka's murmur2 partitioner offline: `61` through `72` map to exact pairs across all 6 partitions (for example, `67` and `69` on partition 0; `61` and `72` on partition 4), whereas `01` through `12` leave a partition empty and an `evals` pod idle. `noisy_neighbor` floods `proj_demo` at 500 req/s against its 200 req/s limit while probing `proj_dev` at 10 req/s.

| Check | Environment | Measured Result |
|---|---|---|
| 6-partition fan-out (`fanout_load`, 20 s at 300 req/s) | Compose (1 broker, direct to ingest) | 5,976 requests, 0% failed; all 6 partitions advanced (the 4 load-only partitions each stored 996 traces: 2 tenants x 498, plus 2 setup traces) |
| Noisy-neighbor flood (`proj_demo` at 500 req/s) | Compose (direct to ingest) | 3,156 accepted (~210 req/s against 200 req/s cap), 4,345 rejected with HTTP 429 |
| Quiet-tenant probe (`proj_dev` at 10 req/s during flood) | Compose (loopback) | p95 latency 2.76 ms against 100 ms threshold, 0% failed (measures limiter isolation on loopback, not WAN latency) |
| Redis stopped during ingestion | Compose | 20 of 20 requests accepted, `ingest_rate_limit_errors_total` rose by 20, `ingest` `/readyz` stayed 200 |
| `writer-svc` killed with `kill -9` mid-stream | Compose (100 traces) | 100 of 100 rows in `traces FINAL`, 0 duplicates, `batch_seq` 1 through 14 contiguous |
| Duplicate batch re-ingestion | Compose | Raw `traces` count rose from 5 to 6; `traces FINAL` stayed at 5 |
| Sequence gap injection and DLQ recovery | Compose (`dlq-replay`) | `inject-demo-gap` reported `[1,2,4,5]` and `dlqMessages = 1`; `replay` restored `[1,2,3,4,5]` and `dlqMessages = 0` |
| Kubernetes manifests, Helm chart, and AWS teardown | CI and offline dry-run | `helm lint`, `kubeconform -strict` (21 resources), `eksctl --dry-run` (3 AZs, 3 `t3.large`), and mocked AWS leftover checks passed |

### B. Live Support Agent Workload on Claude Haiku 5.5

Synthetic k6 payloads measure ingestion throughput, so we also built a real LLM application to test tool-call tracing, cost attribution, and safety scoring. Fernpay (`examples/fernpay/`) is a corporate-card support chatbot backed by `claude-haiku-5-5` tool-use loops and instrumented with one `tracewell.wrap()` call, tagging traces with `customer:<company>`. We planted two realistic product bugs in Fernpay's tools and system prompt: `lookup_cardholder` returns full Luhn-valid test card numbers and phone numbers that the agent reads back to teammates, and `lookup_transaction` tells the agent to "call again" on pending hotel charges until status settles (capped at 14 steps).

On December 13, 2026, we ran `fernpay-traffic` across 20 live multi-step conversations covering five scenarios (`happy`, `normal`, `pii_leak`, `runaway_loop`, and `abusive`). All 20 chats completed and ingested with zero errors. Normal questions (such as a declined Uber ride) finished in 3 Claude calls, taking 2 to 4.5 seconds and costing about $0.0004. The pending-charge bug triggered 6 to 9 consecutive Claude calls per turn, stretching latency to 6.5 to 9 seconds and raising per-turn cost to $0.0006 to $0.0009, surfacing immediately in the session timeline, customer spend breakdown, and cost alert rule. The `pii` evaluator flagged solely the `pii_leak` turns (recording card and phone match counts without storing the numbers), while `abusive` customer messages scored `clean` on toxicity because the worker evaluates the assistant's polite reply rather than penalizing user frustration.

### C. Cluster Chaos and Autoscaling Suite

For multi-node validation on `kind` and AWS EKS, we automated a 6-beat driver (`docs/demo.sh`, plus a 60-second fast mode) and a chaos test (`deploy/scripts/chaos-demo.sh`). During a 25-second window sending 500 tagged traces at 20 req/s through Envoy, `chaos-demo.sh` deletes one Kafka broker pod at 3 seconds, one ClickHouse replica pod at 8 seconds, and the Redis pod at 13 seconds. The script passes only if `ingest-svc` accepts all 500 traces, `SELECT count() FROM tracewell.traces FINAL` equals 500, shard replicas show zero row drift after `SYSTEM SYNC REPLICA`, `ingest_rate_limit_errors_total` increments while Redis is gone, and every killed pod recovers. Because we tore down the EKS cluster after demo rehearsals to stop hourly charges and served ongoing public grader traffic from the Caddy HTTPS VM, the numeric table in Section IV-A reports our repeatable Compose and CI runs rather than unlogged EKS console numbers.

## V. Challenges, Limitations, and Future Work

### A. Integration Bugs Caught Across Services

Integrating three programming languages and two stateful Kubernetes operators turned up five bugs that unit tests missed:

1. When HPA scaled `evals` from 2 to 6 pods under load, cold pods downloaded ~420 MB of PyTorch and Hugging Face `bert-base-uncased` weights before answering `/readyz`, leaving Kafka partitions skewed during the burst. At the same time, calling `consumer.list_topics()` inside `/readyz` fought with `librdkafka`'s background polling lock and hung health probes, and 512 MiB pod limits caused startup OOM kills. Baking Detoxify weights into the Docker image with `HF_HUB_OFFLINE=1`, raising the memory limit to 1536 MiB, and switching `/readyz` to a 1-second TCP socket connect fixed scale-out.
2. Distributed ClickHouse rejected queries and miscounted replicas compared to single-node Compose. Model-filtered metrics failed on the 2x2 cluster until we rewrote cross-table subqueries with `GLOBAL IN`. Later, `cluster-proof.sh` and `chaos-demo.sh` reported false shard counts because `clusterAllReplicas` assigns `_shard_num` sequentially from 1 to 4 across hosts rather than per shard; grouping by `getMacro('shard')` fixed replica-drift verification.
3. Our first 1.5-second retry window in `writer-svc` was shorter than a ~3-second ClickHouse container restart, pushing 7 of 100 traces into `traces.dlq`. Widening retries to 2 seconds and 5 seconds (~7 seconds total) absorbed brief restarts before falling back to the DLQ.
4. Envoy's local rate limiter initially returned gRPC `RESOURCE_EXHAUSTED` on gateway bursts. Because Envoy attached no `retry-after` trailer, `@tracewell/sdk` mistook gateway throttling for an oversized payload and split batches instead of backing off. Setting `rate_limited_as_resource_exhausted: false` mapped bursts to retryable `UNAVAILABLE`.
5. Our first pass at no-login grader access left alert rules editable and returned raw Slack webhook targets to the browser. We locked guest mutations in Next.js Server Actions, stripped webhook URLs on the server for the demo user, revoked public seed API keys on the VM, and drained stale `evals` and `alerter` Kafka offsets in `demo.sh` so cold clusters would not fire old alerts during live runs.

### B. Limitations and Future Work

Several engineering gaps remain. First, batch-sequence completeness has two structural blind spots: `/v1/integrity` cannot see traces dropped inside an SDK before a `batch_seq` is assigned (when the 10,000-trace memory queue fills or a process receives `SIGKILL`), and it cannot tell whether an SDK process crashed cleanly after batch `N` or lost its final batch `N + 1`. Adding a lightweight session-close marker or heartbeat batch would bound that tail gap.

Second, while the VM deployment serves full HTTPS via Caddy, the EKS manifests still expose plain HTTP on the two AWS NLBs, and Postgres and Redis run as single pods without replication. A Postgres outage fails closed with HTTP 503 for uncached API keys, and a Redis restart logs out active browser sessions (though `/demo` silently re-authenticates guests on the next click) and drops `query-svc` readiness briefly. Third, `alerter` holds sliding-window records and cooldowns in process memory, so an `alerter` restart clears active windows. Fourth, demo-mode write blocks live in Next.js Server Actions rather than `query-svc`, meaning a visitor who extracts their `tw_session` cookie could still call gateway write endpoints directly, and `tracewell.wrap()` does not yet wrap `stream=True` responses.

Future work starts with adding a server-enforced `guest` role in `query-svc`, persisting `alerter` window state to Redis or a compacted Kafka topic, and extending `tracewell.wrap()` to streaming generators. On the infrastructure side, committing automated `docs/eks-results.txt` benchmark logs from a sustained multi-AZ EKS chaos run, terminating TLS via ACM on the EKS load balancers, and moving Postgres and Redis to replicated deployments would bring the cluster target to production parity.

## VI. Conclusion

Tracewell decouples LLM tracing, safety scoring, and spend alerting over a replicated Kafka log so background checks stay out of the user's request path. Sharding ClickHouse `ReplacingMergeTree` tables by trace and SDK instance IDs and checking contiguous sequence receipts through `/v1/integrity` and `dlq-replay` allowed the platform to survive writer crashes, Redis outages, and noisy-tenant floods without silent drops or double-counted spend. Pairing synthetic fault injection with the live Fernpay Claude agent confirmed that the pipeline catches leaked card numbers and runaway tool loops within seconds while keeping application latency unchanged.

## Author Contributions

Lucas Nguyen wrote the Python and TypeScript SDKs (`sdk/`, including batch sequencing and retry logic), `ingest-svc`, `writer-svc`, `dlq-replay`, and ADR 003. Robbie Tambunting set up the Compose, `kind`, Helm, AWS EKS, and Caddy HTTPS VM deployments (`deploy/`), CI workflows, `loadtest/k6.js`, `chaos-demo.sh`, ADRs 001/002/004, `tracewell.wrap()`, the Fernpay reference app (`examples/fernpay/`), the public landing page, and overview failure/spend extensions. Rosnita Dey implemented the Python evaluation worker pool (`workers/evals/`, five evaluators and offline Detoxify image) and the Go sliding-window alerter (`services/alerter/`). Eugene Lacatis built the Envoy API gateway (`gateway/`), `query-svc` (`services/query/`, dual auth, tenant isolation, Redis caching, and `/v1/integrity`), the Next.js 16 dashboard (`web/`), and the interactive demo scripts (`docs/demo.sh` and `docs/showcase.html`).

## References

[1] B. H. Sigelman, L. A. Barroso, M. Burrows, P. Stephenson, M. Plakal, D. Beaver, S. Jaspan, and C. Shanbhag, "Dapper, a Large-Scale Distributed Systems Tracing Infrastructure," Google Research, Tech. Rep. dapper-2010-1, Apr. 2010.  
[2] Cloud Native Computing Foundation, "OpenTelemetry Specification," 2026. [Online]. Available: https://opentelemetry.io/docs/specs/otel/  
[3] Langfuse, "Open Source LLM Engineering Platform Documentation," 2026. [Online]. Available: https://langfuse.com/docs  
[4] LangChain, "LangSmith Observability Documentation," 2026. [Online]. Available: https://docs.smith.langchain.com/  
[5] J. Kreps, N. Narkhede, and J. Rao, "Kafka: A Distributed Messaging System for Log Processing," in *Proc. 6th Int. Workshop Networking Meets Databases (NetDB)*, Athens, Greece, Jun. 2011, pp. 1-7.  
[6] Google, "Protocol Buffers Language Guide (proto3)," 2026. [Online]. Available: https://protobuf.dev/  
[7] L. Hanu and Unitary team, "Detoxify: Toxic Comment Classification," GitHub repository, 2020. [Online]. Available: https://github.com/unitaryai/detoxify  
[8] D. Ongaro and J. Ousterhout, "In Search of an Understandable Consensus Algorithm," in *Proc. USENIX Annu. Tech. Conf. (USENIX ATC)*, Philadelphia, PA, USA, Jun. 2014, pp. 305-319.  
[9] Strimzi Authors, "Strimzi Documentation (Apache Kafka on Kubernetes in KRaft Mode)," 2026. [Online]. Available: https://strimzi.io/documentation/  
[10] ClickHouse, Inc., "ClickHouse Distributed and ReplacingMergeTree Table Engines," 2026. [Online]. Available: https://clickhouse.com/docs/  
[11] Kubernetes Authors, "Horizontal Pod Autoscaling," 2026. [Online]. Available: https://kubernetes.io/docs/tasks/run-application/horizontal-pod-autoscale/  
[12] Envoy Proxy Authors, "Envoy Proxy Documentation (HTTP/2, gRPC, and Local Rate Limiting)," 2026. [Online]. Available: https://www.envoyproxy.io/docs/  
[13] L. Zheng, W.-L. Chiang, Y. Sheng, S. Zhuang, Z. Wu, Y. Zhuang, Z. Lin, Z. Li, D. Li, E. P. Xing, H. Zhang, J. E. Gonzalez, and I. Stoica, "Judging LLM-as-a-Judge with MT-Bench and Chatbot Arena," in *Adv. Neural Inf. Process. Syst. (NeurIPS)*, vol. 36, Dec. 2023, pp. 46595-46623.
