#!/usr/bin/env bash
S=/legion/scratch/tmp/bc; H=$(cat $S/C5); N=05b692c38a769b689c89ef3f4034cd2ef1eebedf; BG=d1e97d1b34fcfcf6fb0c106da82adc873434a519
D=$(gzip -9c $S/proof/diag2.py | base64 -w0); R=$(gzip -9c $S/proof/cmp-rows.sh | base64 -w0)
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $H --title "INFRA-7364 background-callers: timed rows rows beside writers before and after the repair" --out $S/jobs/$1.log \
	--class build-nosandbox --request-limits --cpus 9 --mem 24Gi --postgres-cpus 4 --postgres-mem 12Gi --postgres-data-disk 40Gi --deadline 7200 \
	--postgres-setting fsync=on --postgres-setting synchronous_commit=on --postgres-setting full_page_writes=on \
	--sh "export DIAG=$D BG=$BG NB=$N HB=$H ROWS='$2'; echo $R | base64 -d | gzip -d > /tmp/cmp.sh; bash /tmp/cmp.sh" > $S/jobs/$1.err 2>&1
