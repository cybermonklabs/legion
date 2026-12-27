#!/usr/bin/env bash
# cb-keyword-equal of INFRA-7302: a search by keywords alone gives the same rows of the read and the
# same page, in the same order, with the same totals, at the head as at its base (README.md). On the
# restored expert-press seed at the head's schema, one connection exports a snapshot and stays open.
# Three passes over the same queries import it: the base's build, the head's, the base's again. Then
# each control, a mutation of the head built in this Job alone, reads the records that can show it.
# Exit: the first failing step's status, else 0. compare.py gives each cause its own status.
set -uo pipefail
here=$(dirname "$(realpath "${BASH_SOURCE[0]}")")
out=/work/out/cb-keyword-equal
# shellcheck source=../seed/common.sh
source "$here/../seed/common.sh"
: "${BASE_REF:?the launcher names the base, the commit of main that the head merged}"
sample=$out/sample.jsonl facts=$out/seed-facts.json draws=$out/draws.jsonl queries=$out/queries.jsonl
api=packages/envoy/internal/dispatch/api
controls=(body-scan-99 named-key capped-count swapped-rows)

take_sample() {
	if [[ -n $smoke ]]; then
		cp "$here/smoke-sample.jsonl" "$sample" && python3 -B "$here/replace.py" check "$sample"
	else
		python3 -B "$here/replace.py" unpack "$sample"
	fi
}

fetch_base() {
	mkdir -p /work/tmp/base && cd /work/tmp/base && git init -q && git remote add origin "$(git -C "$head_root" remote get-url origin)" &&
		git fetch -q --depth 1 origin "$BASE_REF" && git -c advice.detachedHead=false checkout -q --detach FETCH_HEAD &&
		[[ $(git rev-parse HEAD) == "$BASE_REF" ]] && git log -1 --format='%H %s'
}

# build_reader builds the API test binary of tree $1 as $2 with the tags $3 and the build flags after it.
build_reader() {
	(cd "$1/packages/envoy" && go test -c -tags "$3" "${@:4}" -o "/work/tmp/bin/$2.test" ./internal/dispatch/api) &&
		ls -la "/work/tmp/bin/$2.test"
}

# build_control builds the head with controls/$1.patch applied to a copy of its search_bm25.go, which
# Go's -overlay reads in the file's place, so the head's own tree stays as it is.
build_control() {
	local scratch=/work/tmp/control/$1
	mkdir -p "$scratch/$api" && cp "$head_root/$api/search_bm25.go" "$scratch/$api/" &&
		(cd "$scratch" && GIT_CEILING_DIRECTORIES=/work/tmp git apply --verbose "$here/controls/$1.patch") || return 1
	diff -u "$head_root/$api/search_bm25.go" "$scratch/$api/search_bm25.go"
	printf '{"Replace":{"%s":"%s"}}\n' "$head_root/$api/search_bm25.go" "$scratch/$api/search_bm25.go" >"$scratch/overlay.json"
	build_reader "$head_root" "api-$1" measure,keywordequal -overlay "$scratch/overlay.json"
}

# run_test runs test $2 of build $1 in its own tree. After its tests the binary lists every route that
# no request reached; those lines are dropped, or they would be the whole end of the log.
run_test() {
	local tree=$head_root
	[[ $1 != base ]] || tree=/work/tmp/base
	(cd "$tree/$api" && "/work/tmp/bin/api-$1.test" -test.run "^$2\$" -test.v -test.count=1 -test.timeout=6h) |
		sed -u -E '/^\t(DELETE|PATCH|POST|PUT) \//d'
	return "${PIPESTATUS[0]}"
}

seed_psql() {
	psql "$DISPATCH_BENCH_DATABASE_URL" -X -v ON_ERROR_STOP=1 "$@"
}

# settle_statistics gives the planner the statistics of the tables that the readying wrote.
settle_statistics() {
	seed_psql -c 'set statement_timeout = 0' -c 'vacuum (analyze) search_items' -c 'vacuum (analyze) search_items_bm25_terms' \
		-c 'analyze search_word_counts, search_word_projects'
}

read_facts() {
	seed_psql -q -At -f "$here/seed-facts.sql" >"$facts" && ls -la "$facts" && sha256sum "$facts"
}

# read_queries runs one pass: build $1 answers the queries $2 into $3, each in a transaction that
# imports the held snapshot.
read_queries() {
	KEYWORD_EQUAL_QUERIES=$2 KEYWORD_EQUAL_ANSWERS=$3 KEYWORD_EQUAL_SNAPSHOT=$snapshot \
		run_test "$1" TestKeywordEqualReadsTheQueries && sha256sum "$3"
}

