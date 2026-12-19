# nv-case.sh: e2e/acceptance/node-visibility.sh and its two controls in one build Job, run by
# legion-remote-test.sh --sh at the repository root of the tested commit. Each run starts a stack of
# its own (e2e/acceptance/with-harness.sh, whose server e2e/run-server.sh starts with
# DISPATCH_TEST_HOOKS=1) over a fresh database of the PostgreSQL sidecar, creates project NV, and
# runs the script, whose first issue, the twin, is NV-1:
#   pass:       the server as run-server.sh starts it; the script must pass. Before it, the run
#               calls the run-time hold, the sweep and the owed hooks, with wrong inputs too.
#   hold-twin:  DISPATCH_TEST_BACKLINK_HOLD_ISSUES=NV-1; the wait before C4 must time out naming NV-1
#               and not NV-2.
#   worker-off: DISPATCH_TEST_BACKLINK_WORKER=0 on the server, whose writes of the twin's nodes then
#               leave their raw marks in the inbox; the wait before C4 must time out too.
# Lines start NV-.
set -uo pipefail
say() { echo "NV-$*"; }
root=$PWD
work=$(mktemp -d)
export PGPASSWORD=ci
q() { psql -X -q -tA -h 127.0.0.1 -p 5432 -U postgres -d "$1" -c "$2"; }
dburl() { echo "postgres://postgres:ci@127.0.0.1:5432/$1?sslmode=disable"; }

say "TREE $(git -C "$root" rev-parse HEAD)"
say "TOOLS $(go version) bun $(bun --version) $(psql --version)"

started=$SECONDS
bun install --frozen-lockfile > "$work/bun-install.log" 2>&1 || {
  tail -n 40 "$work/bun-install.log" | sed 's/^/NV-BUN /'
  say "FAILED bun install"
  exit 1
}
(cd packages/envoy && go build -o ./dispatch-e2e ./cmd/dispatch) > "$work/build.log" 2>&1 || {
  tail -n 40 "$work/build.log" | sed 's/^/NV-BUILD /'
  say "FAILED go build"
  exit 1
}
mkdir -p "$work/web"
echo '<!doctype html><title>node visibility</title>' > "$work/web/index.html"
say "BUILT seconds=$((SECONDS - started))"

# The command with-harness.sh runs inside the stack: the hook probes on the pass run, the project,
# and the script.
cat > "$work/inner.sh" << 'INNER'
set -uo pipefail
base="http://127.0.0.1:$DISPATCH_E2E_PORT"
call() {
  local method="$1" path="$2" body="${3:-}"
  local -a data=()
  [ -z "$body" ] || data=(-H 'Content-Type: application/json' --data-binary "$body")
  curl -sS -o "$NV_WORK/answer" -w '%{http_code}' -X "$method" -H 'Authorization: Bearer e2e-token' "${data[@]}" "$base$path"
}
probe() {
  local want="$1" status
  shift
  status="$(call "$@")"
  echo "NV-PROBE $* -> $status $(head -c 300 "$NV_WORK/answer") (want $want)"
  [ "$status" = "$want" ] || echo "NV-PROBE-MISMATCH $*"
}
curl -sS -o /dev/null "$base/auth/_dev/signin?login=alice" || exit 3
if [ "$NV_CASE" = pass ]; then
  probe 204 POST /api/v1/_test/backlink-hold '{"issues":["ZZ-1","ZZ-2"]}'
  probe 204 DELETE /api/v1/_test/backlink-hold '{"issues":["ZZ-1"]}'
  probe 400 POST /api/v1/_test/backlink-hold '{"issues":[]}'
  probe 400 POST /api/v1/_test/backlink-hold '{"issues":[""]}'
  probe 400 DELETE /api/v1/_test/backlink-hold '{"issue":"ZZ-2"}'
  probe 204 DELETE /api/v1/_test/backlink-hold
  probe 204 POST /api/v2/_test/backlink-hold '{"issues":["ZZ-3"]}'
  probe 204 DELETE /api/v2/_test/backlink-hold
  probe 400 GET /api/v1/_test/backlink-owed
  probe 200 GET '/api/v1/_test/backlink-owed?issue=ZZ-9'
  probe 204 POST /api/v1/_test/backlink-sweep
  probe 200 GET '/api/v2/_test/backlink-owed?issue=ZZ-9'
