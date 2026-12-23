#!/usr/bin/env bash



set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
control=false
while [ $# -gt 0 ]; do
  case "$1" in
    --control)
      control=true
      shift
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --control alone" >&2
      exit 2
      ;;
  esac
done
if [ -z "${LEGION_OMP_PATH:-}" ]; then
  echo "FAIL setup: LEGION_OMP_PATH is required: it names the Oh My Pi every pane of this proof runs (an absolute executable path). This proof launches real agents and guesses no build." >&2
  exit 1
fi
if [ ! -x "$LEGION_OMP_PATH" ]; then
  echo "FAIL setup: LEGION_OMP_PATH ($LEGION_OMP_PATH) is not an executable file" >&2
  exit 1
fi
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# shellcheck source-path=SCRIPTDIR source=lib/copy-checkout.sh
. "$root/scripts/e2e/lib/copy-checkout.sh"

test_name=TestABusyAgentIsSentItsTaskOnceAndARelaunchSaysWhatItEndedLive

control_patches=(newer-waits no-kind-words no-ended-work)
control_failures=(
  'newer-task accepted'
  'relaunch-subagent-worker sentence'
  'relaunch-subagent-architect sentence'
  'relaunch-task claim-row'
)

control_work=''
control_evidence=''

control_cleanup() {
  local status=$?
  [ -z "$control_work" ] || rm -rf "$control_work"
  run_verdict "$status" \
    "busy relaunch delivery negative control: PASS in $((SECONDS - started))s (evidence: $control_evidence)" \
    "busy relaunch delivery negative control: FAIL at $check after $((SECONDS - started))s (evidence: $control_evidence)"
}

negative_control() {
  local name patch_file status expected step assertion line detail tool db_host
  started=$SECONDS
  control_evidence=${BUSY_RELAUNCH_DELIVERY_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-busy-relaunch-delivery-control-evidence.XXXXXXXX")}
  mkdir -p "$control_evidence"
  trap control_cleanup EXIT
  transcript_to "$control_evidence/negative-control.log"

  begin control-tree
  [ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
    refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL the daemon migrates and runs on (postgres://<user>@<host>:<port>/<database>?sslmode=disable). This script starts no database."
  for tool in git tar bun patch sha256sum python3; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  unset PGHOSTADDR PGSERVICE PGSERVICEFILE
  require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops a database there" ||
    refuse "$db_host"
  control_work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-busy-relaunch-delivery-control.XXXXXXXX")
  copy_checkout "$root" "$control_work" ||
    fail "could not copy this checkout into $control_work"
  : >"$control_evidence/control-source.sha256"
  for name in "${control_patches[@]}"; do
    patch_file=$root/scripts/e2e/controls/busy-relaunch-delivery/$name.patch
    [ -f "$patch_file" ] || fail "the control patch $patch_file is missing from this checkout"
    patch --batch --forward --fuzz=0 -p1 -d "$control_work" <"$patch_file" ||
      fail "the control patch $name does not apply to this checkout"
    cp "$patch_file" "$control_evidence/$name.patch"
    sha256sum "$patch_file" >>"$control_evidence/control-source.sha256"
  done
  (cd "$control_work" && bun install --frozen-lockfile --ignore-scripts) >"$control_evidence/bun-install.log" 2>&1 ||
    fail "bun install in the copy failed; see $control_evidence/bun-install.log"
  note "this checkout copied to $control_work with node_modules of its own, and the control patches ${control_patches[*]} applied"
  pass

  rm -f "$control_evidence/proof.log"
  set +e
  (
    set -e
    root=$control_work
    # Build from the patched tree, not a driver handed in for the unmodified checkout.
    unset LEGION_E2E_DRIVER LEGION_E2E_CHECKOUT_ROOT
    export LEGION_E2E_REPO_ROOT="$control_work"
    live_daemon_proof "busy relaunch delivery with its control patches" busy-relaunch-delivery-control "$test_name" "$control_evidence"
  )
  status=$?
  set -e
  if [ "$status" -eq 2 ]; then
    check='control-run'
    exit 2
  fi

  begin negative-control
  [ "$status" -ne 0 ] || fail "the run with the control patches planted passed every step, so this proof tells them from this checkout in nothing"
  grep -q '^== relaunch-task$' "$control_evidence/proof.log" 2>/dev/null ||
    fail "the run with the control patches planted reached no last step: it failed before its proof; see $control_evidence/transcript.log"
  for expected in "${control_failures[@]}"; do
    step=${expected% *}
    assertion=${expected#* }
    line=$(grep -m1 -E "^FAIL $step at " "$control_evidence/proof.log") ||
      fail "$step passed with the control patches planted; it was to fail at $assertion"
    case "$line" in
      "FAIL $step at $assertion ("*) ;;
      *) fail "$step failed with the control patches planted elsewhere than at $assertion: $line" ;;
    esac
    detail=$(awk -v step="$step" -v said=": $assertion: " '
      $0 == "== " step { inside = 1; next }
      inside && index($0, "FAIL " step " at ") == 1 { exit }
      inside && $0 ~ /busy_relaunch_live_test\.go:[0-9]+: / && index($0, said) { print; exit }
    ' "$control_evidence/proof.log")
    note "$line"
    note "  ${detail#"${detail%%[![:space:]]*}"}"
  done
  for step in busy-late-turn busy-own-turn idle-control; do
    line=$(grep -m1 -E "^(ok|FAIL) $step " "$control_evidence/proof.log") || line="no outcome for $step"
    note "as it came: $line"
  done
  pass
  run_end
}

if [ "$control" = false ]; then
  live_daemon_proof 'busy relaunch delivery' busy-relaunch-delivery "$test_name" \
    "${BUSY_RELAUNCH_DELIVERY_EVIDENCE_DIR:-}"
else
  negative_control
fi
