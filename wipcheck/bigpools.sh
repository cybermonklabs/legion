#!/usr/bin/env bash
# bigpools.sh ROUNDS BASELINE: bigwatch.sh with the candidate at three sizes of its path pool
set -euo pipefail
python3 - <<'P'
p='scripts/e2e/lib/login-dispatch-driver.go.txt'; s=open(p).read()
def sub(a,b):
    global s; assert s.count(a)==1,(s.count(a),a); s=s.replace(a,b)
sub('[]string{"baseline", "candidate", "pool1"}','[]string{"baseline", "candidate", "pool16", "pool32"}')
sub('''	s.envs = [][]string{near, far}
''','''	if name == "pool16" || name == "pool32" {
		near, far = append(near, "BROKER_NATS_PATH_POOL_SIZE="+name[4:]), append(far, "BROKER_NATS_PATH_POOL_SIZE="+name[4:])
	}
	s.envs = [][]string{near, far}
''')
open(p,'w').write(s)
P
exec bash wipcheck/bigwatch.sh "$1" "$2"
