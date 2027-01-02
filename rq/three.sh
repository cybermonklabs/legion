cd /legion/scratch/tmp/rq; export REF=$(cat mergehead)
[ "$(git -C /legion/repos/github.com/cybermonklabs/legion ls-remote origin refs/heads/legion/INFRA-10507.ref-queues-scratch-2 | cut -f1)" = "$REF" ] || { echo "origin does not hold $REF"; exit 6; }
case $1 in
W19) P=//packages/envoy/cmd/dispatch:dispatch_twobuild; bash rt.sh W19 --tail 300 --bazel ${P}_previous_test --bazel ${P}_same_test --bazel ${P}_previous_documents_test --bazel ${P}_same_documents_test;;
W20) D=//packages/envoy/internal/dispatch; bash rt.sh W20 --tail 300 --bazel $D/store:store_test --bazel $D/store:store_migration_files_test --bazel $D/store:store_generated_sql_test --bazel $D/store:store_table_classes_test --bazel $D/store:store_reads_rest_on_test --bazel $D/refs:refs_test --bazel $D/asks:asks_test --bazel $D/asks:asks_answer_test --bazel $D/api/tests/search:search_test --bazel //packages/envoy/cmd/dispatch-seed:dispatch-seed_test;;
W21) bash rt.sh W21 --tail 300 --two-builds-previous legion-envoy-v91.0.0 --bazel //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test --test-arg '-test.run=^(TestTextsThat|TestADecisionBlockThePreviousBuildAddsIsADecisionNode$)' --test-arg -test.v;;
esac
