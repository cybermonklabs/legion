#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
# shellcheck source-path=SCRIPTDIR source=lib/target-go.sh
. "$root/scripts/e2e/lib/target-go.sh"
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"

refuse() { printf 'login-dispatch-follower: %s\n' "$*" >&2; exit 2; }
usage() {
  printf '%s\n' 'Usage: bash scripts/e2e/login-dispatch-follower.sh --case wave|distance --baseline <full commit> --evidence-dir <directory>'
  printf '%s\n' 'Optional: --sessions <count> --rounds <count> --rtt-ms <milliseconds> --compile-only'
  printf '%s\n' '       bash scripts/e2e/login-dispatch-follower.sh --case dispatch-outage [--short] [--evidence-dir <directory>] [--compile-only]'
}
mode=${LEGION_FOLLOWER_CASE:-} baseline='' evidence='' sessions='' rounds='' rtt='' compile_only=0 form=full
while [ "$#" -gt 0 ]; do
  case $1 in
    --help|-h) usage; exit 0 ;;
    --compile-only) compile_only=1; shift ;;
    --short) form=short; shift ;;
    --case|--baseline|--evidence-dir|--sessions|--rounds|--rtt-ms)
      [ "$#" -ge 2 ] && [ -n "$2" ] || refuse "$1 requires a value"
      case $1 in
        --case) mode=$2 ;;
        --baseline) baseline=$2 ;;
        --evidence-dir) evidence=$2 ;;
        --sessions) sessions=$2 ;;
        --rounds) rounds=$2 ;;
        --rtt-ms) rtt=$2 ;;
      esac
      shift 2 ;;
    *) refuse "unknown argument: $1" ;;
  esac
done
case $mode in
  wave|distance)
    [ "$form" = full ] || refuse '--short belongs to dispatch-outage alone'
    [[ $baseline =~ ^[0-9a-f]{40}$ ]] || refuse '--baseline must name one full commit'
    [ -n "$evidence" ] || refuse '--evidence-dir is required'
    tools=(go git python3 patch tar sha256sum) ;;
  dispatch-outage)
    [ -z "$baseline$sessions$rounds$rtt" ] || refuse 'dispatch-outage takes no baseline and no load'
    tools=(go git python3 sha256sum) ;;
  *) refuse '--case must be wave, distance or dispatch-outage' ;;
