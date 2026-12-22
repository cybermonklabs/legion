#!/usr/bin/env bash
# Run the whole-daemon v-controller proof off this machine through daemon-go-job.sh.
# With --control, run one mutated proof first, then the unmodified proof.
# See scripts/e2e/docs/v-controller.md. The backlog and todo points and the registry proof
# (TestTheDaemonKeepsOpenStepsWhenADeploymentDropsARoleOrModel) are Agents B's (#11585).
#
#   LEGION_BUILD_JOB_SETTINGS=<settings.json> \
#     bash scripts/e2e/v-controller.sh --ref <commit> [--control idle-release|hand-over-gate|stored-suspension] [--out <dir>]
#
# Its last line is PASS, `control bites at <point>`, or `FAIL ...`; it exits 0 for the first two, 1
# for a FAIL, 2 for an input it refuses and 3 when a Job gave no evidence.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
usage="usage: scripts/e2e/v-controller.sh --ref <commit> [--control idle-release|hand-over-gate|stored-suspension] [--out <dir>]"
refuse() {
  echo "v-controller: $*" >&2
  exit 2
}
test_name=TestTheDaemonKeepsOneSessionOnEachOpenStep
control_log=v-controller-daemon.log
points=("two tasks at one time" "kill" "start again" "quiet past the old sleep" "quiet past the old backstop"
  "ready task in another agent's turn")
ref='' control='' out=''
while [ "$#" -gt 0 ]; do
  case $1 in
    --ref | --control | --out)
      [ "$#" -ge 2 ] && [[ -n $2 && $2 != --* ]] || refuse "$1 needs a value; $usage"
      case $1 in --ref) ref=$2 ;; --control) control=$2 ;; --out) out=$2 ;; esac
      shift 2
      ;;
    -h | --help)
      echo "$usage"
      exit 0
      ;;
    *) refuse "unknown argument $1; $usage" ;;
  esac
done
[ -n "$ref" ] || refuse "--ref is required; $usage"
case $control in
  '') ;;
  idle-release)
    point="quiet past the old sleep"
    sentence="quiet past the old sleep: .* on the open step of task [ab] is not running in its process "
    ;;
  hand-over-gate)
    point="ready task in another agent's turn"
    sentence="ready task in another agent's turn: the first task of .* did not reach it within 10s of its ready while .* was in a turn"
    ;;
  stored-suspension)
    point="kill"
    sentence="kill: the daemon made no start of .* within 2m0s after its process died on the open step of task a"
    ;;
  *) refuse "no control is named $control; $usage" ;;
esac
for tool in git jq sha256sum; do
  command -v "$tool" >/dev/null || refuse "$tool is not on PATH"
done
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
commit=$(git -C "$root" rev-parse --verify --quiet "$ref^{commit}") || refuse "$ref is no commit of $root"
patch=''
if [ -n "$control" ]; then
  patch=$root/scripts/e2e/v-controller-$control.patch
  [ -f "$patch" ] || refuse "no patch $patch"
  index=$(mktemp "${TMPDIR:-/tmp}/v-controller-index.XXXXXX")
  GIT_INDEX_FILE=$index git -C "$root" read-tree "$commit"
  if ! GIT_INDEX_FILE=$index git -C "$root" apply --cached --check "$patch" 2>/dev/null; then
    rm -f "$index"
    refuse "the control does not apply at $commit: regenerate it"
  fi
  rm -f "$index"
  echo "control $control: $patch sha256=$(sha256sum "$patch" | cut -d ' ' -f1)"
fi
if [ -z "$out" ]; then
  out=$(mktemp -d "${TMPDIR:-/tmp}/v-controller.XXXXXX")
elif [ -e "$out" ]; then
  [ -d "$out" ] && [ -z "$(find "$out" -mindepth 1 -maxdepth 1 -print -quit)" ] || refuse "--out must name a new or empty directory: $out"
fi
mkdir -p "$out"
echo "commit $commit, evidence $out"

# run_job DIR [PATCH] runs the test in one Job, its evidence in DIR and the client's own output in
# DIR.client.log, and writes the client's exit status to DIR.status.
run_job() {
  local dir=$1 status=0
  local -a patched=()
  if [ -n "${2:-}" ]; then
    patched=(--patch "$2")
  fi
  bash "$root/scripts/e2e/daemon-go-job.sh" --ref "$commit" --step "packages/daemon:./internal/daemon:$test_name" \
    --timeout 20m "${patched[@]}" --out "$dir" >"$dir.client.log" 2>&1 || status=$?
  echo "$status" >"$dir.status"
}

# test_output DIR writes the test's own output, decoded from the step's `go test -json` log, to
# DIR/test.txt.
test_output() {
  jq -r 'select(.Action == "output") | .Output // empty' "$1/step-1.log" >"$1/test.txt" 2>/dev/null
}

