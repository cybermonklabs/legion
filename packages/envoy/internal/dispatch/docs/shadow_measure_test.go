package docs

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// Commits made in a live write's window are stored with the class measured against the write's
// stored prefix. These rows compare classes and credit.
//
// Each row reads the classes as TestStoredOrderEditBetweenCommitAndPublishIntoADeletedParagraph
// and TestStoredOrderRemeasuredClassMovesCreditAndSettlement read them: the stored history's own
// check (CheckStoredOrder, assertStoredOrder), which fails a row whose stored content_changed is
// not the class its stored prefix measures; the content_changed column of each row the write and
// its window stored; the credit those classes took (doc_pending_authors); and, where the row says
// so, the authors the settlement's version names. It asserts nothing on the recorder, on an
// allocation or on a splice decision: TestAgentEditsTouchOnlyTheirBlocks checks that work.
// TestAWindowClassWhosePrefixWasFoldedStandsAsObserved separately checks the fallback when a
// delayed publish outlives its stored prefix.
func TestAWindowCommitIsMeasuredOnTheStoredPrefix(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"two window commits, one touching the write's block and one not", twoWindowCommits},
		{"a repair between the two window commits", aRepairBetweenTwoWindowCommits},
		{"a flush that rolls back and is retried", aFlushThatRollsBackAndIsRetried},
		{"a cold room loading during the window", aColdRoomLoadingInTheWindow},
		{"the agent deleting two paragraphs while the browser deletes the other two, types into a deleted one and adds two", aDeleteTypeAndInsertSequence},
		{"a browser paragraph the write stored, edited in the window", aStoredBrowserParagraphEditedInTheWindow},
		{"a flush held past the write with a compaction forced before it", aFlushAfterAForcedCompaction},
		{"the production tail rule run in the window", theTailRuleInTheWindow},
		{"a backfill's old row above the agent's young rows", aBackfillRowAboveTheWritesRows},
		{"a write whose transaction outlasts the tail", aTransactionThatOutlastsTheTail},
		{"a three-paragraph deletion of the middle paragraph", aDeletedMiddleParagraphEditedInTheWindow},
		{"a delete parked at the read point that targets the agent's insertion", aParkedDeleteOfTheAgentsText},
		{"a delete durable before the write that targets the agent's insertion", aDurableDeleteOfTheAgentsText},
		{"a parked struct that waits on the agent's items", aParkedStructOnTheWritesItems},
		{"an abandoned operation carried through the publish", anAbandonedOperationInTheWindow},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

// twoWindowCommits: the agent's replacement removes the second paragraph; between the write's
// commit and its publish a browser types into that paragraph - the write's own block, which the
// stored prefix no longer holds - and into a third the write did not touch. The first is stored
// as no change and credits nobody; the second is stored as the change it is, and credits Bob.
func twoWindowCommits(t *testing.T) {
	service, artifactID := threeParagraphService(t)
	service.addConnection(artifactID, 1, storedOrderBob)
	defer service.removeConnection(artifactID, 1)
	above := storedHead(t, service.store, artifactID)
	service.afterLiveCommit = onFirst(artifactID, func() {
		editAsPeer(t, service, artifactID, replaceRun("Second.", "Second, bob."))
		editAsPeer(t, service, artifactID, replaceRun("Third.", "Third, bob."))
	})
	defer func() { service.afterLiveCommit = nil }()

	if _, err := joinedReplaceText(service, artifactID, "First.\n\nThird.\n", storedOrderAgent); err != nil {
		t.Fatalf("the agent's replacement: %v", err)
	}
	assertStoredOrder(t, service, artifactID)
	requireStoredClasses(t, service, artifactID, above, []bool{true, false, true})
	requireCredited(t, service, artifactID, storedOrderBob, true)
}

// aRepairBetweenTwoWindowCommits: the same two window commits with the block-id backfill's repair
// between them. A repair is no durable row of its own; the shadow keeps it for the classes after
// it, which are measured on a prefix holding it.
func aRepairBetweenTwoWindowCommits(t *testing.T) {
	service, artifactID := threeParagraphService(t)
	service.addConnection(artifactID, 1, storedOrderBob)
	defer service.removeConnection(artifactID, 1)
	first := liveTree(t, service, artifactID).Children[0].ID()
	if first == "" {
		t.Fatal("the document's first block has no id to repeat")
	}
	var stamped int
	service.afterLiveCommit = onFirst(artifactID, func() {
		editAsPeer(t, service, artifactID, replaceRun("Second.", "Second, bob."))
		editAsPeer(t, service, artifactID, appendBlockWithCraftedID(t, "A paragraph repeating the first block's id.\n", first))
		report := service.backfillBlockIDs(context.Background(), artifactID)
		if report.Err != nil {
			t.Errorf("the block-id backfill in the write's window: %v", report.Err)
		}
		stamped = report.Stamped
		editAsPeer(t, service, artifactID, replaceRun("Third.", "Third, bob."))
	})
	defer func() { service.afterLiveCommit = nil }()

	if _, err := joinedReplaceText(service, artifactID, "First.\n\nThird.\n", storedOrderAgent); err != nil {
		t.Fatalf("the agent's replacement: %v", err)
	}
	if stamped == 0 {
		t.Fatal("the backfill stamped nothing in the window, so this row holds no repair")
	}
	assertStoredOrder(t, service, artifactID)
	requireCredited(t, service, artifactID, storedOrderBob, true)
}

