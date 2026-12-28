#!/usr/bin/env bash
# Scratch, never merged (INFRA-9656). The vet of packages/envoy/internal/dispatch/api on the parent of the probe's
# commit (arm "before") and with a.patch (arm "after"), against CI's cache read-only: what the vet tests read, times
# after an edit, and planted mistakes. Stores each build's log, execution log and what the vet test said.
# Usage: probe.sh NAME
set -uo pipefail
name=$1
here=$(dirname "$(readlink -f "$0")")
root=$(git -C "$here" rev-parse --show-toplevel)
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
work=/work/cache/way1 out=/work/cache/way1/out tree=/work/cache/way1/tree-before
say() { printf 'TWIN %s %s\n' "$(date -u +%FT%TZ)" "$*"; }
fail() { say "FAILED: $*"; exit 1; }
mkdir -p "$work/home" "$work/tmp" "$work/bin" "$out" || fail "no work directory"
cp -a /work/bazel-repository-cache "$work/repository-cache" || fail "no repository cache"
head=$(git -C "$root" rev-parse HEAD^)
for arm in before after; do git -C "$root" worktree add --quiet --detach "$work/tree-$arm" "$head" || fail "no worktree"; done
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
  grep -E '[Pp]lant|misplaced compiler directive|only allowed in Go files|go:embed requires import|dentityCacheOff|import cycle|dependency cycle|does not vet' "$out/$which.log" | grep -vE '^(INFO|TWIN|ERROR|  *\(cd|.*-src |SUBCOMMAND|.*Analyzing)' | cut -c1-230 | sort | uniq -c | head -n 60 | sed "s/^/TWIN    $which: /"
  grep -E '^ERROR' "$out/$which.log" | cut -c1-260 | head -n 8 | sed "s/^/TWIN    $which: /"
  grep -qE 'Inconsistent filesystem|no such package|No test targets were found|is not visible from|failed; build aborted|Analysis of target' "$out/$which.log" && say "$which: UNKNOWN, Bazel did not load or analyze every target"
  gzip -kf "$out/$which.log"
  store "$out/$which.log.gz" "$out/$which-exec.binpb.zst"
  return 0
}
# Each arm has a tree and a Bazel server of its own: a server that has seen a package's directory fails when the directory goes.
prepare() { # <before|after> <plant or none> [text]: a clean tree of that arm, with the scratch vet test, and the plant
  tree=$work/tree-$1
  git -C "$tree" checkout --quiet -- . && git -C "$tree" clean -fdq packages bazel || fail "no clean tree"
  local read='"//packages/envoy/internal/dispatch/api:vet_inputs"'
  if [[ $1 == after ]]; then git -C "$tree" apply "$here/a.patch" || fail "a.patch does not apply"; read='"//packages/envoy/internal/dispatch/api:vet_findings", "//packages/envoy/internal/dispatch/api/integration:vet_inputs"'; fi
  { echo 'load("//bazel/go:vet.bzl", "go_vet_test")'; cat "$tree/packages/envoy/BUILD.bazel"; sed "s|@READ@|$read|" "$here/targets.txt"; } > "$work/tmp/BUILD" && cp "$work/tmp/BUILD" "$tree/packages/envoy/BUILD.bazel"
  if [[ $2 != none ]]; then python3 "$here/plant.py" "$tree" "$2" "${3:-}" || fail "plant $2"; fi
}
steps() { # <case>: the steps that ran, by kind and by what they are for
  python3 "$here/steps.py" "$out/$1.log" | sed "s/^/TWIN    $1: /"
}
probe=//packages/envoy:probe_api
api=//packages/envoy/internal/dispatch/api
vets="//packages/envoy:go_vet_linux //packages/envoy:code_rules_vet //packages/envoy:go_vet_darwin"
twin() { sed "s/^/TWIN    $1: /"; }

# 1. The clean tree: both arms load, build and pass.
for arm in before after; do prepare $arm none; run "$arm-clean" 16 30000 $probe; done

# 2. The test names that Bazel's own programs list. .bazelrc makes no bazel-out link, so the path starts at the execution root.
names() { # <file> <target>
  local path execroot
  verb=build run "list-$1" 16 30000 "$2"
  verb="cquery --output=files" run "file-$1" 16 30000 "$2"
  path=$(grep -E "^bazel-out/.*/${2##*:}$" "$out/file-$1.log" | head -n 1)
  execroot=$(ls -d "$work/root-${tree##*-}"/*/execroot/_main | head -n 1)
  [[ -n $path && -x $execroot/$path ]] || say "UNKNOWN: no program for $2: $execroot/$path"
  (cd "$work/tmp" && env -i PATH=/usr/bin:/bin HOME="$work/home" TMPDIR="$work/tmp" "$execroot/$path" -test.list . ) > "$out/$1.names" 2> "$out/$1.names-err" || { say "list of $1: exit $?"; head -n 5 "$out/$1.names-err"; }
}
prepare before none; names before-api $api:api_test_inner
prepare after none; names after-api $api:api_test_inner; names after-integration $api/integration:integration_test_inner
python3 "$here/names.py" "$out/before-api.names" "$out/after-api.names" "$out/after-integration.names" | twin names
store "$out"/*.names "$out"/*.names-err

# 2b. The pairs of file and setting that a lint looks at whose findings the vet test reads. The control takes one file out of one list.
for arm in before after; do
  prepare $arm none
  verb=aquery run "$arm-read" 8 20000 "mnemonic('CollectNogoFindings', $probe)"
  verb=aquery run "$arm-lints" 8 20000 "outputs('.*/internal/dispatch/api/.*_nogo', mnemonic('RunNogo', deps($probe)))"
done
python3 "$here/pairs.py" "$tree" "$out/before" "$out/after" | twin "pairs"
sed 's|packages/envoy/internal/dispatch/api/integration/identity_cache_test.go||g' "$out/after-lints.log" > "$out/control-lints.log"; cp "$out/after-read.log" "$out/control-read.log"
python3 "$here/pairs.py" "$tree" "$out/before" "$out/control" | twin "pairs, control"

# 3. The mistakes that are still open. `lint` makes a directory, so it comes last (see prepare).
for plant in compiler-lines types-internal types-external export-real cycle helper unlisted lint; do
  for arm in before after; do prepare $arm $plant; run "$arm-$plant" 16 30000 $probe > "$out/$arm-$plant.said"; cat "$out/$arm-$plant.said"; done
  python3 "$here/found.py" "$out/before-$plant.log" "$out/after-$plant.log" | twin "found $plant"
  # What the vet no longer says, a test program of api says: the plain file, and those that a plain Linux build takes.
  if [[ $plant == compiler-lines ]]; then
    prepare after $plant; verb=build run after-compiler-tests 16 30000 $api:api_issue_list_filters_test_inner $api/integration:integration_test_inner
    grep -E 'plant_.*(misplaced|only allowed|requires import)' "$out/after-compiler-tests.log" | sort -u | cut -c1-220 | twin compiler-tests
  fi
done
say "memory.peak $(cat /sys/fs/cgroup/memory.peak 2> /dev/null), events $(tr '\n' ' ' < /sys/fs/cgroup/memory.events)"
say end
# A test that fails shows its log.
exit 1
