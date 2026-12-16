#!/usr/bin/env bash
# packages/github/scripts/gateway-mutants-apply.test.sh
#
# Every mutant patch of gateway-mutants.sh (gateway/rules/testdata/mutants and
# gateway/testdata/mutants) applies to this tree, checked with `git apply --check -p1` from the
# repository root, which writes nothing, and names at least one test that must catch it. A patch
# whose context no longer matches the code it mutates is one gateway-mutants.sh cannot judge; this
# test runs no Go, so a CI lane can run it on every change. It exits 0 when
# every patch applies and names a test, 1 naming each that does not, and 3 when it found no patch at
# all, which is no pass.
set -uo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
found=0
failed=0
for patch in "$root"/packages/github/gateway/rules/testdata/mutants/*.patch "$root"/packages/github/gateway/testdata/mutants/*.patch; do
	[ -e "$patch" ] || continue
	found=$((found + 1))
	if ! grep -q '^# must fail: [A-Za-z0-9_]' "$patch"; then
		printf 'FAIL: %s names no test (# must fail: <Test>)\n' "${patch#"$root"/}"
		failed=$((failed + 1))
		continue
	fi
	if ! out="$(git -C "$root" apply --check -p1 "$patch" 2>&1)"; then
		printf 'FAIL: %s does not apply: %s\n' "${patch#"$root"/}" "$(printf '%s' "$out" | head -n 2 | tr '\n' ' ')"
		failed=$((failed + 1))
	fi
done
if [ "$found" -eq 0 ]; then
	echo "UNKNOWN: no mutant patch found under $root/packages/github/gateway/rules/testdata/mutants or $root/packages/github/gateway/testdata/mutants"
	exit 3
fi
if [ "$failed" -gt 0 ]; then
	echo "gateway-mutants-apply: $failed of $found patches do not apply or name no test"
	exit 1
fi
echo "gateway-mutants-apply: all $found patches apply"
