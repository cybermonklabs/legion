package graphcensus

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type plantedCopies struct {
	goes  []int64
	stays map[string]KeptCopies
}

func (p plantedCopies) counts() CopyCounts {
	return CopyCounts{graphstore.AttributeProject: int64(len(p.goes) / 2), graphstore.AttributeVisibility: int64(len(p.goes) / 2)}
}

func blockOfCase(name string) string {
	return fmt.Sprintf("COP-1/case-%02d#b", slices.IndexFunc(copyCases(), func(c copyCase) bool { return c.name == name }))
}

func plantCopies(t *testing.T, database *store.Store) plantedCopies {
	t.Helper()
	planted := plantedCopies{stays: map[string]KeptCopies{}}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	node := func(kind, id string) {
		exec(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			values ($1, $2, $1, 'project', 'live', '{}', '2026-12-01 12:00:00+00', '{"kind":"user","id":"alice"}', 0, 'COP')`, kind, id)
	}
	row := func(fromKind, fromID, kind string, row valueRow) int64 {
		var seq int64
		if err := database.Pool.QueryRow(t.Context(), `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, $3, 'value', $4, $5, '{"kind":"user","id":"alice"}', $6, $7) returning seq
		`, fromKind, fromID, kind, row.value, row.at, row.event, row.asserted).Scan(&seq); err != nil {
			t.Fatalf("plant the %s of %s/%s: %v", kind, fromKind, fromID, err)
		}
		return seq
	}
	exec(`insert into projects (key, name, default_assignee) values ('COP', 'Copies', 'alice')`)
	for index, c := range copyCases() {
		if c.top != 0 {
			continue
		}
		document := fmt.Sprintf("COP-1/case-%02d", index)
		block := blockOfCase(c.name)
		if !c.noNode {
			node(graphstore.KindArtifact, document)
		}
		node(refs.BlockNodeKind, block)
		row(refs.BlockNodeKind, block, graphstore.AttributeState, valueRow{at: c.block[0].at, event: c.block[0].event, value: graphstore.StateLive, asserted: true})
		for _, kind := range copiedKinds {
			type write struct {
				ofBlock bool
				valueRow
			}
			var writes []write
			for _, stated := range c.document {
				writes = append(writes, write{false, stated})
			}
			for _, copied := range c.block {
				writes = append(writes, write{true, copied})
			}
			slices.SortFunc(writes, func(a, b write) int { return int(a.seq - b.seq) })
			seqs := map[int64]int64{}
			for _, w := range writes {
				if w.ofBlock {
					seqs[w.seq] = row(refs.BlockNodeKind, block, kind, w.valueRow)
				} else {
					row(graphstore.KindArtifact, document, kind, w.valueRow)
				}
			}
			for _, going := range c.goes {
				planted.goes = append(planted.goes, seqs[going])
			}
			for _, reason := range c.stays {
				kept, held := planted.stays[reason]
				if !held {
					kept = KeptCopies{Rows: CopyCounts{}, Example: block}
				}
				kept.Rows[kind]++
				planted.stays[reason] = kept
			}
		}
	}
	for _, other := range []struct{ kind, id string }{
		{refs.BlockNodeKind, "COP-1/case-0#b"},
		{refs.BlockNodeKind, "COP-1/case-00"},
		{refs.BlockNodeKind, "0b0b7a52-6d3f-4c57-9d5b-0c6a3e6f7a10#b"},
		{"finding", "COP-1/case-00#b/f"},
		{graphstore.KindCheck, "COP-1/case-00#c"},
	} {
		node(other.kind, other.id)
		for _, kind := range copiedKinds {
			row(other.kind, other.id, kind, copyCases()[0].block[0])
			if other.kind == refs.BlockNodeKind {
				kept := planted.stays[staysNoDocument]
				kept.Rows[kind]++
				kept.Example = min(kept.Example, other.id)
				planted.stays[staysNoDocument] = kept
			}
		}
	}
	exec(`insert into key_fills (table_name, started_at, done_at) values ('graph_tuples', now(), now())
		on conflict (table_name) do update set started_at = excluded.started_at, done_at = excluded.done_at`)
	return planted
}

func unwatched(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		changed, err := tx.Exec(t.Context(), statement, args...)
		if err == nil && changed.RowsAffected() == 0 {
			err = errors.New("it changed no row")
		}
		return err
	}); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func connectCopies(t *testing.T, database *store.Store) *pgx.Conn {
	t.Helper()
	conn, err := store.Connect(t.Context(), database.Pool.Config().ConnString(), "envoy-dispatch graph-copies")
	if err != nil {
		t.Fatalf("connect a run over the copies: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func connectTraced(t *testing.T, database *store.Store, tracer pgx.QueryTracer) *pgx.Conn {
	t.Helper()
	config, err := pgx.ParseConfig(database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	config.Tracer = tracer
	conn, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("connect the run: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// A run sleeps between two batches, so what stands in for the sleep happens between them.
type betweenBatches struct {
	clock.Clock
	do func(context.Context) error
}

func (c betweenBatches) Sleep(ctx context.Context, _ time.Duration) error { return c.do(ctx) }

func copiesRunOf(t *testing.T, database *store.Store) *CopiesRun {
	t.Helper()
	run := NewCopiesRun(connectCopies(t, database), clock.Real(), nil)
	run.rows = 3
	return run
}

func everyRow(t *testing.T, database *store.Store) map[string][]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select c.relname::text from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'r' and c.relname <> 'graph_copies_run' order by 1`)
	if err != nil {
		t.Fatalf("read the tables: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the tables: %v", err)
	}
	held := map[string][]string{}
	for _, table := range tables {
		rows, err := database.Pool.Query(t.Context(), `select t::text from `+pgx.Identifier{"public", table}.Sanitize()+` t order by 1`)
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		if held[table], err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
	}
	return held
}

