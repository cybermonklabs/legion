# shellcheck shell=bash disable=SC2154 # sourced by cluster.test.sh, whose helpers and variables it uses

readonly old_snapshot=2026-12-19T03:00:00.123456Z
readonly old_reason="the month's one dump & its owner's \$HOME"
readonly old_args=(--accept-dump "$old_snapshot" --accept-dump-reason "$old_reason")
readonly old_flags=" -accept-dump $old_snapshot -accept-dump-reason 'the month'\\''s one dump & its owner'\\''s \$HOME'"
readonly claim_args=(--dump-claim one-dump --dump-prefix scrubbed-1 --dump-manifest-sha256 "$sealed_sum")

# refused_unchanged WHAT WORDS ARGS...: cluster.sh ARGS stops, saying WORDS, before it makes anything.
refused_unchanged() {
  local what=$1 words=$2
  shift 2
  run_cluster "$@"
  { ((RC != 0)) && grep -qF -- "$words" "$tmp/out"; } || fail "$what exited $RC, not refused with '$words': $(tail -n 3 "$tmp/out")"
  no_create || fail "$what made something before it was refused"
}

# without FLAG... -- ARGS...: ARGS without each FLAG and its value, in the array kept.
without() {
  local drop=" "
  while [ "$1" != -- ]; do drop+="$1 " && shift; done
  shift
  kept=()
  while (($# > 0)); do
    if [[ $drop == *" $1 "* ]]; then shift 2; else kept+=("$1") && shift; fi
  done
}

accept_dump_refused() {
  local what=$1 bad
  shift
  refused_unchanged "$what with a time and no reason" '--accept-dump TIME and --accept-dump-reason TEXT are given together or not at all' "$@" --accept-dump "$old_snapshot"
  refused_unchanged "$what with a reason and no time" '--accept-dump TIME and --accept-dump-reason TEXT are given together or not at all' "$@" --accept-dump-reason why
  refused_unchanged "$what with an empty reason" '--accept-dump TIME and --accept-dump-reason TEXT are given together or not at all' "$@" --accept-dump "$old_snapshot" --accept-dump-reason ' '
  for bad in yesterday 2026-12-19 "$old_snapshot -dsn-file x"; do
    refused_unchanged "$what of the time '$bad'" "--accept-dump '$bad' is not an RFC3339 timestamp" "$@" --accept-dump "$bad" --accept-dump-reason why
  done
  refused_unchanged "$what with a reason of two lines" '--accept-dump-reason is one line of text' "$@" --accept-dump "$old_snapshot" --accept-dump-reason $'a\nb'
}

claim_up() {
  restore_cloudsql_setup "$1"
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --db-empty
  ((RC == 0)) || fail "up --database cloudsql --db-empty exited $RC: $(cat "$tmp/out")"
  run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
}

part_restore_accept_dump() {

local run_dir
restore_cloudsql_setup "$tmp/root-accept-dump"
accept_dump_refused restore restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix"
claim_up "$tmp/root-accept-dump"
FAKE_RESTORE=old run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix"
{ ((RC == 1)) && grep -qF 'more than 24h0m0s before' "$tmp/out"; } || fail "restore took a dump older than a day with no exception (exit $RC): $(tail -n 3 "$tmp/out")"
rm -f -- "$fake/cloudsql-dispatch-db"
FAKE_RESTORE=old run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" "${old_args[@]}"
((RC == 0)) || fail "restore of an old dump with its named exception exited $RC: $(tail -n 5 "$tmp/out")"
[[ $(cat "$fake/restore-runs") == *"$old_flags"* ]] || fail "loadgen restore did not get the exception quoted whole: $(cat "$fake/restore-runs")"
grep -qF -- "-accept-dump-reason $old_reason" "$fake/loadgen.log" || fail "loadgen restore did not read the reason whole: $(grep '^restore' "$fake/loadgen.log")"
run_cluster down --namespace "$ns"
pass "restore passes --accept-dump and --accept-dump-reason on to loadgen restore whole, which refuses a dump older than a day without them; one of the two alone, a time that is none and a reason of two lines are refused before anything is made"
}

part_restore_dump_claim() {

local run_dir doc claim_run
restore_cloudsql_setup "$tmp/root-dump-claim"
refused_unchanged "restore of two places" '--dump-bucket and --dump-claim are two places of one dump; give one' restore --namespace "$ns" "${claim_args[@]}" --dump-bucket "$restore_bucket"
refused_unchanged "restore of a claim that is no name" "--dump-claim 'a/b' is no name of a PersistentVolumeClaim" restore --namespace "$ns" --dump-claim a/b --dump-prefix scrubbed-1
refused_unchanged "restore of a sealed claim" '--dump-key-secret is a sealed dump' restore --namespace "$ns" "${claim_args[@]}" --dump-key-secret "$sealed_key"
refused_unchanged "restore of a claim's short SHA-256" 'is not 64 lower-case hex digits' restore --namespace "$ns" --dump-claim one-dump --dump-prefix scrubbed-1 --dump-manifest-sha256 "${sealed_sum:1}"
claim_up "$tmp/root-dump-claim"
FAKE_SCRUBBED_DUMP=1 run_cluster restore --namespace "$ns" "${claim_args[@]}" "${old_args[@]}"
((RC == 0)) || fail "restore of a claim's dump exited $RC: $(tail -n 5 "$tmp/out")"
doc=$(awk '/^# restore.yaml:/ { on = 1; doc = "" } on { doc = doc $0 "\n" } /^---$/ { on = 0 } END { printf "%s", doc }' "$fake/created.yaml")
grep -qxF '          persistentVolumeClaim: {claimName: one-dump, readOnly: true}' <<<"$doc" && ! grep -qE 'bucketName:|__[A-Z]' <<<"$doc" ||
  fail "the restore Job does not mount the claim alone, read-only: $doc"
claim_run=$(cat "$fake/restore-runs")
# shellcheck disable=SC2016 # the restore pod's sh variables, as the recorded script holds them
[[ $claim_run == *'/work/loadgen restore -dump "$1" -dump-prefix "$2" -dsn-file "$f" -jobs "$3" -dump-manifest-sha256 "$4"'"$old_flags"* && $claim_run == *" sh /dump scrubbed-1 4 $sealed_sum"* ]] ||
  fail "loadgen restore did not get the claim's root, the dump's name, the manifest's SHA-256 and the exception: $claim_run"
jq -e '.restore | .claim == "one-dump" and has("bucket") == false and .dump_prefix == "scrubbed-1" and .scrubbed_dump == {dump_prefix: "scrubbed-1"} and .copy_id == "copy-20261219T030000Z"' \
  "$run_dir/state.json" >/dev/null || fail "state.json does not record the claim, the scrubbed dump and the copy id that the database holds: $(jq -c .restore "$run_dir/state.json")"
run_cluster copy --namespace "$ns" --private-projects none --public-projects "$public_projects" --multiple 10
{ ((RC != 0)) && grep -qF "copy: run $(basename "$run_dir")'s database holds the dump of a scrubbed copy, which cluster.sh prepare alone goes on with" "$tmp/out"; } ||
  fail "copy went on with a scrubbed copy's dump (exit $RC): $(tail -n 3 "$tmp/out")"
! grep -q '^copy-' "$fake/runner-starts" || fail "copy started a step on a scrubbed copy's dump: $(cat "$fake/runner-starts")"
run_cluster down --namespace "$ns"
pass "restore --dump-claim mounts the claim read-only and no bucket, gives loadgen restore the claim's root and the manifest's SHA-256, and records the claim, the scrubbed dump and the copy id that the database holds; two places, a key, a claim that is no name and a short SHA-256 are refused before anything is made, and copy refuses such a database"
}

scrubbed_dump_refusals() {
  local kept=()
  prepare_stop_setup "$tmp/root-scrubbed-refusals"
  without --dump-bucket --dump-prefix -- "${prep_args[@]}"
  refused_unchanged "prepare of a claim without the manifest's SHA-256" 'prepare: --dump-manifest-sha256 HEX is required with --dump-claim' \
    prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${kept[@]}" --dump-claim one-dump --dump-prefix scrubbed-1
  refused_unchanged "prepare of a claim with --scrub-first" "--scrub-first is for production's dump: the copy whose dump --dump-claim holds is scrubbed" \
    prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${kept[@]}" "${claim_args[@]}" --scrub-first
  refused_unchanged "prepare of two places" '--dump-bucket and --dump-claim are two places of one dump; give one' \
    prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" --dump-claim one-dump
  accept_dump_refused prepare prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
  without --dump-bucket --dump-prefix --public-projects --multiple -- "${prep_args[@]}"
  refused_unchanged "prepare of a seed with a claim" 'so --dump-claim, --dump-bucket and --dump-prefix are refused beside it' \
    prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${kept[@]}" --seed-manifest "$tmp/none.json" --dump-claim one-dump
  refused_unchanged "prepare of a seed with an exception" "--accept-dump and --scrub-first are a dump's, so they are refused beside --seed-manifest" \
    prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${kept[@]}" --seed-manifest "$tmp/none.json" "${old_args[@]}"
  refused_unchanged "prepare of a seed with --scrub-first" "--accept-dump and --scrub-first are a dump's, so they are refused beside --seed-manifest" \
    prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${kept[@]}" --seed-manifest "$tmp/none.json" --scrub-first
  [ ! -s "$fake/scratch-sql-calls" ] || fail "a refused prepare ran the tool: $(cat "$fake/scratch-sql-calls")"
}

# scrubbed_order_checks ID WHAT: what holds of the new order whichever dump it started from: ID is the copy id
# of each run on the main copy and on the clone.
scrubbed_order_checks() {
  local id=$1 what=$2 clone_at m1_delete_at job starts=$fake/runner-starts
  clone_at=$(awk '$2 == "clone" { print $1; exit }' "$fake/scratch-sql-calls")
  m1_delete_at=$(awk -v i="$m1inst" '$2 == "delete" && $3 == i { print $1; exit }' "$fake/scratch-sql-calls")
  ! grep -qE 'scale deployment dispatch-(fill|rank) |copy-rank-make' "$fake/kubectl.log" ||
    fail "$what started a server on the copy before its multiply, or made a ranking copy: $(grep -nE 'scale deployment dispatch-(fill|rank) |copy-rank-make' "$fake/kubectl.log" | cut -c1-200)"
  in_order "drop=$(kline 'drop index public."meaning_vectors_p1_hnsw"')" "clone=$clone_at" "m1-deadlock-on=$(deadlock_at m1 set 10s)" "m1-deadlock-10s=$(deadlock_at m1 read 10s)" "m1-multiply=$(kline '# prepare-m1-multiply')" \
    "m1-deadlock-off=$(deadlock_at m1 set 1s)" "m1-deadlock-1s=$(deadlock_at m1 read 1s)" "m1-fills=$(kline '# prepare-m1-fills')" \
    "m1-row-reach=$(kline 'row-reach-m1-x5k1d:/work/row-reach.sql')" "m1-row-reach-gone=$(kline 'dispatch-loadtest/role=row-reach-m1 --ignore-not-found')" "m1-words=$(kline '# prepare-m1-word-scores')" \
    "m1-migrate=$(awk '$1 == "create" && $2 == "migrate-dispatch-m1" { print $3; exit }' "$fake/job-events.log")" \
    "m1-up=$(kline 'scale deployment dispatch-m1 --replicas 1')" "m1-seed-finish=$(kline '-only meaning_vectors')" \
    "m1-rank=$(kline 'copy -rank -rank-side clone')" "m1-down=$(kline 'scale deployment dispatch-m1 --replicas 0')" "m1-count=$(kline '-out /work/copy/hnsw-m1.json')" "m1-delete=$m1_delete_at" \
    "ranking-read=$(kline 'cat /work/copy-m1/copy.json')" "rank-copy=$(kline 'copy -rank -rank-side copy')" "m10=$(kline '-out /work/copy/hnsw-m10.json')" "vacuum=$(kline 'VACUUM (FREEZE, ANALYZE)')"
  in_order "clone=$clone_at" "deadlock-on=$(deadlock_at main set 10s)" "deadlock-10s=$(deadlock_at main read 10s)" "multiply=$(kline '# copy-multiply')" \
    "deadlock-off=$(deadlock_at main set 1s)" "deadlock-1s=$(deadlock_at main read 1s)" "fills=$(kline '# copy-fills')" \
    "row-reach=$(kline 'row-reach-x5k1d:/work/row-reach.sql')" "row-reach-gone=$(kline 'dispatch-loadtest/role=row-reach --ignore-not-found')" "words=$(kline '# copy-word-scores')" \
    "dispatch-up=$(kline 'scale deployment dispatch --replicas 1')"
  grep -A12 '^prepare-m1-multiply ' "$starts" | grep -qE -- "^/work/loadgen copy -target cloudsql .* -image-migrated -after-copy-fill search_items -multiple 1 -private-projects none -out /work/copy-m1 -copy-id $id -public-projects /work/copy-m1/public-projects.json -title-check-accept comments\.body( sh)?$" &&
    [ "$(grep '^prepare-m1-multiply ' "$starts")" = "prepare-m1-multiply sh -c DSN_HOST=10.9.8.11" ] ||
    fail "$what: the clone's second run is not one at multiple 1 of the copy $id on the clone's address, into a directory of its own: $(grep -A12 '^prepare-m1-multiply ' "$starts")"
  grep -A12 '^prepare-m1-fills ' "$starts" | grep -qE -- "^/work/loadgen copy-fills .* -public-projects /work/copy-m1/public-projects.json -copy-id $id -out /work/copy-m1( sh)?$" || fail "$what: the clone's search fill is not of the copy $id: $(grep -A12 '^prepare-m1-fills ' "$starts")"
  grep -A12 '^prepare-m1-word-scores ' "$starts" | grep -qE -- "^/work/loadgen copy-fills .* -copy-id $id -out /work/copy-m1 -check-word-scores( sh)?$" || fail "$what: the words of the clone's keyword indexes are not checked, or not of the copy $id: $(grep -A12 '^prepare-m1-word-scores ' "$starts")"
  [ "$(grep -cE 'prepare: keyword-index-start.sql \(row-reach(-m1)?\), the order of the rows in the new indexes: search_items: 900 blocks\. .*: no; search_items_bm25 no sign; ERROR: canceling statement due to statement timeout$' "$tmp/out")" = 2 ] ||
    fail "$what: prepare does not report the order of the rows on the copy and on the clone: $(grep -F keyword-index-start "$tmp/out")"
  [ "$(sed -n '/- name: DSN_HOST/{n;s/.*value: "\(.*\)"/\1/p}' "$fake/row-reach-m1.yaml")" = 10.9.8.11 ] || fail "$what: the clone's row-reach.sql did not read the clone"
  grep -A12 '^copy-multiply ' "$starts" | grep -qE -- "^/work/loadgen copy .* -multiple 10 -max-multiple 490 -private-projects none -out /work/copy -copy-id $id -public-projects /work/public-projects.json -title-check-accept comments\.body( sh)?$" ||
    fail "$what: the main copy's second run is not one at multiple 10 of the copy $id: $(grep -A12 '^copy-multiply ' "$starts")"
  grep -A12 '^copy-fills ' "$starts" | grep -qE -- " -public-projects /work/public-projects.json -copy-id $id -out /work/copy( sh)?$" || fail "$what: the main copy's search fill is not of the copy $id, or has no list of the public projects"
  [ "$(grep -cE 'copy: the build of the index search_items_bm25 ended "loading tuples" at 2027-01-09T12:44:00Z, after 44m0s$' "$tmp/out")" = 1 ] ||
    fail "$what: prepare does not say once when the large index's build had loaded its tuples: $(grep -F 'loading tuples' "$tmp/out")"
  grep -A12 '^copy-word-scores ' "$starts" | grep -qE -- " -copy-id $id -out /work/copy -check-word-scores( sh)?$" || fail "$what: the words of the main copy's keyword indexes are not checked, or not of the copy $id"
  job=$(doc_of Job migrate-dispatch-m1 "$fake/jobs.yaml")
  [ "$(sed -n '/- name: DSN_HOST/{n;s/.*value: "\(.*\)"/\1/p}' <<<"$job") $(grep -cxF "                  name: $m1inst-login" <<<"$job") $(grep -cF "name: $inst-login" <<<"$job")" = "10.9.8.11 2 0" ] ||
    fail "$what: the clone's migrate Job does not go to the clone's address with the clone's login: $(grep -A4 'name: DSN_' <<<"$job")"
  jq -e '.image_migrations.dispatch | .host == "10.9.8.7" and .job.name == "migrate-dispatch"' "$(find "$LOADTEST_CLUSTER_ROOT" -name state.json -path '*/lt-*')" >/dev/null ||
    fail "$what: the clone's migrate step stands in the main copy's state.json"
  grep -qF -- "-server http://dispatch-m1.$ns.svc:8766 -out /work/copy-m1" "$fake/rank-clone-runs" && grep -qF 'DSN_HOST=10.9.8.11' "$fake/rank-clone-runs" ||
    fail "$what: the source was not ranked on the clone through its own server: $(cat "$fake/rank-clone-runs")"
  jq -e '.multiple == 12 and .largest == {rule: "the rule", candidates: 20, clone: [{key: "PUB-1", answer_bytes: 900}], copy: null} and (.ready_at | type == "string")' "$fake/runner/work/copy/copy.json" >/dev/null ||
    fail "$what: the main copy's copy.json does not hold the ranking read on the clone: $(cat "$fake/runner/work/copy/copy.json")"
  cmp -s "$public_projects" "$fake/runner/work/copy-m1/public-projects.json" || fail "$what: the clone's second run has no list of the public projects of its own"
  [ "$(grep -cx "delete $m1inst" <(scratch_verbs))" = 1 ] && [ ! -f "$fake/lock.json" ] || fail "$what did not delete the clone once and run down: $(scratch_verbs)"
}

# receipts_repair_checks WHAT ASKS: a finished copy without the receipts that its servers wait for got one more
# migrate step, and was frozen only once the image, asked ASKS times, missed nothing.
receipts_repair_checks() {
  local said="prepare: the finished copy misses pass version-counts-fill, assets, without which no server of its image is ready, so the migrate step runs once more"
  [ "$(grep -cF "$said" "$tmp/out") $(wc -l <"$fake/migrate-waits") $(grep -c '^create migrate-dispatch ' "$fake/job-events.log")" = "1 $2 3" ] ||
    fail "$1: a copy that had lost its receipts did not get exactly one more migrate step: $(grep -F 'the finished copy' "$tmp/out"); $(grep '^create' "$fake/job-events.log")"
  in_order "servers=$(kline 'scale deployment dispatch --replicas 1')" "asked=$(kline 'envoy-dispatch migrate wait')" \
    "again=$(awk '$1 == "create" && $2 == "migrate-dispatch" { at = $3 } END { print at }' "$fake/job-events.log")" "vacuum=$(kline 'VACUUM (FREEZE, ANALYZE)')"
  grep -qF 'prepare: the finished copy misses nothing that the servers of its image wait for' "$tmp/out" || fail "$1 was frozen without the image's word that nothing is missing"
}

part_prepare_scrub_first() {

local run steps prep_json
prepare_stop_setup "$tmp/root-scrub-first"
FAKE_RECEIPTS_LOST=once FAKE_COPY_PROJECTS=ACME,BETA run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" "${old_args[@]}" --scrub-first
((RC == 0)) || fail "prepare --scrub-first exited $RC: $(tail -n 20 "$tmp/out")"
run=$(basename "$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)")
scrubbed_order_checks "$run" "prepare --scrub-first"
receipts_repair_checks "prepare --scrub-first" 2
! grep -qF 'PREPARE WAITS FOR A REPAIR' "$tmp/out" || fail "prepare waited for a repair that one more migrate step had made: $(grep -F REPAIR "$tmp/out")"
[ "$(sort -u "$fake/migrate-waits")" = "host='10.9.8.7' port='5432' user='postgres' password='a\\'b\\\\c' dbname=dispatch sslmode=require | envoy-dispatch migrate wait --timeout 30s" ] ||
  fail "the question of what the copy misses does not reach its database: $(cat "$fake/migrate-waits")"
in_order "migrate=$(awk '$1 == "create" && $2 == "migrate-dispatch" { print $3; exit }' "$fake/job-events.log")" "count=$(kline '/work/loadgen copy-fills -before-multiply')" "scrub=$(kline '# prepare-scrub')" \
  "drop=$(kline 'drop index public."meaning_vectors_p1_hnsw"')"
grep -A12 '^prepare-scrub ' "$fake/runner-starts" | grep -qE -- "^/work/loadgen copy -scrub-only -target cloudsql .* -image-migrated -after-copy-fill search_items -private-projects none -out /work/copy -copy-id $run -public-projects /work/public-projects.json -title-check-accept comments\.body( sh)?$" ||
  fail "the scrub is not loadgen copy -scrub-only of the copy $run: $(grep -A12 '^prepare-scrub ' "$fake/runner-starts")"
prep_json=$fake/runner/work/copy/prepare.json
steps=$(jq -r '[.steps[].step] | join(" ")' "$prep_json" 2>/dev/null)
[ "$steps" = "create up restore mark migrate before-multiply-1 before-multiply-2 before-multiply-3 settings scrub drop-meaning-graphs clone-m1 multiply-1x search-items-1x graph-build-1x ranking-1x hnsw-m1 delete-m1 copy multiply search-items-rebuild probe fills-after-multiply graph-build-sized word-counts search-upkeep hnsw-m10 databases neighbour-seed derived-rows-wait vacuum checkpoint workers-back" ] ||
  fail "prepare.json's steps are not the new order's: '$steps'"
jq -e '.search_index_build == {outcome: "none", line: null, failures: []} and .search_items_before_multiply.rows.issue == 11 and .migrations_after_scrub == null' "$prep_json" >/dev/null ||
  fail "prepare.json does not record the counts before the scrub and that no fill server built an index: $(jq -c '{search_index_build, search_items_before_multiply}' "$prep_json")"
pass "prepare --scrub-first scrubs production's dump before the clone is made, runs the second run and the search fill on the clone at multiple 1 and on the main copy under one copy id, ranks the source on the clone, takes that ranking into the main copy's record, and starts no server on the main copy before its multiply has ended"
}

part_prepare_scrubbed_dump() {

local kept=() steps prep_json
prepare_stop_setup "$tmp/root-scrubbed-dump"
without --dump-bucket --dump-prefix -- "${prep_args[@]}"
FAKE_RECEIPTS_LOST=kept FAKE_FAST_SLEEP="$FAKE_FAST_SLEEP 600" FAKE_SCRUBBED_DUMP=1 FAKE_MIGRATE_APPLIES=1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${kept[@]}" "${claim_args[@]}" "${old_args[@]}"
((RC == 0)) || fail "prepare of a scrubbed copy's dump exited $RC: $(tail -n 20 "$tmp/out")"
scrubbed_order_checks copy-20261219T030000Z "prepare of a scrubbed copy's dump"
receipts_repair_checks "prepare of a scrubbed copy's dump" 3
[ "$(grep -cF 'PREPARE WAITS FOR A REPAIR: the finished copy, it misses pass version-counts-fill, assets after one more migrate step' "$tmp/out") $(grep -c 'PREPARE GOES ON AFTER A REPAIR: the finished copy, ' "$tmp/out")" = "1 1" ] ||
  fail "prepare did not keep the copy and ask again after a migrate step that repaired nothing: $(grep -F REPAIR "$tmp/out")"
! grep -qE -- '-scrub-only|-before-multiply ' "$fake/kubectl.log" || fail "prepare scrubbed a scrubbed copy again, or counted it before a scrub: $(grep -nE -- '-scrub-only|-before-multiply ' "$fake/kubectl.log" | cut -c1-200)"
prep_json=$fake/runner/work/copy/prepare.json
steps=$(jq -r '[.steps[].step] | join(" ")' "$prep_json" 2>/dev/null)
[[ $steps == "create up restore mark migrate before-multiply-1 before-multiply-2 before-multiply-3 settings drop-meaning-graphs clone-m1 multiply-1x "* ]] || fail "prepare.json's steps are not those of a scrubbed copy's dump: '$steps'"
jq -e --arg s "$old_snapshot" '.search_items_before_multiply == null and .snapshot == $s' "$prep_json" >/dev/null ||
  fail "prepare.json does not hold the first dump's time, or holds a count that nobody made: $(jq -c '{search_items_before_multiply, snapshot}' "$prep_json")"
grep -qF 'prepare: the migrate step applied to the copy after its scrub: 20261230090000 made_up; loadgen copy refuses it' "$tmp/out" ||
  fail "prepare does not say which migration it applied after the scrub: $(grep -F 'migrate step' "$tmp/out")"
jq -e '.search_items_filled == {
    copy: {rows: {issue: 12, document: 24, comment: 36, ask: 48, message: 60}, projects: {outside_public_projects: 0, of_replaced_projects: 30, without_project: 20}},
    clone: {rows: {issue: 1, document: 2, comment: 3, ask: 4, message: 5}, projects: {outside_public_projects: 0, of_replaced_projects: 3, without_project: 2}}}' "$prep_json" >/dev/null &&
  grep -qF '"projects":{"outside_public_projects":0,"of_replaced_projects":30,"without_project":20}' "$tmp/out" && grep -qF 'search_items on the 1x clone is filled: {"rows":{"issue":1,' "$tmp/out" ||
  fail "prepare does not give the filled rows of the copy and of its clone: $(jq -c .search_items_filled "$prep_json")"
jq -e '.migrations_after_scrub == [{version: 20261230090000, name: "made_up"}]' "$prep_json" >/dev/null ||
  fail "prepare.json does not name the migration applied after the scrub: $(jq -c .migrations_after_scrub "$prep_json")"
pass "prepare --dump-claim goes on with a scrubbed copy under the copy id that its database holds: no scrub and no count, the second run on the clone and on the main copy, the first dump's time in prepare.json, and in it and in the log the migration that the migrate step applied after the scrub"
}

part_prepare_scrubbed_dump_stops() {

local kept=()
scrubbed_dump_refusals
prepare_stop_setup "$tmp/root-scrubbed-stops"
without --dump-bucket --dump-prefix -- "${prep_args[@]}"
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${kept[@]}" "${claim_args[@]}"
{ ((RC == 1)) && grep -qF 'prepare: --dump-claim holds no dump of a scrubbed copy' "$tmp/out"; } || fail "prepare went on with a claim's dump that no scrubbed copy made (exit $RC): $(tail -n 3 "$tmp/out")"
[ -z "$(kline '-f /work/mark.sql')" ] || fail "prepare marked a dump that it had to refuse"
prepare_stop_setup "$tmp/root-scrubbed-stops-bucket"
FAKE_SCRUBBED_DUMP=1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
{ ((RC == 1)) && grep -qF 'prepare: the restored dump is one of a scrubbed copy, which only --dump-claim takes' "$tmp/out"; } || fail "prepare in today's order went on with a scrubbed copy's dump (exit $RC): $(tail -n 3 "$tmp/out")"
[ -z "$(kline '-f /work/mark.sql')" ] || fail "prepare marked a scrubbed copy's dump in today's order"
prepare_stop_setup "$tmp/root-scrubbed-stops-second-run"
mkdir -p "$fake/graph-jobs" && echo 1 >"$fake/graph-jobs/prepare-m1-multiply.rc"
FAKE_SCRUBBED_DUMP=1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${kept[@]}" "${claim_args[@]}"
{ ((RC == 1)) && grep -qF 'prepare: the migrate step applied nothing to the scrubbed copy' "$tmp/out" &&
  grep -qF "second run at multiple 1 (loadgen copy) ended with 1" "$tmp/out"; } ||
  fail "prepare whose second run loadgen refused exited $RC, or does not name it and that the migrate step applied nothing: $(tail -n 5 "$tmp/out")"
[ -z "$(kline 'scale deployment dispatch-m1 --replicas 1')$(kline 'copy -rank -rank-side copy')" ] || fail "prepare started a server on a scrubbed copy whose second run was refused"
pass "prepare refuses a claim's dump without the manifest's SHA-256 or with --scrub-first, a dump in two places, half an exception for an old dump and a seed beside any of them before anything is made, and stops before the mark where the claim's dump is of no scrubbed copy and where a scrubbed copy's dump came in today's order, and before any server where loadgen refuses the second run"
}

part_prepare_scrub_first_stops() {

local said
prepare_stop_setup "$tmp/root-scrub-first-stops"
mkdir -p "$fake/graph-jobs" && echo 1 >"$fake/graph-jobs/prepare-m1-multiply.rc"
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" --scrub-first
{ ((RC == 1)) && grep -qF "the 1x clone $m1inst's second run at multiple 1 (loadgen copy) ended with 1" "$tmp/out"; } || fail "prepare whose clone's second run failed exited $RC, or does not name it: $(tail -n 5 "$tmp/out")"
[ "$(grep -cx "delete $m1inst" <(scratch_verbs))" = 1 ] && [ ! -f "$fake/lock.json" ] || fail "the failed second run on the clone did not delete the clone once and run down: $(scratch_verbs)"
[ -z "$(kline 'scale deployment dispatch-m1 --replicas 1')$(kline 'copy -rank -rank-side copy')" ] || fail "prepare went on after the clone's second run had failed"
prepare_stop_setup "$tmp/root-scrub-first-in-place"
mkdir -p "$fake/graph-jobs" && echo 75 >"$fake/graph-jobs/prepare-m1-fills.rc-once" && echo 1 >"$fake/graph-jobs/prepare-m1-word-scores.rc"
echo 'loadgen copy-fills: rows updated in place: search_items holds 7 of them and 3 places that lead on to another row, among 99 rows. A keyword index built' >"$fake/graph-jobs/prepare-m1-fills.log"
FAKE_FAST_SLEEP="$FAKE_FAST_SLEEP 600" run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" --scrub-first
said='rows updated in place, on the 1x clone, search_items holds 7 of them and 3 places that lead on to another row, among 99 rows'
[ "$(grep -cF "PREPARE WAITS FOR A REPAIR: $said | asked again at 20" "$tmp/out") $(grep -c "PREPARE GOES ON AFTER A REPAIR: $said\$" "$tmp/out") $(grep -c '^prepare-m1-fills ' "$fake/runner-starts")" = "1 1 2" ] ||
  fail "prepare whose clone held rows updated in place at the first count did not wait, count again and go on: $(grep -F REPAIR "$tmp/out")"
((RC == 1)) && grep -qF "check of the keyword indexes' words (loadgen copy-fills -check-word-scores) ended with 1" "$tmp/out" ||
  fail "prepare whose clone's keyword indexes lack words exited $RC, or does not name the check: $(tail -n 5 "$tmp/out")"
prepare_stop_setup "$tmp/root-scrub-first-refused"
FAKE_COPY_PROJECTS=ACME,ZULU run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" --scrub-first
{ ((RC == 1)) && grep -qF 'copy: the scrub (loadgen copy -scrub-only) ended with 1' "$tmp/out"; } || fail "prepare whose scrub was refused exited $RC, or does not name it: $(tail -n 5 "$tmp/out")"
! grep -q ' clone ' "$fake/scratch-sql-calls" || fail "prepare cloned a copy whose scrub was refused"
pass "a failed second run on the clone stops prepare --scrub-first, deletes the clone once and starts no server on it; a fill that found rows updated in place has prepare wait, fill again and go on, and a word that a keyword index lacks stops it; a refused scrub stops it before the clone is made"
}
