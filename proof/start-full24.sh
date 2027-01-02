#!/usr/bin/env bash
# start-full24.sh <commit file> <log name>
S=/legion/scratch/tmp/bc; H=$(cat $S/$1); R=$(gzip -9c $S/proof/full24.sh | base64 -w0)
for try in 1 2 3 4 5 6; do
/legion/scratch/tmp/rt-turn/rt-turn.sh --ref $H --title "INFRA-7364 background-callers: full timed run at ${H:0:8}" --out $S/jobs/$2.log \
	--class build-nosandbox --request-limits --cpus 9 --mem 24Gi --postgres-cpus 4 --postgres-mem 12Gi --postgres-data-disk 100Gi --deadline 21600 --artifacts /work/out \
	--postgres-setting fsync=on --postgres-setting synchronous_commit=on --postgres-setting full_page_writes=on \
	--sh "echo $R | base64 -d | gzip -d > /tmp/full.sh; bash /tmp/full.sh" > $S/jobs/$2.err 2>&1
code=$?; echo "try $try exit $code"; grep -q 'NOT THE MACHINE' $S/jobs/$2.log || exit $code
done
