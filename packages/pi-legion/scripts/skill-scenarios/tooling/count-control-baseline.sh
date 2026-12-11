#!/usr/bin/env bash
# count-control-baseline.sh: the baseline of the third part of the count's control check: the live
# control of the count of returns, scripts/e2e/forward-count-control.sh with no control, at the Job's
# commit as it stands. A Job runs it from the clone's root, after its Postgres and NATS are up:
#   job.sh <commit> script head count-control-baseline --script count-control-baseline.sh
# job.sh --script carries this one file, so it sources nothing.
#
# Inputs, which the Job sets: SKILL_SCENARIOS_WORK (evidence under runs/ goes to the Job's store)
# and FW_COMMIT. It refuses (exit 2) before it starts anything when one is unset, or when the
# checkout is not FW_COMMIT as it stands: a baseline runs no control patch.
#
# The driver matches each issue line and summary line of the count whole (grep -x) and prints each
# line it found as `   <project>: <line>`. This script keeps those named lines as evidence: it
# prints each summary the count wrote, whole, then `named <project>: <line>` for each line the driver
# judged present, once it has checked that the line stands whole in that project's summary. It exits
# 1 when the driver fails, when the driver printed no pass with no control, when a named line is
# missing from its summary, or when ACME, DECOY or CLEAR has no named line.
set -euo pipefail
die() {
  echo "count-control-baseline: $*" >&2
  exit 2
}
[ -n "${SKILL_SCENARIOS_WORK:-}" ] || die "SKILL_SCENARIOS_WORK is unset: it is a required input (the Job sets it)"
[ -n "${FW_COMMIT:-}" ] || die "FW_COMMIT is unset: it is a required input (the Job sets it)"
[ -f scripts/e2e/forward-count-control.sh ] || die "no scripts/e2e/forward-count-control.sh here: run it from a checkout's root"
head=$(git rev-parse HEAD 2>/dev/null) || die "no git checkout here"
[ "$head" = "$FW_COMMIT" ] || die "the checkout stands at $head, not at the Job's commit $FW_COMMIT: a baseline runs no control patch"
[ -z "$(git status --porcelain --untracked-files=no)" ] || die "the checkout's tracked files differ from $FW_COMMIT: a baseline runs the commit as it stands"

export GOGC=20 GOMAXPROCS=4 GOCACHE=$SKILL_SCENARIOS_WORK/go-build
# The test's NATS takes a monitor URL too (or neither, which starts a container a Job cannot run):
# a JetStream server of this script's own. The kernel chooses its ports; read them from its log.
nats=$SKILL_SCENARIOS_WORK/nats-count-control
mkdir -p "$nats"
nats-server -js -a 127.0.0.1 -p -1 -m -1 -sd "$nats/store" >"$nats/nats.log" 2>&1 &
nats_pid=$!
trap 'kill "$nats_pid" 2>/dev/null || true' EXIT
port='' monitor=''
for _ in $(seq 1 100); do
  port=$(sed -n '/Listening for client connections on/{s/.*:\([0-9][0-9]*\).*/\1/p;q;}' "$nats/nats.log")
  monitor=$(sed -n '/Starting http monitor on/{s/.*:\([0-9][0-9]*\).*/\1/p;q;}' "$nats/nats.log")
  [ -z "$port" ] || [ -z "$monitor" ] || break
  kill -0 "$nats_pid" 2>/dev/null || die "nats-server stopped: $(tail -n 5 "$nats/nats.log")"
  sleep 0.2
done
[ -n "$port" ] && [ -n "$monitor" ] || die "nats-server reported no client or monitor port: $(tail -n 5 "$nats/nats.log")"
(exec 3<>"/dev/tcp/127.0.0.1/$monitor") 2>/dev/null || die "nats-server's monitor is not listening"
export LEGION_TEST_NATS_URL=nats://127.0.0.1:$port LEGION_TEST_NATS_MONITOR_URL=http://127.0.0.1:$monitor
export FORWARD_COUNT_CONTROL_EVIDENCE_DIR=$SKILL_SCENARIOS_WORK/runs/script-count-control-baseline
evidence=$FORWARD_COUNT_CONTROL_EVIDENCE_DIR
mkdir -p "$evidence"
bun install --frozen-lockfile >/dev/null
echo "script: bash scripts/e2e/forward-count-control.sh"
set +e
bash scripts/e2e/forward-count-control.sh 2>&1 | tee "$evidence/driver.out"
rc=${PIPESTATUS[0]}
set -e
# The summaries the count wrote, whole, so the log keeps every line of them.
for f in "$evidence"/count/summary-*.txt; do
  [ -f "$f" ] || continue
  sed "s|^|$(basename "$f"): |" "$f"
done
faults=0
fault() {
  echo "count-control-baseline: $*"
  faults=$((faults + 1))
}
[ "$rc" = 0 ] || fault "the driver exited $rc"
grep -q '^forward count control e2e: PASS with no control:' "$evidence/driver.out" || fault "the driver printed no pass with no control"
declare -A named=()
while IFS= read -r line; do
  [[ $line =~ ^\ \ \ (ACME|DECOY|CLEAR):\ (.+)$ ]] || continue
  project=${BASH_REMATCH[1]} text=${BASH_REMATCH[2]}
  if grep -qxF -- "$text" "$evidence/count/summary-$project.txt" 2>/dev/null; then
    echo "named $project: $text"
    named[$project]=$((${named[$project]:-0} + 1))
  else
    fault "the driver judged '$text' present in $project, and summary-$project.txt holds no such line"
  fi
done <"$evidence/driver.out"
for project in ACME DECOY CLEAR; do
  [ -n "${named[$project]:-}" ] || fault "the driver named no line of $project"
done
if [ "$faults" != 0 ]; then
  echo "count-control-baseline: FAILED with $faults faults (evidence: $evidence)"
  exit 1
fi
echo "count-control-baseline: the baseline holds every named line: ACME ${named[ACME]}, DECOY ${named[DECOY]}, CLEAR ${named[CLEAR]} (evidence: $evidence)"
