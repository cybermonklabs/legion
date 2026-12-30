#!/usr/bin/env bash
# bigwatch.sh ROUNDS BASELINE: the wave at 21,700 with the database watched, and each round's own times
set -uo pipefail; mkdir -p packages/envoy/cmd/zzpgwatch /work/follower-evidence; cp wipcheck/pgwatch.go.txt packages/envoy/cmd/zzpgwatch/main.go
go -C packages/envoy build -o $TMPDIR/pgwatch ./cmd/zzpgwatch || exit 1; rm -r packages/envoy/cmd/zzpgwatch
python3 - <<'P'
p='scripts/e2e/lib/login-dispatch-measure.go.txt'; s=open(p).read()
a='	wave := s.wave(t, s.source != nil)\n'; assert s.count(a)==1; s=s.replace(a,'	waveBegan := time.Now()\n'+a)
a='		"kind": "round", "side": s.name,'; assert s.count(a)==1; s=s.replace(a,'		"began": waveBegan.UTC().Format("15:04:05.000"), "kind": "round", "side": s.name,')
open(p,'w').write(s)
P
$TMPDIR/pgwatch > /work/follower-evidence/pgwatch.jsonl 2> /work/follower-evidence/pgwatch.err & w=$!
bash wipcheck/bigwave.sh wave "${3:-21700}" "$1" "$2"; rc=$?; kill $w; exit $rc
