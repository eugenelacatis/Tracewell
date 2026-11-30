# gateway (Envoy)

Track D. Single front door on port 8080 (`gateway/envoy.yaml`, `envoyproxy/envoy:v1.31.2`) speaking HTTP/1.1 REST and HTTP/2 gRPC.

## Routes (port 8080)

| Match | Upstream | Notes |
|---|---|---|
| `/tracewell.v1.IngestService/` (prefix) | `ingest:9091` | HTTP/2 upstream (`ingest_grpc`); body size checked by `ingest-svc` (5 MB) |
| `POST /v1/ingest` | `ingest:8081` | 5 MB request buffer limit (`413` above 5 MB) |
| `/v1/` (prefix) | `query:8082` | All read, auth, session, alert, and API key endpoints |

## Behavior

`codec_type: AUTO` lets one plaintext listener serve HTTP/1.1 JSON calls from browsers or Next.js server components alongside HTTP/2 h2c connections from `@grpc/grpc-js`.

`generate_request_id: true` sets `x-request-id` when a request arrives without one. Upstream services (`ingest-svc` and `query-svc`) log it as `request_id`.

Envoy's local rate-limit filter enforces a coarse 1000 req/s token bucket across the listener. Over the limit, HTTP callers get `429` and gRPC callers get Envoy's default `UNAVAILABLE` status (`rate_limited_as_resource_exhausted` stays off so SDKs retry gateway bursts instead of mistaking them for oversized payloads). Per-project rate limits run inside `ingest-svc` against Redis (`rl:ingest:<project_id>:<unix second>`), since only `ingest-svc` resolves the API key to a `project_id`.

The gateway performs no authentication. `ingest-svc` checks `tw_...` API keys, and `query-svc` checks `tw_...` API keys or `tws_...` dashboard session tokens.

## Admin and metrics (port 9901)

| Path | Notes |
|---|---|
| `GET /ready` | `200 OK` once Envoy finishes initializing; used by compose and Kubernetes health probes |
| `GET /stats/prometheus` | Prometheus metrics scraped by `deploy/monitoring/prometheus.yml` |

## Run and validate

Validate the config standalone with Docker:

```bash
docker run --rm -v "$PWD/gateway/envoy.yaml:/etc/envoy/envoy.yaml:ro" \
  envoyproxy/envoy:v1.31.2 --mode validate -c /etc/envoy/envoy.yaml
```

Start the full compose stack including the gateway:

```bash
docker compose --profile apps up -d --build
curl -fsS localhost:9901/ready
curl -fsS -H 'Authorization: Bearer tw_dev_localkey' localhost:8080/v1/traces
```
