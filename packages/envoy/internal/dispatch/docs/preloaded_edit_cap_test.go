//go:build !race && testhooks

package docs

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const capFillerStructs = maxUpdateItems - 1024

var capFiller = sync.OnceValue(func() []byte { return unmergeableStructs("unmergeable", capFillerStructs) })

func unmergeableStructs(root string, count int) []byte {
	doc := crdt.New()
	items := doc.GetArray(root)
	doc.Transact(func(txn *crdt.Transaction) {
		for range count {
			items.Insert(txn, 0, []any{1})
		}
	})
	return crdt.EncodeStateAsUpdateV1(doc, nil)
}

func appendStructsUpTo(t *testing.T, persist *PgVersioned, artifactID string, want int) {
	t.Helper()
	base, err := persist.LoadForEdit(context.Background(), artifactID, crdt.NewClientID())
	if err != nil || base.Doc == nil {
		t.Fatalf("load the sequential fixture baseline: %v", err)
	}
	appendUpdates(t, persist, artifactID, capFiller(), unmergeableStructs("top-up", want-capFillerStructs-base.Doc.StructCount()))
}

func appendKeystrokes(t *testing.T, persist *PgVersioned, artifactID string, strokes int) {
	t.Helper()
	typist := crdt.New()
	run := typist.GetText("keystrokes")
	for range strokes {
		before := typist.StateVector()
		typist.Transact(func(txn *crdt.Transaction) { run.Insert(txn, run.Len(), "x", nil) })
		appendUpdates(t, persist, artifactID, crdt.EncodeStateAsUpdateV1(typist, before))
	}
}

//nolint:paralleltest // it holds a million-struct document open; TestAnUndecodableHistoryLoadsAsDocumentUnloadable measures 543 MB of HeapInuse for one such history without the race detector.
func TestALoadJoinsTextThatWasStoredLetterByLetter(t *testing.T) {
	const strokes = 32
	service, database, loads, artifactID := newPreloadService(t, preloadedText)
	service.leaveOwedOnStop = true
	persist := loads.VersionedStore.(*PgVersioned)
	appendStructsUpTo(t, persist, artifactID, maxUpdateItems-strokes/2)
	appendKeystrokes(t, persist, artifactID, strokes)
	live := openByRead(t, service, artifactID)
	if count := live.StructCount(); count > maxUpdateItems-strokes/2+1 {
		t.Errorf("the open document holds %d structs, want the typed text joined into one beside the other %d", count, maxUpdateItems-strokes/2)
	}
	if got, want := live.GetText("keystrokes").ToString(), strings.Repeat("x", strokes); got != want {
		t.Errorf("the open document holds the typed text %q, want %q", got, want)
	}
	if got := storedMarkdown(t, database, artifactID); got != preloadedText {
		t.Errorf("a load reads %q, want %q", got, preloadedText)
	}
}

