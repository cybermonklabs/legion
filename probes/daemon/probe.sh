#!/usr/bin/env bash
# Scratch, never merged (INFRA-9656). The vet of packages/daemon/internal/daemon on the parent of this commit.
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

pkg=//packages/daemon/internal/daemon dir=$tree/packages/daemon/internal/daemon
vets="//packages/daemon:go_vet_e2e //packages/daemon:go_vet_darwin"
programs="$pkg:daemon_test_inner $pkg:rig_binary"
call() { # <verb> <argument>...: Bazel in the changed tree, as ci sets it
  local verb=$1; shift
  (cd "$tree" && env -i PATH="$work/bin:/usr/local/bin:/usr/bin:/bin" HOME="$work/home" USER=runner \
    TMPDIR="$work/tmp" LEGION_BASE_SHA="$base" LEGION_BASE_KIND=pull-request LEGION_BASE_SNAPSHOTS="$work/change-base" \
    REGISTRY_MODE=head REGISTRY_BASE_SHA="$base" REGISTRY_HEAD_SHA="$head" CI=true GITHUB_ACTIONS=true \
    timeout --kill-after=30s 5400 bazel --output_user_root="$work/root" "$verb" --config=ci \
    "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=pull-request --repo_env=REGISTRY_MODE=head \
    "--repo_env=REGISTRY_BASE_SHA=$base" "--repo_env=REGISTRY_HEAD_SHA=$head" --lockfile_mode=off "$@")
}
run() { # <case> <test|build> <target>...
  local which=$1 verb=$2 status=0 started
  shift 2
  started=$(date +%s)
  call "$verb" --keep_going --remote_download_toplevel --nobuild_runfile_links --jobs=64 --local_resources=cpu=16 --local_resources=memory=40000 \
    --test_output=all --subcommands -- "$@" > "$out/$which.log" 2>&1 || status=$?
  say "$which: exit $status after $(($(date +%s) - started)) s: $(grep -E 'processes:|total action|Elapsed time|Critical' "$out/$which.log" | tr '\n' ' ')"
  # What the vet test or the compiler said of a planted file, each line once.
  grep -E '(_test|outbox)\.go:[ 0-9]|vets only files|go:embed' "$out/$which.log" | grep -vE '^(SUBCOMMAND|  *\(cd|.*-src )' | cut -c1-420 | sort | uniq -c | head -n 14 | sed "s/^/TWIN    $which said: /"
  grep -E '^ERROR' "$out/$which.log" | cut -c1-260 | head -n 8 | sed "s/^/TWIN    $which: /"
  grep -E '^//\S+ +.*(PASSED|FAILED|NO STATUS)' "$out/$which.log" | sort -u | sed "s/^/TWIN    $which: /"
  grep -qE 'Inconsistent filesystem|no such package|No test targets were found|is not visible from|failed; build aborted|Analysis of target' "$out/$which.log" && say "$which: UNKNOWN, Bazel did not load or analyze every target"
  gzip -kf "$out/$which.log"
  store "$out/$which.log.gz"
  python3 -I - "$out/$which.log" <<'PY' | sed "s/^/TWIN    $which steps: /"
import collections, re, sys
s = open(sys.argv[1], errors="replace").read()
steps = re.findall(r"SUBCOMMAND: # (//\S+) \[action '([^\n]*?)'[^\n]*?mnemonic: (\w+)", s)
print(len(steps) or "UNKNOWN: no step", "steps, by kind:", dict(collections.Counter(m for _, _, m in steps)))
for (t, m), n in sorted(collections.Counter((t.split(":")[1], m) for t, _, m in steps if "internal/daemon:" in t).items()): print("  ", n, t, m)
PY
  return 0
}
# In how many of the variants the vet tests report a line of a file: each variant's report has its own heading.
variants() { # <case> <file>
  python3 -I - "$out/$1.log" "$2" <<'PY' | sed "s/^/TWIN    $1 variants: /"
import re, sys
at, found, seen, test = None, {}, set(), None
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
clean() { git -C "$tree" checkout --quiet -- . && git -C "$tree" clean -fdq packages bazel || fail "no clean tree"; }
append() { [[ -f $dir/$1 ]] || fail "no $1"; printf '\n%s\n' "$2" >> "$dir/$1"; }
plain=outbox_test.go e2e=rig_daemon_live_test.go other=omphome_other_test.go
[[ -f $dir/$plain ]] || plain=$(cd "$dir" && grep -LE '^//go:build' ./*_test.go | head -n 1 | cut -c3-)
say "files: $plain (no tag), $e2e ($(head -n 1 "$dir/$e2e")), $other ($(head -n 1 "$dir/$other"))"

# 1. The clean tree: both vets with their tag checks, Gazelle's check, and the two test programs.
run clean test $vets //packages/daemon:go_vet_darwin_tag_sets
run gazelle test //:gazelle_test
run programs build $programs
# 2. Which changed files reach the vets, by Bazel's graph; the last one must reach none.
for file in $pkg:$plain $pkg:$e2e $pkg:$other $pkg:outbox.go //packages/envoy/internal/dispatch/api:module_routes.go; do
  for vet in $vets; do
    path=$(call query --output=label "somepath($vet, $file)" 2> "$out/query.err") || say "query of $file: UNKNOWN: $(grep ERROR "$out/query.err" | head -n 1 | cut -c1-300)"
    say "somepath $vet $file: $([[ -n $path ]] && wc -l <<< "$path" || echo 0) labels"
  done
done
# 3. A finding in each kind of test file. The vet tests must name each.
append $plain 'func TestPlantedPlain(t *testing.T) { t.Logf("%d", "planted") }'
append $e2e 'func TestPlantedLive(t *testing.T) { t.Logf("%d", "planted") }'
append $other 'func TestPlantedOther(t *testing.T) { t.Logf("%d", "planted") }'
run finding test $vets
for file in $plain $e2e $other; do variants finding $file; done
# 4. What only the compiler finds, in the two kinds that the Linux programs build: the vets pass, the programs do not build.
clean
append $plain $'//go:embed planted.txt\nvar plantedPlain string'
run compiler-plain-vets test $vets
run compiler-plain-programs build $programs
clean
append $e2e $'//go:embed planted.txt\nvar plantedLive string'
run compiler-live-vets test $vets
run compiler-live-program build $pkg:rig_binary
# 5. The same in a file that no Linux program builds: the darwin vet must refuse it.
clean
append $other $'//go:embed planted.txt\nvar plantedOther string'
run compiler-other-vets test $vets
# 6. A test file outside the package is refused.
clean
printf 'package daemon_test\n\nimport "testing"\n\nfunc TestPlantedOutside(t *testing.T) {}\n' > "$dir/planted_outside_test.go"
run outside test $vets
say "memory.peak $(cat /sys/fs/cgroup/memory.peak 2> /dev/null), events $(tr '\n' ' ' < /sys/fs/cgroup/memory.events)"
say end
# A test that fails shows its log.
exit 1
