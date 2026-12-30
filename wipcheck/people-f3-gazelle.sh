#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh
  tools=$(mktemp -d)
  ci_tools_fetch bazel "$tools/bazel" || exit "$?"
  chmod +x "$tools/bazel"
  export PATH="$tools:$PATH"
fi
b() { bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m "$@"; }
b run --jobs=4 --local_resources=cpu=4 --local_resources=memory=4096 --spawn_strategy=local //:gazelle
rc=$?
printf 'F3_GAZELLE_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
echo 'F3_GAZELLE_DIFF_BEGIN'
git diff -- '*BUILD.bazel'
echo 'F3_GAZELLE_DIFF_END'
changed='internal/login/people internal/login/people/rights internal/cipher/sessionlist internal/cipher/sessionpath internal/cipher/closer internal/cipher/ends internal/cipher/natscallout cmd/cipherd'
labels=$(printf '//packages/envoy/%s:all\n' $changed | paste -sd+ -)
echo 'F3_TARGETS_BEGIN'
b query --keep_going --output=label_kind "kind('.*(test|library|binary)', $labels) + tests(rdeps(//packages/envoy/..., kind('go_library', $labels)))" | sort -u
rc=${PIPESTATUS[0]}
printf 'F3_TARGET_QUERY_EXIT %d\n' "$rc"
echo 'F3_TARGETS_END'
b shutdown
exit "$rc"
