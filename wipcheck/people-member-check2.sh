#!/usr/bin/env bash
# people-member-check.sh: the small part of the member kind: vet in both modes, the packages, Gazelle, the two Bazel targets, the eleven planted faults
set -uo pipefail
export GOMAXPROCS=8
printf 'MEMBER_HEAD %s\n' "$(git rev-parse HEAD)"
K="./internal/cipher/projectaccess/... ./internal/login/... ./internal/cipher/hold/..."
go -C packages/envoy vet $K; printf 'MEMBER_VET_EXIT %d\n' "$?"
go -C packages/envoy vet -tags testhooks $K; printf 'MEMBER_VET_HOOKS_EXIT %d\n' "$?"
go -C packages/envoy test -tags testhooks -count=1 -v -run 'TestMemberClassification' ./internal/cipher/projectaccess 2>&1 | grep -E '^( *--- |ok|FAIL|PASS|panic)'; printf 'MEMBER_NEW_TESTS_EXIT %d\n' "${PIPESTATUS[0]}"
go -C packages/envoy test -tags testhooks -count=1 $K; printf 'MEMBER_TESTS_EXIT %d\n' "$?"
bash wipcheck/why.sh nats-people-{external-none-is-full,full-is-limited,restricted-is-full,unanswered-is-limited,workspace-conversion-error-ignored,workspace-empty-label-is-full,workspace-local-part-unread,workspace-lowers-before-conversion,workspace-none-is-limited,workspace-skips-normalization,workspace-subdomains-are-full}.patch 2>&1 | grep -E '^(WHY|PASS|FAIL|UNKNOWN|SKIPPED|airlock-mutants)' | cut -c1-700; printf 'MEMBER_FAULTS_EXIT %d\n' "${PIPESTATUS[0]}"
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"
B() { "$tools/bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx3g "$@"; }
B run --noshow_progress --jobs=6 --spawn_strategy=local //:gazelle; printf 'MEMBER_GAZELLE_EXIT %d\n' "$?"
echo MEMBER_GAZELLE_DIFF_BEGIN; git diff -- '*BUILD.bazel'; echo MEMBER_GAZELLE_DIFF_END
B test --spawn_strategy=local --noshow_progress --jobs=6 --test_output=errors //packages/envoy/internal/cipher/projectaccess/... //packages/envoy/internal/login/... //packages/envoy/scripts:airlock_mutants_apply_test //:gazelle_test; printf 'MEMBER_BAZEL_EXIT %d\n' "$?"
