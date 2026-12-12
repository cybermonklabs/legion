#!/usr/bin/env bash
# No broker, database or builds: run the shared parsers against real test2json captures.
# Captured in audit-fixture on 2026-12-06 with go test -json -count=1
# -run '^TestPasses$|^TestSkips$|^TestFails$' . (exit 1), and
# -run '^TestMissingName$' . (exit 0). Tests log/pass, skip, and fail respectively.
# The run_child cases run the real runner against stand-in drivers, each of which replays
# test2json events modelled on those captures, and a stand-in go whose test2json passes the
# events through unchanged, so they too need only Bash and jq.
set -euo pipefail
script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/audit-check-test.XXXXXX")"
trap 'rm -rf "$work"' EXIT
for name in test_verdict child_verdict property_status control_verdict failure_record run_child; do
	definition="$(sed -n "/^$name() {/,/^}/p" "$script_dir/audit-check.sh")"
	[[ -n "$definition" ]] || { printf 'FAIL: missing function %s\n' "$name"; exit 1; }
	eval "$definition"
done
failed=0
check() {
	local label="$1"; shift
	if "$@"; then printf 'PASS: %s\n' "$label"; else printf 'FAIL: %s\n' "$label"; failed=$((failed+1)); fi
}
fixtures="$script_dir/testdata/audit-check"
for row in 'TestPasses pass' 'TestSkips skip' 'TestFails fail' 'TestMissingName unknown'; do
	read -r name want <<<"$row"
	check "named event $name is $want" test "$(test_verdict "$fixtures/test2json-pass-skip-fail.jsonl" audit-fixture "$name")" = "$want"
done
check 'a package pass with no matching name is UNKNOWN' test "$(test_verdict "$fixtures/test2json-no-match.jsonl" audit-fixture TestMissingName)" = unknown
check 'the package must match as well as the test' test "$(test_verdict "$fixtures/test2json-pass-skip-fail.jsonl" another-package TestPasses)" = unknown
check 'a native pass and exit zero is judged' test "$(child_verdict pass 0 0 0)" = pass
check 'a native pass followed by a nonzero exit is UNKNOWN' test "$(child_verdict pass 1 0 0)" = unknown
check 'a native failure with its expected exit is judged' test "$(child_verdict fail 1 0 0)" = fail
check 'a failure event with exit zero is UNKNOWN' test "$(child_verdict fail 0 0 0)" = unknown
check 'a crash after a failure event is UNKNOWN' test "$(child_verdict fail 2 0 0)" = unknown
check 'a converter failure after a pass is UNKNOWN' test "$(child_verdict pass 0 1 0)" = unknown
check 'a filter failure after a pass is UNKNOWN' test "$(child_verdict pass 0 0 3)" = unknown
check 'a filter failure after a causal failure is UNKNOWN' test "$(child_verdict fail 1 0 3)" = unknown
check 'a skipped native test is UNKNOWN' test "$(child_verdict skip 0 0 0)" = unknown
check 'an absent native test is UNKNOWN' test "$(child_verdict unknown 0 0 0)" = unknown
cat >"$work/evidence.jsonl" <<'EOF'
{"label":"control:fixture","property":"causal","case":"a","status":"FAIL"}
{"label":"control:fixture","property":"independent","case":"a","status":"PASS"}
{"label":"control:fixture","property":"","case":"scenario-complete","status":"PASS"}
EOF
declaration='{"must_fail":["causal"],"must_pass":["independent"]}'
check 'zero properties is UNKNOWN' test "$(property_status "$work/evidence.jsonl" control:fixture missing)" = UNKNOWN
check 'a control failure stays under its label' test "$(property_status "$work/evidence.jsonl" head causal)" = UNKNOWN
check 'a declared causal failure and independent pass catches the control' test "$(control_verdict "$work/evidence.jsonl" control:fixture fail "$declaration")" = PASS
check 'a skipped child is not a catch' test "$(control_verdict "$work/evidence.jsonl" control:fixture skip "$declaration")" = UNKNOWN
check 'a crash after a causal failure is not a catch' test "$(control_verdict "$work/evidence.jsonl" control:fixture "$(child_verdict fail 2 0 0)" "$declaration")" = UNKNOWN
check 'a failed event filter cannot catch a control' test "$(control_verdict "$work/evidence.jsonl" control:fixture "$(child_verdict fail 1 0 3)" "$declaration")" = UNKNOWN
check 'a must-pass property that fails does not catch the control' test "$(control_verdict "$work/evidence.jsonl" control:fixture fail '{"must_fail":["causal"],"must_pass":["causal"]}')" = FAIL
check 'a missing observation is not a catch' test "$(control_verdict "$work/evidence.jsonl" control:fixture fail '{"must_fail":["missing"],"must_pass":[]}')" = UNKNOWN
check 'an unrelated failure is not a catch' test "$(control_verdict "$work/evidence.jsonl" control:fixture fail '{"must_fail":["independent"],"must_pass":[]}')" = UNKNOWN
jq -c 'select(.case != "scenario-complete")' "$work/evidence.jsonl" >"$work/unfinished.jsonl"
check 'a later fatal error cannot turn an earlier assertion into a catch' test "$(control_verdict "$work/unfinished.jsonl" control:fixture fail "$declaration")" = UNKNOWN
progress_row() { # <label> <stage>
	jq -cn --arg label "$1" --arg stage "$2" '{label:$label,property:"",case:"progress",status:"PASS",
		expected:"the driver reached this stage before its next step that can end the test",
		observed:{stage:$stage,numbers:{pid:4242}},at:"2026-12-12T00:00:00Z"}'
}
{ cat "$work/evidence.jsonl"; progress_row control:fixture disposal-observed; } >"$work/progress.jsonl"
check 'a progress row leaves a catch as it was' test "$(control_verdict "$work/progress.jsonl" control:fixture fail "$declaration")" = PASS
check 'a progress row is no observation of a missing property' test "$(control_verdict "$work/progress.jsonl" control:fixture fail '{"must_fail":["missing"],"must_pass":[]}')" = UNKNOWN

