#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${SHARED_REVIEW_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-shared-review-evidence.XXXXXXXX")}
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

check=setup
started=$SECONDS
check_started=$SECONDS
begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }
cleanup() {
  local status=$?
  trap '' INT TERM
  run_verdict "$status" \
    "shared review tmux e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "shared review tmux e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

begin prerequisites
for tool in go git python3 tmux; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[ -n "${LEGION_OMP_PATH:-}" ] && [ -x "$LEGION_OMP_PATH" ] ||
  fail 'LEGION_OMP_PATH must name the pinned Oh My Pi, an executable, which the driver runs in its panes'
[[ $("$LEGION_OMP_PATH" --help 2>&1) == *--resume-in-cwd* ]] ||
  fail "the Oh My Pi at $LEGION_OMP_PATH does not take --resume-in-cwd, which every resume the runtime makes carries"
source=$(git -C "$root" rev-parse HEAD)
printf '%s\n' "$source" >"$evidence/source-revision"
note "source $source; $(tmux -V)"
pass

begin tmux-driver
if ! LEGION_E2E_REVIEW_SOURCE=$source LEGION_E2E_REVIEW_EVIDENCE=$evidence/tmux LEGION_TEST_OMP=$LEGION_OMP_PATH \
  go -C "$root/packages/daemon" test -tags e2e -count=1 -timeout 20m -v \
    -run '^TestSharedReviewerInTmuxLive$' ./internal/runtime/tmux/ 2>&1 | tee "$evidence/tmux-driver.log"; then
  fail "tmux driver or an intended-diagnostic control failed; see $evidence/tmux-driver.log"
fi
missing=$(go_tests_passed "$evidence/tmux-driver.log" TestSharedReviewerInTmuxLive) ||
  fail "no actual --- PASS line for $missing"
for diagnostic in C53_CWD C53_EXTERNAL_DIFF C53_HEAD C53_PROVENANCE; do
  grep -Fq "PASS control $diagnostic: intended invariant rejected, all other observations passed" "$evidence/tmux-driver.log" ||
    fail "no executed intended-diagnostic control for $diagnostic"
done
for recorded in retired-review-clone former-workspace; do
  for stage in control-without-resume-in-cwd resumed-by-file resumed-by-id; do
    grep -Fq "PASS resume-directory $recorded $stage: " "$evidence/tmux-driver.log" ||
      fail "no real Oh My Pi resume-directory result for $recorded $stage"
  done
done
pass

run_end
