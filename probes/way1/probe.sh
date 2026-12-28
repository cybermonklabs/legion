#!/usr/bin/env bash
# Scratch, never merged (INFRA-9656). The vet of packages/envoy/internal/dispatch/api on the parent of the probe's
# commit, against CI's cache read-only: the tests of the composed routes inside the API: planted faults, the refusal, the cost.
# Usage: probe.sh NAME
set -uo pipefail
name=$1
here=$(dirname "$(readlink -f "$0")")
root=$(git -C "$here" rev-parse --show-toplevel)
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
work=/work/cache/way1 out=/work/cache/way1/out tree=/work/cache/way1/tree-after
say() { printf 'TWIN %s %s\n' "$(date -u +%FT%TZ)" "$*"; }
fail() { say "FAILED: $*"; exit 1; }
mkdir -p "$work/home" "$work/tmp" "$work/bin" "$out" || fail "no work directory"
cp -a /work/bazel-repository-cache "$work/repository-cache" || fail "no repository cache"
head=$(git -C "$root" rev-parse HEAD^)
git -C "$root" worktree add --quiet --detach "$work/tree-after" "$head" || fail "no worktree"
say "$name tree=$head; CPUs $(cut -d' ' -f1-2 /sys/fs/cgroup/cpu.max), memory $(< /sys/fs/cgroup/memory.max), $(grep -m1 'model name' /proc/cpuinfo)"
curl -fsSL -o "$work/bin/bazel" https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64 &&
  echo "bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa  $work/bin/bazel" | sha256sum -c --quiet &&
  chmod +x "$work/bin/bazel" || fail "no Bazel"
