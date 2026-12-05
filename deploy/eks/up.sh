#!/usr/bin/env bash
# Creates the EKS cluster and deploys all of Tracewell onto it. The EKS counterpart of deploy/kind/up.sh:
#   eksctl cluster (3 x t3.large, EBS CSI) -> gp3 default StorageClass -> metrics-server
#   -> Strimzi + Altinity operators -> Kafka (3 brokers) -> ClickHouse 2x2 + Keeper
#   -> Postgres/Redis + apps from GHCR (Helm, values-eks.yaml) -> two NLBs -> Prometheus + Grafana + HPAs
# Safe to re-run: every step is idempotent, so after a failure just run it again.
#
# THIS COSTS MONEY while it exists (EKS control plane + 3 x t3.large + 2 NLBs + EBS volumes, roughly
# $0.40/hour all in at on-demand prices). Run deploy/eks/down.sh as soon as you're done; it also proves nothing is left behind.
#
# Needs: aws (logged in), eksctl, kubectl, helm, curl. The six images must already be on GHCR and public:
# they are built by .github/workflows/images.yml when main changes, or by running that workflow by hand.
#
#   IMAGE_TAG=latest        image tag to deploy (latest, or sha-<short> from a manual run on a branch)
#   NS=tracewell            namespace for everything
#   SKIP_IMAGE_CHECK=1      don't check that GHCR has the images (they'd fail with ImagePullBackOff)
set -euo pipefail

cd "$(dirname "$0")/../.."
CLUSTER_FILE=deploy/eks/cluster.yaml
# One source of truth: the cluster's name and region come from cluster.yaml.
CLUSTER="$(awk '/^  name:/ { print $2; exit }' "$CLUSTER_FILE")"
REGION="$(awk '/^  region:/ { print $2; exit }' "$CLUSTER_FILE")"
NS="${NS:-tracewell}"
IMAGE_TAG="${IMAGE_TAG:-latest}"
CONTEXT="tracewell-eks"
# Same versions as deploy/kind/up.sh. Change them in both.
METRICS_SERVER_VERSION=3.12.2
STRIMZI_VERSION=1.3.1
ALTINITY_VERSION=0.27.4
SERVICES="ingest writer query alerter evals web"

K="kubectl --context ${CONTEXT} -n ${NS}"
H="helm --kube-context ${CONTEXT} -n ${NS}"

step() { printf '\n==> %s\n' "$*"; }
need() { command -v "$1" >/dev/null 2>&1 || { echo "missing tool: $1" >&2; exit 1; }; }

for t in aws eksctl kubectl helm curl; do need "$t"; done
[ -n "$CLUSTER" ] && [ -n "$REGION" ] || { echo "couldn't read name/region from $CLUSTER_FILE" >&2; exit 1; }

# Waits until a resource exists, then until a jsonpath equals a value (kubectl wait fails on a missing resource).
wait_for() { # <resource> <jsonpath> <value> <timeout seconds>
  local deadline=$((SECONDS + $4))
  until $K get "$1" >/dev/null 2>&1; do
    [ "$SECONDS" -ge "$deadline" ] && { echo "timed out waiting for $1 to exist" >&2; exit 1; }
    sleep 3
  done
  $K wait "$1" --for="jsonpath={$2}=$3" --timeout="$(( deadline - SECONDS ))s"
}

# True if GHCR serves <svc>:<tag> to an anonymous client, which is what the nodes are.
image_is_public() { # <svc>
  local repo="eugenelacatis/tracewell/$1" token code
  token="$(curl -fsS "https://ghcr.io/token?scope=repository:${repo}:pull" 2>/dev/null | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')"
  [ -n "$token" ] || return 1
  code="$(curl -s -o /dev/null -w '%{http_code}' -H "Authorization: Bearer ${token}" \
    -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json' \
    "https://ghcr.io/v2/${repo}/manifests/${IMAGE_TAG}")"
  [ "$code" = 200 ]
}

# Waits for a LoadBalancer Service to get its hostname, prints it.
lb_hostname() { # <service> <timeout seconds>
  local deadline=$((SECONDS + $2)) host
  while [ "$SECONDS" -lt "$deadline" ]; do
    host="$($K get svc "$1" -o jsonpath='{.status.loadBalancer.ingress[0].hostname}' 2>/dev/null || true)"
    [ -n "$host" ] && { echo "$host"; return 0; }
    sleep 5
  done
  return 1
}

