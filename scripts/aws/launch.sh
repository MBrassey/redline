#!/bin/bash
# Launches one self-destructing Spot GPU instance on stock Ubuntu and prints
# "<instance-id> <public-ip> <region>". Creates the key pair and security group
# on first use; teardown.sh removes them.
#   launch.sh g6.xlarge [region] [24.04|22.04]
set -euo pipefail
. "$(dirname "$0")/env.sh"
TYPE=$1 REGION=${2:-us-east-2} UBUNTU=${3:-24.04}
[ "$(running)" -lt "$MAX_RUNNING" ] || { echo "already $MAX_RUNNING instances running" >&2; exit 1; }

if [ ! -f "$KEY" ]; then
  ssh-keygen -q -t ed25519 -N '' -f "$KEY"
fi
aws ec2 describe-key-pairs --region "$REGION" --key-names "$TAG" >/dev/null 2>&1 ||
  aws ec2 import-key-pair --region "$REGION" --key-name "$TAG" \
    --public-key-material "fileb://$KEY.pub" \
    --tag-specifications "ResourceType=key-pair,Tags=[{Key=Project,Value=$TAG}]" >/dev/null

VPC=$(aws ec2 describe-vpcs --region "$REGION" --filters Name=isDefault,Values=true --query 'Vpcs[0].VpcId' --output text)
SG=$(aws ec2 describe-security-groups --region "$REGION" \
  --filters "Name=group-name,Values=$TAG" "Name=vpc-id,Values=$VPC" --query 'SecurityGroups[0].GroupId' --output text)
if [ "$SG" = None ]; then
  SG=$(aws ec2 create-security-group --region "$REGION" --group-name "$TAG" --vpc-id "$VPC" \
    --description "Redline GPU test SSH" \
    --tag-specifications "ResourceType=security-group,Tags=[{Key=Project,Value=$TAG}]" \
    --query GroupId --output text)
  IP=$(curl -fsS https://checkip.amazonaws.com)
  aws ec2 authorize-security-group-ingress --region "$REGION" --group-id "$SG" \
    --protocol tcp --port 22 --cidr "$IP/32" >/dev/null
fi

case $UBUNTU in
  24.04) NAME=ubuntu/images/hvm-ssd-gp3/ubuntu-noble-24.04-amd64-server-* ;;
  22.04) NAME=ubuntu/images/hvm-ssd/ubuntu-jammy-22.04-amd64-server-* ;;
  *) echo "unknown Ubuntu $UBUNTU" >&2; exit 2 ;;
esac
AMI=$(aws ec2 describe-images --region "$REGION" --owners 099720109477 \
  --filters "Name=name,Values=$NAME" Name=state,Values=available \
  --query 'sort_by(Images,&CreationDate)[-1].ImageId' --output text)

# A reboot cancels a pending shutdown, so each boot re-arms the same deadline.
DATA=$(mktemp)
cat >"$DATA" <<'U'
#!/bin/bash
shutdown -h +90
date +%s >/var/lib/redline-born
cat >/var/lib/cloud/scripts/per-boot/00-redline-cap <<'P'
#!/bin/bash
left=$(( 90 - ($(date +%s) - $(cat /var/lib/redline-born)) / 60 ))
[ "$left" -lt 1 ] && left=1
shutdown -h +"$left"
P
chmod +x /var/lib/cloud/scripts/per-boot/00-redline-cap
U
trap 'rm -f "$DATA"' EXIT

ID=
for SUBNET in $(aws ec2 describe-subnets --region "$REGION" --filters Name=default-for-az,Values=true \
    --query 'Subnets[].SubnetId' --output text); do
  if ID=$(aws ec2 run-instances --region "$REGION" --image-id "$AMI" --instance-type "$TYPE" \
      --key-name "$TAG" --security-group-ids "$SG" --subnet-id "$SUBNET" \
      --instance-initiated-shutdown-behavior terminate \
      --instance-market-options 'MarketType=spot,SpotOptions={SpotInstanceType=one-time,InstanceInterruptionBehavior=terminate}' \
      --block-device-mappings 'DeviceName=/dev/sda1,Ebs={VolumeSize=120,VolumeType=gp3,Throughput=500,Iops=4000,DeleteOnTermination=true}' \
      --user-data "file://$DATA" \
      --tag-specifications "ResourceType=instance,Tags=[{Key=Project,Value=$TAG},{Key=Name,Value=$TAG-$TYPE}]" \
        "ResourceType=volume,Tags=[{Key=Project,Value=$TAG}]" \
        "ResourceType=spot-instances-request,Tags=[{Key=Project,Value=$TAG}]" \
      --query 'Instances[0].InstanceId' --output text 2>"$WORK/launch.err"); then
    break
  fi
  ID=
  echo "$TYPE in $SUBNET: $(tail -1 "$WORK/launch.err")" >&2
done
[ -n "$ID" ] || { echo "no $TYPE capacity in $REGION" >&2; exit 3; }

aws ec2 wait instance-running --region "$REGION" --instance-ids "$ID"
read -r HOST AZ < <(aws ec2 describe-instances --region "$REGION" --instance-ids "$ID" \
  --query 'Reservations[0].Instances[0].[PublicIpAddress,Placement.AvailabilityZone]' --output text)
PRICE=$(aws ec2 describe-spot-price-history --region "$REGION" --instance-types "$TYPE" \
  --availability-zone "$AZ" --product-descriptions Linux/UNIX --start-time "$(date -u +%FT%TZ)" \
  --query 'SpotPriceHistory[0].SpotPrice' --output text)
printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$ID" "$TYPE" "$REGION" "$AZ" "$PRICE" "$(date +%s)" >>"$LEDGER"
echo "$ID $HOST $REGION"