fi
status="$(call POST /api/v1/projects '{"key":"NV","name":"Node visibility","default_assignee":"alice","actor":{"kind":"session","id":"nv-case"}}')"
[ "$status" = 201 ] || { echo "NV-PROJECT $status $(head -c 300 "$NV_WORK/answer")"; exit 3; }
DISPATCH_URL="$base" DISPATCH_TOKEN=e2e-token PROJECT=NV DEV_SIGNIN_LOGIN=alice \
  bash e2e/acceptance/node-visibility.sh
INNER

run_case() {
  local name="$1" db="nv_${1//-/_}" status logs="$work/logs-$1"
  shift
  mkdir -p "$logs"
  q postgres "create database $db" > /dev/null || { say "FAILED create database $db"; return 1; }
  q "$db" "create extension if not exists vector" > /dev/null || { say "FAILED vector in $db"; return 1; }
  local case_started=$SECONDS
  (cd packages/dispatch && env "$@" NV_CASE="$name" NV_WORK="$work" DATABASE_URL="$(dburl "$db")" \
    DISPATCH_E2E_WEB_DIST="$work/web" DISPATCH_E2E_SERVER_BIN="$root/packages/envoy/dispatch-e2e" \
    DISPATCH_E2E_LOG_DIR="$logs" DISPATCH_E2E_SERVER_LOG_DIR="$logs" \
    bash e2e/acceptance/with-harness.sh bash "$work/inner.sh") > "$work/$name.log" 2>&1
  status=$?
  sed "s/^/NV-$name /" "$work/$name.log"
  grep -rhE 'msg="dispatch: (the backlink count holds issues|the backlink count.s mark loop, fill and sweep are off|backlink count sweep (started|ended))' "$logs" 2> /dev/null \
    | cut -c1-500 | sed "s/^/NV-$name-LOG /"
  say "CASE $name status=$status seconds=$((SECONDS - case_started))"
  return "$status"
}

run_case pass
pass_status=$?
run_case hold-twin DISPATCH_TEST_BACKLINK_HOLD_ISSUES=NV-1
hold_status=$?
run_case worker-off DISPATCH_E2E_SERVER_TEST_ENV=DISPATCH_TEST_BACKLINK_WORKER=0
off_status=$?

verdict=0
grep -q '^PASS: node-visibility.sh complete$' "$work/pass.log" && [ "$pass_status" = 0 ] || { say "VERDICT pass: the script did not pass"; verdict=1; }
grep -q 'NV-PROBE-MISMATCH' "$work/pass.log" && { say "VERDICT pass: a hook probe answered other than wanted"; verdict=1; }
grep -q '^PASS: setup:twin created NV-1 ' "$work/hold-twin.log" || { say "VERDICT hold-twin: the twin is not NV-1"; verdict=1; }
hold_line=$(grep '^FAIL: C4 ' "$work/hold-twin.log" || true)
case "$hold_line" in
  *"within 60 s: after "*" s it still owes NV-1 a count") say "VERDICT hold-twin: the wait timed out naming NV-1 alone" ;;
  *) say "VERDICT hold-twin: want the C4 wait to time out naming NV-1 alone, got: ${hold_line:-no C4 failure} (status $hold_status)"; verdict=1 ;;
esac
off_line=$(grep '^FAIL: C4 ' "$work/worker-off.log" || true)
case "$off_line" in
  *"within 60 s: after "*" s it still owes "*) say "VERDICT worker-off: the wait timed out" ;;
  *) say "VERDICT worker-off: want the C4 wait to time out, got: ${off_line:-no C4 failure} (status $off_status)"; verdict=1 ;;
esac
say "VERDICT all=$verdict"
exit "$verdict"