step "Preflight"
echo "AWS account/identity: $(aws sts get-caller-identity --query Arn --output text | sed 's/[0-9]\{12\}/<account>/')"
echo "cluster: ${CLUSTER}   region: ${REGION}   namespace: ${NS}   image tag: ${IMAGE_TAG}"
if [ "${SKIP_IMAGE_CHECK:-0}" = "1" ]; then
  echo "SKIP_IMAGE_CHECK=1: not checking GHCR"
else
  missing=""
  for svc in $SERVICES; do image_is_public "$svc" || missing="$missing $svc"; done
  if [ -n "$missing" ]; then
    echo "GHCR can't serve ghcr.io/eugenelacatis/tracewell/<svc>:${IMAGE_TAG} anonymously for:${missing}" >&2
    echo "Either the images haven't been built (run the 'Images' workflow, or merge to main), or the packages are" >&2
    echo "still private (GitHub > Packages > each package > Package settings > Change visibility > Public)." >&2
    echo "Stopping before creating anything that costs money. SKIP_IMAGE_CHECK=1 overrides." >&2
    exit 1
  fi
  echo "GHCR has all six images at :${IMAGE_TAG}"
fi

step "EKS cluster '${CLUSTER}' (about 15 minutes the first time)"
if eksctl get cluster --name "$CLUSTER" --region "$REGION" >/dev/null 2>&1; then
  echo "already exists"
else
  eksctl create cluster -f "$CLUSTER_FILE"
fi
aws eks update-kubeconfig --name "$CLUSTER" --region "$REGION" --alias "$CONTEXT" >/dev/null
kubectl --context "$CONTEXT" get nodes
kubectl --context "$CONTEXT" create namespace "$NS" --dry-run=client -o yaml | kubectl --context "$CONTEXT" apply -f -

step "gp3 default StorageClass"
# EKS ships a `gp2` class marked default. Two defaults make PVCs fail, so clear gp2's flag first.
if kubectl --context "$CONTEXT" get storageclass gp2 >/dev/null 2>&1; then
  kubectl --context "$CONTEXT" annotate storageclass gp2 storageclass.kubernetes.io/is-default-class=false --overwrite
fi
kubectl --context "$CONTEXT" apply -f deploy/eks/storageclass-gp3.yaml
kubectl --context "$CONTEXT" get storageclass

step "metrics-server ${METRICS_SERVER_VERSION} (the HPAs need it)"
helm repo add metrics-server https://kubernetes-sigs.github.io/metrics-server/ >/dev/null 2>&1 || true
helm repo update >/dev/null
# EKS kubelets have valid certs, so unlike kind this doesn't need --kubelet-insecure-tls.
helm --kube-context "$CONTEXT" -n kube-system upgrade --install metrics-server metrics-server/metrics-server \
  --version "$METRICS_SERVER_VERSION"
kubectl --context "$CONTEXT" -n kube-system rollout status deployment/metrics-server --timeout=180s

step "Operators (Strimzi ${STRIMZI_VERSION}, Altinity ${ALTINITY_VERSION})"
helm repo add strimzi https://strimzi.io/charts/ >/dev/null 2>&1 || true
helm repo add altinity https://helm.altinity.com >/dev/null 2>&1 || true
helm repo update >/dev/null
$H upgrade --install strimzi strimzi/strimzi-kafka-operator --version "$STRIMZI_VERSION" \
  --set 'resources.requests.memory=192Mi' --set 'resources.limits.memory=384Mi'
$H upgrade --install clickhouse-operator altinity/altinity-clickhouse-operator --version "$ALTINITY_VERSION"
$K rollout status deployment/strimzi-cluster-operator --timeout=300s
$K rollout status deployment/clickhouse-operator-altinity-clickhouse-operator --timeout=300s

step "Kafka (3 brokers) and topics"
$K apply -f deploy/k8s/kafka/
wait_for kafka/tracewell '.status.conditions[?(@.type=="Ready")].status' True 1200

step "ClickHouse Keeper (3) and the 2x2 cluster"
$K apply -f deploy/k8s/clickhouse/keeper.yaml
wait_for clickhousekeeperinstallation/tracewell-keeper '.status.status' Completed 900
$K apply -f deploy/k8s/clickhouse/clickhouse.yaml
wait_for clickhouseinstallation/tracewell '.status.status' Completed 1200

step "ClickHouse schema (deploy/migrations/clickhouse-cluster)"
$K exec -i chi-tracewell-tracewell-0-0-0 -- clickhouse-client -u tracewell --password tracewell --multiquery \
  < deploy/migrations/clickhouse-cluster/001_cluster.sql

