#!/usr/bin/env bash
# measure.sh LABEL...: build the labels, then test them under --config=ci with a CI leg's resources
# (4 CPUs, 8000 MB), and sample each running test's process tree every 0.5 s. Writes to /work/meas:
# build.log, test.log, bep.json, mem.json (each label's peak PSS in MB and its samples' count) and
# each label's test.log and test.xml. Measurement only; never merged.
set -u
out=/work/meas
mkdir -p "$out/logs"
bindir=$RUNNER_TEMP/measure-bin
mkdir -p "$bindir"
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel"
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
bash bazel/fetch-main-history.sh > "$out/history.log" 2>&1
LEGION_BASE_SHA=$(git merge-base HEAD origin/main)
export LEGION_BASE_SHA
echo "head $(git rev-parse HEAD) base $LEGION_BASE_SHA nproc $(nproc) $(grep MemTotal /proc/meminfo)"
start=$(date +%s)
bazel build --config=ci "$@" > "$out/build.log" 2>&1
echo "build exit $? in $(( $(date +%s) - start )) s"
cat > "$out/sampler.py" <<'PY'
import json, os, signal, sys, time
out = sys.argv[1]
peak, samples, label_of = {}, {}, {}
def label(pid, seen):
    if pid in label_of:
        return label_of[pid]
    if pid <= 1 or pid in seen:
        return None
    seen.add(pid)
    try:
        args = open(f"/proc/{pid}/cmdline", "rb").read().split(b"\0")
        stat = open(f"/proc/{pid}/stat").read()
    except OSError:
        return None
    found = None
    for i, a in enumerate(args):
        if a.endswith(b"test-setup.sh") and i + 1 < len(args):
            found = args[i + 1].decode(errors="replace")
            break
    if found is None:
        ppid = int(stat.rsplit(")", 1)[1].split()[1])
        found = label(ppid, seen)
    label_of[pid] = found
    return found
def memory(pid):
    try:
        for line in open(f"/proc/{pid}/smaps_rollup"):
            if line.startswith("Pss:"):
                return int(line.split()[1]) * 1024
    except OSError:
        pass
    try:
        return int(open(f"/proc/{pid}/statm").read().split()[1]) * os.sysconf("SC_PAGE_SIZE")
    except OSError:
        return 0
def dump(*_):
    json.dump({k: {"peak_mb": round(v / 1048576), "samples": samples[k]} for k, v in sorted(peak.items())}, open(out, "w"), indent=1)
    if _:
        sys.exit(0)
signal.signal(signal.SIGTERM, dump)
while True:
    totals = {}
    for entry in os.listdir("/proc"):
        if entry.isdigit():
            pid = int(entry)
            name = label(pid, set())
            if name:
                totals[name] = totals.get(name, 0) + memory(pid)
    for name, total in totals.items():
        peak[name] = max(peak.get(name, 0), total)
        samples[name] = samples.get(name, 0) + 1
    label_of = {pid: name for pid, name in label_of.items() if os.path.exists(f"/proc/{pid}")}
    dump()
    time.sleep(0.5)
PY
python3 "$out/sampler.py" "$out/mem.json" &
sampler=$!
start=$(date +%s)
bazel test --config=ci --nocache_test_results --keep_going --local_resources=cpu=4 --local_resources=memory=8000 \
  --build_event_json_file="$out/bep.json" "$@" > "$out/test.log" 2>&1
status=$?
echo "test exit $status in $(( $(date +%s) - start )) s"
kill "$sampler"
wait "$sampler"
testlogs=$(bazel info --config=ci bazel-testlogs 2>/dev/null)
for label in "$@"; do
  path=${label#//}
  path=${path/://}
  name=${path//\//_}
  cp "$testlogs/$path/test.log" "$out/logs/$name.test.log" 2>/dev/null
  cp "$testlogs/$path/test.xml" "$out/logs/$name.test.xml" 2>/dev/null
done
grep -E "PASSED|FAILED|TIMEOUT|NO STATUS" "$out/test.log" | tail -200
bazel shutdown
exit "$status"
