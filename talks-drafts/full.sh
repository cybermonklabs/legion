# full.sh <commit>: every changed package at the commit, in three runs with room
M=$1; cd /legion/scratch/tmp/talks; D=//packages/envoy/internal/dispatch
for i in $(seq 60); do [ "$(git -C /legion/scratch/tmp/join ls-remote origin refs/heads/INFRA-10516/member-talks | cut -f1)" = $M ] && break; sleep 10; done
one() { n=$1; shift; A=(); for l in "$@"; do A+=(--bazel $l); done; for i in 1 2 3; do bash remote.sh $n $M "${A[@]}" --cpus 30 --cpu-request 16 --mem 96Gi --deadline 5400 --tail 600 > $n.out 2>&1; grep -q "exit 70" $n.out || break; done; }
one full-store $D/store:store_test $D/store:store_reads_rest_on_test $D/store:store_table_classes_test $D/store:store_delivery_columns_test $D/store:store_one_source_test $D/store:store_migration_files_test $D/store:store_generated_sql_test $D/marks:marks_test //packages/envoy/checks/marks:marks_test //packages/envoy/cmd/dispatch:openapi_check //:changelog_fragments_test //:gazelle_test &
sleep 2
one full-sight $D/api/tests/sight:sight_test &
sleep 2
one full-api $D/inbox/integration:integration_test $D/api/tests/access:access_test $D/api/tests/asks:asks_test $D/api/tests/conversations:conversations_test $D/api/tests/inbox:inbox_test $D/api/tests/issues:issues_test $D/api/tests/legion:legion_test $D/api/tests/requests:requests_test $D/api/tests/rest:rest_test $D/api/tests/routes:routes_test &
wait; tail -n 45 full-store.out full-sight.out full-api.out | cut -c1-220
