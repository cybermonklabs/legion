package embedqueue

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/upkeep"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A queue write whose issue's owner lock another transaction holds, as a block-index pass holds it
// for longer than the queue hold's margin, leaves that row queued and commits at once instead of
// waiting for the lock while it holds others. The hold's renewals carry its deadline on while the
// owner lock stays held, the first write after the lock is let go stores the row, and the hold is
// never lost.
//
//nolint:paralleltest // its verdict rests on 300 ms renewals keeping a 2 s hold deadline moving, a wall-clock bound parallel tests' load could push past.
func TestAWriteBehindALongOwnerLockKeepsTheQueuesHold(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	activateTestQueue(t, database)
	seedIssue(t, database, "HELD", "HELD-1", "A title behind a long owner lock")
	enqueueLegacyFixtures(t, database)
	rows, _, err := scanPending(ctx, Deps{Store: database, Embedder: &fakeEmbedder{}}, nil, scanStart)
	if err != nil || len(rows) != 1 || rows[0].id != "HELD-1" {
		t.Fatalf("scanPending = %+v, %v, want HELD-1's queued row", rows, err)
	}

	holder := uuid.New()
	const renew = 300 * time.Millisecond
	hold, err := duty.TryHold(ctx, storetest.RawLeases(t, database.Pool), HoldName, holder, duty.HoldOptions{
		TTL: 3 * time.Second, Renew: renew, Margin: time.Second,
	})
	if err != nil || hold == nil {
		t.Fatalf("take the queue's hold: %v", err)
	}
	t.Cleanup(func() { releaseTestQueue(t, hold) })

	deps := Deps{Store: database, Embedder: &fakeEmbedder{}, Holder: holder}

	owner, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the owner lock's transaction: %v", err)
	}
	t.Cleanup(func() { _ = owner.Rollback(context.Background()) })
	if err := store.LockOwners(ctx, owner, store.IssueOwner("HELD-1")); err != nil {
		t.Fatalf("hold HELD-1's owner lock: %v", err)
	}

	type written struct {
		succeeded int
		err       error
	}
	write := func() <-chan written {
		committed := make(chan written, 1)
		go func() {
			succeeded, _, err := commitEmbeddings(ctx, deps, rows, [][]float32{oneVector()})
			committed <- written{succeeded, err}
		}()
		return committed
	}
	past := hold.Deadline().Add(renew)
	if got := testwait.Receive(t, "the write to answer while HELD-1's owner lock is held", write()); got.err != nil || got.succeeded != 0 {
		t.Fatalf("commitEmbeddings behind the held owner lock = %d, %v, want HELD-1 left queued", got.succeeded, got.err)
	}
	var queued bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from embedding_queue where kind = 'issue' and id = 'HELD-1')
		and not exists (select from embeddings where kind = 'issue' and id = 'HELD-1' and embedding is not null)`).Scan(&queued); err != nil || !queued {
		t.Fatalf("HELD-1 queued with no vector = %v, %v, want it left for a later write", queued, err)
	}
	testwait.Until(t, "the hold's renewals to carry its deadline on while HELD-1's owner lock is held", func() (time.Time, bool) {
		select {
		case <-hold.Lost():
			t.Fatal("the queue's hold was lost while HELD-1's owner lock was held")
		default:
		}
		deadline := hold.Deadline()
		return deadline, time.Now().After(past) && deadline.After(past)
	})

	if err := owner.Commit(ctx); err != nil {
		t.Fatalf("let the owner lock go: %v", err)
	}
	if got := testwait.Receive(t, "the write after the owner lock was let go", write()); got.err != nil || got.succeeded != 1 {
		t.Fatalf("commitEmbeddings = %d, %v, want the one row committed", got.succeeded, got.err)
	}
	select {
	case <-hold.Lost():
		t.Fatal("the queue's hold was lost by the time its write committed")
	default:
	}
	var stored bool
	if err := database.Pool.QueryRow(ctx, `select embedding is not null from embeddings where kind = 'issue' and id = 'HELD-1'`).Scan(&stored); err != nil || !stored {
		t.Fatalf("HELD-1's vector stored = %v, %v, want stored", stored, err)
	}
}

// A queue write that waits inside its transaction for a table lock another transaction holds for
// longer than the queue hold's margin checks the holder with no lock before its work and takes the
// hold row's share lock only just before it commits, so the hold's renewals carry its deadline on
// while the write waits, the write commits once the lock is let go, and the hold is never lost.
//
//nolint:paralleltest // its verdict rests on 300 ms renewals keeping a 3 s hold deadline moving, a wall-clock bound parallel tests' load could push past.
func TestAWriteBehindALongTableLockKeepsTheQueuesHold(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	activateTestQueue(t, database)
	seedIssue(t, database, "TBLK", "TBLK-1", "A title behind a long table lock")
	enqueueLegacyFixtures(t, database)
	rows, _, err := scanPending(ctx, Deps{Store: database, Embedder: &fakeEmbedder{}}, nil, scanStart)
	if err != nil || len(rows) != 1 || rows[0].id != "TBLK-1" {
		t.Fatalf("scanPending = %+v, %v, want TBLK-1's queued row", rows, err)
	}

	holder := uuid.New()
	const renew = 300 * time.Millisecond
	hold, err := duty.TryHold(ctx, storetest.RawLeases(t, database.Pool), HoldName, holder, duty.HoldOptions{
		TTL: 3 * time.Second, Renew: renew, Margin: time.Second,
	})
	if err != nil || hold == nil {
		t.Fatalf("take the queue's hold: %v", err)
	}
	t.Cleanup(func() { releaseTestQueue(t, hold) })

	writing := storetest.SingleConnection(t, database)
	connection, err := writing.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the write's one connection: %v", err)
	}
	pid := connection.Conn().PgConn().PID()
	connection.Release()
	deps := Deps{Store: writing, Embedder: &fakeEmbedder{}, Holder: holder}

	table, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the table lock's transaction: %v", err)
	}
	t.Cleanup(func() { _ = table.Rollback(context.Background()) })
	if _, err := table.Exec(ctx, `lock table embedding_queue in share mode`); err != nil {
		t.Fatalf("hold embedding_queue's share lock: %v", err)
	}

	type written struct {
		succeeded int
		err       error
	}
	committed := make(chan written, 1)
	go func() {
		succeeded, _, err := commitEmbeddings(ctx, deps, rows, [][]float32{oneVector()})
		committed <- written{succeeded, err}
	}()
	if got, early := storetest.WaitForQueuedBehind(t, table, pid, committed); early {
		t.Fatalf("the write answered %+v before it queued behind embedding_queue's share lock; want it waiting inside its transaction", got)
	}
	past := hold.Deadline().Add(renew)
	testwait.Until(t, "the hold's renewals to carry its deadline on while the write waits for the table lock", func() (time.Time, bool) {
		select {
		case <-hold.Lost():
			t.Fatal("the queue's hold was lost while its write waited for the table lock")
		default:
		}
		deadline := hold.Deadline()
		return deadline, time.Now().After(past) && deadline.After(past)
	})

	if err := table.Commit(ctx); err != nil {
		t.Fatalf("let the table lock go: %v", err)
	}
	if got := testwait.Receive(t, "the write after the table lock was let go", committed); got.err != nil || got.succeeded != 1 {
		t.Fatalf("commitEmbeddings = %d, %v, want the one row committed", got.succeeded, got.err)
	}
	select {
	case <-hold.Lost():
		t.Fatal("the queue's hold was lost by the time its write committed")
	default:
	}
	var stored bool
	if err := database.Pool.QueryRow(ctx, `select embedding is not null from embeddings where kind = 'issue' and id = 'TBLK-1'`).Scan(&stored); err != nil || !stored {
		t.Fatalf("TBLK-1's vector stored = %v, %v, want stored", stored, err)
	}
}

// A queue write that meets an issue whose owner lock another transaction holds leaves that row
// queued and commits the others without queuing behind the held lock, so it never holds one
// issue's owner lock while it waits for another's. While the lock stays held the queue makes no
// model call for that row, and the first batch after the lock is let go embeds and stores it once.
func TestAQueueWriteLeavesAHeldOwnersRowAndStoresTheRest(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	activateTestQueue(t, database)
	seedIssue(t, database, "SKIP", "SKIP-1", "A first title")
	seedIssue(t, database, "SKIP", "SKIP-2", "A second title")
	enqueueLegacyFixtures(t, database)
	model := newPlaceEmbedder(configuredIdentity)
	deps, _ := takeTestQueue(t, Deps{Store: database, Embedder: model})
	rows, _, err := scanPending(ctx, deps, nil, scanStart)
	if err != nil || len(rows) != 2 {
		t.Fatalf("scanPending = %+v, %v, want both issues' queued rows", rows, err)
	}
	held, other := "SKIP-1", "SKIP-2"
	owner, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the owner lock's transaction: %v", err)
	}
	t.Cleanup(func() { _ = owner.Rollback(context.Background()) })
	if err := store.LockOwners(ctx, owner, store.IssueOwner(held)); err != nil {
		t.Fatalf("hold %s's owner lock: %v", held, err)
	}

	writing := storetest.SingleConnection(t, database)
	connection, err := writing.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the write's one connection: %v", err)
	}
	pid := connection.Conn().PgConn().PID()
	connection.Release()
	writeDeps := deps
	writeDeps.Store = writing
	type written struct {
		succeeded int
		err       error
	}
	committed := make(chan written, 1)
	go func() {
		succeeded, _, err := commitEmbeddings(ctx, writeDeps, rows, [][]float32{oneVector(), oneVector()})
		committed <- written{succeeded, err}
	}()
	got, early := storetest.WaitForQueuedBehind(t, owner, pid, committed)
	if !early {
		t.Fatalf("the queue write queued behind %s's held owner lock; want it to leave that row and commit the rest", held)
	}
	if got.err != nil || got.succeeded != 1 {
		t.Fatalf("commitEmbeddings = %d, %v, want %s stored and %s left queued", got.succeeded, got.err, other, held)
	}
	requireQueuedAndStored := func(queued, stored []string) {
		t.Helper()
		for _, key := range queued {
			var ok bool
			if err := database.Pool.QueryRow(ctx, `select exists (select from embedding_queue where kind = 'issue' and id = $1)
				and not exists (select from embeddings where kind = 'issue' and id = $1 and embedding is not null)`, key).Scan(&ok); err != nil || !ok {
				t.Fatalf("%s queued with no vector = %v, %v, want it left for a later write", key, ok, err)
			}
		}
		for _, key := range stored {
			var ok bool
			if err := database.Pool.QueryRow(ctx, `select not exists (select from embedding_queue where kind = 'issue' and id = $1)
				and exists (select from embeddings where kind = 'issue' and id = $1 and embedding is not null)`, key).Scan(&ok); err != nil || !ok {
				t.Fatalf("%s stored and no longer queued = %v, %v, want stored", key, ok, err)
			}
		}
	}
	requireQueuedAndStored([]string{held}, []string{other})

	for range 3 {
		if _, _, _, _, err := ProcessBatch(ctx, deps); err != nil {
			t.Fatalf("a batch while %s's owner lock is held: %v", held, err)
		}
	}
	if len(model.calls) != 0 {
		t.Fatalf("the queue made model calls %v while %s's owner lock was held, want none", model.calls, held)
	}
	requireQueuedAndStored([]string{held}, []string{other})

	if err := owner.Commit(ctx); err != nil {
		t.Fatalf("let the owner lock go: %v", err)
	}
	if n, _, _, _, err := ProcessBatch(ctx, deps); err != nil || n != 1 || len(model.calls) != 1 {
		t.Fatalf("the batch after the owner lock was let go: %d stored, %d model calls, %v; want %s embedded once and stored", n, len(model.calls), err, held)
	}
	requireQueuedAndStored(nil, []string{held, other})
}

// A queue write whose rows hold a window that another transaction holds, by its document's owner
// lock alone or by its upkeep slot alone, leaves that window queued and commits the other rows at
// once. So it never holds one item while it waits for another.
func TestAQueueWriteLeavesAHeldWindow(t *testing.T) {
	t.Parallel()
	for _, held := range []string{"owner", "slot"} {
		t.Run(held+" held", func(t *testing.T) {
			t.Parallel()
			queueWriteBesideAHeldWindow(t, held == "owner")
		})
	}
}

func queueWriteBesideAHeldWindow(t *testing.T, owner bool) {
	t.Helper()
	ctx := t.Context()
	database := storetest.Open(t)
	activateTestQueue(t, database)
	seedIssue(t, database, "WOWN", "WOWN-1", "An issue whose document a pass windows")
	seedIssue(t, database, "WOWN", "WOWN-2", "An issue written beside it")
	document := seedSpec(t, database.Pool, "WOWN", "WOWN-1", "## Summary\n\nThe windowed document.\n")
	enqueueWindow(t, database.Pool, "document_block", document, "b1", "spec.md\n\nThe windowed document.", "b1")
	enqueueLegacyFixtures(t, database)
	deps, _ := takeTestQueue(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})
	due, _, err := scanPending(ctx, deps, nil, scanStart)
	if err != nil {
		t.Fatalf("scanPending: %v", err)
	}
	window := document + "#b1"
	var rows, windowRows []pendingRow
	for _, row := range due {
		switch {
		case row.kind == issueKind && row.id == "WOWN-2":
			rows = append(rows, row)
		case row.kind == "document_block" && row.id == window:
			rows, windowRows = append(rows, row), append(windowRows, row)
		}
	}
	if len(rows) != 2 || len(windowRows) != 1 {
		t.Fatalf("scanPending = %+v, want WOWN-2's queued row and the window %s among them", due, window)
	}

	pass, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the pass's transaction: %v", err)
	}
	t.Cleanup(func() { _ = pass.Rollback(context.Background()) })
	if owner {
		if err := store.LockOwners(ctx, pass, store.IssueOwner("WOWN-1")); err != nil {
			t.Fatalf("hold WOWN-1's owner lock: %v", err)
		}
	} else {
		storetest.HoldUpkeepSlot(t, pass, "document_block", document)
	}

	writing := storetest.SingleConnection(t, database)
	connection, err := writing.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the write's one connection: %v", err)
	}
	pid := connection.Conn().PgConn().PID()
	connection.Release()
	writeDeps := deps
	writeDeps.Store = writing
	type written struct {
		succeeded int
		err       error
	}
	committed := make(chan written, 1)
	go func() {
		succeeded, _, err := commitEmbeddings(ctx, writeDeps, rows, [][]float32{oneVector(), oneVector()})
		committed <- written{succeeded, err}
	}()
	got, early := storetest.WaitForQueuedBehind(t, pass, pid, committed)
	if !early {
		t.Fatal("the queue write queued behind the pass over WOWN-1's document; want it to leave the window and commit the rest")
	}
	if got.err != nil || got.succeeded != 1 {
		t.Fatalf("commitEmbeddings = %d, %v, want WOWN-2 stored and the window left queued", got.succeeded, got.err)
	}
	var issueStored, windowQueued bool
	if err := database.Pool.QueryRow(ctx, `select
		not exists (select from embedding_queue where kind = 'issue' and id = 'WOWN-2')
		  and exists (select from embeddings where kind = 'issue' and id = 'WOWN-2' and embedding is not null),
		exists (select from embedding_queue where kind = 'document_block' and id = $1)
		  and not exists (select from embeddings where kind = 'document_block' and id = $1 and embedding is not null)`,
		window).Scan(&issueStored, &windowQueued); err != nil {
		t.Fatalf("read the two rows: %v", err)
	}
	if !issueStored || !windowQueued {
		t.Fatalf("WOWN-2 stored %t and the window left queued %t while the pass holds WOWN-1, want both", issueStored, windowQueued)
	}

	if err := pass.Rollback(ctx); err != nil {
		t.Fatalf("end the pass: %v", err)
	}
	if n, _, err := commitEmbeddings(ctx, deps, windowRows, [][]float32{oneVector()}); err != nil || n != 1 {
		t.Fatalf("the write of the window once the pass ended = %d, %v, want it stored", n, err)
	}
}

// While the earlier release's coverage triggers stand, a queue write whose issue rows hold an issue
// whose search coverage row another transaction holds, as the coverage counts' refresh holds it
// while it waits for an issue's writer, leaves that issue queued and commits the other rows at once:
// the triggers its writes fire would lock that row in key order while the write holds every owner
// of its page.
func TestAQueueWriteLeavesAnIssueWhoseCoverageRowIsHeld(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	activateTestQueue(t, database)
	seedIssue(t, database, "CVRH", "CVRH-1", "An issue whose coverage row the refresh holds")
	seedIssue(t, database, "CVRH", "CVRH-2", "An issue written beside it")
	recountCounts(t, database)
	enqueueLegacyFixtures(t, database)
	deps, _ := takeTestQueue(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})
	rows, _, err := scanPending(ctx, deps, nil, scanStart)
	if err != nil || len(rows) != 2 {
		t.Fatalf("scanPending = %+v, %v, want both issues' queued rows", rows, err)
	}

	refresh, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the refresh's transaction: %v", err)
	}
	t.Cleanup(func() { _ = refresh.Rollback(context.Background()) })
	var held string
	if err := refresh.QueryRow(ctx, `select key from search_coverage_issues where key = 'CVRH-1' for update`).Scan(&held); err != nil {
		t.Fatalf("hold CVRH-1's coverage row: %v", err)
	}

	writing := storetest.SingleConnection(t, database)
	connection, err := writing.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the write's one connection: %v", err)
	}
	pid := connection.Conn().PgConn().PID()
	connection.Release()
	writeDeps := deps
	writeDeps.Store = writing
	type written struct {
		succeeded int
		err       error
	}
	committed := make(chan written, 1)
	go func() {
		succeeded, _, err := commitEmbeddings(ctx, writeDeps, rows, [][]float32{oneVector(), oneVector()})
		committed <- written{succeeded, err}
	}()
	got, early := storetest.WaitForQueuedBehind(t, refresh, pid, committed)
	if !early {
		t.Fatal("the queue write queued behind the held coverage row of CVRH-1; want it to leave that issue and commit the rest")
	}
	if got.err != nil || got.succeeded != 1 {
		t.Fatalf("commitEmbeddings = %d, %v, want CVRH-2 stored and CVRH-1 left queued", got.succeeded, got.err)
	}
	stored := func(key string) bool {
		t.Helper()
		var ok bool
		if err := database.Pool.QueryRow(ctx, `select not exists (select from embedding_queue where kind = 'issue' and id = $1)
			and exists (select from embeddings where kind = 'issue' and id = $1 and embedding is not null)`, key).Scan(&ok); err != nil {
			t.Fatalf("read %s's rows: %v", key, err)
		}
		return ok
	}
	if stored(held) || !stored("CVRH-2") {
		t.Fatalf("CVRH-1 stored %t and CVRH-2 stored %t while CVRH-1's coverage row is held, want CVRH-1 left queued and CVRH-2 stored", stored(held), stored("CVRH-2"))
	}

	if err := refresh.Rollback(ctx); err != nil {
		t.Fatalf("end the refresh: %v", err)
	}
	if n, _, _, _, err := ProcessBatch(ctx, deps); err != nil || n != 1 || !stored(held) {
		t.Fatalf("the batch once the refresh ended stored %d rows, %v, CVRH-1 stored %t; want CVRH-1 stored", n, err, stored(held))
	}
}

// The recount's repair of window ages waits for no window's owner lock and for no upkeep slot, so it
// never holds one window while it waits for another behind a write. It repairs the windows it took
// and leaves a held one to a later recount.
func TestTheRecountLeavesAHeldWindow(t *testing.T) {
	t.Parallel()
	for _, held := range []string{"owner", "slot"} {
		t.Run(held+" held", func(t *testing.T) {
			t.Parallel()
			recountBesideAHeldWindow(t, held == "owner")
		})
	}
}

func recountBesideAHeldWindow(t *testing.T, owner bool) {
	t.Helper()
	ctx := t.Context()
	database := storetest.Open(t)
	activateTestQueue(t, database)
	seedIssue(t, database, "RWIN", "RWIN-1", "An issue whose document the recount repairs")
	seedIssue(t, database, "RWIN", "RWIN-2", "An issue whose document a pass windows")
	free := seedSpec(t, database.Pool, "RWIN", "RWIN-1", "## Summary\n\nThe repaired document.\n") + "#b1"
	heldDocument := seedSpec(t, database.Pool, "RWIN", "RWIN-2", "## Summary\n\nThe windowed document.\n")
	held := heldDocument + "#b1"
	for _, window := range []string{free, held} {
		mustExec(t, database.Pool, `select embeddings_enqueue_window('document_block', $1, $2, array['b1'])`, window, "The text of "+window)
		embedRowAs(t, database.Pool, "document_block", window, configuredIdentity)
		mustExec(t, database.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
			select kind, id, text_snapshot, content_hash, covers, project_key from embeddings where kind = 'document_block' and id = $1
			on conflict (kind, id) do update set text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash`, window)
	}
	mustExec(t, database.Pool, `update embeddings set text_snapshot = 'The text between',
		content_hash = `+contentHash("'The text between'")+`, covers = array['old-block']
		where kind = 'document_block' and id = $1`, free)
	mustExec(t, database.Pool, `update embedding_queue set covers = array['new-block']
		where kind = 'document_block' and id = $1`, free)
	before := vectorVersions(t, database)
	var activated time.Time
	if err := database.Pool.QueryRow(ctx, `select activated_at from search_upkeep_state where id`).Scan(&activated); err != nil {
		t.Fatalf("read the activation time: %v", err)
	}

	pass, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the pass's transaction: %v", err)
	}
	t.Cleanup(func() { _ = pass.Rollback(context.Background()) })
	if owner {
		if err := store.LockOwners(ctx, pass, store.IssueOwner("RWIN-2")); err != nil {
			t.Fatalf("hold RWIN-2's owner lock: %v", err)
		}
	} else {
		storetest.HoldUpkeepSlot(t, pass, "document_block", heldDocument)
	}

	writing := storetest.SingleConnection(t, database)
	connection, err := writing.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the repair's one connection: %v", err)
	}
	pid := connection.Conn().PgConn().PID()
	connection.Release()
	repair := func(db *store.Store) <-chan error {
		done := make(chan error, 1)
		go func() {
			tx, err := db.Pool.Begin(ctx)
			if err == nil {
				err = repairUpkeepWindowAges(ctx, tx, []upkeep.WindowKey{{Kind: "document_block", ID: free}, {Kind: "document_block", ID: held}}, activated)
				if err == nil {
					err = tx.Commit(ctx)
				} else {
					_ = tx.Rollback(context.WithoutCancel(ctx))
				}
			}
			done <- err
		}()
		return done
	}
	err, early := storetest.WaitForQueuedBehind(t, pass, pid, repair(writing))
	if !early {
		t.Fatal("the recount's repair queued behind the pass over RWIN-2's document; want it to leave that window and repair the other")
	}
	if err != nil {
		t.Fatalf("the repair while the pass holds RWIN-2: %v", err)
	}
	queued := func(window string) bool {
		t.Helper()
		var exists bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from embedding_queue where kind = 'document_block' and id = $1)`, window).Scan(&exists); err != nil {
			t.Fatalf("read %s's queue row: %v", window, err)
		}
		return exists
	}
	if queued(free) || !queued(held) {
		t.Fatalf("after the repair the repaired window is queued %t and the held one %t, want the first settled and the second left", queued(free), queued(held))
	}
	var restored bool
	if err := database.Pool.QueryRow(ctx, `select text_snapshot = $2 and content_hash = `+contentHash("$2::text")+`
		and covers = array['new-block'] from embeddings where kind = 'document_block' and id = $1`,
		free, "The text of "+free).Scan(&restored); err != nil || !restored {
		t.Fatalf("the recount did not restore the settled window's text, hash and new blocks: %v", err)
	}
	after := vectorVersions(t, database)
	if before["document_block/"+free] == after["document_block/"+free] || before["document_block/"+held] != after["document_block/"+held] {
		t.Fatal("the recount did not limit its vector-row write to the changed settled window")
	}

	if err := pass.Rollback(ctx); err != nil {
		t.Fatalf("end the pass: %v", err)
	}
	if err := testwait.Receive(t, "the repair once the pass ended", repair(database)); err != nil {
		t.Fatalf("the repair once the pass ended: %v", err)
	}
	if queued(held) {
		t.Fatal("the repair once the pass ended left the held window queued")
	}
}

// A scan whose page of due rows is all held issues' walks past that page to the rows behind it, so an
// issue whose owner lock another transaction holds never stops the queue behind it.
func TestAScanWalksPastAPageOfHeldIssuesRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	activateTestQueue(t, database)
	seedIssue(t, database, "WALK", "WALK-1", "A title due first")
	seedIssue(t, database, "WALK", "WALK-2", "A title due after")
	enqueueLegacyFixtures(t, database)
	mustExec(t, database.Pool, `update embedding_queue set next_attempt_at = now() - interval '1 hour' where kind = 'issue' and id = 'WALK-1'`)
	model := newPlaceEmbedder(configuredIdentity)
	model.limits.MaxBatchTexts = 1
	deps, _ := takeTestQueue(t, Deps{Store: database, Embedder: model})
	owner, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the owner lock's transaction: %v", err)
	}
	t.Cleanup(func() { _ = owner.Rollback(context.Background()) })
	if err := store.LockOwners(ctx, owner, store.IssueOwner("WALK-1")); err != nil {
		t.Fatalf("hold WALK-1's owner lock: %v", err)
	}

	if err := scan(ctx, deps); err != nil {
		t.Fatalf("a scan while WALK-1's owner lock is held: %v", err)
	}
	var heldQueued, otherStored bool
	if err := database.Pool.QueryRow(ctx, `select
		exists (select from embedding_queue where kind = 'issue' and id = 'WALK-1')
		  and not exists (select from embeddings where kind = 'issue' and id = 'WALK-1' and embedding is not null),
		not exists (select from embedding_queue where kind = 'issue' and id = 'WALK-2')
		  and exists (select from embeddings where kind = 'issue' and id = 'WALK-2' and embedding is not null)`).Scan(&heldQueued, &otherStored); err != nil {
		t.Fatalf("read the two issues' rows: %v", err)
	}
	if !heldQueued || !otherStored {
		t.Fatalf("after one scan WALK-1 is left queued %t and WALK-2 stored %t, want both: the scan walks past the held issue's page of one row", heldQueued, otherStored)
	}
}
