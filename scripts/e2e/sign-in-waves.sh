#!/usr/bin/env bash
set -euo pipefail
unset PGHOSTADDR PGSERVICE PGSERVICEFILE

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
# shellcheck source-path=SCRIPTDIR source=lib/target-go.sh
. "$root/scripts/e2e/lib/target-go.sh"
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/sign-in-waves-postgres.sh
. "$root/scripts/e2e/lib/sign-in-waves-postgres.sh"

refuse() { printf 'sign-in-waves: %s\n' "$*" >&2; exit 2; }
usage() {
  printf '%s\n' 'Usage: bash scripts/e2e/sign-in-waves.sh --baseline <full commit> --evidence-dir <directory>'
  printf '%s\n' 'Optional: --sessions <count> --rounds <count> --hangs <milliseconds,...> --ended-rows <count> --copies <count> --processors <count> --pool-connections <count> --commit-us <microseconds> --projects <count> --judge --compile-only'
  printf '%s\n' 'Environment: LEGION_WAVES_MORE="<name>=<commit> ..." for more sides, LEGION_WAVES_PLAN=stops|alone'
  printf '%s\n' "Limits: the median wave's last sign-in takes at most 1.2 times that of the old path up to 500 ms, and above that at most the baseline's ratio and 0.1"
  printf '%s\n' 'Saved events: python3 scripts/e2e/lib/sign-in-waves-judge.py <events.jsonl> <summary.json> judges them again'
}
baseline='' evidence='' sessions=21700 rounds=5 hangs=0,200,500,1000 ended_rows=0 copies='' processors='' pool='' commit_us='' projects=1 judge=0 compile_only=0
while [ "$#" -gt 0 ]; do
  case $1 in
    --help|-h) usage; exit 0 ;;
    --compile-only) compile_only=1; shift ;;
    --judge) judge=1; shift ;;
    --baseline|--evidence-dir|--sessions|--rounds|--hangs|--ended-rows|--copies|--processors|--pool-connections|--commit-us|--projects)
      [ "$#" -ge 2 ] && [ -n "$2" ] || refuse "$1 requires a value"
      case $1 in
        --baseline) baseline=$2 ;;
        --evidence-dir) evidence=$2 ;;
        --sessions) sessions=$2 ;;
        --rounds) rounds=$2 ;;
        --hangs) hangs=$2 ;;
        --ended-rows) ended_rows=$2 ;;
        --copies) copies=$2 ;;
        --processors) processors=$2 ;;
        --pool-connections) pool=$2 ;;
        --commit-us) commit_us=$2 ;;
        --projects) projects=$2 ;;
      esac
      shift 2 ;;
    *) refuse "unknown argument: $1" ;;
  esac
done
[[ $baseline =~ ^[0-9a-f]{40}$ ]] || refuse '--baseline must name one full commit'
[ -n "$evidence" ] || refuse '--evidence-dir is required'
[[ $sessions =~ ^[1-9][0-9]*$ && $rounds =~ ^[1-9][0-9]*$ ]] || refuse '--sessions and --rounds must be positive integers'
[ "$sessions" -le 21700 ] || refuse '--sessions must not exceed 21700'
[[ $hangs =~ ^[0-9]+(,[0-9]+)*$ ]] || refuse '--hangs must be milliseconds with commas between them'
[[ $ended_rows =~ ^(0|[1-9][0-9]{0,5})$ ]] && [ "$ended_rows" -le 200000 ] || refuse '--ended-rows must be a whole number from 0 to 200000'
[[ $copies =~ ^[1-9]?$ ]] || refuse '--copies must be a whole number from 1 to 9'
[[ $processors =~ ^([1-9][0-9]?)?$ ]] || refuse '--processors must be a whole number from 1 to 99'
[[ $pool =~ ^([1-9]|[1-5][0-9]|6[0-4])?$ ]] || refuse '--pool-connections must be a whole number from 1 to 64'
[ -z "$processors" ] || pool=${pool:-8}
[[ $commit_us =~ ^(0|[1-9][0-9]{0,4})?$ ]] || refuse '--commit-us must be a whole number of microseconds from 0 to 99999'
[[ $projects =~ ^([1-9]|[1-3][0-9]|40)$ ]] || refuse '--projects must be a whole number from 1 to 40'
plan=${LEGION_WAVES_PLAN:-stops}
grep -qxF "	case \"$plan\":" "$root/scripts/e2e/lib/sign-in-waves-stops.go.txt" || refuse "LEGION_WAVES_PLAN names $plan, which sign-in-waves-stops.go.txt does not have"
for more in ${LEGION_WAVES_MORE:-}; do
  [[ $more =~ ^[a-z][a-z0-9-]*=[0-9a-f]{40}$ ]] || refuse "LEGION_WAVES_MORE holds $more, not a name and a full commit"
  case ${more%%=*} in legacy|main|candidate|judged|envoy-login|driver) refuse "LEGION_WAVES_MORE cannot use the name ${more%%=*}" ;; esac
