#!/usr/bin/env bash
# The negative controls that c-stored-equals-fresh names, run before the result they guard:
#
#   c1  a changed tool that takes an old summary as current and uses it gives another key and fails
#   c2  a tool that refuses the old summary and computes the right key does not fail for that
#   c3  a fresh run that reads a planted stored summary fails, also when its keys are equal
#   c4  one test's key removed from both outputs makes the result incomplete, keys still equal
#   c5  the record of the reads of one run removed makes the result incomplete
#
# c1 and c2 are two builds of the tool that differ in one line, each run over two commits in a row
# with the store kept. c3, c4 and c5 work on copies of c2's files, so the run itself is never
# changed. Each control says whether it fired; a control that does not fire fails this script, and
# so does c2 if it reports the difference that only c1 may report.
#
#   tools/testkeys/check/storedfresh/controls.sh <older commit> <newer commit> <program dir> <variant>
#
# Environment: SF_CONTROLS_OUT (default $TMPDIR/storedfresh-controls: in a build Job /work itself is
# root's and the command runs as uid 1000, so the controls write under TMPDIR, /work/tmp there).
set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../../../.." && pwd)
older=${1:?usage: controls.sh <older> <newer> <program dir> <variant>}
newer=${2:?usage: controls.sh <older> <newer> <program dir> <variant>}
program=${3:?usage: controls.sh <older> <newer> <program dir> <variant>}
variant=${4:-plain}
# The fifth argument names one control to run by itself (c1 to c5). A --script Job gives the pod
# its arguments and not this caller's environment, so the choice is an argument, not a variable.
SF_ONLY=${5:-${SF_ONLY:-}}

