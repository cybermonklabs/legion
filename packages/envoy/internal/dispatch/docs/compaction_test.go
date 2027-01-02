//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestATailCompactionFoldsOnlyTheRowsOlderThanTheTail(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	for _, test := range []struct {
		name           string
		agedUpTo       int64
		cursor         int64
		outcome        compactOutcome
		rows           int
		contentChanged bool
	}{
		{name: "every row young", agedUpTo: 0, cursor: 2, outcome: compactNothing, rows: 5},
		{name: "old rows the cursor covers below young ones", agedUpTo: 3, cursor: 2, outcome: compactCompacted, rows: 3, contentChanged: false},
		{name: "old rows past the cursor below young ones", agedUpTo: 3, cursor: 1, outcome: compactCompacted, rows: 3, contentChanged: true},
		{name: "every row old", agedUpTo: 5, cursor: 2, outcome: compactCompacted, rows: 1, contentChanged: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			artifactID := createDocument(t, database, "one")
			writer := newProofHistory(t, 101)
			for index, write := range []struct {
				markdown string
				content  bool
			}{
				{"one\n", true}, {"one\n\ntwo\n", true}, {"one\n\ntwo\n", false}, {"one\n\ntwo\n", false}, {"three\n", true},
			} {
				if _, err := versioned.AppendUpdatesWithCredit(context.Background(), artifactID, []BrowserUpdate{{Update: writer.write(write.markdown), ContentChanged: write.content}}); err != nil {
					t.Fatalf("append update %d: %v", index+1, err)
				}
			}
			setSettlementCursor(t, database, artifactID, test.cursor)
			ageUpdatesThrough(t, database, artifactID, test.agedUpTo, time.Hour)
			before, reading := storedRows(t, database, artifactID), storedReading(t, versioned, artifactID)

			result := compactUnderTail(t, versioned, artifactID)
			if result.outcome != test.outcome || result.deleted != 5-test.rows {
				t.Fatalf("compaction = %+v, want outcome %d with %d rows deleted", result, test.outcome, 5-test.rows)
			}
			if test.outcome == compactNothing {
				requireRowsAsStored(t, database, artifactID, before)
			} else {
				after := requireCompactedFrom(t, database, artifactID, before, test.agedUpTo, test.cursor)
				if after[0].contentChanged != test.contentChanged {
					t.Fatalf("the folded row's content_changed = %v, want %v", after[0].contentChanged, test.contentChanged)
				}
			}
			if rows := storedUpdateCount(t, database, artifactID); rows != test.rows {
				t.Fatalf("compaction left %d rows, want %d", rows, test.rows)
			}
			if got := storedReading(t, versioned, artifactID); got != reading {
				t.Fatalf("the compacted document reads\n%s\nwant\n%s", got, reading)
			}
		})
	}
}

func TestARoomCloseCompactionFoldsOnlyTheRowsOlderThanTheTail(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	foldPoint := writeRoomRows(t, service, artifactID)
	ageUpdatesThrough(t, service.store, artifactID, foldPoint, time.Hour)
	before, cursor := storedRows(t, service.store, artifactID), settlementCursor(t, service.store, artifactID)
	reading := storedReading(t, NewPgVersioned(service.store), artifactID)

	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict the document's room: %v", err)
	}
	requireCompactedFrom(t, service.store, artifactID, before, foldPoint, cursor)
	if got := storedReading(t, NewPgVersioned(service.store), artifactID); got != reading {
		t.Fatalf("the compacted document reads\n%s\nwant\n%s", got, reading)
	}
	if got, err := service.Text(context.Background(), artifactID); err != nil || got != "First.\n\nSecond.\n\nThird.\n" {
		t.Fatalf("text after the room's close = %q (%v), want the three paragraphs", got, err)
	}
}