// aFlushThatRollsBackAndIsRetried: Bob's window update is held before the store, and a second
// transaction's version flushes it (Ledger.flushThrough measures its class) and then rolls back.
// The measure is kept on the class, so the room's own flush, once the gate opens, stores the
// class that measure gave it.
func aFlushThatRollsBackAndIsRetried(t *testing.T) {
	service, artifactID, entered, release := heldAppendService(t)
	service.addConnection(artifactID, 1, storedOrderBob)
	defer service.removeConnection(artifactID, 1)
	above := storedHead(t, service.store, artifactID)
	removeSecondUnderBob(t, service, artifactID, &service.afterLiveCommit)
	awaitHeldAppend(t, entered)

	rolledBack := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.NamedVersion(ctx, artifactID, "the flush that rolls back", storedOrderAgent); err != nil {
			return err
		}
		return errRolledBackFlush
	})
	if !isRolledBackFlush(rolledBack) {
		t.Fatalf("the second transaction returned %v, want the rollback this row asks for", rolledBack)
	}
	release()
	assertStoredOrder(t, service, artifactID)
	requireStoredClasses(t, service, artifactID, above, []bool{true, false})
	requireCredited(t, service, artifactID, storedOrderBob, false)
}

// aColdRoomLoadingInTheWindow: the write is cold, and Bob opens the document after its fork read
// and types into the paragraph the replacement removes. His update changes a block the write's
// operation changes, after the write's read, so the operation is released and the write commits
// nothing (errForkReleased); his update, stored on a prefix the write left as it was, changes the
// stored text and is credited, where a shadow of the write that never landed would measure it as
// no change.
func aColdRoomLoadingInTheWindow(t *testing.T) {
	service, artifactID := storedOrderService(t)
	closeDocumentRoom(t, service, artifactID)
	above := storedHead(t, service.store, artifactID)
	versions := latestVersionNumber(t, service, artifactID)
	opened := false
	service.afterForkRead = func(room string) {
		if room != artifactID || opened || service.srv.GetDoc(artifactID) != nil {
			return
		}
		opened = true
		editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob, replaceRun("Second.", "Second, bob."))
	}
	defer func() { service.afterForkRead = nil }()

	if _, err := joinedReplaceText(service, artifactID, "First.\n", storedOrderAgent); !errors.Is(err, errForkReleased) {
		t.Fatalf("the agent's replacement answered %v, want it released (%v): Bob typed into the paragraph it removes after its read", err, errForkReleased)
	}
	if !opened {
		t.Fatal("the write found a room at its read, so it was not cold")
	}
	if now := latestVersionNumber(t, service, artifactID); now != versions {
		t.Errorf("the released write left the document at version %d, want it still at %d", now, versions)
	}
	assertStoredOrder(t, service, artifactID)
	requireStoredClasses(t, service, artifactID, above, []bool{true})
	requireCredited(t, service, artifactID, storedOrderBob, true)
}

// aDeleteTypeAndInsertSequence starts with paragraphs A to D: the agent deletes A and B; in the
// window the browser deletes C and D, types into a deleted paragraph, then inserts E and F.
// assertStoredOrder checks every class. The browser's second update rewrites blocks the first
// skipped, so it changes the stored text too.
func aDeleteTypeAndInsertSequence(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "A.\n\nB.\n\nC.\n\nD.\n")
	settleCurrentGeneration(t, service, artifactID)
	service.addConnection(artifactID, 1, storedOrderBob)
	defer service.removeConnection(artifactID, 1)
	above := storedHead(t, service.store, artifactID)
	service.afterLiveCommit = onFirst(artifactID, func() {
		editAsPeer(t, service, artifactID, withoutTopLevelBlocks("C.", "D."))
		editAsPeer(t, service, artifactID, replaceRun("A.", "A, bob."))
		editAsPeer(t, service, artifactID, appendBlocks(t, "E.\n\nF.\n"))
	})
	defer func() { service.afterLiveCommit = nil }()

	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "delete", Find: "A."}, {Op: "delete", Find: "B."},
	}, storedOrderAgent, nil); err != nil {
		t.Fatalf("the agent's two deletions: %v", err)
	}
	assertStoredOrder(t, service, artifactID)
	requireStoredClasses(t, service, artifactID, above, []bool{true, true, true, true})
	requireCredited(t, service, artifactID, storedOrderBob, true)
}

// aStoredBrowserParagraphEditedInTheWindow: a browser's paragraph whose append is held, so the
// write's own flushThrough stored it ahead of the write's rows, and a window edit of that
// paragraph.
func aStoredBrowserParagraphEditedInTheWindow(t *testing.T) {
	service, artifactID, entered, release := heldAppendService(t)
	service.addConnection(artifactID, 1, storedOrderBob)
	defer service.removeConnection(artifactID, 1)
	above := storedHead(t, service.store, artifactID)
	editAsPeer(t, service, artifactID, appendBlocks(t, "Bob's paragraph.\n"))
	awaitHeldAppend(t, entered)
	service.afterLiveCommit = onFirst(artifactID, func() {
		editAsPeer(t, service, artifactID, replaceRun("Bob's paragraph.", "Bob's paragraph, typed into."))
	})
	defer func() { service.afterLiveCommit = nil }()

	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "replace", Find: "First.", With: "First, agent."},
	}, storedOrderAgent, nil); err != nil {
		t.Fatalf("the agent's edit: %v", err)
	}
	release()
	assertStoredOrder(t, service, artifactID)
	if classes := storedClassesAbove(t, service, artifactID, above); len(classes) < 3 || !classes[len(classes)-1] {
		t.Errorf("the stored classes above the write's base are %v, want the window edit of Bob's paragraph stored as a change", classes)
	}
	requireCredited(t, service, artifactID, storedOrderBob, true)
}

