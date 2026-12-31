//go:build testhooks

package legion_test

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestChangedPlanApprovalsTakeCarriedHeadsInPrimaryKeyOrder(t *testing.T) {
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `
		create table carried_head_order_template as select * from workflow_task_carried_heads with no data;
		create table carried_head_order_reports as select id, issue_key, run_id from workflow_run_reports with no data;
		create table carried_head_order_attempts as select id, issue_key, task_key from workflow_task_attempts with no data;
		create table carried_head_order_events as select issue_key, type, payload, seq from events with no data;
		alter table carried_head_order_template add primary key
			(issue_key, repository, pull_request, base_ref, head_sha, receipt_id, base_sha);
		insert into carried_head_order_template
			(issue_key, repository, pull_request, base_ref, head_sha, receipt_id, base_sha,
			 joined_scopes, joined_withdrawn, joined_approvals)
		values
			('LEG-1', 'example/source', 1, 'main', 'head', '98000000-0000-4000-8000-000000000002', 'base', '{}', false, '[{"tree":"tree"}]'),
			('LEG-1', 'example/source', 1, 'main', 'head', '98000000-0000-4000-8000-000000000001', 'base', '{}', false, '[{"tree":"tree"}]');
		insert into carried_head_order_reports values
			('98000000-0000-4000-8000-000000000002', 'LEG-1', '99000000-0000-4000-8000-000000000001'),
			('98000000-0000-4000-8000-000000000001', 'LEG-1', '99000000-0000-4000-8000-000000000001');
		insert into carried_head_order_attempts values
			('99000000-0000-4000-8000-000000000001', 'LEG-1', 'default/join')`); err != nil {
		t.Fatal(err)
	}
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(ctx) })
		if _, err := tx.Exec(ctx, `
			create temp view workflow_task_carried_heads as select * from public.carried_head_order_template;
			create temp view workflow_run_reports as select * from public.carried_head_order_reports;
			create temp view workflow_task_attempts as select * from public.carried_head_order_attempts;
			create temp view events as select * from public.carried_head_order_events;
			set local enable_indexscan = off;
			set local enable_indexonlyscan = off;
			set local enable_bitmapscan = off;
			set local enable_hashjoin = off;
			set local enable_mergejoin = off`); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	holder, writer := begin(), begin()
	var physical []string
	if err := writer.QueryRow(ctx, `select array(select receipt_id::text from workflow_task_carried_heads)`).Scan(&physical); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(physical, []string{"98000000-0000-4000-8000-000000000002", "98000000-0000-4000-8000-000000000001"}) {
		t.Fatalf("the carried heads are stored in %v, want descending receipt order", physical)
	}
	const hold = `select from workflow_task_carried_heads where receipt_id = $1::uuid for no key update`
	if _, err := holder.Exec(ctx, hold, "98000000-0000-4000-8000-000000000001"); err != nil {
		t.Fatal(err)
	}
	if err := store.LockOwners(ctx, writer, store.IssueOwner("LEG-1")); err != nil {
		t.Fatal(err)
	}
	previous := &workflowstore.Plan{Tasks: []workflowstore.PlanTask{{ID: "join", Role: "joiner", Merges: new(true)}}}
	answered := make(chan error, 1)
	go func() {
		answered <- api.EndChangedPlanApprovalsForTest(ctx, writer, "LEG-1", previous, &workflowstore.Plan{})
	}()
	if err, early := storetest.WaitForQueuedBehind(t, holder, writer.Conn().PgConn().PID(), answered); early {
		t.Fatalf("the plan change answered %v before waiting for the first carried head", err)
	}
	if _, err := holder.Exec(ctx, hold, "98000000-0000-4000-8000-000000000002"); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the plan change after the carried-head holder commits", answered); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var total, ended int
	if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (
		where joined_withdrawn and joined_approvals -> -1 ->> 'ended_at' is not null)
		from carried_head_order_template`).Scan(&total, &ended); err != nil {
		t.Fatal(err)
	}
	if total != 2 || ended != 2 {
		t.Fatalf("the plan change ended %d of %d carried heads, want both", ended, total)
	}
}