func requireCopiesReport(t *testing.T, what string, report CopiesReport, planted plantedCopies) {
	t.Helper()
	if !maps.Equal(report.Goes, planted.counts()) {
		t.Errorf("%s: the rows that go are %v, want %v", what, report.Goes, planted.counts())
	}
	for reason, want := range planted.stays {
		if got := report.Stays[reason]; !maps.Equal(got.Rows, want.Rows) || got.Example != want.Example {
			t.Errorf("%s: %s keeps %+v, want %+v", what, reason, got, want)
		}
	}
	if len(report.Stays) != len(planted.stays) {
		t.Errorf("%s: rows stay for the reasons %v, want %v", what, slices.Sorted(maps.Keys(report.Stays)), slices.Sorted(maps.Keys(planted.stays)))
	}
}

func TestARunDeletesTheCopiesOfADocumentsBlocksAndNothingElse(t *testing.T) {
	t.Parallel()
	for _, keys := range []struct{ name, ofCopy, ofDocument string }{
		{"no row with stored keys", "null", "null"},
		{"each row with stored keys", "'COP'", "'COP'"},
		{"copies with stored keys, their documents' rows without", "'COP'", "null"},
		{"copies without stored keys, their documents' rows with them", "null", "'COP'"},
	} {
		t.Run(keys.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			planted := plantCopies(t, database)
			unwatched(t, database, `update graph_tuples set project_key = case from_kind when 'block' then `+keys.ofCopy+` else `+keys.ofDocument+` end`)
			requireOnlyTheCopiesGo(t, database, planted)
		})
	}
}

func requireOnlyTheCopiesGo(t *testing.T, database *store.Store, planted plantedCopies) {
	t.Helper()
	before := everyRow(t, database)
	const census = "block_visibility_project"
	differences := censusKind(t, storeCensusOf(t, database), census)

	report, err := copiesRunOf(t, database).Report(t.Context())
	if err != nil {
		t.Fatalf("judge the copies: %v", err)
	}
	requireCopiesReport(t, "the run that only reports", report, planted)
	if after := everyRow(t, database); !maps.EqualFunc(before, after, slices.Equal) {
		t.Fatal("the run that only reports changed a row")
	}
	var recorded int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_copies_run`).Scan(&recorded); err != nil || recorded != 0 {
		t.Fatalf("the run that only reports left %d records (%v), want none", recorded, err)
	}

	report, err = copiesRunOf(t, database).Delete(t.Context())
	if err != nil {
		t.Fatalf("delete the copies: %v", err)
	}
	requireCopiesReport(t, "the run that deletes", report, planted)
	if report.Sampled == 0 || report.LeftOut != 0 {
		t.Errorf("the run compared %d documents and left out %d, want some and none", report.Sampled, report.LeftOut)
	}
	after := everyRow(t, database)
	for table, rows := range before {
		var gone []string
		held := map[string]bool{}
		for _, row := range after[table] {
			held[row] = true
		}
		for _, row := range rows {
			if !held[row] {
				gone = append(gone, row)
			}
		}
		if len(rows)-len(gone) != len(after[table]) {
			t.Errorf("%s holds a row it did not hold before the run", table)
		}
		var want []string
		if table == "graph_tuples" {
			for _, seq := range planted.goes {
				want = append(want, fmt.Sprintf("(%d,", seq))
			}
		}
		slices.Sort(gone)
		slices.Sort(want)
		if !slices.EqualFunc(gone, want, strings.HasPrefix) {
			t.Errorf("%s lost %v, want the rows %v", table, gone, want)
		}
	}
	if now := censusKind(t, storeCensusOf(t, database), census); now.RowDifferences != differences.RowDifferences || now.NodeDifferences != differences.NodeDifferences {
		t.Errorf("the census finds %+v and %+v after the run, and found %+v and %+v before it",
			now.ReportedRows, now.ReportedNodes, differences.ReportedRows, differences.ReportedNodes)
	}

	report, err = copiesRunOf(t, database).Report(t.Context())
	if err != nil || report.Goes[graphstore.AttributeProject]+report.Goes[graphstore.AttributeVisibility] != 0 {
		t.Errorf("after the run, %v rows would still go (%v), want none", report.Goes, err)
	}
}

func TestAStoppedRunGoesOnToTheSameSums(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	planted := plantCopies(t, database)
	whole, err := copiesRunOf(t, database).Report(t.Context())
	if err != nil {
		t.Fatalf("judge the copies: %v", err)
	}
	seqs := func() []int64 {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), `select seq from graph_tuples order by seq`)
		if err != nil {
			t.Fatalf("read the rows of the log: %v", err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			t.Fatalf("read the rows of the log: %v", err)
		}
		return held
	}
	kept := slices.DeleteFunc(seqs(), func(seq int64) bool { return slices.Contains(planted.goes, seq) })
	stopped := errors.New("stopped between two batches")
	starts := 0
	for ; starts < 100; starts++ {
		run := copiesRunOf(t, database)
		run.clock = betweenBatches{clock.Real(), func(context.Context) error { return stopped }}
		report, err := run.Delete(t.Context())
		if errors.Is(err, stopped) {
			continue
		}
		if err != nil {
			t.Fatalf("start %d: %v", starts, err)
		}
		requireCopiesReport(t, "a run stopped after each batch", report, planted)
		if report.Batches != whole.Batches {
			t.Errorf("the stopped run took %d batches, want %d", report.Batches, whole.Batches)
		}
		if left := seqs(); !slices.Equal(left, kept) {
			t.Errorf("the stopped run left the rows %v, want %v", left, kept)
		}
		break
	}
	if starts < 3 {
		t.Fatalf("the run ended after %d stops, want one after each batch", starts)
	}
}

func firstCopyOf(t *testing.T, database *store.Store, planted plantedCopies) (seq int64, block string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select seq, from_id from graph_tuples where seq = any($1) order by from_id, kind, seq desc limit 1`, planted.goes).Scan(&seq, &block); err != nil {
		t.Fatalf("choose a copy that goes: %v", err)
	}
	return seq, block
}

