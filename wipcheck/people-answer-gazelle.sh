#!/usr/bin/env bash
# people-answer-gazelle.sh: what Gazelle writes into the build files for this tree
set -uo pipefail
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh
  tools=$(mktemp -d)
  ci_tools_fetch bazel "$tools/bazel" || exit "$?"
  chmod +x "$tools/bazel"
  export PATH="$tools:$PATH"
fi
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
"${B[@]}" run --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 --spawn_strategy=local //:gazelle
rc=$?; printf 'ANSWER_GAZELLE_EXIT %d\n' "$rc"
echo ANSWER_DIFF_BEGIN; git diff -U2; echo ANSWER_DIFF_END
"${B[@]}" shutdown
exit "$rc"
