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
}
mode=${LEGION_FOLLOWER_CASE:-} baseline='' evidence='' sessions=21700 rounds=5 rtt=50 compile_only=0
while [ "$#" -gt 0 ]; do
  case $1 in
    --help|-h) usage; exit 0 ;;
    --compile-only) compile_only=1; shift ;;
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
case $mode in wave|distance) ;; *) refuse '--case must be wave or distance' ;; esac
[[ $baseline =~ ^[0-9a-f]{40}$ ]] || refuse '--baseline must name one full commit'
for value in "$sessions" "$rounds" "$rtt"; do [[ $value =~ ^[1-9][0-9]*$ ]] || refuse 'counts must be positive integers'; done
[ "$rtt" -ge 50 ] || refuse '--rtt-ms must be at least 50'
[ "$sessions" -le 21700 ] || refuse '--sessions must not exceed 21700'
[ "$rounds" -le 5 ] || refuse '--rounds must not exceed 5'
[ "$mode" != distance ] || [ "$sessions" -ge 12 ] || refuse 'distance requires at least 12 sessions'
[ -n "$evidence" ] || refuse '--evidence-dir is required'
for tool in go git python3 patch tar sha256sum; do command -v "$tool" >/dev/null || refuse "$tool is not on PATH"; done
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd -P)
[ ! -e "$evidence/events.jsonl" ] || refuse 'the evidence directory already contains events.jsonl'
work=$(mktemp -d "${TMPDIR:-/tmp}/login-dispatch-follower.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/baseline" "$work/patch/packages/envoy/cmd/cipherd" "$work/patch/packages/envoy/internal/cipher/natscallout" "$work/patch/packages/envoy/internal/cipher/logindb" "$work/generated" "$work/bin"
target_go_dir=$work/target-go
candidate=$(git -C "$root" rev-parse HEAD)
git -C "$root" cat-file -e "$baseline^{commit}" 2>/dev/null || git -C "$root" fetch --no-tags origin "$baseline"
git -C "$root" archive "$baseline" | tar -x -C "$work/baseline"
printf '%s\n' "$candidate" >"$evidence/candidate-commit"
printf '%s\n' "$baseline" >"$evidence/baseline-commit"
cp "$root/scripts/e2e/lib/login-dispatch-binding.patch" "$evidence/binding.patch"
git -C "$root" apply --check "$evidence/binding.patch" || refuse 'the candidate binding patch does not apply; inspect the production binding before measuring'
for file in packages/envoy/cmd/cipherd/session_paths_boot.go packages/envoy/internal/cipher/natscallout/stored_path.go; do
  cp "$root/$file" "$work/patch/$file"
done
patch --batch --forward --fuzz=0 -p1 -d "$work/patch" <"$evidence/binding.patch"
if [ "$mode" = distance ]; then
  cp "$root/scripts/e2e/lib/login-dispatch-unprepared.patch" "$evidence/unprepared.patch"
  git -C "$root" apply --check "$evidence/unprepared.patch" || refuse 'the preparation control patch does not apply'
  cp "$root/packages/envoy/internal/cipher/logindb/logindb.go" "$work/patch/packages/envoy/internal/cipher/logindb/logindb.go"
  patch --batch --forward --fuzz=0 -p1 -d "$work/patch" <"$evidence/unprepared.patch"
fi
target_go_materialize "$root" \
  "$root/scripts/e2e/lib/login-dispatch-binding.go.txt" "$work/generated/binding.go" \
  "$root/scripts/e2e/lib/login-dispatch-driver.go.txt" "$work/generated/driver_test.go" \
  "$root/scripts/e2e/lib/login-dispatch-measure.go.txt" "$work/generated/measure_test.go" \
  "$root/scripts/e2e/lib/login-dispatch-network.go.txt" "$work/generated/network_test.go"
cat >"$work/generated/direct.go" <<'GO'
package testnats
func (s *Server) DirectAddress() (string, error) { return s.address() }
GO
python3 - "$root" "$work" <<'PY'
import json
import pathlib
import sys
root, work = map(pathlib.Path, sys.argv[1:])
production = {str(root / name): str(work / "patch" / name) for name in (
    "packages/envoy/cmd/cipherd/session_paths_boot.go",
    "packages/envoy/internal/cipher/natscallout/stored_path.go")}
production[str(root / "packages/envoy/cmd/cipherd/zz_follower_binding.go")] = str(work / "generated/binding.go")
(work / "binding.json").write_text(json.dumps({"Replace": production}))
if (work / "patch/packages/envoy/internal/cipher/logindb/logindb.go").exists():
    unprepared = dict(production)
    unprepared[str(root / "packages/envoy/internal/cipher/logindb/logindb.go")] = str(work / "patch/packages/envoy/internal/cipher/logindb/logindb.go")
    (work / "unprepared.json").write_text(json.dumps({"Replace": unprepared}))
tests = {str(root / ("packages/envoy/cmd/cipherd/zz_follower_" + name + "_test.go")):
         str(work / ("generated/" + name + "_test.go")) for name in ("driver", "measure", "network")}
tests[str(root / "packages/envoy/internal/testnats/zz_follower_direct.go")] = str(work / "generated/direct.go")
(work / "driver.json").write_text(json.dumps({"Replace": tests}))
PY
flags=(-tags cipher_test_time_unit,testhooks -ldflags '-X main.nativeGrantBuild=test.native.SESSION.>,_INBOX.>')
go -C "$root/packages/envoy" build -buildvcs=true -overlay "$work/binding.json" "${flags[@]}" -o "$work/bin/candidate" ./cmd/cipherd
go -C "$work/baseline/packages/envoy" build -buildvcs=false "${flags[@]}" -o "$work/bin/baseline" ./cmd/cipherd
go -C "$root/packages/envoy" test -tags testhooks -overlay "$work/driver.json" -c -o "$work/bin/driver.test" ./cmd/cipherd
binaries=(candidate baseline driver.test)
if [ "$mode" = distance ]; then
  go -C "$root/packages/envoy" build -buildvcs=true -overlay "$work/unprepared.json" "${flags[@]}" -o "$work/bin/unprepared" ./cmd/cipherd
  binaries+=(unprepared)
fi
for binary in "${binaries[@]}"; do sha256sum "$work/bin/$binary"; go version -m "$work/bin/$binary" >"$evidence/$binary-buildinfo.txt"; done
cp "$work/generated/"* "$evidence/"
printf '%s\n' 'binding=overlay qualifying=false'
if [ "$compile_only" = 1 ]; then printf '%s\n' 'Compiled both auth services and the driver; no load result.'; exit 0; fi
[ -n "${LEGION_TEST_PG_DSN:-}" ] || refuse 'LEGION_TEST_PG_DSN must name an isolated PostgreSQL server'
host=''
require_loopback_env host LEGION_TEST_PG_DSN 'the proof creates and drops its own databases' || refuse "$host"
export BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
export LEGION_FOLLOWER_CASE=$mode LEGION_FOLLOWER_BASELINE=$baseline LEGION_FOLLOWER_COMMIT=$candidate
export LEGION_FOLLOWER_EVIDENCE=$evidence LEGION_FOLLOWER_SESSIONS=$sessions LEGION_FOLLOWER_ROUNDS=$rounds LEGION_FOLLOWER_RTT_MS=$rtt
export LEGION_FOLLOWER_CANDIDATE_BINARY=$work/bin/candidate LEGION_FOLLOWER_BASELINE_BINARY=$work/bin/baseline
export LEGION_FOLLOWER_UNPREPARED_BINARY=$work/bin/unprepared
status=0
(cd "$root/packages/envoy/cmd/cipherd" && "$work/bin/driver.test" -test.run '^TestFollowerLoad$' -test.count=1 -test.v -test.timeout=150m) >"$evidence/driver.log" 2>&1 || status=$?
cat "$evidence/driver.log"
judge_status=0
python3 "$root/scripts/e2e/lib/login-dispatch-judge.py" "$evidence/events.jsonl" "$evidence/summary.json" || judge_status=$?
[ "$status" = 0 ] && [ "$judge_status" = 0 ]
