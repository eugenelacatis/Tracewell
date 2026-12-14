# query-svc

Track D. Read, authentication, and multi-tenant management API for the dashboard and SDK clients. Request and response shapes live in `docs/contracts/http.md`.

## Endpoints (port 8082, or through Envoy on 8080)

| Path | Auth | Cached (10s) | Notes |
|---|---|---|---|
| `POST /v1/auth/login` | public | no | Email + password (`bcrypt`), rate-limited at 10 attempts/min per email (`429 rate_limited`). Issues a 7-day `tws_...` session in Redis. |
| `POST /v1/auth/logout` | `tws_` session | no | Deletes the Redis session (`204`). |
| `GET /v1/me` | `tws_` session | no | Current user, org memberships, and accessible projects. |
| `POST /v1/projects` | `tws_` session | no | Creates `proj_<8 alnum>` inside an org (`owner` role required, `403` for `member`, `404` outside org). |
| `POST /v1/projects/{projectId}/api-keys` | `tws_` session | no | Mints `tw_...` key, stores only its SHA-256 hash, returns plaintext once (`201`). |
| `GET /v1/projects/{projectId}/api-keys` | `tws_` session | no | Lists key metadata (`keyPrefix`, timestamps) without plaintext keys. |
| `DELETE /v1/projects/{projectId}/api-keys/{id}` | `tws_` session | no | Sets `revoked_at` and evicts the hash from the local 60s cache (`204`). |
| `GET /v1/traces` | project-scoped | yes | `limit` (1..200, default 50), `cursor`, `from`, `to`. Newest first. |
| `GET /v1/traces/{traceId}` | project-scoped | yes | Trace, spans ordered by `startTime`, evals ordered by span and evaluator (`404` if outside project). |
| `GET /v1/sessions` | project-scoped | yes | Non-empty `session_id` rollups ordered by `(lastSeen, sessionId)` DESC. |
| `GET /v1/sessions/{sessionId}` | project-scoped | yes | Session rollup plus up to 500 traces ordered oldest first (`404` if empty). |
| `GET /v1/metrics` | project-scoped | yes | `from`, `to` (default last 1h), `bucket` (`1m`, `5m`, `1h`, `1d`), optional `model` filter (`GLOBAL IN` on `spans`), zero-filled up to 500 buckets. |
| `GET /v1/evals/summary` | project-scoped | yes | Per-evaluator `count`, `avgScore`, and `failCount` (`score < 0.5`). |
| `GET /v1/evals/failures` | project-scoped | yes | Newest failed evals (`score < 0.5`), each with its span name and its trace's name, session and user. Optional `from`, `to`, `evaluator`; `limit` 1..100, default 10. Three single-table queries, no joins, so it runs the same on the 2x2 cluster. Feeds the dashboard's "Needs attention" panel. |
| `GET /v1/metrics/breakdown` | project-scoped | yes | Traces grouped by each tag that starts with the required `tag_prefix` (for example `customer:`): `traceCount`, `errorCount`, `costUsd`, `p95LatencyMs`, highest spend first. Optional `from`, `to`; `limit` 1..100, default 20. Feeds "Spend by customer". |
| `GET /v1/alert-rules` | project-scoped | no | Active and paused rules (`deleted_at IS NULL`). |
| `POST /v1/alert-rules` | project-scoped | no | Validates metric, threshold, window (10..3600s), cooldown (`>= window`), and `https://` target. |
| `GET /v1/alert-rules/{id}` | project-scoped | no | Single rule (`404` if soft-deleted or in another project). |
| `PATCH /v1/alert-rules/{id}` | project-scoped | no | Partial update re-validated against the merged rule. |
| `DELETE /v1/alert-rules/{id}` | project-scoped | no | Soft-deletes (`deleted_at = now(), enabled = false`) so historical `alert_events` keep rule metadata. |
| `GET /v1/alert-events` | project-scoped | no | Fired alert audit rows ordered by `(firedAt, id)` DESC, optional `ruleId`. |
| `GET /v1/integrity` | project-scoped | no | Batch sequence completeness from `tracewell.ingest_batches FINAL` (newest 100 SDK instances, up to 20 `missingSeqs` each) plus optional live Kafka `dlqMessages` and `consumerLag` from Prometheus. |
| `GET /healthz`, `/readyz`, `/metrics` | none | no | Liveness, ClickHouse + Postgres + Redis readiness, and Prometheus metrics. |

## How auth, caching, and distributed SQL work

One project middleware resolves both token kinds. A `tw_...` API key resolves `project_id` from Postgres `api_keys` (cached in memory for 60s) and ignores `X-Tracewell-Project`. A `tws_...` session resolves `user_id` from Redis (`sess:<sha256>`), requires `X-Tracewell-Project` (`400` when missing), and checks org `memberships` in Postgres (`404` when unauthorized so callers cannot probe project IDs).

Cacheable `200` GET responses live in Redis for 10s under `qc:<project_id>:<path>:<sha256(sorted query)>`. Every cacheable route sets `X-Cache: HIT` or `X-Cache: MISS` and increments `query_cache_requests_total{result}`. When Redis is unreachable, `query-svc` logs a warning and serves from ClickHouse with `X-Cache: MISS`.

Every ClickHouse query reads `FINAL` with bound parameters and microsecond integer timestamps (`fromUnixTimestamp64Micro(?)`). When `GET /v1/metrics` filters by `model`, the inner `tracewell.spans FINAL` check uses `GLOBAL IN` so the query works on both single-node compose and the 2x2 `Distributed` ClickHouse cluster.

## Env vars

| Var | Default |
|---|---|
| `QUERY_HTTP_ADDR` | `:8082` |
| `QUERY_CLICKHOUSE_DSN` | `clickhouse://tracewell:tracewell@localhost:9000/tracewell` |
| `QUERY_POSTGRES_DSN` | `postgres://tracewell:tracewell@localhost:5432/tracewell?sslmode=disable` |
| `QUERY_REDIS_ADDR` | `localhost:6379` |
| `QUERY_PROMETHEUS_URL` | unset (optional; when set, `/v1/integrity` queries Prometheus with a 2s timeout and fails open to `null`) |

## Run locally

```bash
docker compose up -d clickhouse postgres migrate redis
cd services/query && go run ./cmd/query
curl -i -H 'Authorization: Bearer tw_dev_localkey' localhost:8082/v1/metrics
```

## Test

```bash
cd services/query
go vet ./...
go test -v ./...                                # unit tests (auth, tenancy, cache, metrics, alert CRUD)
go test -tags integration ./internal/store/     # real ClickHouse SQL including GLOBAL IN model filter
```
