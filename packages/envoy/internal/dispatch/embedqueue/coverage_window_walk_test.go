package embedqueue

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// changeWatch runs before once before the next change statement a step sends. Find statements
// have only scalar arguments; change statements take the keys to change as an array. It records
// those keys and the real changed counts returned by changes that retain vectors.
type changeWatch struct {
	querier
	before  func()
	changes [][]string
	changed []int64
}

func (w *changeWatch) changing(args []any) bool {
	for _, arg := range args {
		if keys, ok := arg.([]string); ok {
			w.changes = append(w.changes, keys)
			if w.before != nil {
				before := w.before
				w.before = nil
				before()
			}
			return true
		}
	}
	return false
}

func (w *changeWatch) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	w.changing(args)
	return w.querier.Exec(ctx, sql, args...)
}

func (w *changeWatch) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	changing := w.changing(args)
	row := w.querier.QueryRow(ctx, sql, args...)
	if changing {
		return watchedChange{Row: row, watch: w}
	}
	return row
}

// SendBatch sees a change sent under the server's bound (runBounded), a batch whose statement
// takes the keys, as Exec and QueryRow see one sent alone.
func (w *changeWatch) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return w.send(ctx, w.querier, batch)
}

// Begin watches the batches of a transaction a change under a lock bound is sent in
// (runBoundTransaction) as SendBatch watches one sent alone.
func (w *changeWatch) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := w.querier.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return watchedTx{Tx: tx, watch: w}, nil
}

func (w *changeWatch) send(ctx context.Context, to interface {
	SendBatch(context.Context, *pgx.Batch) pgx.BatchResults
}, batch *pgx.Batch) pgx.BatchResults {
	changing := false
	for _, query := range batch.QueuedQueries {
		changing = w.changing(query.Arguments) || changing
	}
	results := to.SendBatch(ctx, batch)
	if changing {
		return watchedResults{BatchResults: results, watch: w}
	}
	return results
}

type watchedTx struct {
	pgx.Tx
	watch *changeWatch
}

func (t watchedTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return t.watch.send(ctx, t.Tx, batch)
}

type watchedResults struct {
	pgx.BatchResults
	watch *changeWatch
}

func (r watchedResults) QueryRow() pgx.Row {
	return watchedChange{Row: r.BatchResults.QueryRow(), watch: r.watch}
}

type watchedChange struct {
	pgx.Row
	watch *changeWatch
}

func (r watchedChange) Scan(dest ...any) error {
	if err := r.Row.Scan(dest...); err != nil {
		return err
	}
	r.watch.changed = append(r.watch.changed, *dest[0].(*int64))
	return nil
}