base=$head
(cd "$root" && python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$work/change-base") || fail "no base snapshots"
sandbox=processwrapper-sandbox
if unshare --user --map-root-user true 2> /dev/null; then sandbox=linux-sandbox; fi
{
  echo "startup --host_jvm_args=-Xmx6g"
  echo "common:ci --color=no"
  echo 'common:ci --repo_env=GOPROXY=https://proxy.golang.org|direct'
  echo "common --repository_cache=$work/repository-cache"
  echo "common --repo_contents_cache=$work/repo-contents"
  echo "common --remote_cache=grpc://127.0.0.1:18902"
  # The pod's daemon uploads nothing. What this pod ran is kept in the pod.
  echo "common --remote_upload_local_results=true"
  echo "common --disk_cache=$work/disk-cache"
  echo "common --remote_local_fallback"
  echo "common --incompatible_remote_local_fallback_for_remote_cache"
  echo "common --remote_timeout=120s"
  echo "common --remote_retries=3"
  echo "common --remote_retry_max_delay=1s"
  echo "common --experimental_circuit_breaker_strategy=failure"
  echo "common --experimental_remote_failure_rate_threshold=10"
  echo "common --experimental_remote_failure_window_interval=60s"
  echo "common --experimental_remote_min_call_count_to_compute_failure_rate=10"
  echo "common --remote_max_connections=1"
  echo "common --remote_max_concurrency_per_connection=100"
  echo "build --spawn_strategy=worker,$sandbox,local"
} > "$work/home/.bazelrc"
(exec 3<> /dev/tcp/127.0.0.1/18902) 2> /dev/null || fail "the pod has no cache daemon"
store() {
  local file
  for file in "$@"; do /work/bin/rt-store put "$file" "$name/$(basename "$file")" || say "not stored: $file"; done
}
beats() {
  local log
  while sleep 180; do
    log=$(ls -t "$out"/*.log 2> /dev/null | head -1)
    [[ -z $log ]] || printf 'TWIN beat %s %s: %s\n' "$(date -u +%T)" "$(basename "$log")" "$(tail -n 1 "$log" | cut -c1-200)"
  done
}
beats & beating=$!
trap 'kill $beating 2> /dev/null' EXIT

run() { # <case> <CPUs> <memory in MB> <target>...
  local which=$1 cpus=$2 memory=$3 status=0 started
  shift 3
  started=$(date +%s)
  (cd "$tree" && env -i PATH="$work/bin:/usr/local/bin:/usr/bin:/bin" HOME="$work/home" USER=runner \
    TMPDIR="$work/tmp" LEGION_BASE_SHA="$base" LEGION_BASE_KIND=pull-request LEGION_BASE_SNAPSHOTS="$work/change-base" \
    REGISTRY_MODE=head REGISTRY_BASE_SHA="$base" REGISTRY_HEAD_SHA="$head" CI=true GITHUB_ACTIONS=true \
    timeout --kill-after=30s 5400 bazel --output_user_root="$work/root-${tree##*-}" ${verb:-test} --keep_going --config=ci --remote_download_toplevel \
    --nobuild_runfile_links "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=pull-request --repo_env=REGISTRY_MODE=head \
    "--repo_env=REGISTRY_BASE_SHA=$base" "--repo_env=REGISTRY_HEAD_SHA=$head" --lockfile_mode=off \
    --jobs=64 "--local_resources=cpu=$cpus" "--local_resources=memory=$memory" --test_output=all --subcommands \
    ${extra:-} "--execution_log_compact_file=$out/$which-exec.binpb.zst" -- "$@") > "$out/$which.log" 2>&1 || status=$?
  say "$which: exit $status after $(($(date +%s) - started)) s: $(grep -E 'processes:|total action|Elapsed time|Critical' "$out/$which.log" | tr '\n' ' ')"
  # What the vet test or the compiler said of a planted file, each line once.
  grep -E '(route_inventory_test|register|outside_test).go:[ 0-9]' "$out/$which.log" | grep -vE '^(SUBCOMMAND|  *\(cd|.*-src )' | cut -c1-520 | sort -u | head -n 8 | sed "s/^/TWIN    $which said: /" 
  grep -E '^ERROR' "$out/$which.log" | cut -c1-260 | head -n 8 | sed "s/^/TWIN    $which: /"
  grep -qE 'Inconsistent filesystem|no such package|No test targets were found|is not visible from|failed; build aborted|Analysis of target' "$out/$which.log" && say "$which: UNKNOWN, Bazel did not load or analyze every target"
  gzip -kf "$out/$which.log"
  store "$out/$which.log.gz" "$out/$which-exec.binpb.zst"
  return 0
}
api=//packages/envoy/internal/dispatch/api
vets="//packages/envoy:go_vet_linux //packages/envoy:code_rules_vet //packages/envoy:go_vet_darwin"
dir=$tree/packages/envoy/internal/dispatch/api
clean() { git -C "$tree" checkout --quiet -- . && git -C "$tree" clean -fdq packages bazel || fail "no clean tree"; }
kinds() { python3 -I "$here/kinds.py" "$out/$1.log" | cut -c1-900 | sed "s/^/TWIN    $1 steps: /"; }
# In how many of the five variants the vet tests report a line of a file: each variant's report has its own heading.
variants() { # <case> <file>
  python3 -I - "$out/$1.log" "$2" <<'PY' | sed "s/^/TWIN    $1 variants: /"
import re, sys
at, found, seen = None, {}, set()
for line in open(sys.argv[1], errors="replace"):
    m = re.fullmatch(r"((?:host|darwin_arm64):[\w,]*):\n", line)
    t = re.match(r"=+ Test output for (//\S+?):?\s", line)
    if t: test = t[1]; at = None
    if m: at = (test, m[1]); seen.add(at)
    if at and re.search(re.escape(sys.argv[2]) + r":\d+", line): found[at] = line.strip()[-150:]
print(len(found), "of", len(seen) or "UNKNOWN", "variants with findings name", sys.argv[2])
for key, line in sorted(found.items()): print(key, line)
PY
}
# The test program itself, without a database: the walks fail before they need one if no server is handed over.
tests='^(TestEveryGoingWriteIsBoundOrExcluded|TestWriteRouteIndexCarriesEveryRouteTheTableHas|TestEveryCreateStoresItsNode|TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen|TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends|TestV2RouteTour|TestV2RouteTourRefusalsAreListedOnTheirOperations|TestV2Refusals|TestEveryResolvingIDRouteAnswersTheNotFoundItNames|TestEveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken|TestTheV1ConditionalReadsAnswerAnETagAndA304|TestASlugPathOfItsOwnKindReachesItsDocument|TestASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne|TestTheStoreAddsNoReachAndNoReadChangesShape|TestTheV2GoingTableIsTheSuccessorsOfTheV1Table)$'
program() { # <case> <-test.list|-test.run> <pattern>
  local path execroot status=0
  verb="cquery --output=files" run "file-$1" 16 40000 $api:api_test_inner
  path=$(grep -E "^bazel-out/.*/api_test_inner$" "$out/file-$1.log" | head -n 1)
  execroot=$(ls -d "$work/root-after"/*/execroot/_main | head -n 1)
  [[ -n $path && -x $execroot/$path ]] || { say "$1: UNKNOWN, no program at $execroot/$path"; return; }
  (cd "$dir" && env -i PATH=/usr/bin:/bin HOME="$work/home" TMPDIR="$work/tmp" timeout 600 "$execroot/$path" "$2" "$3" -test.v) > "$out/$1.txt" 2>&1 || status=$?
  say "$1: exit $status, $(grep -cE '^(Test|Benchmark|Fuzz|Example)' "$out/$1.txt") names, $(grep -cE '^--- PASS' "$out/$1.txt") pass, $(grep -cE '^--- FAIL' "$out/$1.txt") fail, $(grep -cE 'no composer is registered' "$out/$1.txt") say that no composer is registered"
  store "$out/$1.txt"
}
# 1. The clean tree. 2. An edit of the API library.
run clean 16 40000 $vets; verb=build run clean-build 16 40000 $api:api_test $api:api_test_inner
program names -test.list .
run no-database 16 40000 $api:api_no_database_test
grep -E '^--- (PASS|FAIL): (TestEveryGoingWriteIsBoundOrExcluded|TestWriteRouteIndex)|^//.*(PASSED|FAILED)' "$out/no-database.log" | sed "s/^/TWIN    no-database: /"
printf '\n// ProbeOne is planted.\nfunc ProbeOne() int { return 1 }\n' >> "$dir/module_routes.go"
run edit-vets 16 40000 $vets; kinds edit-vets
# 3. A fault in an inside test, and one in the registering library.
clean; printf '\nfunc TestPlantedFault(t *testing.T) { t.Logf("%%d", "planted") }\n' >> "$dir/route_inventory_test.go"
run fault-inside 16 40000 $vets; variants fault-inside route_inventory_test.go
clean; printf '\nfunc planted(t testing.TB) { t.Logf("%%d", "planted") }\n' >> "$dir/composedtest/register/register.go"
run fault-register 16 40000 $vets; variants fault-register register.go
# 4. A function in the outside file is refused.
clean; printf '\nfunc planted() {}\n' >> "$dir/outside_test.go"
run fault-outside 16 40000 $vets
# 5. Without the import the tests fail.
clean; printf 'package api_test\n' > "$dir/outside_test.go"
verb=build run unregistered-build 16 40000 $api:api_test_inner
program unregistered -test.run "$tests"
say "memory.peak $(cat /sys/fs/cgroup/memory.peak 2> /dev/null), events $(tr '\n' ' ' < /sys/fs/cgroup/memory.events)"
say end
# A test that fails shows its log.
exit 1
