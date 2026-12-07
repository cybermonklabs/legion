#!/usr/bin/env bash
# No broker, database or builds: run the shared parsers against real test2json captures.
# Captured in audit-fixture on 2026-12-06 with go test -json -count=1
# -run '^TestPasses$|^TestSkips$|^TestFails$' . (exit 1), and
# -run '^TestMissingName$' . (exit 0). Tests log/pass, skip, and fail respectively.
set -euo pipefail
script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/audit-check-test.XXXXXX")"
trap 'rm -rf "$work"' EXIT
for name in test_verdict property_status head_property_status aggregate_status declaration_valid control_verdict patch_headers failure_sites; do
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
patch_declaration() { jq -cn --argjson fail "$1" --argjson pass "$2" '{check:"c-fixture",kind:"patch",seed:"",must_fail:$fail,must_pass:$pass}'; }
seed_declaration() { jq -cn --argjson fail "$1" --argjson pass "$2" '{check:"c-fixture",kind:"seed",seed:"fixture-fault",must_fail:$fail,must_pass:$pass}'; }
cat >"$work/evidence.jsonl" <<'EOF'
{"label":"control:fixture","property":"causal","case":"a","status":"FAIL"}
{"label":"control:fixture","property":"independent","case":"a","status":"PASS"}
{"label":"control:fixture","property":"","case":"scenario-complete","status":"PASS"}
EOF
declaration="$(patch_declaration '["causal"]' '["independent"]')"
check 'zero properties is UNKNOWN' test "$(property_status "$work/evidence.jsonl" control:fixture missing)" = UNKNOWN
check 'a control failure stays under its label' test "$(property_status "$work/evidence.jsonl" head causal)" = UNKNOWN
check 'a declared causal failure and independent pass catches the control' test "$(control_verdict "$work/evidence.jsonl" control:fixture fail "$declaration")" = PASS
check 'a skipped child is not a catch' test "$(control_verdict "$work/evidence.jsonl" control:fixture skip "$declaration")" = UNKNOWN
check 'a must-pass property that fails does not catch the control' test "$(control_verdict "$work/evidence.jsonl" control:fixture fail "$(patch_declaration '["causal"]' '["causal"]')")" = FAIL
check 'a missing observation is not a catch' test "$(control_verdict "$work/evidence.jsonl" control:fixture fail "$(patch_declaration '["missing"]' '[]')")" = UNKNOWN
check 'an unrelated failure is not a catch' test "$(control_verdict "$work/evidence.jsonl" control:fixture fail "$(patch_declaration '["independent"]' '[]')")" = UNKNOWN
jq -c 'select(.property != "causal")' "$work/evidence.jsonl" >"$work/uncaused.jsonl"
check 'a patch with no must-fail property is not a catch' test "$(control_verdict "$work/uncaused.jsonl" control:fixture pass "$(patch_declaration '[]' '["independent"]')")" = UNKNOWN
jq -c 'select(.case != "scenario-complete")' "$work/evidence.jsonl" >"$work/unfinished.jsonl"
check 'a later fatal error cannot turn an earlier assertion into a catch' test "$(control_verdict "$work/unfinished.jsonl" control:fixture fail "$declaration")" = UNKNOWN
jq -c 'if .property == "independent" then .property="second-cause" | .status="FAIL" else . end' "$work/evidence.jsonl" >"$work/two-causes.jsonl"
check 'both declared causal failures are required' test "$(control_verdict "$work/two-causes.jsonl" control:fixture fail "$(patch_declaration '["causal","second-cause"]' '[]')")" = PASS
check 'one missing causal failure cannot catch a two-property control' test "$(control_verdict "$work/evidence.jsonl" control:fixture fail "$(patch_declaration '["causal","second-cause"]' '[]')")" = UNKNOWN
cat >"$work/handled.jsonl" <<'EOF'
{"label":"control:seed","property":"seed-fault-observed","case":"altered-input","status":"PASS"}
{"label":"control:seed","property":"handled","case":"altered-input","status":"PASS"}
{"label":"control:seed","property":"","case":"scenario-complete","status":"PASS"}
EOF
handled="$(seed_declaration '[]' '["seed-fault-observed","handled"]')"
check 'a handled seed whose observed fault was handled by a passing child is caught' test "$(control_verdict "$work/handled.jsonl" control:seed pass "$handled")" = PASS
check 'a handled seed whose child failed outside its properties is UNKNOWN' test "$(control_verdict "$work/handled.jsonl" control:seed fail "$handled")" = UNKNOWN
check 'a skipped handled seed is UNKNOWN' test "$(control_verdict "$work/handled.jsonl" control:seed skip "$handled")" = UNKNOWN
jq -c 'if .property == "handled" then .status="FAIL" else . end' "$work/handled.jsonl" >"$work/mishandled.jsonl"
check 'a handling property that fails after its fault was observed fails the check' test "$(control_verdict "$work/mishandled.jsonl" control:seed fail "$handled")" = FAIL
jq -c 'select(.property != "seed-fault-observed")' "$work/handled.jsonl" >"$work/uninjected.jsonl"
check 'a handled seed with no injection observation is UNKNOWN' test "$(control_verdict "$work/uninjected.jsonl" control:seed pass "$handled")" = UNKNOWN
jq -c 'select(.property != "seed-fault-observed")' "$work/mishandled.jsonl" >"$work/uninjected-failure.jsonl"
check 'a failed handling property with no injection observation is UNKNOWN' test "$(control_verdict "$work/uninjected-failure.jsonl" control:seed fail "$handled")" = UNKNOWN
jq -c 'if .property == "seed-fault-observed" then .status="FAIL" else . end' "$work/handled.jsonl" >"$work/unreached.jsonl"
check 'a seed whose fault failed to reach the code is UNKNOWN' test "$(control_verdict "$work/unreached.jsonl" control:seed fail "$handled")" = UNKNOWN
{ cat "$work/handled.jsonl"; echo '{"label":"control:seed","property":"unrelated","case":"altered-input","status":"FAIL"}'; } >"$work/unrelated.jsonl"
check 'an unrelated failure beside a handled seed is UNKNOWN' test "$(control_verdict "$work/unrelated.jsonl" control:seed fail "$handled")" = UNKNOWN
jq -c 'select(.case != "scenario-complete")' "$work/handled.jsonl" >"$work/handled-unfinished.jsonl"
check 'a handled seed with an incomplete scenario is UNKNOWN' test "$(control_verdict "$work/handled-unfinished.jsonl" control:seed pass "$handled")" = UNKNOWN
jq -c 'if .property == "handled" then .status="SKIP" else . end' "$work/handled.jsonl" >"$work/unparsed.jsonl"
check 'a property row with no PASS or FAIL status is UNKNOWN' test "$(control_verdict "$work/unparsed.jsonl" control:seed pass "$handled")" = UNKNOWN
check 'a seed that declares no injection observation is UNKNOWN' test "$(control_verdict "$work/handled.jsonl" control:seed pass "$(seed_declaration '[]' '["handled"]')")" = UNKNOWN
check 'a seed that judges only its injection is UNKNOWN' test "$(control_verdict "$work/handled.jsonl" control:seed pass "$(seed_declaration '[]' '["seed-fault-observed"]')")" = UNKNOWN
jq -c 'if .property == "handled" then .property="falsified" | .status="FAIL" else . end' "$work/handled.jsonl" >"$work/falsified.jsonl"
asserted="$(seed_declaration '["falsified"]' '["seed-fault-observed"]')"
check 'an assertion-fail seed whose observed fault fails its property is caught' test "$(control_verdict "$work/falsified.jsonl" control:seed fail "$asserted")" = PASS
jq -c 'select(.property != "seed-fault-observed")' "$work/falsified.jsonl" >"$work/falsified-uninjected.jsonl"
check 'an assertion-fail seed with no injection observation is UNKNOWN' test "$(control_verdict "$work/falsified-uninjected.jsonl" control:seed fail "$asserted")" = UNKNOWN
cat >"$work/control.seed" <<'EOF'
# check: c-fixture
# must fail: first
# must fail: second
# must pass: independent
# seed: fixture-fault
EOF
check 'seed headers preserve multiple fail and pass declarations' jq -e '.check == "c-fixture" and .seed == "fixture-fault" and .must_fail == ["first","second"] and .must_pass == ["independent"]' <<<"$(patch_headers "$work/control.seed")"
cat >"$work/handled.seed" <<'EOF'
# check: c-fixture
# must pass: seed-fault-observed
# must pass: handled
# seed: fixture-fault
EOF
refused() { ! "$@"; }
check 'a handled-fault seed header with no must-fail line is a valid declaration' declaration_valid "$(patch_headers "$work/handled.seed" | jq -c '. + {kind:"seed"}')"
check 'a seed header without its injection observation is refused' refused declaration_valid "$(patch_headers "$work/control.seed" | jq -c '. + {kind:"seed"}')"
# reader-resources judges a property several head groups list across all of them.
cat >"$work/group-pass.jsonl" <<'EOF'
{"label":"head","property":"shared","case":"a","status":"PASS"}
{"label":"head","property":"","case":"scenario-complete","status":"PASS"}
EOF
jq -c 'if .property == "shared" then .status="FAIL" else . end' "$work/group-pass.jsonl" >"$work/group-fail.jsonl"
jq -c 'select(.case != "scenario-complete")' "$work/group-pass.jsonl" >"$work/group-unfinished.jsonl"
check 'a group property that passed in a passing, complete group run is PASS' test "$(head_property_status "$work/group-pass.jsonl" pass shared)" = PASS
check 'a group pass without its own scenario-complete is UNKNOWN' test "$(head_property_status "$work/group-unfinished.jsonl" pass shared)" = UNKNOWN
check 'a group pass whose named test failed is UNKNOWN' test "$(head_property_status "$work/group-pass.jsonl" fail shared)" = UNKNOWN
check 'a group that never ran is UNKNOWN' test "$(head_property_status "$work/group-missing.jsonl" unknown shared)" = UNKNOWN
check 'a property every listing group passed is PASS' test "$(aggregate_status PASS PASS)" = PASS
check 'FAIL in any listing group wins over PASS' test "$(aggregate_status PASS "$(head_property_status "$work/group-fail.jsonl" fail shared)")" = FAIL
check 'FAIL in any listing group wins over UNKNOWN' test "$(aggregate_status UNKNOWN FAIL PASS)" = FAIL
check 'a missing listing group leaves the property UNKNOWN' test "$(aggregate_status PASS "$(head_property_status "$work/group-missing.jsonl" unknown shared)")" = UNKNOWN
check 'a listing group pass without its scenario-complete leaves the property UNKNOWN' test "$(aggregate_status PASS "$(head_property_status "$work/group-unfinished.jsonl" pass shared)")" = UNKNOWN
check 'a property no group judged is UNKNOWN' test "$(aggregate_status)" = UNKNOWN
# reader-resources' head properties are the union of its groups' (scenario_mode), so a renamed
# property is renamed in both.
mode_block() { sed -n "/^\t$1) check=/,/;;\$/p" "$script_dir/audit-check.sh"; }
listed="$(mode_block reader-resources | sed -n 's/^\t\tproperties=\([a-z0-9,-]*\) ;;$/\1/p' | tr ',' '\n' | sort)"
grouped="$(mode_block reader-resources | sed -n 's/^\t\t\t[a-z-]*=\([a-z0-9,-]*\)$/\1/p' | tr ',' '\n' | sort -u)"
check "reader-resources' properties are the union of its groups'" test "${listed:-none listed}" = "$grouped"
# A failed test's failure sites keep its own output lines' file:line and none of their text.
cat >"$work/failed-setup.jsonl" <<'EOF'
{"Action":"run","Test":"TestParent/setup"}
{"Action":"output","Test":"TestParent/setup","Output":"    driver_test.go:94: the startup drain did not finish: caller-text-sentinel\n"}
{"Action":"output","Test":"TestParent/setup","Output":"    rig_test.go:361: second line\n"}
{"Action":"output","Test":"TestParent/setup","Output":"a line with no site\n"}
{"Action":"fail","Test":"TestParent/setup"}
{"Action":"run","Test":"TestParent/fine"}
{"Action":"output","Test":"TestParent/fine","Output":"    driver_test.go:120: a log of a passing test\n"}
{"Action":"pass","Test":"TestParent/fine"}
EOF
sites="$(failure_sites "$work/failed-setup.jsonl")"
check "a failed test's failure sites are its lines' file:line" test "$sites" = '[{"test":"TestParent/setup","at":"driver_test.go:94"},{"test":"TestParent/setup","at":"rig_test.go:361"}]'
check 'failure sites hold none of the output text' refused grep -q sentinel <<<"$sites"
status=0
bash "$script_dir/audit-check.sh" nonexistent >"$work/usage" 2>&1 || status=$?
check 'an undelivered mode is a usage error' test "$status" = 2
status=0
bash "$script_dir/audit-check.sh" build --source-root "$work" --head fixture --out "$work/build" --checks 'c-export-fence,export' >"$work/usage" 2>&1 || status=$?
check 'a --checks entry that is no check id is a usage error' test "$status" = 2
check 'the --checks argument check, not a later one, refused that entry' grep -q '^usage: audit-check.sh build' "$work/usage"
status=0
bash "$script_dir/audit-check.sh" build --source-root "$work" --head fixture --out "$work/build" --broker-only --checks c-export-fence >"$work/usage" 2>&1 || status=$?
check 'a broker-only build takes no --checks' test "$status" = 2
check 'the broker-only argument check, not a later one, refused that build' grep -q '^usage: audit-check.sh build' "$work/usage"
if [[ "$failed" != 0 ]]; then printf 'audit-check.test: %s failed\n' "$failed"; exit 1; fi
echo 'audit-check.test: passed'
