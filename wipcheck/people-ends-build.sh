#!/usr/bin/env bash
# people-ends-build.sh BASE [LABEL...]: whether Gazelle would write another build file, the lint of the migrations that the tree adds to BASE, and the named Bazel tests
set -uo pipefail
base=$1; shift
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh
  tools=$(mktemp -d)
  ci_tools_fetch bazel "$tools/bazel" || exit "$?"
  chmod +x "$tools/bazel"
  export PATH="$tools:$PATH"
fi
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
bad=0
report() { printf 'ENDS_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
[ -n "${ENDS_NO_GAZELLE:-}" ] || { "${B[@]}" run --jobs=4 --local_resources=cpu=4 --local_resources=memory=6144 --spawn_strategy=local //:gazelle; report GAZELLE $?; }
git diff --stat; git diff | head -120
git diff --quiet; report BUILD_FILES_CURRENT $?
snapshots=$(mktemp -d)/snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snapshots"; report STAGED $?
"${B[@]}" test --repo_env=LEGION_BASE_SHA="$base" --repo_env=LEGION_BASE_SNAPSHOTS="$snapshots" --jobs=4 --spawn_strategy=local --test_output=errors //packages/envoy:squawk_migrations "$@"; report BAZEL_TEST $?
"${B[@]}" shutdown
printf 'ENDS_BUILD_EXIT %d\n' "$bad"; exit "$bad"
