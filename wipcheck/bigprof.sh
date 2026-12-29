#!/usr/bin/env bash
# bigprof.sh ROUNDS BASELINE: bigwatch.sh with a processor profile of every broker process, three seconds a file
set -euo pipefail; mkdir -p /work/follower-evidence/prof
python3 - <<'P'
p='scripts/e2e/login-dispatch-follower.sh'; s=open(p).read()
a='''git -C "$root" archive "$baseline" | tar -x -C "$work/baseline"\n'''; assert s.count(a)==1
s=s.replace(a,a+'''cp "$root/wipcheck/zz_prof.go.txt" "$root/packages/envoy/cmd/cipherd/zz_prof.go"; cp "$root/wipcheck/zz_prof.go.txt" "$work/baseline/packages/envoy/cmd/cipherd/zz_prof.go"\n''')
open(p,'w').write(s)
P
exec bash wipcheck/bigwatch.sh "$1" "$2"
