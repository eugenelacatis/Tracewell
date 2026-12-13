-- 90-day retention on the public VM, so an always-on disk can't fill up. Single-node tables only;
-- kept out of deploy/migrations so local development and tests keep their data.
ALTER TABLE tracewell.traces MODIFY TTL toDateTime(start_time) + INTERVAL 90 DAY;
ALTER TABLE tracewell.spans MODIFY TTL toDateTime(start_time) + INTERVAL 90 DAY;
ALTER TABLE tracewell.evals MODIFY TTL toDateTime(created_at) + INTERVAL 90 DAY;
ALTER TABLE tracewell.ingest_batches MODIFY TTL toDateTime(ingested_at) + INTERVAL 90 DAY;
