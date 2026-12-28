#!/usr/bin/env bash
# Runs ci's "Build and test" step several times on one machine and records, for each Bazel command,
# the Java heap that is left after a full collection, the wall time and the lowest free memory.
#
# pass <name> <event> <sample> <step file> <selection file> [flags of the last command]
#   event   pull_request (test-build, test, build) or push (build, test)
#   sample  seconds between forced full collections; 0 leaves the server alone, as ci does
set -uo pipefail

out=$RUNNER_TEMP/heap-trial
trial=$GITHUB_WORKSPACE/trial
jcmd=$(ls -d /usr/lib/jvm/temurin-2*-jdk-amd64/bin/jcmd | tail -1)
home_rc=$HOME/.bazelrc
cp -- "$home_rc" "$RUNNER_TEMP/home-rc"
mkdir -p "$out"

server_pid() { pgrep -u "$(id -u)" -f 'A-server.jar' | head -1; }

watch_memory() {
  local pid rss cpu=0
  while :; do
    pid=$(server_pid)
    rss=
    if [[ -n $pid ]]; then
      rss=$(awk '$1 == "VmRSS:" { print $2 }' "/proc/$pid/status" 2>/dev/null)
      cpu=$(awk '{ sub(/.*\) /, ""); print $12 + $13 }' "/proc/$pid/stat" 2>/dev/null)
    fi
    printf '%s %s %s %s\n' "$(date +%s.%N)" "$(awk '$1 == "MemAvailable:" { print $2 }' /proc/meminfo)" \
      "${rss:-0}" "${cpu:-0}"
    sleep 1
  done
}

sample_heap() {
  local pid
  while sleep "$1"; do
    pid=$(server_pid)
    [[ -z $pid ]] || "$jcmd" "$pid" GC.run > /dev/null 2>&1
  done
}

# The step calls this after each Bazel command, with the command still in the server.
phase_end() {
  local phase=$1 pid
  printf '%s end %s\n' "$(date +%s.%N)" "$phase" >> "$PASS_DIR/phases.txt"
  if [[ $PASS_SAMPLE != 0 ]]; then
    pid=$(server_pid || true)
    [[ -z $pid ]] || timeout 120 "$jcmd" "$pid" GC.class_histogram > "$PASS_DIR/histogram-$phase.txt" 2>&1 || true
  fi
}
export -f phase_end server_pid
export jcmd

pass() {
  local name=$1 event=$2 sample=$3 step=$4 selection=$5 last_flags=${6:-} status=0
  local dir=$out/$name memory_pid sample_pid=''
  mkdir -p "$dir"
  echo "::group::pass $name"
  bazel clean > /dev/null 2>&1
  bazel shutdown > /dev/null 2>&1
  df -B1 / | tail -1
  { cat "$RUNNER_TEMP/home-rc"; echo "startup --host_jvm_args=-Xlog:gc*:file=$dir/gc.log:time,uptime:filecount=0"; } > "$home_rc"
  rm -rf -- "$RUNNER_TEMP/bazel-bep" "$RUNNER_TEMP/ci-build-and-test"
  cp -- "$selection" "$RUNNER_TEMP/affected-targets.txt"
  watch_memory > "$dir/memory.txt" &
  memory_pid=$!
  if [[ $sample != 0 ]]; then
    sample_heap "$sample" &
    sample_pid=$!
  fi
  printf '%s start %s\n' "$(date +%s.%N)" "$name" > "$dir/phases.txt"
  PASS_DIR=$dir PASS_SAMPLE=$sample LAST_FLAGS=$last_flags GITHUB_EVENT_NAME=$event \
    LEGION_SELECTION_COMPLETE=$TESTED_SHA BEP_DIR=$RUNNER_TEMP/bazel-bep \
    bash "$step" > "$dir/step.log" 2>&1 || status=$?
  kill "$memory_pid" ${sample_pid:+"$sample_pid"}
  wait "$memory_pid" ${sample_pid:+"$sample_pid"} 2>/dev/null
  echo "exit $status" >> "$dir/phases.txt"
  for file in "$RUNNER_TEMP"/bazel-bep/{bep,build}.json; do
    [[ ! -f $file ]] || grep -E '^\{"id":\{"(buildMetrics|started|buildFinished|optionsParsed)"' \
      "$file" > "$dir/$(basename "$file")l"
  done
  cp -- "$RUNNER_TEMP"/bazel-bep/ci-failed-targets*.json "$dir/" 2>/dev/null
  grep -E 'INFO: (Analyzed|Elapsed|Build completed|[0-9]+ process)|OutOfMemory|FATAL|discard|WARNING: .*incremental|^Executed|peak heap' \
    "$dir/step.log" | cut -c1-300
  python3 "$trial/summary.py" "$dir"
  gzip -f "$dir/step.log" "$dir/gc.log"
  echo "::endgroup::"
}

# shellcheck source=/dev/null
source "$1"