func TestARoomCloseCompactionLeavesABusyDocumentForALaterCompaction(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	foldPoint := writeRoomRows(t, service, artifactID)
	ageUpdatesThrough(t, service.store, artifactID, foldPoint, time.Hour)
	before, cursor := storedRows(t, service.store, artifactID), settlementCursor(t, service.store, artifactID)

	ctx := context.Background()
	unlock := holdDocumentLock(t, service.store, artifactID)
	if err := service.Evict(ctx, artifactID); err != nil {
		t.Fatalf("evict the document's room: %v", err)
	}
	unlock()
	requireRowsAsStored(t, service.store, artifactID, before)
	if result := compactUnderTail(t, service.persistence.(*PgVersioned), artifactID); result.outcome != compactCompacted {
		t.Fatalf("the later compaction = %+v, want it compacted", result)
	}
	requireCompactedFrom(t, service.store, artifactID, before, foldPoint, cursor)
}

func TestAFailedRoomsEvictionCompactionWaitsForTheLockAndFoldsOnlyOldRows(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	foldPoint := writeRoomRows(t, service, artifactID)
	ageUpdatesThrough(t, service.store, artifactID, foldPoint, time.Hour)
	before, cursor := storedRows(t, service.store, artifactID), settlementCursor(t, service.store, artifactID)
	reading := storedReading(t, NewPgVersioned(service.store), artifactID)

	ctx := context.Background()
	unlock := holdDocumentLock(t, service.store, artifactID)
	service.failRoom(artifactID, errors.New("test: fail the room"))
	waitFor(t, 10*time.Second, "the failed room's compaction to wait for the document's lock", func() bool {
		return documentRoomLockWaiting(t, ctx, service.store, artifactID)
	})
	requireRowsAsStored(t, service.store, artifactID, before)
	unlock()
	recoveryCtx, cancel := context.WithTimeout(ctx, recoveryBound)
	defer cancel()
	if err := service.awaitRoomRecovery(recoveryCtx, artifactID); err != nil {
		t.Fatalf("wait for the failed room's recovery: %v", err)
	}
	requireCompactedFrom(t, service.store, artifactID, before, foldPoint, cursor)
	if got := storedReading(t, NewPgVersioned(service.store), artifactID); got != reading {
		t.Fatalf("the compacted document reads\n%s\nwant\n%s", got, reading)
	}
	if got, err := service.Text(ctx, artifactID); err != nil || got != "First.\n\nSecond.\n\nThird.\n" {
		t.Fatalf("text after the room's recovery = %q (%v), want the three paragraphs", got, err)
	}
}

func TestACompactionDropsItsFoldWhenAPruneRunsInsideIt(t *testing.T) {
	t.Parallel()
	database, versioned, artifactID := newHeldCompactionDocument(t)
	var left []updateRow
	var reading string
	duringCompactionFold(versioned, artifactID, func() {
		if err := versioned.PruneAfter(context.Background(), artifactID, 2, nil); err != nil {
			t.Fatalf("prune to version 2: %v", err)
		}
		left, reading = storedRows(t, database, artifactID), storedReading(t, versioned, artifactID)
	})
	if result := compactUnderTail(t, versioned, artifactID); result.outcome != compactDropped {
		t.Fatalf("compaction across a prune = %+v, want it dropped", result)
	}
	requireRowsAsStored(t, database, artifactID, left)
	cursor := settlementCursor(t, database, artifactID)
	if result := compactUnderTail(t, versioned, artifactID); result.outcome != compactCompacted || result.deleted != 1 {
		t.Fatalf("the next compaction = %+v, want the pruned rows folded", result)
	}
	requireCompactedFrom(t, database, artifactID, left, 2, cursor)
	if got := storedReading(t, versioned, artifactID); got != reading {
		t.Fatalf("the compacted document reads\n%s\nwant the pruned one\n%s", got, reading)
	}
}

