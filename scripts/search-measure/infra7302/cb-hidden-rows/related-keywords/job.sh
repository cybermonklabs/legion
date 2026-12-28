#!/usr/bin/env bash
# cb-hidden-rows' related items for part 1, in a Job over the head at RT_SECOND_ROOT: the two twin walks that call the
# related-item check run with overlay.patch, under which the fixture's embedder refuses each query embedding, so each check
# answers by keywords alone on both databases. The overlay also holds the related items' order and count to the twin's, reads
# the whole answer for a hidden item's id, and fails an answer that is not marked keywords_only or that holds no item.
# Then the walk whose worker runs goes again with each control planted beside the overlay:
#   related-leg-every-project  the check's keyword leg reads every project, with no test of what its reader may read: the
#                              check names a row of the project that its reader may not read
#   u-author-comment           (u), the registry admitting author for comment: the server refuses to start
# (c) is no control here: the hidden rows of these walks share no word with a create that the walks send to the gate.
# Exit: 0 where both walks hold and each control is caught, else the walks' go test exit, 3 for a control, 2 for a step.
set -uo pipefail
export LC_ALL=C
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
head=${RT_SECOND_ROOT:?the runner names the head checkout (--second-ref)}
out=/work/out/related-keywords
walk=TestRowsAReaderMayNotReadChangeNoneOfItsOtherAnswers
walks=("$walk" "${walk}WithTheWorkerStopped")
# The readings of both walks: three requests on two sides, at ten phases with the worker running and at five without it.
readings=90
mkdir -p "$out" || exit 2
{
	echo "measure commit $(git -C "$here" rev-parse HEAD)"
	echo "head $(git -C "$head" rev-parse HEAD)"
	(cd "$here/.." && sha256sum related-keywords/job.sh related-keywords/overlay.patch related-keywords/controls/*.patch u-author-comment.patch)
	go version
} | tee "$out/identity.txt"
git -C "$head" apply "$here/overlay.patch" || { echo "overlay.patch does not apply to the head"; exit 2; }

# reading DIR TEST...: the tests, with their log in DIR/test.log; answers go test's exit.
reading() {
	local dir=$1 names
	shift
	names=$(IFS='|'; echo "$*")
	mkdir -p "$dir" || return 2
	(cd "$head/packages/envoy" && go test -tags testhooks -vet=off -count=1 -v -timeout=60m -run "^($names)\$" ./internal/dispatch/api/) >"$dir/test.log" 2>&1
}

# control NAME PATCH EXPECT: the first walk with PATCH beside the overlay. It is caught where the walk fails and its log holds
# EXPECT, an extended regular expression.
control() {
	local name=$1 patch=$2 expect=$3 dir=$out/control-$1 rc
	git -C "$head" apply "$patch" || { echo "control $name: $patch does not apply"; return 2; }
	reading "$dir" "$walk"
	rc=$?
	git -C "$head" apply -R "$patch" || return 2
	grep -E -- "$expect" "$dir/test.log" >"$dir/failing-assertions.txt"
	if ((rc != 0)) && [[ -s $dir/failing-assertions.txt ]]; then
		echo "control $name: caught (go test exit $rc) on $(wc -l <"$dir/failing-assertions.txt") lines, the first of them:"
		head -n 6 "$dir/failing-assertions.txt" | cut -c1-600
		return 0
	fi
	echo "control $name: NOT caught (go test exit $rc; no line matches /$expect/)"
	grep -E '_test\.go:[0-9]+: |panic: |^FAIL|\.go:[0-9]+:[0-9]+: ' "$dir/test.log" | grep -v 'related reading' | head -n 20 | cut -c1-400
	return 3
}

reading "$out" "${walks[@]}"
rc=$?
grep -oE 'related reading: .*' "$out/test.log" >"$out/readings.txt"
marked=$(grep -c 'answered search=keywords_only, ' "$out/readings.txt")
echo "the walks: go test exit $rc; $(wc -l <"$out/readings.txt") related answers read, $marked of them marked keywords_only"
echo "each answer, without its ids, and how often it was read:"
sed -E 's/ \([a-z]+ [^)]*\)//g' "$out/readings.txt" | sort | uniq -c
for name in "${walks[@]}"; do
	grep -E "^--- (PASS|FAIL|SKIP): $name " "$out/test.log" || { echo "no result line of $name"; ((rc != 0)) || rc=1; }
done
((rc == 0)) || grep -E '_test\.go:[0-9]+: |panic: |\.go:[0-9]+:[0-9]+: ' "$out/test.log" | grep -v 'related reading' | head -n 40 | cut -c1-600
if grep -q -e '--- SKIP' "$out/test.log"; then
	echo "a skip measures nothing"
	((rc != 0)) || rc=1
fi
if [[ $marked != "$readings" ]]; then
	echo "want $readings answers marked keywords_only"
	((rc != 0)) || rc=1
fi
control related-leg-every-project "$here/controls/related-leg-every-project.patch" \
	'_test[.]go:[0-9]+: fixture: the related-item check, .* answered hidden: a row of PRIV .*, which bob may not read' || ((rc != 0)) || rc=3
control u-author-comment "$here/../u-author-comment.patch" 'panic: api\.Register: .* may read: word counts: comment at author' || ((rc != 0)) || rc=3
exit "$rc"