// aFlushAfterAForcedCompaction: Bob's window update is held before the store, and every stored
// row is folded into the newest (PgVersioned.Compact with keep 1) once the write has published
// and before that flush. The window's classes were measured by the publish, so the fold reaches
// none of them; their measured class and credit remain unchanged.
func aFlushAfterAForcedCompaction(t *testing.T) {
	service, artifactID, entered, release := heldAppendService(t)
	service.addConnection(artifactID, 1, storedOrderBob)
	defer service.removeConnection(artifactID, 1)
	removeSecondUnderBob(t, service, artifactID, &service.afterLiveCommit)
	awaitHeldAppend(t, entered)

	deleted, err := NewPgVersioned(service.store).Compact(boundedContext(t, 30*time.Second), artifactID, 1)
	if err != nil {
		t.Fatalf("fold the document's stored rows before the flush: %v", err)
	}
	if deleted == 0 {
		t.Fatal("the compaction folded no row away, so this row measures nothing")
	}
	release()
	waitForLandedAppends(t, service, artifactID)
	classes := storedContentChanges(t, service.store, artifactID)
	if len(classes) < 2 || classes[len(classes)-1] {
		t.Errorf("the stored classes are %v, want Bob's window update stored as no change: it changes nothing once stored after the agent's deletion", classes)
	}
	requireCredited(t, service, artifactID, storedOrderBob, false)
}

// theTailRuleInTheWindow: the production tail rule runs between the write's commit and its
// publish, with Bob's window update already in the room. The write's rows are younger than the
// tail, so it preserves the prefix, measured classes and credit.
func theTailRuleInTheWindow(t *testing.T) {
	service, artifactID := storedOrderService(t)
	service.addConnection(artifactID, 1, storedOrderBob)
	defer service.removeConnection(artifactID, 1)
	above := storedHead(t, service.store, artifactID)
	service.afterLiveCommit = onFirst(artifactID, func() {
		editAsPeer(t, service, artifactID, replaceRun("Second.", "Second, bob."))
		versioned, isPg := service.persistence.(*PgVersioned)
		if !isPg {
			t.Errorf("the service's persistence is %T, want the Postgres one a compaction runs on", service.persistence)
			return
		}
		if _, err := versioned.compactRoom(boundedContext(t, 30*time.Second), artifactID, tailRule, true); err != nil {
			t.Errorf("run the production tail rule in the write's window: %v", err)
		}
	})
	defer func() { service.afterLiveCommit = nil }()

	if _, err := joinedReplaceText(service, artifactID, "First.\n", storedOrderAgent); err != nil {
		t.Fatalf("the agent's replacement: %v", err)
	}
	assertStoredOrder(t, service, artifactID)
	requireStoredClasses(t, service, artifactID, above, []bool{true, false})
	requireCredited(t, service, artifactID, storedOrderBob, false)
}

// aBackfillRowAboveTheWritesRows is the two-transaction shape: a block-id backfill whose
// transaction began before the agent's write and whose row commits above the write's, so its row
// is older than the tail while the write's are not. The production tail rule then runs before a
// prompt publish; TestTheTailRuleTouchesNoYoungerRow checks its fold point.
// The measured class and credit must be preserved.
func aBackfillRowAboveTheWritesRows(t *testing.T) {
	service, artifactID := storedOrderService(t)
	service.addConnection(artifactID, 1, storedOrderBob)
	defer service.removeConnection(artifactID, 1)
	first := liveTree(t, service, artifactID).Children[0].ID()
	if first == "" {
		t.Fatal("the document's first block has no id to repeat")
	}
	var backfilled int64
	service.afterLiveCommit = onFirst(artifactID, func() {
		// The backfill's row commits above the write's, and its transaction began before the
		// write, which is what makes its row older than the tail while the write's rows are
		// not; the test writes that age on the row it left, the only thing the tail rule reads
		// of it.
		editAsPeer(t, service, artifactID, appendBlockWithCraftedID(t, "A paragraph repeating the first block's id.\n", first))
		report := service.backfillBlockIDs(context.Background(), artifactID)
		if report.Err != nil || report.Stamped == 0 {
			t.Errorf("the block-id backfill above the write's rows = %+v, want a stamped row", report)
			return
		}
		backfilled = storedHead(t, service.store, artifactID)
		ageUpdateVersions(t, service.store, artifactID, time.Hour, backfilled)
		if _, err := NewPgVersioned(service.store).compactRoom(boundedContext(t, 30*time.Second), artifactID, tailRule, true); err != nil {
			t.Errorf("run the production tail rule above the write's rows: %v", err)
			return
		}
		// The window's commit comes after the fold, so its row stands above the backfill's
		// whichever rows the fold took.
		editAsPeer(t, service, artifactID, replaceRun("Second.", "Second, bob."))
	})
	defer func() { service.afterLiveCommit = nil }()

	if _, err := joinedReplaceText(service, artifactID, "First.\n", storedOrderAgent); err != nil {
		t.Fatalf("the agent's replacement: %v", err)
	}
	if backfilled == 0 {
		t.Fatal("the backfill left no row above the write's, so this row measures nothing")
	}
	waitForLandedAppends(t, service, artifactID)
	assertStoredOrder(t, service, artifactID)
	if classes := storedClassesAbove(t, service, artifactID, backfilled); len(classes) == 0 || classes[len(classes)-1] {
		t.Errorf("the classes stored above the backfill's row are %v, want Bob's window update stored as no change", classes)
	}
	// Bob is credited for the paragraph he appended for the backfill to repair, which is a
	// content change of his; his window update, stored as no change, credits nobody.
	requireCredited(t, service, artifactID, storedOrderBob, true)
}

