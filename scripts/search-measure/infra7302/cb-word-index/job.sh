#!/usr/bin/env bash
# cb-word-index of INFRA-7302's Verification v63: present search on the restored expert-press seed,
# with no load, through the head's handler and the base's, in three phases on the same rows:
# search_items_search built as gin (search), as the head's gin (project_key, kind, search), and as
# gin (search) again; then negative control (a), the head's index made partial on kind 'issue'.
# Exit: the first failing step's status, else 0; the control's compare must fail for the Job to pass.
set -uo pipefail
here=$(dirname "$(realpath "${BASH_SOURCE[0]}")")
out=/work/out/cb-word-index
# shellcheck source=../seed/common.sh
source "$here/../seed/common.sh"
: "${BASE_REF:?the launcher names the base, the merge base of the search head with main}"

gin_definition="using gin (search) with (fastupdate = off)"
composite_definition="using gin (project_key, kind, search) with (fastupdate = off)"
partial_definition="using gin (project_key, kind, search) with (fastupdate = off) where kind = 'issue'"

fetch_base() {
	mkdir -p /work/tmp/base && cd /work/tmp/base && git init -q && git remote add origin "$(git -C "$head_root" remote get-url origin)" &&
		git fetch -q --depth 1 origin "$BASE_REF" && git -c advice.detachedHead=false checkout -q --detach FETCH_HEAD &&
		[[ $(git rev-parse HEAD) == "$BASE_REF" ]] && git log -1 --format='%H %s'
}

# swap_to builds $1 as search_items_search in place of the index under that name, as the head's
# builder swaps (store/search_indexes.go): under a temporary name, then both renames in one
# transaction, then the old index dropped concurrently.
swap_to() {
	local bench
	bench=$(admin_url "$seed_database")
	psql "$bench" -X -v ON_ERROR_STOP=1 -c '\timing on' \
		-c 'set statement_timeout = 0' -c "set maintenance_work_mem = '1GB'" -c 'set max_parallel_maintenance_workers = 0' \
		-c 'drop index concurrently if exists search_items_search_next' \
		-c "create index concurrently search_items_search_next on search_items $1" &&
		psql "$bench" -X -v ON_ERROR_STOP=1 -1 -c 'alter index search_items_search rename to search_items_search_old' \
			-c 'alter index search_items_search_next rename to search_items_search' &&
		psql "$bench" -X -v ON_ERROR_STOP=1 -c 'set statement_timeout = 0' -c 'drop index concurrently search_items_search_old' -c 'analyze search_items' \
			-c "select c.relname, pg_get_indexdef(c.oid), pg_size_pretty(pg_relation_size(c.oid)) from pg_class c join pg_index i on i.indexrelid = c.oid where i.indrelid = 'search_items'::regclass order by 1"
}

# present runs the present search measurement with build $1's test binary in phase $2, whose index
# definition holds $3.
present() {
	local tree=$head_root
	[[ $1 == base ]] && tree=/work/tmp/base
	(cd "$tree/packages/envoy/internal/dispatch/api" &&
		DISPATCH_PRESENT_BUILD=$1 DISPATCH_PRESENT_PHASE=$2 DISPATCH_PRESENT_DEFINITION=$3 \
			"/work/tmp/bin/api-$1.test" -test.run '^TestSearchPresentIndexOnTheSeededDatabase$' -test.v -test.count=1 -test.timeout=4h)
}

compare() {
	python3 "$here/compare.py" --gin gin1 gin2 --new "$1" "${@:2}" --table "$out/table-$1.tsv" --verdict "$out/verdict-$1.json" "$out"/present-*.log
}

# control_caught passes where compare fails on the partial index with a plan that no longer reads
# search_items_search, which is how the check words control (a); it exits 1 where the control is
# not caught and 2 where compare could not judge.
control_caught() {
	compare control-partial-issue --build head
	local rc=$?
	((rc <= 1)) || return 2
	((rc == 1)) && grep -q 'reads .* in control-partial-issue' "$out/verdict-control-partial-issue.json" &&
		{ echo 'control (a) caught: the partial index fails the plan bar'; return 0; }
	printf 'control (a) not caught: compare exited %d\n' "$rc"
	return 1
}

# verdict runs a judgement whose exit 1 is the measurement's verdict. A smoke prints that verdict and
# goes on: on its small database a statement's plan and time differ from the seed's, so only a fault
# of the harness, any other exit, fails it.
verdict() {
	"$@"
	local rc=$?
	if ((rc == 1)) && [[ -n $smoke ]]; then
		echo 'smoke, not judged at this size: the verdict above'
		return 0
	fi
	return "$rc"
}

cd "$head_root" || exit 2
step identity identity || exit "$first"
step base-fetch fetch_base || exit "$first"
step place-head place_measurement "$head_root" || exit "$first"
step place-base place_measurement /work/tmp/base || exit "$first"
step build-head build_test "$head_root" api /work/tmp/bin/api-head.test || exit "$first"
step build-base build_test /work/tmp/base api /work/tmp/bin/api-base.test || exit "$first"
step restore restore_seed || exit "$first"

DISPATCH_BENCH_DATABASE_URL=$(admin_url "$seed_database")
export DISPATCH_BENCH_DATABASE_URL DISPATCH_BENCH_TIMING=1 DISPATCH_PRESENT_OUT=$out DISPATCH_PRESENT_SUBJECTS=$out/subjects.json
step ready bash -c 'cd "$1/packages/envoy/internal/dispatch/api" && /work/tmp/bin/api-head.test -test.run "^TestSearchPresentIndexReadiesTheSeededDatabase\$" -test.v -test.count=1 -test.timeout=3h' bash "$head_root" || exit "$first"
step subjects bash -c 'psql "$DISPATCH_BENCH_DATABASE_URL" -X -q -At -f "$1" >"$2" && cat "$2"' bash "$here/subjects.sql" "$out/subjects.json" || exit "$first"

for phase in gin1 composite gin2; do
	case $phase in
	composite) definition=$composite_definition want="USING gin (project_key, kind, search) WITH (fastupdate=off)" ;;
	*) definition=$gin_definition want="USING gin (search) WITH (fastupdate=off)" ;;
	esac
	step "swap-$phase" swap_to "$definition" || exit "$first"
	step "present-head-$phase" present head "$phase" "$want"
	step "present-base-$phase" present base "$phase" "$want"
done
step compare verdict compare composite
step swap-control swap_to "$partial_definition" || exit "$first"
step present-head-control-partial-issue present head control-partial-issue "WHERE (kind = 'issue'::text)"
step control verdict control_caught
collect_default_logs
grep -h 'PRESENT_RESULT' "$out"/present-*.log | sed 's/^.*PRESENT_RESULT //' >"$out/present-results.jsonl"
printf 'results: %s lines\n' "$(wc -l <"$out/present-results.jsonl")"
exit "$first"
