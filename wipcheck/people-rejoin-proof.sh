#!/usr/bin/env bash
# people-rejoin-proof.sh BASE HEAD: vet in both modes of the packages that HEAD changes against BASE and of their importers, the tests of those packages, cmd/cipherd whole, the named live cases by themselves, the e2e driver's build and judge, and whether each planted fault applies
set -uo pipefail
export GOMAXPROCS=8
M=github.com/sjawhar/envoy base=$1 head=$2
for c in "$base" "$head"; do git cat-file -e "$c^{commit}" 2>/dev/null || git fetch -q --depth=1 origin "$c"; done
report() { printf 'REJOIN_%s_EXIT %d\n' "$1" "$2"; }
echo "REJOIN_HEAD $(git rev-parse HEAD)"; git diff --stat "$head" HEAD -- . ':!wipcheck'; git diff --quiet "$head" HEAD -- . ':!wipcheck'; report SAME_AS_HEAD $?
mapfile -t D < <(git diff --name-only "$base" "$head" -- 'packages/envoy/*.go' 'packages/envoy/*/testdata/*' | sed -E 's#/testdata/.*#/x#; s#/[^/]*$##; s#^packages/envoy#.#' | sort -u)
echo "REJOIN_CHANGED ${#D[@]}: ${D[*]}"
mapfile -t P < <(go -C packages/envoy list -tags testhooks -f '{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}' ./... |
  awk -v want="$(printf '%s\n' "${D[@]/#./$M}")" 'BEGIN{n=split(want,w,"\n"); for(i=1;i<=n;i++) k[w[i]]=1} {for(i=1;i<=NF;i++) if($i in k){print $1; break}}')
echo "REJOIN_VETTED ${#P[@]}"
go -C packages/envoy vet "${P[@]}" 2>&1 | grep -v '^go: downloading' | cut -c1-300; report VET_none "${PIPESTATUS[0]}"
go -C packages/envoy vet -tags testhooks "${P[@]}" 2>&1 | grep -v '^go: downloading' | cut -c1-300; report VET_testhooks "${PIPESTATUS[0]}"
mapfile -t T < <(printf '%s\n' "${D[@]}" | grep -vx ./cmd/cipherd)
go -C packages/envoy test -tags testhooks -count=1 -v "${T[@]}" >/tmp/rejoin-packages.log 2>&1; rc=$?
grep -E '^(ok|FAIL|panic)|^ *--- (FAIL|SKIP)' /tmp/rejoin-packages.log | cut -c1-300; echo "REJOIN_PACKAGES passed $(grep -c '^--- PASS' /tmp/rejoin-packages.log) failed $(grep -c '^--- FAIL' /tmp/rejoin-packages.log) skipped $(grep -c -- '--- SKIP' /tmp/rejoin-packages.log)"
grep -E '^--- [A-Z]+: TestAConnectionFromBeforeTheFindEndsInTimeHoweverLateItsServerAnswers' /tmp/rejoin-packages.log
[ $rc = 0 ] || grep -E '_test\.go:[0-9]+: ' /tmp/rejoin-packages.log | cut -c1-400 | tail -60; report PACKAGES $rc
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 2400s ./cmd/cipherd/ >/tmp/rejoin-cipherd.log 2>&1; rc=$?
grep -E '^(ok|FAIL|panic)|^ *--- (FAIL|SKIP)' /tmp/rejoin-cipherd.log | cut -c1-300; echo "REJOIN_CIPHERD passed $(grep -c '^--- PASS' /tmp/rejoin-cipherd.log) failed $(grep -c '^--- FAIL' /tmp/rejoin-cipherd.log) skipped $(grep -c -- '--- SKIP' /tmp/rejoin-cipherd.log)"
[ $rc = 0 ] || for t in $(grep -oE '^--- FAIL: [^ ]+' /tmp/rejoin-cipherd.log | cut -d' ' -f3); do echo "REJOIN_FAILED $t"; grep -B40 -E "^--- FAIL: $t " /tmp/rejoin-cipherd.log | grep -E '_test\.go:[0-9]+: ' | cut -c1-500 | tail -12; done; report CIPHERD $rc
live='TestHeldPersonCutsWithoutAnotherTokenRequest|TestDispatchContactBoundsDependentLogins|TestARestoredListLetsNobodyInBeforeDispatchHasAnswered|TestOneLostProjectGetsNewAuthority|TestOnlyOneCopyReadsAShorterList'
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 900s -run "^($live)\$" ./cmd/cipherd/ >/tmp/rejoin-live.log 2>&1; rc=$?
grep -E '^ *--- |^(ok|FAIL|panic)|was cut [0-9]' /tmp/rejoin-live.log | cut -c1-300; [ $rc = 0 ] || grep -E '_test\.go:[0-9]+: ' /tmp/rejoin-live.log | cut -c1-500 | tail -40; report LIVE $rc
go -C packages/envoy test -tags testhooks -count=1 -v -run '^TestAConnectionFromBeforeTheFindEndsInTimeHoweverLateItsServerAnswers$' ./internal/cipher/closer/ 2>&1 | grep -E '^ *--- |^(ok|FAIL|panic)|_test\.go:[0-9]+: ' | cut -c1-300; report LATE_ANSWER "${PIPESTATUS[0]}"
bash scripts/e2e/login-dispatch-follower.sh --case dispatch-outage --compile-only --evidence-dir "$(mktemp -d)" 2>&1 | cut -c1-300 | tail -8; report OUTAGE_DRIVER_BUILDS "${PIPESTATUS[0]}"
(cd scripts/e2e/lib && python3 -m unittest login_dispatch_judge_test 2>&1) | tail -6; report JUDGE "${PIPESTATUS[0]}"
cp wipcheck/people-rejoin-applyrunner.sh packages/envoy/scripts/airlock-mutants-apply.sh
bash packages/envoy/scripts/airlock-mutants-apply.sh --apply-only >/tmp/rejoin-apply.log 2>&1; rc=$?
grep -vE '^APPLIES: ' /tmp/rejoin-apply.log | cut -c1-400 | tail -40; for f in nats-people nats-session-list nats-session-path nats-cut; do echo "REJOIN_APPLIES $f $(grep -c "^APPLIES: $f-" /tmp/rejoin-apply.log) of $(git ls-files "*/testdata/mutants/$f-*.patch" | wc -l)"; done; report APPLY $rc