esac
sessions=${sessions:-21700} rounds=${rounds:-5} rtt=${rtt:-50}
for value in "$sessions" "$rounds" "$rtt"; do [[ $value =~ ^[1-9][0-9]*$ ]] || refuse 'counts must be positive integers'; done
[ "$rtt" -ge 50 ] || refuse '--rtt-ms must be at least 50'
[ "$sessions" -le 21700 ] || refuse '--sessions must not exceed 21700'
[ "$rounds" -le 5 ] || refuse '--rounds must not exceed 5'
[ "$mode" != distance ] || [ "$sessions" -ge 12 ] || refuse 'distance requires at least 12 sessions'
for tool in "${tools[@]}"; do command -v "$tool" >/dev/null || refuse "$tool is not on PATH"; done
[ -n "$evidence" ] || evidence=$(mktemp -d "${TMPDIR:-/tmp}/login-dispatch-follower-evidence.XXXXXXXX")
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd -P)
[ ! -e "$evidence/events.jsonl" ] || refuse 'the evidence directory already contains events.jsonl'
work=$(mktemp -d "${TMPDIR:-/tmp}/login-dispatch-follower.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/baseline" "$work/patch/packages/envoy/internal/cipher/logindb" "$work/generated" "$work/bin"
target_go_dir=$work/target-go
candidate=$(git -C "$root" rev-parse HEAD)
printf '%s\n' "$candidate" >"$evidence/candidate-commit"
if [ "$mode" != dispatch-outage ]; then
  git -C "$root" cat-file -e "$baseline^{commit}" 2>/dev/null || git -C "$root" fetch --no-tags origin "$baseline"
  git -C "$root" archive "$baseline" | tar -x -C "$work/baseline"
  printf '%s\n' "$baseline" >"$evidence/baseline-commit"
fi
if [ "$mode" = distance ]; then
  cp "$root/scripts/e2e/lib/login-dispatch-unprepared.patch" "$evidence/unprepared.patch"
  git -C "$root" apply --check "$evidence/unprepared.patch" || refuse 'the preparation control patch does not apply'
  cp "$root/packages/envoy/internal/cipher/logindb/logindb.go" "$work/patch/packages/envoy/internal/cipher/logindb/logindb.go"
  patch --batch --forward --fuzz=0 -p1 -d "$work/patch" <"$evidence/unprepared.patch"
fi
target_go_materialize "$root" \
  "$root/scripts/e2e/lib/login-dispatch-driver.go.txt" "$work/generated/driver_test.go" \
  "$root/scripts/e2e/lib/login-dispatch-measure.go.txt" "$work/generated/measure_test.go" \
  "$root/scripts/e2e/lib/login-dispatch-network.go.txt" "$work/generated/network_test.go" \
  "$root/scripts/e2e/lib/login-dispatch-outage.go.txt" "$work/generated/outage_test.go" \
  "$root/scripts/e2e/lib/login-dispatch-stops.go.txt" "$work/generated/stops_test.go"
cat >"$work/generated/direct.go" <<'GO'
package testnats
func (s *Server) DirectAddress() (string, error) { return s.address() }
GO
python3 - "$root" "$work" <<'PY'
import json
import pathlib
import sys
root, work = map(pathlib.Path, sys.argv[1:])
production = {}
if (work / "patch/packages/envoy/internal/cipher/logindb/logindb.go").exists():
    production[str(root / "packages/envoy/internal/cipher/logindb/logindb.go")] = str(work / "patch/packages/envoy/internal/cipher/logindb/logindb.go")
    (work / "unprepared.json").write_text(json.dumps({"Replace": production}))
tests = {str(root / ("packages/envoy/cmd/cipherd/zz_follower_" + name + "_test.go")):
         str(work / ("generated/" + name + "_test.go")) for name in ("driver", "measure", "network", "outage", "stops")}
tests[str(root / "packages/envoy/internal/testnats/zz_follower_direct.go")] = str(work / "generated/direct.go")
(work / "driver.json").write_text(json.dumps({"Replace": tests}))
PY
flags=(-tags cipher_test_time_unit,testhooks -ldflags '-X main.nativeGrantBuild=test.native.SESSION.>,_INBOX.>')
go -C "$root/packages/envoy" test -tags testhooks -overlay "$work/driver.json" -c -o "$work/bin/driver.test" ./cmd/cipherd
binding=test-process binaries=(driver.test)
if [ "$mode" != dispatch-outage ]; then
  go -C "$root/packages/envoy" build -buildvcs=true "${flags[@]}" -o "$work/bin/candidate" ./cmd/cipherd
  go -C "$work/baseline/packages/envoy" build -buildvcs=false "${flags[@]}" -o "$work/bin/baseline" ./cmd/cipherd
  binding=production binaries+=(candidate baseline)
  for more in ${LEGION_FOLLOWER_MORE:-}; do
    # NAME=COMMIT, or NAME=COMMIT:PATCH with a patch of the repository that makes a control of COMMIT
    commit=${more#*=} change=''
    [[ $commit != *:* ]] || change=$root/${commit#*:} commit=${commit%%:*}
    mkdir -p "$work/more-${more%%=*}"
    git -C "$root" cat-file -e "$commit^{commit}" 2>/dev/null || git -C "$root" fetch --no-tags origin "$commit"
    git -C "$root" archive "$commit" | tar -x -C "$work/more-${more%%=*}"
    [ -z "$change" ] || patch --batch --forward --fuzz=0 -p1 -d "$work/more-${more%%=*}" <"$change"
    go -C "$work/more-${more%%=*}/packages/envoy" build -buildvcs=false "${flags[@]}" -o "$work/bin/${more%%=*}" ./cmd/cipherd
    binaries+=("${more%%=*}")
  done
fi
if [ "$mode" = distance ]; then
  go -C "$root/packages/envoy" build -buildvcs=true -overlay "$work/unprepared.json" "${flags[@]}" -o "$work/bin/unprepared" ./cmd/cipherd
  binaries+=(unprepared)
fi
for binary in "${binaries[@]}"; do sha256sum "$work/bin/$binary"; go version -m "$work/bin/$binary" >"$evidence/$binary-buildinfo.txt"; done
cp "$work/generated/"* "$evidence/"
printf 'binding=%s\n' "$binding"
if [ "$compile_only" = 1 ]; then printf 'Compiled %s; no result.\n' "${binaries[*]}"; exit 0; fi
test=TestFollowerOutage limit=20m
if [ "$mode" = dispatch-outage ]; then
  LEGION_TEST_PG_DSN=${LEGION_TEST_PG_DSN:-${DATABASE_URL:-}}
else
  "$work/bin/driver.test" -test.run '^TestFollower(TCPStat|Dials)$' -test.count=1
  test=TestFollowerLoad limit=150m
fi
[ -n "${LEGION_TEST_PG_DSN:-}" ] || refuse 'LEGION_TEST_PG_DSN must name an isolated PostgreSQL server'
host=''
require_loopback_env host LEGION_TEST_PG_DSN 'the proof creates and drops its own databases' || refuse "$host"
export BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
export LEGION_FOLLOWER_CASE=$mode LEGION_FOLLOWER_FORM=$form LEGION_FOLLOWER_BASELINE=$baseline LEGION_FOLLOWER_COMMIT=$candidate
export LEGION_FOLLOWER_EVIDENCE=$evidence LEGION_FOLLOWER_SESSIONS=$sessions LEGION_FOLLOWER_ROUNDS=$rounds LEGION_FOLLOWER_RTT_MS=$rtt
export LEGION_FOLLOWER_CANDIDATE_BINARY=$work/bin/candidate LEGION_FOLLOWER_BASELINE_BINARY=$work/bin/baseline
export LEGION_FOLLOWER_UNPREPARED_BINARY=$work/bin/unprepared
status=0
(cd "$root/packages/envoy/cmd/cipherd" && "$work/bin/driver.test" -test.run "^$test\$" -test.count=1 -test.v -test.timeout="$limit") >"$evidence/driver.log" 2>&1 || status=$?
cat "$evidence/driver.log"
judge_status=0
python3 "$root/scripts/e2e/lib/login-dispatch-judge.py" "$evidence/events.jsonl" "$evidence/summary.json" || judge_status=$?
if [ "$form" = full ] && [ -n "${LEGION_E2E_CASE_RECEIPTS:-}" ] && grep -q '"case": "dispatch-outage"' "$evidence/summary.json"; then
  printf '%s\n' dispatch-outage >>"$LEGION_E2E_CASE_RECEIPTS"
fi
[ "$status" = 0 ] && [ "$judge_status" = 0 ]