func TestABatchThatDeletesOtherRowsThanItJudgedIsRolledBack(t *testing.T) {
	t.Parallel()
	for name, deleted := range map[string][]int64{"one row fewer": {1, 2}, "one row more": {1, 2, 3, 4}, "as many rows, one of them another": {1, 2, 4}} {
		if err := sameRows([]int64{1, 2, 3}, deleted); !errors.Is(err, ErrCopiesDiffer) {
			t.Errorf("%s passes: %v", name, err)
		}
	}
	if err := sameRows([]int64{1, 2, 3}, []int64{3, 1, 2}); err != nil {
		t.Errorf("the same rows in another order: %v", err)
	}

	database := storetest.Open(t)
	planted := plantCopies(t, database)
	var seq int64
	if err := database.Pool.QueryRow(t.Context(), `select seq from graph_tuples where seq = any($1) order by from_id desc, kind desc limit 1`, planted.goes).Scan(&seq); err != nil {
		t.Fatalf("choose the last copy that goes: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), fmt.Sprintf(`
		create function keep_one_copy() returns trigger language plpgsql as $$ begin return null; end $$;
		create trigger keep_one_copy before delete on graph_tuples for each row when (old.seq = %d) execute function keep_one_copy()`, seq)); err != nil {
		t.Fatalf("make the database skip one delete: %v", err)
	}
	before := everyRow(t, database)
	missed := func(what string, rows int) copiesRecord {
		t.Helper()
		run := copiesRunOf(t, database)
		run.rows = rows
		report, err := run.Delete(t.Context())
		if !errors.Is(err, ErrCopiesDiffer) || !strings.Contains(err.Error(), fmt.Sprintf("[%d] were not deleted", seq)) {
			t.Errorf("%s, which missed row %d, ends with %v, want an error that names it", what, seq, err)
		}
		record, err := readCopiesRun(t.Context(), database.Pool, "")
		if err != nil {
			t.Fatal(err)
		}
		if report.Batches != record.batches || !maps.Equal(report.Goes, record.deleted) || len(report.Stays) != len(record.kept) {
			t.Errorf("%s reports %+v, want what the committed batches did, %+v", what, report, record)
		}
		return record
	}
	record := missed("the one batch of a run", 1000)
	if after := everyRow(t, database); !maps.EqualFunc(before, after, slices.Equal) {
		t.Error("the batch that missed a row changed the store")
	}
	if record.batches != 0 || record.place != (copyPlace{}) || len(record.deleted) != 0 {
		t.Errorf("the record after the batch that was rolled back is %+v, want the first start's", record)
	}
	if record = missed("a later batch of a run", 3); record.batches == 0 || record.deleted[graphstore.AttributeProject] == 0 {
		t.Fatalf("no batch before the one that was rolled back deleted a row: %+v", record)
	}
	if again := missed("the first batch of a restart", 3); again.batches != record.batches {
		t.Errorf("the restart committed %d batches, want none", again.batches-record.batches)
	}
}

func TestACopyThatChangesAfterItWasJudgedStays(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	planted := plantCopies(t, database)
	seq, _ := firstCopyOf(t, database, planted)
	gate := storetest.NewStatementGate()
	run := NewCopiesRun(connectTraced(t, database, gate), clock.Real(), nil)
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.HasPrefix(data.SQL, "delete from graph_tuples")
	},
		func(context.Context, *pgx.Conn) {
			unwatched(t, database, `update graph_tuples set at = at + interval '1 minute' where seq = $1`, seq)
		})
	report, err := run.Delete(t.Context())
	if !errors.Is(err, ErrCopiesDiffer) || !strings.Contains(err.Error(), fmt.Sprintf("[%d] were not deleted", seq)) || report.Batches != 0 {
		t.Errorf("the batch whose row changed after it was judged ends with %v after %d batches, want an error that names row %d", err, report.Batches, seq)
	}
	var left int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples where seq = any($1)`, planted.goes).Scan(&left); err != nil || left != len(planted.goes) {
		t.Errorf("%d of the %d rows of that batch are left (%v), want all", left, len(planted.goes), err)
	}
}

func TestTheEndOfARunShowsWhatElseChanged(t *testing.T) {
	t.Parallel()
	const olderCopy = `(select min(seq) from graph_tuples where from_kind = 'block' and from_id = $1 and kind = 'project')`
	for _, c := range []struct {
		name    string
		before  string
		after   string
		ended   bool
		change  func(t *testing.T, database *store.Store, planted plantedCopies)
		want    string
		cause   error
		leftOut bool
	}{
		{
			name: "another row of the log lost before a restart",
			change: func(t *testing.T, database *store.Store, _ plantedCopies) {
				unwatched(t, database, `delete from graph_tuples where seq = (select seq from graph_tuples where from_kind = 'block' and kind = 'state' order by from_id limit 1)`)
			},
			want:  "other rows, and graph_tuples holds",
			cause: ErrCopiesDiffer,
		},
		{
			name: "a copy that stays lost after its batch",
			change: func(t *testing.T, database *store.Store, planted plantedCopies) {
				unwatched(t, database, `delete from graph_tuples where from_id = $1 and from_kind = 'block' and kind = 'project'`, planted.stays[staysNoDocument].Example)
			},
			want:  "project rows were kept, and graph_tuples holds",
			cause: ErrCopiesDiffer,
		},
		{
			name:  "a copy that stays lost after a comparison that found no difference",
			ended: true,
			change: func(t *testing.T, database *store.Store, planted plantedCopies) {
				unwatched(t, database, `delete from graph_tuples where from_id = $1 and from_kind = 'block' and kind = 'project'`, planted.stays[staysNoDocument].Example)
			},
			want:  "project rows were kept, and graph_tuples holds",
			cause: ErrCopiesDiffer,
		},
		{
			name: "a copy that goes lost before its batch",
			change: func(t *testing.T, database *store.Store, planted plantedCopies) {
				unwatched(t, database, `delete from graph_tuples where seq = (select seq from graph_tuples where seq = any($1) order by from_id desc limit 1)`, planted.goes)
			},
			want:  "were deleted and",
			cause: ErrCopiesDiffer,
		},
		{
			name: "a document's row of the log changed",
			change: func(t *testing.T, database *store.Store, planted plantedCopies) {
				_, block := firstCopyOf(t, database, planted)
				unwatched(t, database, `update graph_tuples set at = at - interval '1 minute' where from_kind = 'artifact' and from_id = split_part($1, '#', 1) and kind = 'project'`, block)
			},
			want:  "do not read as before the run",
			cause: ErrCopiesDiffer,
		},
		{
			name: "a block's node changed by SQL",
			change: func(t *testing.T, database *store.Store, planted plantedCopies) {
				_, block := firstCopyOf(t, database, planted)
				unwatched(t, database, `update graph_nodes set visibility = 'open' where kind = 'block' and id = $1`, block)
			},
			want:  "do not read as before the run",
			cause: ErrCopiesDiffer,
		},
		{
			name: "the value of an older copy that stays changed",
			change: func(t *testing.T, database *store.Store, _ plantedCopies) {
				unwatched(t, database, `update graph_tuples set to_id = 'Z' where seq = `+olderCopy, blockOfCase(olderCopyStays))
			},
			want:  "stays and is not as the first start saw it",
			cause: ErrCopiesDiffer,
		},
		{
			name: "the time of an older copy that stays changed",
			change: func(t *testing.T, database *store.Store, _ plantedCopies) {
				unwatched(t, database, `update graph_tuples set at = at + interval '1 minute' where seq = `+olderCopy, blockOfCase(olderCopyStays))
			},
			want:  "stays and is not as the first start saw it",
			cause: ErrCopiesDiffer,
		},
		{
			name:  "the document's older row changed after the copies went",
			after: blockOfCase(documentMoved),
			change: func(t *testing.T, database *store.Store, _ plantedCopies) {
				unwatched(t, database, `update graph_tuples set to_id = 'Z' where seq = (
					select min(seq) from graph_tuples where from_kind = 'artifact' and from_id = split_part($1, '#', 1) and kind = 'project')`, blockOfCase(documentMoved))
			},
			want:  "the log no longer gives the project of block " + blockOfCase(documentMoved),
			cause: ErrCopiesDiffer,
		},
		{
			name: "a block's node lost",
			change: func(t *testing.T, database *store.Store, planted plantedCopies) {
				_, block := firstCopyOf(t, database, planted)
				unwatched(t, database, `delete from graph_nodes where kind = 'block' and id = $1`, block)
			},
			want:  "and its blocks, and graph_nodes holds",
			cause: ErrCopiesDiffer,
		},
		{
			name: "every node of a document and its blocks lost",
			change: func(t *testing.T, database *store.Store, planted plantedCopies) {
				_, block := firstCopyOf(t, database, planted)
				unwatched(t, database, `delete from graph_nodes where split_part(id, '#', 1) = split_part($1, '#', 1)`, block)
			},
			want:  "and its blocks, and graph_nodes holds 0",
			cause: ErrCopiesDiffer,
		},
		{
			name:   "no block with a node at the first start",
			before: `delete from graph_nodes where kind = 'block'`,
			want:   "the first start found no document for its sample",
			cause:  ErrNoCopiesCompared,
		},
		{
			name: "a document that the server wrote meanwhile",
			change: func(t *testing.T, database *store.Store, planted plantedCopies) {
				_, block := firstCopyOf(t, database, planted)
				unwatched(t, database, `
					insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
					values ('artifact', split_part($1, '#', 1), 'supertag', 'value', 'spec', now(), '{"kind":"user","id":"alice"}', 99)`, block)
			},
			leftOut: true,
		},
		{
			name: "a project that other people may read now",
			change: func(t *testing.T, database *store.Store, _ plantedCopies) {
				unwatched(t, database, `insert into project_access (project_key, principal_kind, principal, added_by) values ('COP', 'person', 'bob', '{"kind":"user","id":"alice"}')`)
			},
			want:    "changed since the first start",
			cause:   ErrNoCopiesCompared,
			leftOut: true,
		},
		{
			name: "a project that other people may read now, and a row of the log lost",
			change: func(t *testing.T, database *store.Store, _ plantedCopies) {
				unwatched(t, database, `insert into project_access (project_key, principal_kind, principal, added_by) values ('COP', 'person', 'bob', '{"kind":"user","id":"alice"}')`)
				unwatched(t, database, `delete from graph_tuples where seq = (select seq from graph_tuples where from_kind = 'block' and kind = 'state' order by from_id limit 1)`)
			},
			want:    "other rows, and graph_tuples holds",
			cause:   ErrNoCopiesCompared,
			leftOut: true,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			planted := plantCopies(t, database)
			if c.before != "" {
				unwatched(t, database, c.before)
			}
			stopped := errors.New("stopped between two batches")
			run := copiesRunOf(t, database)
			run.rows = 1
			run.clock = betweenBatches{clock.Real(), func(ctx context.Context) error {
				var left bool
				if err := database.Pool.QueryRow(ctx, `
					select exists (select from graph_tuples where from_kind = 'block' and from_id = $1 and kind <> 'state')`, c.after).Scan(&left); err != nil || left {
					return err
				}
				return stopped
			}}
			if c.ended {
				run.clock, stopped = clock.Real(), nil
			}
			if _, err := run.Delete(t.Context()); !errors.Is(err, stopped) {
				t.Fatalf("the first start ends with %v, want %v", err, stopped)
			}
			if c.change != nil {
				c.change(t, database, planted)
			}
			report, err := copiesRunOf(t, database).Delete(t.Context())
			if !errors.Is(err, c.cause) || (err != nil && !strings.Contains(err.Error(), c.want)) {
				t.Errorf("the restarted run ends with %v, want %v that says %q", err, c.cause, c.want)
			}
			if c.leftOut != (report.LeftOut > 0) || (report.LeftOut == report.Sampled) != errors.Is(c.cause, ErrNoCopiesCompared) {
				t.Errorf("the restarted run left out %d of %d documents", report.LeftOut, report.Sampled)
			}
			var compared bool
			if err := database.Pool.QueryRow(t.Context(), `select compared_at is not null from graph_copies_run`).Scan(&compared); err != nil || compared != (c.cause == nil) {
				t.Errorf("the record says that the run compared the store and found no difference: %v (%v), want %v", compared, err, c.cause == nil)
			}
		})
	}
}

