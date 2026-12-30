#!/usr/bin/env bash
# people-accounts-gazelle.sh: whether Gazelle would write another build file than the tree holds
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
rc=$?; printf 'ACCOUNTS_GAZELLE_EXIT %d\n' "$rc"
git diff --stat; echo FULL-BEGIN; git diff | gzip -9c | base64 -w 180; echo FULL-END
"${B[@]}" shutdown
exit "$rc"
