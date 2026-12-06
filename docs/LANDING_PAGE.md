# Landing page and demo access plan

Status: built, waiting for review. Copy approved.
Built by: Robbie (Track B) inside `web/`, with Track D reviewing. Implementation details are in
`docs/services/web.md` ("Public demo mode") and `docs/REPORT.md` §5.5.

## Goal

A short landing page that explains Tracewell and sends visitors to a working dashboard. The professor
asked for the app to be usable without an account, so graders can click through without signing in.

Constraints:

- **No login step for visitors.** The primary button opens the dashboard directly.
- **No dead buttons.** If the dashboard can't load, the button changes to something that works.
- **Minimal.** A few short sections, in the general style of respan.ai (look only; no copied copy,
  layout or assets).
- **Tenant isolation stays.** Multi-tenancy is one of the concepts we demo (Track D), and demo beat 2
  depends on it.

## Decisions needed

| # | Decision | Outcome |
|---|---|---|
| 1 | How visitors get in without logging in | Done: guest session through `/demo` |
| 2 | Which project guests see | Done: `proj_dev`, where the examples send traffic |
| 3 | What guests can change | Done: everything read-only except alert rules; API keys, projects and sign-out are off |
| 4 | Where the landing page lives | Done: `/` of `web/`; the overview moved to `/overview` |
| 5 | What visitors see after the EKS cluster is torn down | Done: no hosted fallback; the README says the live demo ran during the presentation and how to run it locally |
| 6 | Page length | Done: all 7 sections, kept short |

Still to fill in before Monday:

- Optional: `WEB_DEMO_VIDEO_URL`. There is no hosted video URL yet, so it's left empty and the video
  button stays hidden. Setting it later only needs a `web` restart.
- The EKS chaos result, which would unlock the stronger headline and a fourth proof figure.
- A license file. The page says "Source on GitHub", not "open source", because the repo has no license.

## Is login integrated deeply?

Yes, so we keep it and add a demo path next to it.

- **`query-svc`** (`services/query/internal/api/api.go`): every read endpoint goes through
  `requireProject`. It takes either a project API key, or a `tws_...` session token plus an
  `X-Tracewell-Project` header, and returns `404` if the user isn't a member of that project. `/v1/me`,
  project creation and API key management go through `requireSession`. Sessions live only in Redis.
- **`web/`**: every page calls `requireAuth()` (`web/lib/query.ts`), which redirects to `/login` when
  the `tw_session` cookie is missing or invalid. All data calls send the session token and the active
  project from the `tw_project` cookie. The project switcher and settings pages are built on `/v1/me`.
- **Seed data** (`deploy/migrations/postgres/002_round2.sql`): `dev@tracewell.local` belongs to
  `org_dev` only. `proj_demo` sits in a second org so we can show that the dev user can't see it.

Removing auth would break the multi-tenancy demo and the rule that `project_id` always comes from the
server. Swapping sessions for an API key in `web/` would also break the pages built on `/v1/me`.

## Demo access (recommended)

Log guests in automatically on the server, as a seeded user. `query-svc` doesn't change.

1. Add a route handler `web/app/demo/route.ts`. When `WEB_DEMO_MODE=true`, it logs in with
   `WEB_DEMO_EMAIL` / `WEB_DEMO_PASSWORD` on the server, sets the `tw_session` and `tw_project` cookies,
   and redirects to `/overview`. When demo mode is off, it returns `404`.
2. In demo mode, `requireAuth()` redirects to `/demo` instead of `/login`. If Redis restarts and drops
   sessions (see the chaos notes), a guest's next click quietly creates a new session instead of
   showing a login form.
3. In demo mode, hide the logout control and the API key and project creation forms. Keep alert rule
   creation, because demo beat 6 uses it.
4. Keep `/login` working and reachable by direct URL. Demo beat 2 logs in to show that `proj_demo`
   returns `404` for `org_dev`.
