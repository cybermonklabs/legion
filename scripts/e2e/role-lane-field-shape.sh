#!/usr/bin/env bash
# The check c-field-shape: under a 1-minute load of at least L for each CPU, each of N runs of
# TestRoleLaneForwardsOneRoleWithoutDelayingAnother (packages/envoy/cmd/listener) hands the busier
# role's holder 400 of its 400 role messages, with no race report and no failure line.
#
#   scripts/e2e/role-lane-field-shape.sh --runs 8 --load-per-cpu L
#   scripts/e2e/role-lane-field-shape.sh --runs 8 --from-log FILE --status S
#
# Run the first form in a Job in builds whose pod has no sandbox, never in an issue pod: it loads
# every CPU it can run on, and a gVisor pod's /proc/loadavg reads 0, so there the load never
# reaches L and the run fails. It needs bash, go with cgo (the race detector), awk, nproc and GNU
# coreutils, in a checkout of the commit it judges. It first compiles the test's packages under the
# race detector with no load (go test -race -c, whose compiled packages the build cache keeps), so
# under the load go test only links the test binary again. Then it starts L busy loops for each
# CPU (nproc) at once, and one more for each CPU every 10 s while the 1-minute load (/proc/loadavg)
# for each CPU is below L, up to four times as many loops and ROLE_LANE_FIELD_LOAD_WAIT seconds
# (default 900), and fails at once when the load has not reached L by then. It prints the load at
# the start, runs
#
#   ROLE_LANE_P99_REPORT_ONLY=1 go test -count=N -race -timeout 40m -v \
#     -run '^TestRoleLaneForwardsOneRoleWithoutDelayingAnother$' ./cmd/listener/
#
# in packages/envoy with CGO_ENABLED=1, keeps go test's exit status, prints the load at the end,
# stops the loops and judges the output. The output goes to stdout and to go-test.log in a
# directory of the run's own under TMPDIR, whose path it prints and which it leaves in place as
# the run's evidence.
#
# The second form judges a saved go test -v output of that command, FILE, whose go test exited S,
# by the same reading and the same rule, and measures no load.
#
# The reading: each run of the test starts at its own "=== RUN   <test>" line and holds the test's
# one count line, "role lane: <n> of 400 messages received", which the test prints on every run,
# a loss included, and, with ROLE_LANE_P99_REPORT_ONLY set, its p99 verdict line, "p99 verdict
# (reported only): ...". It prints one line for each run, with its count, its result and its p99
# verdict, then each failure line and the summary line. It passes only when go test exited 0, N
# runs started, each run printed one count line of 400 of 400 and its --- PASS line, no run was
# skipped, no race report was printed (WARNING: DATA RACE, or the testing package's "race
# detected"), and no failure line was: a --- FAIL line, a FAIL line, a panic or a fatal error, a
# shared wait that gave up (testwait: ... gave up waiting for), or "no tests to run". The p99
# verdict is printed for the record and decides nothing.
#
# Exit status: 0 the check passes, with the summary line "field shape: PASS: ..."; 1 it fails,
# with "field shape: FAIL: ..." naming each run below 400 of 400 and every other reason, the load
# below L at the start or the end among them; 2 a usage error or a tool missing, with the reason.
set -uo pipefail

test_name=TestRoleLaneForwardsOneRoleWithoutDelayingAnother
usage="usage: scripts/e2e/role-lane-field-shape.sh --runs N (--load-per-cpu L | --from-log FILE --status S)"

note() { printf 'role-lane-field-shape: %s\n' "$*"; }
usage_error() {
  printf 'role-lane-field-shape: %s\n%s\n' "$1" "$usage" >&2
  exit 2
}

runs='' load_per_cpu='' from_log='' status=''
while [ "$#" -gt 0 ]; do
  case $1 in
    --runs | --load-per-cpu | --from-log | --status)
      [ "$#" -ge 2 ] || usage_error "$1 needs a value."
      case $1 in
        --runs) runs=$2 ;;
        --load-per-cpu) load_per_cpu=$2 ;;
        --from-log) from_log=$2 ;;
        --status) status=$2 ;;
      esac
      shift 2
      ;;
    *) usage_error "$1 is no option of this script." ;;
  esac
