#!/usr/bin/env bash
# controls.sh: build the archive with no cache and print its digest; then
# 1. a new migration gives a new archive;
# 2. a test built with a new migration, against the old archive, is refused before a test starts.
# The same test against the same old archive passes without the new migration, before and after.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
proof/clean-build.sh
work=$(mktemp -d "${RT_WORK:-${RUNNER_TEMP:-/tmp}}/controls.XXXXXX")
tool=$work/bazel
curl -sSfL --retry 5 -o "$tool" https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $tool" | sha256sum -c -
chmod +x "$tool"
export BAZELISK_HOME=$work/bazelisk
bazel() { "$tool" --output_user_root="$work/root" "$@"; }
flags=(--config=ci --disk_cache= --remote_cache= --nocache_test_results --flaky_test_attempts=1)
test=//packages/envoy/internal/dispatch/store/accessrule:accessrule_test
new=packages/envoy/internal/dispatch/store/migrations/20261228235959_proof_only.up.sql
execroot=$(bazel info execution_root 2>/dev/null)
archive() { echo "$execroot/$(bazel cquery --config=ci --output=files //bazel/postgres:dispatch_snapshot 2>/dev/null)"; }
digest() { sha256sum <"$1" | cut -d' ' -f1; }

bazel build "${flags[@]}" //bazel/postgres:dispatch_snapshot >"$work/log" 2>&1 || { tail -30 "$work/log"; exit 1; }
cp -L "$(archive)" "$work/old.tar.zst"
echo "CONTROL archive as committed $(digest "$work/old.tar.zst")"
echo 'create table proof_only (id int);' >"$new"
bazel build "${flags[@]}" //bazel/postgres:dispatch_snapshot >"$work/log" 2>&1 || { tail -30 "$work/log"; exit 1; }
echo "CONTROL archive with a new migration $(digest "$(archive)")"
rm "$new"

cp "$work/old.tar.zst" bazel/postgres/old.tar.zst
sed -i '/name = "server_dispatch"/,/^)/s|snapshot = .*|snapshot = "//bazel/postgres:old.tar.zst",|' bazel/postgres/BUILD.bazel
git diff --stat -- bazel/postgres/BUILD.bazel
run() {
  local status=0
  bazel test "${flags[@]}" "$test" >"$work/log" 2>&1 || status=$?
  echo "CONTROL $1: exit $status; $(grep -E "^$test" "$work/log" | tr -s ' ')"
  local log=$execroot/bazel-out/k8-fastbuild/testlogs/packages/envoy/internal/dispatch/store/accessrule/accessrule_test/test.log
  echo "CONTROL   tests started $(grep -cE '^=== RUN' "$log" || true), passed $(grep -cE '^--- PASS' "$log" || true)"
  grep -E "template" "$log" | cut -c1-240 | sed 's/^/CONTROL   /' || true
}
run "old archive, the migrations as committed"
echo 'create table proof_only (id int);' >"$new"
run "old archive, a new migration"
rm "$new"
run "old archive, the migrations as committed again"
git checkout -q -- bazel/postgres/BUILD.bazel
rm bazel/postgres/old.tar.zst
bazel shutdown >/dev/null 2>&1 || true
chmod -R u+w "$work"; rm -rf -- "$work"
