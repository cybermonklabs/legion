set -euo pipefail
report=/work/receipt-evidence
mkdir -p "$report"
test "$(git rev-parse HEAD)" = 9d3ea86770b742b1b3668387187841616107e638
printf 'Receipt base %s / patch %s
' "$(git rev-parse HEAD)" "$(sha256sum /work/in/task62.patch)"
test -n "${DISPATCH_TEST_DATABASE_URL:?}"
test -n "${LEGION_TEST_PG_DSN:?}"
git apply /work/in/task62.patch
git apply --numstat /work/in/task62.patch | cut -f3 | LC_ALL=C sort | xargs sha256sum >"$report/changed.sha256"
printf '%s  %s\n' 114d4786993075086f4597d16453a3d4ba6b1b90daf593d9efa2a5301b5bf185 "$report/changed.sha256" | sha256sum --check
wc -l "$report/changed.sha256"
test -s packages/daemon/internal/dispatchtool/delegated_test.go
test -x "$LEGION_TEST_OMP"
"$LEGION_TEST_OMP" --version
psql "$LEGION_TEST_PG_DSN" -At -v ON_ERROR_STOP=1 -c "select current_setting('server_version'),current_setting('scram_iterations'),current_user"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
test "$(cat .bazelversion)" = 8.9.0
asset="$TMPDIR/bazel-8.9.0"
curl --fail --silent --show-error --location --max-time 150 --output "$asset" 'https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64' || curl --fail --silent --show-error --location --max-time 150 --output "$asset" 'https://releases.bazel.build/8.9.0/release/bazel-8.9.0-linux-x86_64'
printf '%s  %s\n' bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa "$asset" | sha256sum --check
install -m 755 "$asset" "$TMPDIR/bazel"
status=0
env LEGION_BASE_SHA="$(git rev-parse HEAD)" CI=1 "$TMPDIR/bazel" --batch --output_base=$TMPDIR/proof-bazel test --config=ci --jobs=4 --local_resources=memory=5600 --remote_max_connections=4 --nocache_test_results --build_event_json_file="$report/bep.json" //packages/daemon/internal/daemon:daemon_answer_proof_files_test //packages/daemon/internal/daemon:daemon_answer_proof_postgres_test //packages/daemon/internal/daemon:daemon_answer_proof_broker_test >"$report/positive.log" 2>&1 || status=$?
grep -E '^FATAL|^ERROR|^FAILED|^INFO: Elapsed|test(s)? (passed|failed)|^//packages/daemon/internal/daemon:daemon_answer_proof' "$report/positive.log" || true
for part in files postgres broker; do
  dir="$TMPDIR/proof-bazel/execroot/_main/bazel-out/k8-fastbuild/testlogs/packages/daemon/internal/daemon/daemon_answer_proof_${part}_test"
  if [[ -d $dir ]]; then cp -a "$dir" "$report/$part"; fi
done
exit "$status"