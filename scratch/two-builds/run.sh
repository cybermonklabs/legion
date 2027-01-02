#!/usr/bin/env bash
set -euo pipefail
older=$1 head=$2
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
export TMPDIR=$work PYTHONPATH=$here PYTHONDONTWRITEBYTECODE=1
echo "cpus: $(nproc); kernel: $(uname -r)"; psql "$LEGION_TEST_PG_DSN" -XqAtc 'select version()'
build() {
  git cat-file -e "$2^{commit}" 2>/dev/null || git fetch --quiet --depth 1 origin "$2"
  git worktree add --quiet --detach "$work/src-$1" "$2"
  (cd "$work/src-$1/packages/envoy" && go build -ldflags "-X main.buildCommit=$2" -o "$work/$1" ./cmd/dispatch)
  git worktree remove --force "$work/src-$1"
  echo "built $1 from $2"
}
build older "$older"
build head "$head"
cd "$work"
failed=0
echo "=== the check"; python3 "$here/two_builds.py" "$work/older" "$work/head" || failed=1
echo "=== the control"; python3 "$here/two_builds.py" "$work/older" "$work/head" control || failed=1
for pair in "older older" "older head" "head head"; do
  read -r one two <<<"$pair"
  echo "=== the crowd: $pair"; python3 "$here/crowd.py" "$work/$one" "$work/$two" "${one}_$two" || failed=1
done
exit "$failed"
