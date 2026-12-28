#!/usr/bin/env bash
# Scratch run S2 of INFRA-7302's cb-degraded at the search head, in a Job: TestInfra7302S2PassPlans
# (infra7302_s2_test.go beside this script, with the statement trace of infra7302_trace_test.go)
# runs in the head's dispatch api package against the runner's PostgreSQL sidecar, then runs again
# under control (l), the head with controls/pass-drops-project.patch applied, whose reading must
# fail its rule that the pass's index read binds project_key. Each run leaves its report, records
# and log under /work/out (the control's under /work/out/control-l). The Job's --ref is a commit of
# legion/INFRA-7302-measure whose tree is eb7fdeac's, whose CI image manifest gives the runner its
# sidecar, plus these files; its --second-ref is the head, at RT_SECOND_ROOT.
# INFRA7302_S2_SCALE: 1x (default) or smoke, for the reading and the control alike.
# Exit: the reading's go test exit; else 3 where the control was not caught; 2 where a step fails.
set -uo pipefail
export LC_ALL=C
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
head=${RT_SECOND_ROOT:?the runner names the head checkout (--second-ref)}
measure=${RT_ROOT:-$(git -C "$here" rev-parse --show-toplevel)}
export INFRA7302_S2_SCALE=${INFRA7302_S2_SCALE:-1x}
test=TestInfra7302S2PassPlans
case $INFRA7302_S2_SCALE in
1x) timeout=4h ;;
smoke) timeout=40m ;;
*) echo "INFRA7302_S2_SCALE=$INFRA7302_S2_SCALE names no scale" >&2; exit 2 ;;
esac
harness=(infra7302_trace_test.go infra7302_s2_test.go)
api=$head/packages/envoy/internal/dispatch/api
out=/work/out/s2
mkdir -p "$out" || exit 2
{
	echo "measure commit $(git -C "$measure" rev-parse HEAD)"
	echo "head $(git -C "$head" rev-parse HEAD)"
	(cd "$here" && sha256sum "${harness[@]}" job.sh s1-citation.md controls/pass-drops-project.patch)
	go version
	echo "scale $INFRA7302_S2_SCALE, go test -timeout $timeout"
	test -n "${DISPATCH_TEST_DATABASE_URL:-}" || { echo "no DISPATCH_TEST_DATABASE_URL: the runner started no PostgreSQL sidecar"; exit 2; }
	psql "$DISPATCH_TEST_DATABASE_URL" -X -A -t -c "select version()" \
		-c "select name || ' ' || default_version from pg_available_extensions where name in ('vector', 'pg_textsearch') order by name" \
		-c "show shared_preload_libraries"
} >"$out/identity.txt" 2>&1 || { cat "$out/identity.txt"; exit 2; }
cat "$out/identity.txt"
for file in "${harness[@]}"; do
	[[ ! -e $api/$file ]] || { echo "the head already holds $api/$file" >&2; exit 2; }
	cp "$here/$file" "$api/$file" || exit 2
done
cp "$here/s1-citation.md" "$out/" || exit 2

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
grep -E '^(INFRA7302_S2|INFRA7302_S2_FIXTURE) ' "/work/out/test.log" >"$out/lines.jsonl"
mv /work/out/test.log "$out/test.log"
echo "reading: go test exit $rc; $(grep -c '^INFRA7302_S2 ' "$out/lines.jsonl") searches posted"
grep -E -e "--- (PASS|FAIL|SKIP): $test" "$out/test.log" || echo "no result line of $test"
tail -n 40 "$out/test.log"
if grep -q -e '--- SKIP' "$out/test.log"; then
	echo "a skip measures nothing"
	((rc != 0)) || rc=1
fi
control l "$here/controls/pass-drops-project.patch" 'pass index read binding project_key: reads'
crc=$?
((rc != 0)) && exit "$rc"
exit "$crc"
