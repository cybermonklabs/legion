package refs

import (
	"context"
	"fmt"
	"maps"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The checks of two definitions over one database and of collection hold R8's "two builds of two
// definitions that run at once each keep their own rows, and neither takes a mark that the other
// still needs", and decision 12's collection: a raw mark is deleted once every registered
// definition took it, registration and collection take turns on one lock, and a definition no
// process was seen of for seven days is retired with its rows and fills again when a process of it
// returns.

// definitionRows is how many rows definition holds in each table it keys: its stored counts, its
// issue marks and its takes.
func definitionRows(t *testing.T, q Queryer, definition string) map[string]int {
	t.Helper()
	rows := map[string]int{}
	for _, table := range []string{"issue_backlink_counts", "backlink_issue_marks", "backlink_mark_takes", "backlink_count_definitions"} {
		column := "definition_id"
		if table == "backlink_count_definitions" {
			column = "id"
		}
		var n int
		if err := q.QueryRow(context.Background(), `select count(*) from `+table+` where `+column+` = $1`, definition).Scan(&n); err != nil {
			t.Fatalf("count %s's rows of %s: %v", table, definition, err)
		}
		rows[table] = n
	}
	return rows
}

// filledBacklinkWorker is a worker of the definition named name over database, filled and settled.
func filledBacklinkWorker(t *testing.T, database *store.Store, name string) *BacklinkWorker {
	t.Helper()
	worker := newBacklinkWorker(t, database, name)
	fillToTheEnd(t, worker)
	settleBacklinks(t, database, worker)
	return worker
}

// TestTwoDefinitionsKeepTheirOwnRowsAndMarks holds two definitions over one database apart: A
// fills and settles while B, registered beside it, has done nothing, and A's collection leaves
// every raw mark B has not taken; then each keeps its own stored counts, a write's raw mark is
// kept until both have taken it, A's counts acknowledge none of B's issue marks, and each
// definition's stored counts are Q.
func TestTwoDefinitionsKeepTheirOwnRowsAndMarks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	a := newBacklinkWorker(t, database, "definition-a")
	b := newBacklinkWorker(t, database, "definition-b")
	fillToTheEnd(t, a)
	settleBacklinks(t, database, a)
	if untaken, _ := backlinkOwed(t, database.Pool, b.Definition); untaken == 0 {
		t.Error("A's collection deleted raw marks B, registered beside it, had not taken")
	}
	if rows := definitionRows(t, database.Pool, b.Definition); rows["issue_backlink_counts"] != 0 {
		t.Errorf("B holds stored counts it never counted: %v", rows)
	}
	fillToTheEnd(t, b)
	settleBacklinks(t, database, a, b)
	requireBacklinkCountsAreQ(t, database, a.Definition, backlinkReaders)
	requireBacklinkCountsAreQ(t, database, b.Definition, backlinkReaders)

	mark := lastMark(t, database.Pool)
	before := storedBacklinkParts(t, database.Pool, "ACME-4", b.Definition)
	citeFromTheComment(t, database, seed, "ACME-4")
	settleBacklinks(t, database, a)
	if marks := markIDsAbove(t, database.Pool, mark); len(marks) != 1 {
		t.Errorf("once A settled the write left the raw marks %v, want its one, which B has not taken", marks)
	}
	takeBacklinks(t, b)
	if _, issueMarks := backlinkOwed(t, database.Pool, b.Definition); issueMarks == 0 {
		t.Fatal("B's take made no issue mark of the write")
	}
	if _, err := a.Pass(ctx); err != nil {
		t.Fatalf("A's pass: %v", err)
	}
	if _, issueMarks := backlinkOwed(t, database.Pool, b.Definition); issueMarks == 0 {
		t.Error("A's pass acknowledged B's issue mark")
	}
	if after := storedBacklinkParts(t, database.Pool, "ACME-4", b.Definition); !maps.Equal(after, before) {
		t.Errorf("A's pass changed B's stored parts of ACME-4 from %v to %v", before, after)
	}
	settleBacklinks(t, database, b)
	if marks := markIDsAbove(t, database.Pool, mark); len(marks) != 0 {
		t.Errorf("once both took the write's raw mark it is still there: %v", marks)
	}
	requireBacklinkCountsAreQ(t, database, a.Definition, backlinkReaders)
	requireBacklinkCountsAreQ(t, database, b.Definition, backlinkReaders)
}

