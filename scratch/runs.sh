#!/bin/bash
# runs.sh <commit> <group>: one group of the reached tests on the remote runner
set -uo pipefail
cd "$LEGION_WORKSPACE"
c=$1 g=$2
E=//packages/envoy D=//packages/envoy/internal/dispatch T=//packages/envoy/internal/dispatch/api/tests
parts() { for p in $(ls "packages/envoy/internal/dispatch/api/tests/$1/test_membership"); do echo "$T/$1:${p}_test"; done; }
args=()
case $g in
check1) l="$T/dependencies:dependency_unrelated_trees_test"; args=(--test-arg '-test.run=^(TestNoWriteWaitsForTheOldDependencyLock|TestACreateUnderAParentCommitsWhileAReparentInAnotherTreeIsHeldInItsRecompute|TestAMarkedRecomputeRefusesAStatusOrEventWriterBeforeCopyingItsFields|TestAMarkedRecomputeStoresNoRowOfATreeItDoesNotHold)$') ;;
check2) l="$E/cmd/dispatch:dispatch_twobuild_previous_test"; args=(--test-arg '-test.run=^(TestTwoBuildsThatWriteAtOnceKeepTheStoredRowsEqualToTheWalk|TestTwoBuildsCommitOneOfTwoWritesThatCloseARing|TestTwoBuildsCommitOneOfAPlanWriteAndALinkThatCloseARing)$') ;;
deps) l="$T/dependencies:dependencies_test $(parts dependencies)" ;;
twobuild) l="$E/cmd/dispatch:dispatch_twobuild_previous_test $E/cmd/dispatch:dispatch_twobuild_same_test $E/cmd/dispatch:dispatch_previous_schema_test" ;;
api) l=$(for d in artifacts asks closes conversations going issues issuestate legion projects requests rest roundtrips search workflow; do echo "$T/$d:${d}_test"; done; parts closes; parts rest; parts going; echo "$T/routes:route_tour_test") ;;
api1) l="$T/asks:asks_test $T/artifacts:artifacts_test $T/conversations:conversations_test $T/legion:legion_test $T/workflow:workflow_test" ;;
api2) l="$T/closes:closes_test $(parts closes) $T/going:going_test $(parts going) $T/issues:issues_test $T/issuestate:issuestate_test" ;;
api3) l="$T/projects:projects_test $T/requests:requests_test $T/rest:rest_test $(parts rest) $T/roundtrips:roundtrips_test $T/routes:route_tour_test $(parts dependencies) $T/dependencies:dependencies_test" ;;
store) l="$D/store:store_test $D/store:store_reads_rest_on_test $D/store:store_table_classes_test $D/store:store_delivery_columns_test $D/store:store_one_source_test $D/store:store_migration_files_test $D/store:store_generated_sql_test $D/store/advisorystore:advisorystore_test $D/store/storetest:storetest_test $D/treelocks:treelocks_test $D/graphcensus:graphcensus_test $D/api/issues/issuekit:issuekit_test $D/api/going:going_test $D/api/core:core_test $D/api/issues:issues_test $D/api/apitest:apitest_test" ;;
rest) l="$D/cireconcile:cireconcile_test $D/dashboard:dashboard_test $D/delivery:delivery_test $D/docs:docs_test $D/embedqueue:embedqueue_test $D/embedqueue:embedqueue_alone_test $D/legion:legion_test $D/processes:processes_test $D/processes/integration:integration_test $D/startup:startup_test $D/texttreefill:texttreefill_test $D/textversions:textversions_test $D/upkeep:upkeep_test" ;;
cmd) l="//packages/envoy/cmd/dispatch:dispatch_full_margin_memory_parentheses_tables_test //packages/envoy/cmd/dispatch:dispatch_head_publisher_previous_order_test //packages/envoy/cmd/dispatch:dispatch_issue_list_test //packages/envoy/cmd/dispatch:dispatch_multiprocess_test //packages/envoy/cmd/dispatch:dispatch_previous_publisher_recipients_off_test //packages/envoy/cmd/dispatch:dispatch_ruleset_wake_previous_test //packages/envoy/cmd/dispatch:dispatch_settings_readers_test //packages/envoy/cmd/dispatch:dispatch_store_census_test //packages/envoy/cmd/dispatch:dispatch_test_shard_1 //packages/envoy/cmd/dispatch:dispatch_test_shard_20 //packages/envoy/cmd/dispatch:dispatch_test_shard_24 //packages/envoy/cmd/dispatch:dispatch_upkeep_cold_start_kept_triggers_test //packages/envoy/cmd/dispatch:dispatch_upkeep_removal_comment_window_test //packages/envoy/cmd/dispatch:dispatch_upkeep_removal_document_window_test //packages/envoy/cmd/dispatch:dispatch_upkeep_removal_earlier_model_test //packages/envoy/cmd/dispatch:dispatch_upkeep_removal_issue_test //packages/envoy/cmd/dispatch:results_rules_ambiguous_event_test" ;;
esac
b=(); for x in $l; do b+=(--bazel "$x"); done
"$LEGION_REMOTE_TEST" --ref "$c" --owner infra --project infra "${b[@]}" ${args[@]+"${args[@]}"} > "$TMPDIR/new/run-$g.txt" 2>&1
e=$?
log=$(grep -oE 'full log: \S+' "$TMPDIR/new/run-$g.txt" | cut -d' ' -f3 | tail -1)
echo "$g exit $e log ${log:-none}"
f=${log:-$TMPDIR/new/run-$g.txt}
grep -aE '^(FAIL|TIMEOUT|FAILED TO BUILD): ?//|FAILED TO BUILD|NO STATUS' "$f" | sed 's/(see.*//' | sort -u | head -30
grep -aoE -- '--- FAIL.*' "$f" | sort -u | cut -c1-200 | head -40
date -u +%T