//nolint:paralleltest // it holds a million-struct document open and its copy; TestAnUndecodableHistoryLoadsAsDocumentUnloadable measures 543 MB of HeapInuse for one such history without the race detector.
func TestAnEditsItemsAreCountedAsTheNextLoadCountsThem(t *testing.T) {
	const strokes = 32
	typed := strings.Repeat("x", strokes)
	for _, row := range []struct {
		name         string
		pageTakesOut bool
		op           model.EditOp
		want         string
	}{
		{name: "the edit takes out what a page typed", op: model.EditOp{Op: "replace", Find: "paragraph." + typed, With: "paragraph."}, want: preloadedText},
		{name: "the page took out what it typed", pageTakesOut: true, op: model.EditOp{Op: "replace", Find: "Bravo", With: "Baker"}, want: strings.Replace(preloadedText, "Bravo", "Baker", 1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			service, database, loads, artifactID := newPreloadService(t, preloadedText)
			service.leaveOwedOnStop = true
			appendStructsUpTo(t, loads.VersionedStore.(*PgVersioned), artifactID, maxUpdateItems-strokes/2)
			live := openByRead(t, service, artifactID)
			text := firstPageText(t, elementOfType(t, live.GetXmlFragment(fragmentName), "paragraph"))
			start := text.Len()
			for range strokes {
				live.Transact(func(txn *crdt.Transaction) { text.Insert(txn, text.Len(), "x", nil) })
				waitForLandedAppends(t, service, artifactID)
			}
			if row.pageTakesOut {
				live.Transact(func(txn *crdt.Transaction) { text.Delete(txn, start, strokes) })
				waitForLandedAppends(t, service, artifactID)
			}
			if !needsDecodeCapCheck(live) {
				t.Fatalf("the open document holds %d structs, want it past the cap of %d, so nothing was joined", live.StructCount(), maxUpdateItems)
			}
			loaded, err := loadEdit(context.Background(), service, artifactID)
			if err != nil {
				t.Fatalf("copy the open document before the lock: %v", err)
			}
			if err := joinedWriteContext(loaded, service, func(joined context.Context) error {
				_, err := service.ApplyOps(joined, artifactID, []model.EditOp{row.op}, preloadedAgent, nil)
				return err
			}); err != nil {
				t.Fatalf("the edit: %v", err)
			}
			if err := service.Evict(context.Background(), artifactID); err != nil {
				t.Fatalf("close the document: %v", err)
			}
			if reopened := openByRead(t, service, artifactID); reopened.StructCount() > maxUpdateItems-strokes/2+8 {
				t.Errorf("the document opened again with %d structs, want the typed text joined into one beside the other %d", reopened.StructCount(), maxUpdateItems-strokes/2)
			}
			if got := storedMarkdown(t, database, artifactID); got != row.want {
				t.Errorf("a load after the edit reads %q, want %q", got, row.want)
			}
		})
	}
}

//nolint:paralleltest // its oversizedHistory fixture peaks at 543 MB of HeapInuse without the race detector (TestAnUndecodableHistoryLoadsAsDocumentUnloadable), so its million structs do not run beside the other tests.
func TestACatchUpPastTheDecodeCapIsRefusedWithoutChangingHistory(t *testing.T) {
	service, _, loads, artifactID := newPreloadService(t, preloadedText)
	loaded := loadBeforeTheLock(t, service, loads, artifactID)
	appendUpdates(t, loads.VersionedStore.(*PgVersioned), artifactID, oversizedHistory(t)...)
	history := historyCountOf(t, service, artifactID)
	_, ledger, err := applyLoadedEdit(service, loaded, artifactID, []model.EditOp{{Op: "replace", Find: "Bravo", With: "Baker"}}, nil, func() {})
	if !errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("the edit after an over-cap catch-up returned %v, want ErrDocumentUnloadable (409 DOCUMENT_UNLOADABLE)", err)
	}
	if now := historyCountOf(t, service, artifactID); now != history {
		t.Fatalf("the refused edit changed the stored history from %+v to %+v", history, now)
	}
	failed := ledger.liveWriteFor(artifactID)
	if failed == nil {
		t.Fatal("the refused edit retained no write to inspect")
	}
	if failure := failed.state.failure(); !errors.Is(failure, crdt.ErrInvalidUpdate) {
		t.Fatalf("the unloadable cold fallback recorded room failure %v, want the decode's crdt.ErrInvalidUpdate", failure)
	}
}