done
[[ $runs =~ ^[1-9][0-9]*$ ]] || usage_error "--runs takes a whole number of runs of at least 1."
if [ -n "$from_log" ]; then
  [ -z "$load_per_cpu" ] || usage_error "--load-per-cpu and --from-log do not go together."
  [[ $status =~ ^[0-9]+$ ]] || usage_error "--from-log takes --status, the exit status go test had."
  [ -r "$from_log" ] || usage_error "--from-log names $from_log, which is no file this script can read."
else
  [ -z "$status" ] || usage_error "--status goes with --from-log alone."
  if ! [[ $load_per_cpu =~ ^([0-9]+([.][0-9]*)?|[.][0-9]+)$ ]] || ! awk -v l="$load_per_cpu" 'BEGIN { exit !(l > 0) }'; then
    usage_error "--load-per-cpu takes the load for each CPU, a number above 0."
  fi
  wait_for=${ROLE_LANE_FIELD_LOAD_WAIT:-900}
  [[ $wait_for =~ ^[0-9]+$ ]] || usage_error "ROLE_LANE_FIELD_LOAD_WAIT takes a whole number of seconds."
fi

# judge reads LOG, the output of go test -v that exited STATUS, for RUNS runs of the test: it
# prints one line for each run, each failure line and the summary line (FAULTS, when not empty, is
# a reason found before the reading, such as the load, which fails the check too), and returns 0
# when the check passes and 1 when it fails. The test name reaches awk from its environment, so no
# backslash in it is read as an escape, and LOG on stdin, never as an operand.
judge() {
  local log=$1 go_status=$2 want=$3 faults=${4:-}
  NAME=$test_name GO_STATUS=$go_status WANT=$want FAULTS=$faults awk '
    BEGIN {
      name = ENVIRON["NAME"]
      run_line = "=== RUN   " name
      pass_line = "--- PASS: " name " ("
      fail_line = "--- FAIL: " name " ("
      skip_line = "--- SKIP: " name " ("
      count_re = "^ +[^ ]+[.]go:[0-9]+: role lane: [0-9]+ of [0-9]+ messages received$"
      p99_re = "^ +[^ ]+[.]go:[0-9]+: p99 verdict [(]reported only[)]: "
      runs = 0
      failures = 0
      races = 0
    }
    $0 == run_line { runs++; next }
    $0 ~ count_re {
      text = $0
      sub(/^ +[^ ]+[.]go:[0-9]+: role lane: /, "", text)
      split(text, part, " ")
      if (runs == 0) { stray++ } else { counts[runs]++; got[runs] = part[1]; of[runs] = part[3] }
      next
    }
    $0 ~ p99_re {
      text = $0
      sub(/^ +[^ ]+[.]go:[0-9]+: /, "", text)
      p99[runs] = text
      next
    }
    index($0, pass_line) == 1 { result[runs] = "PASS"; next }
    index($0, skip_line) == 1 { result[runs] = "SKIP"; skipped++; next }
    index($0, fail_line) == 1 { result[runs] = "FAIL"; failure[++failures] = $0; next }
    $0 == "WARNING: DATA RACE" || index($0, "race detected during execution of test") > 0 {
      races++
      raced[runs]++
      failure[++failures] = $0
      next
    }
    /^--- FAIL: / || /^FAIL/ || /^panic: / || /^fatal error: / || /^testwait: .*gave up waiting for / || /no tests to run/ {
      failure[++failures] = $0
    }
    END {
      want = ENVIRON["WANT"] + 0
      go_status = ENVIRON["GO_STATUS"] + 0
      reasons = ENVIRON["FAULTS"]
      short = ""
      for (i = 1; i <= runs; i++) {
        line = "run " i ": "
        if (counts[i] == 1) {
          line = line got[i] " of " of[i] " messages received"
        } else if (counts[i] == 0) {
          line = line "no count line"
        } else {
          line = line counts[i] " count lines, the last " got[i] " of " of[i]
        }
        line = line "; " (i in result ? result[i] : "no result line")
        if (i in p99) line = line "; " p99[i]
        if (raced[i] > 0) line = line "; race report"
        print line
        if (counts[i] != 1 || got[i] != "400" || of[i] != "400") short = short (short == "" ? "" : ", ") i
        else if (result[i] != "PASS") notpassed = notpassed (notpassed == "" ? "" : ", ") i
      }
      for (i = 1; i <= failures; i++) print "failure line: " failure[i]
      if (go_status != 0) reasons = reasons (reasons == "" ? "" : "; ") "go test exited " go_status
      if (runs != want) reasons = reasons (reasons == "" ? "" : "; ") runs " of " want " runs started"
      if (short != "") reasons = reasons (reasons == "" ? "" : "; ") "run " short " did not report 400 of 400 messages received"
      if (notpassed != "") reasons = reasons (reasons == "" ? "" : "; ") "run " notpassed " did not pass"
      if (skipped > 0) reasons = reasons (reasons == "" ? "" : "; ") skipped " run(s) skipped"
      if (races > 0) reasons = reasons (reasons == "" ? "" : "; ") races " race report line(s)"
      if (failures > 0) reasons = reasons (reasons == "" ? "" : "; ") failures " failure line(s)"
      if (stray > 0) reasons = reasons (reasons == "" ? "" : "; ") stray " count line(s) before the first run"
      if (reasons != "") {
        print "field shape: FAIL: " reasons
        exit 1
      }
      print "field shape: PASS: " runs " of " want " runs each received 400 of 400 messages, with no race report and no failure line"
      exit 0
    }
  ' <"$log"
}

