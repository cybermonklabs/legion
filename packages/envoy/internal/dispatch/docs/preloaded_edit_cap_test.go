//go:build !race && testhooks

package docs

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/reearth/ygo/crdt"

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

//nolint:paralleltest // it retains a million-struct history and its canonical replay; TestAnUndecodableHistoryLoadsAsDocumentUnloadable measures 543 MB of HeapInuse for one such history without the race detector.
func TestAColdEditOfKeystrokeRowsUsesTheFoldedCapDecision(t *testing.T) {
	const strokes = 32
	for _, prior := range []bool{false, true} {
		name := "one operation"
		if prior {
			name = "a prior operation in the transaction"
		}
		t.Run(name, func(t *testing.T) {
			service, database, loads, artifactID := newPreloadService(t, preloadedText)
			service.leaveOwedOnStop = true
			persist := loads.VersionedStore.(*PgVersioned)
			appendStructsUpTo(t, persist, artifactID, maxUpdateItems-strokes-1)
			typist := crdt.New()
			run := typist.GetText("keystrokes")
			for range strokes {
				before := typist.StateVector()
				typist.Transact(func(txn *crdt.Transaction) { run.Insert(txn, run.Len(), "x", nil) })
				appendUpdates(t, persist, artifactID, crdt.EncodeStateAsUpdateV1(typist, before))
			}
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
			history := historyCountOf(t, service, artifactID)
			var finalCount int
			var ledger *Ledger
			service.beforePublish = func(write *liveWrite) { finalCount = write.spec.structs }
			err = joinedWriteContext(loaded, service, func(joined context.Context) error {
				ledger = ledgerFrom(joined)
				ops := []model.EditOp{{Op: "insert", After: "end", Markdown: "Added paragraph.\n"}}
				if prior {
					op, err := service.openLiveOperation(joined, artifactID)
					if err != nil {
						return err
					}
					err = op.change(joined, service, func(txn *crdt.Transaction) error {
						txn.GetMap("prior").Set(txn, "kept", true)
						return nil
					})
					if err != nil {
						return err
					}
					current, err := op.readTree(joined, service)
					if err != nil {
						return err
					}
					markdown, offsets, layout, err := documentRenderingValidWithLayout(current)
					if err != nil {
						return err
					}
					rendered := renderedTree{tree: current.Node(), markdown: markdown, offsets: offsets, layout: layout, schema: pmdoc.ServedSchema()}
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
				if write.private == preload {
					t.Fatal("the edit kept its sequential copy, so the folded fallback was not exercised")
				}
				if write.clientID != preload.ClientID() {
					t.Fatal("the folded fallback changed the edit's authored client")
				}
				delta := write.updates[len(write.updates)-1]
				if err := crdt.ApplyUpdateV1(canonical, delta, nil); err != nil {
					return err
				}
				if err := refuseUndecodable(speculation{structs: canonical.StructCount()}); err != nil {
					t.Fatalf("main's folded baseline and the identical delta were refused: %v", err)
				}
				if write.loss == nil || write.loss.client != preload.ClientID() {
					t.Fatal("the folded fallback lost its inserted text's original client attribution")
				}
				if prior {
					before := write.spec.forkVector[write.clientID]
					if _, err := service.ApplyOps(joined, artifactID, replaceOp("Added", "Continued"), preloadedAgent, nil); err != nil {
						return err
					}
					if after := write.spec.forkVector[write.clientID]; after <= before {
						t.Fatalf("the operation after the fallback advanced its client from clock %d to %d, want a later clock", before, after)
					}
					if write.clientID != preload.ClientID() || write.loss == nil || write.loss.client != preload.ClientID() {
						t.Fatal("the operation after the fallback changed its authored-loss attribution")
					}
					if err := crdt.ApplyUpdateV1(canonical, write.updates[len(write.updates)-1], nil); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				t.Fatalf("the near-cap edit: %v", err)
			}
			if lost, known := ledger.LostOps(artifactID); !known || len(lost) != 0 {
				t.Fatalf("the edit after the folded fallback published lost operations %v (known=%t), want none", lost, known)
			}
			appends := 1
			if prior {
				appends += 2
			}
			if now := historyCountOf(t, service, artifactID); now.rows != history.rows+appends || now.head != history.head+int64(appends) {
				t.Fatalf("the near-cap edit left history %+v, want %d appends after %+v without a rebuild", now, appends, history)
			}
			if finalCount != canonical.StructCount() {
				t.Fatalf("the edit leaves %d structs, main's folded baseline plus identical deltas holds %d", finalCount, canonical.StructCount())
			}
			want := preloadedText + "\nAdded paragraph.\n"
			if prior {
				want = preloadedText + "\nContinued paragraph.\n"
			}
			if got := storedMarkdown(t, database, artifactID); got != want {
				t.Fatalf("the near-cap edit stored %q, want %q", got, want)
			}
			if prior {
				stored, err := persist.LoadRoom(context.Background(), artifactID)
				if err != nil {
					t.Fatal(err)
				}
				held, err := buildFork(crdt.NewClientID(), stored.Update)
				if err != nil {
					t.Fatal(err)
				}
				if kept, _ := held.GetMap("prior").Get("kept"); kept != true {
					t.Fatal("the folded fallback dropped the transaction's earlier operation")
				}
			}
		})
	}
}

//nolint:paralleltest // it holds a million-struct history and its folded retry; TestAnUndecodableHistoryLoadsAsDocumentUnloadable measures 543 MB of HeapInuse for one such history without the race detector.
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
		if count := op.doc.StructCount(); count != maxUpdateItems-1 {
			t.Fatalf("the cap fixture holds %d structs, want %d before its parked item and internal skip", count, maxUpdateItems-1)
		}
		_, op.spec, err = service.speculateOperation(op.write, op.doc, func(*crdt.Transaction) error { return nil }, parked)
		if err != nil {
			return err
		}
		if op.spec.structs != maxUpdateItems+1 {
			t.Fatalf("the cap fixture encodes %d structs with its parked item, want %d: the item and an internal skip", op.spec.structs, maxUpdateItems+1)
		}
		op.updates = [][]byte{parked}
		op.capRebuild = capRebuildNone
		return service.recordLiveOperation(joined, &op, preloadedAgent, &pmdoc.RenderedDocument{}, false, publishedRendering{})
	})
	if !errors.Is(err, ErrDocumentTooLarge) {
		t.Fatalf("the folded cap fallback with one parked item returned %v, want ErrDocumentTooLarge", err)
	}
	if now := historyCountOf(t, service, artifactID); now != history {
		t.Fatalf("the refused parked update changed history from %+v to %+v", history, now)
	}
}
