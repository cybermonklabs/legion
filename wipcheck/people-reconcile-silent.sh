#!/usr/bin/env bash
# people-reconcile-silent.sh: the tests of cmd/cipherd alone, then one test under load on this tree and on the tree without part 7
set -uo pipefail
printf 'SILENT_HEAD %s\n' "$(git rev-parse HEAD)"
root=$PWD base=$(mktemp -d) out=$(mktemp -d)
GOMAXPROCS=8 go -C packages/envoy test -tags testhooks -count=1 -timeout 20m ./cmd/cipherd/ 2>&1 | grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- PASS|^PASS$'; whole=${PIPESTATUS[0]}
printf 'SILENT_WHOLE_EXIT %d\n' "$whole"
git worktree add --detach "$base/tree" HEAD >/dev/null 2>&1 && git -C "$base/tree" apply -R "$root/wipcheck/people-reconcile-part7-patch.sh" || { echo SILENT_NO_BASE; exit 1; }
printf 'SILENT_BASE_HAS_COMMAND %s\n' "$(ls "$base/tree/packages/envoy/cmd/cipherd" | grep -c '^reconcile_service_ends')"
go -C packages/envoy test -tags testhooks -c -o "$out/part7" ./cmd/cipherd/ || exit 1
go -C "$base/tree/packages/envoy" test -tags testhooks -c -o "$out/base" ./cmd/cipherd/ || exit 1
one() {
  local dir=$root; [ "$1" = base ] && dir=$base/tree
  cd "$dir/packages/envoy/cmd/cipherd" && GOMAXPROCS=2 "$out/$1" -test.count=1 -test.timeout 150s -test.run '^TestAFirstConnectionThatGoesSilentKeepsNobodyOutForLong$/^at-its-first-read$' >"$out/$1.$2.$3" 2>&1
  printf 'SILENT %s %s.%s exit %d %s\n' "$1" "$2" "$3" $? "$(grep -m1 -oE 'gave up waiting.*last read: [0-9]+' "$out/$1.$2.$3" | tail -c 90)"
}
for round in 1 2 3 4 5; do
  for side in part7 base; do
    for copy in 1 2 3 4 5 6; do one "$side" "$round" "$copy" & done; wait
  done
done
printf 'SILENT_DONE\n'; exit "$whole"
