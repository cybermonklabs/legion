#!/bin/bash
# group.sh <A|B|C|V|T> <name>: one final group at the head in $D/head
D=/legion/scratch/tmp/rq; export REF=$(cat $D/head)
P=//packages/envoy/internal/dispatch; C=//packages/envoy/cmd/dispatch
bz() { for l in "$@"; do printf -- '--bazel\n%s\n' "$l"; done; }
case $1 in
A) mapfile -t a < <(bz $P/docs:docs_test $P/docs:docs_untagged_test $P/refs:refs_test //packages/envoy:squawk_migrations //packages/envoy:edited_migrations //:gazelle_test //:changelog_fragments_test //packages/envoy/checks/dead-code:deadcode_test //packages/envoy/checks/dead-code:unused_test);;
B) mapfile -t a < <(bz $(for d in asks documents conversations graph rest routes search; do echo $P/api/tests/$d:${d}_test; done) $P/upkeep:upkeep_test $P/asks:asks_test);;
C) mapfile -t a < <(bz $P/store:store_test $P/store:store_generated_sql_test $P/store:store_table_classes_test $P/store:store_reads_rest_on_test $P/store:store_down_files_1_test $C:dispatch_test $C:dispatch_memory_test $C:dispatch_multiprocess_test $C-seed:dispatch-seed_test $P/api/tests/roundtrips:roundtrips_test $P/asks:asks_answer_test //packages/envoy/loadtest:loadtest_test //packages/envoy/loadtest:loadtest_dispatch_db_test //packages/envoy/scripts:card_questions_launcher_test);;
V) a=(--sh "$(cat $D/vet.sh)");;
T) a=(--bazel $C:dispatch_twobuild_previous_test --test-arg '-test.run=^(TestTextsThat|TestADecisionBlockThePreviousBuildAddsIsADecisionNode$)' --test-arg -test.v);;
S) a=(--bazel $C:dispatch_previous_schema_test --test-arg -test.v);;
W) a=(--bazel $C:dispatch_twobuild_previous_test --test-arg -test.v);;
esac
echo "ref $REF"; exec $D/rt.sh $2 --tail 300 "${a[@]}"
