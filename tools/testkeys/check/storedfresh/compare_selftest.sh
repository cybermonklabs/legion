#!/usr/bin/env bash
# compare.py decides c-stored-equals-fresh. This builds a small set of files by hand, where the
# right answer is known, and shows the judge giving each of its three answers.
#
# A judge that has never failed may be sound, or may be unable to fail. This breaks it on purpose,
# one fault at a time, and watches it fire; the first case is the known-good one, which must stay a
# PASS in the same run, so a judge that answers FAIL to everything is caught too.
#
#   tools/testkeys/check/storedfresh/compare_selftest.sh
set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
D=$(mktemp -d "${TMPDIR:-/tmp}/storedfresh-selftest.XXXXXX") || exit 70
trap 'rm -rf "$D"' EXIT
C1=1111111111111111111111111111111111111111
C2=2222222222222222222222222222222222222222
SLUG=packages_envoy_fixture
DIR=./packages/envoy/fixture
PKG=github.com/sjawhar/envoy/fixture

printf '%s\n%s\n' "$C1" "$C2" >"$D/commits.txt"
printf '%s\tplain\n' "$DIR" >"$D/programs.tsv"
printf '%s\tbody-only\t-\tone body\n%s\t-\ttype-change\tone type\n' "$C1" "$C2" >"$D/window.tsv"

# build W: a world in which every answer is the right one.
build() { # workdir
	local W=$1 c
	rm -rf "$W"
	for c in "$C1" "$C2"; do
		mkdir -p "$W/results/$c" "$W/inventory/$c" "$W/meta" "$W/store-$c"
		local base=$W/results/$c/$SLUG.plain inv=$W/inventory/$c/$SLUG.plain
		local arm
		for arm in kept fresh; do
			printf 'TestOne\tkey-one\nTestOne/sub\tkey-sub\n' >"$base.$arm.keys"
			echo 0 >"$base.$arm.status"
			echo "testkeys: 3 packages, 2 of them our own: 1 parsed or type-checked, 1 summaries read from the store; keys computed; 1.0s" >"$base.$arm.log"
			echo "$W/store-$c" >"$base.$arm.store"
		done
		# The read-nothing arm type-checks every own package; the kept arm, after the first commit,
		# only the changed one. Both traces are non-empty, and neither opens a stored record.
		printf 'check\t%s\tbodies\ncheck\t%s [%s.test]\tbodies\n' "$PKG" "$PKG" "$PKG" >"$base.fresh.trace"
		if [ "$c" = "$C1" ]; then
			cp "$base.fresh.trace" "$base.kept.trace"
		else
			printf 'check\t%s\tbodies\n' "$PKG" >"$base.kept.trace"
		fi
		printf 'TestOne\n' >"$inv.list"
		echo 0 >"$inv.list.status"
		printf '{"Action":"run","Test":"TestOne"}\n{"Action":"pass","Test":"TestOne"}\n{"Action":"run","Test":"TestOne/sub"}\n{"Action":"pass","Test":"TestOne/sub"}\n' >"$inv.run.jsonl"
		echo 0 >"$inv.run.status"
		echo "$c" >"$inv.runfrom"
		printf '%s\tTestOne\n%s\tTestOne/sub\n' "$DIR" "$DIR" >"$inv.subtests"
		echo 0 >"$inv.subtests.status"
		# One own package of the binary changed at C2; a second own package did not, and is the
		# package the read-nothing run analyses and the kept run does not.
		printf '%s\tpackages/envoy/fixture\t\ta.go|\t\n%s/other\tpackages/envoy/other\t\tb.go|\t\n' "$PKG" "$PKG" >"$W/meta/$c.$SLUG.plain.deps"
		echo 0 >"$W/meta/$c.$SLUG.plain.deps.status"
		printf 'packages/envoy/fixture/a.go\n' >"$W/meta/$c.changed-files"
	done
	# The read-nothing arm must analyse every own package, the other one included.
	for c in "$C1" "$C2"; do
		printf 'check\t%s\tbodies\ncheck\t%s/other\tbodies\n' "$PKG" "$PKG" >"$W/results/$c/$SLUG.plain.fresh.trace"
	done
	cp "$W/results/$C1/$SLUG.plain.fresh.trace" "$W/results/$C1/$SLUG.plain.kept.trace"
	printf 'check\t%s\tbodies\n' "$PKG" >"$W/results/$C2/$SLUG.plain.kept.trace"
}

judge() { python3 "$here/compare.py" "$1" "$D/commits.txt" "$D/programs.tsv" "$D/window.tsv" 2>&1; }

