#!/usr/bin/env bash
# start-cmp-5b.sh <commit file> <log name>
S=/legion/scratch/tmp/bc; H=$(cat $S/$1); R=$(gzip -9c $S/proof/cmp-5b.sh | base64 -w0)
for try in 1 2 3 4 5 6; do
/legion/scratch/tmp/rt-turn/rt-turn.sh --ref $H --title "INFRA-7364 background-callers: row 5b at main and at ${H:0:8}" --out $S/jobs/$2.log \
	--class build-nosandbox --request-limits --cpus 9 --mem 24Gi --postgres-cpus 4 --postgres-mem 12Gi --postgres-data-disk 40Gi --deadline 7200 --artifacts /work/out \
	--postgres-setting fsync=on --postgres-setting synchronous_commit=on --postgres-setting full_page_writes=on \
	--sh "export NB=7f5576f9657a2b35a6a420c068a090e3e68966fb HB=$H; echo $R | base64 -d | gzip -d > /tmp/cmp.sh; bash /tmp/cmp.sh" > $S/jobs/$2.err 2>&1
code=$?; echo "try $try exit $code"; grep -q 'NOT THE MACHINE' $S/jobs/$2.log || exit $code
done
