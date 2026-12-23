#!/usr/bin/env bash
# packages/envoy/scripts/airlock-mutants-apply.test.sh
#
# Every mutant patch of airlock-mutants.sh applies to this tree, checked with `git apply --check -p1`
# from the repository root, which writes nothing: each patch of the testdata/mutants directories of
# proxyrules, proxy, policy and requests, and each of the testdata/mutants directories of the
# packages that hold nats-* mutants airlock-mutants.sh runs (its NATS_MUTANT_PACKAGES without
# infra/routes, which holds none). In those, every file but .keep must be a nats-*.patch, since
# airlock-mutants.sh finds only those and would leave any other out unseen. Each of those
# directories must be in the tree: under Bazel, one whose package's all_files the target's data
# leaves out would hold no patch to check, and the check would pass. A patch whose context no
# longer matches the code it mutates is reported by airlock-mutants.sh as "the patch does not
# apply" and fails k15's negative control, and no CI lane runs airlock-mutants.sh; this test needs
# no database, no model and no Lean toolchain, so a CI lane can. Before the tree, it holds its
# check to a fixture tree: a nats-* patch there is checked and applies, a listed directory the tree
# does not hold is refused, and a patch of another name in a nats-* directory is refused.
# It exits 0 when every patch applies, 1 naming each that does not or is refused and each listed
# directory that is not in the tree, or when a fixture row fails, and 3 when it found no patch at
# all, which is no pass.
set -uo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"

NATS_MUTANT_PACKAGES=(
	natsgrant
	natslayout
	natslayout/reviewed
	natslayout/verify
	natscensus
	internal/cipher/natscallout
	internal/bus
	infra/core
	infra/gcp
	infra/barrierread
)

# The packages, each a directory of packages/envoy, whose testdata/mutants hold the mutants of the
# airlock's model, proxy, policy and requests: every *.patch there is one, whatever its prefix.
CIPHER_MUTANT_DIRS=(
	internal/cipher/proxyrules
	internal/cipher/proxy
	internal/cipher/policy
	internal/cipher/requests
)

# check_patches <tree> <package>... checks every mutant patch under <tree>: each patch of the
# testdata/mutants of CIPHER_MUTANT_DIRS, and each file of the testdata/mutants of each <package>, a
# directory of packages/envoy. A testdata/mutants of those that <tree> does not hold is refused,
# since its glob would find no patch and pass: under Bazel, a package whose all_files the target's
# data leaves out. It prints a FAIL: line for each such directory and each patch that does not
# apply or is refused, and a summary line, and exits as this test does.
check_patches() (
	shopt -s nullglob dotglob
	local tree="$1" patch dir found=0 failed=0 absent=0 out
	shift
	for dir in "${CIPHER_MUTANT_DIRS[@]}" "$@"; do
		if [ ! -d "$tree/packages/envoy/$dir/testdata/mutants" ]; then
			printf 'FAIL: packages/envoy/%s/testdata/mutants is not in the tree, so none of its patches is checked\n' "$dir"
			absent=$((absent + 1))
		fi
	done
	for dir in "${CIPHER_MUTANT_DIRS[@]}"; do
		for patch in "$tree/packages/envoy/$dir/testdata/mutants"/*.patch; do
			found=$((found + 1))
			if ! out="$(git -C "$tree" apply --check -p1 "$patch" 2>&1)"; then
				printf 'FAIL: %s does not apply: %s\n' "${patch#"$tree"/}" "$(printf '%s' "$out" | head -n 2 | tr '\n' ' ')"
				failed=$((failed + 1))
			fi
		done
	done
	for dir in "$@"; do
		for patch in "$tree/packages/envoy/$dir/testdata/mutants"/*; do
			case "${patch##*/}" in
			.keep) continue ;;
			nats-*.patch) ;;
			*)
				printf 'FAIL: %s is not a nats-*.patch, so airlock-mutants.sh would never run it\n' "${patch#"$tree"/}"
				failed=$((failed + 1))
				continue
				;;
			esac
			found=$((found + 1))
			if ! out="$(git -C "$tree" apply --check -p1 "$patch" 2>&1)"; then
				printf 'FAIL: %s does not apply: %s\n' "${patch#"$tree"/}" "$(printf '%s' "$out" | head -n 2 | tr '\n' ' ')"
				failed=$((failed + 1))
			fi
		done
	done
	if [ "$absent" -gt 0 ] || [ "$failed" -gt 0 ]; then
		echo "airlock-mutants-apply: $absent mutants directories not in the tree; $failed of $found patches do not apply or are refused"
		exit 1
	fi
	if [ "$found" -eq 0 ]; then
		echo "UNKNOWN: no mutant patch found under the testdata/mutants directories of $tree/packages/envoy"
		exit 3
	fi
	echo "airlock-mutants-apply: all $found patches apply"
)

failures=0
row() { # <label> <want exit> <want text> <output> <exit>
	if [[ "$5" == "$2" && "$4" == *"$3"* ]]; then
		printf 'PASS: %s\n' "$1"
	else
		printf 'FAIL: %s — exit %s (want %s); output:\n%s\n' "$1" "$5" "$2" "$4"
		failures=$((failures + 1))
	fi
}

fx="$(mktemp -d)"
trap 'rm -rf "$fx"' EXIT
for dir in "${CIPHER_MUTANT_DIRS[@]}" natsgrant infra/core; do
	mkdir -p "$fx/packages/envoy/$dir/testdata/mutants"
done
printf 'package natsgrant\n\n// GRANT=narrow\n' >"$fx/packages/envoy/natsgrant/grant.go"
: >"$fx/packages/envoy/infra/core/testdata/mutants/.keep"
printf '%s\n' '# nats-fixture-wide: a fixture mutant.' '# package: ./natsgrant/' '# must fail: TestFixture' '' \
	'--- a/packages/envoy/natsgrant/grant.go' '+++ b/packages/envoy/natsgrant/grant.go' '@@ -1,3 +1,3 @@' \
	' package natsgrant' ' ' '-// GRANT=narrow' '+// GRANT=wide' \
	>"$fx/packages/envoy/natsgrant/testdata/mutants/nats-fixture-wide.patch"
out="$(check_patches "$fx" natsgrant infra/core)"
row "a nats-* patch in a registered directory is checked and applies, and .keep is no patch" 0 \
	"airlock-mutants-apply: all 1 patches apply" "$out" $?

out="$(check_patches "$fx" natsgrant infra/core infra/routes)"
row "a listed package whose testdata/mutants the tree does not hold is refused, naming it" 1 \
	"FAIL: packages/envoy/infra/routes/testdata/mutants" "$out" $?

cp "$fx/packages/envoy/natsgrant/testdata/mutants/nats-fixture-wide.patch" "$fx/packages/envoy/infra/core/testdata/mutants/wide.patch"
out="$(check_patches "$fx" natsgrant infra/core)"
row "a patch without the nats- prefix in a registered directory is refused" 1 \
	"FAIL: packages/envoy/infra/core/testdata/mutants/wide.patch is not a nats-*.patch" "$out" $?

out="$(check_patches "$root" "${NATS_MUTANT_PACKAGES[@]}")"
status=$?
printf '%s\n' "$out"
if [ "$failures" -gt 0 ]; then
	printf '%d fixture check(s) of airlock-mutants-apply.test.sh failed\n' "$failures"
	exit 1
fi
exit "$status"
