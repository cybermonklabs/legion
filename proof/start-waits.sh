#!/usr/bin/env bash
S=/legion/scratch/tmp/bc; NEW=05b692c38a769b689c89ef3f4034cd2ef1eebedf; OLD=2d4588877898a27e7441fdb0548b48db6a755ad3
R=$(gzip -9c $S/proof/waits.sh | base64 -w0)
exec /legion/scratch/tmp/rt-turn/rt-turn.sh --ref $NEW --title "INFRA-7364 background-callers: how long a step waits beside a writer" --out $S/jobs/$1.log \
	--request-limits --cpus 14 --mem 24Gi --postgres-cpus 4 --postgres-mem 8Gi --deadline 5400 \
	--sh "export OLD=$OLD NEW=$NEW; echo $R | base64 -d | gzip -d > /tmp/waits.sh; bash /tmp/waits.sh" > $S/jobs/$1.err 2>&1