# run_child's failure.json. Each case's driver copies the case's evidence.jsonl to
# AUDIT_EVIDENCE_FILE, writes the case's events.jsonl to stdout and its stderr file to stderr, and
# exits with the case's status.
SCRIPT_DIR="$work/envoy/scripts"
mkdir -p "$SCRIPT_DIR" "$work/envoy/cmd/cipherd" "$work/bin"
cat >"$work/bin/go" <<'EOF'
#!/usr/bin/env bash
[[ "$*" == 'tool test2json -t -p github.com/sjawhar/envoy/cmd/cipherd' ]] || { echo "stand-in go: only go tool test2json is answered, not $*" >&2; exit 2; }
exec cat
EOF
cat >"$work/driver" <<'EOF'
#!/usr/bin/env bash
here="$(dirname "$0")"
[[ ! -f "$here/evidence.jsonl" ]] || cp "$here/evidence.jsonl" "$AUDIT_EVIDENCE_FILE"
cat "$here/events.jsonl"
cat "$here/stderr" >&2
exit "$(<"$here/exit")"
EOF
chmod +x "$work/bin/go" "$work/driver"
secret_word='Pa55-fixture-9c41'
secret_host='db.internal.example'
secret_dsn="postgres://audit_owner:$secret_word@$secret_host:5432/broker?sslmode=disable"
secret_token='tok_7Hq2fixtureZ9xK4mP0'
secret_path='/home/runner/work/private/audit-capture/key.pem'
fixture() { # <case> <driver exit>
	mkdir -p "$work/$1/tmp"
	cp "$work/driver" "$work/$1/driver"
	printf '%s\n' "$2" >"$work/$1/exit"
	printf 'stderr: %s %s %s\n' "$secret_dsn" "$secret_token" "$secret_path" >"$work/$1/stderr"
}
event() { # <action> [test] [output] [output type]
	jq -cn --arg action "$1" --arg test "${2:-}" --arg output "${3:-}" --arg type "${4:-}" '
		{Time:"2026-12-12T00:00:00Z",Action:$action,Package:"github.com/sjawhar/envoy/cmd/cipherd"} +
		(if $test == "" then {} else {Test:$test} end) + (if $action == "output" then {Output:$output} else {} end) +
		(if $type == "" then {} else {OutputType:$type} end)'
}
child() { # <case>: run_child of the case's driver into <case>/out, with <case>/tmp as TMPDIR
	(set +e; export PATH="$work/bin:$PATH" TMPDIR="$work/$1/tmp"
		run_child "$work/broker" "$work/client" "$work/$1/driver" head "$work/$1/out" "$work/source" TestAuditFixture fixture-property "")
}
json_is() { jq -e --argjson want "$2" '. == $want' "$1" >/dev/null 2>&1; }
json_has() { jq -e "$2" "$1" >/dev/null 2>&1; }
no_secret() { # <file or directory>: none of the secret-looking strings anywhere in it
	local status=0
	grep -rqF -e "$secret_word" -e "$secret_host" -e "$secret_token" -e "$secret_path" -e private/audit-capture -- "$1" || status=$?
	[[ "$status" == 1 ]]
}
no_capture_left() { [[ -d "$1" && -z "$(ls -A "$1")" ]]; }