func TestACompactionFinishesAStrandedPruneAndFoldsOnTheNextAttempt(t *testing.T) {
	t.Parallel()
	database, versioned, artifactID := newHeldCompactionDocument(t)
	var stored []updateRow
	var reading string
	duringCompactionFold(versioned, artifactID, func() {
		if _, err := database.Pool.Exec(context.Background(), `
			insert into doc_checkpoints (artifact_id, ceiling, state) values ($1, 3, null)
		`, artifactID); err != nil {
			t.Fatalf("strand a prune checkpoint: %v", err)
		}
		stored, reading = storedRows(t, database, artifactID), storedReading(t, versioned, artifactID)
	})
	if result := compactUnderTail(t, versioned, artifactID); result.outcome != compactDropped {
		t.Fatalf("compaction across a stranded prune = %+v, want it dropped", result)
	}
	var checkpoints int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_checkpoints where artifact_id = $1`, artifactID).Scan(&checkpoints); err != nil {
		t.Fatalf("count prune checkpoints: %v", err)
	}
	if checkpoints != 0 {
		t.Fatalf("%d prune checkpoints remain, want the compaction to have finished the prune", checkpoints)
	}
	left := stored[:3]
	requireRowsAsStored(t, database, artifactID, left)
	cursor := settlementCursor(t, database, artifactID)
	if result := compactUnderTail(t, versioned, artifactID); result.outcome != compactCompacted || result.deleted != 2 {
		t.Fatalf("the next compaction = %+v, want the rows the prune left folded", result)
	}
	requireCompactedFrom(t, database, artifactID, left, 3, cursor)
	if got := storedReading(t, versioned, artifactID); got != reading {
		t.Fatalf("the compacted document reads\n%s\nwant the pruned one\n%s", got, reading)
	}
}

func TestACompactionDropsItsFoldWhenARebuildRunsInsideIt(t *testing.T) {
	t.Parallel()
	database, versioned, artifactID := newHeldCompactionDocument(t)
	var left []updateRow
	duringCompactionFold(versioned, artifactID, func() {
		ctx := context.Background()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the rebuild: %v", err)
		}
		defer tx.Rollback(ctx)
		if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
			t.Fatalf("lock the document: %v", err)
		}
		stored, err := readHistoryHead(ctx, tx, artifactID)
		if err != nil {
			t.Fatalf("read the head and the generation the rebuild replaces: %v", err)
		}
		if _, err := versioned.RebuildTx(ctx, tx, artifactID, persistence.Version(stored.head), stored.generation, newProofHistory(t, 303).write("rebuilt\n"), judged(t, versioned, tx, artifactID)); err != nil {
			t.Fatalf("rebuild the document: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the rebuild: %v", err)
		}
		left = storedRows(t, database, artifactID)
	})
	if result := compactUnderTail(t, versioned, artifactID); result.outcome != compactDropped {
		t.Fatalf("compaction across a rebuild = %+v, want it dropped", result)
	}
	requireRowsAsStored(t, database, artifactID, left)
	if got := docMarkdown(loadDocument(t, versioned, artifactID).Doc); got != "rebuilt\n" {
		t.Fatalf("the rebuilt document reads %q, want the rebuild's", got)
	}
}

func TestACompactionDropsItsFoldWhenADeleteRunsInsideIt(t *testing.T) {
	t.Parallel()
	database, versioned, artifactID := newHeldCompactionDocument(t)
	duringCompactionFold(versioned, artifactID, func() {
		if err := versioned.Delete(context.Background(), artifactID); err != nil {
			t.Fatalf("delete the document: %v", err)
		}
	})
	if result := compactUnderTail(t, versioned, artifactID); result.outcome != compactDropped {
		t.Fatalf("compaction across a delete = %+v, want it dropped", result)
	}
	if rows := storedUpdateCount(t, database, artifactID); rows != 0 {
		t.Fatalf("the deleted document holds %d rows after the compaction, want none", rows)
	}
}

func TestACompactionDropsItsFoldWhenAnotherProcessCompactsInsideIt(t *testing.T) {
	t.Parallel()
	database, versioned, artifactID := newHeldCompactionDocument(t)
	reading := storedReading(t, versioned, artifactID)
	var left []updateRow
	duringCompactionFold(versioned, artifactID, func() {
		other := newTakingProcess(database)
		if result := compactUnderTail(t, other, artifactID); result.outcome != compactCompacted {
			t.Fatalf("the other process's compaction = %+v, want it compacted", result)
		}
		left = storedRows(t, database, artifactID)
	})
	if result := compactUnderTail(t, versioned, artifactID); result.outcome != compactDropped {
		t.Fatalf("compaction across another process's = %+v, want it dropped", result)
	}
	requireRowsAsStored(t, database, artifactID, left)
	if got := storedReading(t, versioned, artifactID); got != reading {
		t.Fatalf("the document reads\n%s\nwant\n%s", got, reading)
	}
}

func TestACompactionDropsItsFoldWhenAnOlderBuildCompactsInsideIt(t *testing.T) {
	t.Parallel()
	database, versioned, artifactID := newHeldCompactionDocument(t)
	reading := storedReading(t, versioned, artifactID)
	var left []updateRow
	duringCompactionFold(versioned, artifactID, func() {
		if deleted := compactAsTheBuildBefore(t, database, artifactID); deleted != 4 {
			t.Fatalf("the older build's compaction deleted %d rows, want 4", deleted)
		}
		left = storedRows(t, database, artifactID)
	})
	if result := compactUnderTail(t, versioned, artifactID); result.outcome != compactDropped {
		t.Fatalf("compaction across an older build's = %+v, want it dropped", result)
	}
	requireRowsAsStored(t, database, artifactID, left)
	if got := storedReading(t, versioned, artifactID); got != reading {
		t.Fatalf("the document reads\n%s\nwant\n%s", got, reading)
	}
}

func TestACompactionReadsTheCursorASettlementMovedInsideIt(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n")
	if _, err := joinedReplaceText(service, artifactID, "Second.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("write a content update: %v", err)
	}
	rows := storedRows(t, service.store, artifactID)
	foldPoint := rows[len(rows)-1].version
	if before := settlementCursor(t, service.store, artifactID); before >= foldPoint {
		t.Fatalf("the cursor stands at %d before the settlement, want it below the head %d", before, foldPoint)
	}
	ageUpdatesThrough(t, service.store, artifactID, everyVersion, time.Hour)
	persist := service.persistence.(*PgVersioned)
	var settled []updateRow
	var cursor int64
	duringCompactionFold(persist, artifactID, func() {
		settleCurrentGeneration(t, service, artifactID)
		settled, cursor = storedRows(t, service.store, artifactID), settlementCursor(t, service.store, artifactID)
	})
	if result := compactUnderTail(t, persist, artifactID); result.outcome != compactCompacted {
		t.Fatalf("compaction across a settlement = %+v, want it compacted", result)
	}
	if cursor < foldPoint {
		t.Fatalf("the settlement left the cursor at %d, want it at or past the fold point %d", cursor, foldPoint)
	}
	after := requireCompactedFrom(t, service.store, artifactID, settled, foldPoint, cursor)
	if after[0].contentChanged {
		t.Fatal("the folded row claims content past the cursor the settlement moved")
	}
	versions := nextVersionNumber(t, service.store, artifactID)
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict the compacted document: %v", err)
	}
	if got, err := service.Text(context.Background(), artifactID); err != nil || got != "Second.\n" {
		t.Fatalf("text after compaction = %q (%v), want the replacement", got, err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if again := nextVersionNumber(t, service.store, artifactID); again != versions {
		t.Fatalf("a settlement after the compaction wrote version %d, want none past %d", again-1, versions-1)
	}
}

// If this test fails because it is brittle, delete it.
func TestACompactionSkipsAnUnfoldableLogUntilItChanges(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)

	rows, writer := unfoldableHistory()
	text := writer.GetText("t")
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	versioned.logger = logger
	shrinkPendingItems(t, nil, versioned)
	artifactID := createDocument(t, database, "unfoldable")
	for index, row := range rows {
		if _, err := versioned.AppendUpdate(context.Background(), artifactID, row); err != nil {
			t.Fatalf("append update %d: %v", index+1, err)
		}
	}
	ageUpdatesThrough(t, database, artifactID, everyVersion, time.Hour)
	stored := storedRows(t, database, artifactID)
	folds := 0
	versioned.duringCompactionFold = func(string) { folds++ }
	const logged = "compaction leaves them as stored"

	for attempt, want := range []int{1, 1} {
		if result := compactUnderTail(t, versioned, artifactID); result.outcome != compactUnfoldable {
			t.Fatalf("compaction %d = %+v, want the rows left as unfoldable", attempt+1, result)
		}
		if folds != want || strings.Count(logs.String(), logged) != 1 {
			t.Fatalf("after compaction %d: %d folds and %d log lines, want %d folds and one line:\n%s",
				attempt+1, folds, strings.Count(logs.String(), logged), want, logs.String())
		}
		requireRowsAsStored(t, database, artifactID, stored)
	}

	before := writer.StateVector()
	writer.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "z", nil) })
	if _, err := versioned.AppendUpdate(context.Background(), artifactID, crdt.EncodeStateAsUpdateV1(writer, before)); err != nil {
		t.Fatalf("append the changing update: %v", err)
	}
	ageUpdatesThrough(t, database, artifactID, everyVersion, time.Hour)
	if result := compactUnderTail(t, versioned, artifactID); result.outcome != compactUnfoldable {
		t.Fatalf("compaction after the log changed = %+v, want the rows left as unfoldable", result)
	}
	if folds != 2 || strings.Count(logs.String(), logged) != 2 {
		t.Fatalf("after the log changed: %d folds and %d log lines, want 2 of each", folds, strings.Count(logs.String(), logged))
	}
}

func TestABrowserAppendLandsWhileACompactionIsInsideItsFold(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n")
	editLiveTree(t, service, artifactID, appendBlocks(t, "Second.\n"))
	waitForLandedAppends(t, service, artifactID)
	ageUpdatesThrough(t, service.store, artifactID, everyVersion, time.Hour)
	rows := storedRows(t, service.store, artifactID)
	foldPoint := rows[len(rows)-1].version
	persist := service.persistence.(*PgVersioned)
	var written []updateRow
	var cursor int64
	duringCompactionFold(persist, artifactID, func() {
		editLiveTree(t, service, artifactID, appendBlocks(t, "Third.\n"))
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := service.waitForDurableAppends(ctx, artifactID); err != nil {
			t.Fatalf("the browser's append did not land while the compaction was inside its fold: %v", err)
		}
		written, cursor = storedRows(t, service.store, artifactID), settlementCursor(t, service.store, artifactID)
	})
	if result := compactUnderTail(t, persist, artifactID); result.outcome != compactCompacted {
		t.Fatalf("compaction around a browser append = %+v, want it compacted", result)
	}
	if len(written) <= len(rows) {
		t.Fatalf("the browser's append added no row: %d rows before, %d after", len(rows), len(written))
	}
	requireCompactedFrom(t, service.store, artifactID, written, foldPoint, cursor)
	if got := docMarkdown(loadDocument(t, persist, artifactID).Doc); got != "First.\n\nSecond.\n\nThird.\n" {
		t.Fatalf("the compacted document reads %q, want the three paragraphs", got)
	}
}

func TestAJoinedWriteCommitsWhileACompactionIsInsideItsFold(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n")
	editLiveTree(t, service, artifactID, appendBlocks(t, "Second.\n"))
	waitForLandedAppends(t, service, artifactID)
	ageUpdatesThrough(t, service.store, artifactID, everyVersion, time.Hour)
	rows := storedRows(t, service.store, artifactID)
	foldPoint := rows[len(rows)-1].version
	persist := service.persistence.(*PgVersioned)
	var written []updateRow
	var cursor int64
	duringCompactionFold(persist, artifactID, func() {
		done := make(chan error, 1)
		go func() {
			_, err := joinedReplaceText(service, artifactID, "Replaced.\n", model.Actor{Kind: "session", ID: "agent"})
			done <- err
		}()
		if err := testwait.Receive(t, "the joined write to commit while the compaction was inside its fold", done); err != nil {
			t.Fatalf("the joined write: %v", err)
		}
		written, cursor = storedRows(t, service.store, artifactID), settlementCursor(t, service.store, artifactID)
	})
	if result := compactUnderTail(t, persist, artifactID); result.outcome != compactCompacted {
		t.Fatalf("compaction around a joined write = %+v, want it compacted", result)
	}
	if len(written) <= len(rows) {
		t.Fatalf("the joined write added no row: %d rows before, %d after", len(rows), len(written))
	}
	requireCompactedFrom(t, service.store, artifactID, written, foldPoint, cursor)
	if got := docMarkdown(loadDocument(t, persist, artifactID).Doc); got != "Replaced.\n" {
		t.Fatalf("the compacted document reads %q, want the joined write's", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestACompactionHoldsNoSharedOrRoomsConnection(t *testing.T) {
	t.Parallel()
	database, versioned, artifactID := newHeldCompactionDocument(t)
	compactionPool, err := database.Pool.Compaction()
	if err != nil {
		t.Fatalf("open the compaction pool: %v", err)
	}
	before, compactionAcquires := database.Pool.Use(), compactionPool.Stat().AcquireCount()
	var during store.ConnectionUse
	duringCompactionFold(versioned, artifactID, func() { during = database.Pool.Use() })
	if result := compactUnderTail(t, versioned, artifactID); result.outcome != compactCompacted {
		t.Fatalf("compaction = %+v, want it compacted", result)
	}
	after := database.Pool.Use()
	if during.InUse != 0 {
		t.Fatalf("%d shared or rooms connections in use inside the compaction's fold, want none", during.InUse)
	}
	if after.InUse != 0 || after.Returned != before.Returned {
		t.Fatalf("shared and rooms pools went from %+v to %+v across the compaction, want no connection handed out", before, after)
	}
	if taken := compactionPool.Stat().AcquireCount() - compactionAcquires; taken != 6 {
		t.Fatalf("the compaction took %d compaction-pool connections, want 6: those of its two judgements, its read, its take, its write and its give-up", taken)
	}
}

func TestCompactionsInARowKeepTheirConnection(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	artifactID := createDocument(t, database, "one")
	writer := newProofHistory(t, 101)
	compactionPool, err := database.Pool.Compaction()
	if err != nil {
		t.Fatalf("open the compaction pool: %v", err)
	}
	fold := func(updates ...[]byte) {
		t.Helper()
		appendUpdates(t, versioned, artifactID, updates...)
		if result := compactAged(t, versioned, database, artifactID); result.outcome != compactCompacted {
			t.Fatalf("compaction = %+v, want it compacted", result)
		}
	}
	fold(writer.write("one\n"), writer.write("one\n\ntwo\n"))
	dialed := compactionPool.Stat().NewConnsCount()
	for _, markdown := range []string{"three\n", "three\n\nfour\n", "five\n"} {
		fold(writer.write(markdown))
	}
	if more := compactionPool.Stat().NewConnsCount() - dialed; more != 0 {
		t.Errorf("the compaction pool opened %d connections for three more compactions, want none: each gives its connection back as new", more)
	}
}

func TestACompactionThatDoesNotWaitHoldsNoRoomLockWhileItWaitsForAConnection(t *testing.T) {
	t.Parallel()
	database, versioned, artifactID := newHeldCompactionDocument(t)
	pool, err := database.Pool.Compaction()
	if err != nil {
		t.Fatalf("open the compaction pool: %v", err)
	}
	occupied := make(chan []*pgxpool.Conn, 1)
	duringCompactionFold(versioned, artifactID, func() {
		var taken []*pgxpool.Conn
		for range pool.Config().MaxConns {
			conn, err := pool.Acquire(context.Background())
			if err != nil {
				t.Errorf("hold a compaction connection: %v", err)
				break
			}
			taken = append(taken, conn)
		}
		occupied <- taken
	})

	run := compactAside(versioned, artifactID, false)
	held := testwait.Receive(t, "the compaction to reach its fold, so its write comes to a connection", occupied)
	release := sync.OnceFunc(func() {
		for _, conn := range held {
			conn.Release()
		}
	})
	testcleanup.Add(t, release)
	if got, want := len(held), int(pool.Config().MaxConns); got != want {
		t.Fatalf("the test holds %d of the compaction pool's %d connections, want all of them", got, want)
	}
	waitForRoomLockUsers(t, versioned, artifactID, 1)

	writer := newProofHistory(t, 202)
	update := writer.write("six\n")
	appended := make(chan error, 1)
	go func() {
		_, err := versioned.AppendUpdate(context.Background(), artifactID, update)
		appended <- err
	}()
	if err := testwait.Receive(t, "the append to land while the compaction waits for a compaction-pool connection: a compaction holding the room's lock across that wait keeps it from landing", appended); err != nil {
		t.Fatalf("append to the room while the compaction waits for a connection: %v", err)
	}
	if run.returned() {
		t.Fatalf("the compaction returned (%+v, %v) before the append landed, so it never waited for a connection", run.result, run.err)
	}

	release()
	run.await(t, "the compaction to return once the connections it waited for were released")
	if run.err != nil || run.result.outcome != compactCompacted {
		t.Fatalf("the compaction = (%+v, %v), want the rows folded once it had a connection", run.result, run.err)
	}
}

func TestAWaitingCompactionStopsWhenItsInProcessLockWaitIsCanceled(t *testing.T) {
	t.Parallel()
	database, versioned, artifactID := newHeldCompactionDocument(t)
	before := storedRows(t, database, artifactID)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := versioned.withRoomTx(context.Background(), artifactID, true, versioned.pool(), 0, func(context.Context, pgx.Tx) error {
		done := make(chan error, 1)
		go func() {
			_, err := versioned.compactRoom(ctx, artifactID, tailRule, true)
			done <- err
		}()
		waitForRoomLockUsers(t, versioned, artifactID, 2)
		cancel()
		if err, returned := testwait.Within(done, time.Second); !returned {
			t.Error("compaction did not return after cancellation while the room lock was held")
		} else if !errors.Is(err, context.Canceled) {
			t.Errorf("compaction returned %v, want context cancellation", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("hold the room lock: %v", err)
	}
	requireRowsAsStored(t, database, artifactID, before)
	if result := compactUnderTail(t, versioned, artifactID); result.outcome != compactCompacted {
		t.Fatalf("the later compaction = %+v, want it compacted", result)
	}
}

func TestAWaitingCompactionWhoseReadFailedStillWaitsForTheRoomsLock(t *testing.T) {
	t.Parallel()
	database, versioned, artifactID := newHeldCompactionDocument(t)
	unlock := holdDocumentLock(t, database, artifactID)
	renameDocUpdatesAway(t, database)

	run := compactAside(versioned, artifactID, true)
	testwait.Until(t, "the compaction whose read failed to wait for the document's lock", func() (int, bool) {
		waiting := waitingAdvisoryLocks(t, database)
		if waiting == 0 && run.returned() {
			t.Fatalf("the compaction whose read failed returned (%+v, %v) without waiting for the document's lock", run.result, run.err)
		}
		return waiting, waiting != 0
	})

	unlock()
	run.await(t, "the compaction whose read failed to return once the document's lock was let go")
	if run.err == nil || !strings.Contains(run.err.Error(), "read compaction fold point") {
		t.Fatalf("the compaction returned %v, want the error its read failed with", run.err)
	}
	if run.result != (compactResult{}) {
		t.Fatalf("the compaction returned %+v, want no outcome and no row deleted after a failed read", run.result)
	}
}

func duringCompactionFold(versioned *PgVersioned, artifactID string, interfere func()) {
	var once sync.Once
	versioned.duringCompactionFold = func(room string) {
		if room == artifactID {
			once.Do(interfere)
		}
	}
}

func compactAside(versioned *PgVersioned, artifactID string, wait bool) *compacted {
	run := &compacted{done: make(chan struct{})}
	go func() {
		run.result, run.err = versioned.compactRoom(context.Background(), artifactID, tailRule, wait)
		close(run.done)
	}()
	return run
}

func waitForRoomLockUsers(t *testing.T, versioned *PgVersioned, room string, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d callers of the room's in-process lock", want), func() (int, bool) {
		versioned.locksMu.Lock()
		defer versioned.locksMu.Unlock()
		lock := versioned.locks[room]
		if lock == nil {
			return 0, want == 0
		}
		return lock.users, lock.users >= want
	})
}

func renameDocUpdatesAway(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `alter table doc_updates rename to doc_updates_renamed`); err != nil {
		t.Fatalf("rename doc_updates out of the way: %v", err)
	}
	testcleanup.Add(t, func() {
		if _, err := database.Pool.Exec(context.Background(), `alter table doc_updates_renamed rename to doc_updates`); err != nil {
			t.Errorf("rename doc_updates back: %v", err)
		}
	})
}

func setSettlementCursor(t *testing.T, database *store.Store, artifactID string, version int64) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update artifact_versions set doc_update_version = $2
		where artifact_id = $1 and number = (select max(number) from artifact_versions where artifact_id = $1)
	`, artifactID, version); err != nil {
		t.Fatalf("set the settlement cursor: %v", err)
	}
}

