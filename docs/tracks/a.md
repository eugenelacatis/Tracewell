# Track A: Write path

Folders: `sdk/`, `services/ingest/`, `services/writer/`, `examples/`
DS concept to demo: message queues and streaming, idempotency.

Round 1 (walking skeleton: Python SDK, HTTP ingest, writer, chatbot example) is done, merged in PR #6.
Its brief is in git history.

## Round 2: second SDK, second transport, rate limits

Branch: `a/round-2`

### Build

1. **TS SDK** (`sdk/ts`, npm package `@tracewell/sdk`, TypeScript strict)
   - Same behavior as the Python SDK: traces and nested spans, generation recording, a wrapper that
     turns a function into a span, background flush every 1s or 100 traces, `flush()` on exit.
   - Same wire rules: random `sdkInstanceId` per process, `batchSeq` from 1, the same idempotency key
     on a retry, the retry table in `docs/contracts/http.md`, including `429` with `Retry-After`.
   - Transport: HTTP protojson by default. gRPC (`@grpc/grpc-js`) as an option, using the generated
     code in `sdk/ts/src/gen`. Both go through the gateway at `TRACEWELL_HOST`.
   - Works in Node 20+. Browser support isn't needed.
   - Never throws into user code because Tracewell is down.
   - Tests (vitest): batching thresholds, seq once per batch, retry/backoff, no retry on 400/401,
     honoring `Retry-After`.
   - `examples/chatbot.ts`: the TS twin of `chatbot.py`, with the same `--fake`, `--error` and
     `--count` flags.

2. **gRPC ingest** (`services/ingest`)
   - Serve `tracewell.v1.IngestService/Ingest` on `INGEST_GRPC_ADDR`, from the generated code in
     `proto/gen/go`. Share the auth, validation and Kafka write with the HTTP handler. Don't copy them.
   - Status mapping exactly as in `docs/contracts/http.md`.
   - SIGTERM: `GracefulStop` the gRPC server alongside the HTTP server, then flush the producer.
   - Tests: the same auth and validation cases as HTTP, over an in-process gRPC connection (`bufconn`).

3. **Per-project rate limit** (`services/ingest`)
   - Redis fixed-window counter as specified in `docs/contracts/http.md` (Rate limit) and the Redis key
     table in `docs/contracts/README.md`. Client: `go-redis/v9`.
   - Fail open when Redis is down, and count it.
   - Python SDK: confirm it already honors `Retry-After` on `429`. Fix it if not.
   - Tests: under the limit passes, over it gets 429 with `Retry-After: 1`, Redis down passes.

4. **Metrics**: the ingest and writer metrics listed in `docs/contracts/README.md`.

5. **Point both SDKs at the gateway**: `TRACEWELL_HOST` defaults to `http://localhost:8080` in the
   Python and TS SDKs, per `docs/contracts/README.md`.

### Contracts used
`proto/trace.proto` (`IngestService`), `docs/contracts/http.md` (rate limit, gRPC, SDK retry table),
`docs/contracts/README.md` (env vars, Redis keys, gateway routes, metrics).

### Done when
- `go test ./...` passes in both services, `uv run pytest` in `sdk/python`, `npm test` and
  `npm run lint` in `sdk/ts`.
- Through the gateway (`TRACEWELL_HOST=http://localhost:8080`), `chatbot.ts --fake --count 5` adds 5
  rows to `tracewell.traces`, once over HTTP and once over gRPC.
- A loop that sends 500 requests in one second gets some `429`s, and the SDK retries them until every
  trace lands. `SELECT count() FROM tracewell.traces FINAL` matches what was sent.
- `docs/services/ingest.md` and `sdk/ts/README.md` are updated or written.

Status: Round 2 merged in PRs #10 and #11. Gateway verification runs once `d/round-2` merges.

## Round 3 (final): DLQ replay CLI, gateway verification, write-path ADR

Branch: `a/round-3` (starts after the Round 2 integration check passes on `main`)

Dates: PR open Thu Dec 3, merged by the Fri Dec 4 code freeze, EKS rehearsal Sat Dec 5 (schedule in
`docs/PLAN.md`).

Note: `writer-svc` already writes `tracewell.ingest_batches` (`sdk_instance_id`, `batch_seq`,
`trace_count`, `span_count`), so gap detection needs no writer schema change. Track D's
`GET /v1/integrity` reads `ingest_batches FINAL` directly.

### Build

1. **DLQ inspect and replay CLI** (`services/writer/cmd/dlq-replay`)
   - `dlq-replay inspect`: reads `traces.dlq` from offset 0 without committing and prints message
     count, `source_topic`, `partition`, `offset`, `attempts`, `error`, and `sdk_instance_id` /
     `batch_seq` decoded from `DeadLetter.payload` when `source_topic` is `traces.raw`.
   - `dlq-replay replay`: consumes `traces.dlq` (group `dlq-replayer`), republishes
     `DeadLetter.payload` to `DeadLetter.source_topic` with the original message key (`project_id`),
     waits for `acks=all`, and commits `traces.dlq` offsets only after produce succeeds.
   - `dlq-replay inject-demo-gap`: helper for Beat 5 of the final demo. Sends batches `1..5` for a
     fresh `sdk_instance_id` where batch `3` goes straight to `traces.dlq` as a `DeadLetter` (batches
     `1, 2, 4, 5` go to `traces.raw`), so `/integrity` displays missing `batch_seq` `3` until
     `dlq-replay replay` heals it.
   - Config via `WRITER_KAFKA_BROKERS` (default `localhost:9092`) and `TRACEWELL_PROJECT_ID` (default
     `proj_dev` for `inject-demo-gap`).
   - Unit tests: round-trip `DeadLetter` decode/republish, offset commit only after ack, `inject-demo-gap`
     producing 4 raw batches and 1 dead letter.

2. **Gateway end-to-end verification** (`examples/`)
   - Run `chatbot.py`, `chatbot.ts` (HTTP), `chatbot.ts --grpc`, and `burst.py --count 500` through
     Envoy (`TRACEWELL_HOST=http://localhost:8080`) on compose and on EKS. Fix any transport edge cases
     that show up through Envoy HTTP/2.

3. **ADR and report section** (`docs/adr/003-at-least-once-and-completeness.md`, `docs/REPORT.md`)
   - Explain why Tracewell pairs Kafka at-least-once delivery (`acks=all`, manual offset commit) with
     `idempotency_key` + `ReplacingMergeTree` and `batch_seq` gap tracking instead of two-phase commit,
     and why `ingest-svc` fails open when Redis is down.

### Done when
- `go test ./...` passes in `services/writer` and `services/ingest`; `npm test && npm run lint` passes
  in `sdk/ts`.
- `dlq-replay inject-demo-gap` creates a visible `[3]` gap in `GET /v1/integrity`, `dlq-replay replay`
  clears the gap to `[]`, and re-running replay produces zero duplicate traces in
  `SELECT count() FROM tracewell.traces FINAL`.
- `docs/services/writer.md` documents `dlq-replay`, and `docs/adr/003-at-least-once-and-completeness.md`
  is merged.
