package graphstore

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestCurrentRelationReadAnswersTheNewestTupleUnderItsNarrow compares the one-key read with
// CurrentTupleRead on the same relation, with other targets and kinds beside it. The second
// assertion has an earlier at than the first, so newest means seq, not at.
func TestCurrentRelationReadAnswersTheNewestTupleUnderItsNarrow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select from_kind, from_id, kind, to_kind, to_id, at::timestamptz,
		       '{"kind":"system","id":"seed"}'::jsonb, source_event, asserted
		from (values
			('person', 'relation-reader', 'participates_in', 'comment', 'target-b', '2026-01-01 00:00:00Z', 1, true),
			('person', 'relation-reader', 'participates_in', 'comment', 'target-d', '2026-02-01 00:00:00Z', 10, true),
			('person', 'relation-reader', 'participates_in', 'comment', 'target-d', '2026-01-01 00:00:00Z', 20, true),
			('person', 'relation-reader', 'participates_in', 'comment', 'target-d', '2026-03-01 00:00:00Z', 30, false),
			('person', 'relation-reader', 'participates_in', 'comment', 'target-f', '2026-01-01 00:00:00Z', 40, true),
			('person', 'relation-reader', 'mentions', 'comment', 'target-d', '2026-01-01 00:00:00Z', 50, true),
			('person', 'relation-reader', 'participates_in', 'issue', 'target-d', '2026-01-01 00:00:00Z', 60, true),
			('session', 'relation-reader', 'participates_in', 'comment', 'target-d', '2026-01-01 00:00:00Z', 70, true),
			('person', 'other-reader', 'participates_in', 'comment', 'target-d', '2026-01-01 00:00:00Z', 80, true),
			('person', 'relation-reader', 'participates_in', 'value', 'target-d', '2026-01-01 00:00:00Z', 90, true),
			('person', 'relation-reader', 'delivered_to', 'comment', 'target-d', '2026-01-01 00:00:00Z', 100, true)
		) seed(from_kind, from_id, kind, to_kind, to_id, at, source_event, asserted)
		order by source_event
	`); err != nil {
		t.Fatalf("seed neighbouring relations and their history: %v", err)
	}
	for _, read := range []struct {
		name, kind, toKind, toID, narrow string
		wantEvent                        int64
		wantAsserted                     bool
	}{
		{"narrow cuts the newest tuple before taking the newest by seq", "participates_in", "comment", "target-d", "t.source_event <= 20", 20, true},
		{"a retraction is answered rather than an older assertion", "participates_in", "comment", "target-d", "true", 30, false},
		{"an absent relation does not answer either neighbour", "participates_in", "comment", "target-e", "true", 0, false},
		{"value tuples are never answered", "participates_in", "value", "target-d", "true", 0, false},
		{"delivered_to tuples are never answered", TupleDeliveredTo, "comment", "target-d", "true", 0, false},
	} {
		t.Run(read.name, func(t *testing.T) {
			args := []any{"person", "relation-reader", read.kind, read.toKind, read.toID}
			answer := func(statement string) []Tuple {
				t.Helper()
				rows, err := pool.Query(ctx, statement, args...)
				if err != nil {
					t.Fatalf("read %s: %v", read.name, err)
				}
				tuples, err := scanTuples(rows)
				if err != nil {
					t.Fatalf("scan %s: %v", read.name, err)
				}
				return tuples
			}
			statement := CurrentRelationRead("$1", "$2", "$3", "$4", "$5", tupleColumns, read.narrow)
			got := answer(statement)
			reference := answer(CurrentTupleRead(`t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id`, tupleColumns,
				`t.from_kind = $1 and t.from_id = $2 and t.kind = $3 and t.to_kind = $4 and t.to_id = $5
				 and t.to_kind <> '`+KindValue+`' and t.kind <> '`+TupleDeliveredTo+`' and (`+read.narrow+`)`))
			if len(got) != len(reference) || (len(got) == 1 && got[0].Seq != reference[0].Seq) {
				t.Errorf("%s: CurrentRelationRead answers %v, want CurrentTupleRead's %v for that whole relation key", read.name, got, reference)
			}
			if len(got) > 1 {
				t.Fatalf("%s: one relation answers %d rows, want at most one", read.name, len(got))
			}
			if read.wantEvent == 0 {
				if len(got) != 0 {
					t.Errorf("%s: answered %v, want no row", read.name, got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("%s: answered %d rows, want the tuple from event %d", read.name, len(got), read.wantEvent)
			}
			if got[0].SourceEvent != read.wantEvent || got[0].Asserted != read.wantAsserted {
				t.Errorf("%s: event %d, asserted %v; want event %d, asserted %v", read.name,
					got[0].SourceEvent, got[0].Asserted, read.wantEvent, read.wantAsserted)
			}
			if !read.wantAsserted {
				if standing := answer(`select ` + tupleColumns + ` from (` + statement + `) stated where asserted`); len(standing) != 0 {
					t.Errorf("%s: where asserted resurrects %v, want no standing relation", read.name, standing)
				}
			}
		})
	}
}

// A single node's 2,000 targets leave a long tail after an early absent key, while keeping the
// fixture below ANALYZE's default sample so every row contributes to its statistics.
const currentRelationPlanTuples = 2_000

// The probe answers zero or one row and needs no filter rejection. Allow one extra tuple rather
// than a scan of the node: both returned rows and rows removed by a filter count toward this.
const currentRelationPlanRows = 2

// One descent and a heap fetch cost only a few shared buffers on this fixture. Sixteen leaves
// room for tree-height and page-layout changes, but not a walk of the 2,000-target tail. Rows
// rejected by btree scan keys do not appear in EXPLAIN's rows removed by filter, so the buffer
// bound also catches an upper row comparison that stops being required inside the index.
const currentRelationPlanBuffers = 16

// TestCurrentRelationReadUsesTheWholeKeyUnderTheGenericPlan holds both an absent and a present
// relation to graph_tuples_current and a handful of rows and shared buffers under the generic
// plan, with n_distinct = -1 giving the smallest per-node estimate. No index or planner path
// is disabled.
func TestCurrentRelationReadUsesTheWholeKeyUnderTheGenericPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'person', 'relation-reader', 'participates_in', 'comment',
		       'target-' || lpad((2 * n)::text, 4, '0'), timestamptz '2026-01-01 00:00:00Z',
		       '{"kind":"system","id":"seed"}'::jsonb, n, true
		from generate_series(1, $1::bigint) n
	`, currentRelationPlanTuples); err != nil {
		t.Fatalf("seed the node's %d targets: %v", currentRelationPlanTuples, err)
	}
	if _, err := pool.Exec(ctx, `alter table graph_tuples alter column from_id set (n_distinct = -1)`); err != nil {
		t.Fatalf("give each node an estimate of one tuple: %v", err)
	}
	if _, err := pool.Exec(ctx, `analyze graph_tuples`); err != nil {
		t.Fatalf("analyze the tuple log with the one-tuple-per-node statistic: %v", err)
	}
	for _, read := range []struct {
		name, target string
		wantRows     float64
	}{
		{"an absent relation stops before its next neighbour", "target-0003", 0},
		{"a present relation reads only its newest tuple", "target-0002", 1},
	} {
		t.Run(read.name, func(t *testing.T) {
			statement := recordedStatement{
				sql:  CurrentRelationRead("$1", "$2", "$3", "$4", "$5", "t.kind, t.at, t.asserted", "true"),
				args: []any{"person", "relation-reader", "participates_in", "comment", read.target},
			}
			plan, text := explainRecorded(t, ctx, pool, read.name, "force_generic_plan", statement)
			t.Logf("%s:\n%s", read.name, text)
			nodes := explaintest.Nodes(t, plan)
			if nodes[0].Rows != read.wantRows {
				t.Errorf("%s: answers %.0f rows, want %.0f; a missing range bound can answer a neighbour:\n%s", read.name, nodes[0].Rows, read.wantRows, text)
			}
			scans := 0
			var rowsRead, buffersRead float64
			for _, scan := range explaintest.ScanReads(t, plan) {
				if scan.Relation != "graph_tuples" {
					continue
				}
				scans++
				if scan.Node.Index != "graph_tuples_current" || (scan.Node.Type != "Index Scan" && scan.Node.Type != "Index Only Scan") {
					t.Errorf("%s: %s, want graph_tuples_current alone; an equality estimate must not choose the history index:\n%s", read.name, scan, text)
				}
				if scan.Node.IndexCond == "" {
					t.Errorf("%s: no index condition, so the probe can read the whole index:\n%s", read.name, text)
				}
				rowsRead += scan.RowsRead
				buffersRead += scan.Node.SharedHitBlocks + scan.Node.SharedReadBlocks
			}
			if scans != 1 {
				t.Errorf("%s: reads graph_tuples through %d scans, want one whole-key probe:\n%s", read.name, scans, text)
			}
			if rowsRead > currentRelationPlanRows {
				t.Errorf("%s: returned and filtered %.0f index tuples, want at most %d; the probe reads neighbouring relations:\n%s", read.name, rowsRead, currentRelationPlanRows, text)
			}
			if buffersRead > currentRelationPlanBuffers {
				t.Errorf("%s: read %.0f shared buffers, want at most %d; the upper row comparison did not stop the index scan at the relation:\n%s", read.name, buffersRead, currentRelationPlanBuffers, text)
			}
		})
	}
}
