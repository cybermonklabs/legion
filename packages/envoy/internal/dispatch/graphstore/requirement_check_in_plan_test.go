package graphstore

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	requirementCheckInIndex = "graph_tuples_requirement_check_in"
	armIssueID              = "ARM-1"
	armRequirementID        = "arm-requirement"
	armCheckID              = "arm-check"
	armIssueOtherKinds      = 3000
	armIssueArmKinds        = 1000
	armIssueArmTuples       = 6
	otherIssuesArmTuples    = 2000
	intoTheNodeTuples       = 40
	intoOtherNodesTuples    = 2000
	refsInboundID           = `(select $1::text)`
)

type indexRead struct {
	name      string
	statement recordedStatement
	arm       string
	examined  float64
}

// TestTheRequirementCheckIndexAloneServesItsReads holds the reads
// graph_tuples_requirement_check_in serves to it under each plan-cache mode, as refs' inbound edge
// read sends them, to_kind written as a literal and to_id as `(select $1::text)`: graph_edges'
// general tuple arm reading the tuples into one requirement and into one check, and the arm for
// requirements and checks that a later migration adds reading the tuples into one issue. Each reads
// the log by an index-only scan of that index, fetches no heap page and sorts nothing, and the
// issue's read examines its own six tuples of the thousands the issue holds. A request under the row
// rules reads by the same index and sorts nothing: it fetches the rows, whose project the index does
// not hold. With the index dropped, each read sorts under each mode, which is the test's control. The
// arm of a lens's blocks is not held: into a requirement or a check its plan may read another index
// and sort.
func TestTheRequirementCheckIndexAloneServesItsReads(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	seedAnIssueOfManyTuples(t, ctx, pool)
	reads := []indexRead{
		{name: "into requirement", arm: "edge",
			statement: recordedStatement{sql: `select * from graph_edges where to_kind = 'requirement' and to_id = ` + refsInboundID, args: []any{armRequirementID}}},
		{name: "into check", arm: "edge",
			statement: recordedStatement{sql: `select * from graph_edges where to_kind = 'check' and to_id = ` + refsInboundID, args: []any{armCheckID}}},
		{name: "arm into issue", examined: armIssueArmTuples,
			statement: recordedStatement{sql: requirementCheckArmIntoOneNode(t, "issue"), args: []any{armIssueID}}},
	}
	for _, read := range reads {
		for _, mode := range planCacheModes {
			whole, text := explainRecorded(t, ctx, pool, read.name, mode, read.statement)
			plan := armPlan(t, whole, read.arm, text)
			scans := readIndexScans(t, plan)
			if len(scans) == 0 {
				t.Errorf("under %s the read %s reaches graph_tuples through no index:\n%s", mode, read.name, text)
			}
			for _, scan := range scans {
				if scan.NodeType != "Index Only Scan" || scan.Index != requirementCheckInIndex {
					t.Errorf("under %s the read %s reads graph_tuples by %s, want Index Only Scan using %s:\n%s", mode, read.name, scan.scanName(), requirementCheckInIndex, text)
				}
			}
			if fetched := heapFetches(t, plan); fetched != 0 {
				t.Errorf("under %s the read %s fetches %.0f heap pages of graph_tuples, want none:\n%s", mode, read.name, fetched, text)
			}
			if planHolds(t, plan, "Sort") || planHolds(t, plan, "Incremental Sort") {
				t.Errorf("under %s the read %s sorts its tuples, where the index hands them over in its order:\n%s", mode, read.name, text)
			}
			if read.examined != 0 {
				if examined := tupleRowsExamined(t, plan); examined != read.examined {
					t.Errorf("under %s the read %s examines %.0f tuples, want its own %.0f:\n%s", mode, read.name, examined, read.examined, text)
				}
			}
		}
	}

	requests := storetest.Request(t, database).Pool
	readerCtx := store.WithViewer(ctx, store.Viewer{Person: "bob", Sees: []string{"ARM"}, Open: true})
	policied := storetest.PolicyOn(t, pool, "graph_tuples")
	for _, read := range reads {
		for _, mode := range planCacheModes {
			whole, text := explainRecorded(t, readerCtx, requests, read.name+", row rules", mode, read.statement)
			plan := armPlan(t, whole, read.arm, text)
			if policied && !strings.Contains(text, "project_key") {
				t.Errorf("under %s the read %s of a request is judged by no project:\n%s", mode, read.name, text)
			}
			scans := readIndexScans(t, plan)
			if len(scans) == 0 || slices.ContainsFunc(scans, func(scan planNode) bool { return scan.Index != requirementCheckInIndex }) {
				t.Errorf("under %s the read %s of a request reads graph_tuples by %v, want %s alone:\n%s", mode, read.name, scans, requirementCheckInIndex, text)
			}
			if planHolds(t, plan, "Sort") || planHolds(t, plan, "Incremental Sort") {
				t.Errorf("under %s the read %s of a request sorts its tuples:\n%s", mode, read.name, text)
			}
		}
	}

	if err := testdb.ExecSetupMaintenance(ctx, pool, `drop index `+requirementCheckInIndex); err != nil {
		t.Fatalf("drop %s: %v", requirementCheckInIndex, err)
	}
	for _, read := range reads {
		for _, mode := range planCacheModes {
			whole, text := explainRecorded(t, ctx, pool, read.name+", no index", mode, read.statement)
			plan := armPlan(t, whole, read.arm, text)
			if !planHolds(t, plan, "Sort") && !planHolds(t, plan, "Incremental Sort") {
				t.Errorf("under %s without %s the read %s sorts nothing, so the index would serve it nothing:\n%s", mode, requirementCheckInIndex, read.name, text)
			}
			t.Logf("under %s without %s the read %s examines %.0f tuples in %.0f index searches and sorts them:\n%s",
				mode, requirementCheckInIndex, read.name, tupleRowsExamined(t, plan), indexSearches(t, plan), text)
		}
	}
}

