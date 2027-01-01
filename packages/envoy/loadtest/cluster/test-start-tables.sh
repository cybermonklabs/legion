# shellcheck shell=bash disable=SC2154 # sourced by cluster.test.sh, whose helpers and variables it uses

part_start_tables() {
local api worker job=worker-start-tables before=before-worker-tables split=(--layout split --api-replicas 2)
export LOADTEST_CLUSTER_ROOT=$tmp/root-start-tables
reset_fake
FAKE_MIGRATE=carries FAKE_BUILD_SETTINGS=DISPATCH_SEARCH_KEYWORD_LIST run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${split[@]}"
((RC == 0)) || fail "up of a build that lists DISPATCH_SEARCH_KEYWORD_LIST exited $RC: $(cat "$tmp/out")"
worker=$(kline 'scale deployment dispatch-worker --replicas 1') api=$(kline 'scale deployment dispatch --replicas 2')
in_order "migrate=$(job_event poll migrate-dispatch 0 Complete)" "before=$(kline "sh $before sh -c")" "read=$(kline "cat /work/logs/$before.rc")" "worker=$worker" "worker-ready=$(kline 'rollout status deployment/dispatch-worker')" "wait=$(kline "sh $job sh -c")" \
  "waited=$(kline "cat /work/logs/$job.rc")" "servers=$api"
grep -A12 -- "^$before " "$fake/runner-starts" | grep -qE -- ' -before-worker -out /work/before-worker-tables\.json$' || fail "the table is not read before the worker's start: $(grep -A12 -- "^$before " "$fake/runner-starts")"
grep -A12 -- "^$job " "$fake/runner-starts" | grep -qE -- ' -limit 1800s -read-before-worker /work/before-worker-tables\.json -worker-started-at [0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z -out /work/worker-start-tables\.json$' ||
  fail "the wait has no limit, no time of the worker's start or no record: $(grep -A12 -- "^$job " "$fake/runner-starts")"
for api in dispatch dispatch-worker; do
  grep -qE "set env deployment/$api .*DISPATCH_SEARCH_KEYWORD_LIST=one( |\$)" "$fake/kubectl.log" || fail "the Deployment $api was not given DISPATCH_SEARCH_KEYWORD_LIST=one: $(grep -F 'set env' "$fake/kubectl.log")"
done
run_cluster down --namespace "$ns"
pass "a build that lists DISPATCH_SEARCH_KEYWORD_LIST has it at one on every server, and its other servers start only after the search worker is ready and loadgen start-tables has ended well"

reset_fake
FAKE_RC_FAIL_JOB=$job FAKE_MIGRATE=carries FAKE_BUILD_SETTINGS=DISPATCH_SEARCH_KEYWORD_LIST run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${split[@]}"
{ ((RC != 0)) && grep -qF 'search_items_unwritten did not come down to 500 rows' "$tmp/out"; } || fail "up went on past a table that its worker did not clear, or does not name it (exit $RC): $(cat "$tmp/out")"
[ -n "$(kline 'scale deployment dispatch-worker --replicas 1')" ] && [ -z "$(kline 'scale deployment dispatch --replicas 2')" ] ||
  fail "a server started beside a worker that had not cleared the table: $(grep 'scale deployment' "$fake/kubectl.log")"
run_cluster down --namespace "$ns"
pass "a table that the worker has not cleared within the limit ends the start with the table named, before any other server"

reset_fake
FAKE_RC_FAIL_JOB=$before FAKE_MIGRATE=carries FAKE_BUILD_SETTINGS=DISPATCH_SEARCH_KEYWORD_LIST run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${split[@]}"
{ ((RC != 0)) && grep -qF "may not start on this database's search_items_unwritten" "$tmp/out"; } || fail "up went on past a table on which the worker may not start, or does not name it (exit $RC): $(cat "$tmp/out")"
[ -z "$(kline 'scale deployment dispatch-worker --replicas 1')$(kline 'scale deployment dispatch --replicas 2')" ] || fail "a server started on such a table: $(grep 'scale deployment' "$fake/kubectl.log")"
run_cluster down --namespace "$ns"
pass "a table on which the search worker may not start ends the start before any server"

reset_fake
FAKE_MIGRATE=carries FAKE_BUILD_SETTINGS=DISPATCH_SEARCH_KEYWORD_LIST run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${split[@]}" --dispatch-env DISPATCH_SEARCH_KEYWORD_LIST=kinds
((RC == 0)) && grep -q 'set env deployment/dispatch .*DISPATCH_SEARCH_KEYWORD_LIST=kinds' "$fake/kubectl.log" && ! grep -q 'DISPATCH_SEARCH_KEYWORD_LIST=one' "$fake/kubectl.log" ||
  fail "up did not keep the DISPATCH_SEARCH_KEYWORD_LIST that --dispatch-env gives (exit $RC): $(grep -F 'set env' "$fake/kubectl.log")"
in_order "servers=$(kline 'scale deployment dispatch --replicas 2')" "worker=$(kline 'scale deployment dispatch-worker --replicas 1')"
! grep -qE "^($job|$before) " "$fake/runner-starts" || fail "up waited for a table that no search reads at kinds: $(cat "$fake/runner-starts")"
run_cluster down --namespace "$ns"

reset_fake
FAKE_MIGRATE=carries run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${split[@]}"
((RC == 0)) || fail "up of a build without DISPATCH_SEARCH_KEYWORD_LIST exited $RC: $(cat "$tmp/out")"
in_order "servers=$(kline 'scale deployment dispatch --replicas 2')" "worker=$(kline 'scale deployment dispatch-worker --replicas 1')"
! grep -qE "^($job|$before) " "$fake/runner-starts" && ! grep -q 'DISPATCH_SEARCH_KEYWORD_LIST=' "$fake/kubectl.log" ||
  fail "a build without DISPATCH_SEARCH_KEYWORD_LIST was given it or waited for: $(cat "$fake/runner-starts")"
run_cluster down --namespace "$ns"
pass "a build that does not list DISPATCH_SEARCH_KEYWORD_LIST, and one whose --dispatch-env gives it another value than one, starts in the order of its layout with no wait"
}

