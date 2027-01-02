#!/bin/bash
# again.sh <commit> <tag> targets|two: the failed targets once more, each list in a pod of its own
set -uo pipefail
cd "$LEGION_WORKSPACE"
c=$1 o=$TMPDIR/new/again-$3-$2.txt
b=()
if [ "$3" = targets ]; then while read -r x; do b+=(--bazel "$x"); done < "$TMPDIR/new/again_targets.txt"
else b=(--bazel //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test --bazel //packages/envoy/cmd/dispatch:dispatch_twobuild_same_test --test-arg "-test.run=^($(cat "$TMPDIR/new/again_two.txt"))\$"); fi
"$LEGION_REMOTE_TEST" --ref "$c" --owner infra --project infra "${b[@]}" > "$o" 2>&1
echo "$3 on $2 exit $?"
bash "$TMPDIR/new/sum.sh" "$o" | grep -a 'FAIL' | cut -c1-170 | head -60
