package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// lastRefsOneSourceTrigger is the last of the triggers (20261203001001-20261203001009), which
// are live before the walk that seeds the queue takes its first batch.
const lastRefsOneSourceTrigger = 20261203001009

// readOwedOneSource is every row of refs_one_source_owed, with the enqueued_at it holds.
func readOwedOneSource(t *testing.T, store *Store) map[owedSource]time.Time {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `select kind, id::text, enqueued_at from refs_one_source_owed`)
	if err != nil {
		t.Fatalf("read refs_one_source_owed: %v", err)
	}
	defer rows.Close()
	owed := map[owedSource]time.Time{}
	for rows.Next() {
		var source owedSource
		var at time.Time
		if err := rows.Scan(&source.kind, &source.id, &at); err != nil {
			t.Fatalf("scan refs_one_source_owed: %v", err)
		}
		owed[source] = at
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate refs_one_source_owed: %v", err)
	}
	return owed
}

func assertOwedOneSource(t *testing.T, store *Store, want ...owedSource) map[owedSource]time.Time {
	t.Helper()
	owed := readOwedOneSource(t, store)
	got := map[owedSource]bool{}
	for source := range owed {
		got[source] = true
	}
	wanted := map[owedSource]bool{}
	for _, source := range want {
		wanted[source] = true
	}
	if !reflect.DeepEqual(got, wanted) {
		t.Fatalf("refs_one_source_owed holds %v, want %v", got, wanted)
	}
	return owed
}

// refsOneSourceFixture is one source of every shape the seed's predicate decides on, written by
// raw SQL as a server of the release before the queue writes them - which is what such a write is
// at the database, a row and nothing indexed from it. The first ten are the sources whose edges
// the one-source rule can change; the five after them are the controls the seed must leave alone.
type refsOneSourceFixture struct {
	blockAsk          string
	optionTabAsk      string
	selectedTickAsk   string
	codeSpanComment   string
	fenceComment      string
	tabComment        string
	quoteComment      string
	tildeMessage      string
	tickDocument      string
	askOpenerDocument string

	plainAsk           string
	nullSelectedAsk    string
	plainComment       string
	plainDocument      string
	oldVersionDocument string
}

// owes is each source of the fixture the seed's predicate selects.
func (f refsOneSourceFixture) owes() []owedSource {
	return []owedSource{
		{"ask", f.blockAsk},
		{"ask", f.optionTabAsk},
		{"ask", f.selectedTickAsk},
		{"comment", f.codeSpanComment},
		{"comment", f.fenceComment},
		{"comment", f.tabComment},
		{"comment", f.quoteComment},
		{"message", f.tildeMessage},
		{"artifact", f.tickDocument},
		{"artifact", f.askOpenerDocument},
	}
}