start_tables_replay() {
  local name=$1 profile=$tmp/start-tables-search-profile.json
  printf '{"version":3,"sample":1}\n' >"$profile"
  run_cluster replay-mix --namespace "$ns" "$name" --mix "$replay_mix_file" "${embed_args[@]}" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 1m --search-profile "$profile"
}

part_start_tables_replay() {
local args
FAKE_MIGRATE=carries FAKE_BUILD_SETTINGS=DISPATCH_SEARCH_KEYWORD_LIST replay_mix_setup "$tmp/root-start-tables-replay"
start_tables_replay ready
((RC == 0)) || fail "replay-mix exited $RC: $(cat "$tmp/out")"
in_order "search-prepare=$(rline 'cat /work/logs/search-prepare-ready.rc')" "wait=$(rline 'sh start-tables-ready sh -c')" "waited=$(rline 'cat /work/logs/start-tables-ready.rc')" \
  "pg-statements=$(rline 'loadgen pg-statements')" "load=$(rline 'run -source mix')"
args=$(grep -A12 -- '^start-tables-ready ' "$fake/runner-starts")
grep -qE -- ' -limit 1800s -worker-start /work/worker-start-tables\.json -scope-questions -out /work/steps/ready/start-tables\.json$' <<<"$args" ||
  fail "the wait before the load has no limit, does not carry the worker's start or reads no document_scope_questions: $args"
pass "replay-mix starts its load only after loadgen start-tables has ended well, once its search text is prepared"

base=$(wc -l <"$fake/kubectl.log")
FAKE_RC_FAIL_JOB=start-tables-held start_tables_replay held
{ ((RC != 0)) && grep -qF 'replay-mix held: search_items_unwritten did not come down to 500 rows, or the one keyword list lacks its stored words or its index, so no load was started' "$tmp/out"; } ||
  fail "replay-mix went on past a table above 500 rows, or does not name it (exit $RC): $(cat "$tmp/out")"
[ -n "$(rline 'sh start-tables-held sh -c')" ] && [ -z "$(rline 'run -source mix')$(rline 'loadgen pg-statements')" ] || fail "replay-mix started a load after the failed wait"
run_cluster down --namespace "$ns"
pass "a table above 500 rows at the limit ends replay-mix with the table named, before any load"

FAKE_MIGRATE=carries replay_mix_setup "$tmp/root-start-tables-other"
FAKE_RC_FAIL_JOB=start-tables-other start_tables_replay other
((RC == 0)) && [ -n "$(rline 'run -source mix')" ] || fail "a failed count held the load of a build that clears no such table (exit $RC): $(cat "$tmp/out")"
args=$(grep -A12 -- '^start-tables-other ' "$fake/runner-starts")
[[ $args == *" -no-wait the run's servers do not have DISPATCH_SEARCH_KEYWORD_LIST at one"*" -scope-questions -out /work/steps/other/start-tables.json"* && $args != *" -limit "* ]] ||
  fail "a build that does not list DISPATCH_SEARCH_KEYWORD_LIST waited, or its record does not say why it did not: $args"
grep -qF "replay-mix other: loadgen start-tables failed, so the run's record lacks start-tables.json" "$tmp/out" || fail "replay-mix does not say that its record lacks the count: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
pass "a build that does not list DISPATCH_SEARCH_KEYWORD_LIST has the tables counted and its load held by neither"
}