done
tools=(go git python3 tar sha256sum)
[ -z "$commit_us" ] || tools+=(cc taskset)
[ -z "$commit_us" ] || [ -n "${PGBIN:-}" ] || tools+=(curl)
for tool in "${tools[@]}"; do command -v "$tool" >/dev/null || refuse "$tool is not on PATH"; done
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd -P)
[ ! -e "$evidence/events.jsonl" ] || refuse 'the evidence directory already contains events.jsonl'
work=$(mktemp -d "${TMPDIR:-/tmp}/sign-in-waves.XXXXXXXX")
trap 'waves_postgres_stop; rm -rf -- "$work"' EXIT
mkdir -p "$work/generated" "$work/bin"
target_go_dir=$work/target-go
candidate=$(git -C "$root" rev-parse HEAD)

parts=(driver measure stops size again disk loss service judges) pairs=()
for part in "${parts[@]}"; do pairs+=("$root/scripts/e2e/lib/sign-in-waves-$part.go.txt" "$work/generated/${part}_test.go"); done
target_go_materialize "$root" "${pairs[@]}"
printf 'package testnats\n\nfunc (s *Server) DirectAddress() (string, error) { return s.address() }\n' >"$work/generated/direct.go"
python3 - "$root" "$work" "${parts[@]}" <<'PY'
import json
import pathlib
import sys

root, work = map(pathlib.Path, sys.argv[1:3])
files = {str(root / f"packages/envoy/cmd/cipherd/zz_waves_{name}_test.go"): str(work / f"generated/{name}_test.go") for name in sys.argv[3:]}
files[str(root / "packages/envoy/internal/testnats/zz_waves_direct.go")] = str(work / "generated/direct.go")
(work / "driver.json").write_text(json.dumps({"Replace": files}))
PY
go -C "$root/packages/envoy" test -tags testhooks -overlay "$work/driver.json" -c -o "$work/bin/driver.test" ./cmd/cipherd
go -C "$root/packages/envoy" build -buildvcs=false -tags cipher_test_time_unit,testhooks -o "$work/bin/candidate" ./cmd/cipherd
binaries=(driver.test candidate)
if [ "$judge" = 1 ]; then
  go -C "$root/packages/envoy" build -buildvcs=false -o "$work/bin/envoy-login" ./cmd/envoy-login
  binaries+=(envoy-login)
fi
printf 'candidate=%s\n' "$candidate" >"$evidence/commits"
for side in "main=$baseline" ${LEGION_WAVES_MORE:-}; do
  name=${side%%=*} commit=${side#*=}
  git -C "$root" cat-file -e "$commit^{commit}" 2>/dev/null || git -C "$root" fetch --no-tags origin "$commit"
  mkdir "$work/$name"
  git -C "$root" archive "$commit" | tar -x -C "$work/$name"
  go -C "$work/$name/packages/envoy" build -buildvcs=false -tags cipher_test_time_unit,testhooks -o "$work/bin/$name" ./cmd/cipherd
  binaries+=("$name")
  printf '%s\n' "$side" >>"$evidence/commits"
done
(cd "$work/bin" && sha256sum "${binaries[@]}") | tee "$evidence/binaries"
if [ "$compile_only" = 1 ]; then printf 'Compiled %s; no result.\n' "${binaries[*]}"; exit 0; fi

beside=()
if [ -n "$commit_us" ]; then
  waves_postgres_start "$root" "$work" "$evidence" 8 || refuse 'no PostgreSQL server of its own started'
  beside=(env -u GOMAXPROCS taskset -c "$waves_other_processors")
fi
[ -n "${LEGION_TEST_PG_DSN:-}" ] || refuse 'LEGION_TEST_PG_DSN must name an isolated PostgreSQL server'
host=''
require_loopback_env host LEGION_TEST_PG_DSN 'the waves create and drop their own databases, and stop the commits of the whole server' || refuse "$host"
export BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
export LEGION_WAVES_PLAN=$plan LEGION_WAVES_BINARIES=$work/bin LEGION_WAVES_EVIDENCE=$evidence
export LEGION_WAVES_SESSIONS=$sessions LEGION_WAVES_ROUNDS=$rounds LEGION_WAVES_HANGS=$hangs LEGION_WAVES_ENDED_ROWS=$ended_rows
export LEGION_WAVES_COPIES=$copies LEGION_WAVES_PROCESSORS=$processors LEGION_WAVES_POOL=$pool LEGION_WAVES_COMMIT_US=$commit_us LEGION_WAVES_PROJECTS=$projects LEGION_WAVES_JUDGE=$judge
status=0
(cd "$root/packages/envoy/cmd/cipherd" && "${beside[@]}" "$work/bin/driver.test" -test.run '^TestSignInWaves$' -test.count=1 -test.v -test.timeout=170m 2>&1 |
  grep --line-buffered -avE '^ +(zz_waves_driver_test\.go:[0-9]+: > POST |< [0-9]{3} )' | tee "$evidence/driver.log") || status=$?
python3 "$root/scripts/e2e/lib/sign-in-waves-judge.py" "$evidence/events.jsonl" "$evidence/summary.json" || status=$?
exit "$status"
