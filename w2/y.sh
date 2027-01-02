# y.sh <name>: the tests of the second-wave branch at its pushed head
cd /legion/scratch/tmp/rq; export REF=$(cat /legion/scratch/tmp/w2/head)
[ "$(git -C /legion/repos/github.com/cybermonklabs/legion ls-remote origin refs/heads/scratch/INFRA-10507-w2-refs | cut -f1)" = "$REF" ] || { echo "origin does not hold $REF"; exit 6; }
D=//packages/envoy/internal/dispatch; P=//packages/envoy/cmd/dispatch:dispatch_twobuild; S="--request-limits --cpus 32 --mem 64Gi --work-disk 96Gi"
case $1 in
Y2) bash rt.sh Y2 --tail 300 $S --bazel $D/store:store_test --bazel $D/store:store_migration_files_test --bazel $D/store:store_generated_sql_test --bazel $D/store:store_table_classes_test --bazel $D/store:store_reads_rest_on_test --bazel $D/refs:refs_test --bazel $D/asks:asks_test --bazel $D/asks:asks_answer_test --bazel //packages/envoy/cmd/dispatch-seed:dispatch-seed_test --bazel $D/sidebyside/generate:generate_test --bazel //packages/envoy/scripts:card_questions_launcher_test --bazel //tools/uncomment:uncomment_test;;
Y3) bash rt.sh Y3 --tail 300 $S --bazel ${P}_same_test --bazel $D/docs:docs_test --test-arg '-test.run=^(TestTextsThat|TestTheFormsDrain)' --test-arg -test.v;;
esac