// A step's walk goes on past windows that owe nothing to the work after them: over windows of two
// keys, the first three hold only rows the step leaves as they are, and the row after them is
// changed. The identity step drops the one vector another identity made, after six of the
// configured identity's; the insert step gives a row to the one issue that has none, after six that
// have theirs.
func TestAStepWalksPastWindowsThatOweNothingToTheWorkAfterThem(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for n := 1; n <= 7; n++ {
		key := fmt.Sprintf("WALK-%d", n)
		seedIssue(t, database, "WALK", key, "Issue "+key+" of the walk")
		identity := configuredIdentity
		if n == 7 {
			identity = foreignIdentity
		}
		embedRowAs(t, database.Pool, issueKind, key, identity)
	}
	first, err := dropForeignVectors.read(ctx, database.Pool, []any{issueKind, configuredIdentity}, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.examined != 2 || first.reached == nil || *first.reached != "WALK-2" || len(first.keys) != 0 {
		t.Fatalf("the first window is %+v, want two examined keys through WALK-2 and no work", first)
	}
	after := "WALK-6"
	last, err := dropForeignVectors.read(ctx, database.Pool, []any{issueKind, configuredIdentity}, 2, &after)
	if err != nil {
		t.Fatal(err)
	}
	if last.examined != 1 || !slices.Equal(last.keys, []string{"WALK-7"}) {
		t.Fatalf("the late window is %+v, want one examined key and WALK-7's work", last)
	}
	var dropped int64
	if err := (coverStep{&dropped, dropForeignVectors, []any{issueKind, configuredIdentity}, 2}).run(ctx, Deps{Store: database}, issueKind); err != nil {
		t.Fatalf("drop the vectors another identity made: %v", err)
	}
	if dropped != 1 {
		t.Fatalf("the walk dropped %d vectors, want WALK-7's alone", dropped)
	}
	var vectors, foreign int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) filter (where embedding is not null), count(*) filter (where embedding is not null and model is distinct from $1)
		from embeddings where kind = 'issue' and id like 'WALK-%'`, configuredIdentity).Scan(&vectors, &foreign); err != nil {
		t.Fatal(err)
	}
	if vectors != 6 || foreign != 0 {
		t.Fatalf("after the walk %d WALK rows hold a vector and %d of them another identity's, want the configured identity's six alone", vectors, foreign)
	}

	withTableTriggersOff(t, database, "issues", func(q querier) {
		mustExec(t, q, `insert into issues (key, project_key, number, title, created_by, rank)
			values ('WALK-8', 'WALK', 8, 'An issue written with its trigger off', '{"kind":"user","id":"alice"}', 'A')`)
	})
	missing, err := insertMissingIssues.read(ctx, database.Pool, []any{issueKind}, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if missing.examined != 2 || missing.reached == nil || *missing.reached != "WALK-2" || len(missing.keys) != 0 {
		t.Fatalf("the insert's first window is %+v, want two examined keys through WALK-2 and no work", missing)
	}
	var added int64
	if err := (coverStep{&added, insertMissingIssues, []any{issueKind}, 2}).run(ctx, Deps{Store: database}, issueKind); err != nil {
		t.Fatalf("insert the missing issue rows: %v", err)
	}
	if added != 1 {
		t.Fatalf("the walk added %d issue rows, want WALK-8's alone", added)
	}
	var text string
	if err := database.Pool.QueryRow(ctx, `select text_snapshot from embeddings where kind = 'issue' and id = 'WALK-8'`).Scan(&text); err != nil {
		t.Fatalf("read WALK-8's row: %v", err)
	}
	if !strings.Contains(text, "written with its trigger off") {
		t.Fatalf("WALK-8's row holds %q, want its issue's text", text)
	}
}

// The repair writes a stale row only where the row still holds the content_hash its find read:
// a write of embeddings_enqueue that lands between the find and the change (a title write writes
// none to a row holding a vector, so the test makes it as the function's callers do), and leaves
// the row holding a text that is neither the one the find read nor the issue's current one (the
// title changed again after it with the trigger off), is kept, and the repair counts nothing. The
// next pass's repair finds the row stale at that write's hash and points it at the current text.
func TestARepairKeepsATriggersWriteThatLandsBetweenItsFindAndItsChange(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedIssue(t, database, "RCAS", "RCAS-1", "The title its trigger saw")
	embedRowAs(t, database.Pool, issueKind, "RCAS-1", configuredIdentity)
	var originalVector string
	if err := database.Pool.QueryRow(ctx, `select embedding::text from embeddings where kind = 'issue' and id = 'RCAS-1'`).Scan(&originalVector); err != nil {
		t.Fatal(err)
	}
	restoreTitle := func(title string) {
		withTableTriggersOff(t, database, "issues", func(q querier) {
			mustExec(t, q, `update issues set title = $1 where key = 'RCAS-1'`, title)
		})
	}
	restoreTitle("A title restored with its trigger off")
	watch := &changeWatch{querier: database.Pool, before: func() {
		mustExec(t, database.Pool, `update issues set title = 'A title its trigger wrote meanwhile' where key = 'RCAS-1'`)
		mustExec(t, database.Pool, `select embeddings_enqueue('issue', key, issue_embedding_text(title, issue_embedding_spec(key))) from issues where key = 'RCAS-1'`)
		restoreTitle("A title restored again after the trigger's write")
	}}
	var repaired int64
	if err := (coverStep{&repaired, repairStaleIssues, []any{issueKind}, coverageStatementRows}).walk(ctx, watch, func() {}, issueKind); err != nil {
		t.Fatalf("repair: %v", err)
	}
	if len(watch.changes) != 1 || !slices.Equal(watch.changes[0], []string{"RCAS-1"}) {
		t.Fatalf("the repair's changes were given %v, want RCAS-1 once: its find did not read the row stale", watch.changes)
	}
	if repaired != 0 {
		t.Fatalf("the repair counted %d rows, want none: it wrote over the trigger's write", repaired)
	}
	text := func() string {
		t.Helper()
		var text string
		if err := database.Pool.QueryRow(ctx, `select text_snapshot from embeddings where kind = 'issue' and id = 'RCAS-1'`).Scan(&text); err != nil {
			t.Fatal(err)
		}
		return text
	}
	if got := text(); !strings.Contains(got, "its trigger wrote meanwhile") {
		t.Fatalf("RCAS-1's row holds %q, want the text the trigger wrote", got)
	}
	if again := repairOnce(t, database); again != 1 {
		t.Fatalf("the next repair repaired %d rows, want RCAS-1's", again)
	}
	if got := text(); !strings.Contains(got, "restored again after the trigger's write") {
		t.Fatalf("after the next repair RCAS-1's row holds %q, want its issue's current text", got)
	}
	var retainedVector string
	if err := database.Pool.QueryRow(ctx, `select embedding::text from embeddings where kind = 'issue' and id = 'RCAS-1'`).Scan(&retainedVector); err != nil {
		t.Fatal(err)
	}
	if retainedVector != originalVector {
		t.Fatal("repairing the text changed the retained vector before the queue embedded the new text")
	}
}

// Six dead rows acquire vectors after the re-admission's find. Its change must weigh the locked
// rows, not the find's snapshot: every statement may rewrite at most one row holding a vector.
// All six rows become alive with their vectors and models intact.
func TestAReadmissionKeepsItsRowsVectorsWithinTheHNSWInsertBoundOfAStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for n := 1; n <= 6; n++ {
		key := fmt.Sprintf("READ-%d", n)
		seedIssue(t, database, "READ", key, "Issue "+key+" dead under another identity")
		updateRow(t, database.Pool, issueKind, key, `dead = true, confirmed_failures = 10, attempt_count = 12, dead_model = $3`, foreignIdentity)
	}
	watch := &changeWatch{querier: database.Pool, before: func() {
		// All six rows acquire a vector after find read them. Weighing that earlier snapshot
		// would now write twelve HNSW entries in one statement.
		for n := 1; n <= 6; n++ {
			embedRowAs(t, database.Pool, issueKind, fmt.Sprintf("READ-%d", n), configuredIdentity)
		}
	}}
	var readmitted int64
	if err := (coverStep{&readmitted, readmitForeignDead, []any{issueKind, configuredIdentity}, coverageStatementRows}).walk(ctx, watch, func() {}, issueKind); err != nil {
		t.Fatalf("re-admit: %v", err)
	}
	if readmitted != 6 {
		t.Fatalf("the walk re-admitted %d rows, want all six", readmitted)
	}
	var changed int64
	for _, n := range watch.changed {
		if n > 1 {
			t.Errorf("one statement changed %d vector-holding issue rows, want at most one", n)
		}
		changed += n
	}
	if changed != 6 {
		t.Errorf("the change statements reported %d rows in all (%v), want the six once each", changed, watch.changed)
	}
	var alive, kept int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) filter (where not dead and dead_model is null),
		       count(*) filter (where embedding is not null and model = $1)
		from embeddings where kind = 'issue' and id like 'READ-%'`, configuredIdentity).Scan(&alive, &kept); err != nil {
		t.Fatal(err)
	}
	if alive != 6 || kept != 6 {
		t.Fatalf("after the re-admission %d READ rows are alive and %d hold the configured identity's vector, want 6 and 6", alive, kept)
	}
}

