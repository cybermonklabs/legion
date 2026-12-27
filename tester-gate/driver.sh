#!/bin/bash
# driver.sh <repo root> <list.tsv>...: run each control row of each list against the checked-out head.
# A row is: id, kind (go|bun), module dir, package (go) or test file (bun), -run pattern (go) or
# test-name pattern (bun), go tags, patch path relative to this directory.
# For each list it first runs one baseline per distinct (kind, module, package, pattern) with no
# patch, then each row with its patch applied, and reverts the patch after the row.
# Log lines: "==== BEGIN <id>", the test output, "driver: <id> exit <n> after <s>s" or
# "driver: <id> patch-refused", "==== END <id>".
set -u
gate=$(cd "$(dirname "$0")" && pwd)
root=$1; shift
cd "$root" || exit 2
head=$(git rev-parse HEAD)
row_timeout=${ROW_TIMEOUT:-420}

run_test() { # kind module pkg pattern tags
  local kind=$1 module=$2 pkg=$3 pattern=$4 tags=$5
  if [ "$kind" = go ]; then
    (cd "$root/$module" && timeout "$((row_timeout + 240))" go test ${tags:+-tags "$tags"} -count=1 -timeout "${row_timeout}s" -run "$pattern" $pkg 2>&1)
  else
    (cd "$root/$module" && timeout "$row_timeout" bun test "$pkg" ${pattern:+-t "$pattern"} 2>&1)
  fi
}

for list in "$@"; do
  echo "driver: head $head list $(basename "$list") $(grep -vc '^#' "$list") controls"
  n=0
  case "$(basename "$list")" in run-rem-*) baselines=/dev/null ;; *) baselines=$list ;; esac
  cut -f2-6 "$baselines" | grep -v '^#' | sort -u | tr '\t' '\037' | while IFS=$'\037' read -r kind module pkg pattern tags; do
    n=$((n+1))
    echo "==== BEGIN baseline-$(basename "$list" .tsv)-$n $kind $module $pkg"
    start=$SECONDS
    run_test "$kind" "$module" "$pkg" "$pattern" "$tags"
    echo "driver: baseline-$n exit $? after $((SECONDS-start))s"
    echo "==== END baseline-$(basename "$list" .tsv)-$n"
  done
  grep -v '^#' "$list" | tr '\t' '\037' | while IFS=$'\037' read -r id kind module pkg pattern tags patch; do
    echo "==== BEGIN $id"
    if ! git apply --whitespace=nowarn "$gate/$patch" 2>&1; then
      echo "driver: $id patch-refused"
      echo "==== END $id"
      continue
    fi
    git apply --stat "$gate/$patch" | tail -1
    start=$SECONDS
    run_test "$kind" "$module" "$pkg" "$pattern" "$tags"
    echo "driver: $id exit $? after $((SECONDS-start))s"
    git checkout -q -- . 2>&1; git clean -fdq 2>&1
    echo "==== END $id"
  done
done
echo "driver: done"
