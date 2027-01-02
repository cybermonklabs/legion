#!/usr/bin/env bash
# agent-view.sh --program <claude|codex|omp> --case <case>: a live proof of what an agent sees and does,
# with a real agent program behind its real ACP adapter and a real model, through the launcher's runner.
# This is the part without Dispatch: no daemon and no Dispatch take part.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
cases='own-turns message-ids background-jobs'

usage() {
  echo "usage: scripts/e2e/agent-view.sh --program <claude|codex|omp> --case <case>" >&2
  echo "the cases: $cases" >&2
  exit 2
}

program=''
proof=''
while (($# > 0)); do
  case $1 in
  --program | --case)
    (($# >= 2)) || usage
    if [[ $1 == --program ]]; then program=$2; else proof=$2; fi
    shift 2
    ;;
  -h | --help) usage ;;
  *)
    echo "agent-view.sh: $1 is no argument of this tool" >&2
    usage
    ;;
  esac
done
[[ -n $proof ]] || {
  echo "agent-view.sh: no --case" >&2
  usage
}
case $program in
claude | codex | omp) ;;
*)
  echo "agent-view.sh: --program is claude, codex or omp, not '$program'" >&2
  usage
  ;;
esac

case $proof in
own-turns)
  case $program in
  claude)
    test=TestOwnTurnsOnClaudeCode
    needs=(LEGION_TEST_CLAUDE_ACP LEGION_TEST_MODEL_URL LEGION_TEST_MODEL_TOKEN_FILE)
    ;;
  codex)
    test=TestOwnTurnsOnCodex
    needs=(LEGION_TEST_CODEX_ACP LEGION_TEST_MODEL_URL LEGION_TEST_MODEL_TOKEN_FILE)
    ;;
  omp)
    test=TestOwnTurnsOnOhMyPi
    needs=(LEGION_TEST_OMP_ACP LEGION_TEST_MODEL_URL LEGION_TEST_MODEL_TOKEN_FILE)
    [[ -n ${LEGION_TEST_PG_DSN:-} ]] || {
      echo "agent-view.sh: set LEGION_TEST_PG_DSN, a PostgreSQL database for the conversations" >&2
      exit 2
    }
    ;;
  esac
  ;;
message-ids)
  case $program in
  claude)
    test=TestMessageIDsOnClaudeCode
    needs=(LEGION_TEST_CLAUDE_ACP LEGION_TEST_CLAUDE LEGION_TEST_MODEL_URL LEGION_TEST_MODEL_TOKEN_FILE)
    ;;
  codex)
    test=TestMessageIDsOnCodex
    needs=(LEGION_TEST_CODEX_ACP LEGION_TEST_CODEX LEGION_TEST_MODEL_URL LEGION_TEST_MODEL_TOKEN_FILE)
    ;;
  *)
    echo "agent-view.sh: the case message-ids has no test for $program" >&2
    exit 2
    ;;
  esac
  ;;
background-jobs)
  case $program in
  claude)
    test=TestBackgroundJobsOnClaudeCode
    needs=(LEGION_TEST_CLAUDE_ACP LEGION_TEST_CLAUDE LEGION_TEST_MODEL_URL LEGION_TEST_MODEL_TOKEN_FILE)
    ;;
  *)
    echo "agent-view.sh: the case background-jobs has no test for $program" >&2
    exit 2
    ;;
  esac
  ;;
*)
  echo "agent-view.sh: $proof is no case" >&2
  usage
  ;;
esac

missing=()
for name in "${needs[@]}"; do
  [[ -n ${!name:-} ]] || missing+=("$name")
done
((${#missing[@]} == 0)) || {
  echo "agent-view.sh: set ${missing[*]}; the head of packages/daemon/internal/agentrun/live_test.go says what each one names" >&2
  exit 2
}

echo "agent-view.sh: the case $proof on $program, the part without Dispatch: the launcher's runner, the program and the model"
log=$(mktemp)
trap 'rm -f -- "$log"' EXIT
status=0
(cd "$root/packages/daemon" && go test -count=1 -v -timeout 40m -run "^${test}\$" ./internal/agentrun/) 2>&1 | tee "$log" || status=$?
if grep -q -- "--- SKIP: $test" "$log"; then
  echo "agent-view.sh: FAIL: $test skipped" >&2
  exit 1
fi
if ! grep -q -- "--- PASS: $test " "$log"; then
  echo "agent-view.sh: FAIL: $test did not pass (go test exited $status)" >&2
  exit 1
fi
echo "agent-view.sh: PASS: $test"