part_prepare_scope_questions() {
local sql=$tmp/scope-questions.sql run_dir
prepare_stop_setup "$tmp/root-prepare-scope"
printf 'insert into document_scope_questions select 1;\n' >"$sql"
FAKE_SCOPE_COUNTS='9 7 7' run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" --scope-questions-sql "$sql"
((RC == 0)) || fail "prepare --scope-questions-sql exited $RC: $(cat "$tmp/out")"
in_order "migrate=$(job_event poll migrate-dispatch 0 Complete)" "multiply=$(kline 'copy-multiply')" "search-fill=$(kline 'cat /work/copy/copy-fills.json')" \
  "fill=$(kline '-f /work/scope-questions.sql')" "server=$(kline 'scale deployment dispatch --replicas 1')" "largest-graph=$(kline 'cat /work/copy/hnsw-m10.json')" "count=$(kline 'from public.document_scope_questions)')" "vacuum=$(kline 'VACUUM (FREEZE, ANALYZE)')" "mark-ready=$(kline '/work/loadgen copy -mark-ready ')"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
jq -e --arg s "$(sha256sum <"$sql" | cut -d' ' -f1)" '(.scope_questions | .sha256 == $s and .results == {"left out: its scope is owed an indexing": 2, "written: no question": 5} and .rows == 9 and .documents == 7 and .with_row == 7 and .started_at <= .ended_at)
  and ([.steps[] | select(.step == "scope-questions")] | length) == 1' "$run_dir/prepare.json" >/dev/null ||
  fail "prepare.json does not record the fill's file, time and rows: $(jq -c '{scope_questions, steps}' "$run_dir/prepare.json")"
! grep -qF 'NOT COMPLETE' "$tmp/out" || fail "prepare calls a whole fill incomplete"
! grep -rqF 'a question of the copy' "$tmp/out" "$run_dir/logs" "$run_dir/prepare.json" || fail "prepare kept a line of the fill's output that is none of its counts"
pass "prepare runs --scope-questions-sql once, after the multiply and its search fill and before the copy's first server, and records its hash, times, counts and rows"

prepare_stop_setup "$tmp/root-prepare-scope-part"
FAKE_SCOPE_COUNTS='5 7 5' run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" --scope-questions-sql "$sql"
((RC == 0)) && grep -qE '5 of 7 documents have one, so the fill is NOT COMPLETE' "$tmp/out" || fail "prepare stopped at an incomplete fill, or does not say so (exit $RC): $(cat "$tmp/out")"

prepare_stop_setup "$tmp/root-prepare-scope-failed"
FAKE_SCOPE_FILL_FAIL=1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" --scope-questions-sql "$sql"
{ ((RC == 1)) && grep -qE 'so the copy is not ready: psql:[^ ]*/work/scope-questions\.sql:4: ERROR:  23503; log ' "$tmp/out"; } || fail "prepare went on after a failed fill, or does not say why it failed (exit $RC): $(cat "$tmp/out")"
! grep -qF 'a question of the copy' "$tmp/out" || fail "prepare printed the words of psql's error, which quote a row"
! grep -q 'VACUUM' "$fake/pod-calls" && [ -z "$(kline '/work/loadgen copy -mark-ready ')" ] && [ ! -f "$fake/lock.json" ] ||
  fail "prepare froze the copy, marked it ready or did not run down after a failed fill"

reset_fake
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" --scope-questions-sql "$tmp/absent.sql"
{ ((RC != 0)) && grep -qF -- "--scope-questions-sql '$tmp/absent.sql' is not a file" "$tmp/out" && no_create; } || fail "prepare took a --scope-questions-sql that is no file, or made something first: $(cat "$tmp/out")"
pass "an incomplete fill is named and holds no copy; one that fails stops prepare before the freeze with psql's line and SQLSTATE alone, and a name of no file before the create"
}