//nolint:paralleltest // it retains a million-struct history and its clone; TestAnUndecodableHistoryLoadsAsDocumentUnloadable measures 543 MB of HeapInuse for one such history without the race detector.
func TestAColdEditOfKeystrokeRowsUsesTheFoldedCapDecision(t *testing.T) {
	const strokes = 32
	for _, row := range []struct {
		name         string
		prior, opens bool
	}{
		{name: "one operation"},
		{name: "a prior operation in the transaction", prior: true},
		{name: "a prior operation, and the document opens after the load", prior: true, opens: true},
	} {
		prior := row.prior
		t.Run(row.name, func(t *testing.T) {
			service, database, loads, artifactID := newPreloadService(t, preloadedText)
			service.leaveOwedOnStop = true
			persist := loads.VersionedStore.(*PgVersioned)
			appendStructsUpTo(t, persist, artifactID, maxUpdateItems-strokes-1)
			appendKeystrokes(t, persist, artifactID, strokes)
			loaded := loadBeforeTheLock(t, service, loads, artifactID)
			preload := loaded.Value(preloadedEditKey{}).(*preloadedEdit).loaded.Doc
			if count := preload.StructCount(); count != maxUpdateItems-1 {
				t.Fatalf("the sequential preload holds %d structs, want %d", count, maxUpdateItems-1)
			}
			compacted, err := persist.compactRoom(context.Background(), artifactID, compactRule{keep: 1}, true)
			if err != nil || compacted.outcome != compactCompacted {
				t.Fatalf("compact through the preload head: %+v, %v", compacted, err)
			}
			folded, err := persist.LoadRoom(context.Background(), artifactID)
			if err != nil {
				t.Fatal(err)
			}
			canonical, err := buildFork(preload.ClientID(), folded.Update)
			if err != nil {
				t.Fatal(err)
			}
			if count := canonical.StructCount(); count >= preload.StructCount() {
				t.Fatalf("main's folded fork holds %d structs, want fewer than the sequential preload's %d", count, preload.StructCount())
			}
			if row.opens {
				openByRead(t, service, artifactID)
			}
			history := historyCountOf(t, service, artifactID)
			var finalCount int
			var ledger *Ledger
			service.beforePublish = func(write *liveWrite) { finalCount = write.fork.StructCount() }
			before := loads.loads.Load()
			edits := func(joined context.Context) error {
				ledger = ledgerFrom(joined)
				ops := []model.EditOp{{Op: "insert", After: "end", Markdown: "Added paragraph.\n"}}
				if prior {
					op, err := service.openLiveOperation(joined, artifactID)
					if err != nil {
						return err
					}
					_, err = op.change(func() error {
						op.fork.Transact(func(txn *crdt.Transaction) { txn.GetMap("prior").Set(txn, "kept", true) })
						return nil
					})
					if err != nil {
						return err
					}
					current, err := service.readForkTree(op.fork)
					if err != nil {
						return err
					}
					rendered, err := renderedDocumentOf(pmdoc.ServedSchema(), current)
					if err != nil {
						return err
					}
					if err := service.recordLiveOperation(joined, &op, preloadedAgent, rendered, false, publishedRendering{}); err != nil {
						return err
					}
					write := joinedLiveWrite(joined, artifactID)
					for _, update := range write.updates {
						if err := crdt.ApplyUpdateV1(canonical, update, nil); err != nil {
							return err
						}
					}
				}
				if _, err := service.ApplyOps(joined, artifactID, ops, preloadedAgent, nil); err != nil {
					return err
				}
				write := joinedLiveWrite(joined, artifactID)
				if write.cold == row.opens {
					t.Fatalf("the edit writes to a stored document that is not open: %t, want %t", write.cold, !row.opens)
				}
				if !needsDecodeCapCheck(preload) {
					t.Fatal("the sequential post-edit fork did not cross the cap, so the edit did not join its text")
				}
				if write.clientID != preload.ClientID() || write.fork.ClientID() != preload.ClientID() {
					t.Fatal("the joined copy changed the edit's authored client")
				}
				delta := write.updates[len(write.updates)-1]
				if err := crdt.ApplyUpdateV1(canonical, delta, nil); err != nil {
					return err
				}
				if err := refuseUndecodable(canonical); err != nil {
					t.Fatalf("main's folded baseline and the identical delta were refused: %v", err)
				}
				if prior {
					if kept, _ := write.fork.GetMap("prior").Get("kept"); kept != true {
						t.Fatal("the joined copy dropped the transaction's earlier operation")
					}
				}
				if write.loss == nil || write.loss.client != preload.ClientID() {
					t.Fatal("the joined copy lost its inserted text's original client attribution")
				}
				if prior {
					before := write.fork.StateVector()[write.clientID]
					if _, err := service.ApplyOps(joined, artifactID, replaceOp("Added", "Continued"), preloadedAgent, nil); err != nil {
						return err
					}
					if after := write.fork.StateVector()[write.clientID]; after <= before {
						t.Fatalf("the operation after the join advanced its client from clock %d to %d, want a later clock", before, after)
					}
					if write.clientID != preload.ClientID() || write.loss == nil || write.loss.client != preload.ClientID() {
						t.Fatal("the operation after the join changed its authored-loss attribution")
					}
					if err := crdt.ApplyUpdateV1(canonical, write.updates[len(write.updates)-1], nil); err != nil {
						return err
					}
				}
				if now := loads.loads.Load(); now != before {
					t.Errorf("under its lock the edit loaded its document %d times, want none", now-before)
				}
				return nil
			}
			line := editRequestLine(t, clocktest.New(time.Now()), func(request context.Context) error {
				err = joinedWriteContext(context.WithValue(request, preloadedEditKey{}, loaded.Value(preloadedEditKey{})), service, edits)
				return nil
			})
			if err != nil {
				t.Fatalf("the near-cap edit: %v", err)
			}
			if strings.Contains(line, "edit_again_under_lock=") {
				t.Errorf("the edit copied or loaded its document again under its lock:\n%s", line)
			}
			if lost, known := ledger.LostOps(artifactID); !known || len(lost) != 0 {
				t.Fatalf("the edit after the join published lost operations %v (known=%t), want none", lost, known)
			}
			appends := 1
			if prior {
				appends += 2
			}
			if now := historyCountOf(t, service, artifactID); now.rows != history.rows+appends || now.head != history.head+int64(appends) {
				t.Fatalf("the near-cap edit left history %+v, want %d appends after %+v without a rebuild", now, appends, history)
			}
			if finalCount > canonical.StructCount() {
				t.Fatalf("the edit's fork holds %d structs, more than the %d of main's folded baseline plus identical deltas", finalCount, canonical.StructCount())
			}
			want := preloadedText + "\nAdded paragraph.\n"
			if prior {
				want = preloadedText + "\nContinued paragraph.\n"
			}
			if got := storedMarkdown(t, database, artifactID); got != want {
				t.Fatalf("the near-cap edit stored %q, want %q", got, want)
			}
		})
	}
}

