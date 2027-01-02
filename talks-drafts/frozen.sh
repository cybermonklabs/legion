# frozen.sh <commit> [branch]: the whole list at the commit, which heads INFRA-10516/<branch> (scratch-talks-trial: the group's tree with the landing head), in seven runs; what runs out of time beside others has a run of its own
M=$1; W=${2:-scratch-talks-trial}; cd /legion/scratch/tmp/talks; D=//packages/envoy/internal/dispatch
for i in $(seq 60); do [ "$(git -C /legion/scratch/tmp/join ls-remote origin "refs/heads/INFRA-10516/$W" | cut -f1)" = $M ] && break; sleep 10; done
one() { n=$1; c=$2; shift 2; A=(); for l in "$@"; do A+=(--bazel $l); done; for i in 1 2 3; do bash remote.sh $n $M "${A[@]}" --cpus $c --cpu-request $((c/2+1)) --mem 96Gi --deadline 5400 --tail 600 > $n.out 2>&1; grep -q "exit 70" $n.out || break; done; }
one fr-schema 30 //packages/envoy/cmd/dispatch:dispatch_previous_schema_test //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_documents_test //packages/envoy/cmd/dispatch:dispatch_role_failure_rollback_test //packages/envoy/cmd/dispatch:dispatch_store_census_test &
sleep 2
one fr-two 30 //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test //packages/envoy/cmd/dispatch:dispatch_twobuild_same_test &
sleep 2
one fr-store 30 $D/store:store_test $D/store:store_reads_rest_on_test $D/store:store_table_classes_test $D/store:store_delivery_columns_test $D/store:store_one_source_test $D/store:store_migration_files_test $D/marks:marks_test //packages/envoy/checks/marks:marks_test //packages/envoy/cmd/dispatch:openapi_check //:changelog_fragments_test //:gazelle_test &
sleep 2
one fr-sql 30 $D/store:store_generated_sql_test &
sleep 2
Q=(); for p in 1 2 3 4 5 6 7 8 9 10 11 12; do Q+=($D/api/tests/sight:sight_walk_${p}_test); done
one fr-walk 30 "${Q[@]}" &
sleep 2
Q=(); for p in 1 2 3 4 5 6 7 8 9 10 11 12; do Q+=($D/api/tests/sight:limited_walk_${p}_test); done
one fr-sight 30 "${Q[@]}" $D/api/tests/sight:{access_cases_test,hidden_direct_messages_test,hidden_targets_test,live_visibility_test,no_database_test,private_projects_lists_test,reads_rest_on_test,session_answers_attempts_test,session_answers_writers_test,sight_test_shard_1,sight_test_shard_2} &
sleep 2
one fr-api 30 $D/inbox/integration:integration_test $D/api/tests/access:access_test $D/api/tests/asks:asks_test $D/api/tests/conversations:conversations_test $D/api/tests/inbox:inbox_test $D/api/tests/issues:issues_test $D/api/tests/legion:legion_test $D/api/tests/requests:requests_test $D/api/tests/rest:rest_test $D/api/tests/routes:routes_test &
wait
for n in fr-schema fr-two fr-store fr-sql fr-walk fr-sight fr-api; do echo "## $n"; head -1 $n.out; grep -aE 'FAILED|TIMEOUT|^[0-9]*:?Executed' $n.out | cut -c1-200; grep -aoE -- '--- FAIL: Test[^ ]+' remote-$n.log | sort -u | head -20; done