// TestStoredCountAnsweredWithTheWorkerStopped holds R8's "a read with the option answers a stored
// count of the reading build's definition whatever the worker's state": once the process of this
// build has filled its definition, its worker stops, and a write moves ACME-4's Q with its mark
// owed; the stored read still answers the stored count, for every reader.
func TestStoredCountAnsweredWithTheWorkerStopped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	process := newBacklinkProcess(t, database, "backlink-stopped", thisBacklinkBuild())
	process.fill(t, database)
	definition := process.current(t)
	stored := map[string]StoredBacklinkCount{}
	for _, reader := range backlinkReaders {
		read, err := ReadStoredBacklinkCount(ctx, database.Pool, "ACME-4", definition.ID, reader)
		if err != nil || !read.Stored {
			t.Fatalf("the stored read of ACME-4 for %+v before the write answers %s, %v", reader, storedReadText(read), err)
		}
		stored[fmt.Sprintf("%+v", reader)] = read
	}
	before := baseBacklinkCount(t, database.Pool, "ACME-4", nil)
	citeFromTheComment(t, database, seed, "ACME-4")
	requireBacklinkQChanged(t, database, "ACME-4", nil, before)
	if untaken, _ := backlinkOwed(t, database.Pool, definition.ID); untaken == 0 {
		t.Fatal("the write left no mark owed")
	}
	for _, reader := range backlinkReaders {
		read, err := ReadStoredBacklinkCount(ctx, database.Pool, "ACME-4", definition.ID, reader)
		if err != nil {
			t.Fatal(err)
		}
		if want := stored[fmt.Sprintf("%+v", reader)]; read != want {
			t.Errorf("with the worker stopped the stored read of ACME-4 for %+v answers %s, want the stored count it answered before, %d", reader, storedReadText(read), want.Count)
		}
	}
}

// TestALateLowerMarkIDIsCounted holds the take to exact ids and no cursor: a write whose mark has
// the lower id commits only after a later write's mark was taken by both definitions over the
// database and collected; each definition then takes the early mark and counts it, and both hold Q.
func TestALateLowerMarkIDIsCounted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	a := filledBacklinkWorker(t, database, "definition-a")
	b := filledBacklinkWorker(t, database, "definition-b")
	settleBacklinks(t, database, a, b)
	early, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the early write: %v", err)
	}
	defer early.Rollback(ctx)
	execFixture(t, early, "cite ACME-4 in the early write", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-4', 'mentions')`, seed.comment)
	earlyMark := lastMark(t, early)
	citeFromTheComment(t, database, seed, "ACME-5")
	laterMark := lastMark(t, database.Pool)
	if earlyMark >= laterMark {
		t.Fatalf("the early write's mark %d is not below the later write's %d", earlyMark, laterMark)
	}
	settleBacklinks(t, database, a, b)
	if marks := markIDsAbove(t, database.Pool, earlyMark); len(marks) != 0 {
		t.Fatalf("once both definitions settled the marks %v above the early one are still there, want the later one collected", marks)
	}
	if err := early.Commit(ctx); err != nil {
		t.Fatalf("commit the early write: %v", err)
	}
	for _, worker := range []*BacklinkWorker{a, b} {
		if untaken, _ := backlinkOwed(t, database.Pool, worker.Definition); untaken != 1 {
			t.Errorf("after the early write's commit %s has %d raw marks it has not taken, want the early write's one", worker.Definition, untaken)
		}
	}
	settleBacklinks(t, database, a, b)
	requireBacklinkCountsAreQ(t, database, a.Definition, backlinkReaders)
	requireBacklinkCountsAreQ(t, database, b.Definition, backlinkReaders)
}

