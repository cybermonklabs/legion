package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const deliveryRankTriggerOwners = 20261229063508

var deliveryRankTables = []string{"delivery_rank_issue_revisions", "delivery_rank_project_revisions", "delivery_rank_order_wakes"}

var deliveryRankHelpers = []string{"delivery_rank_advance_issue(text)", "delivery_rank_advance_project(text)", "delivery_rank_order_projects(text[])"}

const deliveryRankRowsSQL = `select coalesce(string_agg(entry, ' ' order by entry collate "C"), '') from (
	select issue_key || '=' || revision as entry from delivery_rank_issue_revisions
	union all select project_key || '=' || revision from delivery_rank_project_revisions
	union all select 'wake:' || project_key || case when advanced then '' else ':staged' end from delivery_rank_order_wakes) stored`

const bothOrdersMoved = "PRIV=1 PUB=1 wake:PRIV wake:PUB"

type deliveryRankWrite struct {
	name, function, before, write, stored string
	byServer                              bool
}

func (write deliveryRankWrite) movesOrders() bool { return write.stored == bothOrdersMoved }

// Each write that moves an order is of PUB-1, which blocks PRIV-1.
var deliveryRankWrites = []deliveryRankWrite{
	{name: "a rank change is counted", function: "delivery_rank_issue_revision()",
		write: `update issues set rank = 'c' where key = 'PUB-1'`, stored: "PUB-1=1"},
	{name: "a priority is counted", function: "delivery_rank_issue_revision()",
		write: `update issues set priority = 2 where key = 'PUB-1'`, stored: "PUB-1=1"},
	{name: "a parent is counted", function: "delivery_rank_issue_revision()",
		write: `update issues set parent_key = 'PUB-2' where key = 'PUB-1'`, stored: "PUB-1=1"},
	{name: "a start is counted", function: "delivery_rank_issue_revision()",
		write: `update issues set status = 'in_progress' where key = 'PUB-1'`, stored: "PUB-1=1"},
	{name: "a blocker is counted", function: "delivery_rank_link_revision()",
		write: `insert into issue_links (issue_key, kind, target_key) values ('PUB-1', 'blocked_by', 'PUB-2')`, stored: "PUB-1=1"},
	{name: "a blocker that changes hands is counted twice", function: "delivery_rank_link_revision()",
		before: `insert into issue_links (issue_key, kind, target_key) values ('PUB-1', 'blocked_by', 'PUB-2')`,
		write:  `update issue_links set issue_key = 'PUB-2', target_key = 'PUB-1' where issue_key = 'PUB-1'`, stored: "PUB-1=1 PUB-2=1"},
	{name: "a rank order is counted", function: "delivery_rank_setting_revision()",
		write: `insert into project_rank_orders (project_key, rank_order) values ('PUB', 'board_rank_alone')`, stored: "PUB=1"},
	{name: "a visibility is counted", function: "delivery_rank_visibility_revision()",
		write: `update projects set visibility = 'private' where key = 'PUB'`, stored: "PUB=1"},
	{name: "a task leaves the plan", function: "delivery_rank_queue_inputs()",
		write: `update workflow_task_slots set cancelled = true where issue_key = 'PUB-1'`, stored: bothOrdersMoved},
	{name: "a task gets a pull request", function: "delivery_rank_queue_inputs()",
		write: `insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ('acme/widgets', 8, 'PUB-1', 'default/work')`, stored: bothOrdersMoved},
	{name: "a pull request merges", function: "delivery_rank_queue_inputs()",
		write: `update pull_request_heads set state = 'merged' where repo = 'acme/widgets' and number = 7`, stored: bothOrdersMoved},
	{name: "a repository changes its default branch", function: "delivery_rank_queue_inputs()",
		before: `update pull_request_heads set state = 'merged' where repo = 'acme/widgets' and number = 7`,
		write:  `update merge_window_repositories set default_branch = 'trunk' where repo = 'acme/widgets'`, stored: bothOrdersMoved},
	{name: "a merge is finalized", function: "delivery_rank_queue_inputs()",
		write:  `insert into events (issue_key, seq, type, actor, payload, notify) values ('PUB-1', 9001, 'pull_request.finalized', '@alice', '{"repository": "acme/widgets", "number": 7, "protected": true}', false)`,
		stored: bothOrdersMoved, byServer: true},
	{name: "a run reports", function: "delivery_rank_queue_inputs()",
		write:  `insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks) values ('PUB-1', '@b1', 1, 'Done', 'pass', 'abc', '{}')`,
		stored: bothOrdersMoved},
	{name: "a run starts", function: "delivery_rank_queue_inputs()",
		write: `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			values ('PUB-1', '@b1', 2, 'work', 'step', 0, 2, 's-2', gen_random_uuid())`,
		stored: bothOrdersMoved},
}

