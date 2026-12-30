#!/usr/bin/env bash
# bigqueue.sh ROUNDS BASELINE [SESSIONS]: the three sides of bigthree.sh with no profile; every broker writes ten times a second how many
# requests wait, how long a decision stays in its place, how long it waits for a connection, and the box's processor use
set -euo pipefail
sed -n "/^python3 - <<'P'$/,/^P$/p" wipcheck/bigthree.sh > $TMPDIR/three-edit.sh; bash $TMPDIR/three-edit.sh
sed -i 's/\bnewFollowerSource\b/newWaveSource/g; s/\bfollowerSource\b/waveSource/g' scripts/e2e/lib/login-dispatch-*.go.txt
python3 - <<'P'
p='scripts/e2e/login-dispatch-follower.sh'; s=open(p).read()
a='''git -C "$root" archive "$baseline" | tar -x -C "$work/baseline"\n'''; assert s.count(a)==1
s=s.replace(a,a+'''for t in "$root" "$work/baseline"; do bash "$root/wipcheck/zz-queue-in.sh" "$t/packages/envoy" "$root/wipcheck/zz_queue.go.txt"; done\n''')
open(p,'w').write(s)
P
exec bash wipcheck/bigwatch.sh "$1" "$2" "${3:-21700}"
