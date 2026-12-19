package refs

import (
	"context"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestExcerptStatementPlans prints the plans of the excerpt statements listed below, on the seeded
// measurement database DISPATCH_BENCH_DATABASE_URL names (benchtime): each under EXPLAIN (ANALYZE,
// BUFFERS), its median of runs 2 to 12 with that run's plan, and no bound, except the after side's
// last row, which runs once. CI never sets the variable, so CI never runs it. This build's marking
// reads reference_excerpt_freshness, a table its migration adds, so no one schema holds both
// sides, and each row is one side alone (benchtime.Before, After): the side the database's schema
// holds, read from to_regclass('reference_excerpt_freshness') on the runner's connection.
// scripts/excerpt-writes.sh runs it twice on one database: at the base commit's schema, and again
// once the head's server has migrated it and written a day of versions.
//
//   - Without the table, the database is at the base schema, and the rows are the before side:
//     main's MarkStaleExcerpts, its one update over every mention holding an excerpt, as
//     mainMarkStaleExcerpts sends it (recorded and not run here: benchtime's explain rolls back the
//     update it measures), and main's StoredExcerpts of the most cited issue (mainStoredExcerpts).
//   - With it, the rows are the after side: MarkStaleExcerpts' list of the documents its walk
//     owes, from the walk's start (staleExcerptsWalkStart) and staleExcerptsBatch documents at most
//     (staleExcerptDocumentsQuery); its mark of the document citing the most cited issue that
//     holds the most mention rows (markStaleDocumentStatement); this build's StoredExcerptsOf of
//     the most cited issue given every document that cites it, as the references list of that
//     issue reads it; and main's MarkStaleExcerpts as the previous build runs it on this schema,
//     at a rollback or at a restart of a pod of that build, over the mentions this build left
//     stamped below their document's latest version, after a line logging how many it sets owed.
//     That last row runs once, in a transaction it rolls back (benchtime.AfterOnce), and after
//     every other row: each rolled-back run of an update leaves a dead row version of every row it
//     set, and with autovacuum off, as the script runs the database, each later run would read a
//     table grown by that many row versions.
//
// It plans no statement that records an excerpt, nor ClearExcerpts, nor the read of ExcerptsMoved.
//
// The most cited issue is the issue target with the most artifact mention rows of refs, read from
// the database and logged with that count. Each excerpt read's statement is the one the function
// sends for it, recorded with its arguments (statementRecorder), as somebody who proves no author
// (model.Actor{}) reads it, the reader every other measurement of this package binds
// VisibilityArg(model.Actor{}) for. Every row, and each subject's line, carries
// "reference excerpts: ", so one grep reads them out of a run's log.
//
// DISPATCH_EXCERPT_REPAIR_PLANS=1 selects a separate, modern-schema branch before that
// historical schema selection: the actual generic and ready INSERTs, each with bound values
// and a forced generic plan, and controlled fixtures rolled back after every explanation.
func TestExcerptStatementPlans(t *testing.T) {
	// Not parallel: it times statements under EXPLAIN (ANALYZE, BUFFERS), and a reading taken
	// beside another test's work is that test's reading too.
	runner := benchtime.Open(t, os.Getenv(benchtime.DatabaseURLEnv))
	ctx := context.Background()
	var freshness bool
	if os.Getenv("DISPATCH_EXCERPT_REPAIR_PLANS") == "1" {
		repairInsertionPlans(t, runner.Conn())
		return
	}
	if err := runner.Conn().QueryRow(ctx,
		`select to_regclass('reference_excerpt_freshness') is not null`).Scan(&freshness); err != nil {
		t.Fatalf("read whether the database holds reference_excerpt_freshness: %v", err)
	}
	issue := timingSubject(t, runner, "reference excerpts: the most cited issue", "artifact mention rows", `
		select r.to_id, count(*) from refs r
		where r.to_kind = 'issue' and r.from_kind = 'artifact' and r.kind = 'mentions'
		group by r.to_id order by count(*) desc, r.to_id limit 1`)

	if !freshness {
		t.Log("reference excerpts: the database holds no reference_excerpt_freshness, so it is at the base schema and the rows are the before side")
		runner.Before(t, "reference excerpts: main's MarkStaleExcerpts, its one update over every mention",
			mainMarkingStatement(t))
		runner.Before(t, "reference excerpts: main's StoredExcerpts of the most cited issue",
			storedExcerptsRead(t, runner, "main's StoredExcerpts", mainStoredExcerpts, issue))
		return
	}

	t.Log("reference excerpts: the database holds reference_excerpt_freshness, so the rows are the after side")
	document := timingSubject(t, runner, "reference excerpts: the document citing the most cited issue that holds the most mention rows", "mention rows", `
		select r.from_id, (select count(*) from refs m where m.from_kind = 'artifact' and m.from_id = r.from_id and m.kind = 'mentions')
		from refs r
		where r.to_kind = 'issue' and r.to_id = $1 and r.from_kind = 'artifact' and r.kind = 'mentions'
		order by 2 desc, r.from_id limit 1`, issue)
	// MarkStaleExcerpts starts its walk at the nil uuid, which no document has.
	runner.After(t, "reference excerpts: MarkStaleExcerpts' list of the documents it owes, from the start of its walk",
		benchtime.Statement{SQL: staleExcerptDocumentsQuery, Args: []any{staleExcerptsWalkStart, staleExcerptsBatch}})
	runner.After(t, "reference excerpts: MarkStaleExcerpts' mark of the document citing the most cited issue",
		benchtime.Statement{SQL: markStaleDocumentStatement, Args: []any{document}})
	citing, err := citingDocuments(ctx, runner.Conn(), "issue", issue)
	if err != nil {
		t.Fatalf("read the documents citing %s: %v", issue, err)
	}
	runner.After(t, "reference excerpts: StoredExcerptsOf of the most cited issue, given every document citing it",
		storedExcerptsRead(t, runner, "StoredExcerptsOf", func(ctx context.Context, q store.Queryer, who model.Actor, toKind, toID string) (map[string]model.GraphExcerpt, error) {
			return StoredExcerptsOf(ctx, q, who, toKind, toID, citing)
		}, issue))
	// The predicate of main's MarkStaleExcerpts (mainMarkStaleExcerpts): the mentions its update
	// sets owed.
	var stamped int64
	if err := runner.Conn().QueryRow(ctx, `
		select count(*) from refs r
		where r.from_kind = 'artifact' and r.excerpt_version is not null
		  and r.excerpt_version < (
		    select coalesce(max(v.number), 0) from artifact_versions v where v.artifact_id = r.from_id::uuid
		  )`).Scan(&stamped); err != nil {
		t.Fatalf("count the mentions main's MarkStaleExcerpts sets owed: %v", err)
	}
	t.Logf("reference excerpts: main's MarkStaleExcerpts at a rollback sets %d artifact mention rows owed, each stamped below its document's latest version", stamped)
	runner.AfterOnce(t, "reference excerpts: main's MarkStaleExcerpts at a rollback, over the rows this build left stamped below their document's latest version",
		mainMarkingStatement(t))
}

// mainMarkingStatement is the one statement main's MarkStaleExcerpts sends, text and arguments,
// recorded by an execRecorder, so nothing runs it here.
func mainMarkingStatement(t *testing.T) benchtime.Statement {
	t.Helper()
	marked := &execRecorder{}
	if _, err := mainMarkStaleExcerpts(context.Background(), marked); err != nil {
		t.Fatalf("record main's MarkStaleExcerpts: %v", err)
	}
	if len(marked.statements) != 1 {
		t.Fatalf("main's MarkStaleExcerpts sent %d statements; the row measures its one", len(marked.statements))
	}
	return benchtime.Statement{SQL: marked.statements[0].sql, Args: marked.statements[0].args}
}

// storedExcerptsRead is the statement read, StoredExcerptsOf or main's, sends for the mentions of
// the issue key as somebody who proves no author reads them, recorded as it sent it, text and
// arguments. The read runs once on the runner's connection, which only reads.
func storedExcerptsRead(t *testing.T, runner *benchtime.Runner, name string,
	read func(context.Context, store.Queryer, model.Actor, string, string) (map[string]model.GraphExcerpt, error), issue string,
) benchtime.Statement {
	t.Helper()
	recorder := &statementRecorder{Queryer: runner.Conn()}
	if _, err := read(context.Background(), recorder, model.Actor{}, "issue", issue); err != nil {
		t.Fatalf("%s: read the excerpts of %s: %v", name, issue, err)
	}
	if len(recorder.statements) != 1 {
		t.Fatalf("%s sent %d statements; the row measures its one", name, len(recorder.statements))
	}
	return benchtime.Statement{SQL: recorder.statements[0].sql, Args: recorder.statements[0].args}
}

// execRecorder is an Execer that records each statement it is sent, text and arguments, and runs
// none: a write a measurement explains in a transaction it rolls back is taken from the function
// that sends it without that function writing anything.
type execRecorder struct {
	statements []recordedStatement
}

func (r *execRecorder) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	r.statements = append(r.statements, recordedStatement{sql: sql, args: args})
	return pgconn.CommandTag{}, nil
}

