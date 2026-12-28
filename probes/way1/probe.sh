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
  grep -E '(route_inventory_hooks_test|register|outside_test).go:[ 0-9]' "$out/$which.log" | grep -vE '^(SUBCOMMAND|  *\(cd|.*-src )' | cut -c1-520 | sort -u | head -n 8 | sed "s/^/TWIN    $which said: /" 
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
# The names a test program lists, built as Bazel builds it by default.
list() { # <before|after> <label> <case>
  local path execroot status=0 old=$tree
  tree=$work/tree-$1
  verb=build run "$3-build" 16 40000 "$2"
  verb="cquery --output=files" run "$3-file" 16 40000 "$2"
  path=$(grep -E "^bazel-out/.*/${2##*:}$" "$out/$3-file.log" | head -n 1)
  execroot=$(ls -d "$work/root-$1"/*/execroot/_main | head -n 1)
  if [[ -n $path && -x $execroot/$path ]]; then
    (cd "$tree/packages/envoy/internal/dispatch/api" && env -i PATH=/usr/bin:/bin HOME="$work/home" TMPDIR="$work/tmp" timeout 600 "$execroot/$path" -test.list .) > "$out/$3.txt" 2>&1 || status=$?
    say "$3: exit $status, $(grep -cE '^(Test|Benchmark|Fuzz|Example)' "$out/$3.txt") names"
    store "$out/$3.txt"
  else say "$3: UNKNOWN, no program at $execroot/$path"; fi
  tree=$old
}
before_commit=ec1e1a756d5d3fadcea3166860fc7f54ab422420
git -C "$root" cat-file -e "$before_commit^{commit}" 2> /dev/null || git -C "$root" fetch --quiet origin "$before_commit" || fail "no commit to compare with"
git -C "$root" worktree add --quiet --detach "$work/tree-before" "$before_commit" || fail "no worktree"
sets="//packages/envoy:go_vet_darwin_tag_sets //packages/envoy:code_rules_vet_tag_sets"
passed() { grep -E '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)' "$out/$1.log" | sort -u | sed "s/^/TWIN    $1: /"; }
logf='\nfunc TestPlantedFault(t *testing.T) { t.Logf("%%d", "planted") }\n'
if [[ $name == *-lists ]]; then
list after $api:api_test_inner after-race
list after $api:api_issue_list_filters_test_inner after-plain
list after $api/integration:integration_test_inner after-integration
list before $api:api_test_inner before-race
list before $api:api_issue_list_filters_test_inner before-plain
names() { python3 -I - "$out" "$1" <<'PY' | sed 's/^/TWIN    /'
import re, sys, collections
o, k = sys.argv[1:]
r = lambda n: [l.strip() for l in open(f"{o}/{n}.txt", errors="replace") if re.fullmatch(r"(Test|Fuzz|Example|Benchmark)\w*", l.strip())]
b, a, i = r("before-" + k), r("after-" + k), r("after-integration")
for what, x in (("all", a + i), ("control, without the integration program", a)):
    print(f"names {k}, {what}: {len(b)} before, {len(x)} after; lost {len(set(b)-set(x))} {sorted(set(b)-set(x))[:30]}; new {sorted(set(x)-set(b))[:10]}; twice {[n for n,c in collections.Counter(x).items() if c>1][:10]}")
want = ["TestV2RouteTour", "TestV2RouteTourRefusalsAreListedOnTheirOperations", "TestV2Refusals", "TestEveryResolvingIDRouteAnswersTheNotFoundItNames"]
print("the four:", {w: (w in b, w in a) for w in want}, "" if b and a and i else "UNKNOWN: a program listed nothing")
PY
}
names race; names plain
elif [[ $name == *-prior ]]; then
# The same fault on main, without the change.
tree=$work/tree-before dir=$tree/packages/envoy/internal/dispatch/api
printf "$logf" >> "$dir/route_inventory_hooks_test.go"
run prior-hooks 16 40000 $vets $sets; passed prior-hooks; variants prior-hooks route_inventory_hooks_test.go
else
run clean 16 40000 $vets $sets //:gazelle_test //packages/envoy/checks/subject-order:subject_order_test //packages/envoy/checks/subject-order:subject_order_testhooks_test; passed clean; kinds clean
grep -hoE '^(host|darwin_arm64):[A-Za-z0-9_,]*:$' "$out/clean.log" | sort | uniq -c | sed 's/^/TWIN    variant /'
printf '\nfunc planted() {}\n' >> "$dir/outside_test.go"
run fault-outside 16 40000 $vets $sets; passed fault-outside; variants fault-outside outside_test.go
clean; printf '\nfunc planted(t testing.TB) { t.Logf("%%d", "planted") }\n' >> "$dir/composedtest/register/register.go"
run fault-register 16 40000 $vets $sets; passed fault-register; variants fault-register register.go
clean; printf "$logf" >> "$dir/route_inventory_hooks_test.go"
run fault-hooks 16 40000 $vets $sets; passed fault-hooks; variants fault-hooks route_inventory_hooks_test.go
fi
say "memory.peak $(cat /sys/fs/cgroup/memory.peak 2> /dev/null), events $(tr '\n' ' ' < /sys/fs/cgroup/memory.events)"
say end
# A test that fails shows its log.
exit 1
