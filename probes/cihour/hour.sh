#!/usr/bin/env bash
# Scratch, never merged (INFRA-9656). Runs hosted ci's build and test commands on the tree of #14384
# in /work/second, against CI's cache read-only, with the steps that hosted job 161026127892 had to
# run made to miss, and watches the machine.
# Usage: hour.sh NAME today|links HEAP JOBS pair|nopair [BUDGET_MB ['JVM OPTIONS' [selection|whole]]]
#   whole  every target (//...), nothing planted, no test: what such a build leaves in Bazel's heap
#   today  the tree with #14613; links  the same with #14591's patches/rules_go-action-memory.patch
set -uo pipefail
name=$1 arm=$2 heap=$3 jobs=$4 pair=$5 budget=${6:-7992} jvm=${7:-} targets=${8:-selection}
here=$(dirname "$(readlink -f "$0")")
root=$(git -C "$here" rev-parse --show-toplevel)
# test-path.sh puts refusing stand-ins for undeclared tools first; this script stands for a runner's step.
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
tree=/work/second work=/work/cache/ci-hour out=/work/cache/ci-hour/out
say() { printf 'HOUR %s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/summary.txt"; }
fail() { say "FAILED: $*"; exit 1; }
mkdir -p "$work/home" "$work/tmp" "$work/bin" "$out" || fail "no work directory"
# A copy: what this build downloads must not enter the archive that every Bazel Job shares.
cp -a /work/bazel-repository-cache "$work/repository-cache" || fail "no repository cache"
cat > "$work/stamp.py" <<'PY'
import datetime, sys
for line in sys.stdin:
    print(datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%f0Z"), line, end="", flush=True)
PY

say "$name arm=$arm heap=$heap jobs=$jobs pair=$pair; CPUs $(cut -d' ' -f1-2 /sys/fs/cgroup/cpu.max), memory $(< /sys/fs/cgroup/memory.max), $(grep -m1 'model name' /proc/cpuinfo)"
df -h /work | tail -1
[[ $(git -C "$tree" rev-parse HEAD) == f669d9e844a59255b8b6f5f75001144ccf0b2186 ]] || fail "wrong tree: $(git -C "$tree" rev-parse HEAD)"
git -C "$tree" apply "$here/coverage-14613.patch" || fail "14613 does not apply"
if [[ $arm == links || $arm == seeded ]]; then git -C "$tree" apply "$here/links-14591.patch" || fail "14591 does not apply"; fi
if [[ $arm == seeded ]]; then git -C "$tree" apply "$here/seeded-builds.patch" || fail "the seeded builds do not apply"; fi
git -C "$tree" diff --stat | cat

curl -fsSL -o "$work/bin/bazel" https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64 &&
  echo "bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa  $work/bin/bazel" | sha256sum -c --quiet &&
  chmod +x "$work/bin/bazel" || fail "no Bazel"

base=7d334d09c26e9a7463147b1e39da4fe2af38b20c
(cd "$root" && python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$work/change-base") || fail "no base snapshots"

sandbox=processwrapper-sandbox
if unshare --user --map-root-user true 2> /dev/null; then sandbox=linux-sandbox; fi
say "sandbox: $sandbox"
{
  echo "startup --host_jvm_args=-Xmx$heap"
  echo "startup --host_jvm_args=-Xlog:gc*,safepoint:file=$out/gc.log:time,uptime,level,tags:filecount=0"
  for word in $jvm; do echo "startup --host_jvm_args=$word"; done
  echo "common:ci --color=no"
  echo 'common:ci --repo_env=GOPROXY=https://proxy.golang.org|direct'
  echo "common --build_metadata=COMMIT_SHA=f669d9e844a59255b8b6f5f75001144ccf0b2186"
  echo "common --repository_cache=$work/repository-cache"
  echo "common --repo_contents_cache=$work/repo-contents"
  echo "common --remote_cache=grpc://127.0.0.1:18902"
  echo "common --remote_upload_local_results=true"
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
if [[ $targets == selection ]]; then
  python3 "$here/plant.py" 127.0.0.1:18901 "$here/digests.txt" > "$out/plant.log" 2>&1 || fail "$(tail -1 "$out/plant.log")"
fi

flags=(--config=ci --remote_download_minimal --nobuild_runfile_links --skip_incompatible_explicit_targets
  "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=pull-request --repo_env=REGISTRY_MODE=head
  "--repo_env=REGISTRY_BASE_SHA=$base" --repo_env=REGISTRY_HEAD_SHA=f669d9e844a59255b8b6f5f75001144ccf0b2186
  "--jobs=$jobs" --local_resources=cpu=4 "--local_resources=memory=$budget")
profile=(--noslim_profile --experimental_profile_include_target_label
  --experimental_collect_system_network_usage --experimental_collect_resource_estimation)
patterns=--target_pattern_file=$here/patterns.txt
if [[ $arm == seeded ]]; then
  # The patch deletes this target; Bazel would end the build with exit 1 for its name alone.
  grep -vx '//packages/envoy/scripts:forced_order_linked_tree' "$here/patterns.txt" > "$work/patterns.txt"
  patterns=--target_pattern_file=$work/patterns.txt
fi
userroot=$work/root
[[ $targets == selection ]] || patterns=//...
nested() { # <seconds> <log> <bazel argument>...
  local seconds=$1 log=$2
  shift 2
  (cd "$tree" && env -i PATH="$work/bin:/usr/local/bin:/usr/bin:/bin" HOME="$work/home" USER=runner \
    TMPDIR="$work/tmp" LEGION_BASE_SHA="$base" LEGION_BASE_KIND=pull-request LEGION_BASE_SNAPSHOTS="$work/change-base" \
    REGISTRY_MODE=head REGISTRY_BASE_SHA="$base" REGISTRY_HEAD_SHA=f669d9e844a59255b8b6f5f75001144ccf0b2186 \
    CI=true GITHUB_ACTIONS=true \
    timeout --kill-after=30s "$seconds" bazel --output_user_root="$userroot" "$@") 2>&1 |
    python3 "$work/stamp.py" > "$out/$log"
  return "${PIPESTATUS[0]}"
}

if [[ $arm == seeded ]]; then
  # As after main has stored the seeds: their results are in the cache, and nothing else is warmer than
  # in the base arm. So they are built in a Bazel root and with download caches that are deleted again.
  seeds=$(cd "$tree" && grep -rlE '^go_module_seed\(' --include=BUILD.bazel packages | while read -r file; do
    awk -v p="//${file%/BUILD.bazel}:" '/^go_module_seed\(/{f=1} f&&/name = /{gsub(/.*name = "|",?$/, ""); print p $0; f=0}' "$file"; done)
  [[ -n $seeds ]] || fail "the patch declares no seed"
  began=$(date +%s) userroot=$work/seedroot
  # shellcheck disable=SC2086
  nested 3600 seeds.log build "${flags[@]}" "--repository_cache=$work/seed-downloads" "--repo_contents_cache=$work/seed-contents" $seeds ||
    { tail -n 20 "$out/seeds.log"; fail "the seeds do not build"; }
  nested 60 seeds-end.log shutdown
  say "SEEDS built in $(($(date +%s) - began)) s before the clock: $(tr '\n' ' ' <<< "$seeds"); $(grep -E 'processes:' "$out/seeds.log" | cut -d' ' -f2-)"
  chmod -R u+w "$work/seedroot" "$work/seed-contents" 2> /dev/null
  rm -rf "$work/seedroot" "$work/seed-downloads" "$work/seed-contents"
  userroot=$work/root
fi

began=$(date +%s)
nested 900 info.log info --config=ci output_base
output_base=$(grep -o "$work/root/[0-9a-f]*" "$out/info.log" | tail -1)
[[ -n $output_base ]] || { tail -20 "$out/info.log"; fail "Bazel does not start"; }
sleep 86400 & planter=$!
if [[ $targets == selection ]]; then
  kill "$planter"
  python3 "$here/plant.py" 127.0.0.1:18901 "$here/digests.txt" 60 >> "$out/plant.log" 2>&1 & planter=$!
fi
python3 "$here/watch.py" "$out/watch.jsonl" 2 "$output_base" & watcher=$!
python3 "$here/cpu-split.py" sample "$out/cpu.jsonl" 2 & splitter=$!
beats() {
  local beat
  while sleep 60; do
    beat=$work/tmp/beat-$(date -u +%H%M%S).txt
    {
      tail -n 3 "$out/build.log"
      tail -n 2 "$out/test.log"
      tail -n 1 "$out/watch.jsonl"
      tail -n 1 "$out/plant.log"
      python3 "$here/peak.py" "$out/watch.jsonl" "$out/gc.log"
    } > "$beat" 2>&1
    /work/bin/rt-store put "$beat" "$name/beat/$(basename "$beat")"
    rm -f "$beat"
  done
}
beats > "$work/tmp/beats.log" 2>&1 & beating=$!
trap 'kill $planter $watcher $splitter $beating 2> /dev/null' EXIT

build=0 test=0 start=$(date +%s)
say "build starts (server up after $((start - began)) s)"
nested 9000 build.log build "${flags[@]}" "$patterns" --build_tag_filters=-manual \
  --build_event_json_file="$out/build.json" --execution_log_compact_file="$out/build-exec.binpb.zst" \
  "${profile[@]}" "--profile=$out/build-profile.gz" || build=$?
built=$(date +%s)
nested 600 heap-build.log info --config=ci used-heap-size-after-gc
say "HEAP after a full collection, after the build: $(tail -n 1 "$out/heap-build.log" | cut -d' ' -f2-)"
say "BUILD exit $build after $((built - start)) s: $(grep -E 'processes:|total action' "$out/build.log" | cut -d' ' -f2- | tr '\n' ' ')"
if [[ $build != 0 ]]; then
  grep -E 'ERROR|FATAL|error:' "$out/build.log" | cut -c30-430 | head -n 30
  tail -n 15 "$out/build.log" | cut -c30-430
  ((built - start > 300)) || fail "the build ended at its start"
fi
if [[ $targets == whole ]]; then
  say "TEST not run: this arm asks what a build of every target leaves in the heap"
else
  nested 4000 test.log test "${flags[@]}" "$patterns" --build_tests_only --test_tag_filters=-manual \
    --test_size_filters=small --test_timeout=60,300,900,4200 --experimental_ui_max_stdouterr_bytes=20000 \
    --build_event_json_file="$out/test.json" --execution_log_compact_file="$out/test-exec.binpb.zst" \
    "--profile=$out/test-profile.gz" || test=$?
  say "TEST exit $test after $(($(date +%s) - built)) s, $(($(date +%s) - start)) s in all: $(grep -E 'Executed [0-9]+ out of' "$out/test.log" | tail -1 | cut -d' ' -f2-)"
fi
nested 600 heap-tests.log info --config=ci used-heap-size-after-gc
say "HEAP after a full collection, after the tests: $(tail -n 1 "$out/heap-tests.log" | cut -d' ' -f2-)"

if [[ $pair == pair ]]; then
  kill "$watcher"
  python3 "$here/watch.py" "$out/pair-watch.jsonl" 0.25 "$output_base" & watcher=$!
  two=0
  before=$(grep -E '^(oom|oom_kill|max) ' /sys/fs/cgroup/memory.events | tr '\n' ' ')
  nested 1800 pair.log build "${flags[@]}" --modify_execution_info=GoLink=+no-remote-cache \
    --execution_log_compact_file="$out/pair-exec.binpb.zst" \
    //packages/envoy/infra/gcp:gcp_natslive_cluster_test_inner \
    //packages/envoy/infra/gcp:gcp_natslive_websocket_roll_test_inner || two=$?
  say "PAIR exit $two; memory events before: $before; after: $(grep -E '^(oom|oom_kill|max) ' /sys/fs/cgroup/memory.events | tr '\n' ' ')"
fi
kill "$planter" "$watcher" "$splitter" "$beating" 2> /dev/null
say "memory.peak $(cat /sys/fs/cgroup/memory.peak 2> /dev/null), events $(tr '\n' ' ' < /sys/fs/cgroup/memory.events)"
gzip -f "$out"/*.json "$out"/*.jsonl "$out"/*.log
for file in "$out"/*; do
  /work/bin/rt-store put "$file" "$name/$(basename "$file")" || say "not stored: $file"
done
say "stored: $(ls -s --block-size=M "$out" | tr '\n' ' ')"
[[ $build == 0 ]] || exit 1
