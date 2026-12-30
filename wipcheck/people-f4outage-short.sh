#!/usr/bin/env bash
# The parts of the case dispatch-outage that end in minutes: people-f4outage-short.sh [first|whole]
set -uo pipefail
form=${1:-whole} failed=0 script=scripts/e2e/login-dispatch-follower.sh baseline=46d9861aafd4a40639ace02ec74444978f6b0b79
export PYTHONDONTWRITEBYTECODE=1
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
said() { # NAME WANT GOT
  printf 'F4_OUTAGE %s exit %s want %s after %ss\n' "$1" "$3" "$2" "$SECONDS"
  [ "$2" = "$3" ] || failed=1
}
as_step() { # NAME ARGUMENTS
  local name=$1; shift
  mkdir -p "$work/$name/tmp"; : >"$work/$name/receipts"
  DATABASE_URL="$LEGION_TEST_PG_DSN" env -u OUTPUT -u INPUT -u DISPATCH_TEST_DATABASE_URL -u BROKER_TEST_DATABASE_URL -u DISPATCH_PG_STAT_DATABASE_URL \
    -u LEGION_TEST_PG_DSN -u LEGION_E2E_PG_DSN -u LEGION_TEST_NATS_URL -u LEGION_TEST_NATS_MONITOR_URL -u JOB_NATS_SERVER \
    TMPDIR="$work/$name/tmp" LEGION_E2E_CASE_RECEIPTS="$work/$name/receipts" LEGION_FOLLOWER_CASE=dispatch-outage \
    bash "$script" "$@" </dev/null >"$work/$name/log" 2>&1
}
printf 'F4_OUTAGE head %s\n' "$(git rev-parse HEAD)"
python3 -m unittest discover -s scripts/e2e/lib -p login_dispatch_judge_test.py; said judge-tests 0 $?
bash -n "$script"; said shell-syntax 0 $?
bash "$script" --case wrong; said unknown-case 2 $?
bash "$script" --case dispatch-outage --baseline "$baseline"; said outage-with-a-baseline 2 $?
bash "$script" --case wave --short --baseline "$baseline" --evidence-dir "$work/none"; said short-wave 2 $?
for name in driver measure network outage; do cp "scripts/e2e/lib/login-dispatch-$name.go.txt" "$work/$name.go"; done
formatting=$(gofmt -l "$work"/*.go); printf '%s\n' "$formatting"; [ -z "$formatting" ]; said gofmt 0 $?

began=$SECONDS
as_step short --short; status=$?
grep -vE '^\s*$|INFO|^FOLLOWER' "$work/short/log" | cut -c1-600 | tail -60
said short-form 0 $status
printf 'F4_OUTAGE the short form took %ss with its build\n' "$((SECONDS - began))"
[ ! -s "$work/short/receipts" ]; said short-form-writes-no-receipt 0 $?
cat "$work"/short/tmp/*evidence*/summary.json
grep -E '^FOLLOWER' "$work/short/log" | grep -vE '"kind":"login"' | cut -c1-330
ls "$work"/short/tmp/*evidence*
[ "$status" = 0 ] || { grep -E '^FOLLOWER' "$work/short/log" | cut -c1-300 | tail -40; exit 1; }
[ "$form" = whole ] || exit "$failed"

for case in wave distance; do
  bash "$script" --case "$case" --compile-only --baseline "$baseline" --evidence-dir "$work/compile-$case" >"$work/compile.log" 2>&1; status=$?
  tail -4 "$work/compile.log"; said "compile-only-$case" 0 $status
done
as_step compile --compile-only; said compile-only-dispatch-outage 0 $?

driver=scripts/e2e/lib/login-dispatch-driver.go.txt
cp "$driver" "$work/driver.kept"
sed -i 's/\bnewWaveSource\b/newFollowerSource/g; s/\bwaveSource\b/followerSource/g' "$driver"
as_step clash --compile-only; status=$?
grep -m4 redeclared "$work/clash/log"; said the-old-names-do-not-compile 1 $status
cp "$work/driver.kept" "$driver"

access=packages/envoy/internal/login/people
grep -rln "contactLasts = \`interval '600 seconds'\`\|contactLasts.*600 seconds" "$access" --include='*.go'
sed -i "/contactLasts/s/600 seconds/900 seconds/" $(grep -rl "contactLasts.*600 seconds" "$access" --include='*.go' | grep -v _test)
git diff --stat -- "$access"
as_step mutant --short; status=$?
said a-contact-of-fifteen-minutes-fails 1 $status
grep -hE '"(failures|passed|qualifying)"' -A12 "$work"/mutant/tmp/*evidence*/summary.json | cut -c1-200 | head -40
git checkout -q -- "$access"
git status --short | head
exit "$failed"