pass=0
fail=0
expect() { # name wanted-verdict wanted-text workdir
	local name=$1 want=$2 text=$3 w=$4 out got
	out=$(judge "$w")
	got=$(printf '%s\n' "$out" | sed -n 's/^c-stored-equals-fresh: \(PASS\|FAIL\|INCOMPLETE\)$/\1/p' | tail -1)
	if [ "$got" = "$want" ] && printf '%s\n' "$out" | grep -qF "$text"; then
		echo "OK   $name: $got, and the output says \"$text\""
		pass=$((pass + 1))
	else
		echo "BAD  $name: wanted $want with \"$text\", got ${got:-no verdict}"
		printf '%s\n' "$out" | sed -n '1,12p' | sed 's/^/       /'
		fail=$((fail + 1))
	fi
}

W=$D/w
build "$W"
expect "the known-good world" PASS "c-stored-equals-fresh: PASS" "$W"

build "$W"
printf 'TestOne\tANOTHER-KEY\nTestOne/sub\tkey-sub\n' >"$W/results/$C2/$SLUG.plain.fresh.keys"
expect "two keys differ" FAIL "key(s) differ" "$W"

build "$W"
printf 'TestOne\tkey-one\n' >"$W/results/$C2/$SLUG.plain.kept.keys"
printf 'TestOne\tkey-one\n' >"$W/results/$C2/$SLUG.plain.fresh.keys"
expect "one expected key removed from both arms" INCOMPLETE "lacks 1 expected key" "$W"

build "$W"
rm -f "$W/results/$C2/$SLUG.plain.kept.trace"
expect "one run's trace removed" INCOMPLETE "a run has no trace" "$W"

build "$W"
printf 'check\t%s\tbodies\ncheck\t%s/other\tbodies\n' "$PKG" "$PKG" >"$W/results/$C2/$SLUG.plain.kept.trace"
expect "the kept run analysed a package outside the changed ones" FAIL "outside the changed ones" "$W"

build "$W"
printf 'check\t%s\tbodies\n' "$PKG" >"$W/results/$C2/$SLUG.plain.fresh.trace"
expect "the read-nothing run did not analyse an own package" FAIL "did not type-check" "$W"

build "$W"
printf 'open\t%s/store-%s/ab/%s\n' "$W" "$C2" "$(printf 'a%.0s' {1..64})" >>"$W/results/$C2/$SLUG.plain.fresh.trace"
mkdir -p "$W/store-$C2/ab"
: >"$W/store-$C2/ab/$(printf 'a%.0s' {1..64})"
expect "the read-nothing run read a stored record" FAIL "read 1 stored record" "$W"

build "$W"
rm -rf "$W/results/$C2"
expect "a commit with no output" INCOMPLETE "a run has no output" "$W"

build "$W"
printf '%s\t-\t-\tno body\n%s\t-\ttype-change\tone type\n' "$C1" "$C2" >"$D/window.tsv"
expect "no commit whose whole diff is function bodies" FAIL "commits whose whole diff is function bodies: none" "$W"
printf '%s\tbody-only\t-\tone body\n%s\t-\ttype-change\tone type\n' "$C1" "$C2" >"$D/window.tsv"

build "$W"
rm -rf "$W/results" "$W/inventory" "$W/meta"
expect "a run that judged nothing it could read" INCOMPLETE "a run has no output" "$W"

build "$W"
printf 'packages/envoy/other/b_test.go\n' >>"$W/meta/$C2.changed-files"
expect "an edit to a dependency's tests, which this binary does not hold" PASS "c-stored-equals-fresh: PASS" "$W"

build "$W"
printf 'packages/envoy/other/b.go\n' >>"$W/meta/$C2.changed-files"
expect "a changed package that the kept run did not analyse" FAIL "did not type-check 1 changed package" "$W"

build "$W"
sed -i 's/b\.go|/b.go|gone.go|/' "$W/meta/$C1.$SLUG.plain.deps"
expect "a package that lost a file, which the kept run did not analyse" FAIL "did not type-check 1 changed package" "$W"

build "$W"
printf 'parse\t/w/trees/%s/packages/envoy/other/b.go\n' "$C2" >>"$W/results/$C2/$SLUG.plain.kept.trace"
expect "the kept run only parsed a package outside the changed ones" FAIL "outside the changed ones" "$W"

build "$W"
rm -f "$W/meta/$C1.$SLUG.plain.deps"
expect "no package list at the commit before" INCOMPLETE "no go list -deps package list" "$W"

echo
echo "compare.py self-test: $pass of $((pass + fail)) cases as wanted"
exit $((fail > 0))
