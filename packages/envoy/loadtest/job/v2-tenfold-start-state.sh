#!/usr/bin/env bash
# v2-tenfold-start-state.sh STEP_DIR: run-step.sh's --before-window script of issue-list-run.sh's
# v2-tenfold mode, which run-step.sh calls with the step's directory after its reset and before its
# probe and warm-up: the start state of issues (issue-list-run.sh's v2-start-state mode, whose
# header says what it writes and reads).
set -euo pipefail
exec bash "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/issue-list-run.sh" v2-start-state "$@"
