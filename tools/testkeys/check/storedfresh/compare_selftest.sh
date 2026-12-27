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
TARGET=//packages/envoy/fixture:fixture_test

# The fixture's own label and filter lists, which say what its one target runs. The expected tests
# of a variant are the listed names its targets take, not every name the binary lists, so the
# judge reads these; the two cases at the end show the narrowing doing its work and failing.
mkdir -p "$D/labels" "$D/filters"
export SF_LABELS=$D/labels SF_FILTERS=$D/filters
filter() { # the target's -test.run
	local c
	for c in "$C1" "$C2"; do
		printf '%s\tplain\t%s\t%s\tgo\n' "$DIR" "$TARGET" "$PKG" >"$D/labels/$c.labels.tsv"
		printf '%s\t%s\t\t\n' "$TARGET" "$1" >"$D/filters/$c.filters.tsv"
	done
}
filter '.*'

printf '%s\n%s\n' "$C1" "$C2" >"$D/commits.txt"
printf '%s\tplain\n' "$DIR" >"$D/programs.tsv"
printf '%s\tbody-only\t-\tone body\n%s\t-\ttype-change\tone type\n' "$C1" "$C2" >"$D/window.tsv"

# build W: a world in which every answer is the right one.
# A key is a hash, as the tool prints it; compare.py takes nothing else for one.
sum() { printf '%s' "$1" | sha256sum | cut -d' ' -f1; }
build() { # workdir
	local W=$1 c
	rm -rf "$W"
	for c in "$C1" "$C2"; do
		mkdir -p "$W/results/$c" "$W/inventory/$c" "$W/meta" "$W/store-$c" "$W/digests"
		# The digests of the Go files of this commit's tree, as run.sh writes them from the
		# worktree: `sha256sum` output, two spaces between the digest and the path. `doc.go` is one
		# file of the same name and the same bytes in two packages, one inside the changed set and
		# one outside it, which no digest can tell apart.
		{
			printf '%s  ./packages/envoy/fixture/a.go\n' "$(printf a | sha256sum | cut -d' ' -f1)"
			printf '%s  ./packages/envoy/other/b.go\n' "$(printf b | sha256sum | cut -d' ' -f1)"
			printf '%s  ./packages/envoy/spare/c.go\n' "$(printf c | sha256sum | cut -d' ' -f1)"
			printf '%s  ./packages/envoy/fixture/doc.go\n' "$(printf doc | sha256sum | cut -d' ' -f1)"
			printf '%s  ./packages/envoy/spare/doc.go\n' "$(printf doc | sha256sum | cut -d' ' -f1)"
			printf '%s  ./packages/envoy/other/doc.go\n' "$(printf otherdoc | sha256sum | cut -d' ' -f1)"
		} >"$W/digests/$c.digests.tsv"
		local base=$W/results/$c/$SLUG.plain inv=$W/inventory/$c/$SLUG.plain
		local arm
		for arm in kept fresh; do
			printf 'TestOne\t%s\nTestOne/sub\t%s\n' "$(sum one)" "$(sum sub)" >"$base.$arm.keys"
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
		# The binary holds three own packages. `fixture` is the one under test and changes at C2.
		# `other` embeds data.txt: an embedded file is hashed into its package's inputs exactly as
		# source is, so a diff naming it changes that package, and the cases below edit it.
		# `spare` is touched by no case, so every world keeps one package outside the changed set
		# and its dependants, which is what the check's third condition is measured on.
		printf '%s\tpackages/envoy/fixture\t\ta.go|\t\n%s/other\tpackages/envoy/other\t\tb.go|data.txt|\t\n%s/spare\tpackages/envoy/spare\t\tc.go|\t\n' "$PKG" "$PKG" "$PKG" >"$W/meta/$c.$SLUG.plain.deps"
		echo 0 >"$W/meta/$c.$SLUG.plain.deps.status"
		printf 'packages/envoy/fixture/a.go\n' >"$W/meta/$c.changed-files"
	done
	# The read-nothing arm must analyse every own package; the kept arm, after the first commit,
	# only the changed one.
	for c in "$C1" "$C2"; do
		printf 'check\t%s\tbodies\ncheck\t%s/other\tbodies\ncheck\t%s/spare\tbodies\n' "$PKG" "$PKG" "$PKG" >"$W/results/$c/$SLUG.plain.fresh.trace"
	done
	# At the first commit the store is empty, so the kept arm analyses everything the fresh one does.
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
printf 'TestOne\t%s\nTestOne/sub\t%s\n' "$(sum another)" "$(sum sub)" >"$W/results/$C2/$SLUG.plain.fresh.keys"
expect "two keys differ" FAIL "key(s) differ" "$W"

build "$W"
printf 'TestOne\t%s\n' "$(sum one)" >"$W/results/$C2/$SLUG.plain.kept.keys"
printf 'TestOne\t%s\n' "$(sum one)" >"$W/results/$C2/$SLUG.plain.fresh.keys"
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

# The tool parses every file by its base name (internal/keys/load.go), so the harness's tracer
# records the SHA-256 of the bytes beside it, and the judge places the pair in the commit's tree.
# In every world below the kept run type-checks the changed package, `fixture`, and nothing else.
parsed() { printf 'parse\t%s\t%s\n' "$1" "$2" >>"$W/results/$C2/$SLUG.plain.kept.trace"; }

build "$W"
parsed a.go "$(sum a)"
expect "the kept run parsed a file of the changed package" PASS "files parsed by base name in the kept run: 1, of them 1 placed in the changed packages and their dependants" "$W"

build "$W"
parsed b.go "$(sum b)"
expect "the kept run only parsed a file of an outside package" FAIL "outside the changed ones" "$W"

# The changed package holds a doc.go too, and the run type-checked it. A judge that reads the
# package from the name, or from what else the run did, takes this parse as inside.
build "$W"
parsed doc.go "$(sum otherdoc)"
expect "the kept run only parsed an outside file whose name the changed package holds too" FAIL "outside the changed ones" "$W"

build "$W"
parsed doc.go "$(sum doc)"
expect "a parsed file identical in name and bytes inside and outside the changed packages" INCOMPLETE "whose package the trace does not place" "$W"

build "$W"
printf 'parse\ta.go\n' >>"$W/results/$C2/$SLUG.plain.kept.trace"
expect "a parse line with no digest" INCOMPLETE "whose package the trace does not place" "$W"

build "$W"
parsed a.go "$(sum 'bytes of no file of the tree')"
expect "a parsed file whose bytes no file of the tree holds" INCOMPLETE "whose package the trace does not place" "$W"

build "$W"
parsed a.go "$(sum a)"
rm -f "$W/digests/$C2.digests.tsv"
expect "no digests of the commit's tree" INCOMPLETE "so the package of each parsed file is unread" "$W"

build "$W"
printf 'parse\ta.go\nparse\t/w/trees/%s/packages/envoy/other/b.go\n' "$C2" >>"$W/results/$C2/$SLUG.plain.kept.trace"
expect "a bare name beside a parse under a directory outside the changed set" FAIL "outside the changed ones" "$W"

build "$W"
rm -f "$W/meta/$C1.$SLUG.plain.deps"
expect "no package list at the commit before" INCOMPLETE "no go list -deps package list" "$W"

build "$W"
printf 'packages/envoy/other/data.txt\n' >>"$W/meta/$C2.changed-files"
printf 'check\t%s\tbodies\ncheck\t%s/other\tbodies\n' "$PKG" "$PKG" >"$W/results/$C2/$SLUG.plain.kept.trace"
expect "an edit to an embedded file, whose package the kept run analysed" PASS "c-stored-equals-fresh: PASS" "$W"

build "$W"
printf 'packages/envoy/other/data.txt\n' >>"$W/meta/$C2.changed-files"
expect "an edit to an embedded file, whose package the kept run did not analyse" FAIL "did not type-check 1 changed package" "$W"

# A file of the directory that `go list` names in no list of the package -- BUILD.bazel, a README,
# a .changes entry -- is not one of "its files": golist.go hashes GoFiles, Others, Embeds and
# Ignored, and nothing else per package. So a kept run that analyses a package for such a file did
# work the check does not allow it, and one that skips it is right.
build "$W"
printf 'packages/envoy/other/notes.md\n' >>"$W/meta/$C2.changed-files"
printf 'check\t%s\tbodies\ncheck\t%s/other\tbodies\n' "$PKG" "$PKG" >"$W/results/$C2/$SLUG.plain.kept.trace"
expect "an edit to a file go list names nowhere, whose package the kept run analysed" FAIL "outside the changed ones" "$W"

build "$W"
printf 'packages/envoy/other/notes.md\n' >>"$W/meta/$C2.changed-files"
expect "an edit to a file go list names nowhere, which the kept run skipped" PASS "c-stored-equals-fresh: PASS" "$W"

# A name keyed under a test whose names the scanner refuses is unresolved, never a failure.
build "$W"
for arm in kept fresh; do printf 'TestOne/dyn\t%s\n' "$(sum dyn)" >>"$W/results/$C2/$SLUG.plain.$arm.keys"; done
printf '%s\t?TestOne\ta_test.go:9\ta loop decides how often it runs: n\tcomputed\n' "$DIR" >>"$W/inventory/$C2/$SLUG.plain.subtests"
expect "a name keyed under a test the scanner refuses" PASS "so unresolved: 1," "$W"

build "$W"
for arm in kept fresh; do printf 'TestOne/ghost\t%s\n' "$(sum ghost)" >>"$W/results/$C2/$SLUG.plain.$arm.keys"; done
expect "a name keyed that the scanner decides and no run reports is a finding" PASS "decides and no run reports: 1," "$W"

# The tool names a place of the source whose name in a run is not known, with a reason and no key.
build "$W"
for arm in kept fresh; do printf '?fixture/a_test.go:9/x\tnot reusable: planted\n' >>"$W/results/$C2/$SLUG.plain.$arm.keys"; done
expect "a place without a key is no keyed name" PASS "decides and no run reports: 0," "$W"

# The expected tests of a variant are what its targets declare they run. These two worlds differ
# in one thing, the target's own -test.run: a test the target runs and the reference did not must
# fail the row, and a listed test the target's filter leaves out must not.
build "$W"
printf 'TestOne\nTestTwo\n' >"$W/inventory/$C2/$SLUG.plain.list"
filter '.*'
expect "a test the target runs with no result in the reference" INCOMPLETE "reports no event for 1 listed test(s): ['TestTwo']" "$W"

build "$W"
printf 'TestOne\nTestTwo\n' >"$W/inventory/$C2/$SLUG.plain.list"
filter '^TestOne$'
expect "a listed test the target's filter leaves out" PASS "1 are left out by their filters" "$W"
filter '.*'

# A target that declares no filter leaves the expected list unmade, which is no pass.
build "$W"
printf '%s\t\t\tthe fixture gives it none\n' "$TARGET" >"$D/filters/$C2.filters.tsv"
expect "a target that declares no filter" INCOMPLETE "declare no filter" "$W"
filter '.*'

# Every subtest name is accounted for: keyed (a constant name of the scanner that the run reports),
# computed (the site that computes it is shown), or the row is incomplete. The worlds below differ
# in what the scanner says of one place, and in whether the run reports a name there.
refused() { # test where why kind
	printf '%s\t?%s\t%s\t%s\t%s\n' "$DIR" "$1" "$2" "$3" "$4" >>"$W/inventory/$C2/$SLUG.plain.subtests"
}
reported() { # the reference reports one more subtest of TestOne
	printf '{"Action":"run","Test":"TestOne/dyn-7"}\n{"Action":"pass","Test":"TestOne/dyn-7"}\n' >>"$W/inventory/$C2/$SLUG.plain.run.jsonl"
}
build "$W"
reported
expect "a reported subtest under no refusal" INCOMPLETE "('TestOne/dyn-7', 'under no refusal of the scanner')" "$W"

also() { # the reference reports this subtest too
	printf '{"Action":"run","Test":"%s"}\n{"Action":"pass","Test":"%s"}\n' "$1" "$1" >>"$W/inventory/$C2/$SLUG.plain.run.jsonl"
}
keyed() { # name, then the arms that give it a key
	local name=$1 arm
	shift
	for arm in "$@"; do printf '%s\t%s\n' "$name" "$(sum "$name")" >>"$W/results/$C2/$SLUG.plain.$arm.keys"; done
}
loop='a loop decides how often it runs: n'
taken='a refused subtest may have taken its name'

build "$W"
reported
refused TestOne a_test.go:9 "$loop" computed
expect "a reported subtest whose computing site is shown" PASS "1 reported subtest(s) run with their parent: 1 whose own name the code computes, for example [('TestOne/dyn-7', 'TestOne at a_test.go:9 (a loop" "$W"

# A constant name that the scanner refuses, and the run reports, is expected: both arms must key it.
for given in "kept fresh:PASS:c-stored-equals-fresh: PASS" ":INCOMPLETE:the read-nothing run lacks 1 expected key(s): ['TestOne/dyn-7']" "kept:FAIL:1 key(s) differ"; do
	build "$W"
	reported
	refused TestOne a_test.go:9 "$loop" computed
	refused TestOne a_test.go:12 "$taken: \"dyn-7\"" constant
	# shellcheck disable=SC2086 # the arms are words
	keyed TestOne/dyn-7 ${given%%:*}
	rest=${given#*:}
	expect "a refused constant name the run reports, keyed by: ${given%%:*}" "${rest%%:*}" "${rest#*:}" "$W"
done

# Only a hash is a key: a line of any other wording, the same in both arms, is none.
build "$W"
reported
refused TestOne a_test.go:12 "$taken: \"dyn-7\"" constant
for arm in kept fresh; do printf 'TestOne/dyn-7\tno key: planted\n' >>"$W/results/$C2/$SLUG.plain.$arm.keys"; done
expect "a name whose line in both arms is no key and no known reason" INCOMPLETE "the kept run gives 1 expected name(s) no key: ['TestOne/dyn-7']" "$W"

# The same at a call that no test is seen to reach.
for given in "kept fresh:PASS:c-stored-equals-fresh: PASS" ":INCOMPLETE:the kept run lacks 1 expected key(s): ['TestOne/lost']"; do
	build "$W"
	also TestOne/lost
	refused '' a_test.go:9 'no test that this program follows reaches it: "lost"' constant
	# shellcheck disable=SC2086
	keyed TestOne/lost ${given%%:*}
	rest=${given#*:}
	expect "a reported name of a call no test is seen to reach, keyed by: ${given%%:*}" "${rest%%:*}" "${rest#*:}" "$W"
done

# A literal can hold ": ", a space and a slash. Read short, it matches no name, and the loop beside
# it would take the name for a computed one.
build "$W"
also "TestOne/a:_b/c_d"
refused TestOne a_test.go:9 "$loop" computed
refused TestOne a_test.go:12 "$taken: \"a: b/c d\"" constant
expect "a refused literal that holds a colon, a space and a slash" INCOMPLETE "lacks 1 expected key(s): ['TestOne/a:_b/c_d']" "$W"

# The scanner records a call in the body of a refused subtest under the test around that subtest.
build "$W"
also TestOne/outer
also TestOne/outer/inner
refused TestOne a_test.go:9 'a condition decides whether it runs: "outer"' constant
refused TestOne a_test.go:10 'the subtest around it is refused: "inner"' constant
keyed TestOne/outer kept fresh
expect "a constant name inside a refused constant one, without a key" INCOMPLETE "lacks 1 expected key(s): ['TestOne/outer/inner']" "$W"

build "$W"
reported
also TestOne/dyn-7/inner
refused TestOne a_test.go:9 "$loop" computed
refused TestOne a_test.go:10 'the subtest around it is refused: "inner"' constant
expect "a literal name inside a computed one, without a key" PASS "in the 2 PASS row(s), 2 reported subtests have no key of their own and run with their parent: 1 whose own name the code computes, 1 that a literal names inside" "$W"

# The scanner calls the inner literal computed as well, where a loop is around it.
build "$W"
reported
also TestOne/dyn-7/inner
refused TestOne a_test.go:9 "$loop" computed
refused TestOne a_test.go:10 'the subtest around it is refused: "inner"' computed
expect "the same, where the scanner itself calls it computed" PASS "1 that a literal names inside a subtest whose name the code computes, for example [('TestOne/dyn-7/inner'" "$W"

# That site is not where a name outside the loop comes from.
build "$W"
reported
also TestOne/inner
refused TestOne a_test.go:9 "$loop" computed
refused TestOne a_test.go:10 'the subtest around it is refused: "inner"' computed
expect "a name outside the computed one, of the same text" PASS "2 whose own name the code computes" "$W"

# What runs with its parent is covered by the parent's key, or by the reason that it has none.
for given in "":INCOMPLETE:"run with a parent that has neither a key nor a reason in the kept run: [('TestOne/dyn-7', 'TestOne')" \
	"not reusable: planted":INCOMPLETE:"the kept run gives 1 expected name(s) no key"; do
	build "$W"
	reported
	refused TestOne a_test.go:9 "$loop" computed
	for arm in kept fresh; do
		awk -F'\t' '$1 != "TestOne"' "$W/results/$C2/$SLUG.plain.$arm.keys" >"$W/without" && mv "$W/without" "$W/results/$C2/$SLUG.plain.$arm.keys"
		[ -z "${given%%:INC*}" ] || printf 'TestOne\t%s\n' "${given%%:INC*}" >>"$W/results/$C2/$SLUG.plain.$arm.keys"
	done
	expect "a computed name whose parent holds: ${given%%:INC*}" INCOMPLETE "${given#*:INCOMPLETE:}" "$W"
done
build "$W"
also TestOne/outer
also TestOne/outer/dyn-7
refused TestOne a_test.go:9 'a condition decides whether it runs: "outer"' constant
refused TestOne a_test.go:10 "$loop" computed
expect "a computed name whose parent is a constant subtest without a line" INCOMPLETE "[('TestOne/outer/dyn-7', 'TestOne/outer')]" "$W"

# A refused constant name that no run reports is listed with its site and its reason, and decides
# nothing.
build "$W"
refused TestOne a_test.go:9 'a condition decides whether it runs: "off"' constant
expect "a refused constant name no run reports" PASS "a_test.go:9 TestOne (a condition decides whether it runs: \"off\")" "$W"

# The run shows nothing about it where its test did not run to a pass, or a subtest of it did not.
for ended in TestOne:skip TestOne:fail TestOne/sub:skip; do
	build "$W"
	refused TestOne a_test.go:9 'a condition decides whether it runs: "off"' constant
	f=$W/inventory/$C2/$SLUG.plain.run.jsonl
	grep -vF "\"pass\",\"Test\":\"${ended%:*}\"" "$f" >"$W/without"
	[ "$(wc -l <"$W/without")" = "$(($(wc -l <"$f") - 1))" ] || { echo "the fixture has no pass of ${ended%:*}"; exit 70; }
	printf '{"Action":"%s","Test":"%s"}\n' "${ended#*:}" "${ended%:*}" >>"$W/without" && mv "$W/without" "$f"
	expect "the same where ${ended%:*} ended in a ${ended#*:}" INCOMPLETE "no event for 1 refused constant name(s) of a test that skipped or failed: ['TestOne at a_test.go:9" "$W"
done

build "$W"
refused '' a_test.go:9 'no test that this program follows reaches it: "lost"' constant
expect "the same at a call no test is seen to reach" PASS "a_test.go:9 no known test (no test that this program follows reaches it: \"lost\")" "$W"

build "$W"
reported
refused TestOne a_test.go:9 "$loop" computed
refused TestOne a_test.go:12 'an interface method that can register subtests is called: sub' opaque
expect "a computing site beside a place that names nothing" INCOMPLETE "no site shows that the code computes them" "$W"

build "$W"
reported
refused TestOne a_test.go:9 "$loop" computed
refused TestOne a_test.go:12 "$taken: string(kind)" constant
expect "a computing site beside a constant the refusal does not spell" INCOMPLETE "no site shows that the code computes them" "$W"

build "$W"
printf '%s\t?TestOne\ta_test.go:9\ta loop decides how often it runs: n\n' "$DIR" >>"$W/inventory/$C2/$SLUG.plain.subtests"
expect "a refusal that does not say what the name is" INCOMPLETE "do not say whether the name is constant" "$W"

build "$W"
printf '%s\tTestOne/quiet\n' "$DIR" >>"$W/inventory/$C2/$SLUG.plain.subtests"
expect "a constant name of the source the run does not report" INCOMPLETE "no event for 1 constant-named subtest(s) of the source: ['TestOne/quiet']" "$W"

# A digest line keeps the dot of a dot-directory: `lstrip("./")` takes every leading dot and slash,
# so `./.gen/g.go` was read as a file of `gen`, a directory the tree does not hold.
build "$W"
printf '%s  ./.gen/g.go\n' "$(sum g)" >>"$W/digests/$C2.digests.tsv"
parsed g.go "$(sum g)"
expect "a parsed file under a dot-directory of the root" FAIL "['.gen']" "$W"

# What each run must analyse comes from the commit's own file lists. A directory whose only Go
# files are external test files lists its import path with no file at all, so no run can parse or
# type-check it; the package a run analyses is `<path>_test [<path>.test]`, which the list names
# with its files. These four worlds hold both shapes, and a fifth shows the test-variant
# dependants.
external_only() { # the xonly directory: only external test files, at both commits
	# go list -test names three things for such a directory: the package itself with no file, its
	# external test package with the test files, and `<path>.test`, the main it generates, whose
	# one file is a generated file of the build cache. The judge expects the second alone.
	local c
	for c in "$C1" "$C2"; do
		printf '%s/xonly\tpackages/envoy/xonly\t\t\t\n' "$PKG" >>"$W/meta/$c.$SLUG.plain.deps"
		printf '%s/xonly_test [%s/xonly.test]\tpackages/envoy/xonly\t\tx_test.go|\t\n' "$PKG" "$PKG" \
			>>"$W/meta/$c.$SLUG.plain.deps"
		printf '%s/xonly.test\tpackages/envoy/xonly\t\t/work/gocache/00/0f-d|\t\n' "$PKG" \
			>>"$W/meta/$c.$SLUG.plain.deps"
	done
}

build "$W"
external_only
for c in "$C1" "$C2"; do
	printf 'check\t%s/xonly_test [%s/xonly.test]\tbodies\n' "$PKG" "$PKG" >>"$W/results/$c/$SLUG.plain.fresh.trace"
done
expect "a directory whose only Go files are external test files" PASS "c-stored-equals-fresh: PASS" "$W"

build "$W"
external_only
expect "the external test package of such a directory, which no run analysed" FAIL "fixture/xonly_test" "$W"

build "$W"
for c in "$C1" "$C2"; do
	printf '%s/both\tpackages/envoy/both\t\tb2.go|\t\n' "$PKG" >>"$W/meta/$c.$SLUG.plain.deps"
	printf '%s/both_test [%s/both.test]\tpackages/envoy/both\t\tb2_test.go|\t\n' "$PKG" "$PKG" \
		>>"$W/meta/$c.$SLUG.plain.deps"
	printf 'check\t%s/both_test [%s/both.test]\tbodies\n' "$PKG" "$PKG" >>"$W/results/$c/$SLUG.plain.fresh.trace"
done
expect "a directory with both kinds, whose own package no run analysed" FAIL "fixture/both'" "$W"

# A dep list names an import path, never the `[<path>.test]` variant of the same source. A commit
# that changes only a package's test files leaves the changed set holding that variant alone, and
# a dependant of the package is still a dependant.
test_variant() { # the fixture's test variant, and `other` importing the fixture
	local c
	for c in "$C1" "$C2"; do
		printf '%s\tpackages/envoy/fixture\t\ta.go|\t\n%s [%s.test]\tpackages/envoy/fixture\t\ta.go|a_test.go|\t\n%s/other\tpackages/envoy/other\t%s\tb.go|data.txt|\t\n%s/spare\tpackages/envoy/spare\t\tc.go|\t\n' \
			"$PKG" "$PKG" "$PKG" "$PKG" "$PKG" "$PKG" >"$W/meta/$c.$SLUG.plain.deps"
	done
	printf 'packages/envoy/fixture/a_test.go\n' >"$W/meta/$C2.changed-files"
}

build "$W"
test_variant
printf 'check\t%s [%s.test]\tbodies\ncheck\t%s/other\tbodies\n' "$PKG" "$PKG" "$PKG" >"$W/results/$C2/$SLUG.plain.kept.trace"
expect "a commit that changes only test files, and a dependant of that package" PASS "c-stored-equals-fresh: PASS" "$W"

build "$W"
test_variant
printf 'check\t%s [%s.test]\tbodies\ncheck\t%s/spare\tbodies\n' "$PKG" "$PKG" "$PKG" >"$W/results/$C2/$SLUG.plain.kept.trace"
expect "the same commit, with a package that depends on nothing changed" FAIL "outside the changed ones" "$W"

echo
echo "compare.py self-test: $pass of $((pass + fail)) cases as wanted"
exit $((fail > 0))
