#!/usr/bin/env bash
# golabels.sh <head> <base> <suffix>: c-import with its controls, and both rows on nats-server 2.10.29.
G=$(cd "$(dirname "$0")" && pwd); T=/legion/scratch/tmp/infra9586-tester-next-XAoNBp/trial; D=$(gzip -c $G/labels/labels.sh | base64 -w0); t=$(git -C $T rev-parse "$1^{tree}")
cd /legion/workspaces/cybermonklabs/legion/infra-9586; "$LEGION_REMOTE_TEST" --ref $1 --class build-nosandbox-spot --cpus 8 --mem 20Gi --work-disk 64Gi --artifacts /work/tester-proof --title "INFRA-9586 labels$3" --out $G/logs/labels$3.log --tail 60 --sh "mkdir -p /work/tmp; printf %s $D | base64 -d | gunzip > /work/tmp/labels.sh; bash /work/tmp/labels.sh $1 $t $2" > $G/logs/labels$3.launch 2>&1; echo "labels$3 exit $?"
