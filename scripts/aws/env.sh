# Shared settings for the GPU test scripts. Sourced, never run.
WORK=${REDLINE_AWS_WORK:-${TMPDIR:-/tmp}/redline-aws}
TAG=redline-test
KEY=$WORK/$TAG.pem
LEDGER=$WORK/ledger.tsv
REGIONS=${REGIONS:-"us-east-2 us-east-1 us-west-2"}
MAX_RUNNING=2
mkdir -p "$WORK"
SSH="ssh -i $KEY -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=$WORK/known_hosts -o ConnectTimeout=10 -o ServerAliveInterval=30"
SCP="scp -i $KEY -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=$WORK/known_hosts -C"

running() {
  for r in $REGIONS; do
    aws ec2 describe-instances --region "$r" \
      --filters "Name=tag:Project,Values=$TAG" Name=instance-state-name,Values=pending,running \
      --query 'Reservations[].Instances[].InstanceId' --output text
  done | wc -w
}
