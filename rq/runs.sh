# runs.sh <name>: the runs at the pushed head
cd /legion/scratch/tmp/rq; export REF=$(cat head)
[ "$(git -C /legion/repos/github.com/cybermonklabs/legion ls-remote origin refs/heads/${BR:-legion/INFRA-10507.ref-queues} | cut -f1)" = "$REF" ] || { echo "origin does not hold $REF"; exit 6; }
D=//packages/envoy/internal/dispatch; P=//packages/envoy/cmd/dispatch:dispatch_twobuild; S="--cpus 16 --cpu-request 12 --mem 48Gi --work-disk 96Gi"
case $1 in
V1) bash rt.sh V1 --tail 300 $S --bazel ${P}_previous_test --bazel ${P}_same_test --bazel ${P}_previous_documents_test --bazel ${P}_same_documents_test;;
V2) bash rt.sh V2 --tail 300 $S --bazel $D/store:store_test --bazel $D/store:store_migration_files_test --bazel $D/store:store_generated_sql_test --bazel $D/store:store_table_classes_test --bazel $D/store:store_reads_rest_on_test --bazel $D/refs:refs_test --bazel $D/asks:asks_test --bazel $D/asks:asks_answer_test --bazel //packages/envoy/cmd/dispatch-seed:dispatch-seed_test;;
V3) bash rt.sh V3 --tail 300 --two-builds-previous legion-envoy-v91.0.0;;
V5) bash rt.sh V5 --tail 300 --two-builds-previous legion-envoy-v102.0.0 --bazel ${P}_previous_test --test-arg "-test.run=^(TestTextsThat|TestADecisionBlockThePreviousBuildAddsIsADecisionNode$)" --test-arg -test.v;;
V6) bash rt.sh V6 --tail 300 --bazel ${P}_previous_test --test-arg "-test.run=^(TestTextsThat|TestADecisionBlockThePreviousBuildAddsIsADecisionNode$)" --test-arg -test.v;;
V4) bash rt.sh V4 --tail 300 $S --bazel $D/api/tests/search:search_test;;
esac
# T19a, T19b, T19c <one after the other>: the tests that the merge of #11493 reaches
S19="--cpus 16 --cpu-request 12 --mem 48Gi --work-disk 96Gi"
case $1 in
T19a) bash rt.sh T19a --tail 300 $S19 --bazel $D/store:store_test --bazel $D/store:store_migration_files_test --bazel $D/store:store_generated_sql_test --bazel $D/store:store_table_classes_test --bazel $D/store:store_reads_rest_on_test --bazel $D/store:store_one_source_test --bazel $D/refs:refs_test --bazel $D/asks:asks_test --bazel $D/asks:asks_answer_test --bazel //packages/envoy/cmd/dispatch-seed:dispatch-seed_test --bazel $D/docs:docs_test --bazel $D/api/tests/documents:documents_test --bazel $D/api/tests/rest:rest_test --bazel $D/api/tests/search:search_test --bazel $D/upkeep:upkeep_test --bazel $D/api/tests/artifacts:artifacts_test --bazel $D/api/tests/asks:asks_test --bazel $D/api/tests/conversations:conversations_test --bazel $D/api/tests/graph:graph_test --bazel $D/api/tests/requests:requests_test --bazel //packages/envoy/cmd/dispatch:dispatch_test --bazel //packages/envoy/cmd/dispatch:dispatch_multiprocess_test --bazel //packages/envoy/loadtest:loadtest_test --bazel //packages/envoy/loadtest:loadtest_dispatch_db_test --bazel //packages/envoy/loadtest:loadtest_seed_db_test --bazel //packages/envoy/loadtest:cluster_test --bazel //packages/envoy/loadtest:ask_comparison_run_test;;
esac
