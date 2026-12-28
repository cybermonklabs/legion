#!/usr/bin/env bash
# Compiles every measurement file of this directory against the head it stands on, one group at a
# time as its job places them, and runs two tests of the head with a planted fault each.
set -uo pipefail
root=$PWD here=$PWD/scripts/search-measure/infra7302 api=$PWD/packages/envoy/internal/dispatch/api bad=0
fit() {
	local name=$1 tags=$2 package=$3 out=/work/out/fit-$1.log; shift 3
	(cd packages/envoy && go vet ${tags:+-tags=$tags} "$package") >"$out" 2>&1
	local rc=$?
	echo "FIT $name exit $rc"; [ $rc = 0 ] || { bad=1; grep -v downloading "$out" | head -20 | sed 's/^/FIT  /'; }
	git clean -fdq packages
}
placed() { local file base; for file in "$here/$1"/*__*_test.go; do base=$(basename "$file"); cp "$file" "packages/envoy/internal/dispatch/${base%%__*}/${base#*__}"; done; }
placed cb-create-steps; fit create-steps measure ./internal/dispatch/api
placed cb-related-recall; fit related-recall measure ./internal/dispatch/api
placed cb-word-index; fit speed-head measure,speed,speedhead ./internal/dispatch/api
placed cb-keyword-equal; fit keyword-equal measure,keywordequal ./internal/dispatch/api
placed cb-keyword-equal; fit keyword-equal-ready measure,keywordequalready ./internal/dispatch/api
placed cb-graph-build; fit graph-build measure ./internal/dispatch/store
cp "$here"/cb-degraded/s2/*_test.go "$here"/cb-degraded/request-line/*_test.go "$api"; fit degraded "" ./internal/dispatch/api
cp "$here"/cb-hidden-rows/plans/*_test.go "$here"/cb-degraded/s2/infra7302_trace_test.go "$api"; fit hidden-plans "" ./internal/dispatch/api
cp "$here"/cb-keyword-upkeep/infra7302_keyword_readers_measure_test.go "$api"; fit keyword-readers "" ./internal/dispatch/api
cp "$here"/cb-keyword-upkeep/infra7302_keyword_triggers_measure_test.go "$here"/cb-hidden-rows/infra7302_release_before_measure_test.go "$here"/two-build/*_test.go packages/envoy/cmd/dispatch/; fit two-build twobuild ./cmd/dispatch
cd packages/envoy
both='^(TestAPageWithAResolvedAskReadsOnOneConnection|TestARelatedAskCarriesTheStateOfTheSnapshotThatFoundIt|TestSearchAskHitsCarryTheirAnswerState)$'
go test -count=1 -v -run "$both" ./internal/dispatch/api >/work/out/both.log 2>&1; rc=$?
echo "TESTS exit $rc"; grep -E '^ *--- |_test.go:[0-9]+: ' /work/out/both.log | grep -v 'cloned from' | cut -c1-300; [ $rc = 0 ] || bad=1
fault() {
	python3 - "$2" "$3" "$4" <<'PY'
import sys
path, old, new = sys.argv[1:]
text = open(path).read()
assert text.count(old) == 1, path
open(path, 'w').write(text.replace(old, new))
PY
	go test -count=1 -v -run "$both" ./internal/dispatch/api >"/work/out/$1.log" 2>&1; local rc=$?
	if [ $rc != 0 ] && grep -qF -- "$5" "/work/out/$1.log"; then echo "RED $1 as expected"; else echo "NOT RED $1 exit $rc"; bad=1; grep -E '_test.go:[0-9]+: ' "/work/out/$1.log" | grep -v 'cloned from' | head -5 | cut -c1-300; fi
	git checkout -q -- .
}
fault answers-take-a-second-connection internal/dispatch/api/search_ask.go 's.loadAskAnswersByAsk(ctx, items.reads, items.asksResolved)' \
	's.loadAskAnswersByAsk(ctx, searchReads{pool: items.reads.pool, deadline: items.reads.deadline, clock: items.reads.clock}, items.asksResolved)' \
	"the page's reads did not end on the pool's one connection"
fault ask-state-from-a-later-read internal/dispatch/api/suggestions.go 'relatedAskStates(ctx, q, response.Results)' \
	'relatedAskStates(context.Background(), s.deps.Store.Pool, response.Results)' 'want open, the state of the snapshot that found it'
echo "verdict $bad"; exit $bad