step "ConfigMaps for files that live outside the Helm chart"
$K create configmap postgres-migrations --from-file=deploy/migrations/postgres --dry-run=client -o yaml | $K apply -f -
$K create configmap gateway-config --from-file=envoy.yaml=gateway/envoy.yaml --dry-run=client -o yaml | $K apply -f -

HELM_ARGS=(-f deploy/helm/tracewell/values-eks.yaml --set "image.tag=${IMAGE_TAG}")

step "Tracewell apps, Postgres and Redis (Helm, images from GHCR)"
# The first install has a placeholder ALERTER_WEB_URL: AWS hasn't made the web NLB's hostname yet.
$H upgrade --install tracewell deploy/helm/tracewell "${HELM_ARGS[@]}" --timeout 15m
for d in postgres redis ingest writer query alerter evals web gateway; do
  kind_obj=deployment; [ "$d" = postgres ] && kind_obj=statefulset
  $K rollout status "$kind_obj/$d" --timeout=600s
done

step "Load balancers (two NLBs)"
GATEWAY_HOST="$(lb_hostname gateway-lb 600)" || { echo "gateway-lb never got a hostname: kubectl describe svc gateway-lb" >&2; exit 1; }
WEB_HOST="$(lb_hostname web-lb 600)" || { echo "web-lb never got a hostname: kubectl describe svc web-lb" >&2; exit 1; }
echo "gateway: ${GATEWAY_HOST}"
echo "web:     ${WEB_HOST}"

step "Point Slack links at the web NLB (ALERTER_WEB_URL)"
$H upgrade --install tracewell deploy/helm/tracewell "${HELM_ARGS[@]}" \
  --set "services.alerter.env.ALERTER_WEB_URL=http://${WEB_HOST}" --timeout 15m
$K rollout status deployment/alerter --timeout=300s

step "Autoscaling (HPA for ingest and evals)"
$K apply -f deploy/k8s/hpa.yaml

step "Prometheus and Grafana"
$K create configmap prometheus-config --from-file=prometheus.yml=deploy/monitoring/prometheus.yml --dry-run=client -o yaml | $K apply -f -
$K create configmap grafana-datasources --from-file=deploy/monitoring/grafana/provisioning/datasources --dry-run=client -o yaml | $K apply -f -
$K create configmap grafana-dashboard-provider --from-file=deploy/monitoring/grafana/provisioning/dashboards --dry-run=client -o yaml | $K apply -f -
$K create configmap grafana-dashboards --from-file=deploy/monitoring/dashboards --dry-run=client -o yaml | $K apply -f -
$K apply -f deploy/k8s/monitoring/
$K rollout restart deployment/prometheus deployment/grafana >/dev/null  # pick up changed ConfigMaps on a re-run
$K rollout status deployment/prometheus --timeout=180s
$K rollout status deployment/grafana --timeout=180s

step "Checks"
unbound="$($K get pvc --no-headers 2>/dev/null | grep -vc ' Bound ' || true)"
bound="$($K get pvc --no-headers 2>/dev/null | grep -c ' Bound ' || true)"
echo "PVCs Bound: ${bound} (expected 11), not Bound: ${unbound}"
$K get pods --no-headers | grep -v -E 'Running|Completed' || echo "all pods Running or Completed"
# An NLB's DNS name takes a minute or two to resolve and to pass its first health checks.
echo "waiting for the gateway NLB to answer..."
deadline=$((SECONDS + 300)); code=000
while [ "$SECONDS" -lt "$deadline" ]; do
  code="$(curl -s -o /dev/null -m 5 -w '%{http_code}' "http://${GATEWAY_HOST}:8080/" || true)"
  [ "$code" != "000" ] && break
  sleep 5
done
echo "gateway answered HTTP ${code}"

step "Ready"
cat <<MSG
  Gateway    http://${GATEWAY_HOST}:8080     (HTTP and gRPC)
  Dashboard  http://${WEB_HOST}
  Grafana    kubectl --context ${CONTEXT} -n ${NS} port-forward svc/grafana 3300:3000   then http://localhost:3300 (admin / tracewell)
  Pods/HPA   kubectl --context ${CONTEXT} -n ${NS} get pods,hpa

  Load test        BASE_URL=http://${GATEWAY_HOST}:8080 k6 run loadtest/k6.js
  Chaos demo       kubectl config use-context ${CONTEXT} && BASE_URL=http://${GATEWAY_HOST}:8080 bash deploy/scripts/chaos-demo.sh
  Prove ClickHouse bash deploy/scripts/cluster-proof.sh

  This is billing you. When you're done:  bash deploy/eks/down.sh
MSG
