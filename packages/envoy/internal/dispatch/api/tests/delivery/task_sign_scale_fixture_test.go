//go:build testhooks

package delivery_test

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func seedSignGuardUnrelatedHistory(t testing.TB, q *store.Pool) {
	t.Helper()
	ctx := t.Context()
	const projects = 30
	if err := pgx.BeginFunc(ctx, q, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local statement_timeout = 0; set local session_replication_role = replica`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee)
			select 'ZZLOAD' || n, 'Unrelated history', 'alice' from generate_series(1,$1::int) n`, projects); err != nil {
			return err
		}
		for _, sql := range []string{
			`insert into issues (key, project_key, number, title, status, closed_at, created_at, rank, created_by)
			 select p.key || '-' || i.number, p.key, i.number, i.title, i.status, i.closed_at, i.created_at, i.rank, i.created_by
			 from issues i cross join projects p where i.project_key = 'COST' and p.key like 'ZZLOAD%'`,
			`insert into workflow_task_slots (issue_key, task_key, task_id, closed_at, cancelled)
			 select p.key || '-' || split_part(s.issue_key, '-', 2), s.task_key, s.task_id, s.closed_at, s.cancelled
			 from workflow_task_slots s cross join projects p where split_part(s.issue_key, '-', 1) = 'COST' and p.key like 'ZZLOAD%'`,
			`insert into workflow_task_attempts (issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
			 select p.key || '-' || split_part(a.issue_key, '-', 2), a.task_key, a.task_id, gen_random_uuid(), p.key,
				a.plan_id, a.plan_version, a.task, a.started_at
			 from workflow_task_attempts a cross join projects p where split_part(a.issue_key, '-', 1) = 'COST' and p.key like 'ZZLOAD%'`,
			`with added as (
				insert into workflow_nodes (id, kind, supertag, state, visibility, attributes, made_at, made_by, source_event)
				select gen_random_uuid()::text, n.kind, n.supertag, n.state, n.visibility,
					jsonb_set(n.attributes, '{issue}', to_jsonb(p.key || '-' || split_part(n.attributes->>'issue', '-', 2))),
					n.made_at, jsonb_build_object('kind', 'session', 'id', 'legion-daemon:' || p.key), n.source_event
				from workflow_nodes n cross join projects p
				where split_part(n.attributes->>'issue', '-', 1) = 'COST' and p.key like 'ZZLOAD%'
				returning id, attributes
			 ) insert into workflow_step_order (edge, id, issue, task, generation, started, writer_projects)
			 select (select coalesce(max(edge), 0) from workflow_step_order) + row_number() over (),
				id, attributes->>'issue', attributes->>'task', (attributes->>'generation')::bigint,
				attributes->>'started_at', array[split_part(attributes->>'issue', '-', 1)]
			 from added`,
		} {
			result, err := tx.Exec(ctx, sql)
			if err != nil {
				return err
			}
			if result.RowsAffected() < 2000*projects {
				t.Errorf("added only %d unrelated rows with %s", result.RowsAffected(), sql)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"projects", "issues", "workflow_task_slots", "workflow_task_attempts", "workflow_nodes", "workflow_step_order"} {
		signExec(t, q, "analyze "+table)
	}
}
