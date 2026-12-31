#!/usr/bin/env bash
# people-replies-takeover.sh COMMIT ROUNDS TEST...: each test of PKG (cmd/listener unless set) alone, on COMMIT and on the tree, in turn on the same machine
set -uo pipefail
base=$1 rounds=$2; shift 2
x=$(mktemp -d)
git worktree add -q --detach "$x/base" "$base" || exit 1
echo "BASE $(git -C "$x/base" rev-parse HEAD)"
for side in base tree; do
  root=$PWD; [ $side = base ] && root=$x/base
  go -C "$root/packages/envoy" test -c -tags testhooks -o "$x/$side.test" "./${PKG:-cmd/listener}" || exit 1
  echo "BUILT $side"
done
for t in "$@"; do for n in $(seq "$rounds"); do for side in base tree; do
  root=$PWD; [ $side = base ] && root=$x/base
  (cd "$root/packages/envoy/${PKG:-cmd/listener}" && "$x/$side.test" -test.v -test.count 1 -test.timeout 90s -test.run "^$t\$" > "$x/out.log" 2>&1); a=$?
  echo "VERDICT $side $t round $n exit $a $(grep -E '^--- ' "$x/out.log" | head -1)"
  if [ $a != 0 ]; then grep -E '_test\.go:[0-9]+:|--- FAIL|^panic|^fatal|/packages/envoy/.*\.go:[0-9]+' "$x/out.log" | cut -c1-700 | head -30; echo "LAST LOG LINES"; grep '"level"' "$x/out.log" | cut -c1-420 | tail -14; fi
done; done; done
