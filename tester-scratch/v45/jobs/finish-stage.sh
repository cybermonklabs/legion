#!/usr/bin/env bash
# finish-stage.sh <full head sha>: puts the plans, the runner and the controls that stage-order.sh wrote into the bucket with curl, as the pod's own identity, and marks the head ready.
set -euo pipefail
N=$(cat /legion/scratch/tmp/infra9586-tester-current); H=$1 S=${1:0:8}; J=$N/jobs; B=infra/INFRA-9586/tester-$S
[ -f $J/$S/READY ] && { echo "already ready"; exit 0; }
[ "$(tar tzf $J/mut41.tar.gz | grep -c '/files.json$')" = "$(ls $N/mut-$S | wc -l)" ] || { echo "the archive does not hold every control"; exit 1; }
A=$(curl -sSf -m 10 -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -r .access_token)
put() { local g; g=$(curl -sSf -m 60 -X POST -H @<(printf 'Authorization: Bearer %s' "$A") -H 'Content-Type: application/octet-stream' --data-binary @"$1" "https://storage.googleapis.com/upload/storage/v1/b/theorem-build-io/o?uploadType=media&name=$(jq -rn --arg n "in/$2" '$n|@uri')" | jq -r .generation); [[ $g =~ ^[0-9]+$ ]] || return 1; echo "$2#$g@$(sha256sum "$1" | cut -d' ' -f1)"; }
R=$(put $J/order41.py $B/order41.py); M=$(put $J/mut41.tar.gz $B/mut41.tar.gz)
for n in pos ctl-cmd ctl-rest; do L=$(put $J/$S/plan-$n.json $B/plan-$n.json); printf '%s %s %s\n' "$R" "$L" "$M" > $J/$S/inputs-$n; done
touch $J/$S/READY; echo STAGED
