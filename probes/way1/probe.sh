#!/usr/bin/env bash
# Scratch, never merged (INFRA-9656). The vet of packages/envoy/internal/dispatch/api on the parent of the probe's
# commit, against CI's cache read-only: which build vets the three outside test files, and what that costs.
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
  grep -E 'route_inventory_test.go:|zz_outside_test.go|is no source of|vets only files' "$out/$which.log" | grep -vE '^(SUBCOMMAND|  *\(cd|.*-src )' | cut -c1-520 | sort -u | head -n 8 | sed "s/^/TWIN    $which said: /" 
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
# The compiles and lints of the API's test files, by target: a library's own steps are left out.
steps() {
  python3 -I - "$out/$1.log" <<'PY' | sed "s/^/TWIN    $1 steps: /"
import collections, re, sys
text = open(sys.argv[1], errors="replace").read()
found = re.findall(r"SUBCOMMAND: # (//packages/envoy/internal/dispatch/api:\S+) \[action '([^']*)', configuration: (\w+)", text)
count = collections.Counter((t, a.split(" ")[0], c[:8]) for t, a, c in found)
print(len(re.findall("SUBCOMMAND: ", text)), "steps in all,", len(found), "of the API package")
for (t, a, c), n in sorted(count.items()): print(n, a, t, c)
PY
}
# 1. The clean tree passes. 2. After an edit of the library, which targets compile and lint the test files.
run clean 16 40000 $vets; verb=build run clean-build 16 40000 $api:api_test
printf '\n// ProbeOne is planted.\nfunc ProbeOne() int { return 1 }\n' >> "$dir/module_routes.go"
run edit-vets 16 40000 $vets; steps edit-vets
verb=build run edit-build 16 40000 $api:api_test; steps edit-build
# 3. A lint fault in a named file: the build of api_test finds it, the vet tests do not read it.
clean
printf '\nfunc TestPlantedFault(t *testing.T) { t.Logf("%%d", "planted") }\n' >> "$dir/route_inventory_test.go"
verb=build run fault-build 16 40000 $api:api_test; run fault-vets 16 40000 $vets
# 4. An outside file that is not named is refused, in each vet.
clean
printf 'package api_test\n\nimport "testing"\n\nfunc TestPlantedOutside(t *testing.T) {}\n' > "$dir/zz_outside_test.go"
run unnamed-vets 16 40000 $vets
# 5. A name without a file fails.
clean
git -C "$tree" mv packages/envoy/internal/dispatch/api/going_writes_test.go packages/envoy/internal/dispatch/api/renamed_writes_test.go
run stale-name 16 40000 //packages/envoy:go_vet_linux
say "memory.peak $(cat /sys/fs/cgroup/memory.peak 2> /dev/null), events $(tr '\n' ' ' < /sys/fs/cgroup/memory.events)"
say end
# A test that fails shows its log.
exit 1
