#!/usr/bin/env bash
# start-model58.sh <commit file> <log name>: the queue in e58 and its model on a commit, 160,000 plays.
S=/legion/scratch/tmp/bc; A=$(cat $S/$1); z() { gzip -9c "$1" | base64 -w0; }; D=packages/envoy/internal/dispatch/store
K=$(z $S/proof/kinds58.py) ST=$(z $S/proof/state56.py) Q=$(z $S/e58/$D/turn_queue.go) M=$(z $S/e58/$D/turn_order_test.go) O=$(z $S/e52/$D/turn_order_test.go) R=$(z $S/proof/model58.sh)
printf 'set -u\nexport KINDS=%s STATE=%s QUEUE=%s MODEL=%s OLDMODEL=%s\necho %s | base64 -d | gzip -d > /tmp/q.sh; bash /tmp/q.sh\n' $K $ST $Q $M $O $R > $S/proof/model58.all
wc -c $S/proof/model58.all
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $A --title "INFRA-7364 background-callers: the queue wakes at each claim, 160,000 plays at ${A:0:8}" --out $S/jobs/$2.log \
	--request-limits --cpus 10 --mem 24Gi --work-disk 60Gi --deadline 7000 \
	--sh "$(cat $S/proof/model58.all)" > $S/jobs/$2.err 2>&1