//nolint:paralleltest // it holds a million-struct document open and its copy; TestAnUndecodableHistoryLoadsAsDocumentUnloadable measures 543 MB of HeapInuse for one such history without the race detector.
func TestWhatAPageTypedAfterAnEditsCopyIsJoinedBeforeItsItemsAreCounted(t *testing.T) {
	const strokes = 32
	service, database, loads, artifactID := newPreloadService(t, preloadedText)
	service.leaveOwedOnStop = true
	appendStructsUpTo(t, loads.VersionedStore.(*PgVersioned), artifactID, maxUpdateItems-strokes-1)
	live := openByRead(t, service, artifactID)
	loaded, err := loadEdit(context.Background(), service, artifactID)
	if err != nil {
		t.Fatalf("copy the open document before the lock: %v", err)
	}
	copied := loaded.Value(preloadedEditKey{}).(*preloadedEdit).loaded.Doc
	run := live.GetText("keystrokes")
	for range strokes {
		live.Transact(func(txn *crdt.Transaction) { run.Insert(txn, run.Len(), "x", nil) })
	}
	before := loads.loads.Load()
	line := editRequestLine(t, clocktest.New(time.Now()), func(request context.Context) error {
		err = joinedWriteContext(context.WithValue(request, preloadedEditKey{}, loaded.Value(preloadedEditKey{})), service, func(joined context.Context) error {
			_, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Added paragraph.\n"}}, preloadedAgent, nil)
			if now := loads.loads.Load(); now != before {
				t.Errorf("under its lock the edit loaded its document %d times, want none", now-before)
			}
			return err
		})
		return nil
	})
	if err != nil {
		t.Fatalf("the edit after the page's typing: %v", err)
	}
	if !needsDecodeCapCheck(copied) {
		t.Fatalf("the edit's copy holds %d structs, want it past the cap of %d, so nothing was joined", copied.StructCount(), maxUpdateItems)
	}
	if strings.Contains(line, "edit_again_under_lock=") {
		t.Errorf("the edit copied or loaded its document again under its lock:\n%s", line)
	}
	if got, want := storedMarkdown(t, database, artifactID), preloadedText+"\nAdded paragraph.\n"; got != want {
		t.Fatalf("a load after the edit reads %q, want %q", got, want)
	}
}

