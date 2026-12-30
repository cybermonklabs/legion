#!/usr/bin/env bash
# bigqpools.sh ROUNDS BASELINE: bigqueue.sh with a fourth side, the follower with 32 connections for the paths
set -euo pipefail
sed -n "/^python3 - <<'P'$/,/^P$/p" wipcheck/bigthree.sh > $TMPDIR/three-edit.sh; bash $TMPDIR/three-edit.sh
sed -i 's/\bnewFollowerSource\b/newWaveSource/g; s/\bfollowerSource\b/waveSource/g' scripts/e2e/lib/login-dispatch-*.go.txt
python3 - <<'P'
p='scripts/e2e/lib/login-dispatch-driver.go.txt'; s=open(p).read()
def sub(a,b):
    global s; assert s.count(a)==1,(s.count(a),a); s=s.replace(a,b)
sub('[]string{"baseline", "candidate", "lists"}','[]string{"baseline", "candidate", "lists", "pool32"}')
sub('	s.envs = [][]string{near, far}\n','''	if name == "pool32" {
		near, far = append(near, "BROKER_NATS_PATH_POOL_SIZE=32"), append(far, "BROKER_NATS_PATH_POOL_SIZE=32")
	}
	s.envs = [][]string{near, far}
''')
open(p,'w').write(s)
p='scripts/e2e/login-dispatch-follower.sh'; s=open(p).read()
sub('''git -C "$root" archive "$baseline" | tar -x -C "$work/baseline"\n''','''git -C "$root" archive "$baseline" | tar -x -C "$work/baseline"
for t in "$root" "$work/baseline"; do bash "$root/wipcheck/zz-queue-in.sh" "$t/packages/envoy" "$root/wipcheck/zz_queue.go.txt"; done
''')
open(p,'w').write(s)
P
exec bash wipcheck/bigwatch.sh "$1" "$2"
