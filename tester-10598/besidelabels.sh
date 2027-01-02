S=//packages/envoy/internal/dispatch/store
for i in $(seq 1 30); do echo $S:store_test_shard_$i; done > $TMPDIR/tester10598/labels.a
{ for t in store_reads_rest_on_test store_table_classes_test store_delivery_columns_test store_one_source_test store_bm25_ranker_test store_autovacuum_test store_builtin_ranker_test store_migration_files_test store_generated_sql_test; do echo $S:$t; done
for i in $(seq 1 10); do echo $S:store_down_files_${i}_test; done
echo $S/cmd/baseline:baseline_prove_test; echo //packages/envoy:edited_migrations; echo //packages/envoy:squawk_migrations
for t in dispatch_previous_schema_test dispatch_twobuild_previous_documents_test dispatch_twobuild_previous_test dispatch_twobuild_same_documents_test dispatch_twobuild_same_test; do echo //packages/envoy/cmd/dispatch:$t; done
echo //packages/envoy/internal/dispatch/readiness:readiness_test; echo //packages/envoy/internal/dispatch/embedqueue:embedqueue_test
echo //packages/envoy/internal/dispatch/api/tests/issues:source_guards_test; echo //packages/envoy/internal/dispatch/pgchannels:pgchannels_test; } > $TMPDIR/tester10598/labels.b