fixture fail 1
{
	event start
	event run TestAuditFixture
	event output TestAuditFixture $'=== RUN   TestAuditFixture\n' frame
	event run TestAuditFixture/disposal
	event output TestAuditFixture/disposal $'=== RUN   TestAuditFixture/disposal\n' frame
	event output TestAuditFixture/disposal "    cmdtest.go:88: start the target on $secret_dsn"$'\n'
	event output TestAuditFixture/disposal "    disposal_fixture_test.go:42: dial $secret_dsn with $secret_token: open $secret_path"$'\n' error
	event output TestAuditFixture/disposal "        retry with $secret_token"$'\n' error-continue
	event output TestAuditFixture/disposal $'    --- FAIL: TestAuditFixture/disposal (0.01s)\n' frame
	event fail TestAuditFixture/disposal
	event output TestAuditFixture "    maintenance_fixture_test.go:7: parent saw $secret_dsn"$'\n' error
	event output TestAuditFixture $'--- FAIL: TestAuditFixture (0.02s)\n' frame
	event fail TestAuditFixture
	event output '' $'FAIL\n'
} >"$work/fail/events.jsonl"
{ progress_row head disposal-target-compiled; progress_row head disposal-relay-armed; } >"$work/fail/evidence.jsonl"
check 'run_child finishes a failed run' child fail
check 'a failed child run is judged as before' json_has "$work/fail/out/run.json" '.test == "fail" and .native_test == "fail" and .exit == 1'
check 'failure.json names the first failed test, the site of its first error line and the last progress stage' \
	json_is "$work/fail/out/failure.json" '{"first_failed_test":"TestAuditFixture/disposal","source_site":"disposal_fixture_test.go:42","stage":"disposal-relay-armed","exit":1,"converter_exit":0,"filter_exit":0}'
check 'no DSN, token or path of the output or stderr is anywhere in out/' no_secret "$work/fail/out"
check 'the failed run deletes its private capture' no_capture_left "$work/fail/tmp"

fixture crash 2
{
	event start
	event run TestAuditFixture
	event output TestAuditFixture $'=== RUN   TestAuditFixture\n' frame
	event output TestAuditFixture "    cmdtest.go:88: start the target on $secret_dsn"$'\n'
	event output TestAuditFixture $'fatal error: concurrent map writes\n'
	event output TestAuditFixture "goroutine 7 [running]: $secret_path $secret_token"$'\n'
} >"$work/crash/events.jsonl"
check 'run_child finishes a crashed run' child crash
check 'a crash with no terminal event is unjudged as before' json_has "$work/crash/out/run.json" '.test == "unknown" and .native_test == "unknown" and .exit == 2'
check 'a crash leaves the test, site and stage null beside its exits' \
	json_is "$work/crash/out/failure.json" '{"first_failed_test":null,"source_site":null,"stage":null,"exit":2,"converter_exit":0,"filter_exit":0}'
check 'no DSN, token or path of a crash is anywhere in out/' no_secret "$work/crash/out"

