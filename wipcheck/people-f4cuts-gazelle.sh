#!/usr/bin/env bash
# people-f4cuts-gazelle.sh: whether Gazelle would write another build file than the tree holds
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
rc=$?; printf 'CUTS_GAZELLE_EXIT %d\n' "$rc"
git diff --stat; git diff | head -80
"${B[@]}" query 'kind(".*test", //packages/envoy/cmd/cipherd:all)' 2>/dev/null | grep -E 'dispatch_cut|people'
printf 'CUTS_QUERY_EXIT %d\n' "${PIPESTATUS[0]}"
"${B[@]}" shutdown
exit "$rc"
