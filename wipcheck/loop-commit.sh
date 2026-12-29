#!/usr/bin/env bash
set -uo pipefail
bash wipcheck/why.sh nats-people-follower-applies-contradiction; printf 'LOOP_CONTROL_EXIT %d\n' "$?"
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"
b() { "$tools/bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx3g "$@"; }
b run --noshow_progress --jobs=6 --spawn_strategy=local //:gazelle; printf 'LOOP_GAZELLE_EXIT %d\n' "$?"
echo LOOP_DIFF_BEGIN; git diff -- '*BUILD.bazel'; echo LOOP_DIFF_END