5. Put the demo credentials in the Helm chart's secret values for EKS (Track B) and in compose env for
   local runs. They never go in the browser.

Known limit: hiding forms in the UI doesn't stop a determined guest from calling the API with the
session cookie. That's acceptable for a short-lived demo with seed data. A stricter version would add a
`guest` role that `query-svc` checks on writes (Track D) and a `usr_guest` seed user (Track B
migration).

Changes by track:

| Track | Change |
|---|---|
| D | `/demo` route, demo branch in `requireAuth()`, hidden controls, landing page at `/`, overview at `/overview` |
| B | `WEB_DEMO_*` env in compose and Helm values; optionally a `usr_guest` migration; README note for after teardown |
| A | Confirm the examples and load test keep traffic flowing into the guest's project during the demo |

## No dead buttons

1. **Server-side readiness check on the landing page.** When it renders, `web` makes a cheap request
   to `query-svc` through the gateway, with a timeout of about 1 s and the result cached for 10 s. If
   that works, the primary button is `Open the live dashboard`. If not, the primary button becomes
   `Watch the 8-minute demo` and a line says the live cluster is offline.
2. **`/demo` fails gracefully.** If the guest login fails, show a small page with the video and repo
   links instead of an error.
3. **After teardown.** The landing page is served by `web` on EKS, so it disappears when
   `deploy/eks/down.sh` runs. We decided against a hosted fallback: the README's "Live demo" section
   explains that the demo ran during the presentation and how to run the stack locally.

## Copy

Written for platform, SRE and AI-infrastructure engineers whose teams run LLM features in production.
The first real visitors are graders, which is why the primary button opens the live demo. Every number
comes from measured results in `docs/REPORT.md`; `[NEED: ...]` marks proof we don't have yet.

Positioning: Tracewell proves completeness. The SDK numbers every batch, the writer records what it
stored, and the integrity page shows gaps and replays them. Hosted tools (Langfuse, LangSmith,
Helicone) already cover tracing, evals and alerts.

### 1. Hero

- Eyebrow: Self-hosted LLM observability on Kafka and ClickHouse
- Headline: Find the LLM traces that never made it to your dashboard
- Subheadline: Tracewell records every prompt, completion, cost and eval score from your Python or
  TypeScript app. The SDK numbers each batch it sends, so when one fails to reach storage, you see the
  missing number and replay it.
- Primary button: `Open the live dashboard`, with the microcopy "Demo project. No sign-in."
- Secondary button: `Watch the 8-minute demo`
- Visual: a cropped `/integrity` row showing batches `1 2 [3 missing] 4 5` in red. A 4-second loop
  runs `dlq-replay replay`, and the row turns into a green `contiguous` badge.

Headline alternatives: "LLM tracing with a receipt for every batch." Or, once the EKS chaos result
exists: "Every trace accounted for, even with a Kafka broker down."

### 2. Credibility bar

- 100 of 100 traces stored, 0 duplicates, after killing the writer mid-run
- 5,976 load-test requests across 12 tenants, 0 failed
- 2.76 ms p95 for one project while another was flooded at 500 req/s
- `[NEED: chaos-demo.sh result on EKS: 500 of 500 traces with a broker, a replica and Redis deleted]`
- Footnote: Measured on a single-machine Docker Compose stack. Source: project report §3.5–3.6.
- Link: Open source on GitHub `[NEED: confirm the repo is public and has a license]`

### 3. Problem to solution

**A dropped batch leaves no error in your dashboard**

When a collector restarts or a write times out, the trace isn't there, and the charts render anyway.
You find the hole weeks later, when dashboard spend comes in under the provider's invoice or an
incident timeline skips the request you needed.

Tracewell keeps count on both ends. Each SDK process tags its batches 1, 2, 3 and so on. The writer
logs every batch it stores. The integrity page compares the two lists and names any number that's
missing.

### 4. Value propositions

