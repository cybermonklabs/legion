#!/usr/bin/env bash
# Run only in an isolated external Job. This proof stops and waits for owned processes.
# Inputs: loopback PG18 with pgvector (LEGION_TEST_PG_DSN), a separate real JetStream
# broker (LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL), Go, Bun, git,
# jj >= 0.38, compiled gh, tmux, python3, curl, psql and awk. Run bun install at this checkout first.
# The supplied normal daemon, not the driver build, is the executable under judgment.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# shellcheck source-path=SCRIPTDIR source=../../packages/envoy/scripts/lib/exec-env.sh
. "$root/packages/envoy/scripts/lib/exec-env.sh"
# shellcheck source-path=SCRIPTDIR source=lib/host-tools.sh
. "$root/scripts/e2e/lib/host-tools.sh"

usage() {
  echo 'Usage: next-change-reasons.sh (--daemon-bin ABSOLUTE_FILE | --external-daemon-dir ABSOLUTE_DIR) --expect joined|missed --cases all|CASE[,CASE...] --evidence ABSOLUTE_DIR'
  echo 'Cases: decisive,persistent,repeated-result,resolved,own-PR,accepted'
}

begin arguments
[ "${NEXT_CHANGE_REASONS_EXTERNAL:-}" = 1 ] || refuse 'run in an isolated external Job with NEXT_CHANGE_REASONS_EXTERNAL=1, never in an issue pod'
daemon_bin=''
external_dir=''
expect=''
cases=''
requested_evidence=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    --daemon-bin | --external-daemon-dir | --expect | --cases | --evidence)
      [ "$#" -ge 2 ] && [ -n "$2" ] || refuse "$1 requires a value"
      case "$1" in
        --daemon-bin) [ -z "$daemon_bin" ] || refuse 'duplicate --daemon-bin'; daemon_bin=$2 ;;
        --external-daemon-dir) [ -z "$external_dir" ] || refuse 'duplicate --external-daemon-dir'; external_dir=$2 ;;
        --expect) [ -z "$expect" ] || refuse 'duplicate --expect'; expect=$2 ;;
        --cases) [ -z "$cases" ] || refuse 'duplicate --cases'; cases=$2 ;;
        --evidence) [ -z "$requested_evidence" ] || refuse 'duplicate --evidence'; requested_evidence=$2 ;;
      esac
      shift 2 ;;
    --help) usage; exit 0 ;;
    *) refuse "unknown argument $1" ;;
  esac
done
if [ -n "$daemon_bin" ]; then
  [ -z "$external_dir" ] || refuse 'supply exactly one daemon mode'
else
  [ -n "$external_dir" ] || refuse 'supply exactly one daemon mode'
