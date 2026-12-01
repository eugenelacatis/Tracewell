# Tracewell: LLM Observability Platform Project Plan (CMPE 273)

## Context
Team: Eugene Lacatis, Rosnita Dey, Robbie Tambunting, Lucas Nguyen.
Goal: build an enterprise distributed LLM observability platform (similar to Langfuse or Helicone) that demonstrates four CMPE 273 concepts: message queues and streaming, microservices behind a gateway, replication and sharding, and fault tolerance with horizontal scaling. The live demo, backup video, slide deck, and written report are all due Monday, Dec 7, 2026.

## Stack decision
Go runs the hot-path services (ingest, writer, query, and alerter) for concurrency, gRPC, and backpressure. Python runs the eval workers (`llm_judge`, `toxicity`, `pii`, `latency`, `empty_completion`) where the NLP and judge SDKs live. TypeScript powers the Next.js 16 dashboard and `@tracewell/sdk`.

Kafka (Strimzi KRaft operator on Kubernetes, 3 brokers, RF=3, `min.insync.replicas=2`) carries events keyed by `project_id`. ClickHouse (`2 shards x 2 replicas` using `ReplicatedReplacingMergeTree` and `Distributed` tables with 3 ClickHouse Keeper nodes) stores traces, spans, evals, and batch sequence records. Postgres holds metadata (orgs, users, memberships, projects, API keys, alert rules, alert events), and Redis handles rate limits, login sessions, and query response caching.

`docker compose` handles fast local dev, `kind` validates the multi-node cluster locally, and AWS EKS (Helm + Strimzi + Altinity operators + AWS NLBs) hosts the final demo. EKS runs only during the final rehearsal and Monday demo window (~$0.35/hr total across 3 `t3.large` nodes). Protobuf (`buf`) pins contracts across Go, Python, and TypeScript, and Prometheus + Grafana observe the platform itself.

## Architecture
```
SDK (py/ts) --> [API Gateway: Envoy :8080] --> ingest-svc (Go) --> Kafka: traces.raw
                                                                    |-> writer-svc (Go) --> ClickHouse (2x2)
                                                                    |-> eval-workers (Py) --> Kafka: evals.results --> writer
                                                                    |-> alerter (Go, 10s sliding windows) --> Slack/webhook
Dashboard (Next.js) --> Envoy :8080 --> query-svc (Go) --> ClickHouse + Postgres + Redis cache
Processing failures --> traces.dlq --> dlq-replay CLI
```

## Monorepo layout
`proto/`, `services/{ingest,writer,query,alerter}` (Go), `workers/evals` (Python), `sdk/{python,ts}`, `web/` (Next.js), `gateway/` (Envoy), `deploy/{helm,kind,eks,k8s,migrations,monitoring,scripts}`, `docker-compose.yml`, `loadtest/` (k6), `docs/` (contracts, tracks, ADRs, report).

## 4-way split

| Track | Owner | Folders | DS concept it demos |
|---|---|---|---|
| A: Write path | Lucas | `sdk/`, `services/ingest/`, `services/writer/`, `examples/` | Message queues, idempotency, DLQ replay |
| B: Data platform & infra | Robbie | `deploy/`, `docker-compose.yml`, `loadtest/`, `.github/` | Replication/sharding (CH 2x2, Kafka RF=3), fault tolerance, HPA |
| C: Evals & alerting | Rosnita | `workers/evals/`, `services/alerter/` | Consumer groups, stateful sliding-window stream processing |
| D: Read path & product | Eugene | `services/query/`, `web/`, `gateway/` | API gateway, multi-tenancy, caching, completeness UI |

## Current status and rounds

| Round | Status | Covers |
|---|---|---|
| 1 | Done (`#5` D, `#6` A, `#7` C, `#8` B) | Walking skeleton: Python SDK, HTTP ingest, writer, rule-based evals, error-rate alerter, query-svc, trace list/detail, compose, CI |
| 2 | A (`#11`), B (`#12`), C (`#13`) merged; D (`d/round-2`) in progress | TS SDK, gRPC ingest, Redis rate limits and cache, Envoy gateway, login/multi-tenancy, `llm_judge`/`toxicity`/`pii`, full alerter + Slack, dashboard charts/sessions/alert CRUD/API keys, `kind` + Helm, Strimzi x3, ClickHouse 2x2, Prometheus/Grafana |
| 3 (Final) | Starts after Round 2 integration passes on `main` | DLQ replay CLI, `GET /v1/integrity` + `/integrity` completeness page, pre-baked `evals` image, `ALERTER_WEB_URL`, 12-tenant `k6` load test across all 6 partitions, HPA (`ingest`, `evals`), chaos script, AWS EKS deploy, 4 ADRs, report, slide deck, backup video |

## Final demo script (6 beats, ~8 minutes on AWS EKS)