// TestRegisterDuringCollection holds the lock registration and collection share: while A's
// collection of a raw mark A took stands before its commit, B's registration waits for it; the
// collection deletes the mark, since B was not registered when it read, and B's fill counts after
// it, so B's stored counts are Q with the write the mark named. A collection after B's
// registration keeps a raw mark B has not taken, until B takes it.
func TestRegisterDuringCollection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	a := filledBacklinkWorker(t, database, "definition-a")
	mark := lastMark(t, database.Pool)
	citeFromTheComment(t, database, seed, "ACME-4")
	taken, err := a.take(ctx)
	if err != nil || len(taken) != 1 {
		t.Fatalf("A's take of the write's mark took %v: %v", taken, err)
	}
	hold := newBacklinkHold()
	a.at = func(_ context.Context, point backlinkPoint, _ pgx.Tx, _ string) error {
		if point == backlinkCollectBeforeCommit {
			hold.stand()
		}
		return nil
	}
	collected := make(chan error, 1)
	collectionDone := make(chan struct{})
	t.Cleanup(func() {
		hold.release()
		testwait.Receive(t, "A's collection to finish during cleanup", collectionDone)
	})
	go func() {
		defer close(collectionDone)
		collected <- a.collect(ctx, taken)
	}()
	testwait.Receive(t, "A's collection to stand before its commit", hold.standing)

	type registration struct {
		definition BacklinkDefinition
		err        error
	}
	registered := make(chan registration, 1)
	registrationDone := make(chan struct{})
	t.Cleanup(func() {
		hold.release()
		testwait.Receive(t, "B's registration to finish during cleanup", registrationDone)
	})
	go func() {
		defer close(registrationDone)
		definition, differ, err := registerBacklinkDefinition(ctx, database.Pool, backlinkTestBuild("definition-b"))
		if err == nil && len(differ) > 0 {
			err = fmt.Errorf("unverifiable: %q", differ)
		}
		registered <- registration{definition, err}
	}()
	testwait.Until(t, "B's registration to wait for the lock A's collection holds", func() (int, bool) {
		select {
		case early := <-registered:
			t.Fatalf("B's registration ended while A's collection held the lock: %+v", early)
		default:
		}
		waiting, err := storetest.CountLockWaits(ctx, database, "%dispatch-backlink-definitions%")
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 1
	})
	hold.release()
	if err := testwait.Receive(t, "A's collection to commit", collected); err != nil {
		t.Fatalf("A's collection: %v", err)
	}
	b := testwait.Receive(t, "B's registration to commit", registered)
	if b.err != nil {
		t.Fatalf("B's registration: %v", b.err)
	}
	if marks := markIDsAbove(t, database.Pool, mark); len(marks) != 0 {
		t.Errorf("A's collection, which read before B registered, left the raw marks %v", marks)
	}
	a.at = nil
	bWorker := &BacklinkWorker{Pool: database.Pool, Definition: b.definition.ID, Process: "backlink-test-b", Logger: a.Logger, build: b.definition.build}
	fillToTheEnd(t, bWorker)
	settleBacklinks(t, database, a, bWorker)
	requireBacklinkCountsAreQ(t, database, bWorker.Definition, backlinkReaders)

	mark = lastMark(t, database.Pool)
	citeFromTheComment(t, database, seed, "ACME-5")
	settleBacklinks(t, database, a)
	if marks := markIDsAbove(t, database.Pool, mark); len(marks) != 1 {
		t.Errorf("A's collection after B registered left the raw marks %v, want the write's one, which B has not taken", marks)
	}
	settleBacklinks(t, database, bWorker)
	if marks := markIDsAbove(t, database.Pool, mark); len(marks) != 0 {
		t.Errorf("once B took the write's raw mark it is still there: %v", marks)
	}
	requireBacklinkCountsAreQ(t, database, a.Definition, backlinkReaders)
	requireBacklinkCountsAreQ(t, database, bWorker.Definition, backlinkReaders)
}

// TestARetiredDefinitionFillsAgainOnReturn holds retirement: a definition no process of which was
// seen for more than seven days is retired, at the next collection of another definition's
// worker, with its row, its stored counts, its issue marks and its takes, and the raw mark only it
// had not taken is collected; a definition seen within them is kept. A process of the retired
// definition that starts again registers it again and fills it, and its stored counts are Q.
func TestARetiredDefinitionFillsAgainOnReturn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	old := newBacklinkProcess(t, database, "backlink-old", thisBacklinkBuild())
	oldWorker := old.fill(t, database)
	definition := old.current(t)
	other := filledBacklinkWorker(t, database, "definition-newer")
	settleBacklinks(t, database, oldWorker, other)
	if _, err := database.Pool.Exec(ctx, `
		update backlink_count_definitions set seen_at = case id when $1 then now() - interval '7 days 1 minute' else now() - interval '6 days' end
	`, definition.ID); err != nil {
		t.Fatalf("date the definitions' last sight: %v", err)
	}
	mark := lastMark(t, database.Pool)
	citeFromTheComment(t, database, seed, "ACME-4")
	settleBacklinks(t, database, other)
	if rows := definitionRows(t, database.Pool, definition.ID); rows["issue_backlink_counts"]+rows["backlink_issue_marks"]+rows["backlink_mark_takes"]+rows["backlink_count_definitions"] != 0 {
		t.Errorf("the retired definition keeps the rows %v", rows)
	}
	if rows := definitionRows(t, database.Pool, other.Definition); rows["backlink_count_definitions"] != 1 || rows["issue_backlink_counts"] == 0 {
		t.Errorf("the definition seen six days ago keeps the rows %v, want its row and its stored counts", rows)
	}
	if marks := markIDsAbove(t, database.Pool, mark); len(marks) != 0 {
		t.Errorf("once the definition was retired the write's raw mark is still there: %v", marks)
	}
	requireStoredRead(t, database, "ACME-4", definition.ID, false, "once the definition was retired,")

	returned := newBacklinkProcess(t, database, "backlink-returned", thisBacklinkBuild())
	if again := returned.current(t); again.ID != definition.ID {
		t.Errorf("the returning process registered %s, want the retired definition %s again", again.ID, definition.ID)
	}
	if started, ended := fillTimes(t, database, definition.ID); !started.IsZero() || !ended.IsZero() {
		t.Errorf("the definition registered again starts with its fill started at %s and ended at %s, want neither", started, ended)
	}
	returned.fill(t, database)
	if started, ended := fillTimes(t, database, definition.ID); started.IsZero() || ended.IsZero() {
		t.Errorf("the definition registered again filled from %s to %s, want both recorded", started, ended)
	}
	requireBacklinkCountsAreQ(t, database, definition.ID, backlinkReaders)
}
