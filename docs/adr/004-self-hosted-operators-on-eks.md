# ADR 004: Self-hosted Kubernetes operators on AWS EKS

- Status: Accepted (Track B, Round 3)
- Date: 2026-12-03
- Scope: Kubernetes deployment topology across `kind` and AWS EKS (`deploy/helm/`, `deploy/k8s/`, `deploy/eks/`)

## Context

We need to run the full Tracewell cluster (3 Kafka brokers, 4 ClickHouse pods, 3 ClickHouse Keepers, Postgres, Redis, Prometheus, Grafana, Envoy, and 6 app services, about 38 pods total) both locally on `kind` for development and on AWS EKS for the live class demo and backup video.

Managed cloud services like Amazon MSK and ClickHouse Cloud would take away our ability to delete a Kafka broker pod or ClickHouse replica pod with `kubectl delete pod` during the chaos demo, and they carry higher baseline hourly costs and separate Terraform/console setup.

## Decision

1. Run Strimzi (`1.3.1`, KRaft mode) for Kafka and the Altinity ClickHouse Operator (`0.27.4`) for ClickHouse + Keeper inside Kubernetes on both `kind` and EKS, using the same Helm chart (`deploy/helm/tracewell/`) and Kubernetes manifests (`deploy/k8s/`).
2. Provision EKS only during the rehearsal and presentation window with `eksctl` (`3` `t3.large` nodes across availability zones, IAM OIDC, `aws-ebs-csi-driver` with a default `gp3` `StorageClass` using `WaitForFirstConsumer` so all 11 PVCs bind in the right AZ). Smaller nodes like `t3.medium` hit AWS VPC CNI pod-per-node limits before 38 pods schedule.
3. Build `linux/amd64` container images for all 6 app services in GitHub Actions (`.github/workflows/images.yml`) and push them to GHCR (`ghcr.io/eugenelacatis/tracewell/<svc>`), avoiding `exec format error` from Apple Silicon laptops.
4. Expose `gateway` and `web` on EKS with AWS Network Load Balancers (`aws-load-balancer-type: "nlb"`) so HTTP/2 gRPC streams pass through to Envoy cleanly, and inject the `web` NLB URL into `ALERTER_WEB_URL` so Slack alert links open the EKS dashboard.
5. Install `metrics-server` and `autoscaling/v2` HPAs on both `kind` and EKS (`ingest` 1 to 4 replicas, `evals` 2 to 6 replicas at 60% CPU utilization).
6. Keep EKS cost low (~$0.35/hr for the 3 nodes plus control plane) by running `deploy/eks/up.sh` before Saturday rehearsal and `deploy/eks/down.sh` right after Monday's class, verifying zero lingering EBS volumes or NLBs.

## Alternatives considered

- Managed MSK + RDS + ElastiCache + ClickHouse Cloud. Less operator YAML, though it breaks parity with local `kind`, costs more, and prevents killing individual broker or ClickHouse replica pods in `chaos-demo.sh`.
- Running the final demo on `kind` on a laptop. Free and fast, yet a 38-pod cluster plus `k6` and screen recording saturates laptop RAM and CPU and risks OOM kills during the live presentation.
- Classic AWS ELB or HTTP ALB in front of Envoy. An ALB terminates HTTP/2 differently and adds extra configuration for gRPC, whereas an L4 NLB forwards TCP directly to Envoy's `AUTO` HTTP/1.1 + HTTP/2 listener.

## Consequences

Good:
- One set of manifests and scripts (`chaos-demo.sh`, `cluster-proof.sh`, `k6.js`) works on both `kind` and EKS by swapping `BASE_URL` and `values-eks.yaml`.
- Real pod deletions on Kafka, ClickHouse, and Redis visibly prove fault tolerance in `kubectl get pods` and Grafana.
- Pre-baked `linux/amd64` images in GHCR let EKS pods pull quickly without compiling on nodes.

Costs and limits:
- We own operator upgrades, PVC binding, and teardown hygiene (forgetting `deploy/eks/down.sh` leaves paid EKS, NLB, and EBS resources running).
- Cold EKS bring-up takes roughly 15 to 20 minutes for node groups, operators, and ClickHouse/Kafka readiness.
- Postgres and Redis remain single-pod deployments in the Helm chart to keep pod count and cost within 3 `t3.large` nodes; Redis failure is handled by fail-open logic in `ingest-svc` and `query-svc`.
