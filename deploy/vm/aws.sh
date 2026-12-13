#!/usr/bin/env bash
# The EC2 machine for the demo. THIS COSTS MONEY while it exists: a t3.large is about $2 a day running
# (us-west-2, on demand). Stopped, you pay only for its disk and IP address (a few dollars a month).
#   deploy/vm/aws.sh create | status | stop | start | destroy
# Needs the aws CLI logged in, and an SSH public key (SSH_PUBKEY, default ~/.ssh/id_ed25519.pub).
set -euo pipefail

REGION="${AWS_REGION:-us-west-2}"
NAME="${VM_NAME:-tracewell-demo}"
TYPE="${INSTANCE_TYPE:-t3.large}"
DISK_GB="${DISK_GB:-50}"
SSH_PUBKEY="${SSH_PUBKEY:-$HOME/.ssh/id_ed25519.pub}"
aws_() { aws --region "$REGION" --output text "$@"; }

instance_id() {
  aws_ ec2 describe-instances --filters "Name=tag:Name,Values=$NAME" \
    "Name=instance-state-name,Values=pending,running,stopping,stopped" \
    --query 'Reservations[].Instances[0].InstanceId' | head -1
}
address() { aws_ ec2 describe-addresses --filters "Name=tag:Name,Values=$NAME" --query "Addresses[0].$1"; }
sg_id() {
  aws_ ec2 describe-security-groups --filters "Name=group-name,Values=$NAME" --query 'SecurityGroups[0].GroupId'
}

create() {
  [ -f "$SSH_PUBKEY" ] || { echo "no SSH public key at $SSH_PUBKEY (make one: ssh-keygen -t ed25519)" >&2; exit 1; }
  local id sg ami my_ip alloc
  id="$(instance_id)"
  if [ -n "$id" ] && [ "$id" != None ]; then echo "already exists: $id"; status; return; fi

  aws_ ec2 describe-key-pairs --key-names "$NAME" >/dev/null 2>&1 \
    || aws_ ec2 import-key-pair --key-name "$NAME" --public-key-material "fileb://$SSH_PUBKEY" >/dev/null

  sg="$(sg_id)"
  if [ "$sg" = None ] || [ -z "$sg" ]; then
    sg="$(aws_ ec2 create-security-group --group-name "$NAME" --description "Tracewell demo" --query GroupId)"
  fi
  my_ip="$(curl -fsS https://checkip.amazonaws.com)"
  # SSH only from this machine; the web ports from anywhere. Re-running ignores rules that already exist.
  aws_ ec2 authorize-security-group-ingress --group-id "$sg" --protocol tcp --port 22 --cidr "$my_ip/32" >/dev/null 2>&1 || true
  for port in 80 443; do
    aws_ ec2 authorize-security-group-ingress --group-id "$sg" --protocol tcp --port "$port" --cidr 0.0.0.0/0 >/dev/null 2>&1 || true
  done

  ami="$(aws_ ssm get-parameter --name /aws/service/canonical/ubuntu/server/24.04/stable/current/amd64/hvm/ebs-gp3/ami-id --query Parameter.Value)"
  id="$(aws_ ec2 run-instances --image-id "$ami" --instance-type "$TYPE" --key-name "$NAME" --security-group-ids "$sg" \
    --block-device-mappings "DeviceName=/dev/sda1,Ebs={VolumeSize=$DISK_GB,VolumeType=gp3}" \
    --tag-specifications "ResourceType=instance,Tags=[{Key=Name,Value=$NAME}]" "ResourceType=volume,Tags=[{Key=Name,Value=$NAME}]" \
    --query 'Instances[0].InstanceId')"
  echo "launched $id; waiting for it to run"
  aws_ ec2 wait instance-running --instance-ids "$id"

  # A fixed address, so the sslip.io names survive a stop and start.
  alloc="$(address AllocationId)"
  if [ "$alloc" = None ] || [ -z "$alloc" ]; then
    alloc="$(aws_ ec2 allocate-address --domain vpc --tag-specifications "ResourceType=elastic-ip,Tags=[{Key=Name,Value=$NAME}]" --query AllocationId)"
  fi
  aws_ ec2 associate-address --instance-id "$id" --allocation-id "$alloc" >/dev/null
  status
  echo "wait about a minute for SSH, then: deploy/vm/up.sh ubuntu@$(address PublicIp)"
}

status() {
  local id; id="$(instance_id)"
  if [ -z "$id" ] || [ "$id" = None ]; then echo "no instance named $NAME in $REGION"; else
    echo "instance $id  state: $(aws_ ec2 describe-instances --instance-ids "$id" --query 'Reservations[0].Instances[0].State.Name')"
  fi
  echo "address: $(address PublicIp)"
}

destroy() {
  local id alloc sg
  id="$(instance_id)"
  if [ -n "$id" ] && [ "$id" != None ]; then
    echo "terminating $id (its disk goes with it)"
    aws_ ec2 terminate-instances --instance-ids "$id" >/dev/null
    aws_ ec2 wait instance-terminated --instance-ids "$id"
  fi
  alloc="$(address AllocationId)"
  if [ -n "$alloc" ] && [ "$alloc" != None ]; then aws_ ec2 release-address --allocation-id "$alloc"; fi
  sg="$(sg_id)"
  if [ -n "$sg" ] && [ "$sg" != None ]; then aws_ ec2 delete-security-group --group-id "$sg" >/dev/null; fi
  aws_ ec2 delete-key-pair --key-name "$NAME" >/dev/null 2>&1 || true
  echo "left over (should all be empty):"
  aws_ ec2 describe-instances --filters "Name=tag:Name,Values=$NAME" "Name=instance-state-name,Values=pending,running,stopping,stopped" --query 'Reservations[].Instances[].InstanceId'
  aws_ ec2 describe-addresses --filters "Name=tag:Name,Values=$NAME" --query 'Addresses[].PublicIp'
  aws_ ec2 describe-volumes --filters "Name=tag:Name,Values=$NAME" --query 'Volumes[].VolumeId'
}

case "${1:-}" in
  create) create ;;
  status) status ;;
  stop)   aws_ ec2 stop-instances --instance-ids "$(instance_id)" >/dev/null && echo stopping ;;
  start)  aws_ ec2 start-instances --instance-ids "$(instance_id)" >/dev/null && echo starting ;;
  destroy) destroy ;;
  *) echo "usage: deploy/vm/aws.sh create|status|stop|start|destroy" >&2; exit 1 ;;
esac
