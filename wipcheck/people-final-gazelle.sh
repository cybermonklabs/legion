#!/usr/bin/env bash
# people-final-gazelle.sh: whether Gazelle would write another build file than the tree holds
set -uo pipefail
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"
"$tools/bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx2g run --jobs=6 --local_resources=cpu=6 --local_resources=memory=6144 --spawn_strategy=local //:gazelle 2>&1 | tail -n 5 | cut -c1-300; rc=${PIPESTATUS[0]}
git diff --stat; git diff | head -n 80; git diff --quiet; same=$?
printf 'FINAL_GAZELLE_EXIT %d\nFINAL_BUILD_FILES_CURRENT_EXIT %d\n' "$rc" "$same"; [ "$rc$same" = 00 ]
