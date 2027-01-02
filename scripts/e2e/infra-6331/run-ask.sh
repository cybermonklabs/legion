#!/usr/bin/env bash
# run-ask.sh <HEAD> <results dir>
# The terminal-controller part of c-start-text-and-ask-tool at HEAD, in one build Job with the Oh My Pi
# the commit pins (--omp): packages/pi-legion's controller-start-omp.test.ts (the controller an operator
# starts in a terminal offers ask; the daemon-launched controller does not) and
# legion-role-skills-omp.test.ts (each daemon role offers no ask and holds no community start text; a
# person's session keeps what it had). Results: <results dir>/ask.{log,stdout,exit}. Pass: exit 0 and
# "14 pass", "0 fail" in ask.log with no skipped test.
set -euo pipefail
. "$(dirname "$0")/lib.sh"
HEAD=${1:-}
require_head "$HEAD"
res=${2:?give a results directory}
require_remote_test
mkdir -p "$res"
say "submit ask at $HEAD"
set +e
"$rt" --ref "$HEAD" --owner "${INFRA6331_OWNER:-engineering}" --project "${INFRA6331_PROJECT:-infra}" \
  --title "INFRA-6331 check c-start-text-and-ask-tool omp tests" --omp --out "$res/ask.log" --tail 60 \
  --bun packages/pi-legion test extensions/controller-start-omp.test.ts extensions/legion-role-skills-omp.test.ts \
  >"$res/ask.stdout" 2>&1
rc=$?
set -e
printf '%s\n' "$rc" >"$res/ask.exit"
grep -E '^\(pass\)|^\(fail\)|^\(skip\)| pass$| fail$| skip$|^Ran ' "$res/ask.log" || true
say "ask ended: legion-remote-test exit $rc"
