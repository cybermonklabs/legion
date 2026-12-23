#!/usr/bin/env bash
set -uo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
found=0
failed=0
for patch in "$root"/packages/envoy/internal/cipher/{proxyrules,proxy,policy,requests}/testdata/mutants/*.patch; do
	[ -e "$patch" ] || continue
	found=$((found + 1))
	if ! out="$(git -C "$root" apply --check -p1 "$patch" 2>&1)"; then
		printf 'FAIL: %s does not apply: %s\n' "${patch#"$root"/}" "$(printf '%s' "$out" | head -n 2 | tr '\n' ' ')"
		failed=$((failed + 1))
	fi
done
if [ "$found" -eq 0 ]; then
	echo "UNKNOWN: no mutant patch found under $root/packages/envoy/internal/cipher/*/testdata/mutants"
	exit 3
fi
if [ "$failed" -gt 0 ]; then
	echo "airlock-mutants-apply: $failed of $found patches do not apply"
	exit 1
fi
echo "airlock-mutants-apply: all $found patches apply"
