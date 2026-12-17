#!/usr/bin/env bash
# packages/envoy/scripts/telemetry-rig.test.sh
#
# Drives telemetry-rig.sh over recorded `go test -json` streams through a stub `go` on PATH, so it
# starts no container: a run whose TestOneRecord passed is a pass and prints the test's lines; a
# run whose test failed is not, and prints the failed check; a run that reported no test, as a
# build failure does, says UNKNOWN; the case reaches go test as an absolute path in
# TELEMETRY_RIG_EVENTS, with the test selected by name; and a command line with no case, or a case
# that is no directory, is refused before go runs.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RIG="$SCRIPT_DIR/telemetry-rig.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
failures=0
mkdir -p "$WORK/case"

# stub_go writes a `go` on PATH that prints the recorded stream in $1 and exits $2. It keeps its
# arguments in $WORK/go-args and the case it was handed in $WORK/go-events.
stub_go() {
  local events="$1" exit_code="$2"
  mkdir -p "$WORK/bin"
  rm -f "$WORK/go-args" "$WORK/go-events"
  cat >"$WORK/bin/go" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >"$WORK/go-args"
printf '%s\n' "\${TELEMETRY_RIG_EVENTS:-}" >"$WORK/go-events"
cat <<'EVENTS'
$events
EVENTS
exit $exit_code
EOF
  chmod +x "$WORK/bin/go"
}

# run_rig runs the rig with the stub on PATH and answers its output and exit code in $out and
# $code.
run_rig() {
  set +e
  out="$(cd "$WORK" && PATH="$WORK/bin:$PATH" TELEMETRY_RIG_STREAM="$WORK/stream.json" "$RIG" "$@" 2>&1)"
  code=$?
  set -e
}

# check_row reports one row: the exit code it wants, and a line its output must hold.
check_row() {
  local label="$1" want_code="$2" want_text="$3"
  if [ "$code" -ne "$want_code" ]; then
    echo "FAIL: $label exits $code, want $want_code: $out" >&2
    failures=$((failures + 1))
    return
  fi
  if [ -n "$want_text" ] && ! grep -qF -- "$want_text" <<<"$out"; then
    echo "FAIL: $label does not say '$want_text': $out" >&2
    failures=$((failures + 1))
    return
  fi
  printf 'PASS: %s\n' "$label"
}

passed_events='{"Action":"run","Package":"p","Test":"TestOneRecord"}
{"Action":"output","Package":"p","Test":"TestOneRecord","Output":"    store_test.go:80: events.legion_state_events: 4 rows\n"}
{"Action":"pass","Package":"p","Test":"TestOneRecord","Elapsed":31.2}
{"Action":"pass","Package":"p","Elapsed":31.3}'

stub_go "$passed_events" 0
run_rig --events case
check_row "a run whose TestOneRecord passed" 0 "passed=1 failed=0"
check_row "a passing run prints the test's table counts" 0 "events.legion_state_events: 4 rows"
check_row "a passing run names where its events are kept" 0 "events: $WORK/stream.json"
if [ "$(cat "$WORK/go-events")" = "$WORK/case" ]; then
  printf 'PASS: %s\n' "the case reaches go test as an absolute path"
else
  echo "FAIL: go test was handed TELEMETRY_RIG_EVENTS=$(cat "$WORK/go-events"), want $WORK/case" >&2
  failures=$((failures + 1))
fi
if grep -qF -- "-run ^TestOneRecord\$ ./internal/dispatch/telemetry/" "$WORK/go-args"; then
  printf 'PASS: %s\n' "the rig runs TestOneRecord of the event store's package alone"
else
  echo "FAIL: go was run as: $(cat "$WORK/go-args")" >&2
  failures=$((failures + 1))
fi

failed_events='{"Action":"run","Package":"p","Test":"TestOneRecord"}
{"Action":"output","Package":"p","Test":"TestOneRecord","Output":"    cases.go:213: daemon-state/rows answered:\n"}
{"Action":"fail","Package":"p","Test":"TestOneRecord","Elapsed":30.0}
{"Action":"fail","Package":"p","Elapsed":30.1}'
stub_go "$failed_events" 1
run_rig --events case
check_row "a run whose TestOneRecord failed" 1 "passed=0 failed=1"
check_row "a failed run prints the failed check" 1 "daemon-state/rows answered:"

stub_go '# github.com/sjawhar/envoy/internal/dispatch/telemetry
internal/dispatch/telemetry/migrate.go:1:1: syntax error' 1
run_rig --events case
check_row "a run that reported no test" 1 "UNKNOWN: go test reported no run of TestOneRecord"

stub_go "$passed_events" 0
run_rig
check_row "a command line with no case" 2 "usage: telemetry-rig.sh --events <dir>"
run_rig --events missing
check_row "a case that is no directory" 2 "missing is not a directory"
if [ -e "$WORK/go-args" ]; then
  echo "FAIL: go ran for a refused command line: $(cat "$WORK/go-args")" >&2
  failures=$((failures + 1))
else
  printf 'PASS: %s\n' "a refused command line runs no go test"
fi

if [ "$failures" -ne 0 ]; then
  echo "$failures rows failed" >&2
  exit 1
fi
