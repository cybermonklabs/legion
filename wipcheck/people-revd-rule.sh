#!/usr/bin/env bash
# people-revd-rule.sh: vet in both modes, the live case with the hub's old rule, the packages' tests, and each fault that patches a file of the rule
set -uo pipefail
export GOMAXPROCS=8
quiet() { grep -vE ' INFO | WARN |"level":"(INFO|WARN)"|^=== |^\s*--- (SKIP|PASS)|_test.go:[0-9]+: > ' | cut -c1-500; }
P=(./internal/cipher/projectaccess/... ./cmd/cipherd/ ./internal/cipher/natscallout/ ./internal/cipher/hold/ ./internal/cipher/oauth/ ./internal/cipher/sessionpath/ ./internal/cipher/sessionlist/ ./internal/login/people/...)
go -C packages/envoy vet "${P[@]}"; printf 'REVD_VET_EXIT %d\n' $?
go -C packages/envoy vet -tags testhooks "${P[@]}"; printf 'REVD_VET_HOOKS_EXIT %d\n' $?
patch=packages/envoy/internal/cipher/projectaccess/testdata/mutants/nats-people-hub-serves-a-kept-full-alone.patch
patch -p1 -s --batch --forward <"$patch" || exit 9
go -C packages/envoy test -tags testhooks -count=1 -timeout 10m -run 'TestDispatchContactBoundsDependentLogins|TestTheHubJudgesByDispatchs' ./cmd/cipherd/ 2>&1 | quiet; printf 'REVD_OLD_RULE_EXIT %d, want 1\n' "${PIPESTATUS[0]}"
patch -R -p1 -s --batch <"$patch"
go -C packages/envoy test -tags testhooks -count=1 -timeout 25m "${P[@]/.\/cmd\/cipherd\//./internal/cipher/projectaccess/}" 2>&1 | quiet; printf 'REVD_PACKAGES_EXIT %d\n' "${PIPESTATUS[0]}"
go -C packages/envoy test -tags testhooks -count=1 -timeout 25m -v -run "$1" ./cmd/cipherd/ 2>&1 | grep -E '^(---|ok|FAIL|panic)|_test.go:[0-9]+: [^>]' | grep -v 'the sign-in for' | cut -c1-300; printf 'REVD_CIPHERD_EXIT %d\n' "${PIPESTATUS[0]}"
[ "${2:-}" ] || exit 0
bash wipcheck/why.sh ${2}; printf 'REVD_FAULTS_EXIT %d\n' $?