const typedAgo = compactTail + time.Minute

type typedPastVersion struct {
	*craftedHistory
	versioned               *PgVersioned
	markdown                string
	place, end, first, last int64
}

func newTypedPastVersion(t *testing.T) typedPastVersion {
	t.Helper()
	history := newCraftedHistory(t, "First.\n\nSecond.\n")
	typed := typedPastVersion{craftedHistory: history, versioned: NewPgVersioned(history.database)}
	typed.place = history.store(history.edit(replaceRun("Second.", "Second, edited.")), true)
	typed.markdown = history.markdown()
	history.version(typed.markdown, typed.place)
	marks := history.doc.GetMap(marksMapName)
	typed.end = history.store(history.change(func(txn *crdt.Transaction, _ *crdt.YXmlFragment) {
		marks.Set(txn, "m1", map[string]any{"kind": "comment"})
	}), false)
	typed.first = history.store(history.edit(replaceRun("First.", "First, typed.")), true)
	typed.last = history.store(history.edit(replaceRun("typed", "typed on")), true)
	ageUpdatesThrough(t, history.database, history.artifactID, everyVersion, typedAgo)
	return typed
}

func (h typedPastVersion) requireFoldedTo(t *testing.T, point, place int64) {
	t.Helper()
	before := storedRows(t, h.database, h.artifactID)
	if result := compactUnderTail(t, h.versioned, h.artifactID); result.outcome != compactCompacted {
		t.Fatalf("compaction = %+v, want the edits up to %d folded", result, point)
	}
	requireCompactedFrom(t, h.database, h.artifactID, before, point, place)
}

