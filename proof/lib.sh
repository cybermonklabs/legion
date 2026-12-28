# shellcheck shell=bash
# Sourced by measure.sh and pair.sh. $out holds what the run keeps, $work the rest.
out=/work/large-out work=${RUNNER_TEMP:?}/large
mkdir -p "$out" "$work/bin"
api=packages/envoy/internal/dispatch/api
root=$PWD
curl -fsSL --retry 5 -o "$work/bazel-real" https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64
echo "bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa  $work/bazel-real" | sha256sum -c --quiet || exit 1
chmod +x "$work/bazel-real"
echo "common --repository_cache=$work/repos" > "$work/rc"
pin=()
bazel() { "${pin[@]}" "$work/bazel-real" --output_user_root="$work/our" --bazelrc="$work/rc" --host_jvm_args=-Xmx4g "$@"; }
ci=(--config=ci --config=test-env --config=ci-test-env --nobuild_runfile_links --skip_incompatible_explicit_targets
  --build_tag_filters=-manual --curses=no --color=no --show_progress_rate_limit=30)
note() { printf '%s %s\n' "$(date -u +%T)" "$*" | tee -a "$out/notes.txt"; }

# watched <name> <bazel arguments>: one build with the sampler beside it.
watched() {
  local name=$1 dir=$out/$1 status=0 started sampler
  shift
  mkdir -p "$dir"
  python3 "$root/proof/sampler.py" "$dir/processes.jsonl" "$dir/timeline.tsv" &
  sampler=$!
  started=$EPOCHREALTIME
  bazel "$@" > "$dir/build.log" 2>&1 || status=$?
  note "$name exit $status seconds $(((${EPOCHREALTIME/./} - ${started/./}) / 1000000)) $(grep -E '^INFO: [0-9]+ process' "$dir/build.log" | tail -1)"
  kill "$sampler"
  wait "$sampler"
  grep -E 'ERROR|FAILED|OutOfMemory|Killed|signal: killed' "$dir/build.log" | cut -c1-300 | head -8
  return "$status"
}

four_cpus() {
  python3 - <<'P'
import os
cpus = sorted(os.sched_getaffinity(0))
picked = []
for cpu in cpus:
    with open(f"/sys/devices/system/cpu/cpu{cpu}/topology/thread_siblings_list") as f:
        text = f.read().strip()
    pair = [int(x) for x in text.replace("-", ",").split(",")]
    if cpu not in picked and all(p in cpus for p in pair):
        picked += pair
    if len(picked) >= 4:
        break
print(",".join(map(str, picked[:4] if len(picked) >= 4 else cpus[:4])))
P
}

select_api() { # every rule of packages/envoy that a change of api reaches
  bazel query --curses=no --keep_going "kind('rule', rdeps(//packages/envoy/..., //$api:api))" 2> "$out/query.log" | grep '^//' | sort > "$out/selection.txt"
  note "selection $(wc -l < "$out/selection.txt") rules"
  (($(wc -l < "$out/selection.txt") > 50)) || { tail -5 "$out/query.log"; exit 1; }
}
oom_kills() { awk '$1 == "oom_kill" { print $2 }' /sys/fs/cgroup/memory.events; }
note "commit $(git rev-parse HEAD) cpus $(nproc) $(sed -n 's/^model name[^:]*: //p' /proc/cpuinfo | head -1) memory.max $(cat /sys/fs/cgroup/memory.max) kernel $(uname -r)"
