#!/usr/bin/env bash
# replay.sh: the replay on the rules as they are, and once for each planted fault in rolelease
here=$(cd "$(dirname "$0")" && pwd); root=$(git -C "$here" rev-parse --show-toplevel); w=$(mktemp -d)
. "$here/tools.sh"
mkdir $w/o $w/cache; faults=$(python3 -I "$here/plant.py" "$root" $w/o) || exit 9; echo "$faults"
export LEGION_TEST_MODEL_TRACE_CACHE=$w/cache; cd "$root/packages/envoy" || exit 9
one() { echo "== $1"; go test ./modelreplay/rolemove -count=1 -v ${2:+-overlay $2} 2>&1 | cut -c1-1200 | grep -v "^=== \|read trace_" | tail -14; }
one "the rules as they are"
for f in $faults; do one "$f" "$w/o/$f.json"; done
