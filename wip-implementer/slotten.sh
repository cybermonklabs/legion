#!/bin/bash
# usage: slotten.sh <base commit> <branch suffix>: a scratch commit on <base> with ten targets of the one daemon subtest; prints its id
set -euo pipefail
cd "$(dirname "$0")/neworders"; base=$(git rev-parse "$1^{commit}"); f=packages/daemon/internal/daemon/BUILD.bazel g=packages/daemon/internal/daemon/daemon_test.go
always=$(git show "$base:$g" | python3 -I -c '
import sys
v=sys.stdin.read(); a="""		if t.Failed() {
			t.Logf("the daemon\x27s log:\\n%s", kept.String())
		}
"""
assert v.count(a)==1, v.count(a)
sys.stdout.write(v.replace(a,"""		t.Logf("the daemon\x27s log:\\n%s", kept.String())
"""))' | git hash-object -w --stdin)
new=$( { git show "$base:$f"; cat <<'E'

# keep
[
    go_test_part(
        name = "cancelled_slot_%d_test" % n,
        size = "medium",
        of = "daemon_test",
        args = [
            "-test.run",
            "^TestACancelledSlotRestoredAndPassedOnDispatchTellsEachEndTheDaemonRead/^the_daemon_reads_the_removal_before_the_restoration",
            "-test.v",
        ],
        data = _DAEMON_TEST_DATA,
        deadline = 120,
        env = _DAEMON_TEST_ENV,
        shared = True,
        tools = [
            "jj",
            "tmux",
        ],
    )
    for n in range(10)
]
E
} | git hash-object -w --stdin)
export GIT_INDEX_FILE=$(mktemp); git read-tree "$base"; git update-index --cacheinfo "100644,$new,$f" --cacheinfo "100644,$always,$g"; tree=$(git write-tree); rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
c=$(git commit-tree "$tree" -p "$base" -m "test(daemon): ten targets of the cancelled slot's subtest (INFRA-10403)

Omp-Session: 01a2d0e3-087c-73f5-b1e0-4a01cf1bb545
Legion-Role: implementer")
git push -q -f origin "$c:refs/heads/legion/INFRA-10403-red-slot-$2"; echo "$c"