func deliveryRankSQL(statement string) string {
	return strings.NewReplacer("'@alice'", `'{"kind":"user","id":"alice"}'`, "'@", "'00000000-0000-4000-8000-0000000000").Replace(statement)
}

func deliveryRankExec(t *testing.T, tx pgx.Tx, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := tx.Exec(t.Context(), deliveryRankSQL(statement)); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func seedDeliveryRankRows(t *testing.T, database *Store) {
	t.Helper()
	execFixture(t, t.Context(), database, "seed a visible issue that blocks one of a private project", deliveryRankSQL(`
		create or replace function issue_planned_blocker_delivery_enabled() returns boolean
			language sql immutable parallel safe as $$ select true $$;
		insert into projects (key, name, default_assignee, visibility) values
			('PUB', 'Public', 'alice', 'public'), ('PRIV', 'Private', 'alice', 'private');
		insert into issues (key, project_key, number, title, status, created_by, rank) values
			('PUB-1', 'PUB', 1, 'Blocks a hidden issue', 'todo', '@alice', 'a'), ('PUB-2', 'PUB', 2, 'Second', 'todo', '@alice', 'b'),
			('PRIV-1', 'PRIV', 1, 'Hidden', 'todo', '@alice', 'c');
		insert into issue_links (issue_key, kind, target_key) values ('PRIV-1', 'blocked_by', 'PUB-1');
		insert into workflow_task_slots (issue_key, task_key, task_id) values ('PUB-1', 'default/work', 'work');
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ('acme/widgets', 'main', 'base', '{}', now());
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_complete)
			values ('acme/widgets', 7, 'abc', 'legion/pub-1', 'main', 'open', 'PUB-1', true);
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			values ('PUB-1', '@b1', 1, 'work', 'step', 0, 1, 's-1', gen_random_uuid());
		delete from project_rank_orders`))
}

func inDeliveryRankTx(t *testing.T, database *Store, before string, run func(pgx.Tx)) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	if before != "" {
		deliveryRankExec(t, tx, before)
	}
	deliveryRankExec(t, tx, "set constraints all immediate", "set constraints all deferred")
	for _, table := range deliveryRankTables {
		deliveryRankExec(t, tx, "delete from "+table)
	}
	run(tx)
}

