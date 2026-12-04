# ADR 004: Self-hosted operators on EKS instead of managed AWS services

- Status: Accepted (Track B, Round 3). Validated offline only; the cluster itself is brought up for the
  first time on Sat Dec 5 (see Evidence).
- Date: 2026-12-03
- Scope: how the final demo runs on AWS: Kafka, ClickHouse, Postgres, Redis and the apps. The files are
  `deploy/eks/`, `deploy/helm/tracewell/values-eks.yaml` and `.github/workflows/images.yml`.

## Context

The final demo and the backup video run on AWS (bring-up on Sat Dec 5, presentation on Mon Dec 7, then
teardown). It needs a 3-broker Kafka, a 2x2 ClickHouse, the apps with HPAs, and the failure demo that deletes
a broker pod, a ClickHouse replica pod and the Redis pod.

AWS has managed versions of some pieces: MSK for Kafka, RDS for Postgres and ElastiCache for Redis. It has no
managed ClickHouse (ClickHouse Cloud is a separate vendor). The cluster lives for a few days and bills by the
hour. The same stack already runs on kind, and what we rehearse there should be what runs on AWS. Showing
replication, sharding and fault tolerance ourselves is Track B's job in `docs/PLAN.md`.

## Decision

1. **Run on EKS and self-host the stateful systems with the operators already used on kind.** Strimzi 1.3.1
   runs Kafka, and the Altinity operator 0.27.4 runs ClickHouse and Keeper, from the same manifests in
   `deploy/k8s/`. Postgres and Redis are single instances in the Helm chart, as on kind.
2. **One chart, two values files.** `values-eks.yaml` overrides only the image source (GHCR, built for
   `linux/amd64`), the two load balancers and `ALERTER_WEB_URL`. Everything else is the same as on kind.
3. **Cluster shape** (`deploy/eks/cluster.yaml`, created with `eksctl`):
   - 3 `t3.large` nodes, one per availability zone. About 38 pods run, and a node's pod limit comes from the
     VPC CNI: 11 on `t3.small`, 17 on `t3.medium`, 35 on `t3.large`.
   - A default `gp3` StorageClass through the EBS CSI driver, with `WaitForFirstConsumer`, so all 11 PVCs bind
     in the zone where their pod runs.
   - No NAT gateway: the nodes sit in public subnets.
   - metrics-server, so the HPAs can read CPU.
   - Two Network Load Balancers, for the gateway (port 8080) and the dashboard (port 80). A Network Load
     Balancer works at layer 4, so HTTP/2 should pass through for gRPC. Only those traffic ports are public.
4. **Treat cost and leftovers as part of the design.** Everything is tagged `project=tracewell`. `down.sh`
   deletes in dependency order (load balancers, then workloads and volumes while the EBS driver still runs,
   then the cluster) and then asks AWS whether any node, load balancer, EBS volume or CloudFormation stack is
   left. It exits non-zero if so.

## Alternatives considered

- **Managed services (MSK, RDS, ElastiCache, ClickHouse Cloud).** Less to operate, but: we could not run the
  failure demo as designed, since a managed broker has no pod to delete; what we rehearse on kind would differ
  from what we present; and ClickHouse would be an outside vendor's service, not the layout in ADR 002. The
  prices were not compared in detail.
- **One EC2 instance running docker compose.** The cheapest and simplest. It has no replication, sharding or
  HPA to show, and no pods to delete. (Images must be `linux/amd64` on EC2 either way.)
- **EKS on Fargate.** Fargate pods can't use EBS volumes, and Kafka, ClickHouse and Postgres need them.
- **Smaller nodes (`t3.medium`).** Cheaper, but 3 nodes give only 3 x 17 pod slots, and the system add-ons
  (CNI, kube-proxy, DNS, the EBS driver, metrics-server) take a share of them. The whole stack is about 38 pods
  before the HPAs add up to 7 more (3 for ingest, 4 for evals), so there would be almost no headroom.