// aTransactionThatOutlastsTheTail holds the agent's write open past compactTail and then commits
// it, with a prompt publish and the production tail rule run between the commit and that publish.
// Commit-time stamping keeps its rows younger than the tail. The window's class and credit
// must match the write's state.
//
// compactTail is two minutes and no seam shortens it, so this row waits that time for real: it
// runs for a little over two minutes.
func aTransactionThatOutlastsTheTail(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	// The wait below outlasts ygo's idle sweep, which would retire the room under the write.
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	service.addConnection(artifactID, 1, storedOrderBob)
	defer service.removeConnection(artifactID, 1)
	above := storedHead(t, service.store, artifactID)
	service.afterLiveCommit = onFirst(artifactID, func() {
		editAsPeer(t, service, artifactID, replaceRun("Second.", "Second, bob."))
		if _, err := NewPgVersioned(service.store).compactRoom(boundedContext(t, 30*time.Second), artifactID, tailRule, true); err != nil {
			t.Errorf("run the production tail rule in the write's window: %v", err)
		}
	})
	defer func() { service.afterLiveCommit = nil }()

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the agent's write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "delete", Find: "Second."}}, storedOrderAgent, nil); err != nil {
		t.Fatalf("the agent's deletion: %v", err)
	}
	// The write's transaction outlasts the tail. Its own statements keep the connection alive;
	// nothing here waits on another goroutine, so the row cannot hang on anything but the clock.
	waitPastTheTail(t, service, tx)
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the agent's write: %v", err)
	}

	assertStoredOrder(t, service, artifactID)
	requireStoredClasses(t, service, artifactID, above, []bool{true, false})
	requireCredited(t, service, artifactID, storedOrderBob, false)
}

// waitPastTheTail holds tx open until its rows would be older than compactTail on the database's
// clock, reading that clock from the transaction itself rather than from the test's.
func waitPastTheTail(t *testing.T, service *Service, tx pgx.Tx) {
	t.Helper()
	ctx := boundedContext(t, compactTail+time.Minute)
	deadline := time.Now().Add(compactTail + 5*time.Second)
	for time.Now().Before(deadline) {
		if _, err := tx.Exec(ctx, `select pg_sleep(1)`); err != nil {
			t.Fatalf("hold the write's transaction open past the tail: %v", err)
		}
	}
	var age float64
	if err := tx.QueryRow(ctx, `select extract(epoch from (clock_timestamp() - now()))`).Scan(&age); err != nil {
		t.Fatalf("read the write's transaction age: %v", err)
	}
	if age <= compactTail.Seconds() {
		t.Fatalf("the write's transaction is %.1fs old, want more than the %.0fs tail", age, compactTail.Seconds())
	}
}

// aDeletedMiddleParagraphEditedInTheWindow: a three-paragraph document whose middle paragraph the
// agent's ApplyOps deletes, with a browser edit of that paragraph between the commit and the
// publish.
func aDeletedMiddleParagraphEditedInTheWindow(t *testing.T) {
	service, artifactID := threeParagraphService(t)
	service.addConnection(artifactID, 1, storedOrderBob)
	defer service.removeConnection(artifactID, 1)
	above := storedHead(t, service.store, artifactID)
	service.afterLiveCommit = onFirst(artifactID, func() {
		editAsPeer(t, service, artifactID, replaceRun("Second.", "Second, bob."))
	})
	defer func() { service.afterLiveCommit = nil }()

	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "delete", Find: "Second."}}, storedOrderAgent, nil); err != nil {
		t.Fatalf("the agent's deletion of the middle paragraph: %v", err)
	}
	assertStoredOrder(t, service, artifactID)
	requireStoredClasses(t, service, artifactID, above, []bool{true, false})
	requireCredited(t, service, artifactID, storedOrderBob, false)
	before := latestVersionNumber(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	if after := latestVersionNumber(t, service, artifactID); after != before+1 {
		t.Fatalf("the latest version is %d, want the settlement's version %d", after, before+1)
	}
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Equal(authors, []model.Actor{storedOrderAgent}) {
		t.Errorf("the settlement's version names %+v, want the agent alone: Bob's stored update changes nothing", authors)
	}
}

// aParkedDeleteOfTheAgentsText: a browser's delete that waits on the items the agent's write is
// to insert is parked in the room at the write's read point, with a margin-only browser update in
// the window between the write's commit and its publish.
func aParkedDeleteOfTheAgentsText(t *testing.T) {
	parkedAgainstTheWrite(t, func(t *testing.T, service *Service, artifactID string, write *liveWrite) {
		parkDeleteOfTheWritesInsertion(t, service, artifactID, write, "Inserted by the agent.")
	})
}

// aDurableDeleteOfTheAgentsText: the same delete, made durable in the store before the write's
// own rows rather than parked in the room.
func aDurableDeleteOfTheAgentsText(t *testing.T) {
	parkedAgainstTheWrite(t, func(t *testing.T, service *Service, artifactID string, write *liveWrite) {
		parkDeleteOfTheWritesInsertion(t, service, artifactID, write, "Inserted by the agent.")
		waitForLandedAppends(t, service, artifactID)
	})
}

// aParkedStructOnTheWritesItems: a browser's own paragraph that waits on the items the agent's
// write is to insert, parked in the room at the read point, with a margin-only window update.
func aParkedStructOnTheWritesItems(t *testing.T) {
	parkedAgainstTheWrite(t, func(t *testing.T, service *Service, artifactID string, write *liveWrite) {
		parkStructOnTheWritesItems(t, service, artifactID, write)
	})
}

