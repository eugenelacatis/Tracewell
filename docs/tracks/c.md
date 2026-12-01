# Track C: Evals & alerting

Folders: `workers/evals/`, `services/alerter/`
DS concepts to demo: consumer groups, stream processing.

Round 1 (eval worker with latency and empty-completion scorers, error-rate alerter) is done, merged in
PR #7. Its brief is in git history.

## Round 2: real evaluators, full alerter

Branch: `c/round-2`

### Round 1 debt first
- `workers/evals` `/readyz` hangs instead of answering. Fix it so it returns 200/503 within 2s.
- Add `ruff` as a dev dependency and fix the lint findings, so Track B can make the CI step blocking.

### Build

1. **New evaluators** (`workers/evals`). Names, score direction and labels are fixed in
   `docs/contracts/README.md` (Evaluators).
   - `llm_judge`: ask the judge model (Anthropic SDK, `EVALS_JUDGE_MODEL`) to rate whether the
     completion answers the prompt helpfully and correctly. Ask for JSON `{score, reasoning}`.
     Sampling, retries and "no key means off" follow the contract. Run judge calls concurrently
     (a thread pool or asyncio) so one slow call doesn't stall the partition.
   - `toxicity`: a local model (Detoxify or a small Hugging Face classifier). No API calls. Load it
     once at startup.
   - `pii`: regexes for email, phone, credit card (Luhn check) and US SSN. Presidio is optional.
     Never put the matched text in `reasoning`.
   - Tests: each evaluator on fixed inputs. Mock the judge client.

2. **Alerter, full rules** (`services/alerter`). Semantics in `docs/contracts/http.md` (Alert rules).
   - Add `cost_usd` and `p95_latency_ms` next to `error_rate`.
   - Sliding windows: evaluate every 10s over the last `window_seconds`, not tumbling buckets. For
     p95, keep the raw durations in the window (or a t-digest) so the result is a real p95.
   - Minimum-sample guard (5) for `error_rate` and `p95_latency_ms`.
   - Load rules `WHERE enabled AND deleted_at IS NULL`, still every 30s, so dashboard edits take effect.
   - Slack delivery: POST `{"text": ...}` to the incoming-webhook URL in `target`. The message names
     the rule, project, value, threshold and window, and links to
     `http://localhost:3000/traces?from=...&to=...`.
   - A failed delivery retries 3 times with backoff, is counted in `alerter_delivery_errors_total`,
     and still writes the `alert_events` row.
   - Tests: each metric's window math, min samples, cooldown, the deleted-rule filter, a Slack payload
     against a fake server.

3. **Metrics**: the evals and alerter metrics in `docs/contracts/README.md`.

### Contracts used
`docs/contracts/README.md` (evaluators, env vars, metrics), `docs/contracts/http.md` (alert-rule
semantics), `docs/contracts/postgres_round2.sql` (`deleted_at`), `proto/trace.proto` (`EvalResult`).

### Done when
- `uv run pytest` and `uv run ruff check` pass in `workers/evals`. `go test ./...` passes in
  `services/alerter`.
- `chatbot.py --fake --count 5` produces `toxicity` and `pii` rows for all 5 traces, plus
  `llm_judge` rows when a key is set.
- A `cost_usd` rule with a low threshold fires one Slack message (a test webhook or a local echo
  server works) and one `alert_events` row, then stays quiet through its cooldown.
- Two eval worker containers share the 6 partitions (`kafka-consumer-groups --describe` shows the
  split), and the eval count doesn't change.
- `docs/services/evals.md` and `docs/services/alerter.md` are updated.

Status: Round 2 merged in PR #13.

## Round 3 (final): pre-baked evals image, EKS Slack URL, slides and report

Branch: `c/round-3` (starts after the Round 2 integration check passes on `main`)

Dates: PR open Thu Dec 3, merged by the Fri Dec 4 code freeze, EKS rehearsal Sat Dec 5 (schedule in
`docs/PLAN.md`).

### Build

1. **Pre-bake Detoxify weights in Docker** (`workers/evals/Dockerfile`)
   - Currently `ToxicityEvaluator` calls `Detoxify('original')` on startup without cached weights in
     the image, so every new pod downloads ~420 MB over the network before scoring its first span. That
     stalls HPA scale-out on Kubernetes.
   - Set `ENV HF_HOME=/app/.cache/huggingface TORCH_HOME=/app/.cache/torch` in
     `workers/evals/Dockerfile` and run
     `uv run --no-dev python -c "from detoxify import Detoxify; Detoxify('original')"` during
     `docker build` so pods start offline in under 2s.

2. **Configurable dashboard base URL in Slack alerts** (`services/alerter`)
   - Read `ALERTER_WEB_URL` (default `http://localhost:3000`, trailing `/` stripped) when building the
     `/traces?from=...&to=...` link in Slack payloads, so alerts fired on AWS EKS open the EKS dashboard
     instead of `localhost`.
   - Unit test: custom `ALERTER_WEB_URL` appears in the dispatched Slack text.

3. **Partition rebalance check, report section, and slide deck draft** (`docs/services/`, `docs/REPORT.md`)
   - Verify 2 to 6 `evals` replicas split the 6 `traces.raw` partitions cleanly under Track B's
     12-tenant load without duplicate `evals` rows under `FINAL`.
   - Write the stream processing, consumer group, and evaluator design section of `docs/REPORT.md` and
     the initial presentation slide outline for the Monday Dec 7 talk.

### Done when
- `docker build -f workers/evals/Dockerfile -t tracewell/evals .` bakes the model cache, and a container
  started with `--network none` initializes `ToxicityEvaluator` without downloading weights.
- `go test ./...` passes in `services/alerter` and `uv run ruff check && uv run pytest` passes in
  `workers/evals`.
- `docs/services/alerter.md` and `docs/services/evals.md` document `ALERTER_WEB_URL` and the pre-baked
  image cache.