func deliveryRankRows(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var stored string
	if err := tx.QueryRow(t.Context(), deliveryRankRowsSQL).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

func closeDeliveryRankTables(t *testing.T, tx pgx.Tx) {
	t.Helper()
	for _, table := range deliveryRankTables {
		deliveryRankExec(t, tx, "alter table "+table+" enable row level security")
	}
}

func giveCallersRights(t *testing.T, tx pgx.Tx, function string) {
	t.Helper()
	deliveryRankExec(t, tx, "alter function public."+function+" security invoker",
		"grant execute on function "+strings.Join(deliveryRankHelpers, ", ")+" to dispatch_app")
}

func asOutsiderOfThePrivateProject(t *testing.T, tx pgx.Tx) {
	t.Helper()
	deliveryRankExec(t, tx, `select set_config('dispatch.viewer_sees', 'PUB', true), set_config('dispatch.viewer_open', 'true', true)`, "set local role dispatch_app")
}

func wantDeliveryRankRefusal(t *testing.T, what string, err error) {
	t.Helper()
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != pgerrcode.InsufficientPrivilege {
		t.Errorf("%s: %v, want SQLSTATE %s", what, err, pgerrcode.InsufficientPrivilege)
	}
}

func TestARequestsWriteMovesTheOrderOfAProjectItDoesNotSee(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedDeliveryRankRows(t, database)
	for _, test := range deliveryRankWrites {
		t.Run(test.name, func(t *testing.T) {
			if test.byServer {
				inDeliveryRankTx(t, database, test.before, func(tx pgx.Tx) {
					deliveryRankExec(t, tx, test.write, "set constraints all immediate")
					if stored := deliveryRankRows(t, tx); stored != test.stored {
						t.Errorf("the server's write stores %q, want %q", stored, test.stored)
					}
				})
				return
			}
			inDeliveryRankTx(t, database, test.before, func(tx pgx.Tx) {
				closeDeliveryRankTables(t, tx)
				asOutsiderOfThePrivateProject(t, tx)
				deliveryRankExec(t, tx, test.write, "set constraints all immediate")
				if visible := deliveryRankRows(t, tx); visible != "" {
					t.Errorf("the request reads %q itself, want nothing", visible)
				}
				deliveryRankExec(t, tx, "reset role")
				if stored := deliveryRankRows(t, tx); stored != test.stored {
					t.Errorf("the write stores %q, want %q", stored, test.stored)
				}
			})
			withCallersRights := func(closed bool) (string, error) {
				var stored string
				var refused error
				inDeliveryRankTx(t, database, test.before, func(tx pgx.Tx) {
					if closed {
						closeDeliveryRankTables(t, tx)
					}
					giveCallersRights(t, tx, test.function)
					asOutsiderOfThePrivateProject(t, tx)
					if _, refused = tx.Exec(t.Context(), deliveryRankSQL(test.write)); refused == nil {
						deliveryRankExec(t, tx, "set constraints all immediate", "reset role")
						stored = deliveryRankRows(t, tx)
					}
				})
				return stored, refused
			}
			if !test.movesOrders() {
				_, err := withCallersRights(true)
				wantDeliveryRankRefusal(t, "the write while "+test.function+" has the rights of its caller", err)
				return
			}
			for _, closed := range []bool{true, false} {
				if stored, err := withCallersRights(closed); err != nil || stored != "" {
					t.Errorf("with the rights of its caller and its tables closed %t the write stores %q (%v), want no move, because the policy hides the issue that it blocks", closed, stored, err)
				}
			}
		})
	}
}

// A planned merge whose task passed with no commit holds no blocked_by wait while the pass stands:
// the report's task_decision, written after the report row, and a failure round that fails the
// attempt each move the waiters' orders.
func TestARunsDecisionMovesTheOrderOfItsBlockersWaiters(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedDeliveryRankRows(t, database)
	reported := `insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks) values ('PUB-1', '@b1', 1, 'Done', 'pass', '', '{}')`
	for _, write := range []string{
		`update workflow_run_reports set task_decision = 'pass' where issue_key = 'PUB-1'`,
		`insert into workflow_task_failure_rounds (issue_key, inputs, members, failed, reports) values ('PUB-1', '{}', '{}', array['@b1']::uuid[], '{}')`,
	} {
		inDeliveryRankTx(t, database, reported, func(tx pgx.Tx) {
			deliveryRankExec(t, tx, write, "set constraints all immediate")
			if stored := deliveryRankRows(t, tx); stored != bothOrdersMoved {
				t.Errorf("%s stores %q, want %q", write, stored, bothOrdersMoved)
			}
		})
	}
}

func TestAnOrderIsCountedAtTheCommitWhoeverStagedIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedDeliveryRankRows(t, database)
	stage := func(tx pgx.Tx) error {
		deliveryRankExec(t, tx, "alter table delivery_rank_project_revisions enable row level security")
		asOutsiderOfThePrivateProject(t, tx)
		deliveryRankExec(t, tx, "insert into delivery_rank_order_wakes (project_key) values ('PRIV')")
		_, err := tx.Exec(t.Context(), "set constraints all immediate")
		return err
	}
	inDeliveryRankTx(t, database, "", func(tx pgx.Tx) {
		if err := stage(tx); err != nil {
			t.Fatalf("count an order that a request staged: %v", err)
		}
		deliveryRankExec(t, tx, "reset role")
		if stored := deliveryRankRows(t, tx); stored != "PRIV=1 wake:PRIV" {
			t.Errorf("the commit stores %q, want the order counted", stored)
		}
	})
	inDeliveryRankTx(t, database, "", func(tx pgx.Tx) {
		giveCallersRights(t, tx, "delivery_rank_commit_inputs()")
		wantDeliveryRankRefusal(t, "the commit while its function has the rights of the writer", stage(tx))
	})
}

