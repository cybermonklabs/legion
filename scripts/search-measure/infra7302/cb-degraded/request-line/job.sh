#!/usr/bin/env bash
# The request-line reading of INFRA-7302's cb-degraded at the search head, in a Job:
# TestInfra7302RequestLines (infra7302_request_line_test.go beside this script, with
# ../s2/infra7302_trace_test.go for its post and report) runs in the head's dispatch api package
# against the runner's PostgreSQL sidecar, then runs again under control (m), the head with
# controls/m-line-drops-cause.patch applied, whose reading must show a line whose cause differs
# from its record's. Each run leaves its report and log under /work/out (the control's under
# /work/out/control-m). The Job's --ref is a commit of legion/INFRA-7302-measure whose tree is
# eb7fdeac's, whose CI image manifest gives the runner its sidecar, plus these files; its
# --second-ref is the head, at RT_SECOND_ROOT.
# Exit: the reading's go test exit; else 3 where the control was not caught; 2 where a step fails.
set -uo pipefail
export LC_ALL=C
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
head=${RT_SECOND_ROOT:?the runner names the head checkout (--second-ref)}
measure=${RT_ROOT:-$(git -C "$here" rev-parse --show-toplevel)}
test=TestInfra7302RequestLines
timeout=60m
harness=("$here/infra7302_request_line_test.go" "$here/../s2/infra7302_trace_test.go")
api=$head/packages/envoy/internal/dispatch/api
out=/work/out/request-line
mkdir -p "$out" || exit 2
{
	echo "measure commit $(git -C "$measure" rev-parse HEAD)"
	echo "head $(git -C "$head" rev-parse HEAD)"
	sha256sum "${harness[@]}" "$here/job.sh" "$here/controls/m-line-drops-cause.patch"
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

# reading DIR: the test, with its records under DIR, its log DIR/test.log; answers go test's exit.
reading() {
	mkdir -p "$1" || return 2
	(cd "$head/packages/envoy" && INFRA7302_OUT=$1 go test -count=1 -v -timeout="$timeout" -run "^$test\$" ./internal/dispatch/api/) >"$1/test.log" 2>&1
}

# control NAME PATCH EXPECT: the reading again on the head with PATCH applied, then PATCH taken
# back. It is caught where that reading fails and its log holds EXPECT (an extended regular
# expression): the failing assertion, which DIR/failing-assertions.txt keeps.
control() {
	local name=$1 patch=$2 expect=$3 dir=/work/out/control-$1 rc
	git -C "$head" apply "$patch" || { echo "control $name: $patch does not apply to the head"; return 2; }
	reading "$dir"
	rc=$?
	git -C "$head" apply -R "$patch" || return 2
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
grep -E '^INFRA7302_REQUEST_LINE ' /work/out/test.log >"$out/lines.jsonl"
mv /work/out/test.log "$out/test.log"
echo "reading: go test exit $rc; $(wc -l <"$out/lines.jsonl") rows posted"
grep -E -e "--- (PASS|FAIL|SKIP): $test" "$out/test.log" || echo "no result line of $test"
tail -n 40 "$out/test.log"
if grep -q -e '--- SKIP' "$out/test.log"; then
	echo "a skip measures nothing"
	((rc != 0)) || rc=1
fi
control m "$here/controls/m-line-drops-cause.patch" "stands? beside the record's"
crc=$?
((rc != 0)) && exit "$rc"
exit "$crc"