part_prepare_unwritten() {
prepare_stop_setup "$tmp/root-prepare-unwritten-before"
FAKE_RC_FAIL_JOB=before-worker-tables FAKE_BUILD_SETTINGS=DISPATCH_SEARCH_KEYWORD_LIST run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
{ ((RC == 1)) && grep -qF "may not start on this database's search_items_unwritten" "$tmp/out"; } || fail "prepare went on past a table on which the worker may not start (exit $RC): $(cat "$tmp/out")"
in_order "migrate=$(job_event poll migrate-dispatch 0 Complete)" "before=$(kline 'sh before-worker-tables sh -c')"
[ -z "$(kline 'dispatch-fill')$(kline 'copy-multiply')" ] && [ ! -f "$fake/lock.json" ] || fail "prepare started a server or the multiply on such a table, or did not run down"

prepare_stop_setup "$tmp/root-prepare-unwritten-kinds"
FAKE_BUILD_SETTINGS=DISPATCH_SEARCH_KEYWORD_LIST run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" --dispatch-env DISPATCH_SEARCH_KEYWORD_LIST=kinds
{ ((RC == 1)) && grep -qF "must run with DISPATCH_SEARCH_KEYWORD_LIST at one" "$tmp/out" && [ -z "$(kline 'copy-multiply')" ]; } || fail "prepare took servers whose worker leaves rows, or did not stop before the multiply (exit $RC): $(cat "$tmp/out")"

prepare_stop_setup "$tmp/root-prepare-unwritten"
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 0)) || fail "prepare exited $RC: $(cat "$tmp/out")"
in_order "multiply=$(kline 'copy-multiply')" "visibility=$(kline '-check-visibility public' last)" "unwritten=$(kline 'from public.search_items_unwritten')" "vacuum=$(kline 'VACUUM (FREEZE, ANALYZE)')"
! grep -q 'scope-questions' "$fake/kubectl.log" || fail "prepare without --scope-questions-sql ran one"

prepare_stop_setup "$tmp/root-prepare-unwritten-held"
FAKE_READY_UNWRITTEN='pending:public.search_items_unwritten holds 3 rows' run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
{ ((RC == 1)) && grep -qF 'unwritten-rows was not ready within 1800 s: public.search_items_unwritten holds 3 rows' "$tmp/out"; } ||
  fail "prepare took a copy that holds rows in search_items_unwritten, or does not name them (exit $RC): $(cat "$tmp/out")"
! grep -q 'VACUUM' "$fake/pod-calls" && [ -z "$(kline '/work/loadgen copy -mark-ready ')" ] && [ ! -f "$fake/lock.json" ] || fail "prepare froze such a copy, marked it ready or did not run down"

prepare_stop_setup "$tmp/root-prepare-unwritten-absent"
FAKE_READY_ABSENT=search_items_unwritten run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 0)) && grep -qF 'unwritten-rows is absent: no public.search_items_unwritten' "$tmp/out" && [ -z "$(kline 'from public.search_items_unwritten')" ] ||
  fail "prepare held a copy whose database has no search_items_unwritten, or does not say so (exit $RC): $(cat "$tmp/out")"
pass "a copy is frozen and marked ready only with search_items_unwritten empty; one that holds a row at the limit stops prepare with the count, and a database without the table is named and goes on"
}

part_prepare_stored_words() {
prepare_stop_setup "$tmp/root-prepare-stored-words"
FAKE_READY_STORED_WORDS='pending:4 rows of public.search_items have a long text and no stored words' run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
{ ((RC == 1)) && grep -qF 'stored-words was not ready within 1 s: 4 rows of public.search_items have a long text and no stored words' "$tmp/out"; } ||
  fail "prepare took a copy whose long texts lack their stored words, or does not name them (exit $RC): $(cat "$tmp/out")"
! grep -q 'VACUUM' "$fake/pod-calls" && [ -z "$(kline '/work/loadgen copy -mark-ready ')" ] && [ ! -f "$fake/lock.json" ] || fail "prepare froze such a copy, marked it ready or did not run down"
pass "a copy whose long texts lack stored words stops prepare before the freeze with their count"
}