type refusedStatement func(sql string) bool

func (refuses refusedStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !refuses(data.SQL) {
		return ctx
	}
	refused, cancel := context.WithCancel(ctx)
	cancel()
	return refused
}

func (refusedStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestARunThatCannotCompareReportsItsCommittedBatches(t *testing.T) {
	t.Parallel()
	const comparison, record = "begin isolation level repeatable read", "from graph_copies_run"
	for _, c := range []struct {
		name    string
		restart bool
		refuses func() refusedStatement
		known   bool
	}{
		{
			name:  "the comparison cannot begin",
			known: true,
			refuses: func() refusedStatement {
				begun := 0
				return func(sql string) bool {
					if strings.HasPrefix(sql, comparison) {
						begun++
					}
					return begun == 2
				}
			},
		},
		{
			name:  "the comparison cannot read the record",
			known: true,
			refuses: func() refusedStatement {
				begun := 0
				return func(sql string) bool {
					if strings.HasPrefix(sql, comparison) {
						begun++
					}
					return begun == 2 && strings.Contains(sql, record)
				}
			},
		},
		{
			name:    "a restart cannot read the record",
			restart: true,
			refuses: func() refusedStatement {
				return func(sql string) bool { return strings.Contains(sql, record) }
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			planted := plantCopies(t, database)
			if c.restart {
				if _, err := copiesRunOf(t, database).Delete(t.Context()); err != nil {
					t.Fatalf("the first start: %v", err)
				}
			}
			run := NewCopiesRun(connectTraced(t, database, c.refuses()), clock.Real(), nil)
			run.rows = 3
			report, err := run.Delete(t.Context())
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("the run whose statement is refused ends with %v, want that refusal", err)
			}
			if !c.known {
				if report.Goes != nil || report.Batches != 0 {
					t.Errorf("a run that read no record reports %+v, want no counts", report)
				}
				return
			}
			requireCopiesReport(t, "the run without a comparison", report, planted)
			if held, err := readCopiesRun(t.Context(), database.Pool, ""); err != nil || !held.walked || report.Batches != held.batches {
				t.Errorf("the run reports %d batches, and its record holds %d, all of them done: %v (%v)", report.Batches, held.batches, held.walked, err)
			}
		})
	}
}