D=${SF_CONTROLS_OUT:-${TMPDIR:-/tmp}/storedfresh-controls}
mkdir -p "$D" || { echo "FATAL: cannot make $D; give SF_CONTROLS_OUT a directory this user can write" >&2; exit 70; }
exec > >(tee -a "$D/controls.log") 2>&1
say() { printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*"; }
slug=$(echo "${program#./}" | tr '/' '_')

printf '%s\n%s\n' "$older" "$newer" >"$D/commits.txt"
printf '%s\t%s\n' "$program" "$variant" >"$D/programs.tsv"
say "controls over $older -> $newer, program $program $variant"
say "the tool's commit: $(git -C "$root" rev-parse HEAD)"

fired=0
missed=0
fire() { # NAME CONDITION-TEXT  (reads the test's own exit)
	if [ "$2" = 0 ]; then
		say "CONTROL $1 FIRED: $3"
		fired=$((fired + 1))
	else
		say "CONTROL $1 DID NOT FIRE: $3"
		missed=$((missed + 1))
	fi
}

# A --script pod holds its output until it ends, so nothing of a run this long is readable while
# it runs. Each stage puts its own file in the run's store as it finishes (--store-key), where the
# caller reads it with `gcloud storage ls gs://theorem-build-io/out/legion/scored/<key>/`: the
# controls that have fired so far are then readable one by one, and a stage that is still running
# is the first one with no file.
publish() { # NAME FILE
	[ -n "${RT_STORE:-}" ] && [ -x "${RT_STORE:-}" ] || return 0
	"$RT_STORE" put "$2" "controls-$1.txt" >/dev/null 2>&1 ||
		say "could not store the result of $1; the log still holds it"
}

# stage NAME TEXT: a line that says where the run is, readable while it runs.
stage() {
	say "STAGE $1: $2"
	printf '%s\t%s\t%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$1" "$2" >"$D/stage-$1.txt"
	publish "stage-$1" "$D/stage-$1.txt"
}

# ------------------------------------------------------------------ the two builds of the tool
# Each build is of a whole copy of tools/, so build-traced-testkeys.sh, which reads the tree it sits
# in, builds that copy and no other. The two copies differ in one line of internal/keys/load.go:
# lookUp's store key holds st.inputs, the hash of the package's own files and settings. With
# st.pkg.ID in its place the key no longer moves when the package changes, so the run takes the
# summary an earlier commit wrote as the current one.
build_tool() { # name sed-expression
	# Two statements: bash expands every word of one `local` before it assigns any of them, so a
	# second name on the same line reads the first as unset, and `set -u` ends the run there.
	local name=$1 expr=$2
	local tree=$D/$name-tree
	local copy=$tree/tools
	if [ -x "$D/$name/testkeys-traced" ]; then
		say "$name: already built"
		return 0
	fi
	# The checkout with a copy of tools/ in it: tools/ imports packages/envoy and builds under the
	# repository's go.work, so the copy stands among links to everything else the checkout holds.
	rm -rf "$tree"
	mkdir -p "$tree" || return 1
	find "$root" -mindepth 1 -maxdepth 1 ! -name tools ! -name .git -exec ln -s -t "$tree" {} + || return 1
	cp -a "$root/tools" "$copy" || return 1
	if [ -n "$expr" ]; then
		local before after
		before=$(grep -c 'r.e.Analyser, r.variant, st.inputs' "$copy/testkeys/internal/keys/load.go")
		[ "$before" = 1 ] || { say "FATAL: lookUp's key line appears $before time(s) in load.go, not once"; return 1; }
		sed -i "$expr" "$copy/testkeys/internal/keys/load.go" || return 1
		after=$(grep -c 'r.e.Analyser, r.variant, st.pkg.ID' "$copy/testkeys/internal/keys/load.go")
		[ "$after" = 1 ] || { say "FATAL: the mutation did not apply"; return 1; }
		say "$name: the one changed line"
		diff -u "$root/tools/testkeys/internal/keys/load.go" "$copy/testkeys/internal/keys/load.go" | sed -n '1,20p'
	else
		diff -r -q "$root/tools/testkeys/internal/keys" "$copy/testkeys/internal/keys" &&
			say "$name: the copy of internal/keys is identical to the head's"
	fi
	# A bound on every step that can wait: six controls Jobs of this check have each sat at about
	# 25 millicores and 12 MiB for hours with nothing readable (a --script pod holds its output),
	# where the other pods of that cluster ran at 200 to 7000 millicores. A step that waits now
	# ends and says so, instead of spending the Job's deadline in silence.
	local bound=(timeout -k 30 "${SF_STEP_TIMEOUT:-2400}")
	# build-traced-testkeys.sh names the commit of the tree it builds, so the copy needs a HEAD.
	(cd "$copy" && "${bound[@]}" git init -q . && "${bound[@]}" git -c user.email=controls@legion -c user.name=controls commit -q --allow-empty -m "the copy the control builds") >/dev/null 2>&1 || true
	# Both builds share one patched Go toolchain under $D/traced: the script keeps the patched copy
	# when the Go version, the source toolchain and the patch are the same, and they are, since the
	# two tool copies differ in one line of testkeys and in nothing of the toolchain. Patching the
	# toolchain twice is the longest step of these controls and buys nothing.
	mkdir -p "$D/$name"
	# The harness's own tracer, which records the bytes of each parse, as run.sh builds the arms' tool.
	"${bound[@]}" "$copy/testkeys/check/storedfresh/build-traced-testkeys.sh" "$D/traced" >"$D/$name.build.out" 2>&1 ||
		{ say "FATAL: cannot build $name (exit $?; 124 is the ${SF_STEP_TIMEOUT:-2400}s bound)"; tail -n 20 "$D/$name.build.out"; return 1; }
	mv "$D/traced/testkeys-traced" "$D/$name/testkeys-traced" ||
		{ say "FATAL: $name built no binary"; return 1; }
	say "$name: built $D/$name/testkeys-traced ($(sha256sum "$D/$name/testkeys-traced" | cut -c1-12))"
}
# SF_ONLY names one control to run first, by itself: a Job that holds its output is readable only
# by its stage files, so the shortest path that exercises the build and one run of two commits is
# run alone before the five are run together. The order below is c2, c1, c3, c4, c5, and the run
# stops after the one SF_ONLY names.
last_one() { # NAME
	[ "${SF_ONLY:-}" = "$1" ] || return 0
	say "SF_ONLY=$1: this run stops after it; $fired fired or stayed quiet as required, $missed did not"
	printf 'only %s of ref %s: fired %s, missed %s\n' "$1" "$(git -C "$root" rev-parse HEAD)" "$fired" "$missed" >"$D/controls.result"
	publish result "$D/controls.result"
	exit $((missed > 0))
}

stage 00-start "the builds of the tool begin; the patched Go toolchain is the longest step"
build_tool control "" || { stage 01-build-failed "the unchanged tool did not build"; exit 70; }
stage 01-control-built "the unchanged tool is built"
if [ "${SF_ONLY:-}" != c2 ]; then
	build_tool mutant 's#r.e.Analyser, r.variant, st.inputs#r.e.Analyser, r.variant, st.pkg.ID#' ||
		{ stage 02-build-failed "the changed tool did not build"; exit 70; }
fi
stage 02-built "the tools this run needs are built; c2's run of two commits begins"

judge() { # workdir
	python3 "$here/compare.py" "$1" "$D/commits.txt" "$D/programs.tsv" 2>&1
}

# A run of two commits is bounded too, so a control that waits ends and says so. Each control's
# archives carry its own name (SF_STORE_PREFIX): c1 and c2 are two builds of the tool in one Job,
# and one RT_STORE serves both, so without it c1's run takes back the archive c2's run has just
# stored, runs nothing, and prints c2's own verdict.
run_arms() { # NAME OUT BIN
	# SF_INPOD_REFERENCE=1: the arms of the window make no executed run, but a control of the judge
	# needs a row that passes when nothing is wrong, so the program's own binary runs here. It is no
	# full reference: the pod has no PostgreSQL, and tests of ./internal/dispatch/push that need it
	# skip themselves (38 skips over the two commits, 34 tests listed at each).
	timeout -k 30 "${SF_RUN_TIMEOUT:-3600}" env SF_OUT="$2" SF_BIN="$3" SF_COMMITS="$D/commits.txt" \
		SF_PROGRAMS="$D/programs.tsv" SF_JOBS=1 SF_STORE_PREFIX="$1-" SF_INPOD_REFERENCE=1 \
		"$here/run.sh" 0 1
}

# ran_itself: the run this control made is its own, and no archive of another tool stood in for it.
ran_itself() { # NAME LOGFILE
	grep -q 'restored from an earlier Job' "$2" || return 0
	say "CONTROL $1 COULD NOT RUN: it took back an archive another run stored, so the tool under it never ran"
	missed=$((missed + 1))
	return 1
}

# ------------------------------------------------------------------ c2 first: the tool that refuses
say "######## c2: a tool that refuses the old summary and computes the right key"
if [ ! -f "$D/c2/done/$slug.$variant" ]; then
	run_arms c2 "$D/c2" "$D/control/testkeys-traced" >"$D/c2.run.out" 2>&1
	say "c2 run exit $?; tail:"
	tail -n 5 "$D/c2.run.out"
	ran_itself c2 "$D/c2.run.out" || exit 1
fi
judge "$D/c2" >"$D/c2.verdict"
sed -n '1,40p' "$D/c2.verdict"
grep -q 'key(s) differ' "$D/c2.verdict"
c2_differ=$?
# These patterns must be the judge's own words, and each must name the arm whose work makes it a
# failure: the judge prints "the kept run read N stored record(s)" as a note of every commit after
# the first, and the kept run's reads are what the check is for, so only the read-nothing run's
# reads are a violation. A pattern that matches nothing the judge can print makes c2 "stay quiet"
# whatever happens, so each is checked against the judge's source by itself. Checking the
# alternation as one pattern would let a sound alternative hide a broken one.
violations=(
	'the kept run analysed [0-9]+ package\(s\) or directory\(ies\) outside'
	'the kept run did not type-check [0-9]+ changed package\(s\)'
	'the read-nothing run read [0-9]+ stored record\(s\)'
	'the read-nothing run did not type-check [0-9]+ own package\(s\)'
)
printable=$(grep -oE '"[^"]*"' "$here/compare.py" | tr -d '"' | sed 's/%d/0/g; s/%s//g')
for pattern in 'key\(s\) differ' "${violations[@]}"; do
	grep -qE "$pattern" <<<"$printable" ||
		{ say "FATAL: no line compare.py can print matches /$pattern/, so c2 could not fail"; exit 70; }
done
violation=$(
	IFS='|'
	echo "${violations[*]}"
)
grep -qE "$violation" "$D/c2.verdict"
c2_violation=$?
if [ $c2_differ -ne 0 ] && [ $c2_violation -ne 0 ]; then
	say "CONTROL c2 STAYED QUIET, as it must: no key difference and no analysis or store violation"
	fired=$((fired + 1))
else
	say "CONTROL c2 FAILED: the unchanged tool reported the difference that only c1 may report"
	missed=$((missed + 1))
fi

publish c2 "$D/c2.verdict"
stage 03-c2-done "c2 is judged; c1's run of two commits begins"
last_one c2
# ------------------------------------------------------------------ c1: the tool that takes it
say "######## c1: a changed tool that takes an old summary as current and uses it"
if [ ! -f "$D/c1/done/$slug.$variant" ]; then
	run_arms c1 "$D/c1" "$D/mutant/testkeys-traced" >"$D/c1.run.out" 2>&1
	say "c1 run exit $?; tail:"
	tail -n 5 "$D/c1.run.out"
	ran_itself c1 "$D/c1.run.out" || exit 1
fi
judge "$D/c1" >"$D/c1.verdict"
sed -n '1,40p' "$D/c1.verdict"
grep -E "^FAIL +$newer" "$D/c1.verdict" | grep -q 'key(s) differ'
fire c1 $? "the changed tool gives another key at $newer and the row fails"
publish c1 "$D/c1.verdict"
stage 04-c1-done "c1 is judged; c3, c4 and c5 work on copies of c2's files"
last_one c1

# ------------------------------------------------------------------ c3: a planted stored summary
say "######## c3: a read-nothing run that reads a planted stored summary"
rm -rf "$D/c3"
mkdir -p "$D/c3/plant"
cp -a "$D/c2/." "$D/c3/" 2>/dev/null
rm -rf "$D/c3/stores" "$D/c3/trees" "$D/c3/traced"
record=$(find "$D/c2/stores/$slug.$variant" -type f | while read -r f; do
	if gzip -dc "$f" 2>/dev/null | head -c 200 | grep -q '"shape"'; then echo "$f"; break; fi
done)
if [ -z "$record" ]; then
	say "CONTROL c3 COULD NOT RUN: the kept store holds no package summary to plant"
	missed=$((missed + 1))
else
	say "the record planted: $record"
	mkdir -p "$D/c3/plant/$(basename "$(dirname "$record")")"
	cp "$record" "$D/c3/plant/$(basename "$(dirname "$record")")/"
	say "read back from the planted store before the run that must not use it (first 200 bytes, decoded):"
	gzip -dc "$D/c3/plant/$(basename "$(dirname "$record")")/$(basename "$record")" | head -c 200 | tr -d '\000'
	echo
	out=$D/c3/results/$newer/$slug.$variant.fresh
	: >"$out.trace"
	echo "$D/c3/plant" >"$out.store"
	TESTKEYS_TRACE=$out.trace BUILD_WORKSPACE_DIRECTORY=$D/c2/trees/$newer LEGION_PLATFORM=stored-equals-fresh \
		CGO_ENABLED=0 GOFLAGS= "$D/control/testkeys-traced" keys -store "$D/c3/plant" \
		-analysed "$out.analysed" "$program" >"$out.keys" 2>"$out.log"
	echo "$?" >"$out.status"
	say "the planted run's own count: $(grep -o '[0-9]* summaries read from the store' "$out.log" || echo unknown)"
	judge "$D/c3" >"$D/c3.verdict"
	sed -n '1,40p' "$D/c3.verdict"
	grep -E "^FAIL +$newer" "$D/c3.verdict" | grep -q 'read-nothing run read [0-9]* stored record'
	fire c3 $? "the read-nothing run read the planted summary and the row fails"
	if grep -E "^FAIL +$newer" "$D/c3.verdict" | grep -q 'key(s) differ'; then
		say "note: c3's keys also differ, so this control did not show the keys-equal case"
	else
		say "c3's two key sets are equal, and the row fails all the same, as the check requires"
	fi
fi

publish c3 "$D/c3.verdict"
stage 05-c3-done "c3 is judged"
last_one c3
# ------------------------------------------------------------------ c4: one key removed from both
say "######## c4: one test's key removed from both outputs"
rm -rf "$D/c4"
mkdir -p "$D/c4"
cp -a "$D/c2/." "$D/c4/" 2>/dev/null
rm -rf "$D/c4/stores" "$D/c4/trees" "$D/c4/traced"
victim=$(cut -f1 "$D/c4/results/$newer/$slug.$variant.kept.keys" | grep -v '^group' | grep -v '/' | head -n 1)
if [ -z "$victim" ]; then
	say "CONTROL c4 COULD NOT RUN: the kept run printed no key to remove"
	missed=$((missed + 1))
else
	say "removed from both outputs: $victim"
	for arm in kept fresh; do
		grep -v "^$victim	" "$D/c4/results/$newer/$slug.$variant.$arm.keys" >"$D/c4/x" &&
			mv "$D/c4/x" "$D/c4/results/$newer/$slug.$variant.$arm.keys"
	done
	judge "$D/c4" >"$D/c4.verdict"
	sed -n '1,40p' "$D/c4.verdict"
	grep -E "^INCOMPLETE +$newer" "$D/c4.verdict" | grep -q 'lacks [0-9]* expected key'
	fire c4 $? "the row is incomplete, although the two sets of keys are equal"
fi

publish c4 "$D/c4.verdict"
stage 06-c4-done "c4 is judged"
last_one c4
# ------------------------------------------------------------------ c5: one run's trace removed
say "######## c5: the record of the reads of one run removed"
rm -rf "$D/c5"
mkdir -p "$D/c5"
cp -a "$D/c2/." "$D/c5/" 2>/dev/null
rm -rf "$D/c5/stores" "$D/c5/trees" "$D/c5/traced"
rm -f "$D/c5/results/$newer/$slug.$variant.kept.trace"
say "removed: results/$newer/$slug.$variant.kept.trace"
judge "$D/c5" >"$D/c5.verdict"
sed -n '1,40p' "$D/c5.verdict"
grep -E "^INCOMPLETE +$newer" "$D/c5.verdict" | grep -q 'a run has no trace'
fire c5 $? "the row is incomplete, although the two sets of keys are equal"

publish c5 "$D/c5.verdict"
say "controls: $fired fired or stayed quiet as required, $missed did not"
# The result names the commit the pod ran, so a reader can hold it to one run ref and to no
# other: launch.sh refuses to start the arms, the reference or gotest without this line.
printf 'ref %s: fired %s, missed %s\n' "$(git -C "$root" rev-parse HEAD)" "$fired" "$missed" >"$D/controls.result"
publish result "$D/controls.result"
exit $((missed > 0))
