//go:build testhooks

package refs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MeasureExcerptPlans prints the excerpt statement plans on a seeded database: each under
// EXPLAIN (ANALYZE, BUFFERS), its median of runs 2 to 12 with that run's plan, and no bound,
// except the after side's last row, which runs once. This build's marking reads
// reference_excerpt_freshness, so no one schema holds both sides; each row is one side alone
// (benchtime.Before, After): the side the database's schema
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
//     holds the most mention rows (markStaleDocumentStatement); this build's StoredExcerpts of the
//     most cited issue; and main's MarkStaleExcerpts as the previous build runs it on this schema,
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
// the database and logged with that count. Each StoredExcerpts statement is the one the function
// sends for it, recorded with its arguments (statementRecorder), as somebody who proves no author
// (model.Actor{}) reads it, the reader every other measurement of this package binds
// VisibilityArg(model.Actor{}) for. Every row, and each subject's line, carries
// "reference excerpts: ", so one grep reads them out of a run's log.
//
// --repair-plans selects a separate, modern-schema branch before that
// historical schema selection: the actual generic and ready INSERTs, each with bound values
// and a forced generic plan, and controlled fixtures rolled back after every explanation.
func MeasureExcerptPlans(ctx context.Context, databaseURL string, out io.Writer, repair bool) error {
	runner, err := benchtime.Connect(ctx, databaseURL, out)
	if err != nil {
		return err
	}
	defer runner.Close()
	m := statementMeasurements{ctx: ctx, out: out, runner: runner}
	if repair {
		return m.repairInsertionPlans()
	}
	var freshness bool
	if err := runner.Conn().QueryRow(ctx,
		`select to_regclass('reference_excerpt_freshness') is not null`).Scan(&freshness); err != nil {
		return fmt.Errorf("read whether the database holds reference_excerpt_freshness: %w", err)
	}
	issue, err := m.timingSubject("reference excerpts: the most cited issue", "artifact mention rows", `
		select r.to_id, count(*) from refs r
		where r.to_kind = 'issue' and r.from_kind = 'artifact' and r.kind = 'mentions'
		group by r.to_id order by count(*) desc, r.to_id limit 1`)
	if err != nil {
		return err
	}
	if !freshness {
		m.logf("reference excerpts: the database holds no reference_excerpt_freshness, so it is at the base schema and the rows are the before side")
		mark, err := mainMarkingStatement(ctx)
		if err != nil {
			return err
		}
		first := runner.Before("reference excerpts: main's MarkStaleExcerpts, its one update over every mention", mark)
		stored, err := m.storedExcerptsRead("main's StoredExcerpts", mainStoredExcerpts, issue)
		if err != nil {
			return errors.Join(first, err)
		}
		return errors.Join(first, runner.Before("reference excerpts: main's StoredExcerpts of the most cited issue", stored))
	}

	m.logf("reference excerpts: the database holds reference_excerpt_freshness, so the rows are the after side")
	document, err := m.timingSubject("reference excerpts: the document citing the most cited issue that holds the most mention rows", "mention rows", `
		select r.from_id, (select count(*) from refs m where m.from_kind = 'artifact' and m.from_id = r.from_id and m.kind = 'mentions')
		from refs r
		where r.to_kind = 'issue' and r.to_id = $1 and r.from_kind = 'artifact' and r.kind = 'mentions'
		order by 2 desc, r.from_id limit 1`, issue)
	if err != nil {
		return err
	}
	// MarkStaleExcerpts starts its walk at the nil uuid, which no document has.
	failures := errors.Join(
		runner.After("reference excerpts: MarkStaleExcerpts' list of the documents it owes, from the start of its walk",
			benchtime.Statement{SQL: staleExcerptDocumentsQuery, Args: []any{staleExcerptsWalkStart, staleExcerptsBatch}}),
		runner.After("reference excerpts: MarkStaleExcerpts' mark of the document citing the most cited issue",
			benchtime.Statement{SQL: markStaleDocumentStatement, Args: []any{document}}),
	)
	stored, err := m.storedExcerptsRead("StoredExcerpts", StoredExcerpts, issue)
	if err != nil {
		return errors.Join(failures, err)
	}
	failures = errors.Join(failures, runner.After("reference excerpts: StoredExcerpts of the most cited issue", stored))
	// The predicate of main's MarkStaleExcerpts (mainMarkStaleExcerpts): the mentions its update
	// sets owed.
	var stamped int64
	if err := runner.Conn().QueryRow(ctx, `
		select count(*) from refs r
		where r.from_kind = 'artifact' and r.excerpt_version is not null
		  and r.excerpt_version < (
		    select coalesce(max(v.number), 0) from artifact_versions v where v.artifact_id = r.from_id::uuid
		  )`).Scan(&stamped); err != nil {
		return errors.Join(failures, fmt.Errorf("count the mentions main's MarkStaleExcerpts sets owed: %w", err))
	}
	m.logf("reference excerpts: main's MarkStaleExcerpts at a rollback sets %d artifact mention rows owed, each stamped below its document's latest version", stamped)
	mark, err := mainMarkingStatement(ctx)
	if err != nil {
		return errors.Join(failures, err)
	}
	return errors.Join(failures, runner.AfterOnce("reference excerpts: main's MarkStaleExcerpts at a rollback, over the rows this build left stamped below their document's latest version", mark))
}

