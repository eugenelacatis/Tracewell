#!/usr/bin/env bash
# Tears the EKS cluster down and PROVES nothing that bills you is left in the AWS account.
# Run it right after the demo (Mon Dec 7 after class). Safe to re-run, and safe if the cluster is already gone.
#
#   bash deploy/eks/down.sh           ask, delete everything, then check the account
#   bash deploy/eks/down.sh -y        same, without asking
#   bash deploy/eks/down.sh --check   only check for leftovers (read-only, deletes nothing)
#
# The order matters:
#   1. Delete the LoadBalancer Services, so Kubernetes deletes the two NLBs (an NLB left behind bills hourly
#      and blocks the VPC from being deleted).
#   2. Delete Kafka, ClickHouse and the PVCs while the EBS CSI driver is still alive. A PVC's volume is only
#      deleted by that driver; delete the cluster first and the volumes are orphaned and keep billing.
#   3. eksctl delete cluster (nodes, control plane, VPC, IAM roles).
#   4. Ask AWS directly whether anything is left: nodes, NLBs, EBS volumes, CloudFormation stacks.
# Exit status 0 only if step 4 finds nothing.
set -euo pipefail

cd "$(dirname "$0")/../.."
CLUSTER_FILE=deploy/eks/cluster.yaml
CLUSTER="$(awk '/^  name:/ { print $2; exit }' "$CLUSTER_FILE")"
REGION="$(awk '/^  region:/ { print $2; exit }' "$CLUSTER_FILE")"
NS="${NS:-tracewell}"
CONTEXT="tracewell-eks"
K="kubectl --context ${CONTEXT} -n ${NS}"
H="helm --kube-context ${CONTEXT} -n ${NS}"

MODE=delete; ASSUME_YES=0
for a in "$@"; do
  case "$a" in
    -y|--yes) ASSUME_YES=1 ;;
    --check) MODE=check ;;
    *) echo "usage: down.sh [-y] [--check]" >&2; exit 2 ;;
  esac
done

step() { printf '\n==> %s\n' "$*"; }
need() { command -v "$1" >/dev/null 2>&1 || { echo "missing tool: $1" >&2; exit 1; }; }
for t in aws; do need "$t"; done
[ "$MODE" = check ] || for t in eksctl kubectl helm; do need "$t"; done
[ -n "$CLUSTER" ] && [ -n "$REGION" ] || { echo "couldn't read name/region from $CLUSTER_FILE" >&2; exit 1; }
A="aws --region ${REGION}"

cluster_exists() { $A eks describe-cluster --name "$CLUSTER" >/dev/null 2>&1; }

# ---- the check: ask AWS, not Kubernetes --------------------------------------------------------------------

# Prints what is left, one line each, and returns non-zero if anything is. Read-only.
leftovers() {
  local found=0 out

  # 1. The cluster itself and its nodes.
  if cluster_exists; then echo "EKS cluster '${CLUSTER}' still exists"; found=1; fi
  out="$($A ec2 describe-instances \
          --filters "Name=tag:eks:cluster-name,Values=${CLUSTER}" \
                    "Name=instance-state-name,Values=pending,running,stopping,stopped,shutting-down" \
          --query 'Reservations[].Instances[].[InstanceId,State.Name]' --output text)"
  [ -z "$out" ] || { echo "EC2 nodes left (an instance shutting down is still counted):"; sed 's/^/    /' <<<"$out"; found=1; }

  # 2. Network Load Balancers made for this cluster (Kubernetes tags them kubernetes.io/cluster/<name>).
  local arns arn tagged=""
  arns="$($A elbv2 describe-load-balancers --query 'LoadBalancers[].LoadBalancerArn' --output text)"
  for arn in $arns; do
    if $A elbv2 describe-tags --resource-arns "$arn" \
         --query "TagDescriptions[].Tags[?Key=='kubernetes.io/cluster/${CLUSTER}'] | [0][0].Key" --output text 2>/dev/null \
         | grep -q "kubernetes.io/cluster/${CLUSTER}"; then
      tagged="$tagged $arn"
    fi
  done
  [ -z "$tagged" ] || { echo "load balancers left:"; for arn in $tagged; do echo "    $arn"; done; found=1; }

  # 3. EBS volumes: the PVC volumes (tagged by the gp3 StorageClass and by the CSI driver) and anything
  #    Kubernetes or eksctl tagged for this cluster. A volume that is 'deleting' is already on its way out.
  local f
  for f in "Name=tag:project,Values=tracewell" \
           "Name=tag:kubernetes.io/created-for/pvc/namespace,Values=${NS}" \
           "Name=tag-key,Values=kubernetes.io/cluster/${CLUSTER}"; do
    out="$($A ec2 describe-volumes --filters "$f" "Name=status,Values=creating,available,in-use,error" \
            --query 'Volumes[].[VolumeId,State,Size]' --output text)"
    [ -z "$out" ] || { echo "EBS volumes left (filter ${f#Name=}):"; sed 's/^/    /' <<<"$out"; found=1; }
  done

  # 4. CloudFormation stacks eksctl made. DELETE_FAILED here means something is still holding a resource.
  out="$($A cloudformation list-stacks \
          --query "StackSummaries[?starts_with(StackName,'eksctl-${CLUSTER}-') && StackStatus!='DELETE_COMPLETE'].[StackName,StackStatus]" \
          --output text)"
  [ -z "$out" ] || { echo "CloudFormation stacks left:"; sed 's/^/    /' <<<"$out"; found=1; }

  return "$found"
}

