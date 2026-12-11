#!/usr/bin/env bash
# count-control-fault-relay.sh: the relay fault of the third part of the count's control check:
# the classifier takes a delivery as an answer, so the case of the architect's relay reads
# established, and the live control (scripts/e2e/forward-count-control.sh, no control) must print
# DECOY-5 mixed and fail. The fault is the Job's own patch, never a change this script makes:
#   job.sh <commit> script head count-control-fault-relay --script count-control-fault-relay.sh \
#     --apply <the relay fault's patch> --no-retry
# job.sh --script carries this one file, so it sources nothing.
#
# Inputs, which the Job sets: SKILL_SCENARIOS_WORK and FW_COMMIT. Before it starts anything it
# refuses (exit 2) a missing input, and a checkout that is not exactly one commit above FW_COMMIT
# (the Job's control commit) changing the classifier, packages/pi-legion/scripts/forward-count/
# forward-count.ts, and no other file: a patch that touches anything else is not the relay fault.
#
# It runs the driver, prints each summary the count wrote, whole, and then judges the bite: the
# driver must fail, the only lines it found missing must be DECOY's `DECOY-5 pending` and
# `pending: 2`, and DECOY's summary must read `DECOY-5 mixed` and `pending: 1` in their place, so
# every other line of the count stands. When it bit so, it prints that and exits with the driver's
# status, as a fault control does; when the driver passed, or other lines moved (a different
# fault), it exits 3 naming what it read.
set -euo pipefail
die() {
  echo "count-control-fault-relay: $*" >&2
  exit 2
}
classifier=packages/pi-legion/scripts/forward-count/forward-count.ts
[ -n "${SKILL_SCENARIOS_WORK:-}" ] || die "SKILL_SCENARIOS_WORK is unset: it is a required input (the Job sets it)"
[ -n "${FW_COMMIT:-}" ] || die "FW_COMMIT is unset: it is a required input (the Job sets it)"
[ -f scripts/e2e/forward-count-control.sh ] || die "no scripts/e2e/forward-count-control.sh here: run it from a checkout's root"
base=$(git rev-parse HEAD^ 2>/dev/null) || die "the checkout holds no commit below its head"
[ "$base" = "$FW_COMMIT" ] ||
  die "the checkout is not one control commit above the Job's commit $FW_COMMIT: give the relay fault as the Job's patch (job.sh --apply)"
changed=$(git diff --name-only HEAD^ HEAD)
[ "$changed" = "$classifier" ] ||
  die "the Job's patch changes $(paste -sd' ' <<<"${changed:-nothing}"), not $classifier alone: this control applies the relay fault and nothing else"
[ -z "$(git status --porcelain --untracked-files=no)" ] || die "the checkout's tracked files differ from its control commit"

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
export FORWARD_COUNT_CONTROL_EVIDENCE_DIR=$SKILL_SCENARIOS_WORK/runs/script-count-control-fault-relay
evidence=$FORWARD_COUNT_CONTROL_EVIDENCE_DIR
mkdir -p "$evidence"
echo "script: the Job's patch changes $classifier alone, numstat $(git diff --numstat HEAD^ HEAD | tr '\t' ' ')"
bun install --frozen-lockfile >/dev/null
echo "script: bash scripts/e2e/forward-count-control.sh"
set +e
bash scripts/e2e/forward-count-control.sh 2>&1 | tee "$evidence/driver.out"
rc=${PIPESTATUS[0]}
set -e
# The summaries the count wrote, whole, so the log shows each line the fault changed.
for f in "$evidence"/count/summary-*.txt; do
  [ -f "$f" ] || continue
  sed "s|^|$(basename "$f"): |" "$f"
done
# The lines the driver found missing, as `<project>: <line>`.
missing=$(sed -n "s/^FAIL the summaries: \([A-Z]*\) holds no line '\(.*\)' (.*)\$/\1: \2/p" "$evidence/driver.out" | LC_ALL=C sort)
bite=$'DECOY: DECOY-5 pending\nDECOY: pending: 2'
not_named() {
  echo "count-control-fault-relay: NOT THE RELAY FAULT: $*"
  exit 3
}
[ "$rc" != 0 ] || not_named "the driver passed: the patch did not bite"
[ "$missing" = "$bite" ] ||
  not_named "the driver found missing [$(paste -sd';' <<<"${missing:-nothing}")], where the relay fault moves [$(paste -sd';' <<<"$bite")] alone"
for line in "DECOY-5 mixed" "pending: 1"; do
  grep -qxF -- "$line" "$evidence/count/summary-DECOY.txt" || not_named "DECOY's summary holds no line '$line'"
done
echo "count-control-fault-relay: the relay fault bit DECOY-5 alone: DECOY-5 mixed where it reads pending, pending: 1 where it reads 2, every other line standing; the driver exited $rc (evidence: $evidence)"
exit "$rc"