// anAbandonedOperationInTheWindow: the write's first operation inserts text, its second is
// abandoned, and the write is carried through the publish with a browser update in the window
// whose change the document's markdown does not carry (a retyped block id).
func anAbandonedOperationInTheWindow(t *testing.T) {
	service, artifactID := storedOrderService(t)
	service.addConnection(artifactID, 1, storedOrderBob)
	defer service.removeConnection(artifactID, 1)
	above := storedHead(t, service.store, artifactID)
	service.afterLiveCommit = onFirst(artifactID, func() {
		editAsPeer(t, service, artifactID, retypeBlockID("First.", "bob-retyped-first"))
	})
	defer func() { service.afterLiveCommit = nil }()

	err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{
			{Op: "insert", After: "end", Markdown: "Inserted by the agent."},
		}, storedOrderAgent, nil); err != nil {
			return err
		}
		// Refuse the second operation for its missing quote, then verify that the next
		// operation retains the first operation's recorded text.
		if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{
			{Op: "replace", Find: "A phrase the document does not hold.", With: "x"},
		}, storedOrderAgent, nil); err == nil {
			return errNoAbandon
		}
		_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{
			{Op: "replace", Find: "First.", With: "First, agent."},
		}, storedOrderAgent, nil)
		return err
	})
	if err != nil {
		t.Fatalf("the agent's write with an abandoned operation: %v", err)
	}
	assertStoredOrder(t, service, artifactID)
	if classes := storedClassesAbove(t, service, artifactID, above); len(classes) < 2 || classes[len(classes)-1] {
		t.Errorf("the stored classes above the write's base are %v, want the window update stored as no change: the markdown does not carry a block id", classes)
	}
	requireCredited(t, service, artifactID, storedOrderBob, false)
}

// parkedAgainstTheWrite runs the three rows that park a browser's update on the items the agent's
// write is to make: park, where the row parks it, runs with the write open and before its first
// operation, and a browser update lands between the write's commit and its publish, typed into a
// paragraph the write leaves alone. Each stored class is the one its stored prefix measures
// (assertStoredOrder), and the browser's window update is the change it is, credited to him.
func parkedAgainstTheWrite(t *testing.T, park func(t *testing.T, service *Service, artifactID string, write *liveWrite)) {
	service, artifactID := storedOrderService(t)
	service.addConnection(artifactID, 1, storedOrderBob)
	defer service.removeConnection(artifactID, 1)
	above := storedHead(t, service.store, artifactID)
	service.afterLiveCommit = onFirst(artifactID, func() {
		editAsPeer(t, service, artifactID, replaceRun("Second.", "Second, bob."))
	})
	defer func() { service.afterLiveCommit = nil }()

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the agent's write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if err := service.JoinWrite(joined, artifactID); err != nil {
		t.Fatalf("open the transaction's write: %v", err)
	}
	write := joinedLiveWrite(joined, artifactID)
	if write == nil {
		t.Fatal("the transaction holds no write to the document once JoinWrite returned")
	}
	park(t, service, artifactID, write)
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{
		{Op: "insert", After: "end", Markdown: "Inserted by the agent."},
	}, storedOrderAgent, nil); err != nil {
		t.Fatalf("the agent's insertion: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the agent's write: %v", err)
	}

	assertStoredOrder(t, service, artifactID)
	if classes := storedClassesAbove(t, service, artifactID, above); len(classes) < 2 || !classes[len(classes)-1] {
		t.Errorf("the stored classes above the write's base are %v, want the write's row and the window update, which is the change it is", classes)
	}
	requireCredited(t, service, artifactID, storedOrderBob, true)
}

// parkDeleteOfTheWritesInsertion parks in the room a browser's deletion of the text the write is
// about to insert: the browser makes it on a copy of the room decoded as the write's own client
// (buildFork), where the write's insertion already stands, so the room, which lacks the write's
// items, parks the deletion whole.
func parkDeleteOfTheWritesInsertion(t *testing.T, service *Service, artifactID string, write *liveWrite, text string) {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident")
	}
	scratch, err := buildFork(write.clientID, crdt.EncodeStateAsUpdateV1(room, nil))
	if err != nil {
		t.Fatalf("decode the room as the write's client: %v", err)
	}
	appendParagraph(t, scratch, text)
	browser := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(browser, crdt.EncodeStateAsUpdateV1(scratch, nil), nil); err != nil {
		t.Fatalf("give the browser what the write is to insert: %v", err)
	}
	predicted := browser.StateVector()
	fragment := browser.GetXmlFragment(fragmentName)
	browser.Transact(func(txn *crdt.Transaction) {
		fragment.Delete(txn, childCount(fragment)-1, 1)
	})
	applyParked(t, room, crdt.EncodeStateAsUpdateV1(browser, predicted))
}

// parkStructOnTheWritesItems parks in the room a browser's own paragraph written after what the
// write is to insert, so it waits on the write's items.
func parkStructOnTheWritesItems(t *testing.T, service *Service, artifactID string, write *liveWrite) {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident")
	}
	scratch, err := buildFork(write.clientID, crdt.EncodeStateAsUpdateV1(room, nil))
	if err != nil {
		t.Fatalf("decode the room as the write's client: %v", err)
	}
	appendParagraph(t, scratch, "Inserted by the agent.")
	browser := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(browser, crdt.EncodeStateAsUpdateV1(scratch, nil), nil); err != nil {
		t.Fatalf("give the browser what the write is to insert: %v", err)
	}
	predicted := browser.StateVector()
	appendParagraph(t, browser, "Bob's paragraph after the agent's.")
	applyParked(t, room, crdt.EncodeStateAsUpdateV1(browser, predicted))
}

// appendParagraph appends a paragraph holding text to doc's fragment.
func appendParagraph(t *testing.T, doc *crdt.Doc, text string) {
	t.Helper()
	fragment := doc.GetXmlFragment(fragmentName)
	doc.Transact(func(txn *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		fragment.InsertElement(txn, childCount(fragment), paragraph)
		run := crdt.NewYXmlText()
		paragraph.InsertText(txn, 0, run)
		run.Insert(txn, 0, text, nil)
	})
}

// withoutTopLevelBlocks removes every top-level block whose own text is one of texts, which is
// what a browser's deletion of those paragraphs writes.
func withoutTopLevelBlocks(texts ...string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		out := &pmdoc.Node{Type: tree.Type, Attrs: tree.Attrs}
		for _, child := range tree.Children {
			if !slices.Contains(texts, blockOwnText(child)) {
				out.Children = append(out.Children, child)
			}
		}
		return out
	}
}

