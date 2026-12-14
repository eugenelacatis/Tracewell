# web (dashboard)

Track D. Next.js 16 App Router (`output: "standalone"`), TypeScript strict. All requests to `query-svc` run on the server through Envoy (`WEB_QUERY_URL`).

## Pages and routes

| Route | What it serves |
|---|---|
| `GET /healthz` | Plaintext `200 ok` liveness probe for compose and Kubernetes. |
| `/` | Public landing page. Needs no session. Its buttons depend on a readiness check (see "Public demo mode"). |
| `GET /demo` | Demo mode only (`404` otherwise). Signs the visitor in as the demo user on the server, sets `tw_session` and `tw_project`, and redirects to `/overview`. On failure it redirects to `/?demo=unavailable`. |
| `/login` | Email + password sign-in (`dev@tracewell.local` / `tracewell` locally). Sets an `httpOnly` `tw_session` cookie. Still reachable by URL in demo mode. |
| `/overview` | Overview: time-range selector (`15m`, `1h`, `6h`, `24h`, `7d`, `30d`; default `1h`, or `30d` for the public demo guest, whose recorded traffic may be days old), model filter, KPI totals, 4 SVG charts (trace volume, error rate, p95/p50 latency, spend), and evaluator score cards. Above the totals, "Needs attention" lists the 10 newest failed checks in the window (`GET /v1/evals/failures`), each linking to its trace and session. Below the charts, "Spend by customer" groups traces tagged `customer:<name>` (`GET /v1/metrics/breakdown`); neither follows the model filter. Request timestamps floor to 10s boundaries so reloads reuse the Redis cache. |
| `/traces` | Paginated trace table (`?c=` cursor stack) with optional `?from=` and `?to=` window filtering for Slack alert deep-links. |
| `/traces/[traceId]` | Span waterfall, generation prompt/completion/params/tokens/cost, and all 5 evaluator scores (`latency`, `empty_completion`, `llm_judge`, `toxicity`, `pii`) colored with one rule (`>= 0.5` pass, `< 0.5` fail). |
| `/sessions` | Multi-turn conversations grouped by SDK `sessionId`. |
| `/sessions/[sessionId]` | Session summary strip and oldest-first turn timeline linking each turn to its trace. |
| `/alerts` | Alert rule create, edit, enable/disable, and soft-delete controls, plus fired `alert_events` history. Read-only in demo mode (see below). |
| `/integrity` | Uncached batch sequence completeness summary (active SDK instances, stored vs. expected batches, open gaps, stored traces, DLQ messages, consumer lag per group) and per-instance missing-sequence table. |
| `/settings/api-keys` | Mint API keys (plaintext shown once with copy button), revoke keys, and create projects when the user is an org `owner`. Turned off in demo mode. |

## Session, tenancy, and HTTP status handling

Session tokens sit in `tw_session` (`httpOnly`, `sameSite: "lax"`) and the active project sits in `tw_project`. Client JavaScript never sees `tws_...` tokens; Server Components and Server Actions (`lib/query.ts`, `app/actions.ts`, guarded by `server-only`) attach `Authorization: Bearer <tws_...>` and `X-Tracewell-Project` on server-to-gateway requests.

## Public demo mode

With `WEB_DEMO_MODE=true`, visitors never see a login form. Graders and anyone else can open the dashboard from the landing page.

- Every place that used to redirect to `/login` (no session, or a `401` from `query-svc`) redirects to `/demo` instead. If Redis restarts and drops sessions, the next click signs the visitor back in.
- The restrictions below apply only to that shared demo account. Anyone who signs in at `/login` as another user (on the VM, the Fernpay admin) has full access.
- All visitors share the demo user (`WEB_DEMO_EMAIL`), which belongs to `org_dev` only, so tenant isolation still holds: a `proj_demo` trace URL returns `404`.
- The shell hides **API Keys** and **Sign out** and shows a "Public demo" chip. The create-key, revoke-key, create-project and logout server actions refuse to run.
- Alert rules are read-only: the create, edit, enable/disable and delete controls are hidden and their server actions refuse to run. Each rule's `target` (a Slack or webhook URL that anyone could post to) is blanked on the server, so it never reaches the visitor's browser.
- Limit: a visitor can copy their session cookie and call the gateway directly, where `GET /v1/alert-rules` still returns each rule's `target` and the write routes still work. That's acceptable for a short-lived demo on seed data. A stricter version needs a `guest` role checked by `query-svc`.

**No dead buttons.** The landing page probes `GET /v1/me` through the gateway (1 s timeout, result cached for 10 s). A `401` means `query-svc` is up, so the main button is **Open the live dashboard** (`/demo`). A network error or `5xx` (Envoy's `503` when `query-svc` is down), or a redirect back from a failed `/demo`, swaps it for **Watch the 8-minute demo** (only when `WEB_DEMO_VIDEO_URL` is set) or **Read the code on GitHub**, with a line saying the cluster is offline.

`/traces/[traceId]` and `/sessions/[sessionId]` await their primary fetch before any `<Suspense>` boundary streams, so calling `notFound()` on an unknown or cross-tenant ID returns a real HTTP `404` status code.

## Env vars

| Var | Default |
|---|---|
| `WEB_QUERY_URL` | `http://localhost:8080` (`http://gateway:8080` inside compose and Kubernetes) |
| `WEB_COOKIE_SECURE` | `false` (`true` only when serving the dashboard behind HTTPS) |
| `WEB_DEMO_MODE` | unset, so off (`true` in compose and the Helm chart) |
| `WEB_DEMO_EMAIL` / `WEB_DEMO_PASSWORD` | unset (`dev@tracewell.local` / `tracewell` in compose and the Helm chart, the public seed user) |
| `WEB_DEMO_VIDEO_URL` | unset, which hides the video button |
| `WEB_GRAFANA_URL` | unset, which hides the link. Set it to a public Grafana address to show "Platform health ↗" in the nav |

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