fixture pass 0
{
	event start
	event run TestAuditFixture
	event output TestAuditFixture $'=== RUN   TestAuditFixture\n' frame
	event output TestAuditFixture "    cmdtest.go:88: start the target on $secret_dsn"$'\n'
	event output TestAuditFixture $'--- PASS: TestAuditFixture (0.01s)\n' frame
	event pass TestAuditFixture
	event output '' $'PASS\n'
} >"$work/pass/events.jsonl"
progress_row head disposal-observed >"$work/pass/evidence.jsonl"
mkdir -p "$work/pass/out"
echo '{"first_failed_test":"TestFromAnEarlierRun"}' >"$work/pass/out/failure.json"
check 'run_child finishes a passing run' child pass
check 'a passing child run is judged as before' json_has "$work/pass/out/run.json" '.test == "pass" and .native_test == "pass" and .exit == 0'
check 'a pass leaves no failure.json, not even an earlier run'"'"'s' test ! -e "$work/pass/out/failure.json"

fixture unsafe 1
{
	event start
	event run TestAuditFixture
	event output TestAuditFixture "    $secret_dsn: refused"$'\n' error
	event output TestAuditFixture $'    later_fixture_test.go:9: the second error\n' error
	event fail TestAuditFixture
} >"$work/unsafe/events.jsonl"
{ progress_row head disposal-relay-armed; progress_row head disposal-unlisted-stage; } >"$work/unsafe/evidence.jsonl"
check 'run_child finishes a run with an unsafe site and stage' child unsafe
check 'a first error line without a file.go:LINE site and an unlisted last stage stay null' \
	json_is "$work/unsafe/out/failure.json" '{"first_failed_test":"TestAuditFixture","source_site":null,"stage":null,"exit":1,"converter_exit":0,"filter_exit":0}'
check 'no DSN of an unsafe site is anywhere in out/' no_secret "$work/unsafe/out"

fixture name 1
{
	event start
	event run TestAuditFixture
	event run "TestAuditFixture/dial_$secret_host:5432"
	event output "TestAuditFixture/dial_$secret_host:5432" $'    name_fixture_test.go:3: refused\n' error
	event fail "TestAuditFixture/dial_$secret_host:5432"
	event fail TestAuditFixture
} >"$work/name/events.jsonl"
check 'run_child finishes a run with an unsafe test name' child name
check 'a first failed test whose name is not a plain test path is null, and so is its site' \
	json_has "$work/name/out/failure.json" '.first_failed_test == null and .source_site == null'
check 'failure.json holds no part of such a name' no_secret "$work/name/out/failure.json"

fixture torn 1
{
	event start
	event run TestAuditFixture
	printf '{"Action":"output","Test":"TestAuditFixture","Output":"    torn_fixture_test.go:5: %s\n' "$secret_dsn"
	event fail TestAuditFixture
} >"$work/torn/events.jsonl"
check 'run_child finishes a run with a torn event stream' child torn
check 'a torn event stream is unjudged as before' json_has "$work/torn/out/run.json" '.test == "unknown" and .filter_exit != 0'
check 'jq failing on a torn stream leaves every failure field null and the filter status in filter_exit' \
	test "$(jq -c '[.first_failed_test, .source_site, .stage, .filter_exit]' "$work/torn/out/failure.json")" = "$(jq -c '[null, null, null, .filter_exit]' "$work/torn/out/run.json")"
check 'no DSN of a torn line is anywhere in out/' no_secret "$work/torn/out"

fixture rows 1
cp "$work/fail/events.jsonl" "$work/rows/events.jsonl"
printf '%s\n' '{"label":"head","property":"","case":"progress"' >"$work/rows/evidence.jsonl"
check 'run_child finishes a run with torn progress rows' child rows
check 'torn progress rows leave the verdict as before' json_has "$work/rows/out/run.json" '.test == "fail" and .filter_exit == 0'
check 'jq failing on torn progress rows leaves every failure field null and its status in filter_exit' \
	json_has "$work/rows/out/failure.json" '.first_failed_test == null and .source_site == null and .stage == null and .filter_exit != 0'
status=0
bash "$script_dir/audit-check.sh" nonexistent >"$work/usage" 2>&1 || status=$?
check 'an undelivered mode is a usage error' test "$status" = 2
if [[ "$failed" != 0 ]]; then printf 'audit-check.test: %s failed\n' "$failed"; exit 1; fi
echo 'audit-check.test: passed'