if [ -n "$from_log" ]; then
  note "judging $from_log, whose go test exited $status; no load measured"
  judge "$from_log" "$status" "$runs"
  exit $?
fi

for tool in go awk nproc; do
  command -v "$tool" >/dev/null || usage_error "$tool is required."
done
[ -r /proc/loadavg ] || usage_error "/proc/loadavg is required, the 1-minute load this script reads."

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/role-lane-field-shape.XXXXXX") || usage_error "make a scratch directory under ${TMPDIR:-/tmp}."
log=$work/go-test.log
cpus=$(nproc)
loops=()
stop_loops() {
  local pid
  for pid in "${loops[@]}"; do kill "$pid" 2>/dev/null; done
  for pid in "${loops[@]}"; do wait "$pid" 2>/dev/null; done
  loops=()
}
trap stop_loops EXIT
start_loops() {
  local n=$1 i
  for ((i = 0; i < n; i++)); do
    (while :; do :; done) &
    loops+=("$!")
  done
}
# per_cpu prints the 1-minute load for each CPU, to three places.
per_cpu() {
  local load _
  read -r load _ </proc/loadavg
  awk -v load="$load" -v cpus="$cpus" 'BEGIN { printf "%.3f", load / cpus }'
}
below() { awk -v a="$1" -v b="$load_per_cpu" 'BEGIN { exit !(a < b) }'; }

note "evidence: $work"
note "building the test's packages under the race detector before the load"
if ! (cd "$root/packages/envoy" && CGO_ENABLED=1 go test -race -c -o "$work/listener.test" ./cmd/listener/); then
  note "field shape: FAIL: the test's packages did not build"
  exit 1
fi

first=$(awk -v l="$load_per_cpu" -v c="$cpus" 'BEGIN { n = l * c; if (n > int(n)) n = int(n) + 1; print n }')
start_loops "$first"
cap=$((4 * first))
give_up=$((SECONDS + wait_for))
while below "$(per_cpu)" && [ "$SECONDS" -lt "$give_up" ]; do
  sleep 10
  if below "$(per_cpu)" && [ $((${#loops[@]} + cpus)) -le "$cap" ]; then
    start_loops "$cpus"
  fi
done
start=$(per_cpu)
note "load at the start: $start for each of $cpus CPUs, L $load_per_cpu, ${#loops[@]} busy loops"
if below "$start"; then
  note "field shape: FAIL: the load for each CPU is $start at the start, below L $load_per_cpu, after ${wait_for} s and ${#loops[@]} busy loops"
  exit 1
fi

(
  cd "$root/packages/envoy" &&
    exec env CGO_ENABLED=1 ROLE_LANE_P99_REPORT_ONLY=1 go test -count="$runs" -race -timeout 40m -v \
      -run "^${test_name}\$" ./cmd/listener/
) 2>&1 | tee "$log"
go_status=${PIPESTATUS[0]}
end=$(per_cpu)
note "load at the end: $end for each of $cpus CPUs, L $load_per_cpu, ${#loops[@]} busy loops"
stop_loops
note "go test exited $go_status; its output: $log"
faults=''
if below "$end"; then
  faults="the load for each CPU is $end at the end, below L $load_per_cpu"
fi
judge "$log" "$go_status" "$runs" "$faults"