func writeRefsOneSourceFixture(t *testing.T, store *Store) refsOneSourceFixture {
	t.Helper()
	ctx := context.Background()
	seedBlockIndexIssue(t, store)
	document := func(slug string, versions ...string) string {
		t.Helper()
		id := insertReturningID(t, store, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('CORE-1', 'CORE', $1, $1 || '.md', 'doc', '{"kind":"user","id":"alice"}')
			returning id::text`, slug)
		for number, markdown := range versions {
			if _, err := store.Pool.Exec(ctx, `
				insert into artifact_versions (artifact_id, number, markdown) values ($1, $2, $3)
			`, id, number+1, markdown); err != nil {
				t.Fatalf("write version %d of %s: %v", number+1, slug, err)
			}
		}
		return id
	}
	comment := func(body string) string {
		t.Helper()
		return insertReturningID(t, store, `
			insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1)
			returning id::text`, body)
	}
	ask := func(question, options string, answer any) string {
		t.Helper()
		state := "open"
		if answer != nil {
			state = "answered"
		}
		return insertReturningID(t, store, `
			insert into asks (issue_key, author, question, options, answer, state)
			values ('CORE-1', '{"kind":"session","id":"s1"}', $1, $2::jsonb, $3::jsonb, $4)
			returning id::text`, question, options, answer, state)
	}
	fixture := refsOneSourceFixture{
		// An ask a document block holds: this build leaves its question and its options to the
		// block, so the edges an older build wrote from them go, whatever its text says.
		blockAsk: ask("Which way?", `[{"label":"This way"}]`, nil),
		// An ask whose option's description holds a tab, and one whose answer selected a label
		// holding a backtick: options::text spells that tab as the two characters \t, so the
		// seed reads each part as JSON.
		optionTabAsk: ask("Which way?", `[{"label":"This way","description":"a\ttab"}]`, nil),
		selectedTickAsk: ask("Which way?", `[{"label":"Use `+"`CORE-1`"+`"}]`,
			`{"user":"bob","selected":["Use `+"`CORE-1`"+`"],"at":"2026-01-01T00:00:00Z"}`),
		// A key in code stands in a code span, a fence, or a line indented past its containers'
		// markers, a quote's included.
		codeSpanComment: comment("The key " + "`CORE-1`" + " is shown, not written."),
		fenceComment:    comment("Fenced:\n\n```\nCORE-1\n```\n"),
		tabComment:      comment("Indented:\n\n\tCORE-1\n"),
		quoteComment:    comment(">     CORE-1\n"),
		tildeMessage: insertReturningID(t, store, `
			insert into messages (issue_key, author, body) values ('CORE-1', '{"kind":"session","id":"s1"}', $1)
			returning id::text`, "Fenced:\n\n~~~\nCORE-1\n~~~\n"),
		tickDocument: document("spec", "A key in "+"`CORE-1`"+" code.\n"),
		// A document whose latest version holds an ask opener carrying answer=: those words are
		// a copy of the ask's answer, which this build reads as the ask's alone.
		askOpenerDocument: document("decision", ":::ask{#q1 answer=\"Yes\"}\nWhich way?\n:::\n"),

		// The controls: an ask with no block and no marker in any part; an answered ask whose
		// stored selected is JSON null, as an answer written before answers wrote an empty list
		// holds; a plain comment; a document with none of the markers; and a document whose
		// older version alone held a backtick, which the seed does not read.
		plainAsk: ask("Which way?", `[{"label":"This way"}]`, nil),
		nullSelectedAsk: ask("Which way?", `[{"label":"This way"}]`,
			`{"user":"bob","text":"this one","selected":null,"at":"2026-01-01T00:00:00Z"}`),
		plainComment:       comment("Nothing of the kind is written here."),
		plainDocument:      document("notes", "Plain prose, nothing shown.\n"),
		oldVersionDocument: document("history", "An old key in "+"`CORE-1`"+" code.\n", "Plain prose now.\n"),
	}
	if _, err := store.Pool.Exec(ctx, `update asks set block_id = 'q1', block_artifact_id = $2 where id = $1`,
		fixture.blockAsk, fixture.tickDocument); err != nil {
		t.Fatalf("settle the ask's question block: %v", err)
	}
	return fixture
}

// walkTheOneSourceSeed runs the seed's walk until it records itself done, batch sources of one
// kind at a time, as the reference drains' loop runs one call a pass
// (docs.Service.RunRefsFormsReconciliation), and answers how many calls that took.
func walkTheOneSourceSeed(t *testing.T, store *Store, batch int) int {
	t.Helper()
	ctx := context.Background()
	for calls := 1; ; calls++ {
		if calls > 200 {
			t.Fatalf("the walk ran %d batches of %d sources without recording itself done", calls-1, batch)
		}
		done, err := WalkRefsOneSourceSeed(ctx, store.Pool, batch)
		if err != nil {
			t.Fatalf("the walk's batch %d: %v", calls, err)
		}
		if done {
			return calls
		}
	}
}

// restartTheOneSourceSeed puts the walk's cursor back at the start of every kind, which is where
// a database holding text stored before 20261203001010 holds it: a test's schema is made from an
// empty database, over which that migration records the walk done.
func restartTheOneSourceSeed(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), `
		update refs_one_source_seed
		   set comment_id = '00000000-0000-0000-0000-000000000000',
		       ask_id = '00000000-0000-0000-0000-000000000000',
		       message_id = '00000000-0000-0000-0000-000000000000',
		       document_id = '00000000-0000-0000-0000-000000000000',
		       done = false`); err != nil {
		t.Fatalf("put the one-source seed's cursor back at the start: %v", err)
	}
}

// Text stored before this release was indexed by no build that reads a mention's one source, so
// the walk that seeds the queue owes a re-index to every source whose edges that rule can
// change: each ask a document block holds, each document whose latest version holds an ask
// opener carrying an answer, and each comment, ask, issue message and latest document version
// whose text holds a backtick, a run of three tildes, a tab or four spaces in a row, which is
// where a reference written in code stands. A source with none of those, an answered ask whose
// stored `selected` is JSON null, and a document whose older version alone held a marker are
// owed nothing. The migration owes none of them: it records the walk not done, since sources are
// stored, and the walk owes them in committed batches afterwards. The batch here is smaller than
// the fixture, so the walk crosses batches and kinds.
func TestTheOneSourceSeedOwesTheSourcesThisRuleChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	migrateThrough(t, store, migrationBefore(t, 20261203001000))
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeRefsOneSourceFixture(t, store)

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if owed := readOwedOneSource(t, store); len(owed) != 0 {
		t.Fatalf("the migration owed %v, want a migration that owes nothing and reads no source's text", owed)
	}
	switch kind, done, err := RefsOneSourceSeedProgress(ctx, store.Pool); {
	case err != nil:
		t.Fatalf("read the walk's cursor: %v", err)
	case done || kind != "comment":
		t.Fatalf("after the migration the walk reads kind %q and done %v, want it on its first kind over a database holding sources", kind, done)
	}

	if calls := walkTheOneSourceSeed(t, store, 2); calls < 4 {
		t.Fatalf("the walk took %d batches of two sources over a fixture of fifteen, want it to cross batches and kinds", calls)
	}

	assertOwedOneSource(t, store, fixture.owes()...)
	switch kind, done, err := RefsOneSourceSeedProgress(ctx, store.Pool); {
	case err != nil:
		t.Fatalf("read the walk's cursor after it ran: %v", err)
	case !done || kind != "":
		t.Fatalf("after the walk its cursor reads kind %q and done %v, want it done, so a later pass reads that one row alone", kind, done)
	}

	// A database that holds no source has nothing to walk, so the migration records the walk
	// done itself and a new database - CI's, an issue pod's, the one cmd/dispatch-seed writes -
	// owes no walk.
	t.Run("a database holding no source", func(t *testing.T) {
		empty := openEmptyTestStore(t)
		if err := empty.Migrate(ctx); err != nil {
			t.Fatalf("migrate a database holding no source: %v", err)
		}
		switch kind, done, err := RefsOneSourceSeedProgress(ctx, empty.Pool); {
		case err != nil:
			t.Fatalf("read the walk's cursor: %v", err)
		case !done || kind != "":
			t.Fatalf("on a database holding no source the walk reads kind %q and done %v, want the migration's own done", kind, done)
		}
	})
}

// The triggers are live before the walk runs, so a write that lands between them is owed by its
// trigger and keeps the enqueued_at that write gave it: the walk adds the rows it finds missing
// and rewrites none. The comment's row is aged first, so a walk that rewrote it would be read
// here rather than guessed at by comparing two times one second apart.
func TestTheOneSourceSeedKeepsWhatATriggerAlreadyOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	migrateThrough(t, store, lastRefsOneSourceTrigger)
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeRefsOneSourceFixture(t, store)
	owedByTrigger := owedSource{"comment", fixture.codeSpanComment}
	if _, owed := readOwedOneSource(t, store)[owedByTrigger]; !owed {
		t.Fatalf("the triggers owed %v, want the comment among them", readOwedOneSource(t, store))
	}
	past := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := store.Pool.Exec(ctx, `update refs_one_source_owed set enqueued_at = $2 where kind = 'comment' and id = $1`,
		fixture.codeSpanComment, past); err != nil {
		t.Fatalf("age the owed comment: %v", err)
	}

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	walkTheOneSourceSeed(t, store, 2)

	after := readOwedOneSource(t, store)
	for _, source := range fixture.owes() {
		if _, owed := after[source]; !owed {
			t.Fatalf("after the walk the queue holds %v, want %v among them", after, source)
		}
	}
	if at := after[owedByTrigger]; !at.Equal(past) {
		t.Fatalf("the walk moved the comment's enqueued_at to %v, want the trigger's row left at %v", at, past)
	}
}

// The trigger owes a source written after the walk finishes. Another call to the walk
// returns done and leaves the queue as the trigger left it.
func TestTheOneSourceSeedLeavesASourceWrittenAfterItToItsTrigger(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	migrateThrough(t, store, migrationBefore(t, 20261203001000))
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeRefsOneSourceFixture(t, store)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	walkTheOneSourceSeed(t, store, RefsOneSourceSeedBatch)

	written := insertReturningID(t, store, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1)
		returning id::text`, "Written after the walk: `CORE-1`.")

	before := assertOwedOneSource(t, store, append(fixture.owes(), owedSource{"comment", written})...)
	if done, err := WalkRefsOneSourceSeed(ctx, store.Pool, RefsOneSourceSeedBatch); err != nil || !done {
		t.Fatalf("walk after the trigger owes the new comment: done = %v, error = %v, want done and no error", done, err)
	}
	if after := readOwedOneSource(t, store); !reflect.DeepEqual(after, before) {
		t.Fatalf("the finished walk changed the queue: before %v, after %v", before, after)
	}
}