# failures prints each line of the test's own failures in DIR/test.txt: each starts with a point's
# name or UNKNOWN, which tells them from the lines the test only logs.
failures() {
  local alternatives='UNKNOWN ' point
  for point in "${points[@]}"; do alternatives+="|$point: "; done
  grep -E "^ +open_step_sessions_test\.go:[0-9]+: ($alternatives)" "$1/test.txt" | sed -E 's/^ +//' || true
}

# passed DIR says why the run in DIR is no pass, on stdout, and returns 1; it returns 0, printing
# nothing, for a run whose Job passed the test, whose own `--- PASS` line stands, and which printed
# the `ok` line of every point. A -run that matched nothing, or a test that skipped, prints no
# `--- PASS` line and no point.
passed() {
  local dir=$1 status missing point
  status=$(cat "$dir.status")
  [ "$status" -eq 0 ] && grep -qE "^RESULT $test_name pass packages=" "$dir.client.log" ||
    { echo "its Job's verdict is not a pass of $test_name (exit $status; $dir.client.log)"; return 1; }
  test_output "$dir" || { echo "its step log could not be decoded ($dir/step-1.log)"; return 1; }
  missing=$(go_tests_passed "$dir/test.txt" "$test_name") || { echo "no --- PASS line for $missing"; return 1; }
  for point in "${points[@]}"; do
    grep -qE "^ok $point \([0-9]+s\)$" "$dir/test.txt" || { echo "no ok line for the point $point"; return 1; }
  done
  [ -s "$dir/artifacts/$control_log" ] || { echo "its daemon log $control_log was not collected"; return 1; }
  ! grep -q 'v-controller mutation:' "$dir/artifacts/$control_log" ||
    { echo "its daemon logged a mutation in $control_log"; return 1; }
}

# bites DIR says, on stdout, why the control's run in DIR is no bite and returns 1, or prints its
# failure and returns 0 for a bite: the run failed, its daemon logged the mutation, it printed the
# ok line of every point before the control's point and not that point's, and its first failure is
# the control's own sentence.
bites() {
  local dir=$1 status before failure
  status=$(cat "$dir.status")
  if [ "$status" -ne 1 ] || ! grep -qE "^RESULT $test_name fail packages=" "$dir.client.log"; then
    echo "its Job did not fail $test_name (exit $status; $dir.client.log)"
    return 1
  fi
  test_output "$dir" || { echo "its step log could not be decoded ($dir/step-1.log)"; return 1; }
  grep -q 'v-controller mutation:' "$dir/artifacts/$control_log" 2>/dev/null ||
    { echo "its daemon logged no line of the mutation, so the mutated code did not run"; return 1; }
  for before in "${points[@]}"; do
    [ "$before" != "$point" ] || break
    grep -qE "^ok $before \([0-9]+s\)$" "$dir/test.txt" || { echo "it failed before $point: no ok line for $before"; return 1; }
  done
  ! grep -qE "^ok $point \([0-9]+s\)$" "$dir/test.txt" || { echo "the point $point passed"; return 1; }
  failure=$(failures "$dir")
  failure=${failure%%$'\n'*}
  [ -n "$failure" ] || { echo "it printed no failure of a point"; return 1; }
  [[ $failure =~ $sentence ]] || { echo "its first failure is not the control's sentence: $failure"; return 1; }
  echo "$failure"
}

no_evidence() {
  if [ "$(cat "$1.status")" -eq 3 ]; then
    echo "UNKNOWN its Job gave no evidence ($1.client.log)"
    exit 3
  fi
}

if [ -z "$control" ]; then
  run_job "$out/run"
  no_evidence "$out/run"
  echo "== the run: $(grep -E '^(Job |RESULT |VERDICT )' "$out/run.client.log" | tr '\n' ' ')"
  if why=$(passed "$out/run"); then
    echo PASS
    exit 0
  fi
  echo "FAIL $why"
  exit 1
fi

run_job "$out/control-$control" "$patch"
no_evidence "$out/control-$control"
echo "== the run with the control $control: $(grep -E '^(Job |RESULT |VERDICT )' "$out/control-$control.client.log" | tr '\n' ' ')"
if ! said=$(bites "$out/control-$control"); then
  echo "FAIL no control: $said"
  exit 1
fi
run_job "$out/run"
no_evidence "$out/run"
echo "== the run at $commit: $(grep -E '^(Job |RESULT |VERDICT )' "$out/run.client.log" | tr '\n' ' ')"
if ! why=$(passed "$out/run"); then
  echo "FAIL no control: the run at $commit without the patch is no pass: $why"
  exit 1
fi
echo "   $said"
echo "control bites at $point"
