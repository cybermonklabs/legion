#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
base_commit=''
base_given=false
while [ $# -gt 0 ]; do
  case "$1" in
    --base-commit)
      if [ $# -lt 2 ]; then
        echo "FAIL setup: --base-commit takes the commit the negative control's tree is taken from" >&2
        exit 2
      fi
      base_commit=$2
      base_given=true
      shift 2
      ;;
    --base-commit=*)
      base_commit=${1#--base-commit=}
      base_given=true
      shift
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --base-commit <rev> alone" >&2
      exit 2
      ;;
  esac
done
if [ "$base_given" = true ] && [ -z "$base_commit" ]; then
  echo "FAIL setup: --base-commit was given an empty commit; it takes the commit the negative control's tree is taken from" >&2
  exit 2
fi
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

test_name=TestParkedPromptLive
driver_file=packages/daemon/internal/daemon/parked_prompt_live_test.go

base_failures=(
  'the newer task during the send|replaced-during-send|the newer task was answered 200'
  'the send with no answer|no-failed-send|the pending task counts sendFailures 1'
  'the turn that never starts|no-prompt-line|the log holds no line'
)

base_passes='the lost connection'

base_work=''
base_evidence=''

control_cleanup() {
  local status=$?
  [ -z "$base_work" ] || rm -rf "$base_work"
  run_verdict "$status" \
    "parked prompt negative control: PASS in $((SECONDS - started))s (evidence: $base_evidence)" \
    "parked prompt negative control: FAIL at $check after $((SECONDS - started))s (evidence: $base_evidence)"
}

outcome_line() {
  awk -v want="$1 $2" 'index($0, want) == 1 { print; exit }' "$base_evidence/proof.log"
}

assertion_record() {
  awk -v want="ASSERTION $1|$2|" 'index($0, want) == 1 { print substr($0, length(want) + 1); exit }' "$base_evidence/proof.log"
}

negative_control() {
  local base_sha status expected step assertion words line failed_at record
  started=$SECONDS
  base_evidence=${PARKED_PROMPT_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-parked-prompt-base-evidence.XXXXXXXX")}
  mkdir -p "$base_evidence"
  trap control_cleanup EXIT
  transcript_to "$base_evidence/negative-control.log"

  begin base-tree
  require_test_pg_dsn git tar python3
  base_sha=$(git -C "$root" rev-parse --verify "$base_commit^{commit}" 2>/dev/null) ||
    refuse "--base-commit '$base_commit' names no commit of this repository"
  base_work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-parked-prompt-base.XXXXXXXX")
  git -C "$root" archive "$base_sha" | tar -x -C "$base_work" ||
    fail "could not take the tree of $base_sha"
  cp "$root/$driver_file" "$base_work/$driver_file" ||
    fail "could not lay $driver_file over the tree of $base_sha"
  note "the tree of $base_sha in $base_work, with this checkout's $driver_file laid over it"
  pass

  rm -f "$base_evidence/proof.log"
  set +e
  (
    set -e
    root=$base_work
    live_daemon_proof "parked prompt at ${base_sha:0:12}" parked-prompt-base "$test_name" "$base_evidence"
  )
  status=$?
  set -e
  if [ "$status" -eq 2 ]; then
    check=base-run
    exit 2
  fi

  begin negative-control
  [ "$status" -ne 0 ] || fail "the run over $base_sha passed every step, so this proof tells it from this checkout in nothing"
  grep -qxF "== $base_passes" "$base_evidence/proof.log" 2>/dev/null ||
    fail "the run over $base_sha reached no last step: it failed before its proof; see $base_evidence/transcript.log"
  for expected in "${base_failures[@]}"; do
    IFS='|' read -r step assertion words <<<"$expected"
    line=$(outcome_line FAIL "$step at ")
    [ -n "$line" ] || fail "$step passed over $base_sha; it was to fail at $assertion"
    failed_at=${line#"FAIL $step at "}
    failed_at=${failed_at% (*}
    [ "$failed_at" = "$assertion" ] || fail "$step failed over $base_sha elsewhere than at $assertion: $line"
    record=$(assertion_record "$step" "$assertion")
    case "$record" in
      *"$words"*) ;;
      *) fail "$step failed over $base_sha at $assertion, but its record does not say '$words': ${record:-no ASSERTION record of it}" ;;
    esac
    note "$line"
    note "  ASSERTION $step|$assertion|$record"
  done
  line=$(outcome_line ok "$base_passes (")
  [ -n "$line" ] || fail "$base_passes did not pass over $base_sha: $(outcome_line FAIL "$base_passes at ")"
  note "$line"
  pass
  run_end
}

if [ -z "$base_commit" ]; then
  live_daemon_proof 'parked prompt' parked-prompt "$test_name" "${PARKED_PROMPT_EVIDENCE_DIR:-}"
else
  negative_control
fi