// A returned batch no longer holds the keys it owed. A write of the first comment can commit
// while the walk is still unfinished and the second comment remains unowed.
//
// Negative control: if WalkRefsOneSourceSeed returned without ending the batch transaction,
// the first comment's trigger would wait on the batch's uncommitted key past the test's bound.
func TestTheOneSourceSeedHoldsASeededSourceForOneBatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedCoreWithADefaultAssignee(t, store)
	seedBlockIndexIssue(t, store)
	for _, body := range []string{"One key in `CORE-1` code.", "Another key in `CORE-1` code."} {
		insertReturningID(t, store, `
			insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1)
			returning id::text`, body)
	}
	// The two comments stand for text stored before this release: the queue holds no row for
	// them, and the walk is what owes them.
	if _, err := store.Pool.Exec(ctx, `delete from refs_one_source_owed`); err != nil {
		t.Fatalf("clear what the comments' own triggers owed: %v", err)
	}
	restartTheOneSourceSeed(t, store)
	var first string
	if err := store.Pool.QueryRow(ctx, `select id::text from comments order by id limit 1`).Scan(&first); err != nil {
		t.Fatalf("read the first comment in the walk's order: %v", err)
	}

	if done, err := WalkRefsOneSourceSeed(ctx, store.Pool, 1); err != nil || done {
		t.Fatalf("walk a batch of one comment: done = %v, error = %v, want not done and no error", done, err)
	}
	source := owedSource{"comment", first}
	if _, owed := readOwedOneSource(t, store)[source]; !owed {
		t.Fatal("the returned batch did not commit the first comment's owed row")
	}

	if _, err := store.Pool.Exec(testwait.Context(t), `update comments set body = body || ' Again.' where id = $1::uuid`, first); err != nil {
		t.Fatalf("commit a write of the seeded comment after the batch returned: %v", err)
	}
	assertOwedOneSource(t, store, source)
}

