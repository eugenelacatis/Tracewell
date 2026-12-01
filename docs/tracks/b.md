# Track B: Data platform & infra

Folders: `deploy/`, `docker-compose.yml`, `loadtest/`, `.github/`, ClickHouse/Postgres migrations
(`deploy/migrations/`)
DS concepts to demo: replication and sharding, fault tolerance and scaling.

Round 1 (compose, migrations, kafka-init, CI smoke test) is done, merged in PR #8. Its brief is in git
history.

## Round 2: the real cluster

Branch: `b/round-2`

Run the whole system on a local Kubernetes cluster with replicated Kafka and a sharded, replicated
ClickHouse. Keep compose working for everyday dev.

### Build

1. **Compose updates** (`docker-compose.yml`, `deploy/migrations/`)
   - `deploy/migrations/postgres/002_round2.sql`: copy of `docs/contracts/postgres_round2.sql`. Make it
     run on existing volumes too (a one-shot `migrate` job, or psql in an init container). Round 1's
     "only on an empty volume" rule would skip it.
   - Add `gateway` (`envoyproxy/envoy`, mounts `gateway/envoy.yaml`, port 8080, 9901) to the `apps`
     profile, plus Redis wiring for ingest and query.
   - Add a `light` way to run just infra plus one service, and document it in
     `docs/services/infra.md`. Laptops struggled with the full stack in round 1.

2. **kind cluster** (`deploy/kind/`)
   - A script that creates a 3-worker kind cluster, installs the operators, and deploys everything.
     Port-map the gateway to `localhost:8080` and Grafana to `localhost:3300`.
   - Document the RAM it needs. If it won't fit on a laptop, say so, and keep compose as the daily path.

3. **Strimzi Kafka** (`deploy/`)
   - 3 brokers in KRaft mode, the three topics as `KafkaTopic` resources: 6 partitions, RF 3,
     `min.insync.replicas=2`.
   - Kafka exporter for consumer-group lag.

4. **ClickHouse 2x2** (`deploy/`)
   - Altinity operator (or plain StatefulSets if the operator fights you): cluster `tracewell`,
     2 shards x 2 replicas, ClickHouse Keeper with 3 nodes.
   - `deploy/migrations/clickhouse-cluster/`: copy of `docs/contracts/clickhouse_cluster.sql`.
   - Prove it: insert through the Distributed table, then show rows on both shards
     (`system.parts`) and the same rows on both replicas of a shard.

5. **Helm charts** (`deploy/helm/`)
   - One chart per app (or one umbrella chart): Deployment, Service, env from the table in
     `docs/contracts/README.md`, liveness `/healthz`, readiness `/readyz`, `terminationGracePeriodSeconds: 30`.
   - Postgres and Redis as single instances (Bitnami charts are fine).
   - Images: build locally and `kind load docker-image`. No registry yet.

6. **Prometheus and Grafana** (`deploy/`)
   - kube-prometheus-stack, or plain Prometheus scraping every service's `/metrics`.
   - One Grafana dashboard checked in as JSON: ingest rate, writer rows/s, consumer lag per group,
     p95 request latency per service, eval scores/s, alerts fired.
   - Run the same Prometheus and Grafana in compose too, under a `monitoring` profile.

7. **CI**: build all images, then run `deploy/scripts/smoke.sh` against compose. Make the evals lint
   step blocking once Track C fixes it.

### Contracts used
`docs/contracts/README.md` (ports, env vars, gateway, metrics, Kafka settings),
`docs/contracts/postgres_round2.sql`, `docs/contracts/clickhouse_cluster.sql`.

### Done when
- `docker compose --profile apps up` still passes the round 2 integration steps.
- On kind, `chatbot.py --fake --count 20` through `localhost:8080` lands 20 rows, and the dashboard
  shows them.
- `kubectl delete pod` on one Kafka broker and on one ClickHouse replica: traffic keeps flowing, and
  the row count still matches. That's the first look at the round 3 chaos demo.
- Grafana shows the dashboard with live data.
- `docs/services/infra.md` covers kind, Helm, how to reach Grafana, and how much RAM it all takes.

Status: Round 2 merged in PR #12.

## Round 3 (final): AWS EKS, HPA, 6-partition k6 load, chaos script, infra ADRs

Branch: `b/round-3` (starts after the Round 2 integration check passes on `main`)

Dates: PR open Thu Dec 3, merged by the Fri Dec 4 code freeze, EKS rehearsal Sat Dec 5 (schedule in
`docs/PLAN.md`).

