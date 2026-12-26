#!/usr/bin/env bash
# Scratch probe, never merged: wall time of cistore_test unrecorded, recorded, and recorded under
# strace, on one machine, each run alone.
set -euo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
cistore=//packages/envoy/internal/cistore:cistore_test
labels=("$cistore" "${cistore}_shard_2" "${cistore}_shard_3" "${cistore}_shard_4")

bazel build --config=ci //bazel/tools:prepush_strace 2>&1 | tail -5 || true
strace=$(find -L "$(bazel info --config=ci execution_root 2>/dev/null)" -path '*prepush-strace/bin/strace' -type f 2>/dev/null | head -1)
echo "PROBE strace $strace"
flags="-f -qq -y -e abbrev=!execve -I 3 -s 65536 --seccomp-bpf -e trace=%file,clone,clone3,fork,vfork,execve,execveat,connect,bind,getsockname,getdents64"

# arm <name> <record> <command before the test binary>: builds first, so no run shares the machine
# with a compile, then five runs of each shard, one at a time.
arm() {
  local name=$1 record=$2 before=$3 bep=$RUNNER_TEMP/$1.json
  bazel build --config=ci --//bazel/go:record="$record" "${labels[@]}" 2>&1 | tail -1
  bazel test --config=ci --//bazel/go:record="$record" --nocache_test_results --runs_per_test=5 --local_test_jobs=1 \
    --test_env=LEGION_PROBE_BEFORE="$before" --build_event_json_file="$bep" "${labels[@]}" 2>&1 | grep -E 'PASSED|FAILED|TIMEOUT|Stats' || true
  python3 - "$name" "$bep" <<'PY'
import collections, json, statistics, sys
name, path = sys.argv[1:]
times, status = collections.defaultdict(list), collections.Counter()
for line in open(path):
    event = json.loads(line)
    if "testResult" in event and "testResult" in event.get("id", {}):
        result = event["testResult"]
        times[event["id"]["testResult"]["label"].split(":")[1]].append(int(result["testAttemptDurationMillis"]))
        status[result["status"], bool(result.get("cachedLocally"))] += 1
for label in sorted(times):
    print("PROBE", name, label, "median", statistics.median(times[label]), "ms of", sorted(times[label]))
print("PROBE", name, "statuses (status, cached)", dict(status))
PY
}
arm unrecorded false ''
arm recorded true ''
[ -z "$strace" ] || arm traced true "$strace $flags -o /tmp/probe.strace"
arm unrecorded-again false ''
[ ! -e /tmp/probe.strace ] || { ls -l /tmp/probe.strace; wc -l /tmp/probe.strace; }