1. `examples/chatbot.py` (HTTP) and `examples/chatbot.ts --grpc` (HTTP/2 gRPC) send traces through the AWS NLB and Envoy gateway. Traces render in the dashboard within ~2s with async `pii`, `toxicity`, and `llm_judge` scores, and repeated reads flip `X-Cache` from `MISS` to `HIT`.
2. Flood `proj_demo` at 500 req/s (`429 Retry-After` spike in Grafana) while `proj_dev` keeps low p95 ingest latency, and confirm direct URLs to `proj_demo` traces return `404` when logged into `org_dev`.
3. Run `k6` across 12 seeded project keys so all 6 Kafka partitions carry traffic. Show `kubectl get hpa` scaling `ingest` and `evals` pods while consumer-group lag rises and drains back to `0` in Grafana.
4. Delete 1 Kafka broker pod, 1 ClickHouse replica pod, and the Redis pod mid-load. Show `ingest-svc` failing open (`ingest_rate_limit_errors_total` increments with zero customer traces dropped), `query-svc` serving directly from ClickHouse, and `deploy/scripts/cluster-proof.sh` confirming rows split across 2 shards with matching replicas.
5. Inject a failed batch onto `traces.dlq`. Open `/integrity` to show the missing `batch_seq` gap and DLQ count, run `dlq-replay replay`, and refresh `/integrity` to confirm `0` open gaps and zero duplicate rows under `FINAL`.
6. Trigger a `cost_usd` rule in `/alerts`, receive the Slack webhook message within ~40s (the alerter reloads rules every 30s), and click its link straight into the filtered EKS `/traces?from=...&to=...` window.

## Differentiation: provable completeness
Hosted tools like Respan, LangSmith, and Helicone already cover gateways, tracing, evals, and alerts. Tracewell focuses on proving that no trace was lost under failure. Each SDK process generates a random `sdk_instance_id` and numbers batches sequentially with `batch_seq` (`1, 2, 3...`). `writer-svc` already records every stored batch in `tracewell.ingest_batches`. In Round 3, `query-svc` exposes `GET /v1/integrity` to scan `ingest_batches FINAL` for sequence gaps alongside Prometheus DLQ and lag counters, and `/integrity` in `web` surfaces sent vs. stored batches, missing sequence numbers, DLQ messages, and consumer lag during the chaos and replay demo.

## Final-week schedule (Mon Nov 30 to Mon Dec 7)

We're running the full 4-way split: each owner builds Round 3 of their own track (`a.md`, `b.md`, `c.md`, `d.md`), writes their ADR, and writes their section of `docs/REPORT.md`. Round 3 PRs open Thursday night, code freezes Friday Dec 4, and Saturday is for EKS and the backup video.

| Day | Milestone | A (Lucas) | B (Robbie) | C (Rosnita) | D (Eugene) |
|---|---|---|---|---|---|
| Mon Nov 30 | Merge PR #14 and PR #15 | Review #14/#15 | Review #14/#15 | Review #14/#15 | Merge #14/#15, run the Round 2 integration check |
| Tue Dec 1 to Thu Dec 3 | Round 3 build, PRs open Thu night | `cmd/dlq-replay` (`inspect`, `replay`, `inject-demo-gap`), Envoy HTTP/gRPC SDK check, ADR `003` | GHCR `linux/amd64` CI, `sdk-ts` job, blocking `evals` ruff, `deploy/eks/`, `values-eks.yaml`, `evals` `1536Mi`, HPA, `003_loadtest_tenants.sql`, `loadtest/k6.js`, `chaos-demo.sh` | Pre-baked `Detoxify` in `workers/evals/Dockerfile`, `ALERTER_WEB_URL` in `services/alerter`, partition rebalance check | `GET /v1/integrity` in `services/query`, `/integrity` page in `web` |
| Fri Dec 4 | Code freeze and merge | Merge `a/round-3`, write the write-path report section | Merge `b/round-3`, write ADRs `001`/`002`/`004` and the infra report section | Merge `c/round-3`, write the evals/alerter report section and slide draft | Merge `d/round-3`, run the full Round 3 integration on `kind` |
| Sat Dec 5 | EKS bring-up and backup video | Rehearse beats 1 and 5 on EKS | Bring up EKS (`deploy/eks/up.sh`), check `k6`, HPA, and `chaos-demo.sh` | Check the Slack deep link and the 6-partition eval rebalance on EKS | Record the 8-minute backup video on EKS, finish the report and slides |
| Sun Dec 6 | Rehearsal | Dry run | Dry run | Dry run | Dry run, check EKS cost and health |
| Mon Dec 7 | Presentation and teardown | Present | Present, run `deploy/eks/down.sh` right after class | Present | Present |

The 12 load-test tenants for beat 3 are pinned in `docs/contracts/postgres_round3.sql`, so Track B's migration and `k6` script and anyone else testing against them use the same keys.
