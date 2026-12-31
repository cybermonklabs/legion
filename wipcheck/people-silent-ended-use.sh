#!/usr/bin/env bash
# people-silent-ended-use.sh: the test as it is 30 times on the base without part 7, which has to be red each time; then the corrected test 30 times on the base with the correction alone and 30 times with part 7 too, within the 60 s of CI, then the planted faults of the test with the correction in, and the whole package
set -uo pipefail
printf 'ENDED_HEAD %s\n' "$(git rev-parse HEAD)"
root=$PWD base=$(mktemp -d) out=$(mktemp -d) bad=0
git apply --check "$root/wipcheck/people-silent-ended-patch.sh" && git apply "$root/wipcheck/people-silent-ended-patch.sh" || { echo ENDED_NO_PATCH; exit 1; }
git worktree add --detach "$base/tree" HEAD >/dev/null 2>&1 && git -C "$base/tree" apply -R "$root/wipcheck/people-reconcile-part7-patch.sh" || { echo ENDED_NO_BASE; exit 1; }
go -C "$base/tree/packages/envoy" test -tags testhooks -c -o "$out/asitis" ./cmd/cipherd/ || exit 1
printf 'ENDED_AS_IT_IS %s\n' "$(grep -c 'nats_cuts|nats_ended' "$base/tree/packages/envoy/cmd/cipherd/login_database_live_test.go")"
one() {
  local dir=$root rc; [ "$1" = part7 ] || dir=$base/tree
  cd "$dir/packages/envoy/cmd/cipherd" && GOMAXPROCS=2 "$out/$1" -test.v -test.count=1 -test.timeout 60s -test.run '^TestAFirstConnectionThatGoesSilentKeepsNobodyOutForLong$/^at-its-first-read$' >"$out/$1.$2.$3" 2>&1; rc=$?
  printf 'ENDED %s %s.%s exit %d %s %s\n' "$1" "$2" "$3" "$rc" "$(grep -m1 -oE -- '--- (PASS|FAIL): .*first-read.*' "$out/$1.$2.$3" | grep -oE 'PASS|FAIL|\(.*\)' | tr '\n' ' ')" "$( { grep -m1 'gave up waiting' "$out/$1.$2.$3" || { [ "$rc" = 0 ] || grep -m1 -E '_test\.go:[0-9]+: |^panic' "$out/$1.$2.$3"; }; } | cut -c1-330)"
  [ "$rc" = 0 ]
}
thirty() {
  for round in 1 2 3 4 5; do
    for copy in 1 2 3 4 5 6; do one "$1" "$round" "$copy" & done; wait
  done | tee "$out/all.$1"
  printf 'ENDED_COUNT %s passed %s failed-at-the-count %s of %s\n' "$1" "$(grep -c ' exit 0 PASS' "$out/all.$1")" "$(grep -c "exit [1-9].*refused the statements on its 8 connections" "$out/all.$1")" "$(grep -c "^ENDED $1 " "$out/all.$1")"
}
thirty asitis
[ "$(grep -c "exit [1-9].*refused the statements on its 8 connections" "$out/all.asitis")" = 30 ] || { echo ENDED_THE_CAUSE_IS_ANOTHER_ONE; exit 1; }
git -C "$base/tree" apply "$root/wipcheck/people-silent-ended-patch.sh" || exit 1
printf 'ENDED_CORRECTED part7 %s base %s\n' "$(grep -c 'nats_cuts|nats_ended' packages/envoy/cmd/cipherd/login_database_live_test.go)" "$(grep -c 'nats_cuts|nats_ended' "$base/tree/packages/envoy/cmd/cipherd/login_database_live_test.go")"
printf 'ENDED_BASE_HAS_COMMAND %s\n' "$(ls "$base/tree/packages/envoy/cmd/cipherd" | grep -c '^reconcile_service_ends')"
go -C packages/envoy vet -tags testhooks ./cmd/cipherd/; printf 'ENDED_VET_EXIT %d\n' $?
go -C packages/envoy test -tags testhooks -c -o "$out/part7" ./cmd/cipherd/ || exit 1
go -C "$base/tree/packages/envoy" test -tags testhooks -c -o "$out/base" ./cmd/cipherd/ || exit 1
for side in base part7; do thirty "$side"; [ "$(grep -c ' exit 0 PASS' "$out/all.$side")" = 30 ] || bad=1; done
GOMAXPROCS=8 bash wipcheck/people-restore-why.sh nats-session-path-login-ready-with-unprepared-pools nats-session-path-login-key-read-without-an-end; rc=$?
printf 'ENDED_FAULTS_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || bad=1
GOMAXPROCS=8 go -C packages/envoy test -tags testhooks -count=1 -timeout 15m ./cmd/cipherd/ 2>&1 | grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- PASS|^PASS$'; rc=${PIPESTATUS[0]}
printf 'ENDED_WHOLE_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || bad=1
exit "$bad"
