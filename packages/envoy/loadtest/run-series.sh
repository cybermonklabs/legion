#!/usr/bin/env bash
# run-series.sh: run the load series, 0.25x to 10x, with a fresh reset for each step.
#
#   run-series.sh -h | --help
#   run-series.sh [step flags]
#
# Runs six steps with run-step.sh, in order, into $LOADTEST_ROOT/runs/series-<UTC time>/step-<f>x/,
# then one TABLES.md across them in the series directory. These rates are set for a 2-vCPU
# machine, the shape of a Legion issue pod:
#
#   step        events/s  sessions  requests/s  live sockets
#   step-0.25x         1       100          15             1
#   step-0.5x          2       200          30             1
#   step-1x            4       400          60             2
#   step-2x            8       467         120             4
#   step-5x           20       667         300            10
#   step-10x          40     1,000         600            20
#
# Events are 4/s and requests 60/s at 1x, live sockets max(1, round(2·f)); sessions come from
# `loadgen series-sessions <f>`. The series sets --events, --sessions, --requests, --live
# and --out; you cannot pass them. It passes other flags to each step unchanged; see
# `run-step.sh --help` for the generated-load flags. With --schedule each segment factor
# multiplies that step's events and requests; its live sockets stay the series' max(1, round(2·f)).
#
# The series holds LOADTEST_ROOT for its whole run (common.sh); its own run-step.sh calls pass, and
# keep the lock if the series is killed. It sets up (builds this checkout), starts and seeds the
# stack and runs the migration check once, before its first step, and passes that build's commit
# and dirty flag to every step in LOADTEST_SERIES_BUILD; its steps skip setup, so every step of a
# series runs one build, even when the checkout changes during the series. A failed step stops the
# series: the series TABLES.md covers the steps that ran, the failed one included when it wrote
# summary.json, and the script exits 1 naming the step. A step set aside for missed pacing
# (see `run-step.sh --help`) does not stop it: it is neither a pass nor a failure, and the series TABLES.md
# names it before its first table.
#
# LOADTEST_SERVER_CPUS and LOADTEST_GENERATOR_CPUS (common.sh, CPU pinning) are checked before the
# stack is prepared, and again by each step.
# LOADTEST_ROOT defaults to ${TMPDIR:-/tmp}/dispatch-loadtest. See `stack.sh --help` for
# LOADTEST_SRC, LOADTEST_DISPATCH_SRC, LOADTEST_DISPATCH_COMMIT, LOADTEST_GOMAXPROCS and the
# other stack settings, and `run-step.sh --help` for the quiet-box gate settings.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
stack=$here/stack.sh
# shellcheck source=packages/envoy/loadtest/common.sh
source "$here/common.sh"

for arg in "$@"; do
  case $arg in
    --events | --sessions | --requests | --live | --out) die "$arg is set by the series for each step; it cannot be passed through" ;;
    -h | --help) help_text ;;
  esac
done
resolve_paths

check_cpu_pinning
lock_root "$ROOT"

# Setup and seed once, before the series directory exists, so a failed setup leaves no empty series.
prepare_stack
export LOADTEST_SERIES_BUILD=$BUILD

series=$ROOT/runs/series-$(date -u +%Y%m%dT%H%M%SZ)
mkdir -p -- "$series"
dirs=()
failed=""
#       factor events requests live
steps=("0.25 1 15 1" "0.5 2 30 1" "1 4 60 2" "2 8 120 4" "5 20 300 10" "10 40 600 20")
for step in "${steps[@]}"; do
  read -r f events requests live <<<"$step"
  sessions=$("$stack" loadgen series-sessions "$f")
  dir=$series/step-${f}x
  if ! "$here/run-step.sh" "step-${f}x" --events "$events" --sessions "$sessions" --requests "$requests" \
    --live "$live" --out "$dir" "$@"; then
    failed=step-${f}x
    [ -f "$dir/summary.json" ] && dirs+=("$dir")
    break
  fi
  dirs+=("$dir")
done
# Each step's run-step.sh already wrote its pprof tops and goroutine summary.
if [ ${#dirs[@]} -gt 0 ]; then
  "$stack" loadgen tables -tops=false -out "$series/TABLES.md" "${dirs[@]}"
fi
if [ -n "$failed" ]; then
  [ ${#dirs[@]} -gt 0 ] || die "step $failed failed (run-step.sh above names why); the series stopped there, before any step wrote summary.json"
  die "step $failed failed (run-step.sh above names why); the series stopped there; $series/TABLES.md holds the steps that ran"
fi
note "series done: $series"
