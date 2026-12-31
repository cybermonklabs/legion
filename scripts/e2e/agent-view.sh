#!/usr/bin/env bash
# agent-view.sh --program <claude|codex|omp> --case <case>: a live proof of what an agent sees and does,
# with a real agent program behind its real ACP adapter and a real model, through the launcher's runner.
# own-turns and message-ids are the part without Dispatch: no daemon and no Dispatch take part. In each other
# case two people open an agent that runs already on the page of a running Dispatch.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
page_cases='two-viewers stop lost-connection side-question shell take-back who-may-write earlier hang'
cases="own-turns message-ids $page_cases"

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
  *)
    echo "agent-view.sh: the case own-turns has no test for $program" >&2
    exit 2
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
*)
  [[ " $page_cases " == *" $proof "* ]] || {
    echo "agent-view.sh: $proof is no case" >&2
    usage
  }
  test=''
  needs=(LEGION_TEST_DISPATCH_PAGE LEGION_TEST_DISPATCH_AGENT LEGION_TEST_FIRST_LOGIN LEGION_TEST_FIRST_NAME
    LEGION_TEST_SECOND_LOGIN LEGION_TEST_SECOND_NAME LEGION_TEST_EVIDENCE)
  [[ $proof != hang ]] || needs+=(LEGION_TEST_FREEZE LEGION_TEST_THAW)
  [[ $proof != who-may-write ]] || needs+=(LEGION_TEST_READER_TOKEN_FILE)
  ;;
esac

missing=()
for name in "${needs[@]}"; do
  [[ -n ${!name:-} ]] || missing+=("$name")
done
((${#missing[@]} == 0)) || {
  echo "agent-view.sh: set ${missing[*]}; scripts/e2e/docs/agent-view.md says what each one names" >&2
  exit 2
}

if [[ -z $test ]]; then
  echo "agent-view.sh: the case $proof on $program, in the browser: $LEGION_TEST_DISPATCH_PAGE"
  bun "$root/scripts/e2e/lib/agent-view-page.ts" "$proof" || {
    echo "agent-view.sh: FAIL: $proof on $program" >&2
    exit 1
  }
  echo "agent-view.sh: PASS: $proof on $program"
  exit 0
fi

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