- **An Application Load Balancer through the AWS Load Balancer Controller.** ALBs support gRPC, but the
  controller needs its own install and IAM setup. The built-in `aws-load-balancer-type: nlb` annotation needs
  nothing extra.
- **`kubectl port-forward` instead of public load balancers.** Nothing public and nothing to clean up, but k6
  and the backup video then have to run from one machine on a forwarded port.
- **Terraform instead of `eksctl`.** More code for a single cluster that exists for a few days.

## Consequences

Good:
- What we rehearse on kind is what runs on AWS: same chart, same operators, same manifests, same failure demo.
- The stateful systems are not tied to AWS services, and the whole environment can be deleted in one command.

Costs and limits:
- **We operate the stateful systems.** There are no managed upgrades, backups or monitoring. The data is demo
  data: the StorageClass reclaims volumes on delete, so deleting the cluster deletes it.
- **Postgres and Redis are single points of failure.** A Redis outage is absorbed because ingest fails open
  (ADR 003). `query-svc` is less lucky: its `/readyz` checks Redis, so it can go briefly unready, and the
  contract keeps dashboard sessions only in Redis, which has no persistence, so a Redis restart most likely logs
  everyone out (not tested). A Postgres outage makes ingest return `503` for any API key not in its 60 second cache.
- **Stateful pods are tied to the zone of their EBS volume.** If a node is lost, its pod can only restart in
  that zone, and it stays `Pending` until a node exists there.
- **It bills by the hour**, roughly $0.40 at on-demand prices (not measured). A forgotten cluster, an orphaned
  volume or a load balancer left behind keeps billing, which is why `down.sh` has the leftover check.
- **No TLS on the public endpoints.** The gateway and the dashboard are plain HTTP, including the dashboard
  login. API-key and session checks in the services are the only protection. That is acceptable only for a
  short-lived demo.
- **The images must be readable by the nodes.** The GHCR packages have to be made public, or the chart needs an
  `imagePullSecret`. `up.sh` refuses to start until GHCR serves all six images.
- **The operator versions are pinned in two scripts** (`deploy/kind/up.sh` and `deploy/eks/up.sh`) and have to
  be changed in both.
- The region is fixed (`us-west-2`) in `cluster.yaml`.

## Evidence

Nothing has run on AWS yet. The account had no EKS clusters, instances, volumes, load balancers or stacks in
`us-west-2` when this was written. What has been checked offline:

| Claim | Check | Result |
|---|---|---|
| The cluster config is accepted | `eksctl create cluster --dry-run` | 3 zones, 3 nodes, `nat: Disable`, OIDC and the EBS CSI addon with its policy all resolved as written |
| The EKS chart renders and is valid | `helm lint` and `kubeconform -strict` on the `values-eks.yaml` render, in CI | 21 resources valid, including the two `-lb` Services. The kind render is byte-identical to before the change |
| `down.sh` finds leftovers | A fake `aws` for each category, and the real query expressions on canned AWS responses | Each leftover type gives `FAIL` and exit 1. Queries match only this cluster's resources. Not run against real leftovers |
| `up.sh` stops before spending money if the images are missing | The GHCR check against `ghcr.io`: a public image passes, a missing tag fails | Works both ways. Today all six Tracewell images fail, because none has been built yet |

To be measured on Dec 5 (record the results here):

| Claim | Planned check |
|---|---|
| All 11 PVCs bind on `gp3` | `kubectl get pvc` at the end of `up.sh` |
| Both load balancers work, and gRPC passes through | k6 and the Python and TS SDKs against `http://<gateway-nlb>:8080` |
| HPAs scale on EKS | `kubectl get hpa -w` during k6 `fanout_load` |
| The failure demo passes on EKS | `deploy/scripts/chaos-demo.sh` |
| Nothing is left behind, and the real cost | `down.sh` ending in `PASS`, then the AWS bill |