### Round 2 follow-ups first
- `.github/workflows/ci.yml`: add an `sdk-ts` job (`npm ci && npm run lint && npm test` in `sdk/ts`)
  and remove `continue-on-error` on `workers/evals` `ruff` (fixed in PR #13).
- `deploy/helm/tracewell/values.yaml` and `deploy/kind/kind-config.yaml`:
  - Expose `web` on `NodePort: 30030` mapped to `localhost:3000` on `kind` so the dashboard is reachable
    without `kubectl port-forward`.
  - Switch `evals` `readinessPath` from `/healthz` to `/readyz` and raise `evals` memory limit from
    `512Mi` to `1536Mi` (`Detoxify` + PyTorch OOMs at `512Mi`).
  - Switch `web` probe from `tcp` to `http` (`/healthz`, added in `d/round-2`).
  - Wire `QUERY_PROMETHEUS_URL: http://prometheus:9090` on `query` and `ALERTER_WEB_URL` on `alerter`
    (in both `docker-compose.yml` and `values.yaml`).

### Build

1. **Container registry workflow** (`.github/workflows/ci.yml`)
   - On push to `main` (and `workflow_dispatch`), build `linux/amd64` images for `ingest`, `writer`,
     `query`, `alerter`, `evals`, and `web` and push them to `ghcr.io/eugenelacatis/tracewell/<svc>`
     (avoids Apple Silicon `arm64` binaries failing with `exec format error` on `x86_64` EC2 nodes).

2. **AWS EKS cluster and Helm values** (`deploy/eks/`, `deploy/helm/tracewell/values-eks.yaml`)
   - `deploy/eks/cluster.yaml` (`eksctl`): 3 `t3.large` (or `t3a.large`) worker nodes across AZs
     (~38 pods total exceed `t3.small`/`t3.medium` VPC CNI IP limits of 11/17 pods per node), IAM OIDC,
     and the `aws-ebs-csi-driver` addon (or `LabRole` binding if running in an AWS Academy account).
   - Default `gp3` `StorageClass` (`ebs.csi.aws.com`, `WaitForFirstConsumer`) so all 11 PVCs bind.
   - `metrics-server` installed so HPA reads pod CPU on both `kind` and EKS.
   - `values-eks.yaml`: pull from `ghcr.io/eugenelacatis/tracewell/*`, expose `gateway` and `web` via
     AWS Network Load Balancers (`service.beta.kubernetes.io/aws-load-balancer-type: "nlb"`, preserving
     HTTP/2 for gRPC ingest), and set `ALERTER_WEB_URL` to the `web` load balancer URL.
   - `deploy/eks/up.sh` and `deploy/eks/down.sh` (including cleanup checks for EBS volumes and NLBs).

3. **Horizontal Pod Autoscalers** (`deploy/k8s/hpa.yaml`)
   - `autoscaling/v2` HPAs for `ingest` (`minReplicas: 1, maxReplicas: 4`, 60% CPU) and `evals`
     (`minReplicas: 2, maxReplicas: 6`, 60% CPU).

4. **Multi-tenant seed, k6 load test, and chaos script** (`deploy/migrations/postgres/003_loadtest_tenants.sql`, `loadtest/k6.js`, `deploy/scripts/chaos-demo.sh`)
   - `003_loadtest_tenants.sql`: copy `docs/contracts/postgres_round3.sql` unchanged, same as
     `002_round2.sql`. It seeds `org_load` with 12 projects (`proj_load_61`..`72`) and keys
     (`tw_load_61`..`72`). `traces.raw` keys by `project_id`, so one project only lands on 1 of 6
     partitions. These 12 IDs hash to exactly 2 projects per partition (`01`..`12` would leave
     partition 3 empty), so every `evals` replica gets work.
   - `loadtest/k6.js`: `fanout_load` scenario across the 12 keys plus a `noisy_neighbor` scenario
     flooding `tw_demo_otherkey` (`429` expected) while timing `tw_dev_localkey` (`<100ms` p95).
   - `deploy/scripts/chaos-demo.sh`: sends 500 tagged traces while deleting 1 Kafka broker pod, 1
     ClickHouse replica pod, and `redis`, then verifies `count() == 500` in `tracewell.traces FINAL`,
     `ingest_rate_limit_errors_total > 0` (fail-open proof), and `cluster-proof.sh` passing.

5. **ADRs and report section** (`docs/adr/`, `docs/REPORT.md`)
   - `001-kafka-event-backbone.md`, `002-clickhouse-sharded-storage.md`, and
     `004-self-hosted-operators-on-eks.md`, plus the infrastructure and resilience sections of
     `docs/REPORT.md`.

### Done when
- CI `deploy-config`, `sdk-ts`, blocking `evals` ruff, and `compose-smoke` are green.
- On `kind` and AWS EKS, `k6` lights up all 6 partitions, `kubectl get hpa` scales `ingest` and
  `evals`, and `chaos-demo.sh` exits 0 with 500/500 traces stored and zero replica drift.
- `deploy/eks/down.sh` tears the EKS cluster, NLBs, and EBS volumes down cleanly.
