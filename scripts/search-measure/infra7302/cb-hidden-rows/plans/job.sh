#!/usr/bin/env bash
# The plan reading of INFRA-7302's cb-hidden-rows, part (1), at the search head, in a Job:
# TestInfra7302HiddenRowsPlans (infra7302_hidden_rows_plans_test.go beside this script) runs in the
# head's dispatch api package with the statement trace of cb-degraded's S2
# (../../cb-degraded/s2/infra7302_trace_test.go), against the runner's PostgreSQL sidecar. Then
# two controls run the reading again on a mutated head, each of whose readings must fail:
# (e), controls/e-walk-reads-every-project.patch, over the walked parts (present, cut, related),
# where a walk then reads every project's partition, the hidden one's among them; and (w),
# ../../cb-degraded/s2/controls/pass-drops-project.patch, over the filtered part, where a slice
# then takes another path on the fixture than on the twin. Each run leaves its report, records and
# log under /work/out (each control's under /work/out/control-<name>). The Job's --ref is a commit
# of legion/INFRA-7302-measure whose tree is eb7fdeac's, whose CI image manifest gives the runner
# its sidecar, plus these files; its --second-ref is the head, at RT_SECOND_ROOT.
# Exit: the reading's go test exit; else 3 where a control was not caught; 2 where a step fails.
set -uo pipefail
export LC_ALL=C
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
head=${RT_SECOND_ROOT:?the runner names the head checkout (--second-ref)}
measure=${RT_ROOT:-$(git -C "$here" rev-parse --show-toplevel)}
test=TestInfra7302HiddenRowsPlans
timeout=150m
harness=("$here/infra7302_hidden_rows_plans_test.go" "$here/../../cb-degraded/s2/infra7302_trace_test.go")
walk_patches=("$here"/../e-{issue,ask,message,document,comment}.patch "$here"/controls/e-inline-{issue,ask,message,other-project}.patch "$here/controls/e-walk-reads-every-project.patch")
pass_patch=$here/../../cb-degraded/s2/controls/pass-drops-project.patch
api=$head/packages/envoy/internal/dispatch/api
out=/work/out/hidden-rows-plans
mkdir -p "$out" || exit 2
{
	echo "measure commit $(git -C "$measure" rev-parse HEAD)"
	echo "head $(git -C "$head" rev-parse HEAD)"
	sha256sum "${harness[@]}" "$here/job.sh" "${walk_patches[@]}" "$pass_patch"
	go version
	test -n "${DISPATCH_TEST_DATABASE_URL:-}" || { echo "no DISPATCH_TEST_DATABASE_URL: the runner started no PostgreSQL sidecar"; exit 2; }
	psql "$DISPATCH_TEST_DATABASE_URL" -X -A -t -c "select version()" \
		-c "select name || ' ' || default_version from pg_available_extensions where name in ('vector', 'pg_textsearch') order by name" \
		-c "show shared_preload_libraries"
} >"$out/identity.txt" 2>&1 || { cat "$out/identity.txt"; exit 2; }
cat "$out/identity.txt"
for file in "${harness[@]}"; do
	[[ ! -e $api/$(basename "$file") ]] || { echo "the head already holds $api/$(basename "$file")" >&2; exit 2; }
	cp "$file" "$api/" || exit 2
done

# reading DIR [NAME=VALUE...]: the test, with its records under DIR, its log DIR/test.log, under
# the variables given; answers go test's exit.
reading() {
	local dir=$1
	shift
	mkdir -p "$dir" || return 2
	(cd "$head/packages/envoy" && env INFRA7302_OUT="$dir" "$@" go test -count=1 -v -timeout="$timeout" -run "^$test\$" ./internal/dispatch/api/) >"$dir/test.log" 2>&1
}

# control NAME PATCH EXPECT PARTS: the reading of PARTS again on the head with PATCH applied, then
# PATCH taken back. It is caught where that reading fails and its log holds EXPECT (an extended
# regular expression): the failing assertion, which DIR/failing-assertions.txt keeps.
control() {
	local name=$1 patch=$2 expect=$3 parts=$4 dir=/work/out/control-$1 rc
	local source_before source_after
	source_before=$(sha256sum "$api/search_meaning_walk_twin_test.go") || return 2
	git -C "$head" apply "$patch" || { echo "control $name: $patch does not apply to the head"; return 2; }
	reading "$dir" INFRA7302_PLANS_PARTS="$parts"
	rc=$?
	git -C "$head" apply -R "$patch" || return 2
	source_after=$(sha256sum "$api/search_meaning_walk_twin_test.go") || return 2
	[[ $source_before == "$source_after" ]] || { echo "control $name: source restoration identity differs"; return 2; }
	grep -E '^INFRA7302_PLANS ' "$dir/test.log" >"$dir/lines.jsonl"
	if grep -q -e '--- SKIP' "$dir/test.log" || grep -q -e 'shared graph catalog rejected' -e 'different readable rows or template origins' -e 'executed no Index Scan' -e 'shared hidden rows equal their source=false' "$dir/test.log"; then
		echo "control $name: invalid catalog, executed scan, or skipped reading"
		return 2
	fi
	grep -E -- "$expect" "$dir/test.log" | head -n 20 >"$dir/failing-assertions.txt"
	if ((rc != 0)) && [[ -s $dir/failing-assertions.txt ]]; then
		echo "control $name: caught (go test exit $rc); its failing assertions:"
		cat "$dir/failing-assertions.txt"
		return 0
	fi
	echo "control $name: NOT caught (go test exit $rc; $(wc -l <"$dir/failing-assertions.txt") lines match /$expect/)"
	return 3
}

reading /work/out
rc=$?
grep -E '^INFRA7302_PLANS ' /work/out/test.log >"$out/lines.jsonl"
mv /work/out/test.log "$out/test.log"
echo "reading: go test exit $rc; $(wc -l <"$out/lines.jsonl") requests posted, $(find "$out/statements" -type f 2>/dev/null | wc -l) statements read"
grep -E -e "--- (PASS|FAIL|SKIP): $test" "$out/test.log" || echo "no result line of $test"
tail -n 40 "$out/test.log"
if grep -q -e '--- SKIP' "$out/test.log"; then
	echo "a skip measures nothing"
	((rc != 0)) || rc=1
fi
erc=0
for kind in issue ask message document comment; do
	control "e-$kind" "$here/../e-$kind.patch" "it reads the graphs \[walk_twin_shared_${kind}_hnsw\], want meaning_vectors_p_" present,cut,related,filtered
	code=$?
	((code == 0)) || erc=$code
done
for arm in issue ask message other-project; do
	control "e-inline-$arm" "$here/controls/e-inline-$arm.patch" 'inline statement .*it reads the graphs .*which only a walk reads' inline
	code=$?
	((code == 0)) || erc=$code
done
control e "$here/controls/e-walk-reads-every-project.patch" 'its plan names meaning_vectors_p_priv' present,cut,related
code=$?
((code == 0)) || erc=$code
control w "$pass_patch" 'slice took .* on the fixture and .* on the twin' filtered
wrc=$?
((rc != 0)) && exit "$rc"
((erc != 0)) && exit "$erc"
exit "$wrc"
