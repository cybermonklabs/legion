#!/usr/bin/env bash
# No broker, database or builds: run the shared parsers against real test2json captures.
# Captured in audit-fixture on 2026-12-06 with go test -json -count=1
# -run '^TestPasses$|^TestSkips$|^TestFails$' . (exit 1), and
# -run '^TestMissingName$' . (exit 0). Tests log/pass, skip, and fail respectively.
set -euo pipefail
script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/audit-check-test.XXXXXX")"
trap 'rm -rf "$work"' EXIT
for name in test_verdict property_status control_verdict patch_headers; do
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
check 'a must-pass property that fails does not catch the control' test "$(control_verdict "$work/evidence.jsonl" control:fixture fail '{"must_fail":["causal"],"must_pass":["causal"]}')" = FAIL
check 'a missing observation is not a catch' test "$(control_verdict "$work/evidence.jsonl" control:fixture fail '{"must_fail":["missing"],"must_pass":[]}')" = UNKNOWN
check 'an unrelated failure is not a catch' test "$(control_verdict "$work/evidence.jsonl" control:fixture fail '{"must_fail":["independent"],"must_pass":[]}')" = UNKNOWN
jq -c 'select(.case != "scenario-complete")' "$work/evidence.jsonl" >"$work/unfinished.jsonl"
check 'a later fatal error cannot turn an earlier assertion into a catch' test "$(control_verdict "$work/unfinished.jsonl" control:fixture fail "$declaration")" = UNKNOWN
jq -c 'if .property == "independent" then .property="second-cause" | .status="FAIL" else . end' "$work/evidence.jsonl" >"$work/two-causes.jsonl"
check 'both declared causal failures are required' test "$(control_verdict "$work/two-causes.jsonl" control:fixture fail '{"must_fail":["causal","second-cause"],"must_pass":[]}')" = PASS
check 'one missing causal failure cannot catch a two-property control' test "$(control_verdict "$work/evidence.jsonl" control:fixture fail '{"must_fail":["causal","second-cause"],"must_pass":[]}')" = UNKNOWN
cat >"$work/control.seed" <<'EOF'
# check: c-fixture
# must fail: first
# must fail: second
# must pass: independent
# seed: fixture-fault
EOF
check 'seed headers preserve multiple fail and pass declarations' jq -e '.check == "c-fixture" and .seed == "fixture-fault" and .must_fail == ["first","second"] and .must_pass == ["independent"]' <<<"$(patch_headers "$work/control.seed")"
status=0
bash "$script_dir/audit-check.sh" nonexistent >"$work/usage" 2>&1 || status=$?
check 'an undelivered mode is a usage error' test "$status" = 2
if [[ "$failed" != 0 ]]; then printf 'audit-check.test: %s failed\n' "$failed"; exit 1; fi
echo 'audit-check.test: passed'
