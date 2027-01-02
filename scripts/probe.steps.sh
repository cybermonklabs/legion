# probe.steps.sh: which closed table does a moved route touch as a request?
# Runs on the build cluster as a steps file, at a commit whose routes have moved: bash $S/h/w-sh.sh <tree> <run> <copy of this file>.
# Copy it, and set the four values below. Nothing of it goes into a commit.
#   PACKAGES  the test packages, below packages/envoy/internal/dispatch/api/tests
#   TESTS     the tests to run, for -run. Empty: each test in a file of PACKAGES that names BesideRequests
#   CLOSED    the tables that refuse a request
#   HIDDEN    the tables whose rows are all hidden from a request, as a row policy could
# It changes testserver.BesideRequests alone: each server with a request pool closes the tables to both roles of requests when it starts.
# A test that builds its request pool without BesideRequests isn't changed, so it shows nothing here.
# Read the result so: "TABLE none" has to be EXIT=0, or the tests are red without the probe too. Each other TABLE line with EXIT=1 names a
# table that a route touches, the routes that answered 500, and the tests that fail. "hidden" with EXIT=1 is a read that decides something
# by a row that its caller doesn't see, or a list that got shorter: read the test's message.
PACKAGES="projects"
TESTS=""
CLOSED="applied_deliveries ask_block_refs backlink_count_epochs backlink_counts backlink_marks backlink_pending block_refs branch_commits check_run_post_attempts check_run_verdicts check_state_pull_scope_owed check_states_owed ci_check_map_heads ci_check_maps ci_check_runs ci_check_suites ci_commit_statuses ci_event_held ci_event_parked ci_lane_covers ci_lane_head_holds ci_receipt_debts ci_receipt_uncovered ci_repair_looks ci_repair_needs ci_repair_outbox ci_workflow_jobs ci_workflow_runs comment_block_refs commit_holds commit_pull_reads delivery_owed_envelopes delivery_rank_order_wakes delivery_session_groups deploys event_recipients issue_close_requests issue_continuation_keys issue_continuations issue_list_times merge_bot_build_journal merge_bot_first_readiness merge_bot_groups merge_bot_judgements merge_bot_marks merge_bot_merges merge_bot_outcome_claims merge_bot_outcomes merge_bot_pull_request_claims merge_bot_queue_reads merge_bot_run_causes merge_bot_runner_events merge_bot_runner_events_parked merge_bot_staging_cancels merge_bot_staging_claims merge_bot_staging_left merge_bot_staging_pushes merge_bot_stagings merge_bot_target_report_chunks merge_bot_tells merge_bot_tree_checks merge_bot_tree_claims merge_group_cancel_calls merge_group_cancel_events merge_group_cancel_runs merge_window_base_moves_owed merge_window_code_owners merge_window_current_file_lists merge_window_decision_inputs merge_window_decisions merge_window_event_gaps merge_window_event_positions merge_window_events merge_window_file_failures merge_window_label_writes merge_window_merge_groups merge_window_mergeable_attempts merge_window_passes merge_window_post_attempts merge_window_queues merge_window_readiness_check_runs merge_window_readiness_policy_fences merge_window_reconcile_attempts merge_window_repairs merge_window_repositories merge_window_verdicts person_node_hours person_nodes project_repository_ids pull_request_closes pull_request_event_window_checks pull_request_former_heads pull_request_link_reads pull_request_reviews pull_request_serving_window_checks pull_request_texts pull_request_window_check_first_reads pull_request_window_checks pull_request_window_facts pull_request_window_files refs refs_one_source_seed_cursor repo_projects repository_default_branch_read_retries repository_default_branches workflow_launch_task_texts workflow_merge_inclusions workflow_people_waits workflow_plan_cancellation_answers workflow_review_checks_owed workflow_run_report_acceptances workflow_run_report_refusals workflow_task_attempt_inputs workflow_task_attempt_keys workflow_task_attempt_keys_fill workflow_task_attempts workflow_task_carried_heads workflow_task_ci_failures workflow_task_defects workflow_task_failure_rounds workflow_task_github_readiness_owed workflow_task_import_continuations workflow_task_imports workflow_task_pending_ci_failures workflow_task_pull_requests workflow_task_readiness_base_tips workflow_task_readiness_repositories workflow_task_return_refusals workflow_task_slots workflow_task_take_requests workflow_task_waits"
HIDDEN="graph_edges graph_nodes graph_tuples issue_resolved merge_window_stack_lending message_block_refs priority_members priority_nodes priority_tuples pull_request_heads pull_request_items workflow_nodes workflow_tuples"

