#!/usr/bin/env bash
S=/legion/scratch/tmp/bc; H=$(cat $S/C4); N=$(cut -d' ' -f1 $S/NH); BG=d1e97d1b34fcfcf6fb0c106da82adc873434a519
D=$(gzip -9c $S/proof/diag2.py | base64 -w0); R=$(gzip -9c $S/proof/cmp-2c.sh | base64 -w0)
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $H --title "INFRA-7364 background-callers: timed rows row 2c at base and head" --out $S/jobs/$1.log \
	--class build-nosandbox --request-limits --cpus 9 --mem 24Gi --postgres-cpus 4 --postgres-mem 12Gi --postgres-data-disk 40Gi --deadline 4500 \
	--postgres-setting fsync=on --postgres-setting synchronous_commit=on --postgres-setting full_page_writes=on \
	--sh "export DIAG=$D BG=$BG NB=$N HB=$H ROWS='$2'; echo $R | base64 -d | gzip -d > /tmp/cmp.sh; bash /tmp/cmp.sh" > $S/jobs/$1.err 2>&1