// A batch waits on the writer's pending trigger row, not on the comment itself. The batch
// times out before the writer commits, leaving the cursor and queue unchanged for the retry.
//
// Negative control: without the batch's timeouts it waits for the writer to commit and
// returns no error, so the give-way check fails.
func TestTheOneSourceSeedGivesWayToAWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedCoreWithADefaultAssignee(t, store)
	seedBlockIndexIssue(t, store)
	const insertComment = `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1)
		returning id::text`
	blocked := insertReturningID(t, store, insertComment, "One key in `CORE-1` code.")
	other := insertReturningID(t, store, insertComment, "Another key in `CORE-1` code.")
	if _, err := store.Pool.Exec(ctx, `delete from refs_one_source_owed`); err != nil {
		t.Fatalf("clear what the comments' own triggers owed: %v", err)
	}
	restartTheOneSourceSeed(t, store)
	const cursor = `select s::text from refs_one_source_seed s`
	var before string
	if err := store.Pool.QueryRow(ctx, cursor).Scan(&before); err != nil {
		t.Fatalf("read the seed cursor: %v", err)
	}

	writer, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writer's transaction: %v", err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	if _, err := writer.Exec(ctx, `update comments set body = body || ' Again.' where id = $1::uuid`, blocked); err != nil {
		t.Fatalf("owe the comment through its trigger: %v", err)
	}

	hold, release := context.WithTimeout(ctx, 10*time.Second)
	committed := make(chan struct{})
	var commitErr error
	go func() {
		defer close(committed)
		<-hold.Done()
		commitErr = writer.Commit(ctx)
	}()
	defer func() {
		release()
		<-committed
	}()

	start := time.Now()
	done, err := WalkRefsOneSourceSeed(ctx, store.Pool, 2)
	elapsed := time.Since(start)
	if done || !IsRefsOneSourceSeedGiveWay(err) {
		t.Fatalf("seed batch returned done = %v, error = %v, want not done and a give-way timeout", done, err)
	}
	t.Logf("seed batch gave way to the writer after %v: %v", elapsed, err)
	var after string
	if err := store.Pool.QueryRow(ctx, cursor).Scan(&after); err != nil {
		t.Fatalf("read the seed cursor after the failed batch: %v", err)
	}
	if after != before {
		t.Fatalf("the failed batch moved the cursor from %s to %s", before, after)
	}
	assertOwedOneSource(t, store)

	release()
	<-committed
	if commitErr != nil {
		t.Fatalf("commit the writer's transaction: %v", commitErr)
	}
	assertOwedOneSource(t, store, owedSource{"comment", blocked})
	if done, err := WalkRefsOneSourceSeed(ctx, store.Pool, 2); err != nil || done {
		t.Fatalf("retry the same batch: done = %v, error = %v, want not done and no error", done, err)
	}
	assertOwedOneSource(t, store, owedSource{"comment", blocked}, owedSource{"comment", other})
}

