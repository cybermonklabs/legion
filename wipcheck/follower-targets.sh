#!/usr/bin/env bash
# the tests of the follower's changed packages and of all that import them
set -uo pipefail
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"
b() { "$tools/bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx4g "$@"; }
changed='accesswire internal/login/people internal/login/people/rights internal/cipher/dispatchread internal/cipher/projectaccess internal/cipher/sessionlist internal/cipher/sessionpath internal/cipher/closer internal/cipher/ends internal/cipher/natscallout internal/cipher/oauth internal/cipher/config cmd/cipherd'
labels=$(printf '//packages/envoy/%s:all\n' $changed | paste -sd+ -)
echo TARGETS_BEGIN
b query --keep_going --noshow_progress --output=label "tests(rdeps(//packages/envoy/..., kind('go_library', $labels))) + tests($labels)" 2>query.err | sort -u; rc=${PIPESTATUS[0]}
echo TARGETS_END; tail -5 query.err; printf 'TARGETS_EXIT %d\n' "$rc"; exit "$rc"
