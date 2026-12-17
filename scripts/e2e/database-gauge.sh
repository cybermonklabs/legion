#!/usr/bin/env bash
# cf-gauge: the Cloud SQL gauge's captured-response tests at this checkout's head, then each of the
# five wrong decoders, which must fail its named test with its named phrase. Run only in a builds
# Job; it needs go, git and jq, and reads no database and no network beyond Go's module proxy.
#
#   bash scripts/e2e/database-gauge.sh --output <absolute empty directory>
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
output=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    --output) output=${2:?--output needs an absolute directory}; shift 2 ;;
    *) echo "usage: --output <absolute directory>" >&2; exit 2 ;;
  esac
done
[[ "$output" = /* ]] || { echo '--output must be absolute' >&2; exit 2; }
: "${TMPDIR:?set TMPDIR to disk-backed builds scratch}"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
mkdir -p "$output"
if [ -n "$(find "$output" -mindepth 1 -maxdepth 1 -print -quit)" ]; then
  echo '--output must be empty; earlier evidence is not reused' >&2
  exit 2
fi
work=$(mktemp -d "$TMPDIR/database-gauge.XXXXXXXX")

cleanup() {
  local rc=$1
  trap - EXIT
  # Go's module cache is read-only on disk; go clean removes it before the work directory goes.
  env GOMODCACHE="$work/go-mod" go clean -modcache >/dev/null 2>&1 || :
  rm -rf "$work" || :
  run_verdict "$rc" "PASS cf-gauge; evidence: $output" "FAIL cf-gauge; evidence: $output"
}
trap 'cleanup "$?"' EXIT
mkdir -p "$output/controls" "$work/go-cache" "$work/go-mod"
export GOCACHE="$work/go-cache" GOMODCACHE="$work/go-mod" GOTMPDIR="$work"
head=$(git -C "$root" rev-parse HEAD)
printf 'head=%s\n' "$head" > "$output/source-identities.txt"

# The tests each wrong decoder names, which the head run must pass by name: a test that did not
# run is no pass.
tests=(TestTheCloudSQLGaugeDecodesTheAdmittingCapture TestTheCloudSQLGaugeDecodesTheRefusingCapture
  TestASecondPageOfOneSeriesIsRead TestReservedCoresComeFromEachSample TestASampleWithoutItsMinutesReservedCoresIsLeftOut
  TestAMissingSeriesIsAnErrorNeverZero TestAForbiddenReadNamesTheStatus TestTheTierGivesTheCurrentCores
  TestFreeDiskUsesTheSmallerOfQuotaAndSettings TestGrowableBytesFollowTheAutoResizeLimit TestThePassingReadingPassesEveryGuard)
echo "stage=head begin at=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
go -C "$root/packages/envoy" test -count=1 -v ./internal/dispatch/dbgauge/... ./cmd/dispatch-gauge-test/... 2>&1 | tee "$output/head.log"
for test in "${tests[@]}"; do
  grep -q -- "^--- PASS: $test " "$output/head.log" || { echo "the head run did not pass $test" >&2; exit 1; }
done
captures=0
for capture in admit refuse; do
  [ -f "$root/packages/envoy/internal/dispatch/dbgauge/dbgaugetest/testdata/$capture/capture.json" ] || { echo "capture $capture is missing" >&2; exit 1; }
  captures=$((captures + 1))
done

echo "stage=wrong-decoders begin at=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
go -C "$root/packages/envoy" build -o "$work/gauge-test" ./cmd/dispatch-gauge-test
"$work/gauge-test" --mode mutants --root "$root" --output "$output/mutants"
rejected=0
while IFS=$'\t' read -r mutant overlay test phrase; do
  log="$output/controls/$mutant.log"
  rc=0
  go -C "$root/packages/envoy" test -count=1 -v -overlay "$overlay" -run "^${test}\$" ./internal/dispatch/dbgauge/ > "$log" 2>&1 || rc=$?
  # A rejection is the named test failing with its phrase; a build that does not compile, a
  # missing fixture or another test's failure is not one.
  if [ "$rc" -ne 1 ] || ! grep -q -- "^--- FAIL: $test " "$log" || ! grep -qF -- "$phrase" "$log" ||
    grep -qE '\[(build|setup) failed\]' "$log"; then
    echo "wrong decoder $mutant was not rejected by $test with \"$phrase\" (exit $rc); see $log" >&2
    exit 1
  fi
  printf 'wrong decoder %s rejected by %s: %s\n' "$mutant" "$test" "$(grep -m1 -F -- "$phrase" "$log" | sed 's/^ *//')"
  rejected=$((rejected + 1))
done < <(jq -r '.mutants | to_entries[] | [.key, .value.overlay, .value.test, .value.phrase] | @tsv' "$output/mutants/identities.json")
[ "$rejected" -eq 5 ] || { echo "rejected $rejected wrong decoders, want 5" >&2; exit 1; }
printf '{"check":"cf-gauge","pass":true,"captures":%d,"wrong_decoders_rejected":%d}\n' "$captures" "$rejected" > "$output/verdict.json"
run_end