func seedAnIssueOfManyTuples(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	const who = `'{"kind":"system","id":"seed"}'::jsonb`
	const at = `timestamptz '2026-01-01 00:00:00Z' + (n || ' seconds')::interval`
	const insert = `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) `
	for _, shape := range []struct {
		name string
		rows int
		sql  string
	}{
		{
			name: "tuples of other kinds",
			rows: armIssueOtherKinds,
			sql: insert + `select (array['block', 'comment', 'ask'])[n % 3 + 1], 'ARM/o' || n,
				(array['mentions', 'anchored_to', 'owned_by'])[n % 3 + 1], 'issue', '` + armIssueID + `',
				` + at + `, ` + who + `, 8000000 + n, true from generate_series(0, $1::bigint) as n`,
		},
		{
			name: "tuples of the arm's kinds from other kinds of node",
			rows: armIssueArmKinds,
			sql: insert + `select (array['lens', 'risk', 'interaction', 'constraint'])[n % 4 + 1], 'ARM/p' || n,
				'part_of', 'issue', '` + armIssueID + `', ` + at + `, ` + who + `, 8100000 + n, true
				from generate_series(0, $1::bigint) as n`,
		},
		{
			name: "requirements and checks of other issues",
			rows: otherIssuesArmTuples,
			sql: insert + `select case when n % 3 = 0 then 'check' else 'requirement' end, 'ARM/q' || n,
				'of_issue', 'issue', 'ARM-' || (n % 500 + 2), ` + at + `, ` + who + `, 8300000 + n, true
				from generate_series(0, $1::bigint) as n`,
		},
		{
			name: "the arm's own tuples",
			rows: armIssueArmTuples,
			sql: insert + `select case when n < 4 then 'requirement' else 'check' end, 'ARM/s' || n,
				'of_issue', 'issue', '` + armIssueID + `', ` + at + `, ` + who + `, 8200000 + n, true
				from generate_series(0, $1::bigint) as n`,
		},
		{
			name: "the general arm's tuples into the requirement and the check",
			rows: intoTheNodeTuples,
			sql: insert + `select case when n % 2 = 0 then 'block' else 'lens' end, 'ARM/r' || n,
				case when n % 2 = 0 then 'mentions' else 'triggered_by' end,
				case when n < 20 then 'requirement' else 'check' end,
				case when n < 20 then '` + armRequirementID + `' else '` + armCheckID + `' end,
				` + at + `, ` + who + `, 8400000 + n, true from generate_series(0, $1::bigint) as n`,
		},
		{
			name: "tuples into other requirements and checks",
			rows: intoOtherNodesTuples,
			sql: insert + `select case when n % 2 = 0 then 'block' else 'lens' end, 'ARM/u' || n,
				case when n % 2 = 0 then 'mentions' else 'triggered_by' end,
				case when n % 3 = 0 then 'check' else 'requirement' end, 'arm-other-' || (n % 400),
				` + at + `, ` + who + `, 8500000 + n, true from generate_series(0, $1::bigint) as n`,
		},
	} {
		tag, err := pool.Exec(ctx, shape.sql, shape.rows-1)
		if err != nil {
			t.Fatalf("seed %s: %v", shape.name, err)
		}
		if tag.RowsAffected() != int64(shape.rows) {
			t.Fatalf("seed %s appended %d rows, want %d", shape.name, tag.RowsAffected(), shape.rows)
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the synchronous commit: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{`set local synchronous_commit = on`, `create temporary table log_flush () on commit drop`} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit synchronously: %v", err)
	}
	testwait.Until(t, "every page of graph_tuples all-visible", func() (int, bool) {
		if err := testdb.ExecSetupMaintenance(ctx, pool, `vacuum (freeze) graph_tuples`); err != nil {
			t.Fatalf("vacuum graph_tuples: %v", err)
		}
		var pages, visible int
		if err := pool.QueryRow(ctx, `select relpages, relallvisible from pg_class where oid = 'graph_tuples'::regclass`).Scan(&pages, &visible); err != nil {
			t.Fatalf("read the visibility of graph_tuples: %v", err)
		}
		return pages - visible, pages > 0 && pages == visible
	})
	if err := testdb.ExecSetupMaintenance(ctx, pool, `analyze graph_tuples`); err != nil {
		t.Fatalf("analyze graph_tuples: %v", err)
	}
}

func requirementCheckArmIntoOneNode(t *testing.T, toKind string) string {
	t.Helper()
	at := slices.IndexFunc(laterGraphTuplesIndexes, func(index laterGraphTuplesIndex) bool {
		return index.name == requirementCheckInIndex
	})
	if at < 0 {
		t.Fatalf("laterGraphTuplesIndexes admits no %s", requirementCheckInIndex)
	}
	test, found := strings.CutPrefix(laterGraphTuplesIndexes[at].predicate, "to_kind in ('check', 'requirement') or ")
	if !found {
		t.Fatalf("the predicate of %s does not open with the tuples into a requirement or a check: %s", requirementCheckInIndex, laterGraphTuplesIndexes[at].predicate)
	}
	return `select * from (
		select distinct on (tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_kind, tuple.from_id)
		       tuple.from_kind, tuple.from_id, tuple.kind, tuple.to_kind, tuple.to_id,
		       tuple.at as created_at, tuple.legacy_source_seq as source_seq, tuple.asserted
		from graph_tuples tuple
		where ` + test + `
		order by tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_kind, tuple.from_id, tuple.seq desc
	) spec where spec.to_kind = ` + quoted(toKind) + ` and spec.to_id = ` + refsInboundID
}

func tupleRowsExamined(t *testing.T, plan json.RawMessage) float64 {
	t.Helper()
	var node struct {
		Relation    string            `json:"Relation Name"`
		ActualRows  float64           `json:"Actual Rows"`
		ActualLoops float64           `json:"Actual Loops"`
		Filtered    float64           `json:"Rows Removed by Filter"`
		Rechecked   float64           `json:"Rows Removed by Index Recheck"`
		Plans       []json.RawMessage `json:"Plans"`
	}
	if err := json.Unmarshal(plan, &node); err != nil {
		t.Fatalf("decode plan node: %v", err)
	}
	var rows float64
	if node.Relation == "graph_tuples" {
		rows = (node.ActualRows + node.Filtered + node.Rechecked) * node.ActualLoops
	}
	for _, child := range node.Plans {
		rows += tupleRowsExamined(t, child)
	}
	return rows
}

func indexSearches(t *testing.T, plan json.RawMessage) float64 {
	t.Helper()
	var node struct {
		Searches    float64           `json:"Index Searches"`
		ActualLoops float64           `json:"Actual Loops"`
		Plans       []json.RawMessage `json:"Plans"`
	}
	if err := json.Unmarshal(plan, &node); err != nil {
		t.Fatalf("decode plan node: %v", err)
	}
	searches := node.Searches * node.ActualLoops
	for _, child := range node.Plans {
		searches += indexSearches(t, child)
	}
	return searches
}

func armPlan(t *testing.T, plan json.RawMessage, alias, text string) json.RawMessage {
	t.Helper()
	if alias == "" {
		return plan
	}
	if found := findArm(t, plan, alias); found != nil {
		return found
	}
	t.Fatalf("the plan holds no subquery scan on %s:\n%s", alias, text)
	return nil
}

func findArm(t *testing.T, plan json.RawMessage, alias string) json.RawMessage {
	t.Helper()
	var node struct {
		NodeType string            `json:"Node Type"`
		Alias    string            `json:"Alias"`
		Plans    []json.RawMessage `json:"Plans"`
	}
	if err := json.Unmarshal(plan, &node); err != nil {
		t.Fatalf("decode plan node: %v", err)
	}
	if node.NodeType == "Subquery Scan" && node.Alias == alias {
		return plan
	}
	for _, child := range node.Plans {
		if found := findArm(t, child, alias); found != nil {
			return found
		}
	}
	return nil
}

func heapFetches(t *testing.T, plan json.RawMessage) float64 {
	t.Helper()
	var node struct {
		Fetches float64           `json:"Heap Fetches"`
		Plans   []json.RawMessage `json:"Plans"`
	}
	if err := json.Unmarshal(plan, &node); err != nil {
		t.Fatalf("decode plan node: %v", err)
	}
	fetched := node.Fetches
	for _, child := range node.Plans {
		fetched += heapFetches(t, child)
	}
	return fetched
}
