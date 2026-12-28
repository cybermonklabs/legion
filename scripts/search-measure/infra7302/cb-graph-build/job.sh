#!/usr/bin/env bash
# cb-graph-build part (4) of INFRA-7302's Verification v63: the head's builder builds every meaning
# graph of the restored expert-press seed at a budget that lets two builds run at once, while the
# measurement reads each build, its workers and the database server's memory each second, then one
# build's overhead at maintenance_work_mem 1MB (TestMeaningGraphBuildsKeepTheirBudgetsOnTheSeededDatabase).
# Exit: the first failing step's status, else 0.
set -uo pipefail
here=$(dirname "$(realpath "${BASH_SOURCE[0]}")")
out=/work/out/cb-graph-build
# shellcheck source=../seed/common.sh
source "$here/../seed/common.sh"
: "${DISPATCH_MEANING_GRAPH_BUILD_MEMORY:?}" "${DISPATCH_MEANING_GRAPH_BUILD_CPUS:?}" "${DISPATCH_MEANING_GRAPH_BUILD_WORKERS:?}"

measure() {
	(cd "$head_root/packages/envoy/internal/dispatch/store" &&
		/work/tmp/bin/store-head.test -test.run '^TestMeaningGraphBuildsKeepTheirBudgetsOnTheSeededDatabase$' -test.v -test.count=1 -test.timeout=11h)
}

cd "$head_root" || exit 2
step identity identity || exit "$first"
step place-head place_measurement "$head_root" || exit "$first"
step build-head build_test "$head_root" store /work/tmp/bin/store-head.test || exit "$first"
step restore restore_seed || exit "$first"
DISPATCH_BENCH_DATABASE_URL=$(admin_url "$seed_database")
backup_ref="a restored copy of rt-store $seed_key/$seed_object (sha256 $seed_sha256), discarded with this Job"
[[ -z $smoke ]] || backup_ref="a database cmd/dispatch-seed built in this Job at scale $smoke_scale, discarded with it"
export DISPATCH_BENCH_DATABASE_URL DISPATCH_BENCH_TIMING=1 DISPATCH_GRAPH_MEASURE_BACKUP_REF=$backup_ref
step graph-builds measure
grep -h 'GRAPH_MEASURE' "$out/graph-builds.log" | sed 's/^.*GRAPH_MEASURE //' >"$out/graph-measure.jsonl"
printf 'graph measure lines: %s\n' "$(wc -l <"$out/graph-measure.jsonl")"
grep '"kind":"verdict"' "$out/graph-measure.jsonl"
exit "$first"