func TestARowWrittenWhileARunGoesKeepsItsBlocksRows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	planted := plantCopies(t, database)
	var block string
	if err := database.Pool.QueryRow(t.Context(), `select max(from_id) from graph_tuples where seq = any($1)`, planted.goes).Scan(&block); err != nil {
		t.Fatalf("choose the last block whose copies go: %v", err)
	}
	var held int64
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples where from_kind = 'block' and from_id = $1 and kind = 'project'`, block).Scan(&held); err != nil {
		t.Fatalf("count the block's rows: %v", err)
	}
	run := copiesRunOf(t, database)
	wrote := false
	run.clock = betweenBatches{clock.Real(), func(ctx context.Context) error {
		if wrote {
			return nil
		}
		wrote = true
		for kind, id := range map[string]string{"artifact": strings.TrimSuffix(block, "#b"), "block": block} {
			if _, err := database.Pool.Exec(ctx, `
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ($1, $2, 'project', 'value', 'NEW', now(), '{"kind":"user","id":"alice"}', 99)`, kind, id); err != nil {
				return err
			}
		}
		return nil
	}}
	report, err := run.Delete(t.Context())
	if err != nil {
		t.Fatalf("delete the copies beside a write: %v", err)
	}
	if kept := report.Stays[staysWrittenSince]; kept.Rows[graphstore.AttributeProject] != held || kept.Example != block {
		t.Errorf("the block written meanwhile keeps %+v, want its %d project rows", kept, held)
	}
	var left int64
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples where from_kind = 'block' and from_id = $1 and kind = 'project'`, block).Scan(&left); err != nil || left != held+1 {
		t.Errorf("the block written meanwhile holds %d project rows (%v), want %d", left, err, held+1)
	}
	after, err := copiesRunOf(t, database).Report(t.Context())
	if err != nil {
		t.Fatalf("judge the copies after the run: %v", err)
	}
	requireCopiesReport(t, "a report after the run", after, plantedCopies{stays: report.Stays})
	if after.RunStart.IsZero() {
		t.Error("the report after the run does not say that it judges the rows up to the run's start")
	}
}