fi
case "$expect" in joined | missed) ;; *) refuse '--expect must be joined or missed' ;; esac
case "$requested_evidence" in /*) ;; *) refuse '--evidence must be an absolute directory' ;; esac
if [ -n "$daemon_bin" ]; then
  case "$daemon_bin" in /*) ;; *) refuse '--daemon-bin must be absolute' ;; esac
  [ -f "$daemon_bin" ] && [ -r "$daemon_bin" ] && [ -x "$daemon_bin" ] || refuse '--daemon-bin must name a readable executable file'
else
  case "$external_dir" in /*) ;; *) refuse '--external-daemon-dir must be absolute' ;; esac
  [ -d "$external_dir" ] && [ -w "$external_dir" ] || refuse '--external-daemon-dir must be a shared writable directory'
  [ ! -e "$external_dir/active-case" ] && [ ! -e "$external_dir/finished" ] || refuse 'the external fixture directory contains an earlier run'
fi
[ -n "$cases" ] || refuse '--cases is required'
[ "$cases" != all ] || cases=decisive,persistent,repeated-result,resolved,own-PR,accepted
case ",$cases," in *,,*) refuse '--cases contains an empty case' ;; esac
IFS=, read -r -a selected <<<"$cases"
seen=','
for selected_case in "${selected[@]}"; do
  case "$selected_case" in decisive | persistent | repeated-result | resolved | own-PR | accepted) ;; *) refuse "unknown case $selected_case" ;; esac
  case "$seen" in *",$selected_case,"*) refuse "duplicate case $selected_case" ;; esac
  seen+="$selected_case,"
done
pass

# Capture service inputs before removing all caller/session credentials from the driver's environment.
pg_dsn=${LEGION_TEST_PG_DSN:-}
nats_url=${LEGION_TEST_NATS_URL:-}
nats_monitor=${LEGION_TEST_NATS_MONITOR_URL:-}
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in DISPATCH_* | ENVOY_* | NATS_* | OMP_* | PI_* | LEGION_* | GH_* | GITHUB_* | HTTP_PROXY | HTTPS_PROXY | ALL_PROXY | NO_PROXY | http_proxy | https_proxy | all_proxy | no_proxy | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;; esac
done
export LEGION_TEST_PG_DSN=$pg_dsn LEGION_TEST_NATS_URL=$nats_url LEGION_TEST_NATS_MONITOR_URL=$nats_monitor

evidence=$requested_evidence
mkdir -p "$evidence"
[ ! -e "$evidence/proof.log" ] || refuse 'the evidence directory contains an earlier proof.log'
transcript_to "$evidence/transcript.log"
work=$(mktemp -d "${TMPDIR:?TMPDIR must name external scratch storage}/ncr-run.XXXXXXXX")
started=$SECONDS
# The script's one end is its last statement, which calls run_end (lib/run-verdict.sh, which
# lib/live-daemon-proof.sh sources), and nothing else marks the run's end. cleanup_reasons prints
# the last line through run_verdict, which exits with the trap's status, 130 and 143 for the INT
# and TERM traps below, or 1 for a status of 0 that did not reach run_end.
cleanup_reasons() {
  local rc=$?
  trap - EXIT
  if run_passed "$rc"; then
    rm -rf "$work"
  else
    # A daemon whose stop was never confirmed may still use these files, so a failed run keeps them until the Job ends.
    echo "kept the work directory $work" >&2
  fi
  run_verdict "$rc" \
    "next change reasons e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "next change reasons e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup_reasons EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
begin prerequisites
require_test_pg_dsn go bun git jj gh tmux python3 awk curl psql
require_dispatch_cli
check_jj
[ -n "$nats_url" ] && [ -n "$nats_monitor" ] || refuse 'both LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL are required'
python3 - "$nats_url" "$nats_monitor" <<'PY'
import ipaddress
import sys
import urllib.parse
for value, scheme in zip(sys.argv[1:], ("nats", "http")):
    parsed = urllib.parse.urlparse(value)
    if parsed.scheme != scheme or parsed.username or parsed.password or not parsed.port:
        raise SystemExit("NATS endpoints must be explicit unauthenticated loopback URLs")
    if parsed.hostname != "localhost" and not ipaddress.ip_address(parsed.hostname).is_loopback:
        raise SystemExit("NATS endpoints must be loopback URLs")
PY
curl --fail --silent --show-error --max-time 5 "$nats_monitor/varz" >"$evidence/nats-version.json"
psql "$pg_dsn" -X -A -t -v ON_ERROR_STOP=1 -c "select version(); select name,default_version from pg_available_extensions where name='vector';" >"$evidence/postgres-version.txt"
[ "$(psql "$pg_dsn" -X -A -t -v ON_ERROR_STOP=1 -c 'show server_version_num')" -ge 180000 ] || refuse 'PostgreSQL 18 is required'
[ "$(psql "$pg_dsn" -X -A -t -v ON_ERROR_STOP=1 -c 'show server_version_num')" -lt 190000 ] || refuse 'PostgreSQL 18 is required'
[ "$(psql "$pg_dsn" -X -A -t -v ON_ERROR_STOP=1 -c "select count(*) from pg_available_extensions where name='vector'")" -eq 1 ] || refuse 'pgvector is unavailable'
{ go version; bun --version; git --version; jj --version; tmux -V; python3 --version; } >"$evidence/tools.txt"
# The driver runs under the run's own HOME and starts bun (the dispatch CLI) and python3 (its port
# keeper and local wrapper) by name, and that wrapper and the daemon it starts run tmux by name; so
# those go first on the driver's PATH, each by its own path, read here while HOME is still the
# caller's (lib/host-tools.sh).
host_bin=$(host_tools "$work/host-bin" bun python3 tmux) ||
  fail "bun, python3 or tmux has no path of its own; host_tool said why above"
pass
begin driver
driver=$work/next-change-reasons.test
build_daemon_driver "$driver"
pass
begin proof
mkdir -p "$work/home"
argv=("$driver" -test.count=1 -test.timeout=20m -test.v -test.run '^TestANewCheckJoinsTheSameChangeProcessLive$')
printf '%q ' "${argv[@]}" | tee "$evidence/driver-argv.txt"
printf '\n'
gopath=${GOPATH:-$work/go}
# exec_with_env gives the driver exactly these settings through its environment, never as env's
# arguments, so the database DSN is in no process's argument vector (docs/lib/source-scan.md,
# "The start scan"); it takes every export off first, readonly ones included.
(
  exec_with_env PATH="$host_bin:$PATH" HOME="$work/home" TMPDIR="$work" \
    XDG_CONFIG_HOME="$work/home/config" XDG_STATE_HOME="$work/home/state" XDG_CACHE_HOME="$work/home/cache" \
    GOPATH="$gopath" GOCACHE="${GOCACHE:-$work/go-build}" GOMODCACHE="${GOMODCACHE:-$gopath/pkg/mod}" \
    GOPROXY='https://proxy.golang.org|direct' \
    LEGION_TEST_PG_DSN="$pg_dsn" LEGION_TEST_NATS_URL="$nats_url" LEGION_TEST_NATS_MONITOR_URL="$nats_monitor" \
    LEGION_E2E_REPO_ROOT="$root" NEXT_CHANGE_REASONS_EXTERNAL=1 \
    NEXT_CHANGE_REASONS_DAEMON_BIN="$daemon_bin" NEXT_CHANGE_REASONS_EXTERNAL_DAEMON_DIR="$external_dir" \
    NEXT_CHANGE_REASONS_EXPECT="$expect" NEXT_CHANGE_REASONS_CASES="$cases" NEXT_CHANGE_REASONS_EVIDENCE="$evidence" \
    -- "${argv[@]}"
) 2>&1 | tee "$evidence/proof.log"
missing=$(go_tests_passed "$evidence/proof.log" TestANewCheckJoinsTheSameChangeProcessLive) || fail "no PASS for $missing"
if grep -Eq '^[[:space:]]*--- SKIP:|no tests to run' "$evidence/proof.log"; then fail 'the driver skipped a test or matched no test'; fi
for selected_case in "${selected[@]}"; do
  grep -Fq -- "--- PASS: TestANewCheckJoinsTheSameChangeProcessLive/$selected_case (" "$evidence/proof.log" || fail "no PASS for selected case $selected_case"
done
pass
run_end