//nolint:paralleltest // it holds a million-struct history; TestAnUndecodableHistoryLoadsAsDocumentUnloadable measures 543 MB of HeapInuse for one such history without the race detector.
func TestATablesRowIsDeletedUnderATokenWhereTheDecodeCapKeepsACopysMark(t *testing.T) {
	const parked = 40
	first := newOnePlaceService(t)
	d := storeCopyBehind(t, first, "Intro.\n\nA blue sky.\n\n| Key | Value |\n| --- | --- |\n| one | first |\n| two | second |\n\nTail.\n", "two")
	persist := NewPgVersioned(first.store)
	appendStructsUpTo(t, persist, d.artifactID, maxUpdateItems-parked*3/2)
	peer := crdt.New()
	insert := func() {
		peer.Transact(func(txn *crdt.Transaction) { txn.GetArray("gap").Insert(txn, 0, []any{1}) })
	}
	insert()
	missing := peer.StateVector()
	for range parked {
		insert()
	}
	appendUpdates(t, persist, d.artifactID, crdt.EncodeStateAsUpdateV1(peer, missing))
	folded, err := persist.LoadRoom(context.Background(), d.artifactID)
	if err != nil {
		t.Fatalf("fold the document at the cap: %v", err)
	}
	fork, err := buildFork(crdt.NewClientID(), folded.Update)
	if err != nil {
		t.Fatalf("copy the document at the cap: %v", err)
	}
	if !needsDecodeCapCheck(fork) {
		t.Fatalf("the document holds %d items and %d parked ones, want it past the cap of %d", fork.StructCount(), fork.PendingStats().Items, maxUpdateItems)
	}

	stored, _ := serveStored(t, d)
	stored.service.leaveOwedOnStop = true
	document, _ := stored.readTokens(t)
	tree := persistedProofTree(t, first.store, d.artifactID)
	ops := []model.EditOp{{Op: "delete_row", Block: tree.Children[2].ID(), Index: []byte("2")}}
	if _, err := joinedApplyOps(stored.service, d.artifactID, ops, reuseAgent, &model.EditPrecondition{Document: document}); err != nil {
		t.Fatalf("delete the row with the copy under the token just read: %v", err)
	}
	stored.requireMarkedBlocks(t, "after the delete", 1)
}

//nolint:paralleltest // it holds a million-struct history and its clone; TestAnUndecodableHistoryLoadsAsDocumentUnloadable measures 543 MB of HeapInuse for one such history without the race detector.
func TestTheColdCapFallbackKeepsARefusalWithParkedItems(t *testing.T) {
	service, _, loads, artifactID := newPreloadService(t, preloadedText)
	service.leaveOwedOnStop = true
	persist := loads.VersionedStore.(*PgVersioned)
	appendStructsUpTo(t, persist, artifactID, maxUpdateItems-2)
	peer := crdt.New()
	peer.Transact(func(txn *crdt.Transaction) { txn.GetArray("gap").Insert(txn, 0, []any{1}) })
	appendUpdates(t, persist, artifactID, crdt.EncodeStateAsUpdateV1(peer, nil))
	loaded := loadBeforeTheLock(t, service, loads, artifactID)
	peer.Transact(func(txn *crdt.Transaction) { txn.GetArray("gap").Insert(txn, 1, []any{2}) })
	missing := peer.StateVector()
	peer.Transact(func(txn *crdt.Transaction) { txn.GetArray("gap").Insert(txn, 2, []any{3}) })
	parked := crdt.EncodeStateAsUpdateV1(peer, missing)
	history := historyCountOf(t, service, artifactID)
	err := joinedWriteContext(loaded, service, func(joined context.Context) error {
		op, err := service.openLiveOperation(joined, artifactID)
		if err != nil {
			return err
		}
		if err := crdt.ApplyUpdateV1(op.fork, parked, nil); err != nil {
			return err
		}
		if count := op.fork.StructCount(); count != maxUpdateItems-1 {
			t.Fatalf("the cap fixture holds %d structs, want %d before its parked item and internal skip", count, maxUpdateItems-1)
		}
		if stats := op.fork.PendingStats(); stats.Items != 1 {
			t.Fatalf("the cap fixture parks %d items, want one", stats.Items)
		}
		op.updates = [][]byte{parked}
		op.capRebuild = capRebuildNone
		return service.recordLiveOperation(joined, &op, preloadedAgent, &pmdoc.RenderedDocument{}, false, publishedRendering{})
	})
	if !errors.Is(err, ErrDocumentTooLarge) {
		t.Fatalf("the joined copy with one parked item returned %v, want ErrDocumentTooLarge", err)
	}
	if now := historyCountOf(t, service, artifactID); now != history {
		t.Fatalf("the refused parked update changed history from %+v to %+v", history, now)
	}
}