func (h typedPastVersion) requireVersion(t *testing.T, number int, markdown string) {
	t.Helper()
	document, found, err := newTestServiceOn(t, h.database).readVersionDocument(context.Background(), h.artifactID)
	if err != nil || !found || document.version != number || document.markdown != markdown {
		t.Fatalf("the edits that compaction left give %+v, found %t, error %v, want version %d as %q", document, found, err, number, markdown)
	}
}

func TestCompactionStopsAtTheEndOfTheNewestVersion(t *testing.T) {
	t.Parallel()

	t.Run("under the edits typed after it", func(t *testing.T) {
		history := newTypedPastVersion(t)
		history.requireFoldedTo(t, history.end, history.place)
		history.requireVersion(t, 2, history.markdown)
		held := storedRows(t, history.database, history.artifactID)
		if result := compactUnderTail(t, history.versioned, history.artifactID); result.outcome != compactNothing {
			t.Fatalf("a second compaction = %+v, want nothing to fold", result)
		}
		requireRowsAsStored(t, history.database, history.artifactID, held)
	})

	t.Run("until a newer version stands", func(t *testing.T) {
		history := newTypedPastVersion(t)
		newer := history.craftedHistory.markdown()
		history.version(newer, history.last)
		history.store(history.edit(replaceRun("typed on", "typed on and on")), true)
		ageUpdatesThrough(t, history.database, history.artifactID, everyVersion, typedAgo)
		history.requireFoldedTo(t, history.last, history.last)
		history.requireVersion(t, 3, newer)
	})

	t.Run("until the first edit after it is fifteen minutes old", func(t *testing.T) {
		history := newTypedPastVersion(t)
		history.store(history.edit(replaceRun("typed on", "typed on and on")), true)
		ageUpdatesThrough(t, history.database, history.artifactID, history.first, compactMaxTailAge+time.Minute)
		history.requireFoldedTo(t, history.last, history.place)
	})

	t.Run("under a later edit that began before the first one", func(t *testing.T) {
		history := newTypedPastVersion(t)
		ageUpdatesThrough(t, history.database, history.artifactID, everyVersion, compactMaxTailAge+time.Minute)
		ageUpdatesThrough(t, history.database, history.artifactID, history.first, typedAgo)
		history.requireFoldedTo(t, history.end, history.place)
		history.requireVersion(t, 2, history.markdown)
	})
}