// threeParagraphService is a document service holding three paragraphs, settled, with settlement
// left to the test.
func threeParagraphService(t *testing.T) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n\nThird.\n")
	settleCurrentGeneration(t, service, artifactID)
	return service, artifactID
}

// storedClassesAbove is, in version order, whether each stored update of the document above
// version was stored as a change to its content.
func storedClassesAbove(t *testing.T, service *Service, artifactID string, above int64) []bool {
	t.Helper()
	rows, err := service.store.Pool.Query(context.Background(), `
		select content_changed from doc_updates where artifact_id = $1 and version > $2 order by version
	`, artifactID, above)
	if err != nil {
		t.Fatalf("read the stored updates' classes: %v", err)
	}
	defer rows.Close()
	var classes []bool
	for rows.Next() {
		var changed bool
		if err := rows.Scan(&changed); err != nil {
			t.Fatalf("read a stored update's class: %v", err)
		}
		classes = append(classes, changed)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored updates' classes: %v", err)
	}
	return classes
}

// requireStoredClasses fails unless the classes stored above the write's base are want.
func requireStoredClasses(t *testing.T, service *Service, artifactID string, above int64, want []bool) {
	t.Helper()
	waitForLandedAppends(t, service, artifactID)
	if got := storedClassesAbove(t, service, artifactID, above); !slices.Equal(got, want) {
		t.Errorf("the classes stored above version %d are %v, want %v", above, got, want)
	}
}

// requireCredited fails unless the document's pending authors hold actor exactly when credited
// says: a class stored as no change credits nobody.
func requireCredited(t *testing.T, service *Service, artifactID string, actor model.Actor, credited bool) {
	t.Helper()
	authors := pendingAuthorRows(t, service.store, artifactID)
	if slices.Contains(authors, actor) != credited {
		t.Errorf("the document's pending authors are %v, want %s credited = %t", authors, actor.ID, credited)
	}
}

// errRolledBackFlush ends the transaction of the flush-that-rolls-back row, and errNoAbandon the
// abandon row's write where its second operation was not refused.
var (
	errRolledBackFlush = errRow("test: roll the flush back")
	errNoAbandon       = errRow("test: the operation this row abandons was not refused")
)

type errRow string

func (e errRow) Error() string { return string(e) }

func isRolledBackFlush(err error) bool {
	return err != nil && err.Error() == string(errRolledBackFlush)
}

// shadowReadWithin is how long a row below gives a flush or a rebuild to return while the shared
// pool has no connection free. A read on the caller's own connection or on the rooms pool answers
// in milliseconds; one that waits for a connection of the shared pool answers only once the row
// lets its connections go.
const shadowReadWithin = 10 * time.Second

// A window class that another transaction's flush stores is measured on that transaction's own
// connection (Ledger.flushThrough, roomShadow.readPrefix). The flush runs under the pool's
// nested-acquire guard and with every other connection of the shared pool held, between the
// agent's commit and its publish, while the room's own append of Bob's update is held. The flush
// returns, its transaction keeps the statement_timeout it had, no measure departs, and Bob's
// update into the paragraph the agent removed is stored as no change and credits nobody.
func TestAFlushMeasuresTheWindowOnTheConnectionItHolds(t *testing.T) {
	t.Parallel()
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 2, 0, 0
	})
	service, artifactID, entered, release := heldAppendServiceOn(t, database)
	service.addConnection(artifactID, 1, storedOrderBob)
	defer service.removeConnection(artifactID, 1)
	above := storedHead(t, service.store, artifactID)
	service.afterLiveCommit = onFirst(artifactID, func() {
		editAsPeer(t, service, artifactID, replaceRun("Second.", "Second, bob."))
		awaitHeldAppend(t, entered)
		flush := openWindowFlush(t, service, artifactID)
		defer flush.discard()
		if _, err := service.store.Pool.Exec(flush.ctx, `select 1`); !errors.Is(err, poolguard.ErrNestedAcquire) {
			t.Errorf("a second shared connection inside the flush's transaction = %v, want ErrNestedAcquire: the guard this row leans on is not armed", err)
			return
		}
		before := statementTimeoutIn(t, flush)
		letGo := holdSharedConnections(t, service.store, 1)
		done := flush.start(artifactID)
		flushed, returned := testwait.Within(done, shadowReadWithin)
		letGo()
		if !returned {
			flushed = testwait.Receive(t, "the flush to return once the shared pool's connections were let go", done)
			t.Errorf("the flush did not return within %s while its transaction held one shared connection and the row the other: its measure waited for a second", shadowReadWithin)
		}
		if flushed != nil {
			t.Errorf("the flush of the write's window: %v", flushed)
			return
		}
		if after := statementTimeoutIn(t, flush); after != before {
			t.Errorf("the flush's transaction runs at statement_timeout %s after its measure, want the %s it had before", after, before)
		}
		if err := flush.ledger.Commit(flush.ctx); err != nil {
			t.Errorf("commit the flush's transaction: %v", err)
		}
	})
	defer func() { service.afterLiveCommit = nil }()

	if _, err := joinedReplaceText(service, artifactID, "First.\n", storedOrderAgent); err != nil {
		t.Fatalf("the agent's replacement: %v", err)
	}
	release()
	requireStoredClasses(t, service, artifactID, above, []bool{true, false})
	requireCredited(t, service, artifactID, storedOrderBob, false)
	if causes := service.shadowMeasures.byCause(); len(causes) > 0 {
		t.Errorf("the shadow's measures departed %v, want none: the flush's measure reads on the transaction it holds", causes)
	}
}

