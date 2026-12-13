File remote-ten.sh: application/x-sh, version 1, 3,009 bytes.
Document token: sha256:5163114139318dabb1d129018ed7d71afa30c3c51025a34d519fdadee1c81074

set -uo pipefail
# INFRA-8855 pull request 1: Gazelle, then the ten targets under their CI legs' configurations
# with the declared tools (--run_under=//bazel/tools:with_tools), each target and configuration
# reported on its own. Evidence goes to /work/evidence.
ev=/work/evidence
mkdir -p "$ev"
. .github/scripts/ci-tools.sh
case "$(uname -m)" in x86_64) sfx= ;; *) sfx=-aarch64 ;; esac
ci_tools_fetch "bazel$sfx" "$RUNNER_TEMP/bazel" && chmod +x "$RUNNER_TEMP/bazel" || { echo BAZEL_FETCH_FAILED; exit 70; }
bazel=("$RUNNER_TEMP/bazel" --host_jvm_args=-Xmx3g --output_user_root="$RUNNER_TEMP/bazel-root")
common=(--config=ci --lockfile_mode=error --jobs=4 --local_test_jobs=2 --nocache_test_results
  --test_output=errors --run_under=//bazel/tools:with_tools)
uname -a | tee "$ev/uname.txt"
"${bazel[@]}" version | tee "$ev/bazel-version.txt"

"${bazel[@]}" run --lockfile_mode=error //:gazelle -- -mode=diff >"$ev/gazelle.patch" 2>"$ev/gazelle.err"
echo "GAZELLE_EXIT=$?" | tee -a "$ev/summary.txt"
wc -c <"$ev/gazelle.patch" | sed 's/^/GAZELLE_DIFF_BYTES=/' | tee -a "$ev/summary.txt"

run() { # name, flags..., -- targets...
  local name=$1; shift
  local flags=() targets=()
  while [ "$1" != -- ]; do flags+=("$1"); shift; done; shift
  targets=("$@")
  "${bazel[@]}" test "${common[@]}" "${flags[@]}" --build_event_json_file="$ev/$name.bep.json" \
    --execution_log_compact_file="$ev/$name.execlog.binpb.zst" "${targets[@]}" >"$ev/$name.log" 2>&1
  local status=$?
  echo "RUN $name EXIT=$status" | tee -a "$ev/summary.txt"
  tail -40 "$ev/$name.log"
  local out; out=$("${bazel[@]}" info "${common[@]}" "${flags[@]}" bazel-testlogs 2>/dev/null)
  for t in "${targets[@]}"; do
    local p=${t#//}; p=${p/://}
    mkdir -p "$ev/testlogs/$name/$p"
    cp -RL "$out/$p/." "$ev/testlogs/$name/$p/" 2>/dev/null || true
  done
}

run text-checks --test_timeout=900 -- \
  //packages/daemon/internal/textcheck:textcheck_claims_walk_test \
  //packages/daemon/internal/textcheck:textcheck_go_list_test \
  //packages/envoy/internal/dispatch/api:api_source_guards_test \
  //tools/moves/internal/carry:carry_test
run typecheck --test_timeout=1800 -- //packages/daemon:go_vet_darwin
run vet-darwin --test_timeout=1800 -- //packages/envoy:go_vet_darwin
run envoy-infra-build --config=race --test_timeout=1800 -- //packages/envoy/infra/gcp:gcp_test
run envoy-go-checks --test_timeout=900 -- //packages/envoy/loadtest:cluster_test
run envoy-refill -- //packages/envoy/scripts:e2e_refill
run daemon-go-legs --test_timeout=900 -- //packages/daemon/internal/leakguard:leakguard_prepush_step_test
filter=$(bash .github/scripts/go-tagged-tests.sh natslive packages/envoy/infra/gcp 2>/dev/null || true)
echo "NATSLIVE_FILTER=$filter" | tee -a "$ev/summary.txt"
run envoy-infra-go --config=natslive ${filter:+--test_filter=$filter} --test_timeout=1500 --test_env=TESTCONTAINERS_RYUK_DISABLED -- //packages/envoy/infra/gcp:gcp_test

"${bazel[@]}" shutdown
cat "$ev/summary.txt"
! grep -q 'EXIT=[1-9]' "$ev/summary.txt"