// A re-admission of dead rows of a kind with one HNSW index, each holding a vector, changes one of
// them a statement, as it does a kind with two: the bound is one row holding a vector, whatever its
// kind weighs.
func TestAReadmissionOfAOneIndexKindChangesOneRowHoldingAVectorAStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const kind = "document_block"
	mustExec(t, database.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_hash,
			dead, dead_model, confirmed_failures, attempt_count)
		select $1, 'RONE/' || n || '#b1', 'A window dead under another identity ' || n, 'hash-' || n, $2::vector, $3,
		       'earlier-hash-' || n, true, $4, 10, 12
		from generate_series(1, 6) n`, kind, embed.Literal(oneVector()), configuredIdentity, foreignIdentity)
	watch := &changeWatch{querier: database.Pool}
	var readmitted int64
	if err := (coverStep{&readmitted, readmitForeignDead, []any{kind, configuredIdentity}, coverageStatementRows}).walk(ctx, watch, func() {}, kind); err != nil {
		t.Fatalf("re-admit: %v", err)
	}
	if readmitted != 6 || len(watch.changed) != 6 {
		t.Fatalf("the walk re-admitted %d rows in %d statements (%v), want all six, one a statement", readmitted, len(watch.changed), watch.changed)
	}
	for _, n := range watch.changed {
		if n != 1 {
			t.Errorf("one statement changed %d vector-holding %s rows, want one", n, kind)
		}
	}
	var alive, kept int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) filter (where not dead and dead_model is null),
		       count(*) filter (where embedding is not null and model = $2)
		from embeddings where kind = $1 and id like 'RONE/%'`, kind, configuredIdentity).Scan(&alive, &kept); err != nil {
		t.Fatal(err)
	}
	if alive != 6 || kept != 6 {
		t.Fatalf("after the re-admission %d RONE rows are alive and %d hold their vector, want 6 and 6", alive, kept)
	}
}

