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
6. Trigger a `cost_usd` rule in `/alerts`, receive the Slack webhook message within ~15s, and click its link straight into the filtered EKS `/traces?from=...&to=...` window.

## Differentiation: provable completeness
Hosted tools like Respan, LangSmith, and Helicone already cover gateways, tracing, evals, and alerts. Tracewell focuses on proving that no trace was lost under failure. Each SDK process generates a random `sdk_instance_id` and numbers batches sequentially with `batch_seq` (`1, 2, 3...`). `writer-svc` already records every stored batch in `tracewell.ingest_batches`. In Round 3, `query-svc` exposes `GET /v1/integrity` to scan `ingest_batches FINAL` for sequence gaps alongside Prometheus DLQ and lag counters, and `/integrity` in `web` surfaces sent vs. stored batches, missing sequence numbers, DLQ messages, and consumer lag during the chaos and replay demo.

## Final-week staffing options (Dec 1 to Dec 6)

Pick one mode once team availability for the final week is confirmed:
1. Full 4-way parallel (~10 to 14h per teammate, ~20h Eugene): each owner builds Round 3 of their track (`a.md`, `b.md`, `c.md`, `d.md`) plus one ADR and their section of the report. Freeze code Friday Dec 4, deploy to EKS, and record the backup video Saturday Dec 5.
2. Light teammates (~5h each for A/B/C, ~28h Eugene): Lucas builds standalone `cmd/dlq-replay` plus the write-path ADR and report section; Robbie adds GHCR CI image builds and `003_loadtest_tenants.sql` plus the infra ADR and report section; Rosnita pre-bakes `Detoxify` in `workers/evals/Dockerfile` and adds `ALERTER_WEB_URL` plus the evals report section and slide draft; Eugene handles Track D, EKS bring-up, HPA, `k6`, chaos script, and video recording.
3. Solo fallback (~36 to 40h Eugene): Eugene ships critical-path code in sequence (Track D R2, Round 2 integration, `evals` image + `dlq-replay` + `k6`/chaos/HPA, then EKS deploy and Saturday video), and hands live EKS metrics and screenshots to teammates Saturday morning to write the report and slides.