// mainMarkingStatement is the one statement main's MarkStaleExcerpts sends, text and arguments,
// recorded by an execRecorder, so nothing runs it here.
func mainMarkingStatement(ctx context.Context) (benchtime.Statement, error) {
	marked := &execRecorder{}
	if _, err := mainMarkStaleExcerpts(ctx, marked); err != nil {
		return benchtime.Statement{}, fmt.Errorf("record main's MarkStaleExcerpts: %w", err)
	}
	if len(marked.statements) != 1 {
		return benchtime.Statement{}, fmt.Errorf("main's MarkStaleExcerpts sent %d statements; the row measures its one", len(marked.statements))
	}
	return benchtime.Statement{SQL: marked.statements[0].sql, Args: marked.statements[0].args}, nil
}

// storedExcerptsRead is the statement read, StoredExcerpts or main's, sends for the mentions of the
// issue key as somebody who proves no author reads them, recorded as it sent it, text and
// arguments. The read runs once on the runner's connection, which only reads.
func (m statementMeasurements) storedExcerptsRead(name string,
	read func(context.Context, store.Queryer, model.Actor, string, string) (map[string]model.GraphExcerpt, error), issue string,
) (benchtime.Statement, error) {
	recorder := &statementRecorder{Queryer: m.runner.Conn()}
	if _, err := read(m.ctx, recorder, model.Actor{}, "issue", issue); err != nil {
		return benchtime.Statement{}, fmt.Errorf("%s: read the excerpts of %s: %w", name, issue, err)
	}
	if len(recorder.statements) != 1 {
		return benchtime.Statement{}, fmt.Errorf("%s sent %d statements; the row measures its one", name, len(recorder.statements))
	}
	return benchtime.Statement{SQL: recorder.statements[0].sql, Args: recorder.statements[0].args}, nil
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
func (m statementMeasurements) repairInsertionPlans() error {
	ctx, conn := m.ctx, m.runner.Conn()
	rows, err := conn.Query(ctx, `select key from issues order by key limit 3`)
	if err != nil {
		return fmt.Errorf("read repair insertion targets: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read repair insertion targets: %w", err)
	}
	if len(ids) != 3 {
		return fmt.Errorf("need three real repair insertion targets; found %v", ids)
	}
	var source string
	if err := conn.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&source); err != nil {
		return fmt.Errorf("make isolated repair insertion source: %w", err)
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
	var failures error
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
			if err := m.repairInsertionPlan(run, source, ids, at); err != nil {
				failures = errors.Join(failures, fmt.Errorf("repair/%s/%s: %w", name, mode, err))
			}
		}
	}
	return failures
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