// A measure whose caller holds no connection, the publish's (measureWindow), reads the write's
// prefix on the rooms pool (roomShadow.readPrefix). With every connection of the shared pool held,
// the rebuild returns the document as it stood at the prefix, without the agent's edit stored
// above it.
func TestARebuildWithNoConnectionHeldReadsOnTheRoomsPool(t *testing.T) {
	t.Parallel()
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 2, 0, 0
	})
	artifactID := createDocument(t, database, "# First")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	prefix := storedHead(t, database, artifactID)
	if _, err := joinedReplaceText(service, artifactID, "First.\n\nSecond, later.\n", storedOrderAgent); err != nil {
		t.Fatalf("the agent's replacement: %v", err)
	}
	if head := storedHead(t, database, artifactID); head <= prefix {
		t.Fatalf("the agent's replacement left the head at %d, want rows above the prefix %d for the rebuild to leave out", head, prefix)
	}
	shadow := &roomShadow{service: service, room: artifactID, prefix: persistence.Version(prefix), readBound: shadowReadBound}

	type rebuild struct {
		doc *crdt.Doc
		err error
	}
	letGo := holdSharedConnections(t, database, 2)
	done := make(chan rebuild, 1)
	go func() {
		shadow.mu.Lock()
		defer shadow.mu.Unlock()
		doc, err := shadow.rebuilt(prefixRead{ctx: context.Background()}, artifactID)
		done <- rebuild{doc: doc, err: err}
	}()
	got, returned := testwait.Within(done, shadowReadWithin)
	letGo()
	if !returned {
		got = testwait.Receive(t, "the rebuild to return once the shared pool's connections were let go", done)
		t.Errorf("the rebuild did not return within %s while the row held every shared connection: it read on the shared pool", shadowReadWithin)
	}
	if got.err != nil {
		t.Fatalf("rebuild the write's state at version %d with every shared connection held: %v", prefix, got.err)
	}
	if markdown := shadow.markdown(got.doc, true, pmdoc.CurrentSchemaContext()); markdown == nil || *markdown != "First.\n\nSecond.\n" {
		t.Errorf("the rebuild at version %d renders %v, want the document as it stood there: %q", prefix, markdown, "First.\n\nSecond.\n")
	}
}

// A measure on its caller's connection that runs past its bound fails the measure alone
// (roomShadow.readPrefix): the read runs in a savepoint under a statement_timeout of the bound, and
// the transaction rolls back to that savepoint. A transaction of the row locks doc_updates, so the
// read waits past the bound. Bob's update is stored as the room's observer recorded it, counted as
// a rebuild that failed, and the flush's transaction goes on under the statement_timeout it had and
// commits it.
func TestAFlushWhoseMeasurePassesItsBoundStillCommits(t *testing.T) {
	t.Parallel()
	service, artifactID, entered, release := heldAppendService(t)
	service.addConnection(artifactID, 1, storedOrderBob)
	defer service.removeConnection(artifactID, 1)
	above := storedHead(t, service.store, artifactID)
	service.afterLiveCommit = onFirst(artifactID, func() {
		editAsPeer(t, service, artifactID, replaceRun("Second.", "Second, bob."))
		awaitHeldAppend(t, entered)
		flush := openWindowFlush(t, service, artifactID)
		defer flush.discard()
		shadow := residentShadow(service, artifactID)
		if shadow == nil {
			t.Error("no shadow is resident in the write's window, so no measure here reads its prefix")
			return
		}
		shadow.mu.Lock()
		shadow.readBound = 100 * time.Millisecond
		shadow.mu.Unlock()
		before := statementTimeoutIn(t, flush)
		letGo := lockDocUpdates(t, service.store)
		done := flush.start(artifactID)
		departed := testwait.Holds(shadowReadWithin, testwait.Poll, func() bool { return service.shadowMeasures.rebuildFailed.Load() > 0 })
		letGo()
		flushed := testwait.Receive(t, "the flush to return once doc_updates was let go", done)
		if !departed {
			t.Errorf("no measure failed within %s while doc_updates was locked past its %s bound", shadowReadWithin, 100*time.Millisecond)
		}
		if flushed != nil {
			t.Errorf("the flush failed once its measure ran past its bound: %v; the measure's failure must leave the flush's transaction as it was", flushed)
			return
		}
		if after := statementTimeoutIn(t, flush); after != before {
			t.Errorf("the flush's transaction runs at statement_timeout %s after its measure, want the %s it had before", after, before)
		}
		if err := flush.ledger.Commit(flush.ctx); err != nil {
			t.Errorf("the flush's transaction did not commit after its measure ran past its bound: %v", err)
		}
	})
	defer func() { service.afterLiveCommit = nil }()

	if _, err := joinedReplaceText(service, artifactID, "First.\n", storedOrderAgent); err != nil {
		t.Fatalf("the agent's replacement: %v", err)
	}
	release()
	requireStoredClasses(t, service, artifactID, above, []bool{true, true})
	requireCredited(t, service, artifactID, storedOrderBob, true)
	if causes := service.shadowMeasures.byCause(); len(causes) != 1 || causes[shadowCauseRebuildFailed] != 1 {
		t.Errorf("the shadow's measures departed %v, want one %q", causes, shadowCauseRebuildFailed)
	}
}