// repairInsertionPlans measures the production INSERTs themselves, not a second copy of their
// SQL. The arrays have a survivor, a new present-empty cut and a new absent cut. The fixture is
// private to each rolled-back transaction; no document of the seed is rewritten. Each EXECUTE
// literal is written from the value the bound run binds, so both plan modes insert the same rows.
func repairInsertionPlans(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	ctx := context.Background()
	rows, err := conn.Query(ctx, `select key from issues order by key limit 3`)
	if err != nil {
		t.Fatalf("read repair insertion targets: %v", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			t.Fatalf("scan repair insertion target: %v", err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(ids) != 3 {
		t.Fatalf("read three real repair insertion targets: ids=%v, error=%v", ids, err)
	}
	var source string
	if err := conn.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&source); err != nil {
		t.Fatalf("make isolated repair insertion source: %v", err)
	}
	at := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	kinds := []string{"issue", "issue", "issue"}
	blocks := []*string{new("new-survivor-cut"), new(""), nil}
	texts := []*string{new("New survivor text."), new(""), nil}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	array := func(values []string) string {
		parts := make([]string, len(values))
		for i, value := range values {
			parts[i] = quote(value)
		}
		return "array[" + strings.Join(parts, ", ") + "]::text[]"
	}
	// nullableArray is the EXECUTE literal of a nullable text array: SQL null where the bound
	// array holds a nil pointer, the quoted string elsewhere.
	nullableArray := func(values []*string) string {
		parts := make([]string, len(values))
		for i, value := range values {
			parts[i] = "null"
			if value != nil {
				parts[i] = quote(*value)
			}
		}
		return "array[" + strings.Join(parts, ", ") + "]::text[]"
	}
	version := 3
	parameters := []string{"text", "text", "text[]", "text[]", "timestamptz"}
	literals := []string{quote("artifact"), quote(source), array(kinds), array(ids), quote(at.Format(time.RFC3339Nano)) + "::timestamptz"}
	args := []any{"artifact", source, kinds, ids, &at}
	for _, ready := range []bool{false, true} {
		insertion := repairInsertion{statement: insertReferencesStatement, ready: ready, types: parameters, literals: literals, args: args}
		if ready {
			insertion.statement = insertReferencesWithExcerptsStatement
			insertion.types = slices.Concat(parameters, []string{"integer", "text[]", "text[]"})
			insertion.literals = slices.Concat(literals, []string{strconv.Itoa(version) + "::integer",
				nullableArray(blocks), nullableArray(texts)})
			insertion.args = slices.Concat(args, []any{version, blocks, texts})
		}
		for _, generic := range []bool{false, true} {
			run := insertion
			run.generic = generic
			name, mode := run.names()
			t.Run("repair/"+name+"/"+mode, func(t *testing.T) {
				repairInsertionPlan(t, conn, run, source, ids, at)
			})
		}
	}
}

// repairInsertion is one explanation of repairInsertionPlans: the production INSERT, whether it is
// the ready one, whether it runs under a forced generic plan, and its parameters as PREPARE types,
// as EXECUTE literals and as the values the bound run binds.
type repairInsertion struct {
	statement      string
	ready, generic bool
	types          []string
	literals       []string
	args           []any
}

// names is the insertion's name and plan mode, which its subtest and its log lines carry and
// scripts/excerpt-writes.sh looks for.
func (r repairInsertion) names() (name, mode string) {
	name, mode = "generic-insert", "bound"
	if r.ready {
		name = "ready-insert"
	}
	if r.generic {
		mode = "forced-generic"
	}
	return name, mode
}

func repairInsertionPlan(t *testing.T, conn *pgx.Conn, insertion repairInsertion, source string, ids []string, at time.Time) {
	t.Helper()
	name, mode := insertion.names()
	ctx := context.Background()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin repair insertion fixture: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, created_at, source_seq,
		                  excerpt_version, excerpt_block_id, excerpt_text)
		values ('artifact', $1, 'issue', $2, $3, 17, 1, 'held-block', 'Held text.')
	`, source, ids[0], at.Add(-time.Hour)); err != nil {
		t.Fatalf("seed repair insertion survivor: %v", err)
	}
	var before string
	if err := tx.QueryRow(ctx, `select to_jsonb(r)::text || r.xmin::text from refs r
		where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2`,
		source, ids[0]).Scan(&before); err != nil {
		t.Fatalf("read repair insertion survivor before explanation: %v", err)
	}
	t.Logf("reference excerpts: repair %s %s SQL identity (production constant):\n%s\nparameter types: %v\nbound values (as EXECUTE literals): %v",
		name, mode, insertion.statement, insertion.types, insertion.literals)
	explained, arguments := insertion.statement, insertion.args
	if insertion.generic {
		if _, err := tx.Exec(ctx, `set local plan_cache_mode = force_generic_plan`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "prepare excerpt_repair_insert ("+strings.Join(insertion.types, ", ")+") as "+insertion.statement); err != nil {
			t.Fatalf("prepare repair insertion: %v", err)
		}
		// PREPARE is session state even after rollback; deallocate after the fixture rolls back,
		// also on a failed assertion or explanation.
		defer func() {
			_ = tx.Rollback(ctx)
			if _, err := conn.Exec(ctx, "deallocate excerpt_repair_insert"); err != nil {
				t.Errorf("deallocate repair insertion: %v", err)
			}
		}()
		explained = "execute excerpt_repair_insert (" + strings.Join(insertion.literals, ", ") + ")"
		arguments = nil
	} else if _, err := tx.Exec(ctx, `set local plan_cache_mode = force_custom_plan`); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, verbose, format json) "+explained, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain repair %s %s: %v", name, mode, err)
	}
	// Keep the whole reply, including trigger work, planning/execution times and buffer totals.
	t.Logf("reference excerpts: repair %s %s full EXPLAIN (ANALYZE, BUFFERS):\n%s", name, mode, raw)
	plan := explaintest.OnePlan(t, raw)
	if scans := explaintest.ScansWithoutIndexCond(t, plan); len(scans) != 0 {
		t.Errorf("repair insertion scans a source relation without a key: %v", scans)
	}
	for _, scan := range explaintest.IndexScans(t, plan) {
		if scan.Relation == "refs" || strings.HasPrefix(scan.Index, "refs_") {
			if !explaintest.CondNamesFirstKey(scan.Cond, "from_kind") ||
				!explaintest.CondNamesFirstKey(scan.Cond, "from_id") {
				t.Errorf("repair insertion reads refs without its complete source key: %s, condition %q", scan, scan.Cond)
			}
		}
	}
	targetScans := 0
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Type == "Function Scan" && node.Alias == "target" {
			targetScans++
			if node.Loops != 1 || node.Rows != float64(len(ids)) {
				t.Errorf("repair insertion target work = %.0f loops of %.0f rows, want one bound array of %d", node.Loops, node.Rows, len(ids))
			}
		}
	}
	if targetScans != 1 {
		t.Errorf("repair insertion has %d bound target-array scans, want 1 (no fictitious refs source read is required)", targetScans)
	}
	var after string
	if err := tx.QueryRow(ctx, `select to_jsonb(r)::text || r.xmin::text from refs r
		where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2`,
		source, ids[0]).Scan(&after); err != nil {
		t.Fatalf("read repair insertion survivor after explanation: %v", err)
	}
	if after != before {
		t.Errorf("repair insertion rewrote its conflict survivor:\nbefore %s\nafter  %s", before, after)
	}
	var count int
	if err := tx.QueryRow(ctx, `select count(*) from refs where from_kind = 'artifact' and from_id = $1`, source).Scan(&count); err != nil || count != 3 {
		t.Fatalf("repair insertion left %d targets, want 3: %v", count, err)
	}
	for i := 1; i < len(ids); i++ {
		var version *int
		var block, text *string
		var seq *int64
		var kind string
		var created time.Time
		if err := tx.QueryRow(ctx, `select excerpt_version, excerpt_block_id, excerpt_text, source_seq, kind, created_at
			from refs where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2`,
			source, ids[i]).Scan(&version, &block, &text, &seq, &kind, &created); err != nil {
			t.Fatal(err)
		}
		if seq != nil || kind != "mentions" || !created.Equal(at) {
			t.Errorf("repair new row %s: source_seq=%v kind=%q created_at=%s, want null/mentions/%s", ids[i], seq, kind, created, at)
		}
		if !insertion.ready {
			if version != nil || block != nil || text != nil {
				t.Errorf("generic insertion initialized an owed row: %v/%v/%v", version, block, text)
			}
		} else if version == nil || *version != 3 {
			t.Errorf("ready insertion version=%v, want 3", version)
		} else if i == 1 {
			if block == nil || text == nil || *block != "" || *text != "" {
				t.Errorf("ready insertion lost present empty strings: %v/%v", block, text)
			}
		} else if block != nil || text != nil {
			t.Errorf("ready insertion turned an absent cut into strings: %v/%v", block, text)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back repair insertion explanation and fixture: %v", err)
	}
}