// W2 waits for the seed's first key before the seed moves from waiting on W1 to waiting on W2.
// Without the seed's timeouts, W2's update fails with 40P01. If the seed gives way before a
// wait is observed, the test checks the batch and both writers' results without that wait.
func TestTheOneSourceSeedGivesWayInATwoWriterDeadlock(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	store := openMigratedTestStore(t, latestVersion)
	seedCoreWithADefaultAssignee(t, store)
	seedBlockIndexIssue(t, store)
	const (
		c1 = "00000000-0000-0000-0000-000000000001"
		c2 = "00000000-0000-0000-0000-000000000002"
		c3 = "00000000-0000-0000-0000-000000000003"
	)
	if _, err := store.Pool.Exec(ctx, `
		insert into comments (id, issue_key, author, body)
		select id, 'CORE-1', '{"kind":"user","id":"alice"}', $1
		  from unnest(array[$2::uuid, $3::uuid, $4::uuid]) as ids(id)
	`, "One key in `CORE-1` code.", c1, c2, c3); err != nil {
		t.Fatalf("insert the three comments in the seed's key order: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `delete from refs_one_source_owed`); err != nil {
		t.Fatalf("clear what the comments' own triggers owed: %v", err)
	}
	restartTheOneSourceSeed(t, store)

	const edit = `update comments set body = body || ' Again.' where id = $1::uuid`
	beginWriter := func(name, id string) pgx.Tx {
		t.Helper()
		tx, err := store.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s: %v", name, err)
		}
		t.Cleanup(func() { _ = tx.Rollback(ctx) })
		if _, err := tx.Exec(ctx, edit, id); err != nil {
			t.Fatalf("%s owes comment %s through its trigger: %v", name, id, err)
		}
		return tx
	}
	w1, w2 := beginWriter("W1", c2), beginWriter("W2", c3)
	w1PID, w2PID := InnerConnForTest(w1).PgConn().PID(), InnerConnForTest(w2).PgConn().PID()

	// Use an observer connection separate from the writers and the seed. A zero waiter PID
	// finds the seed by its wait on W1.
	observer, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a lock wait observer: %v", err)
	}
	defer observer.Release()
	type batchResult struct {
		done bool
		err  error
	}
	batch := make(chan batchResult, 1)
	w2Update := make(chan error, 1)
	var result batchResult
	var w2Err error
	var batchReturned, w2Returned bool
	waitForBlocker := func(what string, waiter, blocker uint32) uint32 {
		t.Helper()
		if batchReturned || w2Returned {
			return 0
		}
		return testwait.Until(t, what, func() (uint32, bool) {
			select {
			case result = <-batch:
				batchReturned = true
				return 0, true
			case w2Err = <-w2Update:
				w2Returned = true
				return 0, true
			default:
			}
			var pid uint32
			if err := observer.QueryRow(ctx, `
				select coalesce((select pid from pg_stat_activity
				 where ($1::int = 0 or pid = $1) and `+lockwaittest.Waiting+`
				   and $2 = any(pg_blocking_pids(pid)) limit 1), 0)
			`, waiter, blocker).Scan(&pid); err != nil {
				t.Fatalf("read the lock wait for %s: %v", what, err)
			}
			return pid, pid != 0
		})
	}

	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		done, err := WalkRefsOneSourceSeed(callCtx, store.Pool, 3)
		batch <- batchResult{done, err}
	}()
	batchPID := waitForBlocker("the seed waiting on W1 for c2", 0, w1PID)
	if batchPID == 0 {
		t.Log("seed batch returned before its wait on W1 was observed")
	}

	go func() {
		_, err := w2.Exec(callCtx, edit, c1)
		w2Update <- err
	}()
	defer func() {
		cancel()
		if !w2Returned {
			_ = testwait.Receive(t, "W2's update to return before cleanup", w2Update)
		}
	}()
	if batchPID != 0 {
		waitForBlocker("W2 waiting on the seed for c1", w2PID, batchPID)
	}
	if err := w1.Commit(ctx); err != nil {
		t.Fatalf("commit W1: %v", err)
	}
	if batchPID != 0 {
		waitForBlocker("the seed waiting on W2 for c3", batchPID, w2PID)
	}

	if !w2Returned {
		w2Err = testwait.Receive(t, "W2 to update c1", w2Update)
		w2Returned = true
	}
	if w2Err != nil {
		t.Errorf("W2 update of c1: %v, want no error", w2Err)
	}
	if err := w2.Commit(ctx); err != nil {
		t.Errorf("commit W2: %v, want no error", err)
	}
	if !batchReturned {
		result = testwait.Receive(t, "the seed batch to return", batch)
	}
	if result.done || !IsRefsOneSourceSeedGiveWay(result.err) {
		t.Fatalf("seed batch returned done = %v, error = %v, want not done and a give-way timeout", result.done, result.err)
	}
	t.Logf("seed batch gave way to W2: %v", result.err)

	walkTheOneSourceSeed(t, store, 3)
	assertOwedOneSource(t, store, owedSource{"comment", c1}, owedSource{"comment", c2}, owedSource{"comment", c3})
}

