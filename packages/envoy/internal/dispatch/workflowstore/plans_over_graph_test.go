package workflowstore

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func readWorkflowFromTheGraph(t *testing.T, pool *store.Pool) {
	t.Helper()
	const kinds = `('step', 'plan', 'attestation', 'attestation_run', 'pull_request_attestation', 'milestone')`
	if err := storetest.RunScript(t.Context(), pool, `
		alter table workflow_nodes rename to old_workflow_nodes;
		alter table workflow_tuples rename to old_workflow_tuples;
		create view workflow_nodes with (security_invoker = true) as select * from graph_nodes where coalesce(kind in `+kinds+`, false);
		create view workflow_tuples with (security_invoker = true) as select * from graph_tuples where from_kind in `+kinds+`;
		analyze graph_nodes, graph_tuples;
	`); err != nil {
		t.Fatalf("put views of the graph in place of the workflow tables: %v", err)
	}
}

func seedPlannedIssues(t *testing.T, pool *store.Pool, planned, unplanned, steps int) {
	t.Helper()
	ctx := t.Context()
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
		select kind, id, $9, $10, issue, at, '{}'::jsonb, $8::bigint from record
		union all
		select kind, id, $11, $12, '1', at, '{}', $8 from record where kind = $5
	`, minute(0), planned, steps, KindPlan, KindStep, VisibilityProject, StateLive, NoEvent, RelationPartOf, KindIssue,
		AttributeGeneration, KindValue); err != nil {
		t.Fatalf("seed a plan and its later steps for each planned issue: %v", err)
	}
	if _, err := pool.Exec(ctx, `analyze issues, workflow_nodes, workflow_tuples`); err != nil {
		t.Fatal(err)
	}
}

func TestTheReadsOfPlansAndStepsReadNoRecordOfAnotherIssue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	const planned, unplanned, steps = 60, 240, 20
	const records = 1 + steps
	seedPlannedIssues(t, pool, planned, unplanned, steps)
	closed := minute(7)
	after := closed.Add(time.Microsecond)
	finished := func(q store.Queryer, window Window, limit, listed, kept, done int) error {
		read, err := ProjectPlans(ctx, q, "LEG", window, PlansFilter{PlannedOrRated: true, Limit: limit})
		if err == nil && (len(read.Issues) != listed || read.Total != kept || read.FinishedTotal != done) {
			err = fmt.Errorf("lists %d issues of %d kept and %d finished, want %d of %d and %d",
				len(read.Issues), read.Total, read.FinishedTotal, listed, kept, done)
		}
		return err
	}
	reads := []struct {
		name         string
		read         func(store.Queryer) error
		nodes, links float64
		forAPlan     bool
	}{
		{"the plans of one issue", func(q store.Queryer) error {
			read, err := PlansOfIssues(ctx, q, []string{"LEG-7"}, nil)
			if err == nil && (len(read) != 1 || read[0].Attempts != steps) {
				err = fmt.Errorf("answers %+v, want LEG-7 with its %d runs", read, steps)
			}
			return err
		}, records, records, false},
		{"the newest planned issue of the project", func(q store.Queryer) error {
			return finished(q, Window{}, 1, 1, planned, planned+unplanned)
		}, planned + records, planned + records, true},
		{"the planned issues of a moment", func(q store.Queryer) error {
			return finished(q, Window{Since: &closed, Until: &after}, 50, 1, 1, 1)
		}, 1 + records, 1 + records, true},
		{"whether an issue has a step since a time", func(q store.Queryer) error {
			rows, err := q.Query(ctx, `
				select i.key from issues i where i.key = any($1) and (
					exists (select 1 from handoffs h where h.issue_key = i.key and h.created_at >= $2::timestamptz)
					or `+StepWrittenSince("i.key", "$2::timestamptz")+`)`,
				[]string{"LEG-7", "LEG-299"}, minute(3))
			if err != nil {
				return err
			}
			keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err == nil && !slices.Equal(keys, []string{"LEG-7"}) {
				err = fmt.Errorf("answers %v, want LEG-7 alone", keys)
			}
			return err
		}, 0, 2 * records, false},
	}
	require := func(nodes, links, linksIndex string) {
		t.Helper()
		for _, read := range reads {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			recorded := &explaintest.RecordedTx{Tx: tx}
			err = read.read(recorded)
			tx.Rollback(context.WithoutCancel(ctx))
			if err != nil {
				t.Fatalf("%s over %s: %v", read.name, nodes, err)
			}
			for _, mode := range explaintest.PlanCacheModes {
				plan := explaintest.ExplainBuffered(t, ctx, pool, recorded.Sent[0], mode, "json")
				rows, findsAPlan := map[string]float64{}, false
				for _, scan := range explaintest.ScanReads(t, plan) {
					if scan.Node.Type != "Bitmap Index Scan" {
						rows[scan.Relation] += scan.RowsRead
					}
					if scan.Node.Index == linksIndex && scan.Node.Loops > 0 && strings.Contains(scan.Node.IndexCond, `from_kind = '`+KindPlan+`'`) {
						findsAPlan = true
					}
				}
				if read.forAPlan && !findsAPlan {
					t.Errorf("%s under %s looks for a plan in %s without %s, the index that has the kind of a link's source:\n%s",
						read.name, mode, links, linksIndex, explaintest.Outline(t, plan))
				}
				if rows[nodes] > read.nodes || rows[links] > read.links {
					t.Errorf("%s under %s reads %.0f rows of %s and %.0f of %s, want at most %.0f and %.0f:\n%s",
						read.name, mode, rows[nodes], nodes, rows[links], links, read.nodes, read.links, explaintest.Outline(t, plan))
				}
			}
		}
	}
	require("workflow_nodes", "workflow_tuples", "workflow_tuples_inbound")
	readWorkflowFromTheGraph(t, pool)
	require("graph_nodes", "graph_tuples", "graph_tuples_moved_links_in")
}
