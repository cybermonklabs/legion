#!/usr/bin/env bash
set -euo pipefail
case ${1:-} in
  -h | --help)
    cat <<'EOF'
v2-tenfold-start-state.sh: run-step.sh's --before-window script in the v2-tenfold mode of
job/issue-list-run.sh, which runs `issue-list-run.sh v2-start-state STEP_DIR`.

  v2-tenfold-start-state.sh -h | --help
      Print this help.
  v2-tenfold-start-state.sh STEP_DIR
      Make c-v2-tenfold's start state of issues on the stack that LOADTEST_ROOT's stack.json
      names: updates that change no value on one row of three heap pages in five, read back with
      autovacuum off, into STEP_DIR/visibility-start.jsonl and STEP_DIR/start-state.json.
      ISSUE_LIST_V2_START_STATE=skip makes no update and only reads. A non-zero exit refuses the
      step before its window. `issue-list-run.sh --help` says the rest, under v2-start-state.
EOF
    exit 0
    ;;
esac
exec bash "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/issue-list-run.sh" v2-start-state "$@"