func TestTheServersOwnWritesMoveTheSameOrdersAsBeforeTheMigration(t *testing.T) {
	t.Parallel()
	earlier, current := openMigratedTestStore(t, deliveryRankTriggerOwners-1), openTestStore(t)
	seedDeliveryRankRows(t, earlier)
	seedDeliveryRankRows(t, current)
	for _, test := range deliveryRankWrites {
		stored := map[*Store]string{}
		for _, database := range []*Store{earlier, current} {
			inDeliveryRankTx(t, database, test.before, func(tx pgx.Tx) {
				deliveryRankExec(t, tx, test.write, "set constraints all immediate")
				stored[database] = deliveryRankRows(t, tx)
			})
		}
		if stored[earlier] != test.stored || stored[current] != test.stored {
			t.Errorf("%s: stored %q before the migration and %q after it, want %q both times", test.name, stored[earlier], stored[current], test.stored)
		}
	}
}

func TestNoRequestCallsTheDeliveryRankFunctionsItself(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	owned := map[string]bool{"delivery_rank_commit_inputs()": true}
	for _, test := range deliveryRankWrites {
		owned[test.function] = true
	}
	for _, helper := range deliveryRankHelpers {
		owned[helper] = false
	}
	for function, runsAsOwner := range owned {
		var callers []string
		var definer, pinned, ownedWithTheTables bool
		if err := database.Pool.QueryRow(t.Context(), `select
			array(select login from unnest(array['dispatch_app', 'dispatch_row_limited', 'dispatch_reader', 'public']) login where has_function_privilege(login, p.oid, 'execute')),
			p.prosecdef, coalesce(p.proconfig @> array['search_path=pg_catalog, public, pg_temp'], false),
			(select bool_and(c.relowner = p.proowner) from pg_class c where c.oid = any($2::text[]::regclass[]))
			from pg_proc p where p.oid = $1::regprocedure`, "public."+function, deliveryRankTables).Scan(&callers, &definer, &pinned, &ownedWithTheTables); err != nil {
			t.Fatal(err)
		}
		if len(callers) != 0 || definer != runsAsOwner || !pinned || !ownedWithTheTables {
			t.Errorf("%s: %v may call it; as its owner %t, want %t; search_path fixed: %t; its owner owns the rank tables: %t",
				function, callers, definer, runsAsOwner, pinned, ownedWithTheTables)
		}
	}
	for _, call := range []string{
		`select public.delivery_rank_advance_issue('PUB-1')`, `select public.delivery_rank_advance_project('PUB')`,
		`select public.delivery_rank_order_projects(array['PUB-1'])`,
	} {
		inDeliveryRankTx(t, database, "", func(tx pgx.Tx) {
			asOutsiderOfThePrivateProject(t, tx)
			_, err := tx.Exec(t.Context(), call)
			wantDeliveryRankRefusal(t, call, err)
		})
	}
}

func TestTheDeliveryRankFunctionsChangeOwnerBesideHeldTables(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, deliveryRankTriggerOwners-1)
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
	deliveryRankExec(t, holder, `lock table issues, issue_links, project_rank_orders, projects, workflow_task_slots, workflow_task_pull_requests, pull_request_heads,
		merge_window_repositories, events, workflow_run_reports, workflow_run_launches, `+strings.Join(deliveryRankTables, ", ")+` in access exclusive mode`)
	migrateThrough(t, database, deliveryRankTriggerOwners)
	var owners int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from pg_proc where prosecdef and proname = 'delivery_rank_queue_inputs'`).Scan(&owners); err != nil || owners != 1 {
		t.Fatalf("after the migration %d functions delivery_rank_queue_inputs run as their owner: %v, want 1", owners, err)
	}
}

func TestAnUpgradeAfterADeliveryRankRollbackAppliesTheMigrationAgain(t *testing.T) {
	t.Parallel()
	for script, applied := range map[string]string{
		"20261228185300_rank_revision_readers":        `select to_regprocedure('public.dispatch_issue_rank_revision(text)') is not null`,
		"20261229063508_delivery_rank_trigger_owners": `select prosecdef from pg_proc where oid = 'public.delivery_rank_queue_inputs()'::regprocedure`,
	} {
		t.Run(script, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			require := func(when string, want bool) {
				t.Helper()
				var got bool
				if err := database.Pool.QueryRow(t.Context(), applied).Scan(&got); err != nil || got != want {
					t.Fatalf("%s the functions stand as the migration left them: %t, %v, want %t", when, got, err, want)
				}
			}
			if err := runDownScript(t, database, script, psqlStops); err != nil {
				t.Fatal(err)
			}
			require("after the rollback", false)
			if err := database.Migrate(t.Context()); err != nil {
				t.Fatalf("upgrade after the rollback: %v", err)
			}
			require("after the next upgrade", true)
		})
	}
}