func (m statementMeasurements) repairInsertionPlan(insertion repairInsertion, source string, ids []string, at time.Time) (result error) {
	name, mode := insertion.names()
	ctx, conn := m.ctx, m.runner.Conn()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin repair insertion fixture: %w", err)
	}
	cleanup := context.WithoutCancel(ctx)
	defer tx.Rollback(cleanup)
	if _, err := tx.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, created_at, source_seq,
		                  excerpt_version, excerpt_block_id, excerpt_text)
		values ('artifact', $1, 'issue', $2, $3, 17, 1, 'held-block', 'Held text.')
	`, source, ids[0], at.Add(-time.Hour)); err != nil {
		return fmt.Errorf("seed repair insertion survivor: %w", err)
	}
	var before string
	if err := tx.QueryRow(ctx, `select to_jsonb(r)::text || r.xmin::text from refs r
		where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2`,
		source, ids[0]).Scan(&before); err != nil {
		return fmt.Errorf("read repair insertion survivor before explanation: %w", err)
	}
	m.logf("reference excerpts: repair %s %s SQL identity (production constant):\n%s\nparameter types: %v\nbound values (as EXECUTE literals): %v",
		name, mode, insertion.statement, insertion.types, insertion.literals)
	explained, arguments := insertion.statement, insertion.args
	if insertion.generic {
		if _, err := tx.Exec(ctx, `set local plan_cache_mode = force_generic_plan`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "prepare excerpt_repair_insert ("+strings.Join(insertion.types, ", ")+") as "+insertion.statement); err != nil {
			return fmt.Errorf("prepare repair insertion: %w", err)
		}
		// PREPARE is session state even after rollback; deallocate after the fixture rolls back,
		// also on a failed assertion or explanation.
		defer func() {
			_ = tx.Rollback(cleanup)
			if _, err := conn.Exec(cleanup, "deallocate excerpt_repair_insert"); err != nil {
				result = errors.Join(result, fmt.Errorf("deallocate repair insertion: %w", err))
			}
		}()
		explained = "execute excerpt_repair_insert (" + strings.Join(insertion.literals, ", ") + ")"
		arguments = nil
	} else if _, err := tx.Exec(ctx, `set local plan_cache_mode = force_custom_plan`); err != nil {
		return err
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, verbose, format json) "+explained, arguments...).Scan(&raw); err != nil {
		return fmt.Errorf("explain repair %s %s: %w", name, mode, err)
	}
	// Keep the whole reply, including trigger work, planning/execution times and buffer totals.
	m.logf("reference excerpts: repair %s %s full EXPLAIN (ANALYZE, BUFFERS):\n%s", name, mode, raw)
	plan, err := readMeasurementPlan(raw)
	if err != nil {
		return err
	}
	report := func(format string, args ...any) {
		result = errors.Join(result, fmt.Errorf(format, args...))
	}
	targetScans := 0
	var unkeyed []string
	plan.walk(func(node *measurementPlan) {
		if node.Type == "Seq Scan" || (node.indexScan() && node.IndexCond == "") {
			unkeyed = append(unkeyed, node.description())
		}
		if node.indexScan() && (node.Relation == "refs" || strings.HasPrefix(node.Index, "refs_")) {
			if !keysExcerptSource(node.IndexCond) {
				report("repair insertion reads refs without its complete source key: %s, condition %q", node.description(), node.IndexCond)
			}
		}
		if node.Type == "Function Scan" && node.Alias == "target" {
			targetScans++
			if node.Loops != 1 || node.Rows != float64(len(ids)) {
				report("repair insertion target work = %.0f loops of %.0f rows, want one bound array of %d", node.Loops, node.Rows, len(ids))
			}
		}
	})
	if len(unkeyed) != 0 {
		report("repair insertion scans a source relation without a key: %v", unkeyed)
	}
	if targetScans != 1 {
		report("repair insertion has %d bound target-array scans, want 1 (no fictitious refs source read is required)", targetScans)
	}
	var after string
	if err := tx.QueryRow(ctx, `select to_jsonb(r)::text || r.xmin::text from refs r
		where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2`,
		source, ids[0]).Scan(&after); err != nil {
		return errors.Join(result, fmt.Errorf("read repair insertion survivor after explanation: %w", err))
	}
	if after != before {
		report("repair insertion rewrote its conflict survivor:\nbefore %s\nafter  %s", before, after)
	}
	var count int
	if err := tx.QueryRow(ctx, `select count(*) from refs where from_kind = 'artifact' and from_id = $1`, source).Scan(&count); err != nil || count != 3 {
		return errors.Join(result, fmt.Errorf("repair insertion left %d targets, want 3: %v", count, err))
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
			return errors.Join(result, err)
		}
		if seq != nil || kind != "mentions" || !created.Equal(at) {
			report("repair new row %s: source_seq=%v kind=%q created_at=%s, want null/mentions/%s", ids[i], seq, kind, created, at)
		}
		if !insertion.ready {
			if version != nil || block != nil || text != nil {
				report("generic insertion initialized an owed row: %v/%v/%v", version, block, text)
			}
		} else if version == nil || *version != 3 {
			report("ready insertion version=%v, want 3", version)
		} else if i == 1 {
			if block == nil || text == nil || *block != "" || *text != "" {
				report("ready insertion lost present empty strings: %v/%v", block, text)
			}
		} else if block != nil || text != nil {
			report("ready insertion turned an absent cut into strings: %v/%v", block, text)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		return errors.Join(result, fmt.Errorf("roll back repair insertion explanation and fixture: %w", err))
	}
	return result
}