// Three stale issue rows gain vectors from a worker whose transaction holds their row locks when
// the repair's change reaches them, after the repair's find weighed them as holding none. The
// change waits for none of them: its 1 ms lock try refuses it, so it writes none of the three
// vector-holding rows, nine HNSW inserts its budget never weighed, and the walk logs each key's
// refusal and goes on rather than fail the pass. Once the worker commits, the next repair weighs
// the vectors and repairs the rows within the bound, and each keeps the worker's vector.
func TestARepairLeavesARowThatGainsAVectorDuringItsChangeToTheNextRepair(t *testing.T) {
	// Not parallel: it reads the refusal lines through the default logger (logtest.SetDefault).
	database := storetest.Open(t)
	ctx := context.Background()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	keys := []string{"RVEC-1", "RVEC-2", "RVEC-3"}
	for _, key := range keys {
		seedIssue(t, database, "RVEC", key, "The title "+key+"'s trigger saw")
	}
	withTableTriggersOff(t, database, "issues", func(q querier) {
		mustExec(t, q, `update issues set title = 'Restored: ' || title where project_key = 'RVEC'`)
	})
	var worker pgx.Tx
	watch := &changeWatch{querier: database.Pool, before: func() {
		var err error
		if worker, err = database.Pool.Begin(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = worker.Rollback(context.Background()) })
		for _, key := range keys {
			embedRowAs(t, worker, issueKind, key, configuredIdentity)
		}
	}}
	var repaired int64
	if err := (coverStep{&repaired, repairStaleIssues, []any{issueKind}, coverageStatementRows}).walk(ctx, watch, func() {}, issueKind); err != nil {
		t.Fatalf("repair: %v", err)
	}
	if repaired != 0 {
		t.Fatalf("the repair wrote %d rows a worker was giving vectors (%v), want none", repaired, watch.changed)
	}
	var refused []string
	for _, record := range passRecords(records, slog.LevelInfo, store.MeaningVectorOwnerBusy) {
		if attrs := attrsOf(record); attrs["site"].String() == "coverage" {
			refused = append(refused, attrs["owner"].String())
		}
	}
	if want := []string{"issue/RVEC-1", "issue/RVEC-2", "issue/RVEC-3"}; !slices.Equal(refused, want) {
		t.Fatalf("the repair logged refusals for %v, want %v", refused, want)
	}
	if err := worker.Commit(ctx); err != nil {
		t.Fatalf("the worker's commit: %v", err)
	}
	next := &changeWatch{querier: database.Pool}
	if err := (coverStep{&repaired, repairStaleIssues, []any{issueKind}, coverageStatementRows}).walk(ctx, next, func() {}, issueKind); err != nil {
		t.Fatalf("the next repair: %v", err)
	}
	for _, n := range next.changed {
		if n > 1 {
			t.Errorf("one statement repaired %d vector-holding issue rows, want at most one", n)
		}
	}
	if repaired != int64(len(keys)) {
		t.Fatalf("the next repair repaired %d rows (%v), want the three", repaired, next.changed)
	}
	var current, kept int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) filter (where e.text_snapshot like '%Restored: The title %'),
		       count(*) filter (where e.embedding is not null and e.model = $1)
		from embeddings e where e.kind = 'issue' and e.id like 'RVEC-%'`, configuredIdentity).Scan(&current, &kept); err != nil {
		t.Fatal(err)
	}
	if current != len(keys) || kept != len(keys) {
		t.Fatalf("after the next repair %d RVEC rows hold their issue's text and %d the worker's vector, want 3 and 3", current, kept)
	}
}

// The source recorder and dead-empty settler must also advance across clean windows. A source
// change and an empty dead row after six clean issues are each processed once; clean windows
// neither increment the change count nor wake the scan loop.
func TestTheSourceRecorderAndEmptySettlerAdvanceAcrossCleanWindows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for n := 1; n <= 7; n++ {
		key := fmt.Sprintf("LATE-%d", n)
		seedIssue(t, database, "LATE", key, "Issue "+key)
	}
	recordOnce(t, database)
	mustExec(t, database.Pool, `update issues set title = 'A new source at the end' where key = 'LATE-7'`)
	window, err := recordIssueSources.read(ctx, database.Pool, nil, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if window.examined != 2 || window.reached == nil || *window.reached != "LATE-2" || len(window.keys) != 0 {
		t.Fatalf("the recorder's first window is %+v, want two examined keys through LATE-2 and no work", window)
	}
	var recorded int64
	if err := (coverStep{&recorded, recordIssueSources, nil, 2}).run(ctx, Deps{Store: database}, issueKind); err != nil {
		t.Fatal(err)
	}
	if recorded != 1 || !sourceMatches(t, database, "LATE-7") {
		t.Fatalf("the recorder changed %d sources; LATE-7 must be the one current source recorded", recorded)
	}

	embedRowAs(t, database.Pool, issueKind, "LATE-7", configuredIdentity)
	updateRow(t, database.Pool, issueKind, "LATE-7", `text_snapshot = '  ', dead = true, dead_model = $3`, foreignIdentity)
	window, err = settleDeadNothingToEmbed.read(ctx, database.Pool, []any{issueKind}, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if window.examined != 2 || window.reached == nil || *window.reached != "LATE-2" || len(window.keys) != 0 {
		t.Fatalf("the settler's first window is %+v, want two examined keys through LATE-2 and no work", window)
	}
	var settled int64
	wakes := 0
	if err := (coverStep{&settled, settleDeadNothingToEmbed, []any{issueKind, configuredIdentity}, 2}).walk(ctx, database.Pool, func() { wakes++ }, issueKind); err != nil {
		t.Fatal(err)
	}
	if settled != 1 || wakes != 1 {
		t.Fatalf("the settler changed %d rows and woke the scan %d times, want LATE-7 once", settled, wakes)
	}
	var done bool
	if err := database.Pool.QueryRow(ctx, `
		select not dead and embedding is null and embedded_hash = content_hash and model = $1
		from embeddings where kind = 'issue' and id = 'LATE-7'`, configuredIdentity).Scan(&done); err != nil {
		t.Fatal(err)
	}
	if !done {
		t.Fatal("the late empty row was not settled at its current hash without a vector")
	}
}

// A row locked by a worker is left for the next pass, not retried in a loop and not allowed to
// hide later work. This remains true with one-key windows whose first candidate is locked.
func TestAWindowLeavesLockedRowsForTheNextPassAndProcessesLaterKeys(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for n := 1; n <= 2; n++ {
		key := fmt.Sprintf("SKIP-%d", n)
		seedIssue(t, database, "SKIP", key, "Issue "+key)
		updateRow(t, database.Pool, issueKind, key, `dead = true, dead_model = $3`, foreignIdentity)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select id from embeddings where kind = 'issue' and id = 'SKIP-1' for update`); err != nil {
		t.Fatal(err)
	}
	var changed int64
	step := coverStep{&changed, readmitForeignDead, []any{issueKind, configuredIdentity}, 1}
	if err := step.run(ctx, Deps{Store: database}, issueKind); err != nil {
		t.Fatal(err)
	}
	var firstDead, secondDead bool
	if err := database.Pool.QueryRow(ctx, `
		select (select dead from embeddings where kind = 'issue' and id = 'SKIP-1'),
		       (select dead from embeddings where kind = 'issue' and id = 'SKIP-2')`).Scan(&firstDead, &secondDead); err != nil {
		t.Fatal(err)
	}
	if changed != 1 || !firstDead || secondDead {
		t.Fatalf("changed %d rows; locked row dead=%t, later row dead=%t; want 1, true, false", changed, firstDead, secondDead)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	changed = 0
	if err := step.run(ctx, Deps{Store: database}, issueKind); err != nil {
		t.Fatal(err)
	}
	if changed != 1 {
		t.Fatalf("the next pass changed %d rows, want the previously locked row once", changed)
	}
}

// Embedding ids are text primary keys, with no non-empty constraint. The first one-key window
// must include an empty id, and the next must advance past it rather than treating it as a new
// walk's initial cursor.
func TestACoverageWalkIncludesAnEmptyPrimaryKeyOnlyOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	mustExec(t, database.Pool, `
		insert into embeddings (kind, id, text_snapshot, content_hash, dead, dead_model)
		select 'document_block', id, 'text', 'hash', true, $1
		from unnest(array['', 'next-key']) as ids(id)`, foreignIdentity)
	var changed int64
	if err := (coverStep{&changed, readmitForeignDead, []any{"document_block", configuredIdentity}, 1}).run(ctx, Deps{Store: database}, "document_block"); err != nil {
		t.Fatal(err)
	}
	if changed != 2 {
		t.Fatalf("the walk re-admitted %d rows, want both the empty key and next-key once", changed)
	}
}