report() {
  step "Leftover check (asking AWS: nodes, NLBs, EBS volumes, stacks)"
  if leftovers; then
    echo "PASS: no EKS cluster, nodes, load balancers, EBS volumes or eksctl stacks left for '${CLUSTER}' in ${REGION}."
    return 0
  fi
  echo
  echo "FAIL: the things above are still in the account and may still be billing."
  echo "  Re-run this script (it finishes interrupted deletes), or look at them in the console / with the aws CLI:"
  echo "    aws --region ${REGION} ec2 describe-volumes --filters Name=tag:project,Values=tracewell"
  echo "    aws --region ${REGION} elbv2 describe-load-balancers"
  echo "    aws --region ${REGION} cloudformation describe-stacks --query 'Stacks[?starts_with(StackName,\`eksctl-${CLUSTER}\`)].[StackName,StackStatus]'"
  return 1
}

if [ "$MODE" = check ]; then
  report
  exit $?
fi

# ---- the teardown ------------------------------------------------------------------------------------------

echo "AWS identity: $(aws sts get-caller-identity --query Arn --output text | sed 's/[0-9]\{12\}/<account>/')"
echo "This deletes EKS cluster '${CLUSTER}' in ${REGION} with ALL its data (Kafka, ClickHouse, Postgres)."
if [ "$ASSUME_YES" != 1 ]; then
  read -r -p "Type the cluster name (${CLUSTER}) to continue: " answer
  [ "$answer" = "$CLUSTER" ] || { echo "not confirmed, nothing deleted"; exit 1; }
fi

if cluster_exists; then
  aws eks update-kubeconfig --name "$CLUSTER" --region "$REGION" --alias "$CONTEXT" >/dev/null

  # Best effort from here to eksctl: if one of these hiccups, the leftover check at the end still decides.
  step "1/3 Load balancers (deleting the Services makes Kubernetes delete the NLBs)"
  $K delete svc gateway-lb web-lb --ignore-not-found --wait --timeout=300s || echo "WARNING: couldn't delete the LoadBalancer Services"
  $H uninstall tracewell --wait --timeout 5m 2>/dev/null || echo "(no tracewell release to uninstall)"

  step "2/3 Kafka, ClickHouse, monitoring and their volumes (the EBS driver must still be running)"
  $K delete -f deploy/k8s/hpa.yaml -f deploy/k8s/monitoring/ --ignore-not-found --wait --timeout=300s || true
  $K delete -f deploy/k8s/kafka/topics.yaml --ignore-not-found --wait --timeout=300s || true
  $K delete -f deploy/k8s/clickhouse/ --ignore-not-found --wait --timeout=600s || echo "WARNING: ClickHouse resources didn't delete cleanly"
  $K delete -f deploy/k8s/kafka/ --ignore-not-found --wait --timeout=600s || echo "WARNING: Kafka resources didn't delete cleanly"
  $K delete pvc --all --wait --timeout=300s || echo "WARNING: some PVCs didn't delete"
  # The PVs follow their PVCs (reclaimPolicy Delete): wait for the driver to remove the volumes.
  echo "waiting for the EBS volumes to be deleted..."
  deadline=$((SECONDS + 300))
  while [ -n "$(kubectl --context "$CONTEXT" get pv -o name 2>/dev/null)" ] && [ "$SECONDS" -lt "$deadline" ]; do sleep 5; done
  [ -z "$(kubectl --context "$CONTEXT" get pv -o name 2>/dev/null)" ] || echo "WARNING: PersistentVolumes still exist; the check below will say if volumes are left"

  step "3/3 eksctl delete cluster (about 10 minutes)"
  # Strimzi's PodDisruptionBudgets can block draining, so skip eviction: the nodes are being deleted anyway.
  eksctl delete cluster --name "$CLUSTER" --region "$REGION" --disable-nodegroup-eviction --wait
else
  echo "EKS cluster '${CLUSTER}' not found in ${REGION}: skipping to the check."
fi

report