# rows_written is how many rows of the seed any session has written since its statistics began.
rows_written() {
	seed_psql -At -c 'select coalesce(sum(n_tup_ins + n_tup_upd + n_tup_del), 0) from pg_stat_user_tables'
}

# ask_holder sends the lines $1... to the connection that holds the snapshot and prints the one line
# it answers. Bash unsets holder once that connection's psql has ended.
ask_holder() {
	local answer=""
	[[ -n ${holder[1]:-} ]] && printf '%s\n' "$@" >&"${holder[1]}" && read -r -t 60 answer <&"${holder[0]}"
	printf '%s\n' "${answer:-no answer}"
}

# hold_snapshot opens the connection that exports the snapshot and keeps its transaction open. It runs
# in this shell and not in a step, since a step's subshell would close the connection at its end.
hold_snapshot() {
	coproc holder { psql "$DISPATCH_BENCH_DATABASE_URL" -X -q -At -v ON_ERROR_STOP=1 2>&1; }
	read -r snapshot held_since < <(ask_holder 'set idle_in_transaction_session_timeout = 0;' 'set transaction_timeout = 0;' \
		'begin isolation level repeatable read read only;' "select pg_export_snapshot() || ' ' || extract(epoch from now());")
	[[ $snapshot =~ ^[0-9A-F-]+$ ]] || { printf 'no snapshot was exported: %s %s\n' "$snapshot" "$held_since"; return 1; }
	written_before=$(rows_written) && printf 'snapshot %s, held since %s; %s rows written so far\n' "$snapshot" "$held_since" "$written_before"
}

# release_snapshot holds the exporting transaction to be the one that began, still open after the last
# pass, and the seed to have taken no write in between.
release_snapshot() {
	local still written
	still=$(ask_holder 'select extract(epoch from now());' 'rollback;' '\q')
	[[ $still == "$held_since" ]] || { printf 'the transaction that exported the snapshot did not stay open: %s, not %s\n' "$still" "$held_since"; return 1; }
	written=$(rows_written) || return 1
	[[ $written == "$written_before" ]] || { printf 'the seed was written during the passes: %s rows, then %s\n' "$written_before" "$written"; return 1; }
	printf 'the snapshot was held to the end and no row was written\n'
}

compare() {
	python3 -B "$here/compare.py" "$@"
}

cd "$head_root" || exit 2
step identity identity || exit "$first"
step sample take_sample || exit "$first"
step base-fetch fetch_base || exit "$first"
step place-head place_measurement "$head_root" || exit "$first"
step place-base place_measurement /work/tmp/base || exit "$first"
step build-head build_reader "$head_root" api-head measure,keywordequal,keywordequalready || exit "$first"
step build-base build_reader /work/tmp/base api-base measure,keywordequal || exit "$first"
for control in "${controls[@]}"; do
	step "build-$control" build_control "$control" || exit "$first"
done
step restore restore_seed || exit "$first"

DISPATCH_BENCH_DATABASE_URL=$(admin_url "$seed_database")
export DISPATCH_BENCH_DATABASE_URL KEYWORD_EQUAL_ADDED_ISSUES=${KEYWORD_EQUAL_ADDED_ISSUES:-off}
step ready with_seed_progress run_test head TestKeywordEqualReadiesTheSeed || exit "$first"
step statistics with_seed_progress settle_statistics || exit "$first"
step facts with_seed_progress read_facts || exit "$first"
step draws python3 -B "$here/replace.py" draw "$sample" "$facts" "$draws" || exit "$first"

hold_snapshot || exit 3
step reference read_queries base "$draws" "$out/reference.jsonl" || exit "$first"
step queries python3 -B "$here/replace.py" settle "$draws" "$out/reference.jsonl" "$queries" || exit "$first"
step candidate read_queries head "$queries" "$out/candidate.jsonl" || exit "$first"
step reference-again read_queries base "$queries" "$out/reference-again.jsonl" || exit "$first"
step verdict compare verdict "$sample" "$queries" "$out/reference.jsonl" "$out/candidate.jsonl" "$out/reference-again.jsonl" "$out/verdicts.tsv"
for control in "${controls[@]}"; do
	step "witnesses-$control" compare witnesses "$control" "$queries" "$out/reference.jsonl" "$out/queries-$control.jsonl" || continue
	step "read-$control" read_queries "$control" "$out/queries-$control.jsonl" "$out/answers-$control.jsonl" || continue
	step "control-$control" compare control "$control" "$out/queries-$control.jsonl" "$out/reference.jsonl" "$out/answers-$control.jsonl"
done
release_snapshot || { ((first)) || first=3; }

# step shows the end of a log alone.
printf 'the whole verdict:\n' && cat "$out/verdict.log"
gzip -f "$out"/*.jsonl "$facts"
collect_default_logs
exit "$first"