func TestTheFirstStartWaitsForTheWritesBesideIt(t *testing.T) {
	t.Parallel()
	const openWrite, laterWrite, writeDuringTheWait = 97, 98, 99
	write := func(ctx context.Context, q store.Queryer, event int) error {
		var seq int64
		return q.QueryRow(ctx, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('artifact', 'COP-1/case-00', 'supertag', 'value', 'spec ' || $1::bigint, now(), '{"kind":"user","id":"alice"}', $1) returning seq`, event).Scan(&seq)
	}
	begin := func(t *testing.T, database *store.Store, statement string) pgx.Tx {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin a write: %v", err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if _, err := tx.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		return tx
	}
	for _, c := range []struct {
		name string
		open func(t *testing.T, database *store.Store) (end func() error)
	}{
		{"a transaction older than the last one that ended", func(t *testing.T, database *store.Store) func() error {
			writer := begin(t, database, `select pg_current_xact_id()`)
			if err := errors.Join(write(t.Context(), writer, openWrite), write(t.Context(), database.Pool, laterWrite)); err != nil {
				t.Fatal(err)
			}
			return func() error { return writer.Commit(context.Background()) }
		}},
		{"a transaction younger than the last one that ended", func(t *testing.T, database *store.Store) func() error {
			older, writer := begin(t, database, `select pg_current_xact_id()`), begin(t, database, `select pg_current_xact_id()`)
			if err := errors.Join(write(t.Context(), writer, openWrite), write(t.Context(), older, laterWrite), older.Commit(t.Context())); err != nil {
				t.Fatal(err)
			}
			return func() error { return writer.Commit(context.Background()) }
		}},
		{"a transaction whose row has its seq before the transaction has an id", func(t *testing.T, database *store.Store) func() error {
			if _, err := database.Pool.Exec(t.Context(), fmt.Sprintf(`
				create function hold_the_open_write() returns trigger language plpgsql as $$ begin
					if new.source_event = %d then perform pg_advisory_xact_lock(1); end if;
					return new;
				end $$;
				create trigger hold_the_open_write before insert on graph_tuples for each row execute function hold_the_open_write()`, openWrite)); err != nil {
				t.Fatalf("hold a write between its seq and its row: %v", err)
			}
			holder := begin(t, database, `select pg_advisory_xact_lock(1)`)
			written := make(chan error, 1)
			go func() { written <- write(context.Background(), database.Pool, openWrite) }()
			storetest.WaitForLockWaiters(t, holder, 1)
			if err := write(t.Context(), database.Pool, laterWrite); err != nil {
				t.Fatal(err)
			}
			return func() error { return errors.Join(holder.Rollback(context.Background()), <-written) }
		}},
		{"a transaction that ends while a later one goes on", func(t *testing.T, database *store.Store) func() error {
			writer, later := begin(t, database, `select pg_current_xact_id()`), begin(t, database, `select pg_current_xact_id()`)
			if err := write(t.Context(), writer, openWrite); err != nil {
				t.Fatal(err)
			}
			return func() error {
				return errors.Join(write(context.Background(), later, writeDuringTheWait), writer.Commit(context.Background()))
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			planted := plantCopies(t, database)
			waits := &committingClock{Clock: clock.Real(), commit: c.open(t, database)}
			run := copiesRunOf(t, database)
			run.clock = waits
			report, err := run.Delete(t.Context())
			if err != nil {
				t.Fatalf("a run that starts beside a write: %v", err)
			}
			requireCopiesReport(t, "a run that starts beside a write", report, planted)
			if !waits.committed {
				t.Error("the first start did not wait for the write beside it")
			}
		})
	}
}

type committingClock struct {
	clock.Clock
	commit    func() error
	committed bool
}

func (c *committingClock) Sleep(ctx context.Context, d time.Duration) error {
	if d == copyWritersPoll {
		if c.committed {
			return errors.New("the first start waits on after each write that it found open has ended")
		}
		c.committed = true
		if err := c.commit(); err != nil {
			return err
		}
	}
	return c.Clock.Sleep(ctx, d)
}

func TestARunDeletesNothingWhileTheKeyFillCouldMeetIt(t *testing.T) {
	t.Parallel()
	const (
		notRecorded = `delete from key_fills where table_name = 'graph_tuples'; `
		notBegun    = notRecorded + `insert into key_fills (table_name) values ('graph_tuples'); `
		begun       = notRecorded + `insert into key_fills (table_name, started_at) values ('graph_tuples', now()); `
		ended       = notRecorded + `insert into key_fills (table_name, started_at, done_at) values ('graph_tuples', now(), now()); `
		paused      = `update key_fill_control set paused = true`
		running     = `update key_fill_control set paused = false`
	)
	for _, state := range []struct {
		name, statements string
		deletes          bool
	}{
		{"paused, graph_tuples not recorded", notRecorded + paused, true},
		{"paused, graph_tuples not begun", notBegun + paused, true},
		{"paused, graph_tuples begun", begun + paused, false},
		{"paused, graph_tuples ended", ended + paused, true},
		{"not paused, graph_tuples not recorded", notRecorded + running, false},
		{"not paused, graph_tuples not begun", notBegun + running, false},
		{"not paused, graph_tuples begun", begun + running, false},
		{"not paused, graph_tuples ended", ended + running, true},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			planted := plantCopies(t, database)
			if _, err := database.Pool.Exec(t.Context(), state.statements); err != nil {
				t.Fatalf("set the key fill's state: %v", err)
			}
			before := everyRow(t, database)
			report, err := copiesRunOf(t, database).Delete(t.Context())
			if state.deletes {
				if err != nil {
					t.Fatalf("the run ends with %v, want it to delete", err)
				}
				requireCopiesReport(t, state.name, report, planted)
				return
			}
			if !errors.Is(err, ErrKeyFillHoldsCopies) {
				t.Errorf("the run ends with %v, want %v", err, ErrKeyFillHoldsCopies)
			}
			if after := everyRow(t, database); !maps.EqualFunc(before, after, slices.Equal) {
				t.Error("the run that the key fill holds back changed the store")
			}
		})
	}
	for name, change := range map[string]string{"a fill that begins between two batches": begun, "a pause that ends between two batches": running} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			planted := plantCopies(t, database)
			if _, err := database.Pool.Exec(t.Context(), notBegun+paused); err != nil {
				t.Fatalf("pause the key fill before it has begun: %v", err)
			}
			run := copiesRunOf(t, database)
			run.clock = betweenBatches{clock.Real(), func(ctx context.Context) error {
				_, err := database.Pool.Exec(ctx, change)
				return err
			}}
			report, err := run.Delete(t.Context())
			if !errors.Is(err, ErrKeyFillHoldsCopies) || report.Batches != 1 {
				t.Fatalf("the run ends after %d batches with %v, want %v after the first", report.Batches, err, ErrKeyFillHoldsCopies)
			}
			if _, err := database.Pool.Exec(t.Context(), ended); err != nil {
				t.Fatalf("end the fill: %v", err)
			}
			report, err = copiesRunOf(t, database).Delete(t.Context())
			if err != nil {
				t.Fatalf("the run started again once the fill has ended: %v", err)
			}
			requireCopiesReport(t, "the run started again once the fill has ended", report, planted)
		})
	}
}

func TestABatchReadsNoMoreOfTheLogThanItsRows(t *testing.T) {
	t.Parallel()
	const documents, blocks, batch = 40, 250, 1000
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('COP', 'Copies', 'alice')`,
		fmt.Sprintf(`
			with node as (
				select 'artifact' as kind, 'COP-' || document || '/spec' as id from generate_series(1, %d) document
				union all
				select 'block', 'COP-' || document || '/spec#b' || block from generate_series(1, %d) document, generate_series(1, %d) block
			), made as (
				insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
				select kind, id, kind, 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0, 'COP' from node
			)
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select node.kind, node.id, stated.kind, 'value', stated.value, now(), '{"kind":"user","id":"alice"}', 0
			from node cross join (values ('project', 'COP'), ('visibility', 'project'), ('state', 'live')) stated (kind, value)`, documents, documents, blocks),
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed the log: %v", err)
		}
	}
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `analyze graph_tuples, graph_nodes`); err != nil {
		t.Fatalf("analyze the log: %v", err)
	}
	run := copiesRunOf(t, database)
	run.rows = batch
	var sent []explaintest.Statement
	var held int
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		recorded := &explaintest.RecordedTx{Tx: tx}
		if err := boundCopyBatch(t.Context(), recorded); err != nil {
			return err
		}
		groups, last, err := run.nextCopies(t.Context(), recorded, copyPlace{"COP-20/spec#b1", graphstore.AttributeProject})
		if err != nil {
			return err
		}
		if last || len(groups) != batch {
			t.Errorf("the batch holds %d blocks' rows and is the last: %v, want %d and more to come", len(groups), last, batch)
		}
		held = len(groups)
		report := CopiesReport{Goes: CopyCounts{}, Stays: map[string]KeptCopies{}}
		goes, err := report.judge(t.Context(), recorded, groups, math.MaxInt64)
		if len(goes) != held {
			t.Errorf("%d of the batch's %d rows go, want each", len(goes), held)
		}
		sent = recorded.Sent
		return err
	}); err != nil {
		t.Fatalf("read one batch: %v", err)
	}
	keys := explaintest.NewIndexKeys(database.Pool)
	read := 0
	for _, statement := range sent[1:] {
		if !strings.Contains(statement.SQL, "graph_tuples") {
			continue
		}
		read++
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainAfter(t, t.Context(), database.Pool, sent[:1], statement, mode, "json")
			reads := relationReads(t, keys, plan, "graph_tuples", "graph_tuples_values")
			if len(reads.unprobed) > 0 || len(reads.probed) == 0 || reads.rows > batch+1 {
				t.Errorf("under %s, a batch of %d rows reads %.0f rows of graph_tuples:\n  %s\n%s", mode, batch, reads.rows,
					strings.Join(slices.Concat(reads.unprobed, reads.probed), "\n  "), explaintest.Outline(t, plan))
			}
			if slices.ContainsFunc(explaintest.Nodes(t, plan), func(node explaintest.Node) bool { return strings.Contains(node.Type, "Sort") }) {
				t.Errorf("under %s, a batch sorts what it read:\n%s", mode, explaintest.Outline(t, plan))
			}
		}
	}
	if read != 2 {
		t.Errorf("a batch sent %d statements over graph_tuples, want the blocks' rows and their documents' rows", read)
	}
}