git config user.email test@example.com; git config user.name test
cd packages/envoy
cat > internal/dispatch/api/apitest/testserver/probe_tables.go <<'GO'
//go:build testhooks

package testserver

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func probeTables(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	open := func(table string) (is bool) {
		if err := database.Pool.QueryRow(ctx, `select bool_or(has_table_privilege(r, 'public.'||$1, p)) from unnest($2::text[]) r, unnest('{select,insert,update,delete}'::text[]) p`,
			table, []string{store.RequestRole, store.OpenRole}).Scan(&is); err != nil {
			t.Errorf("PROBE read the rights on %s: %v", table, err)
		}
		return is
	}
	kindOf := func(table string) (kind string) {
		if err := database.Pool.QueryRow(ctx, `select coalesce((select relkind::text from pg_class where oid = to_regclass('public.'||$1)), '')`, table).Scan(&kind); err != nil {
			t.Errorf("PROBE read the kind of %s: %v", table, err)
		}
		return kind
	}
	for _, table := range strings.Fields(os.Getenv("PROBE_HIDDEN")) {
		if kindOf(table) == "r" {
			storetest.HideFromRequests(t, database, table, "true")
		}
	}
	for _, table := range strings.Fields(os.Getenv("PROBE_CLOSED")) {
		if kindOf(table) == "" {
			continue
		}
		if _, err := database.Pool.Exec(ctx, `revoke all on public.`+table+` from `+store.RequestRole+`, `+store.OpenRole); err != nil {
			t.Fatalf("PROBE close %s: %v", table, err)
		}
		if open(table) {
			t.Errorf("PROBE %s is still open", table)
		}
		t.Cleanup(func() {
			if open(table) {
				t.Errorf("PROBE %s was opened again during the test", table)
			}
		})
	}
}
GO
python3 - <<'PY'
p='internal/dispatch/api/apitest/testserver/request_routes.go'; s=open(p).read(); a='\t\tdeps.Requests = open(t, deps.Store)\n'; assert s.count(a)==1
open(p,'w').write(s.replace(a,a+'\t\tprobeTables(t, deps.Store)\n'))
PY
T=internal/dispatch/api/tests
for p in $PACKAGES; do go test -tags testhooks -c -o /tmp/probe.$p.test ./$T/$p; echo "STEP build-$p EXIT=$?"; done
testsOf() { [ -n "$TESTS" ] && { echo "$TESTS"; return; }; grep -l BesideRequests $T/$1/*_test.go | xargs -r grep -hoE '^func Test[A-Za-z0-9_]+' | sed 's/^func //' | sort -u | paste -sd'|' | sed 's/^/^(/; s/$/)$/'; }
# one <name> <closed> <hidden>
one() { for p in $PACKAGES; do r=$(testsOf $p); [ "$r" = '^()$' ] && { echo "$p has no test beside a request pool"; continue; }; l=/tmp/one.$1.$p.log
  (cd $T/$p && PROBE_CLOSED="$2" PROBE_HIDDEN="$3" /tmp/probe.$p.test -test.run "$r" -test.v -test.parallel 4 -test.timeout 25m > $l 2>&1); e=$?
  echo "TABLE $1 in $p EXIT=$e, $(grep -c '^--- PASS' $l) tests green | 500: $(grep -a 'status=500' $l | grep -aoE 'method=[A-Z]+ route=[^ ]+' | sed 's/method=//; s/route=//' | sort | uniq -c | tr -s ' ' | tr '\n' ';') | red: $(grep -a '^--- FAIL' $l | awk '{print $3}' | tr '\n' ' ')" | cut -c1-1500; done; }
say() { for p in $PACKAGES; do grep -a '_test.go:[0-9]*:\|PROBE' /tmp/one.$1.$p.log | grep -av 'cloned from\|storetest:' | cut -c1-500 | sed -n 1,6p; done; }
T=$T; export T PACKAGES TESTS; export -f one testsOf
one none "" ""
one all "$CLOSED" "" | tee /tmp/all.txt; grep -q 'EXIT=[1-9]' /tmp/all.txt && { say all; printf '%s\n' $CLOSED | xargs -P 4 -I{} bash -c 'one {} {} ""' > /tmp/tables.txt; grep -v 'EXIT=0' /tmp/tables.txt; echo "$(grep -c 'EXIT=0' /tmp/tables.txt) of $(wc -l < /tmp/tables.txt) runs with one closed table are green"; }
one hidden "" "$HIDDEN" | tee /tmp/hidden.txt; grep -q 'EXIT=[1-9]' /tmp/hidden.txt && say hidden
echo "STEP probe EXIT=0"
