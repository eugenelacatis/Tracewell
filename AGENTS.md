# Tracewell: Gemini and Antigravity project rules

@[CLAUDE.md](./CLAUDE.md)

## Additional notes for Antigravity and Gemini sessions

- All rules in `CLAUDE.md` apply here, including track folder boundaries, protobuf field rules, and conventional commits without `Co-Authored-By` trailers.
- When dispatching subagents or swarm workers across tracks, assign one track per worker and keep each worker inside its track folders.
- ClickHouse queries against `tracewell.traces`, `tracewell.spans`, `tracewell.evals`, and `tracewell.ingest_batches` run on single-node `ReplacingMergeTree` in compose and on a 2x2 `Distributed` table in Kubernetes. Any subquery across two distributed tables must use `GLOBAL IN` (for example, `WHERE trace_id GLOBAL IN (SELECT trace_id FROM tracewell.spans FINAL ...)`), or ClickHouse rejects the query on the 2x2 cluster.
- `web/` runs Next.js 16 App Router (`web/AGENTS.md`). Read the matching guide under `web/node_modules/next/dist/docs/` before using framework APIs that changed in Next.js 16 (such as async `params`, `searchParams`, `cookies()`, and route handlers).