// TestAPrefixReadOnAHeldConnectionEndsAtItsOneBound: one bound covers the whole read of a write's
// prefix on its caller's connection, so a statement that waits for a lock fails at what the bound
// has left once the statements before it have taken their time, not after a bound of its own. The
// read's first statement, the head's, is slowed past most of the bound, and doc_guarded_ranges,
// which the head does not read and the statement after it does, is then locked, so that statement
// waits.
func TestAPrefixReadOnAHeldConnectionEndsAtItsOneBound(t *testing.T) {
	t.Parallel()
	const (
		bound = 3 * time.Second
		slow  = 2400 * time.Millisecond
		slack = 1200 * time.Millisecond
	)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	prefix := storedHead(t, database, artifactID)
	shadow := &roomShadow{service: service, room: artifactID, prefix: persistence.Version(prefix), readBound: bound}

	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the caller's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	letGo := func() {}
	defer func() { letGo() }()
	conn := &stallingConn{shadowConn: tx, before: func(statement int) {
		switch statement {
		case 1:
			time.Sleep(slow)
		case 2:
			locker, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that locks doc_guarded_ranges: %v", err)
			}
			letGo = func() { _ = locker.Rollback(ctx) }
			if _, err := locker.Exec(ctx, `lock table doc_guarded_ranges in access exclusive mode`); err != nil {
				t.Fatalf("lock doc_guarded_ranges: %v", err)
			}
		}
	}}

	start := time.Now()
	_, err = shadow.readPrefix(prefixRead{ctx: ctx, conn: conn})
	took := time.Since(start)
	letGo()
	if err == nil {
		t.Fatal("the read of the prefix answered while doc_updates was locked past its bound, want its failure")
	}
	if conn.statements < 2 {
		t.Fatalf("the read made %d statements before it failed (%v), want the one slowed and the one that waits", conn.statements, err)
	}
	if took > bound+slack {
		t.Errorf("the read failed after %s (%v), want within its one bound of %s: the statement that waited took a bound of its own", took, err, bound)
	}
	var one int
	if err := tx.QueryRow(ctx, `select 1`).Scan(&one); err != nil {
		t.Errorf("the caller's transaction after the read: %v", err)
	}
}

type stallingConn struct {
	shadowConn
	before     func(statement int)
	statements int
}

func (c *stallingConn) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.statements++
	c.before(c.statements)
	return c.shadowConn.Query(ctx, sql, args...)
}

func (c *stallingConn) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.statements++
	c.before(c.statements)
	return c.shadowConn.QueryRow(ctx, sql, args...)
}

// statementTimeoutIn is the statement_timeout in force in the flush's transaction.
func statementTimeoutIn(t *testing.T, flush *windowFlush) string {
	t.Helper()
	var timeout string
	if err := flush.tx.QueryRow(flush.ctx, `select current_setting('statement_timeout')`).Scan(&timeout); err != nil {
		t.Fatalf("read the flush transaction's statement_timeout: %v", err)
	}
	return timeout
}

// lockDocUpdates holds doc_updates in access exclusive mode in a transaction of its own, so every
// read of a document's stored rows waits, and answers what lets it go.
func lockDocUpdates(t *testing.T, database *store.Store) (letGo func()) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that locks doc_updates: %v", err)
	}
	if _, err := tx.Exec(ctx, `lock table doc_updates in access exclusive mode`); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("lock doc_updates: %v", err)
	}
	return func() { _ = tx.Rollback(ctx) }
}

// windowFlush is a transaction of its own that stores a room's updates through a read of the room,
// as a version or an operation of another write does (Ledger.flushThrough), under a context that
// carries the pool's nested-acquire guard. It holds the document's lock, as those callers do.
type windowFlush struct {
	ctx    context.Context
	tx     pgx.Tx
	ledger *Ledger
	point  roomPoint
}

func openWindowFlush(t *testing.T, service *Service, artifactID string) *windowFlush {
	t.Helper()
	ctx := poolguard.WithTransactionTracking(context.Background())
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the flush's transaction: %v", err)
	}
	joined, ledger := service.Join(ctx, tx)
	flush := &windowFlush{ctx: joined, tx: tx, ledger: ledger}
	if err := lockDocumentRoom(joined, tx, artifactID); err != nil {
		flush.discard()
		t.Fatalf("lock the document in the flush's transaction: %v", err)
	}
	if _, flush.point, _, err = service.readPoint(artifactID, service.srv.GetDoc(artifactID)); err != nil {
		flush.discard()
		t.Fatalf("read the room: %v", err)
	}
	return flush
}

// start flushes the room through the read in a goroutine and answers the channel its error comes on.
func (f *windowFlush) start(artifactID string) <-chan error {
	done := make(chan error, 1)
	go func() { done <- f.ledger.flushThrough(f.ctx, f.tx, artifactID, f.point) }()
	return done
}

// discard rolls back what the flush has not committed.
func (f *windowFlush) discard() {
	f.ledger.Discard()
	_ = f.tx.Rollback(f.ctx)
}

// holdSharedConnections takes count connections of database's shared pool and answers what gives
// them back.
func holdSharedConnections(t *testing.T, database *store.Store, count int) (letGo func()) {
	t.Helper()
	var held []*pgxpool.Conn
	letGo = func() {
		for _, conn := range held {
			conn.Release()
		}
		held = nil
	}
	for range count {
		conn, err := database.Pool.Acquire(context.Background())
		if err != nil {
			letGo()
			t.Fatalf("hold a shared connection: %v", err)
		}
		held = append(held, conn)
	}
	return letGo
}

// heldAppendServiceOn is heldAppendService on database.
func heldAppendServiceOn(t *testing.T, database *store.Store) (service *Service, artifactID string, entered <-chan struct{}, release func()) {
	t.Helper()
	artifactID = createDocument(t, database, "# First")
	enteredCh := make(chan struct{})
	releaseCh := make(chan struct{})
	held := &blockingFirstAppendStore{VersionedStore: NewPgVersioned(database), entered: enteredCh, release: releaseCh}
	service = New(Deps{
		Store:       database,
		Persistence: held,
		Events:      events.NewBroker(),
		Identity:    headerIdentity(database),
		Origins:     testOrigins,
		Settle:      time.Hour,
	})
	release = func() {
		if held.released.CompareAndSwap(false, true) {
			close(releaseCh)
		}
	}
	testcleanup.Add(t, release)
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	return service, artifactID, enteredCh, release
}