// What a build that predates the one-source rule writes during the roll is owed a re-index by the
// source triggers, on the writes refs_forms_owed's triggers owe it for: a comment, an ask and an
// issue message on insert and on an edit of the text or of the columns that say which document a
// `#id` in it resolves against, an ask on a write of its options or its answer too, which are its
// parts, and on the settlement that gives it a block, and a document version its document. An
// image's version, a direct message, an update of a column the index does not read and an anchor
// refresh owe nothing.
//
// The edit this rule turns on owes its source through these triggers alone: an older build that
// moves an indexed bare key into a code span of the same block writes no edge row - every edge
// writer keeps a standing edge as its row - so no insert into refs or into a block table sees
// that edit, and the write of the source is what owes it.
func TestTheOneSourceTriggersOweEveryWriteOfASource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeRefsGrammarFixture(t, store)
	write := func(what, query string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	drain := func() { t.Helper(); write("drain the queue", `delete from refs_one_source_owed`) }

	document := owedSource{"artifact", fixture.document}
	comment := owedSource{"comment", fixture.comment}
	ask := owedSource{"ask", fixture.ask}
	message := owedSource{"message", fixture.message}
	assertOwedOneSource(t, store, document, comment, ask, message)

	// A column the index does not read owes nothing; an edit of the text owes it again.
	drain()
	write("resolve the comment", `update comments set resolved = true where id = $1`, fixture.comment)
	write("raise the ask's urgency", `update asks set urgency = 'high' where id = $1`, fixture.ask)
	assertOwedOneSource(t, store)
	write("edit the comment", `update comments set body = body || ' See `+"`CORE-1`"+`.' where id = $1`, fixture.comment)
	write("edit the message", `update messages set body = body || ' See CORE-1.' where id = $1`, fixture.message)
	write("edit the direct message", `update messages set body = body || ' See CORE-1.' where id = $1`, fixture.direct)
	write("edit the ask's question", `update asks set question = question || ' See CORE-1.' where id = $1`, fixture.ask)
	assertOwedOneSource(t, store, comment, message, ask)

	// A later write of a row already owed moves its enqueued_at, so a drain that listed the
	// earlier time leaves it owed.
	past := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	write("age the owed comment", `update refs_one_source_owed set enqueued_at = $2 where kind = 'comment' and id = $1`, fixture.comment, past)
	write("edit the comment again", `update comments set body = body || ' Again.' where id = $1`, fixture.comment)
	if at := readOwedOneSource(t, store)[comment]; !at.After(past) {
		t.Fatalf("an edited owed comment kept enqueued_at %v, want it moved past %v", at, past)
	}

	// An ask's options and its answer are parts an older build re-indexes on their write - the
	// answer through the one row write its transition makes - so each owes the ask; the options
	// and the answer written back as they stand owe nothing. The settlement that gives the ask a
	// block owes it too: its question's and its options' own edges go under this rule.
	drain()
	write("edit the ask's options alone", `update asks set options = '[{"label":"This way"}]' where id = $1`, fixture.ask)
	assertOwedOneSource(t, store, ask)
	drain()
	write("answer the ask as a transition does", `
		update asks set state = 'answered', answer = '{"user":"bob","selected":["This way"],"at":"2026-01-01T00:00:00Z"}'
		where id = $1`, fixture.ask)
	assertOwedOneSource(t, store, ask)
	drain()
	write("write the options and the answer back as they stand", `update asks set options = options, answer = answer where id = $1`, fixture.ask)
	assertOwedOneSource(t, store)
	drain()
	write("settle the question block", `update asks set block_id = 'q1', block_artifact_id = $2 where id = $1`, fixture.ask, fixture.document)
	assertOwedOneSource(t, store, ask)

	// The anchor's artifact_id is a column an older build's index reads, so moving it owes the
	// row; the anchor refreshes a settlement makes re-index nothing and owe nothing.
	drain()
	write("anchor the comment", `update comments
		set anchor = jsonb_build_object('artifact_id', $2::text, 'quote', 'Blocked')
		where id = $1`, fixture.comment, fixture.document)
	assertOwedOneSource(t, store, comment)
	drain()
	write("move the comment's quote", `update comments
		set anchor = jsonb_set(jsonb_set(anchor, '{quote}', to_jsonb('Moved'::text)), '{orphaned}', to_jsonb(true))
		where id = $1`, fixture.comment)
	assertOwedOneSource(t, store)

	// A version of a document owes the document; an image's version owes nothing.
	drain()
	write("write version 2", `
		insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, 'A key in `+"`CORE-1`"+` code.')
	`, fixture.document)
	write("write the image's second version", `
		insert into artifact_versions (artifact_id, number, content, mime) values ($1, 2, '\x89504e47', 'image/png')
	`, fixture.image)
	assertOwedOneSource(t, store, document)

	// The edit this rule turns on: a settled comment and a settled document, each holding the
	// edge of a bare key, rewritten by an older build so that the key stands in a code span of
	// the same block. Every edge writer keeps a standing edge as its row, so the write inserts
	// no edge row, and the source's own write is what owes it.
	const inCode = "The key " + "`CORE-1`" + " is shown, not written."
	write("write the comment's edge", `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'issue', 'CORE-1')`, fixture.comment)
	write("write the document's edge", `insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', 'CORE-1')`, fixture.document)
	write("write the comment's block edge", `
		insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id)
		values ($1::uuid, 'b1', 'n1', 'issue', 'CORE-1')`, fixture.comment)
	write("write the document's block edge", `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
		values ($1::uuid, 'b1', 'n2', 'issue', 'CORE-1', 1)`, fixture.document)
	drain()
	write("move the comment's key into a code span", `update comments set body = $2 where id = $1`, fixture.comment, inCode)
	write("write the comment's block edge again, as an older build's index does", `
		insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id)
		values ($1::uuid, 'b1', 'n1', 'issue', 'CORE-1') on conflict do nothing`, fixture.comment)
	write("write the comment's edge again", `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'issue', 'CORE-1')
		on conflict do nothing`, fixture.comment)
	write("move the document's key into a code span", `
		insert into artifact_versions (artifact_id, number, markdown) values ($1, 3, $2)`, fixture.document, inCode)
	write("write the document's block edge again, as an older build's index does", `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
		values ($1::uuid, 'b1', 'n2', 'issue', 'CORE-1', 1) on conflict do nothing`, fixture.document)
	write("write the document's edge again", `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', 'CORE-1')
		on conflict do nothing`, fixture.document)
	assertOwedOneSource(t, store, comment, document)
}

