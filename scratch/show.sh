#!/usr/bin/env bash
# show.sh <out name>: the failures of a run
f="$TMPDIR/rt-$1.log"
grep -nE '^\s*--- FAIL|^(ok|FAIL|panic|#)|^\S+\.go:[0-9]+:|^vet:|^\s+\S+_test\.go:[0-9]+:|LEGION_REMOTE_TEST_EXIT' "$f" | cut -c1-${2:-420} | head -${3:-80}
