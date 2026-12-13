# Infrastructure (docker compose, kind, Helm and AWS EKS)

Track B. There are two ways to run Tracewell on one machine:

| | Compose (`docker-compose.yml`) | kind (`deploy/kind/`) |
|---|---|---|
| Use it for | Everyday development | Showing replication, sharding and fault tolerance |
| Kafka | 1 broker, replication factor 1 | 3 brokers (Strimzi, KRaft), RF 3, `min.insync.replicas=2` |
| ClickHouse | 1 node | 2 shards x 2 replicas + 3 Keeper nodes |
| Memory | a few GB | much more (see [kind memory](#how-much-memory-kind-needs)) |
| Start | `docker compose up -d` | `bash deploy/kind/up.sh` |

Compose is the daily path. Services behave the same on both, because only the addresses change.

A third target, [AWS EKS](#aws-eks), runs the same Helm chart on real AWS nodes for the final demo. It costs
money for every hour it exists.

## Start, stop, reset

```
docker compose up -d                          # infra only: Kafka, ClickHouse, Postgres, Redis + kafka-init
docker compose --profile apps up -d --build   # infra + ingest, writer, query, alerter, evals, web, gateway
docker compose --profile apps --profile monitoring up -d   # the same, plus Prometheus, Grafana, Kafka exporter
docker compose ps -a                          # status; kafka-init shows "Exited (0)", which is correct
docker compose logs -f writer                 # follow one service's logs
docker compose down                           # stop, keep data
docker compose down -v                        # stop and DELETE all data (the reset button)
```

The apps are in a compose *profile* called `apps`, so they stay off unless you ask for them. To make
every command include them, run `export COMPOSE_PROFILES=apps` once in your shell.

Rebuild after changing one service: `docker compose --profile apps up -d --build writer`.

### Light mode: infra plus one service

The full stack is heavy on a laptop. To work on one service, start only that service. Compose starts
just what it depends on:

| You're working on | Command | What starts besides it |
|---|---|---|
| query | `docker compose --profile apps up -d query` | ClickHouse, Postgres (+ migrate), Redis |
| ingest | `docker compose --profile apps up -d ingest` | Kafka (+ topics), Postgres (+ migrate), Redis |
| writer | `docker compose --profile apps up -d writer` | Kafka (+ topics), ClickHouse |
| alerter | `docker compose --profile apps up -d alerter` | Kafka (+ topics), Postgres (+ migrate) |
| evals | `docker compose --profile apps up -d evals` | Kafka (+ topics) |

Everything else stays off, so nothing else uses memory. Add `--build` after a code change. Kafka's heap is
capped at 512 MB in compose. The gateway and `web` aren't pulled in by these, so you reach a service on its
own port (8081 to 8085).

**Startup order is handled for you.** An app starts only after the databases are healthy (their tables
exist) and `kafka-init` has finished (the topics exist). The first `--build` takes a few minutes. Later
ones use the cache.

## What `up` sets up

| Piece | What happens | Where it's defined |
|---|---|---|
| ClickHouse tables | `traces`, `spans`, `evals`, `ingest_batches` | `deploy/migrations/clickhouse/001_init.sql` |
| Postgres tables + dev seed | `orgs`, `projects`, `api_keys`, `alert_rules`, `alert_events`, plus org `org_dev`, project `proj_dev`, API key `tw_dev_localkey` and one alert rule | `deploy/migrations/postgres/001_init.sql` |
| Postgres round 2 | `users`, `memberships`, `alert_rules.deleted_at`, a second org and project (`proj_demo`, key `tw_demo_otherkey`), dev login `dev@tracewell.local` / `tracewell` | `deploy/migrations/postgres/002_round2.sql`, applied by the `migrate` job |
| Postgres round 3 | org `org_load` with 12 load-test projects `proj_load_61` to `proj_load_72`, keys `tw_load_61` to `tw_load_72` (see [Load test](#load-test-k6)) | `deploy/migrations/postgres/003_loadtest_tenants.sql`, applied by the `migrate` job |
| Kafka topics | `traces.raw`, `evals.results`, `traces.dlq`: 6 partitions, replication factor 1 | `kafka-init` in `docker-compose.yml` |

Every migration file is an exact copy of a contract in `docs/contracts/` (CI checks this). Change the
schema in the contract first (a PR every track reviews), then copy it.

### Postgres migrations run on every `up`

The Postgres image runs the files in `/docker-entrypoint-initdb.d` only the first time it starts with no
data, so a volume created in round 1 would never get `002_round2.sql`. The one-shot `migrate` service fixes
that: after Postgres is healthy it applies every file in `deploy/migrations/postgres/`, in order, on each
`up`. Every file is safe to run twice (`IF NOT EXISTS`, `ON CONFLICT`), and ingest, query and alerter wait
for it to finish. You never need `down -v` just to get a new Postgres migration. To run it by hand:

```
docker compose run --rm migrate
```

### ClickHouse migrations only run on an empty volume

ClickHouse still uses the init-directory rule, so `001_init.sql` runs only on an empty volume. Something
half-created, or a new ClickHouse schema? Run `docker compose down -v`, then `up` again. To re-apply
without wiping data (the file is safe to run twice):

```
docker compose exec -T clickhouse clickhouse-client -u tracewell --password tracewell --multiquery \
  < deploy/migrations/clickhouse/001_init.sql
```

`IF NOT EXISTS` doesn't change a table that already exists. A new column on an existing table needs a
numbered migration written for that purpose.

## Ports

| Port | What | Port | What |
|---|---|---|---|
| 8080 | gateway (Envoy): the front door for SDKs | 9092 | Kafka (from your machine) |
| 9901 | gateway admin (`/ready`, `/stats/prometheus`) | 8123 | ClickHouse HTTP |
| 8081 | ingest HTTP | 9000 | ClickHouse native |
| 9091 | ingest gRPC | 5432 | Postgres |
| 8082 | query | 6379 | Redis |
| 8083 | alerter | 9090 | Prometheus (`monitoring` profile) |
| 8084 | writer (health/metrics) | 3300 | Grafana (`monitoring` profile, also kind) |
| 8085 | evals (health/metrics) | 3000 | web |

SDKs should send to the gateway on 8080. Hitting a service's own port still works for debugging.

Local credentials everywhere are `tracewell` / `tracewell`. They are for local dev only.

## Shells and one-off queries

```
# ClickHouse: interactive shell, then a one-off query
docker compose exec clickhouse clickhouse-client -u tracewell --password tracewell
docker compose exec -T clickhouse clickhouse-client -u tracewell --password tracewell \
  -q "SELECT count() FROM tracewell.traces FINAL"
curl -s 'localhost:8123/?user=tracewell&password=tracewell' --data "SELECT count() FROM tracewell.traces FINAL"

# Postgres
docker compose exec postgres psql -U tracewell -d tracewell          # then \dt to list tables
docker compose exec -T postgres psql -U tracewell -d tracewell -c "SELECT * FROM alert_events"

# Redis
docker compose exec redis redis-cli
```

Always read ClickHouse tables with `FINAL`. Every table dedupes by merging rows in the background, so
without `FINAL` a redelivered row can show up twice for a while.

## Kafka: topics, consumer groups, lag

Run these inside the `kafka` container (it has the scripts). From there the broker is `localhost:9092`.

```
docker compose exec -T kafka /opt/kafka/bin/kafka-topics.sh --bootstrap-server localhost:9092 --list
docker compose exec -T kafka /opt/kafka/bin/kafka-topics.sh --bootstrap-server localhost:9092 --describe --topic traces.raw

# Who is reading what, and how far behind
docker compose exec -T kafka /opt/kafka/bin/kafka-consumer-groups.sh --bootstrap-server localhost:9092 --describe --all-groups
```

**Reading the consumer-group output.** One row per group and partition. `LOG-END-OFFSET` is how many
messages the partition holds. `CURRENT-OFFSET` is how far the group has committed. `LAG` is the
difference, so lag 0 means that group is caught up. A `-` in the offset and lag columns means the group
hasn't committed anything yet, which is normal before the first message arrives. You should see three
groups: `writer`, `evals` and `alerter`.

### Message size limits

Kafka's default maximum record size is about 1 MB, but ingest accepts bodies up to 5 MB. So
`kafka-init` raises it per topic: `traces.raw` allows 6 MiB (`max.message.bytes=6291456`, the limit of
ingest's producer) and `traces.dlq` allows 8 MiB (`8388608`), because a dead letter carries the original
payload plus error details. `evals.results` keeps the default. This is applied only when a topic is
created. To change it on an existing topic, delete the topic or run `kafka-configs.sh --alter`.

### Two Kafka addresses

Containers reach the broker at `kafka:29092`. Your machine uses `localhost:9092`. They are the same
broker, but a client reconnects to whatever address the broker advertises, and `localhost` inside a
container means that container. If a service on your machine can't connect, check you're using
`localhost:9092`. If a container can't, check `kafka:29092`.

## Gateway

Envoy runs as `gateway` in the `apps` profile: one listener on 8080 for HTTP and gRPC, admin on 9901. Its
routes are in `gateway/envoy.yaml`, which Track D owns. On an old branch that doesn't have that file yet,
start the rest without it: `docker compose --profile apps up -d --scale gateway=0`. (Without the file, Docker
creates an empty folder with that name and the gateway container fails.)

## Monitoring (compose)

```
docker compose --profile apps --profile monitoring up -d
```

- **Grafana**: http://localhost:3300, login `admin` / `tracewell`. The "Tracewell overview" dashboard is
  already loaded (it refreshes every 10 s).
- **Prometheus**: http://localhost:9090. Status, Targets shows which services it can reach.
- **Kafka exporter** reads consumer-group offsets and exposes `kafka_consumergroup_lag`.

Everything comes from `deploy/monitoring/`: `prometheus.yml`, the Grafana provisioning files and
`dashboards/tracewell.json`. The same files are used on kind. To change the dashboard, edit it in Grafana,
export the JSON, and replace `tracewell.json` (provisioned dashboards can't be saved from the UI).

Panels: ingest rate, writer rows/s, consumer lag per group, p95 latency per service, eval scores/s, alerts
fired, query cache hits and misses, rate-limited requests. **Some panels are empty until the other tracks
emit the metrics `docs/contracts/README.md` promises** (for example `evals_scored_total`,
`ingest_spans_accepted_total`, `query_cache_requests_total`, `ingest_rate_limited_total`).

## Kubernetes on kind (the real cluster)

`deploy/kind/up.sh` builds a 4-node kind cluster (1 control plane, 3 workers) and deploys everything:

| Piece | How | Where |
|---|---|---|
| Kafka | Strimzi operator, 3 brokers in KRaft mode, topics as `KafkaTopic` resources (6 partitions, RF 3, `min.insync.replicas=2`), Kafka exporter | `deploy/k8s/kafka/` |
| ClickHouse | Altinity operator, cluster `tracewell`: 2 shards x 2 replicas, 3 Keeper nodes | `deploy/k8s/clickhouse/` |
| ClickHouse schema | replicated local tables + Distributed tables | `deploy/migrations/clickhouse-cluster/001_cluster.sql` |
| Apps, Postgres, Redis | one Helm chart | `deploy/helm/tracewell/` |
| Prometheus, Grafana | plain Deployments, same config as compose | `deploy/k8s/monitoring/` |
| metrics-server, HPAs | metrics-server (with `--kubelet-insecure-tls`, which kind needs) in `kube-system`; CPU HPAs for ingest and evals | `deploy/kind/up.sh`, `deploy/k8s/hpa.yaml` |

You need `docker`, `kind`, `kubectl` and `helm` (`brew install kind helm`), and Docker Desktop running.

```
bash deploy/kind/up.sh        # create everything (re-run any time; every step is idempotent)
bash deploy/kind/down.sh      # delete the cluster and ALL its data
kubectl --context kind-tracewell -n tracewell get pods
```

Everything lives in the `tracewell` namespace. Open `localhost:8080` for the gateway, `localhost:3000` for
the dashboard (web, NodePort 30030) and `localhost:3300` for Grafana (`admin` / `tracewell`). If
`gateway/envoy.yaml` doesn't exist on your branch, `up.sh` warns and deploys without the gateway, so nothing
answers on 8080 until you re-run it.

On kind the app images are built locally and loaded into the cluster (`bash deploy/scripts/build-images.sh --kind`;
the chart's `pullPolicy: Never` means kind never pulls). After a code change, rebuild with that script, then
`kubectl -n tracewell rollout restart deployment/<service>`. EKS pulls from a registry instead, see
[Container images](#container-images-ghcr).

### How much memory kind needs

**Estimate, not measured yet** (replace with the real number from a first run, using `docker stats` and
`kubectl top pods`): the pods *request* roughly 5.5 GB (Kafka 1.5, ClickHouse 2, Keeper 0.4, operators 0.4,
apps 0.6, Postgres/Redis/Prometheus/Grafana 0.4) and can burst higher, up to their limits. With kind's own
overhead, expect 8 to 10 GB used. Give Docker Desktop at least 10 GB. On a 16 GB laptop that leaves little
for anything else. If the cluster doesn't fit on your machine, that's expected: keep using compose day to
day and use kind for the replication and failure demos.

### Helm chart

`deploy/helm/tracewell/` is one chart. `values.yaml` has a `services:` map, and one template turns each
entry into a Deployment and a Service. Each gets its env from the table in `docs/contracts/README.md`,
`/healthz` liveness, `/readyz` readiness and `terminationGracePeriodSeconds: 30`. Postgres (a StatefulSet
with a volume) and Redis (no persistence) are in the chart too, using the same images as compose, and a Helm
hook runs the Postgres migrations after each install or upgrade. Check it without a cluster:

```
helm lint deploy/helm/tracewell
helm template tracewell deploy/helm/tracewell | kubeconform -strict -summary
helm template tracewell deploy/helm/tracewell -f deploy/helm/tracewell/values-eks.yaml | kubeconform -strict -summary
```

Probes: `evals` is ready on `/readyz`; `web` has no `/readyz`, so both its probes use `/healthz`. `evals` has a
1536Mi memory limit because Detoxify and PyTorch are OOM-killed at 512Mi.

Two chart options go beyond the basics:

- `autoscaled: true` on a service leaves `replicas` out of its Deployment, so the HPA owns the count and a
  `helm upgrade` doesn't reset it. Ingest and evals use it.
- `service.public` adds a second Service, `<name>-lb`, of type LoadBalancer that exposes only the main port.
  EKS uses it for the gateway and web. It is separate from the normal Service on purpose: that one also has
  Envoy's admin port 9901, which Prometheus scrapes in-cluster and which must not be on a public load balancer.

`values-eks.yaml` is the EKS overlay (GHCR images, the two `public` blocks). The kind render doesn't change
when it isn't used.

### Prove it works

```
bash deploy/scripts/cluster-proof.sh
```

Inserts rows through the Distributed table, then prints, per ClickHouse pod, how many rows it holds and its
`system.parts`. It checks that both shards have rows and that the two replicas of each shard match, then
removes its rows. To look yourself:

```
kubectl -n tracewell exec chi-tracewell-tracewell-0-0-0 -- clickhouse-client -u tracewell --password tracewell \
  -q "SELECT _shard_num, hostName(), count() FROM clusterAllReplicas('tracewell', tracewell.traces_local) GROUP BY 1, 2 ORDER BY 1, 2"
```

### Chaos demo

```
bash deploy/scripts/chaos-demo.sh
```

Sends 500 tagged traces through the gateway (about 25 seconds) while it deletes one Kafka broker
(`tracewell-dual-role-1`, at 3s), one ClickHouse replica (`chi-tracewell-tracewell-1-1-0`, at 8s) and the
Redis pod (at 13s). Clients retry like the SDKs do and resend the same batch, so a retry is a duplicate that
the writer's dedupe and ReplacingMergeTree turn back into one row. It exits 0 only if all of these hold:

- ingest accepted all 500 traces (HTTP 202);
- `count()` is 500 in `tracewell.traces FINAL` for this run's tag (nothing lost, nothing doubled);
- the replicas of each shard hold the same rows for this run (no drift);
- `ingest_rate_limit_errors_total` went up, which proves ingest failed open while Redis was down instead of
  dropping requests;
- the broker, replica and Redis pod all came back;
- `deploy/scripts/cluster-proof.sh` still passes.

Deleting Redis also affects the dashboard, though not the script's result (it never calls `query`): `query`'s
`/readyz` checks Redis, so it can go unready for a few seconds, and the contract keeps login sessions only in
Redis, which has no persistence, so expect to log in again afterwards (not tested). Don't reload the dashboard
while it runs.

`BASE_URL` points it at another gateway (the EKS one), and `CHAOS_TRACES` and `CHAOS_RPS` change the load; the
header of the script lists every setting. If it ends with fewer than 500 stored, messages were probably
dead-lettered after their retries ran out: `kubectl -n tracewell exec deploy/writer -- /dlq-replay inspect`.
Watch the "Consumer lag" panel in Grafana climb and then drain while it runs.

## Autoscaling (HPA)

`deploy/k8s/hpa.yaml` has two `autoscaling/v2` HPAs at 60% CPU: `ingest` 1 to 4 replicas and `evals` 2 to 6
(evals reads 6 partitions, so more replicas would sit idle). They need metrics-server, which both `up.sh`
scripts install.

```
kubectl -n tracewell get hpa -w
```

`TARGETS` shows `<unknown>` for the first minute after metrics-server starts. The percentage is of the CPU
*request* (50m), so 60% is about 30m of CPU: the HPAs scale up under light load. That suits the demo, but
it isn't a capacity figure. Evals pods can use up to 1536Mi each, so on kind watch Docker's memory while it
scales out.

## Load test (k6)

`loadtest/k6.js` sends real `IngestBatch` JSON to `POST /v1/ingest`. Its two scenarios:

| Scenario | What it does | Passes if |
|---|---|---|
| `fanout_load` | Round-robins the 12 load tenants (`tw_load_61` to `tw_load_72`), 300 requests/s for 2 minutes by default | at least 99% of requests get 202 |
| `noisy_neighbor` | Floods `tw_demo_otherkey` at 500 requests/s while `noisy_neighbor_probe` times `tw_dev_localkey` at 10 requests/s | the flood gets `429`s, and the probe has p95 under 100 ms and no failures |

The tenants are `proj_load_61` to `72`, not `01` to `12`, because those 12 IDs hash to exactly 2 projects per
`traces.raw` partition (`traces.raw` is keyed by `project_id`, so one project only ever uses one partition).
`01` to `12` would leave a partition empty and an evals replica idle. The mapping is in
`docs/contracts/postgres_round3.sql`.

```
k6 run loadtest/k6.js                              # both scenarios, one after the other
k6 run -e SCENARIO=fanout_load loadtest/k6.js      # just one (or SCENARIO=noisy_neighbor)
BASE_URL=http://<gateway-nlb>:8080 k6 run loadtest/k6.js     # against EKS
docker run --rm -i -v "$PWD/loadtest:/s:ro" -e BASE_URL=http://host.docker.internal:8080 grafana/k6 run /s/k6.js
```

`brew install k6`, or use the Docker image above. Other settings are `FANOUT_RPS`, `FANOUT_DURATION`,
`FANOUT_TRACES` and `FLOOD_DURATION` (see the header of the script). The gateway allows 1000 requests/s in
total across all clients, so keep `FANOUT_RPS` under about 900, or Envoy answers `429` before ingest does and
`fanout_load` fails. Before and after a run, all 6 partitions should have moved:

```
kubectl -n tracewell exec tracewell-dual-role-0 -- /opt/kafka/bin/kafka-get-offsets.sh \
  --bootstrap-server localhost:9092 --topic traces.raw
```

A `preflight failed ... 401` message means `003_loadtest_tenants.sql` hasn't been applied: re-run
`deploy/kind/up.sh` (it refreshes the migrations ConfigMap, and the Helm migrate job applies it) or, in
compose, `docker compose up migrate`.

## AWS EKS

The same chart on real AWS nodes, for the final demo and the backup video. **It bills by the hour** (EKS
control plane, 3 x t3.large, 2 NLBs, EBS volumes: roughly $0.40 an hour in total at on-demand prices, so check
the current ones). Run `down.sh` when you're done. You need `aws` (logged in), `eksctl`, `kubectl` and `helm`.

```
bash deploy/eks/up.sh            # slow the first time (not timed yet; the cluster alone takes ~15 min); re-run after a failure
bash deploy/eks/down.sh          # asks first; deletes everything, then checks the account
bash deploy/eks/down.sh --check  # only checks for leftovers, deletes nothing
```

| Piece | How | Where |
|---|---|---|
| Cluster | `eksctl`: 3 `t3.large` nodes, one per AZ in `us-west-2`, IAM OIDC, the `aws-ebs-csi-driver` addon, no NAT gateway, everything tagged `project=tracewell` | `deploy/eks/cluster.yaml` |
| Storage | default `gp3` StorageClass (`ebs.csi.aws.com`, `WaitForFirstConsumer`), so all 11 PVCs bind | `deploy/eks/storageclass-gp3.yaml` |
| Apps | the same Helm chart, with GHCR images and two NLBs | `deploy/helm/tracewell/values-eks.yaml` |
| Autoscaling | metrics-server (without kind's `--kubelet-insecure-tls`) and the same HPAs | `deploy/eks/up.sh`, `deploy/k8s/hpa.yaml` |

Why these choices: the stack is about 38 pods, and `t3.small` and `t3.medium` allow only 11 and 17 pods per node
(VPC CNI IP limits), while `t3.large` allows 35. There is no NAT gateway because the nodes sit in public
subnets: that saves its hourly charge and one more thing to delete. EKS also ships a `gp2` class marked
default, and two defaults make PVCs fail, so `up.sh` clears gp2's flag before applying gp3.

`up.sh` first checks that GHCR serves all six images anonymously and stops before creating anything if not.
After the install it waits for the two load balancers and runs `helm upgrade` again to set `ALERTER_WEB_URL` to
the web hostname, because AWS only assigns the hostname after the first install. It ends by printing the
gateway URL (`http://<gateway-nlb>:8080`, HTTP and gRPC), the dashboard URL (`http://<web-nlb>`) and the k6 and
chaos commands for them. The NLBs are layer 4, so HTTP/2 should reach Envoy untouched (gRPC through them hasn't been tested yet, see
Known gaps). Only the traffic port is public: Envoy's admin port stays inside the cluster. Grafana isn't public either:

```
kubectl --context tracewell-eks -n tracewell port-forward svc/grafana 3300:3000    # http://localhost:3300
```

`down.sh` works in this order, which matters. It deletes the LoadBalancer Services first, so Kubernetes deletes
the NLBs. Then it deletes Kafka, ClickHouse and every PVC *while the EBS driver is still running*, because only
that driver deletes a PVC's volume. If you delete the cluster first, the volumes are orphaned and keep billing.
Then it runs `eksctl delete cluster`. Last, it asks AWS (not Kubernetes) whether anything is left: the cluster,
EC2 nodes, load balancers tagged for the cluster, EBS volumes tagged `project=tracewell` or created for a PVC
in the namespace, and `eksctl-tracewell-*` CloudFormation stacks. It prints `PASS` and exits 0 only if none is.

### Container images (GHCR)

EKS pulls `ghcr.io/eugenelacatis/tracewell/<service>` for ingest, writer, query, alerter, evals and web. The
workflow `.github/workflows/images.yml` builds them for `linux/amd64` (an image built on Apple Silicon fails
on EC2 with `exec format error`) and pushes them on every push to `main`, or when run by hand from the Actions
tab. Each build gets a `sha-<short>` tag, and builds on `main` also get `latest`. A manual run on a branch gives
you `sha-...` images to deploy before merging:

```
IMAGE_TAG=sha-1a2b3c4 bash deploy/eks/up.sh
```

The workflow is separate from `ci.yml` because `ci.yml` cancels superseded runs, which must not cancel a push.
GHCR packages start out private. After the first run, the repo owner has to set each of the six packages to
Public (GitHub > Packages > the package > Package settings > Change visibility), or the nodes can't pull them
and pods sit in `ImagePullBackOff`.

## Public VM (demo v2)

A single VM runs the compose stack for the investor demo (`deploy/vm/`). Caddy is the only thing with
published ports (80 and 443) and gets real HTTPS certificates:

| Address | Goes to |
|---|---|
| `app.<domain>` | dashboard (visitors are signed in as a guest of Fernpay's org) |
| `api.<domain>` | Envoy gateway: ingest (HTTP and gRPC) and the read API |
| `grafana.<domain>` | Grafana, public read-only (admin login to edit) |
| `fernpay.<domain>` | the Fernpay demo app, password-protected; answers `502` while it's stopped |

`<domain>` defaults to `<ip-with-dashes>.sslip.io`, a free name that resolves to the IP.

```
deploy/vm/aws.sh create                     # a t3.large in us-west-2; costs about $2 a day while running
deploy/vm/up.sh ubuntu@<ip>                 # install Docker, copy this working tree, build, start, check
deploy/vm/fernpay.sh ubuntu@<ip> start      # only around a recording
deploy/vm/fernpay.sh ubuntu@<ip> seed 30    # fill the dashboard (about 2 cents of Claude)
deploy/vm/fernpay.sh ubuntu@<ip> stop
deploy/vm/aws.sh stop                       # keeps the disk and address; destroy removes everything
```

- **Images are built on the VM** from the copy of your working tree (15-20 minutes the first time), so the
  demo runs exactly what's on your machine and doesn't depend on GHCR. Re-run `up.sh` to deploy changes.
- **Seed credentials are disabled.** The repo's `dev@tracewell.local` login and `tw_dev_localkey`,
  `tw_demo_otherkey` and load-test keys are public, so `tenant.sql` revokes them on the VM, and `up.sh` checks
  that they're rejected.
- **Grafana is public and read-only:** anyone can view the "Tracewell overview" dashboard without signing in
  (role `Viewer`), and the dashboard's "Platform health" link opens it. Its top row shows traces per second,
  ingest acknowledgement p95 (the wait for Kafka, the main part of ingest latency), consumer lag, dead
  letters and evals per second. A viewer can run read queries against Prometheus, which holds platform
  metrics only (including per-project rate-limit counts), no prompts or customer data.
- **Secrets:** the Claude key is read from `~/.tracewell.env`; the other passwords are generated once into
  `~/.tracewell-vm.env` on your machine (keep it: it has the demo logins). Neither is in the repo. The server's
  copy is `~/tracewell/.env`, mode 600.
- **Data:** ClickHouse drops rows after 90 days (`ttl.sql`), so the disk can't fill up.
- **Logs:** `ssh ubuntu@<ip>`, then `cd tracewell && docker compose -p tracewell ... logs <service>`.
- **Known limit:** the guest can't change anything in the dashboard, but a visitor who copies the session
  cookie can call the API directly (see `docs/services/web.md`).

## Health endpoints

Every app serves `/healthz` (is the process alive?), `/readyz` (are its dependencies reachable?) and
`/metrics` (Prometheus). Compose healthchecks use `/healthz`, so "healthy" in `docker compose ps`
means the process is up, not that Kafka and the databases are working. To check dependencies:

```
for p in 8081 8082 8083 8084 8085; do curl -fs -m 5 localhost:$p/readyz && echo " $p ok"; done
```

## Checks that run automatically

- **Smoke test:** `bash deploy/scripts/smoke.sh` builds the whole stack, waits for every `/healthz`
  (and the gateway's `/ready` once `gateway/envoy.yaml` exists), checks the round 2 Postgres migration ran,
  and tears it down. It uses its own compose project, so it won't touch your dev data, but it needs the
  host ports free: run `docker compose down` first. `SMOKE_KEEP=1` leaves the stack up afterwards.
  `SMOKE_TIMEOUT=300` waits longer.
- **CI** (`.github/workflows/ci.yml`, on PRs to `main`): `go vet` and `go test` per Go service, `ruff` (it
  blocks for every Python project, evals included) and `pytest` for the Python projects, `npm run lint` and
  `npm run build` for web, `npm run lint` and `npm test` for `sdk/ts`, `buf breaking` on `proto/`, an image
  build followed by the smoke test, and a `deploy-config` job that checks the Helm chart (default values and
  `values-eks.yaml`), the Kafka, ClickHouse and monitoring manifests, the EKS StorageClass, the compose files,
  the Prometheus config and Grafana dashboard, that every script parses, and that each migration (001 to 003
  for Postgres) is still an exact copy of its contract. Jobs skip folders that don't exist yet.
- **Images** (`.github/workflows/images.yml`, on pushes to `main` and by hand): builds and pushes the six
  `linux/amd64` images to GHCR, see [Container images](#container-images-ghcr).

## Troubleshooting

| Symptom | Likely cause and fix |
|---|---|
| `port is already allocated` on `up` | Something on your machine already uses that port, often a local Postgres on 5432. Stop it, or stop the other compose stack. |
| Tables are missing or the schema looks old | The data volume predates the migration. `docker compose down -v`, then `up`. |
| An app never becomes healthy | `docker compose logs <service>`. Check that `docker compose ps -a` shows `kafka-init` as `Exited (0)`. |
| Container can't reach Kafka | It must use `kafka:29092`, not `localhost:9092`. |
| Consumer group shows lag that doesn't shrink | That consumer is down or stuck. `docker compose logs <service>`, then `docker compose restart <service>`. |
| Everything is slow or containers get killed | Give Docker Desktop more memory. ClickHouse and Kafka are the heavy ones. Try light mode (above). |
| `gateway` exits right away | `gateway/envoy.yaml` doesn't exist yet (Track D). Delete the empty `gateway/envoy.yaml` folder Docker created, and start with `--scale gateway=0`. |
| A Grafana panel is empty | That metric isn't emitted by the service yet, or no traffic has arrived. Check Prometheus, Status, Targets, then query the metric by name. |
| kind pods stuck `Pending` or `OOMKilled` | Docker Desktop memory is too low. Raise it, or `bash deploy/kind/down.sh` and use compose. |
| `up.sh` stops waiting on Kafka or ClickHouse | `kubectl -n tracewell get pods` and `describe` the pending one. First run downloads several GB of images, so just re-run it. |
| EKS `up.sh` stops with "GHCR can't serve ..." | The images aren't built yet (merge to `main`, or run the Images workflow), or the packages are still private. See [Container images](#container-images-ghcr). It stops before creating anything that costs money. |
| EKS pods in `ImagePullBackOff` | The package is private, or `IMAGE_TAG` doesn't exist. `kubectl -n tracewell describe pod <pod>` shows the pull error. |
| EKS PVCs stay `Pending` | Two default StorageClasses, or the EBS CSI addon isn't active. `kubectl get storageclass` should show only `gp3` as default, and `eksctl get addon --cluster tracewell` should show `aws-ebs-csi-driver` as `ACTIVE`. |
| `gateway-lb` or `web-lb` shows `<pending>` | AWS is still creating the NLB; give it a few minutes. If it stays, `kubectl -n tracewell describe svc gateway-lb` shows why. |
| `kubectl get hpa` shows `<unknown>` | metrics-server isn't ready yet (about a minute after start), or the pod has no CPU request. `kubectl top pods` should print numbers. |
| k6 stops with `preflight failed ... 401` | `003_loadtest_tenants.sql` wasn't applied. See [Load test](#load-test-k6). |
| `down.sh` ends with `FAIL` | It lists what is still in the account. Re-run it, which finishes interrupted deletes. A stack in `DELETE_FAILED` or a load balancer still attached to the VPC is the usual cause. |

## Known gaps

- Compose's `web` service has no healthcheck, although `web` serves `/healthz` now (the Helm chart uses it).
  The comment above `web` in `docker-compose.yml` is out of date and the healthcheck can be added.
- Some dashboard panels stay empty until the services emit the contract's metric names (see Monitoring).
- Operator versions are pinned in `deploy/kind/up.sh` and `deploy/eks/up.sh` (Strimzi 1.3.1, Altinity 0.27.4,
  metrics-server chart 3.12.2). They are duplicated, so change both.
- **No live-cluster results are recorded yet.** The kind setup was written against the operators' documented
  behaviour. For round 3, these were checked offline only (`helm lint`, `kubeconform`, `eksctl --dry-run`,
  `bash -n`) or against compose, with no end-to-end run recorded: the HPAs scaling under `fanout_load`, k6
  through the gateway, `chaos-demo.sh` as a whole, and everything on EKS (cluster, EBS binding, NLBs, gRPC
  through the NLB, `down.sh`). The leftover check in `down.sh` was tested against canned AWS responses only. Update this list
  after the EKS rehearsal on Dec 5.
- No throughput figure has been measured. `fanout_load` defaults to 300 requests/s, chosen to stay under the
  gateway's 1000 requests/s limit, not to find a limit.