// Every insert into an edge table owes the source whose edges it wrote, once per statement: an
// older build writes those edges back with no write of the source row - its scope drain, its
// block-index pass, its drain of the forms queue - and the insert is the one statement each of
// those re-indexes makes. Only the queue's four source kinds are owed, and only an id in the
// canonical spelling a source's id::text writes, so a synthetic source is passed over rather than
// refused; an insert that writes nothing owes nothing; and a write of this build, whose settle
// follows its inserts, leaves nothing owed.
func TestTheOneSourceTriggersOweEverySourceAnInsertTouches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	seedCoreWithADefaultAssignee(t, store)
	fixture := writeRefsGrammarFixture(t, store)
	write := func(what, query string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	drain := func() { t.Helper(); write("drain the queue", `delete from refs_one_source_owed`) }
	upper := strings.ToUpper(fixture.message)

	// One statement writing both of the comment's edges and the document's owes each once; a row
	// of a synthetic source, of an id in another spelling and of a kind that is no source owes
	// nothing, and each insert goes through.
	drain()
	write("write edges as an older build's re-index does", `
		insert into refs (from_kind, from_id, to_kind, to_id) values
			('comment', $1, 'issue', 'CORE-1'), ('comment', $1, 'issue', 'CORE-2'),
			('artifact', $2, 'issue', 'CORE-1'),
			('comment', 'not-a-uuid', 'issue', 'CORE-1'),
			('message', $3, 'issue', 'CORE-1'),
			('project', $1, 'issue', 'CORE-1')
	`, fixture.comment, fixture.document, upper)
	owed := assertOwedOneSource(t, store, owedSource{"comment", fixture.comment}, owedSource{"artifact", fixture.document})

	// A row already owed keeps the enqueued_at it holds: an edge insert re-reads no text.
	write("write another of the comment's edges", `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'issue', 'CORE-3')`, fixture.comment)
	if at := readOwedOneSource(t, store)[owedSource{"comment", fixture.comment}]; !at.Equal(owed[owedSource{"comment", fixture.comment}]) {
		t.Fatalf("a second insert moved the owed comment's enqueued_at to %v, want %v", at, owed[owedSource{"comment", fixture.comment}])
	}

	// An insert that writes nothing owes nothing.
	drain()
	write("write an edge that already stands", `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'issue', 'CORE-1')
		on conflict do nothing`, fixture.comment)
	assertOwedOneSource(t, store)

	// Each block table owes its owner.
	for _, owner := range []struct {
		table, columns, values string
		owed                   owedSource
	}{
		{"block_refs", "artifact_id, block_id, from_node, to_kind, to_id, created_version", "$1::uuid, 'b1', 'n1', 'issue', 'CORE-1', 1", owedSource{"artifact", fixture.document}},
		{"comment_block_refs", "comment_id, block_id, from_node, to_kind, to_id", "$1::uuid, 'b1', 'n1', 'issue', 'CORE-1'", owedSource{"comment", fixture.comment}},
		{"message_block_refs", "message_id, block_id, from_node, to_kind, to_id", "$1::uuid, 'b1', 'n1', 'issue', 'CORE-1'", owedSource{"message", fixture.message}},
		{"ask_block_refs", "ask_id, block_id, from_node, to_kind, to_id", "$1::uuid, 'b1', 'n1', 'issue', 'CORE-1'", owedSource{"ask", fixture.ask}},
	} {
		drain()
		write("write a block edge of the "+owner.owed.kind,
			`insert into `+owner.table+` (`+owner.columns+`) values (`+owner.values+`)`, owner.owed.id)
		assertOwedOneSource(t, store, owner.owed)
	}

	// A write of this build sends its settle after its inserts (refs.queueSettleSourceOwed), in
	// the same transaction, so it leaves nothing owed.
	drain()
	write("write the comment's edge as this build's index does", `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'issue', 'CORE-4')`, fixture.comment)
	write("write the comment's block edge as this build's index does", `
		insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id)
		values ($1::uuid, 'b2', 'n2', 'issue', 'CORE-4')`, fixture.comment)
	write("settle the index the comment owes, as the write's last statement does", `
		with grammar as (delete from refs_grammar_owed where kind = 'comment' and id = $1::uuid),
		     forms as (delete from refs_forms_owed where kind = 'comment' and id = $1::uuid)
		delete from refs_one_source_owed where kind = 'comment' and id = $1::uuid`, fixture.comment)
	assertOwedOneSource(t, store)
}