**Spend totals you can reconcile against the invoice.** A retry resends the same idempotency key, and
storage collapses repeats, so a batch sent twice is counted once. A batch that fails three times goes
to a dead-letter queue, where `dlq-replay` shows it and sends it again with one command. When the
integrity page reads 0 open gaps and 0 dead-lettered messages, your cost and token totals cover every
batch the SDK sent. Proof: writer killed mid-run, 100 of 100 traces stored, none doubled.

**One team's traffic spike stays in that team's project.** Each project gets its own rate limit, 200
requests per second by default. Past that, its requests get `429` with `Retry-After`, and other
projects don't notice. The project always comes from the API key, never from the request, and a trace
URL from another org returns `404`.

**A Slack alert that opens the exact traces that set it off.** PII, toxicity, latency,
empty-completion and LLM-judge evals run after a trace is stored, outside your request path. Alert
rules on error rate, p95 latency or cost check a sliding window every 10 seconds. The Slack message
links to the trace list for that time window.

### 5. How it works

1. **Wrap your LLM call.** Show a short `tw.trace` / `tw.generation` snippet from
   `sdk/python/README.md`. Caption: Python 3.11+ with no runtime dependencies; the TypeScript SDK sends
   over HTTP or gRPC.
2. **Ingest answers `202` and moves on.** Batches go onto Kafka, where storage, evals and alerting each
   read at their own pace. A slow judge model never delays a trace being stored.
3. **Check the integrity page.** It shows sent and stored batches for every SDK instance. Green means
   contiguous. A red number is a gap, and `dlq-replay replay` closes it.

### 6. Offer and FAQ

**Free to run. You pay only for your own cluster.** Tracewell runs locally with `docker compose up`,
and on Kubernetes from one Helm chart (kind or AWS EKS). The reference cluster is 3 `t3.large` nodes,
which we estimate at about $0.40 an hour on demand. If you'd rather have a hosted tool you can sign
into today, Helicone or LangSmith will get you there faster.

- *How is this different from Langfuse, LangSmith or Helicone?* Those cover tracing, evals and alerts
  well. Tracewell adds a check that every batch arrived and a way to replay the ones that didn't. If
  you don't need that proof, a hosted tool is less to operate.
- *Will the SDK slow down my app?* The SDK queues each trace when it ends and sends it from a
  background thread. Your LLM call never waits on Tracewell.
- *What happens when part of Tracewell goes down?* If Redis fails, ingest keeps accepting traces.
  Kafka keeps 3 copies of each message and needs 2 in sync, so losing one broker shouldn't stop writes
  `[NEED: EKS verification]`. If ingest is fully down, the SDK retries for about 15 seconds with the
  same key, then drops the batch, and that batch shows up as a gap on the integrity page.
- *Where does my data live?* In your cluster. Traces, spans and eval scores go to ClickHouse. API
  keys, projects and alert rules go to Postgres.
- *Is it production-ready?* Not yet. Tracewell was built for CMPE 273 (Distributed Systems). The demo
  serves plain HTTP, has no backups, and runs single instances of Postgres and Redis. It's suited to
  evaluation and to reading the design.

### 7. Final call to action

**See which batches arrived, instance by instance.** The demo project receives traces from the Python
and TypeScript example apps. Open its integrity page to see sent and stored batches for each SDK
instance, then open any trace to see its spans and eval scores.

Button: `Open the live dashboard`. Microcopy: "Demo project. No sign-in." Text link: Read the
architecture on GitHub.

Meta title: Tracewell: LLM tracing that shows the batches you lost.
Meta description: Self-hosted LLM observability. Tracewell numbers every batch your SDK sends and
shows the gaps, so your cost and trace totals hold up.

### Short version (if we keep it minimal)

Hero with the problem paragraph folded into it, the credibility bar, the value propositions with the
three "how it works" steps folded in, and a final call to action with three FAQ questions (differences
from hosted tools, what happens on failure, production readiness).

### Page rules

- Navigation is the logo and a GitHub link only.
- Every button goes through the readiness check above.
