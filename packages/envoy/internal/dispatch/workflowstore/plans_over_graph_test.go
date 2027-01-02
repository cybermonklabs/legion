package workflowstore

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func readWorkflowFromTheGraph(t *testing.T, pool *store.Pool) {
	t.Helper()
	const kinds = `('` + KindStep + `', '` + KindPlan + `')`
	if err := storetest.RunScript(t.Context(), pool, `
		alter table workflow_nodes rename to old_workflow_nodes;
		alter table workflow_tuples rename to old_workflow_tuples;
		create view workflow_nodes with (security_invoker = true) as select * from graph_nodes where kind in `+kinds+`;
		create view workflow_tuples with (security_invoker = true) as select * from graph_tuples where from_kind in `+kinds+`;
		analyze graph_nodes, graph_tuples;
	`); err != nil {
		t.Fatalf("put views of the graph in place of the workflow tables: %v", err)
	}
}

func TestKeepingThePlannedIssuesReadsNoStepOfAPlannedOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	const planned, unplanned, steps = 60, 240, 20
	if _, err := pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('LEG', 'LEG', 'alice')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, closed_at, created_by, rank)
		select 'LEG-' || n, 'LEG', n, 'Title', 'done', $1::timestamptz + n * interval '1 minute', '{"kind":"user","id":"alice"}', 'U' || n
		from generate_series(1, $2::int) n
	`, minute(0), planned+unplanned); err != nil {
		t.Fatalf("seed the finished issues: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		with record as materialized (
			select gen_random_uuid()::text as id, 'LEG-' || n as issue, $1::timestamptz + place * interval '1 minute' as at,
				case place when 0 then $4 else $5 end as kind
			from generate_series(1, $2::int) n, generate_series(0, $3::int) place
			order by place, n
		), nodes as (
			insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select kind, id, kind, $6, $7, jsonb_build_object('issue', issue, 'kind', 'step', 'generation', 1), at, '{}', $8
			from record
		)
		insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select kind, id, $9, $10, issue, at, '{}', $8 from record
	`, minute(0), planned, steps, KindPlan, KindStep, VisibilityProject, StateLive, NoEvent, RelationPartOf, KindIssue); err != nil {
		t.Fatalf("seed a plan and its later steps for each planned issue: %v", err)
	}
	if _, err := pool.Exec(ctx, `analyze issues, workflow_nodes, workflow_tuples`); err != nil {
		t.Fatal(err)
	}
	require := func(store, nodes string) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		recorded := &explaintest.RecordedTx{Tx: tx}
		read, err := ProjectPlans(ctx, recorded, "LEG", Window{}, PlansFilter{PlannedOrRated: true, Limit: 1})
		if err != nil || len(read.Issues) != 1 || read.Total != planned || read.FinishedTotal != planned+unplanned {
			t.Fatalf("%s lists %d issues of %d kept and %d finished (%v), want 1 of %d and %d",
				store, len(read.Issues), read.Total, read.FinishedTotal, err, planned, planned+unplanned)
		}
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, ctx, pool, recorded.Sent[0], mode, "json")
			rows := 0.0
			for _, scan := range explaintest.ScanReads(t, plan) {
				if scan.Relation == nodes {
					rows += scan.RowsRead
				}
			}
			if want := float64(planned + 1 + steps); rows != want {
				t.Errorf("%s under %s reads %.0f nodes, want the plan of each planned issue and the records of the listed one, %.0f:\n%s",
					store, mode, rows, want, explaintest.Outline(t, plan))
			}
		}
	}
	require("the workflow tables", "workflow_nodes")
	readWorkflowFromTheGraph(t, pool)
	require("the graph", "graph_nodes")
}