// The drain's reads, exactly as refs.ListOwedAfter runs them on refs.RefsOneSourceOwed, go
// through the queue's own index in the order the index holds: no sort, so the limit cuts the
// backlog before it is read rather than after, which matters where the seed gives every row one
// enqueued_at. The read past a cursor bounds that index scan with the cursor (an index condition,
// not a filter), so a pass deep into the backlog starts where the last one ended rather than
// reading every row before.
func TestTheOneSourceDrainReadsItsIndexInOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	const read = `select o.kind, o.id::text, o.enqueued_at from refs_one_source_owed o order by o.enqueued_at, o.kind, o.id limit 200`
	plan := explainWithoutSeqScan(t, store, read)
	if !strings.Contains(plan, "refs_one_source_owed_enqueued") || strings.Contains(plan, "Sort") {
		t.Errorf("the owed read's plan does not read refs_one_source_owed_enqueued in order:\n%s", plan)
	}
	const past = `select o.kind, o.id::text, o.enqueued_at from refs_one_source_owed o
		where (o.enqueued_at, o.kind, o.id) > ('2026-01-01T00:00:00Z'::timestamptz, 'comment', '00000000-0000-4000-8000-000000000000'::uuid)
		order by o.enqueued_at, o.kind, o.id limit 200`
	plan = explainWithoutSeqScan(t, store, past)
	if !strings.Contains(plan, "refs_one_source_owed_enqueued") || strings.Contains(plan, "Sort") ||
		!strings.Contains(plan, "Index Cond") || strings.Contains(plan, "Filter") {
		t.Errorf("the read past a cursor does not start at the cursor in refs_one_source_owed_enqueued:\n%s", plan)
	}
}
