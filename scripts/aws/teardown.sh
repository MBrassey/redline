#!/bin/bash
# Terminates every tagged instance, deletes the key pair and security group, then
# proves nothing is left and prints the estimated spend from the ledger.
set -uo pipefail
. "$(dirname "$0")/env.sh"
for r in $REGIONS; do
  ids=$(aws ec2 describe-instances --region "$r" \
    --filters "Name=tag:Project,Values=$TAG" Name=instance-state-name,Values=pending,running,stopping,stopped \
    --query 'Reservations[].Instances[].InstanceId' --output text)
  if [ -n "$ids" ]; then
    aws ec2 terminate-instances --region "$r" --instance-ids $ids >/dev/null
    aws ec2 wait instance-terminated --region "$r" --instance-ids $ids
  fi
  aws ec2 describe-key-pairs --region "$r" --filters "Name=tag:Project,Values=$TAG" \
    --query 'KeyPairs[].KeyName' --output text | xargs -r -n1 aws ec2 delete-key-pair --region "$r" --key-name
  aws ec2 describe-security-groups --region "$r" --filters "Name=tag:Project,Values=$TAG" \
    --query 'SecurityGroups[].GroupId' --output text | xargs -r -n1 aws ec2 delete-security-group --region "$r" --group-id
  echo "$r volumes left: $(aws ec2 describe-volumes --region "$r" --filters "Name=tag:Project,Values=$TAG" --query 'length(Volumes)')"
  aws ec2 describe-instances --region "$r" \
    --filters "Name=tag:Project,Values=$TAG" Name=instance-state-name,Values=pending,running \
    --query 'Reservations[].Instances[].InstanceId' --output text
done
if [ -f "$LEDGER" ]; then
  while IFS=$'\t' read -r id type region az price start; do
    end=$(aws ec2 describe-instances --region "$region" --instance-ids "$id" \
      --query 'Reservations[0].Instances[0].StateTransitionReason' --output text | grep -oE '[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9:]+' | head -1)
    # AWS forgets terminated instances within hours; counting to now errs high.
    stop=$(date +%s)
    [ -n "$end" ] && stop=$(date -u -d "$end" +%s)
    awk -v i="$id" -v t="$type" -v p="$price" -v s="$start" -v e="$stop" \
      'BEGIN { h=(e-s)/3600; printf "%s %s %.2f h at $%.3f = $%.2f\n", i, t, h, p, h*p }'
  done <"$LEDGER" | tee "$WORK/spend.txt"
  awk '{ gsub(/\$/, "", $NF); t += $NF } END { printf "instance total $%.2f\n", t }' "$WORK/spend.txt"
fi
