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
work=/work/cache/vetapi out=/work/cache/vetapi/out tree=/work/cache/vetapi/tree
say() { printf 'TWIN %s %s\n' "$(date -u +%FT%TZ)" "$*"; }
fail() { say "FAILED: $*"; exit 1; }
mkdir -p "$work/home" "$work/tmp" "$work/bin" "$out" || fail "no work directory"
cp -a /work/bazel-repository-cache "$work/repository-cache" || fail "no repository cache"
head=$(git -C "$root" rev-parse HEAD^)
git -C "$root" worktree add --quiet --detach "$tree" "$head" || fail "no worktree"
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

run() { # <case> <CPUs> <memory in MB> <target>
  local which=$1 cpus=$2 memory=$3 target=$4 status=0 started
  started=$(date +%s)
  (cd "$tree" && env -i PATH="$work/bin:/usr/local/bin:/usr/bin:/bin" HOME="$work/home" USER=runner \
    TMPDIR="$work/tmp" LEGION_BASE_SHA="$base" LEGION_BASE_KIND=pull-request LEGION_BASE_SNAPSHOTS="$work/change-base" \
    REGISTRY_MODE=head REGISTRY_BASE_SHA="$base" REGISTRY_HEAD_SHA="$head" CI=true GITHUB_ACTIONS=true \
    timeout --kill-after=30s 5400 bazel --output_user_root="$work/root" ${verb:-test} --keep_going --config=ci --remote_download_toplevel \
    --nobuild_runfile_links "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=pull-request --repo_env=REGISTRY_MODE=head \
    "--repo_env=REGISTRY_BASE_SHA=$base" "--repo_env=REGISTRY_HEAD_SHA=$head" --lockfile_mode=off \
    --jobs=64 "--local_resources=cpu=$cpus" "--local_resources=memory=$memory" --test_output=all --subcommands \
    "$target" "--execution_log_compact_file=$out/$which-exec.binpb.zst") > "$out/$which.log" 2>&1 || status=$?
  say "$which: exit $status after $(($(date +%s) - started)) s: $(grep -E 'processes:|total action|Elapsed time|Critical' "$out/$which.log" | tr '\n' ' ')"
  # What the vet test or the compiler said of a planted file, each line once.
  grep -E '[Pp]lant|dentityCacheOff|import cycle|dependency cycle|vet reads' "$out/$which.log" | grep -vE '^(INFO|TWIN|ERROR|  *\(cd|.*-src |SUBCOMMAND|.*Analyzing)' | cut -c1-230 | sort | uniq -c | head -n 60 | sed "s/^/TWIN    $which: /"
  grep -E '^ERROR' "$out/$which.log" | cut -c1-260 | head -n 8 | sed "s/^/TWIN    $which: /"
  gzip -kf "$out/$which.log"
  store "$out/$which.log.gz" "$out/$which-exec.binpb.zst"
  return 0
}
prepare() { # <before|after> <plant or none> [text]: a clean tree of that arm, with the scratch vet test, and the plant
  git -C "$tree" checkout --quiet -- . && git -C "$tree" clean -fdq packages bazel || fail "no clean tree"
  local read=vet_inputs
  if [[ $1 == after ]]; then git -C "$tree" apply "$here/a.patch" || fail "a.patch does not apply"; read=vet_findings; fi
  { echo 'load("//bazel/go:vet.bzl", "go_vet_test")'; cat "$tree/packages/envoy/BUILD.bazel"; sed "s/@READ@/$read/" "$here/targets.txt"; } > "$work/tmp/BUILD" && cp "$work/tmp/BUILD" "$tree/packages/envoy/BUILD.bazel"
  if [[ $2 != none ]]; then python3 "$here/plant.py" "$tree" "$2" "${3:-}" || fail "plant $2"; fi
}
steps() { # <case>: the steps that ran, by kind and by what they are for
  python3 "$here/steps.py" "$out/$1.log" | sed "s/^/TWIN    $1: /"
}
probe=//packages/envoy:probe_api
# What the three vet tests of the module read, by analysis alone.
for arm in before after; do
  prepare $arm none
  verb=aquery run "$arm-reads" 8 20000 'mnemonic("CollectNogoFindings", //packages/envoy:go_vet_linux + //packages/envoy:code_rules_vet + //packages/envoy:go_vet_darwin)'
done
python3 "$here/reads.py" "$out/before-reads.log" "$out/after-reads.log" | sed 's/^/TWIN    reads: /'
for arm in before after; do prepare $arm none; run "$arm-clean" 8 20000 $probe; done
# As ci's machine: 4 CPUs, half of 16 GB. The arms take turns, and each edit has a text of its own.
for turn in 1 2 3; do
  for arm in before after; do prepare $arm edit-test "$arm $turn"; run "$arm-edit-test-$turn" 4 8000 $probe; steps "$arm-edit-test-$turn"; done
done
for turn in 1 2; do
  for arm in before after; do prepare $arm edit-library "$arm $turn"; run "$arm-edit-library-$turn" 4 8000 $probe; steps "$arm-edit-library-$turn"; done
done
for plant in findings types-internal types-external export export-real compiler cycle helper unlisted later; do
  for arm in before after; do prepare $arm $plant; run "$arm-$plant" 8 20000 $probe; done
done
# The small target of ci that builds the tests of api still finds what only the compiler does.
prepare after compiler-plain
run after-compiler-plain 8 20000 $probe
verb=build run after-compiler-plain-test 8 20000 //packages/envoy/internal/dispatch/api:api_issue_list_filters_test_inner
say "memory.peak $(cat /sys/fs/cgroup/memory.peak 2> /dev/null), events $(tr '\n' ' ' < /sys/fs/cgroup/memory.events)"
say end
# A test that fails shows its log.
exit 1
