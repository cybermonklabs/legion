set -uo pipefail
# INFRA-8855 plan v55 small case: each wrapped reader of go-textcheck-trimpath that b2e40ce0 adds
# runs twice with LEGION_GO_BUILD_CACHE=job, one GOCACHE and a different TEST_TMPDIR (so a
# different module cache) each time. The second run must add fewer Go cache action entries.
. .github/scripts/ci-tools.sh
case "$(uname -m)" in x86_64) sfx= ;; *) sfx=-aarch64 ;; esac
ci_tools_fetch "bazel$sfx" "$RUNNER_TEMP/bazel" && chmod +x "$RUNNER_TEMP/bazel" || { echo BAZEL_FETCH_FAILED; exit 70; }
bazel=("$RUNNER_TEMP/bazel" --host_jvm_args=-Xmx3g --output_user_root="$RUNNER_TEMP/bazel-root")
flags=$(python3 -c 'import json; c = json.load(open(".github/ci/configurations.json")); print(" ".join(next(x for x in c["configurations"] if x["name"] == "text-checks")["flags"]))')
echo "TEXT_CHECKS_FLAGS=$flags"
export GOCACHE="$RUNNER_TEMP/job-go-cache"
mkdir -p "$GOCACHE"
entries() { find "$GOCACHE" -type f -name '*-a' | wc -l; }
status_all=0
for target in //packages/envoy/internal/dispatch/api:api_source_guards_test //tools/moves/internal/carry:carry_test; do
  for run in 1 2; do
    name=${target##*:}-$run
    before=$(entries)
    # shellcheck disable=SC2086 # one flag per word
    "${bazel[@]}" test --config=ci $flags --jobs=4 --local_test_jobs=1 --nocache_test_results \
      --test_output=errors --test_timeout=1800 --test_tmpdir="$RUNNER_TEMP/test-tmp-$name" \
      "$target" >"$RUNNER_TEMP/$name.log" 2>&1
    status=$?
    after=$(entries)
    [ "$status" -eq 0 ] || status_all=1
    echo "DOUBLE_RUN target=$target run=$run exit=$status action_entries_before=$before after=$after added=$((after - before))"
    grep -E '(PASSED|FAILED|TIMEOUT|NO STATUS) in' "$RUNNER_TEMP/$name.log"
    out=$("${bazel[@]}" info --config=ci $flags bazel-testlogs 2>/dev/null)
    p=${target#//}; p=${p/://}
    grep -cE '^(=== RUN|--- PASS|--- FAIL)' "$out/$p/test.log" | sed "s/^/DOUBLE_RUN target=$target run=$run test_log_case_lines=/"
    grep -E '^--- FAIL' "$out/$p/test.log" | head -20
  done
done
"${bazel[@]}" shutdown
exit "$status_all"
