package asof_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

func TestEveryWorkflowRecordShadowAnswersEveryColumnOfItsTable(t *testing.T) {
	w := newWorld(t)
	cut := mustCut(t, "2026-11-10T00:00:00Z").WithWorkflowRecords()
	for _, table := range []string{"graph_nodes", "graph_tuples"} {
		want := catalogColumns(t, w.database.Pool, "public", table)
		if len(want) == 0 {
			t.Fatalf("information_schema holds no column of public.%s", table)
		}
		for _, problem := range compareColumns(want, shadowColumns(t, w, cut, table)) {
			t.Errorf("the %s shadow of a read of workflow records: %s", table, problem)
		}
	}
}

// The shadows that a server of the release before this one puts in place of workflow_nodes and workflow_tuples, where $cut is the time
// of the read. It still runs them while the release rolls, when both names are views on the graph.
const (
	workflowTuplesOfTheReleaseBefore = `select * from public.workflow_tuples where at <= $cut`
	workflowNodesOfTheReleaseBefore  = `select n.kind, n.id, n.supertag, n.visibility, n.state, held.attributes, n.made_at, n.made_by, n.source_event,
		n.plan_cancellation_answers, n.project_key, n.owner, n.parties, n.writer_project, n.writer_person, n.writer_recorded,
		n.writer_decides, n.writer_project_known, n.writer_origin, n.recipient_project
	from public.workflow_nodes n
	cross join lateral (
		select coalesce(jsonb_object_agg(fact.kind, case jsonb_typeof(n.attributes->fact.kind)
			when 'string' then to_jsonb(fact.to_id) else fact.to_id::jsonb end), '{}'::jsonb) as attributes
		from (
			select distinct on (v.kind) v.kind, v.to_id
			from public.workflow_tuples v
			where v.from_kind = n.kind and v.from_id = n.id and v.to_kind = 'value' and v.asserted
				and n.attributes ? v.kind and v.at <= $cut
			order by v.kind, v.seq desc
		) fact
	) held
	where n.made_at <= $cut`
)

func TestAWorkflowNodeAtACutHoldsTheValuesWrittenByThen(t *testing.T) {
	w := newWorld(t)
	who := w.encode(alice)
	w.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('step', 'run-1', 'step', 'project', 'live',
			'{"task":"work","generation":2,"result":"passed","ended_at":"2026-11-10T12:00:00Z"}'::jsonb, $1, $2, 0)`,
		when(t, "2026-11-10T09:00:00Z"), who)
	for _, tuple := range []struct{ kind, toKind, to, at string }{
		{"part_of", "issue", "ASOF-1", "2026-11-10T09:00:00Z"},
		{"task", "value", "work", "2026-11-10T09:00:00Z"},
		{"generation", "value", "1", "2026-11-10T09:00:00Z"},
		{"generation", "value", "2", "2026-11-10T12:00:00Z"},
		{"result", "value", "passed", "2026-11-10T12:00:00Z"},
		{"ended_at", "value", "2026-11-10T12:00:00Z", "2026-11-10T12:00:00Z"},
	} {
		w.exec(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('step', 'run-1', $1, $2, $3, $4, $5, 0)`, tuple.kind, tuple.toKind, tuple.to, when(t, tuple.at), who)
	}
	for _, read := range []struct {
		at         string
		attributes map[string]any
		tuples     int64
	}{
		{"2026-11-10T08:00:00Z", nil, 0},
		{"2026-11-10T11:00:00Z", map[string]any{"task": "work", "generation": 1.0}, 3},
		{"2026-11-10T12:00:00Z", map[string]any{"task": "work", "generation": 2.0, "result": "passed", "ended_at": "2026-11-10T12:00:00Z"}, 6},
	} {
		cut := "'" + read.at + "'::timestamptz"
		for _, reader := range []struct {
			name          string
			ctx           context.Context
			nodes, tuples string
		}{
			{"this release", asof.WithCut(context.Background(), mustCut(t, read.at).WithWorkflowRecords()), "graph_nodes", "graph_tuples"},
			{"the release before", context.Background(),
				"(" + strings.ReplaceAll(workflowNodesOfTheReleaseBefore, "$cut", cut) + ") steps",
				"(" + strings.ReplaceAll(workflowTuplesOfTheReleaseBefore, "$cut", cut) + ") facts"},
		} {
			rows, err := w.database.Pool.Query(reader.ctx, `select attributes::text as attributes from `+reader.nodes+` where id = 'run-1'`)
			var got map[string]any
			for _, row := range scanAll(t, rows, err) {
				if err := json.Unmarshal([]byte(row["attributes"].(string)), &got); err != nil {
					t.Fatalf("%s: decode the attributes at %s: %v", reader.name, read.at, err)
				}
			}
			if !reflect.DeepEqual(got, read.attributes) {
				t.Errorf("%s: the run at %s holds %v, want %v", reader.name, read.at, got, read.attributes)
			}
			var tuples int64
			if err := w.database.Pool.QueryRow(reader.ctx, `select count(*) from `+reader.tuples+` where from_id = 'run-1'`).Scan(&tuples); err != nil {
				t.Fatalf("%s: count the facts at %s: %v", reader.name, read.at, err)
			}
			if tuples != read.tuples {
				t.Errorf("%s: the run at %s has %d facts, want %d", reader.name, read.at, tuples, read.tuples)
			}
		}
	}
}
