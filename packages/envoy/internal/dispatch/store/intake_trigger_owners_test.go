//go:build testhooks

package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

const rowsThatTriggersKeep = `select coalesce(array_agg(owed order by owed), '{}') from (
	select 'count:' || kind || ':' || key from backlink_pending
	union all select 'checks:' || issue_key from check_states_owed
	union all select 'former head:' || head_sha from pull_request_former_heads
	union all select 'recipient:' || addressee from event_recipients
	union all select 'listed:' || key from issue_list_times
	union all select 'launch of event ' || team_lifecycle_event_id from workflow_run_launches) rows (owed)`

const aReportsLaunch = "insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id) " +
	"values ('CORE-1', '@f1', 1, 'build', 'task', 0, 1, 'worker', '@f2')"

// TestARequestsWriteReachesAClosedTableThroughAFunctionOfItsOwner has the role of a request write rows whose triggers fill or empty a
// table that is closed to it, and call the functions that owe a count of references or a check state. Control: each of these writes is
// refused once its function has the rights of its caller.
func TestARequestsWriteReachesAClosedTableThroughAFunctionOfItsOwner(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedQueueRows(t, database)
	for _, test := range []struct {
		queueWrite
		called bool
	}{
		{queueWrite{name: "a deleted document owes the counts of what named it", function: "backlink_mark_pending(text, text[])",
			write: `delete from artifacts where id = '@d2'`, stored: "+count:artifact:00000000-0000-4000-8000-0000000000d2"}, true},
		{queueWrite{name: "a link to a block of no question owes its count", function: "backlink_mark_links(text[], text[])",
			write: `select backlink_mark_links(array['ask_block'], array['a-block'])`, stored: "+count:ask_block_target:a-block"}, true},
		{queueWrite{name: "a closed pull request keeps no former head", function: "pull_request_former_heads_close()",
			before: `insert into pull_request_heads (repo, number, head_sha, state) values ('acme/widgets', 7, 'seven', 'open');
				insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', 7, 'six')`,
			write: `update pull_request_heads set state = 'closed' where number = 7`, stored: "-former head:six"}, false},
		{queueWrite{name: "a deleted event keeps no recipient", function: "event_recipients_deleted()",
			before: `with event as (insert into events (issue_key, seq, type, actor, payload, notify)
					values ('CORE-1', 9001, 'issue.updated', '@alice', '{"changed": ["rank"]}', false) returning id, created_at)
				insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
				select id, 'role', 'legion-core-tester', 'route', 0, false, true, created_at from event`,
			write: `delete from events where issue_key = 'CORE-1' and seq = 9001`, stored: "-recipient:legion-core-tester"}, false},
		{queueWrite{name: "a new issue has its times for the lists", function: "issues_issue_list_times()",
			write: `insert into issues (key, project_key, number, title, created_by, rank) values ('CORE-3', 'CORE', 3, 'Third', '@alice', 'c')`, stored: "+listed:CORE-3"}, false},
		{queueWrite{name: "a launch knows the event that its team stood at", function: "record_launch_team_lifecycle()",
			write: aReportsLaunch, stored: "+launch of event 0"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			owed := func(tx pgx.Tx) (stored []string) {
				if err := tx.QueryRow(t.Context(), rowsThatTriggersKeep).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				return stored
			}
			inQueueTx(t, database, test.before, func(tx pgx.Tx) {
				before := owed(tx)
				queueRequest(t, tx)
				queueExec(t, tx, test.write)
				queueExec(t, tx, "reset role")
				var changed []string
				after := owed(tx)
				for _, row := range before {
					if kept := slices.Index(after, row); kept >= 0 {
						after = slices.Delete(after, kept, kept+1)
					} else {
						changed = append(changed, "-"+row)
					}
				}
				for _, row := range after {
					changed = append(changed, "+"+row)
				}
				if !slices.Equal(changed, []string{test.stored}) {
					t.Errorf("the write changes %q in the closed tables, want %q", changed, test.stored)
				}
			})
			inQueueTx(t, database, test.before, func(tx pgx.Tx) {
				queueExec(t, tx, "alter function public."+test.function+" security invoker")
				queueRequest(t, tx)
				_, err := tx.Exec(t.Context(), queueSQL(test.write))
				wantInsufficientPrivilege(t, "the write while "+test.function+" has the rights of its caller", err)
			})
			requireFunctionOfItsOwner(t, database, test.function, test.called)
		})
	}
}

// TestARequestReusesNoKeyOfAnAnsweredReport has the role of a request claim a key again that holds the refusal or the acceptance of a
// run's report, which are both closed to it. Control: another key is free, and with the rights of its caller the trigger's function is
// refused.
func TestARequestReusesNoKeyOfAnAnsweredReport(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedQueueRows(t, database)
	claim := func(key string) string {
		return "insert into request_keys (login, idempotency_key, request_digest, method, path) " +
			"values ('alice', '" + key + "', 'digest', 'PUT', '/api/v2/issues/CORE-1/runs/one/reports')"
	}
	for _, test := range []struct{ name, function, before, constraint string }{
		{"refused", "refuse_reclaim_of_run_report_key()", aReportsLaunch + `;
			insert into workflow_run_report_refusals (key_owner, request_key, request_digest, issue_key, run_id, launch, submitter_session, status, code, reason)
			values ('alice', 'answered', 'digest', 'CORE-1', '@f1', 1, 'worker', 409, 'RUN_OVER', 'The run is over.')`, "workflow_run_report_refusal_key"},
		{"accepted", "refuse_reclaim_of_run_report_acceptance_key()", `alter table workflow_run_report_acceptances drop constraint workflow_run_report_acceptances_receipt_id_fkey;
			insert into workflow_run_report_acceptances (key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply)
			values ('alice', 'answered', 'digest', 'worker', '@f3', '{}')`, "workflow_run_report_acceptance_key"},
	} {
		t.Run(test.name, func(t *testing.T) {
			inQueueTx(t, database, test.before, func(tx pgx.Tx) {
				queueRequest(t, tx)
				queueExec(t, tx, claim("free"))
				_, err := tx.Exec(t.Context(), claim("answered"))
				if state := ReadSQLState(err); !state.Is(pgerrcode.CheckViolation) || state.PgError().ConstraintName != test.constraint {
					t.Errorf("a request claims the key of an answered report: %v, want a refusal by %s", err, test.constraint)
				}
			})
			inQueueTx(t, database, test.before, func(tx pgx.Tx) {
				queueExec(t, tx, "alter function public."+test.function+" security invoker")
				queueRequest(t, tx)
				_, err := tx.Exec(t.Context(), claim("free"))
				wantInsufficientPrivilege(t, "the claim while "+test.function+" has the rights of its caller", err)
			})
			requireFunctionOfItsOwner(t, database, test.function, false)
		})
	}
}
