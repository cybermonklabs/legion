package refs

// legion: tool - prints the plans and times of the reference-excerpt statements against the texts they replaced, one side a run (EXPLAIN (ANALYZE, BUFFERS) on one connection, the median of runs 2 to 12 with that run's plan, no bound): the before side on a cmd/dispatch-seed database at the base schema, which holds no reference_excerpt_freshness, and the after side once this build's migrations have added that table; scripts/excerpt-writes.sh runs it on both, for the author of a change to those statements; run with DISPATCH_BENCH_DATABASE_URL=<seeded database> go test -count=1 -v -timeout 2h -run '^$' -bench '^BenchmarkExcerptStatementPlans$' -benchtime 1x ./internal/dispatch/refs/

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// BenchmarkExcerptStatementPlans prints the plans of the excerpt statements dispatch://INFRA-7790
// changes, on the seeded measurement database DISPATCH_BENCH_DATABASE_URL names (benchtime): each
// under EXPLAIN (ANALYZE, BUFFERS), its median of runs 2 to 12 with that run's plan, and no bound.
// It skips without the variable: a tool, whose command is the file's tool line, and no CI step
// passes -bench. The change's statements read reference_excerpt_freshness, a table its migration
// adds, so no one schema holds both sides, and each row is one side alone (benchtime.Before,
// After): the side the database's schema holds, read from
// to_regclass('reference_excerpt_freshness') on the runner's connection.
// scripts/excerpt-writes.sh runs it twice on one database: at the base commit's schema, and again
// once the head's server has migrated it.
//
//   - Without the table, the database is at the base schema, and the rows are the before side:
//     main's MarkStaleExcerpts, its one update over every mention holding an excerpt, as
//     mainMarkStaleExcerpts sends it (recorded and not run here: benchtime's explain rolls back the
//     update it measures), and main's StoredExcerpts of the most cited issue (mainStoredExcerpts).
//   - With it, the rows are the after side: MarkStaleExcerpts' list of the documents its walk
//     owes, from the walk's start (staleExcerptsWalkStart) and staleExcerptsBatch documents at most
//     (staleExcerptDocumentsQuery); its mark of the document citing the most cited issue that
//     holds the most mention rows (markStaleDocumentStatement); and this build's StoredExcerpts of
//     the most cited issue.
//
// The most cited issue is the issue target with the most artifact mention rows of refs, read from
// the database and logged with that count. Each StoredExcerpts statement is the one the function
// sends for it, recorded with its arguments (statementRecorder), as somebody who proves no author
// (model.Actor{}) reads it, the reader every other measurement of this package binds
// VisibilityArg(model.Actor{}) for. Every row, and each subject's line, carries
// "reference excerpts: ", so one grep reads them out of a run's log.
func BenchmarkExcerptStatementPlans(b *testing.B) {
	excerptStatementPlans(b)
}

// excerptStatementPlans is BenchmarkExcerptStatementPlans' body: each row is a sub-benchmark of its
// own (benchtime.Runner.Before, After), named as it is reported. It times statements under EXPLAIN
// (ANALYZE, BUFFERS), and a reading taken beside another test's work is that test's reading too.
func excerptStatementPlans(t testing.TB) {
	runner := benchtime.Open(t, os.Getenv(benchtime.DatabaseURLEnv))
	ctx := context.Background()
	var freshness bool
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
		marked := &execRecorder{}
		if _, err := mainMarkStaleExcerpts(ctx, marked); err != nil {
			t.Fatalf("record main's MarkStaleExcerpts: %v", err)
		}
		if len(marked.statements) != 1 {
			t.Fatalf("main's MarkStaleExcerpts sent %d statements; the row measures its one", len(marked.statements))
		}
		runner.Before(t, "reference excerpts: main's MarkStaleExcerpts, its one update over every mention",
			benchtime.Statement{SQL: marked.statements[0].sql, Args: marked.statements[0].args})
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
	runner.After(t, "reference excerpts: StoredExcerpts of the most cited issue",
		storedExcerptsRead(t, runner, "StoredExcerpts", StoredExcerpts, issue))
}

// storedExcerptsRead is the statement read, StoredExcerpts or main's, sends for the mentions of the
// issue key as somebody who proves no author reads them, recorded as it sent it, text and
// arguments. The read runs once on the runner's connection, which only reads.
func storedExcerptsRead(t testing.TB, runner *benchtime.Runner, name string,
	read func(context.Context, Queryer, model.Actor, string, string) (map[string]model.GraphExcerpt, error), issue string,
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
