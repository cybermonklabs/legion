#!/usr/bin/env bash
# people-f4cuts-live.sh TESTS [FAULT...]: both vets, the judged kind's packages, the live tests that TESTS names, their skips, and the faults
set -uo pipefail
export GOMAXPROCS=8
tests=$1; shift
P='./internal/login/people/rights ./internal/login/people ./internal/cipher/natscallout ./internal/cipher/sessionlist ./internal/cipher/sessionpath ./internal/cipher/oauth ./cmd/cipherd'
for tag in none testhooks; do
  flags=(); [ "$tag" = none ] || flags=(-tags "$tag")
  go -C packages/envoy vet "${flags[@]}" $P
  rc=$?; printf 'CUTS_VET_%s_EXIT %d\n' "$tag" "$rc"; [ "$rc" = 0 ] || exit "$rc"
done
go -C packages/envoy test -tags testhooks -count=1 -timeout 10m ./internal/login/people/... ./internal/cipher/natscallout ./internal/cipher/sessionlist ./internal/cipher/sessionpath 2>&1 | grep -vE '^time=|^\{"' | cut -c1-300 | tail -40
rc=${PIPESTATUS[0]}; printf 'CUTS_UNIT_EXIT %d\n' "$rc"
json=$TMPDIR/people-f4cuts.json
go -C packages/envoy test -tags testhooks -count=1 -timeout 10m -json -run "^($tests)\$" ./cmd/cipherd >"$json"
live=$?
grep -E '"Output":"(--- |ok|FAIL|panic|testwait| +[a-z_]+_test.go)' "$json" | sed -E 's/.*"Output":"(.*)\\n".*/\1/' | grep -vE '(\\u003[ce]|[<>]) (POST|PUT|GET|[0-9]{3})' | cut -c1-600
printf 'CUTS_LIVE_EXIT %d\n' "$live"
[ "$live" = 0 ] || { grep -E '"Output"' "$json" | sed -E 's/.*"Output":"(.*)\\n".*/\1/' | grep -E 'level=(WARN|ERROR)|"level":"(WARN|ERROR)' | cut -c1-500 | tail -30; exit "$live"; }
[ "$rc" = 0 ] || exit "$rc"
bash packages/envoy/scripts/database-skips.sh --report "$json" --package github.com/sjawhar/envoy/cmd/cipherd "-run=^($tests)\$"
rc=$?; printf 'CUTS_SKIPS_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || exit "$rc"
[ $# = 0 ] && exit 0
bash wipcheck/why.sh "$@"
rc=$?; printf 'CUTS_FAULTS_EXIT %d\n' "$rc"; exit "$rc"
