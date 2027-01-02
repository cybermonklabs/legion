#!/usr/bin/env bash
# start-links5b.sh <change commit file> <main commit file> <log name>
S=/legion/scratch/tmp/bc; H=$(cat $S/$1); N=$(cat $S/$2); R=$(gzip -9c $S/proof/cmp-links5b-any.sh | base64 -w0); D=$(gzip -9c $S/proof/links5b.py | base64 -w0)
for try in 1 2 3 4 5 6; do
/legion/scratch/tmp/rt-turn/rt-turn.sh --ref $H --title "INFRA-7364 background-callers: row 5b's links at main and at ${H:0:8}" --out $S/jobs/$3.log \
	--class build-nosandbox --request-limits --cpus 9 --mem 24Gi --postgres-cpus 4 --postgres-mem 12Gi --postgres-data-disk 100Gi --deadline 14400 \
	--postgres-setting fsync=on --postgres-setting synchronous_commit=on --postgres-setting full_page_writes=on \
	--sh "export NB=$N HB=$H DIAG=$D; echo $R | base64 -d | gzip -d > /tmp/cmp.sh; bash /tmp/cmp.sh" > $S/jobs/$3.err 2>&1
code=$?; echo "try $try exit $code"; grep -q 'NOT THE MACHINE' $S/jobs/$3.log || exit $code
done
