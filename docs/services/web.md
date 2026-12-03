# web (dashboard)

Track D. Next.js 16 App Router (`output: "standalone"`), TypeScript strict. All requests to `query-svc` run on the server through Envoy (`WEB_QUERY_URL`).

## Pages and routes

| Route | What it serves |
|---|---|
| `GET /healthz` | Plaintext `200 ok` liveness probe for compose and Kubernetes. |
| `/login` | Email + password sign-in (`dev@tracewell.local` / `tracewell` locally). Sets an `httpOnly` `tw_session` cookie. |
| `/` | Overview: time-range selector (`15m`, `1h`, `6h`, `24h`), model filter, KPI totals, 4 SVG charts (trace volume, error rate, p95/p50 latency, spend), and evaluator score cards. Request timestamps floor to 10s boundaries so reloads reuse the Redis cache. |
| `/traces` | Paginated trace table (`?c=` cursor stack) with optional `?from=` and `?to=` window filtering for Slack alert deep-links. |
| `/traces/[traceId]` | Span waterfall, generation prompt/completion/params/tokens/cost, and all 5 evaluator scores (`latency`, `empty_completion`, `llm_judge`, `toxicity`, `pii`) colored with one rule (`>= 0.5` pass, `< 0.5` fail). |
| `/sessions` | Multi-turn conversations grouped by SDK `sessionId`. |
| `/sessions/[sessionId]` | Session summary strip and oldest-first turn timeline linking each turn to its trace. |
| `/alerts` | Alert rule create, edit, enable/disable, and soft-delete controls, plus fired `alert_events` history. |
| `/integrity` | Uncached batch sequence completeness summary (active SDK instances, stored vs. expected batches, open gaps, stored traces, DLQ messages, consumer lag per group) and per-instance missing-sequence table. |
| `/settings/api-keys` | Mint API keys (plaintext shown once with copy button), revoke keys, and create projects when the user is an org `owner`. |

## Session, tenancy, and HTTP status handling

Session tokens sit in `tw_session` (`httpOnly`, `sameSite: "lax"`) and the active project sits in `tw_project`. Client JavaScript never sees `tws_...` tokens; Server Components and Server Actions (`lib/query.ts`, `app/actions.ts`, guarded by `server-only`) attach `Authorization: Bearer <tws_...>` and `X-Tracewell-Project` on server-to-gateway requests.

`/traces/[traceId]` and `/sessions/[sessionId]` await their primary fetch before any `<Suspense>` boundary streams, so calling `notFound()` on an unknown or cross-tenant ID returns a real HTTP `404` status code.

## Env vars

| Var | Default |
|---|---|
| `WEB_QUERY_URL` | `http://localhost:8080` (`http://gateway:8080` inside compose and Kubernetes) |
| `WEB_COOKIE_SECURE` | `false` (`true` only when serving the dashboard behind HTTPS) |

## Run locally

```bash
cd web
npm ci
WEB_QUERY_URL=http://localhost:8080 npm run dev
```

## Test and build

```bash
cd web
npm run lint && npm run build
```
