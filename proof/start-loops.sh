#!/usr/bin/env bash
S=/legion/scratch/tmp/bc; NEW=05b692c38a769b689c89ef3f4034cd2ef1eebedf; OLD=38ac1196819ce6437a752987cabeb98f31c606dc
R=$(gzip -9c $S/proof/loops.sh | base64 -w0)
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $NEW --title "INFRA-7364 background-callers: what a pass repeats beside a writer" --out $S/jobs/$1.log \
	--request-limits --cpus 14 --mem 24Gi --postgres-cpus 4 --postgres-mem 8Gi --deadline 5400 \
	--sh "export NB=$OLD HB=$NEW; echo $R | base64 -d | gzip -d > /tmp/loops.sh; bash /tmp/loops.sh" > $S/jobs/$1.err 2>&1
