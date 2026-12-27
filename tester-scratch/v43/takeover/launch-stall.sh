#!/usr/bin/env bash
# launch-stall.sh <ref> <second ref> <name>: uploads stall-remote.sh and runs it at the two commits; tries again where the launch got no cluster credentials.
set -euo pipefail
N=$(cat /legion/scratch/tmp/infra9586-tester-current); AT=$(curl -sSf -m 10 -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -r .access_token); o=infra/INFRA-9586/tester-takeover/stall-remote.sh
g=$(curl -sSf -m 60 -X POST -H @<(printf 'Authorization: Bearer %s' "$AT") -H 'Content-Type: application/octet-stream' --data-binary @$N/takeover/stall-remote.sh "https://storage.googleapis.com/upload/storage/v1/b/theorem-build-io/o?uploadType=media&name=$(jq -rn --arg n "in/$o" '$n|@uri')" | jq -r .generation); [[ $g =~ ^[0-9]+$ ]]
I="$o#$g@$(sha256sum $N/takeover/stall-remote.sh | cut -d' ' -f1)"; L=$N/logs/$3.log; O=$N/logs/launch-$3.out
for t in 1 2 3; do rm -f $L; "$LEGION_REMOTE_TEST" --ref $1 --second-ref $2 --input "stall-remote.sh=$I" --class build-nosandbox-spot --cpus 8 --mem 24Gi --work-disk 64Gi --artifacts /work/tester-proof --out $L --tail 90 --sh 'bash "$RT_INPUTS/stall-remote.sh"' > $O 2>&1 && break; grep -q 'cannot get credentials' $O $L 2>/dev/null || break; done
tail -2 $O | cut -c1-250; sed -n '/^cpus/,$p' $L | cut -c1-200
