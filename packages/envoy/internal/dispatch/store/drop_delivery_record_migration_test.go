package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	dropDeliveryRecordVersion       = 20270103000000
	dropDeliveryPullRequestsVersion = 20270103000001
)

var droppedDeliveryTables = []string{
	"delivery_settings", "delivery_pull_requests", "delivery_runs", "delivery_run_jobs", "delivery_run_warnings",
	"delivery_reconcile_progress", "delivery_session_groups", "delivery_session_group_members", "pull_request_deploys",
	"delivery_changes", "delivery_changes_pending",
}

func TestAnIssueIsDeletedBetweenTheTwoDropsOfTheDeliveryRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, migrationBefore(t, dropDeliveryRecordVersion))
	execFixture(t, ctx, store, "store a project", `insert into projects (key, name, default_assignee) values ('ALPHA', 'Alpha', 'alice@d.example')`)
	execFixture(t, ctx, store, "store two issues", `
		insert into issues (key, project_key, number, title, rank, created_by)
		select 'ALPHA-' || n, 'ALPHA', n, 'An issue', n::text, '{"kind":"user","id":"alice"}' from generate_series(1, 2) n`)
	execFixture(t, ctx, store, "store a deploy", `
		insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by) values ('acme/widgets', 'api', repeat('a', 40), now(), 'delivery_run', '{"kind":"user","id":"alice"}')`)
	execFixture(t, ctx, store, "store a deployed pull request of each issue", `
		insert into delivery_pull_requests (repo, number, title, url, author, issue_key, deploy_id)
		select 'acme/widgets', n, 'feat: a change', 'https://github.com/acme/widgets/pull/' || n, 'octocat', 'ALPHA-' || n, (select id from deploys) from generate_series(1, 2) n`)

	execFixture(t, ctx, store, "name three steps of the key fill", `
		insert into key_fills (table_name, started_at, done_at) values ('delivery_runs', null, null), ('delivery_pull_requests', now(), null), ('comments', null, null)`)

	if err := store.MigrateThrough(ctx, dropDeliveryRecordVersion); err != nil {
		t.Fatalf("migrate through %d: %v", dropDeliveryRecordVersion, err)
	}
	var open string
	if err := store.Pool.QueryRow(ctx, `select string_agg(table_name, ', ') from key_fills where table_name = any($1) and (started_at is null or done_at is null)`,
		append([]string{"comments"}, droppedDeliveryTables...)).Scan(&open); err != nil || open != "comments" {
		t.Errorf("after the first file the key fill has the open steps %q, %v; want comments alone", open, err)
	}
	execFixture(t, ctx, store, "delete an issue between the two files", `delete from issues where key = 'ALPHA-1'`)
	execFixture(t, ctx, store, "delete the deploy between the two files", `delete from deploys`)
	var left string
	if err := store.Pool.QueryRow(ctx, `select string_agg(number || ' of ' || coalesce(issue_key, 'no issue'), ', ' order by number) from delivery_pull_requests`).Scan(&left); err != nil || left != "1 of no issue, 2 of ALPHA-2" {
		t.Fatalf("between the two files the pull requests are %q, %v; want the first without its issue and the second with it", left, err)
	}
	if err := store.MigrateThrough(ctx, dropDeliveryPullRequestsVersion); err != nil {
		t.Fatalf("migrate through %d: %v", dropDeliveryPullRequestsVersion, err)
	}
	if err := store.Pool.QueryRow(ctx, `select string_agg(key, ', ') from issues`).Scan(&left); err != nil || left != "ALPHA-2" {
		t.Errorf("after both files the issues are %q, %v; want ALPHA-2", left, err)
	}
}

func TestNothingInTheSchemaNamesTheDeliveryRecord(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	rows, err := store.Pool.Query(t.Context(), `
		with named as (select '\m(' || array_to_string($1::text[], '|') || ')\M' as pattern)
		select 'table ' || c.relname from pg_class c, named where c.relnamespace = 'public'::regnamespace and c.relname ~ pattern
		union all
		select 'function ' || p.proname from pg_proc p, named where p.pronamespace = 'public'::regnamespace and concat_ws(' ', p.proname, p.prosrc, pg_get_function_sqlbody(p.oid)) ~ pattern
		union all
		select 'trigger ' || t.tgname from pg_trigger t, named where pg_get_triggerdef(t.oid) ~ pattern
		union all
		select 'view ' || c.relname from pg_class c, named where c.relkind in ('v', 'm') and c.relnamespace = 'public'::regnamespace and pg_get_viewdef(c.oid) ~ pattern
		union all
		select 'policy ' || p.polname from pg_policy p, named where concat_ws(' ', pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid)) ~ pattern
		order by 1`, droppedDeliveryTables)
	if err != nil {
		t.Fatal(err)
	}
	if left, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(left) != 0 {
		t.Errorf("the schema still names the delivery record: %q (%v)", left, err)
	}
}
