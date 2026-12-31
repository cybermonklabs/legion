#!/usr/bin/env bash
set -uo pipefail
printf 'F2_DRIVER_FINAL_HEAD %s\n' "$(git rev-parse HEAD)"
python3 -m unittest discover -s scripts/e2e/lib -p login_dispatch_judge_test.py
rc=$?
printf 'F2_DRIVER_FINAL_JUDGE_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bun scripts/semantic-line-breaks.ts scripts/e2e/docs/login-dispatch-follower.md scripts/e2e/docs/lib/login-dispatch.md
rc=$?
printf 'F2_DRIVER_FINAL_DOCS_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bash -n scripts/e2e/login-dispatch-follower.sh
rc=$?
printf 'F2_DRIVER_FINAL_SHELL_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
for name in binding driver measure network; do cp "scripts/e2e/lib/login-dispatch-$name.go.txt" "$work/$name.go"; done
formatting=$(gofmt -l "$work"/*.go)
rc=$?
printf '%s' "$formatting"
[ "$rc" = 0 ] && [ -z "$formatting" ] || exit 1
printf 'F2_DRIVER_FINAL_FORMAT_EXIT 0\n'
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh
  ci_tools_fetch bazel "$work/bazel" || exit "$?"
  chmod +x "$work/bazel"
  export PATH="$work:$PATH"
fi
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m run --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 --spawn_strategy=local //:gazelle
rc=$?
printf 'F2_DRIVER_FINAL_GAZELLE_EXIT %d\n' "$rc"
if [ "$rc" = 0 ]; then git diff --exit-code -- '**/BUILD.bazel' BUILD.bazel; rc=$?; printf 'F2_DRIVER_FINAL_GAZELLE_DIFF_EXIT %d\n' "$rc"; fi
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m shutdown
exit "$rc"
