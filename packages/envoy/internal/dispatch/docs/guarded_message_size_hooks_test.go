//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openWaitingRoom(t *testing.T) (sizeRoom, *statusFramePage) {
	t.Helper()
	r := storeSizeRoom(t, textOfBytes(strings.Repeat("a", waitingDeletion+10)+"\n\n", waitingStart), nil)
	r.service.hooks = newTestHooks()
	r.url = newTestServer(t, r.service).URL
	page := r.dial(t, currentPageCapabilities)
	r.requireTextBytes(t, "before the waiting message", waitingStart)
	return r, page
}

func (r sizeRoom) holdAppends(t *testing.T) (release func()) {
	t.Helper()
	if err := r.service.HoldRoomPersistence(r.room, time.Hour); err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(func() { r.service.hooks.releasePersistenceHold(r.room) })
	testcleanup.Add(t, release)
	return release
}

func (r sizeRoom) awaitWaitingPart(t *testing.T) *crdt.Doc {
	t.Helper()
	live := r.service.srv.GetDoc(r.room)
	testwait.Until(t, "the message's waiting part in the room and its held append", func() (string, bool) {
		guarded, held := live.PendingStats().Guarded, r.service.hasDurableAppend(r.room)
		return fmt.Sprintf("%d waiting parts, append held %t", guarded, held), guarded > 0 && held
	})
	return live
}

func requireLandedThrough(t *testing.T, doc *crdt.Doc, clock uint64, text int) {
	t.Helper()
	if got := doc.StateVector()[waitingClient]; got != clock {
		t.Fatalf("the waiting message landed through clock %d, want %d", got, clock)
	}
	markdown, err := renderDocument(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(markdown) != text {
		t.Fatalf("the text is %d bytes, want %d", len(markdown), text)
	}
}

func TestAWaitingMessageIsJudgedByItsStoredFacts(t *testing.T) {
	t.Parallel()
	const predecessorText = "First."
	const start = waitingStart + len(predecessorText+"\n\n")
	const restarted, copied, caughtUp = "a restart", "a stored copy", "a process whose room was open"
	for _, row := range []struct {
		name    string
		message func(t *testing.T, writer *crdt.Doc, opening, first *crdt.YXmlText) []byte
		unknown bool
		clock   uint64
		text    int
	}{
		{
			name: "9,000 characters in place of 10,000",
			message: func(_ *testing.T, writer *crdt.Doc, opening, first *crdt.YXmlText) []byte {
				return docspeer.Transact(writer, func(tx *crdt.Transaction) {
					opening.Delete(tx, 0, waitingDeletion)
					first.Insert(tx, 0, strings.Repeat("f", 9000), nil)
				})
			},
			clock: 9000,
			text:  start - 1000,
		},
		{
			name: "4,096 characters",
			message: func(_ *testing.T, writer *crdt.Doc, _, first *crdt.YXmlText) []byte {
				return docspeer.Transact(writer, func(tx *crdt.Transaction) { first.Insert(tx, 0, strings.Repeat("f", 4096), nil) })
			},
			text: start,
		},
		{
			name: "4,096 characters that the message deletes again",
			message: func(t *testing.T, writer *crdt.Doc, _, first *crdt.YXmlText) []byte {
				return mergedEdits(t,
					docspeer.Transact(writer, func(tx *crdt.Transaction) { first.Insert(tx, 0, strings.Repeat("f", 4096), nil) }),
					docspeer.Transact(writer, func(tx *crdt.Transaction) { first.Delete(tx, 0, 4096) }))
			},
			clock: 4096,
			text:  start,
		},
		{
			name: "4,096 characters of a message stored without facts",
			message: func(_ *testing.T, writer *crdt.Doc, _, first *crdt.YXmlText) []byte {
				return docspeer.Transact(writer, func(tx *crdt.Transaction) { first.Insert(tx, 0, strings.Repeat("f", 4096), nil) })
			},
			unknown: true,
			clock:   4096,
			text:    start + 4096,
		},
	} {
		for _, reader := range []string{restarted, copied, caughtUp} {
			if row.unknown && reader == caughtUp {
				continue
			}
			t.Run(row.name+", read by "+reader, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				r, page := openWaitingRoom(t)
				var elsewhere *Service
				var live *crdt.Doc
				if reader == caughtUp {
					elsewhere, live = openInAnotherProcess(t, r)
				}
				predecessor := typedPredecessor(t, r, 1001, predecessorText)
				writer := waitingWriter(t, r, predecessor)
				fragment := writer.GetXmlFragment(fragmentName)
				answered := len(page.statuses)
				page.sendOwnEdit(row.message(t, writer, xmlTextWithPrefix(t, fragment, "aaaa"), xmlTextWithPrefix(t, fragment, predecessorText)))
				page.awaitAnsweredZero(answered, "the waiting message")
				awaitStoredMessage(t, r)
				closeWaitingRoom(t, r)
				if row.unknown {
					if _, err := r.service.store.Pool.Exec(ctx, `
						update doc_guarded_ranges set text_growth = null, visible_bytes = null, hidden_bytes = null, repeated_bytes = null where artifact_id = $1
					`, r.room); err != nil {
						t.Fatal(err)
					}
				}
				switch reader {
				case restarted:
					_, live = openInAnotherProcess(t, r)
				case caughtUp:
					if _, err := elsewhere.catchUpRoom(ctx, elsewhere.store.Pool, r.room, live); err != nil {
						t.Fatal(err)
					}
				case copied:
					p := NewPgVersioned(storetest.SecondProcess(t, r.service.store))
					appendUpdates(t, p, r.room, predecessor)
					loaded, err := p.LoadDocument(ctx, r.room)
					if err != nil {
						t.Fatal(err)
					}
					testcleanup.Add(t, loaded.Doc.Destroy)
					requireLandedThrough(t, loaded.Doc, row.clock, row.text)
					return
				}
				if live.StateVector()[waitingClient] != 0 {
					t.Fatal("the message landed before its predecessor arrived")
				}
				applyPredecessor(t, live, predecessor)
				requireLandedThrough(t, live, row.clock, row.text)
			})
		}
	}
}

func TestAWaitingPasteAndItsReplacementAreJudgedTogether(t *testing.T) {
	t.Parallel()
	const start, pasted, replaced = 450_000, 600_000, 500_000
	const predecessorText = "First."
	const opened, copied, caughtUp = "an opening", "a stored copy", "a process whose room was open"
	for _, reader := range []string{opened, copied, caughtUp} {
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r := openSizeRoom(t, textOfBytes("", start), nil)
			page := r.dial(t, currentPageCapabilities)
			r.requireTextBytes(t, "before the waiting messages", start)
			var service *Service
			var live *crdt.Doc
			if reader == caughtUp {
				service, live = openInAnotherProcess(t, r)
			}
			predecessor := typedPredecessor(t, r, 1001, predecessorText)
			writer := waitingWriter(t, r, predecessor)
			run := xmlTextWithPrefix(t, writer.GetXmlFragment(fragmentName), predecessorText)
			for index, edit := range []func(*crdt.Transaction){
				func(tx *crdt.Transaction) { run.Insert(tx, len(predecessorText), strings.Repeat("p", pasted), nil) },
				func(tx *crdt.Transaction) {
					run.Delete(tx, len(predecessorText), pasted)
					run.Insert(tx, len(predecessorText), strings.Repeat("r", replaced), nil)
				},
			} {
				answered := len(page.statuses)
				page.sendOwnEdit(docspeer.Transact(writer, edit))
				page.awaitAnsweredZero(answered, "a waiting message")
				testwait.Until(t, "the message's own append", func() (int, bool) {
					count := guardedMarkerCount(t, r.service.store, r.room)
					return count, count > index
				})
			}
			closeWaitingRoom(t, r)
			p := NewPgVersioned(r.service.store)
			appendUpdates(t, p, r.room, predecessor)
			if loaded, err := loadRoomHistory(ctx, p, r.room); err != nil || len(loaded.guarded.updates) != 2 || len(loaded.guarded.messages) != 2 {
				t.Fatalf("%d parts of %q wait, %v, want two parts of two messages", len(loaded.guarded.updates), describedMessages(loaded.guarded.messages), err)
			}

			switch reader {
			case opened:
				service, live = openInAnotherProcess(t, r)
			case caughtUp:
				if _, err := service.catchUpRoom(ctx, service.store.Pool, r.room, live); err != nil {
					t.Fatal(err)
				}
			case copied:
				loaded, err := p.LoadDocument(ctx, r.room)
				if err != nil {
					t.Fatal(err)
				}
				testcleanup.Add(t, loaded.Doc.Destroy)
				live = loaded.Doc
			}
			const landed = start + len(predecessorText+"\n\n") + replaced
			requireLandedThrough(t, live, pasted+replaced, landed)
			if service == nil {
				return
			}
			waitForLandedAppends(t, service, r.room)
			if left := guardedMarkerCount(t, r.service.store, r.room); left != 0 {
				t.Errorf("%d waiting ranges are left once both messages landed", left)
			}
			_, again := openInAnotherProcess(t, r)
			requireLandedThrough(t, again, pasted+replaced, landed)
		})
	}
}

func TestAPartlyLandedMessageKeepsItsFactsAcrossAReload(t *testing.T) {
	t.Parallel()
	const firstText, secondText, landed = "First.", "Second.", 4500
	const start = waitingStart - waitingDeletion + len(firstText+"\n\n") + len(secondText+"\n\n") + landed
	for _, together := range []bool{false, true} {
		for _, row := range []struct {
			size  int
			lands bool
		}{{5000, true}, {6500, false}} {
			t.Run(fmt.Sprintf("%d more characters, stored in one batch with the landing %t", row.size, together), func(t *testing.T) {
				t.Parallel()
				r, page := openWaitingRoom(t)
				let := func() {}
				if together {
					let = r.holdAppends(t)
				}
				first, second := typedPredecessor(t, r, 1001, firstText), typedPredecessor(t, r, 1002, secondText)
				writer := waitingWriter(t, r, first, second)
				fragment := writer.GetXmlFragment(fragmentName)
				opening := xmlTextWithPrefix(t, fragment, "aaaa")
				inFirst, inSecond := xmlTextWithPrefix(t, fragment, firstText), xmlTextWithPrefix(t, fragment, secondText)
				message := docspeer.Transact(writer, func(tx *crdt.Transaction) {
					opening.Delete(tx, 0, waitingDeletion)
					inFirst.Insert(tx, 0, strings.Repeat("f", landed), nil)
					inSecond.Insert(tx, 0, strings.Repeat("s", row.size), nil)
				})
				answered := len(page.statuses)
				page.sendOwnEdit(message)
				if together {
					r.awaitWaitingPart(t)
				} else {
					page.awaitAnsweredZero(answered, "the waiting message")
					awaitStoredMessage(t, r)
				}
				applyPredecessor(t, r.service.srv.GetDoc(r.room), first)
				if together {
					if count := guardedMarkerCount(t, r.service.store, r.room); count != 0 {
						t.Fatalf("the message stored %d ranges before its landing was stored", count)
					}
					batches := r.service.appendFigures.batches.Load()
					let()
					waitForLandedAppends(t, r.service, r.room)
					if stored := r.service.appendFigures.batches.Load() - batches; stored != 1 {
						t.Fatalf("the message and its landing were stored in %d batches, want one", stored)
					}
					awaitStoredMessage(t, r)
				}
				waitForLandedAppends(t, r.service, r.room)
				loaded, err := loadRoomHistory(context.Background(), NewPgVersioned(r.service.store), r.room)
				if err != nil {
					t.Fatal(err)
				}
				want := messageSize{growth: landed - waitingDeletion, visible: landed}
				if messages := loaded.guarded.messages; len(messages) != 1 || messages[0].size == nil || *messages[0].size != want {
					t.Fatalf("the partly landed message is stored as %q, want the facts %+v", describedMessages(messages), want)
				}
				closeWaitingRoom(t, r)

				_, live := openInAnotherProcess(t, r)
				if got := live.StateVector()[waitingClient]; got != landed {
					t.Fatalf("the message is loaded through clock %d, want %d", got, landed)
				}
				applyPredecessor(t, live, second)
				if row.lands {
					requireLandedThrough(t, live, uint64(landed+row.size), start+row.size)
				} else {
					requireLandedThrough(t, live, landed, start)
				}
			})
		}
	}
}

func replaceBehind(t *testing.T, r sizeRoom, predecessor []byte, predecessorText string, deletes, inserts int) []byte {
	t.Helper()
	writer := waitingWriter(t, r, predecessor)
	fragment := writer.GetXmlFragment(fragmentName)
	opening, behind := xmlTextWithPrefix(t, fragment, "aaaa"), xmlTextWithPrefix(t, fragment, predecessorText)
	return docspeer.Transact(writer, func(tx *crdt.Transaction) {
		if deletes > 0 {
			opening.Delete(tx, 0, deletes)
		}
		behind.Insert(tx, 0, strings.Repeat("f", inserts), nil)
	})
}

func TestTheSavedStartOfAMessageIsNeverStoredWithoutItsWaitingPart(t *testing.T) {
	t.Parallel()
	const predecessorText = "First."
	const start = waitingStart + len(predecessorText+"\n\n")
	for _, row := range []struct {
		inserts int
		clock   uint64
		text    int
	}{{9000, 9000, start - 1000}, {11000, 0, start - waitingDeletion}} {
		t.Run(fmt.Sprintf("%d characters in place of 10,000", row.inserts), func(t *testing.T) {
			t.Parallel()
			r, page := openWaitingRoom(t)
			release := make(chan struct{})
			testcleanup.Add(t, sync.OnceFunc(func() { close(release) }))
			r.service.beforeParkedAppend = func(string) { <-release }
			predecessor := typedPredecessor(t, r, 1001, predecessorText)
			rows := len(storedRows(t, r.service.store, r.room))
			page.sendOwnEdit(replaceBehind(t, r, predecessor, predecessorText, waitingDeletion, row.inserts))
			awaitStoredMessage(t, r)
			waitForLandedAppends(t, r.service, r.room)
			requireFirstMessageFacts(t, r, "once the start of its message was stored,", messageSize{growth: -waitingDeletion})
			if stored := len(storedRows(t, r.service.store, r.room)); stored != rows+1 {
				t.Fatalf("the message was stored in %d rows, want one", stored-rows)
			}

			_, live := openInAnotherProcess(t, r)
			requireLandedThrough(t, live, 0, waitingStart-waitingDeletion)
			applyPredecessor(t, live, predecessor)
			requireLandedThrough(t, live, row.clock, row.text)
		})
	}
}

func TestAMessageAndItsLandingFlushedInOneTransactionLeaveOnlyTheRestWaiting(t *testing.T) {
	t.Parallel()
	const firstText, secondText = "First.", "Second."
	const start = waitingStart - waitingDeletion + len(firstText+"\n\n") + len(secondText+"\n\n") + landedPieceBytes
	for _, atOnce := range []bool{false, true} {
		t.Run(fmt.Sprintf("the transaction sends each write at once %t", atOnce), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r, page := openWaitingRoom(t)
			let := r.holdAppends(t)
			first, second := typedPredecessor(t, r, 1001, firstText), typedPredecessor(t, r, 1002, secondText)
			writer := waitingWriter(t, r, first, second)
			fragment := writer.GetXmlFragment(fragmentName)
			opening := xmlTextWithPrefix(t, fragment, "aaaa")
			inFirst, inSecond := xmlTextWithPrefix(t, fragment, firstText), xmlTextWithPrefix(t, fragment, secondText)
			page.sendOwnEdit(docspeer.Transact(writer, func(tx *crdt.Transaction) {
				opening.Delete(tx, 0, waitingDeletion)
				inFirst.Insert(tx, 0, strings.Repeat("f", landedPieceBytes), nil)
				inSecond.Insert(tx, 0, strings.Repeat("s", 5000), nil)
			}))
			live := r.awaitWaitingPart(t)
			flushTwice := func(ctx context.Context, tx pgx.Tx, flush func(roomPoint) error) error {
				if err := lockDocumentRoom(ctx, tx, r.room); err != nil {
					return err
				}
				_, point, _, err := r.service.readPoint(r.room, live)
				if err != nil {
					return err
				}
				if err := flush(point); err != nil {
					return err
				}
				applyPredecessor(t, live, first)
				if _, point, _, err = r.service.readPoint(r.room, live); err != nil {
					return err
				}
				return flush(point)
			}
			if atOnce {
				tx, err := r.service.store.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				flush := &RoomFlush{service: r.service, room: r.room, cursor: r.service.cursorOf(live)}
				if err := flushTwice(ctx, tx, func(point roomPoint) error { return r.service.flushThrough(ctx, tx, flush, point.seq) }); err != nil {
					t.Fatal(err)
				}
				if err := r.service.commitConsuming(ctx, tx.Commit, []roomCapture{flushCapture(flush)}, nil); err != nil {
					t.Fatal(err)
				}
			} else if err := joinedWrite(r.service, func(ctx context.Context) error {
				tx, _ := txFromContext(ctx)
				return flushTwice(ctx, tx, func(point roomPoint) error { return ledgerFrom(ctx).flushThrough(ctx, tx, r.room, point) })
			}); err != nil {
				t.Fatal(err)
			}
			requireFirstMessageFacts(t, r, "after a transaction that stored it and its landing,", onePieceFacts)
			if count := guardedMarkerCount(t, r.service.store, r.room); count != 1 {
				t.Fatalf("the message has %d markers after a part of it landed, want one for the rest", count)
			}
			let()
			waitForLandedAppends(t, r.service, r.room)

			_, reloaded := openInAnotherProcess(t, r)
			requireLandedThrough(t, reloaded, landedPieceBytes, start-len(secondText+"\n\n"))
			applyPredecessor(t, reloaded, second)
			requireLandedThrough(t, reloaded, landedPieceBytes+5000, start+5000)
		})
	}
}

func TestAWaitingPartThatAnotherProcessRefusedLeavesItsMessagesSavedStart(t *testing.T) {
	t.Parallel()
	const predecessorText = "First."
	for _, joined := range []bool{false, true} {
		t.Run(fmt.Sprintf("stored in another write's transaction %t", joined), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r, page := openWaitingRoom(t)
			predecessor := typedPredecessor(t, r, 1001, predecessorText)
			let := func() {}
			if joined {
				let = r.holdAppends(t)
			}
			elsewhere := NewPgVersioned(storetest.SecondProcess(t, r.service.store))
			if _, _, err := elsewhere.RefuseGuarded(ctx, r.room, []crdt.ID{{Client: waitingClient, Clock: 0}}, errors.New("membership")); err != nil {
				t.Fatal(err)
			}
			answered := len(page.statuses)
			page.sendOwnEdit(replaceBehind(t, r, predecessor, predecessorText, waitingDeletion, 9000))
			if joined {
				live := r.awaitWaitingPart(t)
				if err := joinedWrite(r.service, func(ctx context.Context) error {
					tx, _ := txFromContext(ctx)
					if err := lockDocumentRoom(ctx, tx, r.room); err != nil {
						return err
					}
					_, point, _, err := r.service.readPoint(r.room, live)
					if err != nil {
						return err
					}
					return ledgerFrom(ctx).flushThrough(ctx, tx, r.room, point)
				}); err != nil {
					t.Fatal(err)
				}
				let()
			}
			ended := page.readUntilEndWithin(20 * time.Second)
			requireNoOneFor(t, page, answered, ended, "the message whose waiting part another process refused")
			waitForLandedAppends(t, r.service, r.room)
			if count := guardedMarkerCount(t, r.service.store, r.room); count != 0 {
				t.Fatalf("the refused part still has %d markers", count)
			}
			_, live := openInAnotherProcess(t, r)
			requireLandedThrough(t, live, 0, waitingStart-waitingDeletion)
			applyPredecessor(t, live, predecessor)
			requireLandedThrough(t, live, 0, waitingStart-waitingDeletion+len(predecessorText+"\n\n"))
		})
	}
}

func TestARoomIsChargedForAWaitingPartWhenItArrives(t *testing.T) {
	t.Parallel()
	for _, deletes := range []int{0, waitingDeletion} {
		t.Run(fmt.Sprintf("the message deletes %d characters at once", deletes), func(t *testing.T) {
			t.Parallel()
			r, page := openWaitingRoom(t)
			waitForLandedAppends(t, r.service, r.room)
			storedBytes := func() (size int64) {
				for _, row := range storedRows(t, r.service.store, r.room) {
					size += int64(len(row.update))
				}
				return size
			}
			r.service.reviseRoomCharge(t.Context(), r.room)
			charged, stored := chargeBesideItsRendering(r.service, r.room), storedBytes()
			predecessor := typedPredecessor(t, r, 1001, "First.")
			answered := len(page.statuses)
			page.sendOwnEdit(replaceBehind(t, r, predecessor, "First.", deletes, 9000))
			page.awaitAnsweredZero(answered, "the waiting message")
			awaitStoredMessage(t, r)
			waitForLandedAppends(t, r.service, r.room)
			took := storedBytes() - stored
			if got := chargeBesideItsRendering(r.service, r.room) - charged; took < 9000 || got < took*heapPerCharacter {
				t.Fatalf("the room is charged %d more for the %d bytes the message stored, want at least %d", got, took, took*heapPerCharacter)
			}
			r.service.reviseRoomCharge(t.Context(), r.room)
			charge, want := chargeBesideItsRendering(r.service, r.room), loadedCharge(t, r.service, r.room)-blocksCharge(r.service.srv.GetDoc(r.room))
			if most := want + mostThatARootTakes + int64(deletes)*heapPerCharacter; charge <= want-mostThatARootTakes || charge > most {
				t.Fatalf("the room is charged %d once its rows are read again, want %d, as after a reload, and at most %d with the deleted text", charge, want, most)
			}
		})
	}
}

func chargeBesideItsRendering(service *Service, room string) int64 {
	load := service.instanceOf(service.srv.GetDoc(room)).resident
	service.roomSlots.mu.Lock()
	defer service.roomSlots.mu.Unlock()
	return load.uncapped - load.kept
}

type waitingProcess struct {
	service *Service
	live    *crdt.Doc
	room    string
}

func (p waitingProcess) receive(t *testing.T, predecessor []byte) {
	t.Helper()
	applyPredecessor(t, p.live, predecessor)
	waitForLandedAppends(t, p.service, p.room)
}

func (p waitingProcess) catchUp(t *testing.T) {
	t.Helper()
	if outcome, err := p.service.catchUpRoom(context.Background(), p.service.store.Pool, p.room, p.live); err != nil || outcome == catchUpGone || outcome == catchUpReplaced {
		t.Fatalf("catch the room up: outcome %d, %v", outcome, err)
	}
}

const (
	firstPieceText, secondPieceText, thirdPieceText = "First.", "Second.", "Third."

	landedPieceBytes = 4500
	threePieceStart  = waitingStart - waitingDeletion + len(firstPieceText+"\n\n") + len(secondPieceText+"\n\n") + len(thirdPieceText+"\n\n") + 2*landedPieceBytes
)

var (
	onePieceFacts  = messageSize{growth: landedPieceBytes - waitingDeletion, visible: landedPieceBytes}
	twoPiecesFacts = messageSize{growth: 2*landedPieceBytes - waitingDeletion, visible: 2 * landedPieceBytes}
)

func openThreePieceMessage(t *testing.T, size int) (r sizeRoom, one, two waitingProcess, first, second, third []byte) {
	t.Helper()
	r, page := openWaitingRoom(t)
	first, second, third = typedPredecessor(t, r, 1001, firstPieceText), typedPredecessor(t, r, 1002, secondPieceText), typedPredecessor(t, r, 1004, thirdPieceText)
	writer := waitingWriter(t, r, first, second, third)
	fragment := writer.GetXmlFragment(fragmentName)
	opening := xmlTextWithPrefix(t, fragment, "aaaa")
	inFirst, inSecond, inThird := xmlTextWithPrefix(t, fragment, firstPieceText), xmlTextWithPrefix(t, fragment, secondPieceText), xmlTextWithPrefix(t, fragment, thirdPieceText)
	message := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		opening.Delete(tx, 0, waitingDeletion)
		inFirst.Insert(tx, 0, strings.Repeat("f", landedPieceBytes), nil)
		inSecond.Insert(tx, 0, strings.Repeat("s", landedPieceBytes), nil)
		inThird.Insert(tx, 0, strings.Repeat("t", size), nil)
	})
	answered := len(page.statuses)
	page.sendOwnEdit(message)
	page.awaitAnsweredZero(answered, "the waiting message")
	awaitStoredMessage(t, r)
	requireFirstMessageFacts(t, r, "before any piece landed", messageSize{growth: -waitingDeletion})
	one = waitingProcess{service: r.service, live: r.service.srv.GetDoc(r.room), room: r.room}
	elsewhere, live := openInAnotherProcess(t, r)
	return r, one, waitingProcess{service: elsewhere, live: live, room: r.room}, first, second, third
}

func requireThirdPieceJudged(t *testing.T, r sizeRoom, last waitingProcess, third []byte, size int, lands bool) {
	t.Helper()
	requireFirstMessageFacts(t, r, "after two pieces", twoPiecesFacts)
	requireLandedThrough(t, last.live, 2*landedPieceBytes, threePieceStart-len(thirdPieceText+"\n\n"))
	applyPredecessor(t, last.live, third)
	if lands {
		requireLandedThrough(t, last.live, uint64(2*landedPieceBytes+size), threePieceStart+size)
	} else {
		requireLandedThrough(t, last.live, 2*landedPieceBytes, threePieceStart)
	}
}

func TestAMessageThatLandsInTwoProcessesIsJudgedByAllItsPieces(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name string
		land func(t *testing.T, r sizeRoom, one, two waitingProcess, first, second []byte) waitingProcess
	}{
		{
			name: "the second process lands the second piece and the third",
			land: func(t *testing.T, r sizeRoom, one, two waitingProcess, first, second []byte) waitingProcess {
				one.receive(t, first)
				requireFirstMessageFacts(t, r, "after the first piece", onePieceFacts)
				two.catchUp(t)
				two.receive(t, second)
				return two
			},
		},
		{
			name: "the second process lands the second piece and the first process the third",
			land: func(t *testing.T, r sizeRoom, one, two waitingProcess, first, second []byte) waitingProcess {
				one.receive(t, first)
				requireFirstMessageFacts(t, r, "after the first piece", onePieceFacts)
				two.catchUp(t)
				two.receive(t, second)
				one.catchUp(t)
				return one
			},
		},
		{
			name: "the second process lands a piece that the first process stored with a later one",
			land: func(t *testing.T, r sizeRoom, one, two waitingProcess, first, second []byte) waitingProcess {
				one.receive(t, first)
				one.receive(t, second)
				requireFirstMessageFacts(t, r, "after the first process landed two pieces", twoPiecesFacts)
				two.receive(t, first)
				requireFirstMessageFacts(t, r, "after the second process landed the first piece again", twoPiecesFacts)
				two.catchUp(t)
				return two
			},
		},
	} {
		for _, row := range []struct {
			size  int
			lands bool
		}{{900, true}, {1100, false}} {
			t.Run(fmt.Sprintf("%s, %d more characters", order.name, row.size), func(t *testing.T) {
				t.Parallel()
				r, one, two, first, second, third := openThreePieceMessage(t, row.size)
				requireThirdPieceJudged(t, r, order.land(t, r, one, two, first, second), third, row.size, row.lands)
			})
		}
	}
}

func TestARoomThatLandsOverFactsItHasNotReadLoadsThem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		size  int
		lands bool
	}{{900, true}, {1100, false}} {
		t.Run(fmt.Sprintf("%d more characters", row.size), func(t *testing.T) {
			t.Parallel()
			r, one, two, first, second, third := openThreePieceMessage(t, row.size)
			one.receive(t, first)
			requireFirstMessageFacts(t, r, "after the first piece", onePieceFacts)

			both := mergedEdits(t, first, second)
			applyPredecessor(t, two.live, both)
			waitFor(t, roomWait(t), "the room that had not read the first piece's facts to close", func() bool {
				return two.service.srv.GetDoc(r.room) != two.live
			})
			requireFirstMessageFacts(t, r, "after the room closed", onePieceFacts)

			if err := two.service.warmLiveDocument(context.Background(), r.room); err != nil {
				t.Fatal(err)
			}
			two.live = two.service.srv.GetDoc(r.room)
			two.receive(t, both)
			requireThirdPieceJudged(t, r, two, third, row.size, row.lands)
		})
	}
}

func TestAMessageLeavesTheFactsOfAStoredMessageItRepeats(t *testing.T) {
	t.Parallel()
	const firstText, secondText = "First.", "Second."
	const firstDeletion, firstInsert, secondDeletion, secondInsert = 4000, 3000, 6000, 5000
	const end = waitingStart - firstDeletion - secondDeletion + firstInsert + secondInsert + len(firstText+"\n\n") + len(secondText+"\n\n")
	for _, reloaded := range []bool{false, true} {
		t.Run(fmt.Sprintf("the rest lands after a reload %t", reloaded), func(t *testing.T) {
			t.Parallel()
			r, page := openWaitingRoom(t)
			let := r.holdAppends(t)
			first, second := typedPredecessor(t, r, 1001, firstText), typedPredecessor(t, r, 1002, secondText)
			writer := waitingWriter(t, r, first, second)
			fragment := writer.GetXmlFragment(fragmentName)
			opening := xmlTextWithPrefix(t, fragment, "aaaa")
			inFirst, inSecond := xmlTextWithPrefix(t, fragment, firstText), xmlTextWithPrefix(t, fragment, secondText)
			earlier := docspeer.Transact(writer, func(tx *crdt.Transaction) {
				opening.Delete(tx, 0, firstDeletion)
				inFirst.Insert(tx, 0, strings.Repeat("f", firstInsert), nil)
			})
			later := docspeer.Transact(writer, func(tx *crdt.Transaction) {
				opening.Delete(tx, 0, secondDeletion)
				inSecond.Insert(tx, 0, strings.Repeat("s", secondInsert), nil)
			})
			facts := messageSize{growth: -secondDeletion}
			appendWaitingMessage(t, NewPgVersioned(storetest.SecondProcess(t, r.service.store)), r.room, later, facts)

			page.sendOwnEdit(mergedEdits(t, earlier, later))
			live := r.awaitWaitingPart(t)
			applyPredecessor(t, live, first)
			if got := live.StateVector()[waitingClient]; got != firstInsert {
				t.Fatalf("the message landed through clock %d, want %d", got, firstInsert)
			}
			requireFirstMessageFacts(t, r, "after a message that repeats it landed in part,", facts)

			rows := len(storedRows(t, r.service.store, r.room))
			let()
			waitForLandedAppends(t, r.service, r.room)
			testwait.Until(t, "the message's own append", func() (int, bool) {
				count := len(storedRows(t, r.service.store, r.room))
				return count, count > rows
			})
			requireFirstMessageFacts(t, r, "after the message that repeats it was stored,", facts)
			if reloaded {
				closeWaitingRoom(t, r)
				_, live = openInAnotherProcess(t, r)
			} else {
				waitingProcess{service: r.service, live: live, room: r.room}.catchUp(t)
			}
			applyPredecessor(t, live, second)
			requireLandedThrough(t, live, firstInsert+secondInsert, end)
		})
	}
}

func TestAMessageKeepsTheCreditForWaitingTextThroughACompaction(t *testing.T) {
	t.Parallel()
	const typist crdt.ClientID = 1005
	const firstText, secondText = "First.", "Second."
	const end = waitingStart - waitingDeletion + len(firstText+"\n\n") + len(secondText+"\n\n")
	for _, row := range []struct {
		size    int
		lands   bool
		deletes int
	}{{9000, true, 0}, {11000, false, 0}, {9000, true, 4}, {11000, false, 4}} {
		t.Run(fmt.Sprintf("%d characters in place of 10,000 that wait, and %d deleted at once", row.size, row.deletes), func(t *testing.T) {
			t.Parallel()
			r, page := openWaitingRoom(t)
			first, second := typedPredecessor(t, r, 1001, firstText), typedPredecessor(t, r, 1002, secondText)
			earlier := r.writer(t, typist)
			if err := decodeStoredState(earlier, first); err != nil {
				t.Fatal(err)
			}
			fragment := earlier.GetXmlFragment(fragmentName)
			opening, inFirst := xmlTextWithPrefix(t, fragment, "aaaa"), xmlTextWithPrefix(t, fragment, firstText)
			replaced := docspeer.Transact(earlier, func(tx *crdt.Transaction) {
				opening.Delete(tx, 0, waitingDeletion)
				inFirst.Insert(tx, 0, strings.Repeat("x", waitingDeletion), nil)
			})
			writer := waitingWriter(t, r, first, second, replaced)
			fragment = writer.GetXmlFragment(fragmentName)
			waiting, inSecond := xmlTextWithPrefix(t, fragment, "xxxx"), xmlTextWithPrefix(t, fragment, secondText)
			opening = xmlTextWithPrefix(t, fragment, "aaaa")
			message := docspeer.Transact(writer, func(tx *crdt.Transaction) {
				if row.deletes > 0 {
					opening.Delete(tx, 0, row.deletes)
				}
				waiting.Delete(tx, 0, waitingDeletion)
				inSecond.Insert(tx, 0, strings.Repeat("s", row.size), nil)
			})
			for index, edit := range [][]byte{replaced, message} {
				answered := len(page.statuses)
				page.sendOwnEdit(edit)
				page.awaitAnsweredZero(answered, "a waiting message")
				testwait.Until(t, "the message's own append", func() (int, bool) {
					count := guardedMarkerCount(t, r.service.store, r.room)
					return count, count > index
				})
			}
			closeWaitingRoom(t, r)
			compactAged(t, NewPgVersioned(r.service.store), r.service.store, r.room)
			if rows := len(storedRows(t, r.service.store, r.room)); rows != 1 {
				t.Fatalf("the compaction left %d rows, want one", rows)
			}

			_, live := openInAnotherProcess(t, r)
			applyPredecessor(t, live, first)
			if got := live.StateVector()[typist]; got != waitingDeletion {
				t.Fatalf("the replaced text landed through clock %d, want %d", got, waitingDeletion)
			}
			applyPredecessor(t, live, second)
			if row.lands {
				requireLandedThrough(t, live, uint64(row.size), end-row.deletes+row.size)
			} else {
				requireLandedThrough(t, live, 0, end-row.deletes)
			}
		})
	}
}

func TestARefusedWaitingPartKeepsItsPlaceInItsBatch(t *testing.T) {
	t.Parallel()
	for _, joined := range []bool{false, true} {
		t.Run(fmt.Sprintf("stored in another write's transaction %t", joined), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r, page := openWaitingRoom(t)
			requireSaved(t, page, "the page's first edit", typedPredecessor(t, r, 1100, "x"))
			waitForLandedAppends(t, r.service, r.room)
			live := r.service.srv.GetDoc(r.room)
			instance, rendering := r.service.instanceOf(live), r.service.renderingOf(live)
			var seq uint64
			live.View(func(*crdt.ApplyView) { seq = rendering.seq })
			var origin any
			var admission *schemaAdmission
			instance.unstoredMu.Lock()
			for peer, known := range instance.delivery.peers {
				origin, admission = peer, known
			}
			instance.unstoredMu.Unlock()
			if admission == nil {
				t.Fatal("the room knows no page")
			}

			predecessor := typedPredecessor(t, r, 1001, "First.")
			second := replaceBehind(t, r, predecessor, "First.", 0, 20)
			thirdWriter := copyPageDocument(t, mergedEdits(t, r.state(), predecessor), 1004)
			behind := xmlTextWithPrefix(t, thirdWriter.GetXmlFragment(fragmentName), "First.")
			third := docspeer.Transact(thirdWriter, func(tx *crdt.Transaction) { behind.Insert(tx, 0, "third", nil) })
			waits := func(update []byte, owed ...guardedRange) (ranges []guardedRange, message *waitingMessage) {
				ranges, err := insertedRanges(update)
				if err != nil {
					t.Fatal(err)
				}
				return ranges, arrivedPart(slices.Concat(ranges, owed), nil, owedRanges(owed), &messageSize{})
			}
			secondRanges, secondMessage := waits(second, guardedRange{client: waitingClient, clock: 20, length: 5})
			thirdRanges, thirdMessage := waits(third)

			elsewhere := NewPgVersioned(storetest.SecondProcess(t, r.service.store))
			if _, _, err := elsewhere.RefuseGuarded(ctx, r.room, []crdt.ID{{Client: waitingClient, Clock: 0}}, errors.New("membership")); err != nil {
				t.Fatal(err)
			}
			head := storedHead(t, r.service.store, r.room)
			classes := []documentUpdateClass{
				{update: typedPredecessor(t, r, 1002, "Second."), contentChanged: true},
				{update: bytes.Clone(emptyUpdateV1), row: second, guarded: secondRanges, message: secondMessage.record},
				{update: bytes.Clone(emptyUpdateV1), row: third, guarded: thirdRanges, message: thirdMessage.record},
			}
			queued := make([]*queuedClass, len(classes))
			for index, class := range classes {
				class.seq, class.durable, class.cursor, class.instance = seq+uint64(index+1), true, &instance.cursor, instance
				class.origin, class.admission = origin, admission
				queued[index] = r.service.queueUpdateClass(r.room, class.update, class, false)
				instance.listUnstored(queued[index])
			}
			answered := len(page.statuses)
			if joined {
				if err := joinedWrite(r.service, func(ctx context.Context) error {
					tx, _ := txFromContext(ctx)
					if err := lockDocumentRoom(ctx, tx, r.room); err != nil {
						return err
					}
					return ledgerFrom(ctx).flushThrough(ctx, tx, r.room, roomPoint{cursor: &instance.cursor, seq: seq + uint64(len(classes))})
				}); err != nil {
					t.Fatalf("the write that stores the batch: %v", err)
				}
			}
			adapter := &servicePersistenceAdapter{store: r.service.persistence, service: r.service}
			for index, class := range queued {
				if stored, err := adapter.StoreUpdateStored(ctx, r.room, class.update); err != nil || !stored {
					t.Fatalf("update %d of the batch: stored %t, %v", index+1, stored, err)
				}
			}
			if got := storedHead(t, r.service.store, r.room); got != head+3 {
				t.Fatalf("the batch took the head from %d to %d, want one row for each update", head, got)
			}
			if got := thirdMessage.record.version.Load(); got != head+3 {
				t.Fatalf("the third update's message has version %d, want %d", got, head+3)
			}
			for _, row := range storedRows(t, r.service.store, r.room) {
				held, err := insertedRanges(row.update)
				if err != nil {
					t.Fatal(err)
				}
				if rangesMeet(held, secondRanges) || rangesMeet(held, thirdRanges) != (row.version == head+3) {
					t.Fatalf("row %d holds %v, want the third update in row %d and the refused one in none", row.version, held, head+3)
				}
			}
			if count := guardedMarkerCount(t, r.service.store, r.room); count != 1 {
				t.Fatalf("the document has %d markers, want the third update's alone", count)
			}
			ended := page.readUntilEndWithin(20 * time.Second)
			requireNoOneFor(t, page, answered, ended, "the part that another process refused")
		})
	}
}

func TestASecondWaitingReplacementKeepsTheDeletionItsPredecessorDrains(t *testing.T) {
	t.Parallel()
	r, _ := openWaitingRoom(t)
	pageA, pageB := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
	predecessor := typedPredecessor(t, r, 1113, "before")
	writerA := r.writer(t, 1114)
	if err := decodeStoredState(writerA, predecessor); err != nil {
		t.Fatal(err)
	}
	fragmentA := writerA.GetXmlFragment(fragmentName)
	opening := xmlTextWithPrefix(t, fragmentA, "aaaa")
	runA := xmlTextWithPrefix(t, fragmentA, "before")
	messageA := docspeer.Transact(writerA, func(tx *crdt.Transaction) {
		opening.Delete(tx, 0, 10_000)
		runA.Insert(tx, 0, strings.Repeat("a", 9_000), nil)
	})
	writerB := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(writerA, nil), 1115)
	runB := xmlTextWithPrefix(t, writerB.GetXmlFragment(fragmentName), strings.Repeat("a", 9_000))
	messageB := docspeer.Transact(writerB, func(tx *crdt.Transaction) {
		runB.Delete(tx, 0, 9_000)
		runB.Insert(tx, 0, strings.Repeat("b", 8_000), nil)
	})
	answeredA, answeredB := len(pageA.statuses), len(pageB.statuses)
	pageA.sendOwnEdit(messageA)
	pageA.awaitAnsweredZero(answeredA, "the first replacement")
	pageB.sendOwnEdit(messageB)
	pageB.awaitAnsweredZero(answeredB, "the second replacement")
	requireSaved(t, r.dial(t, currentPageCapabilities), "the predecessor", predecessor)
	pageA.requireResyncedTo1(answeredA, "the first replacement became ready")
	pageB.requireResyncedTo1(answeredB, "the second replacement became ready")
	r.requireTextBytes(t, "after both replacements", waitingStart-2_000+len("before\n\n"))
	if text := r.text(t); !strings.Contains(text, strings.Repeat("b", 8_000)) || strings.Contains(text, strings.Repeat("a", 9_000)) {
		t.Fatal("the second replacement lost its deletion credit")
	}
	closeWaitingRoom(t, r)
	_, live := openInAnotherProcess(t, r)
	if got := markdownIn(live); len(got) != waitingStart-2_000+len("before\n\n") || !strings.Contains(got, strings.Repeat("b", 8_000)) {
		t.Fatalf("the stored text after a restart has %d bytes and replacement %t", len(got), strings.Contains(got, strings.Repeat("b", 8_000)))
	}
}

func TestAnUndoOfAWholeDeletionThatWaitsForAnotherEditIsSaved(t *testing.T) {
	t.Parallel()
	r := openCoAuthoredRoom(t)
	page := r.dial(t, currentPageCapabilities)
	writer := waitingWriter(t, r)
	fragment := writer.GetXmlFragment(fragmentName)
	requireSaved(t, page, "the deletion of all but the first paragraph", docspeer.Transact(writer, func(tx *crdt.Transaction) {
		fragment.Delete(tx, 1, wholeDocumentParagraphs)
	}))
	first := typedPredecessor(t, r, 1202, "First.")
	if err := decodeStoredState(writer, first); err != nil {
		t.Fatal(err)
	}
	const part = wholeDocumentParagraphs / 2
	undo := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		insertCoAuthored(tx, fragment, 2, part)
		insertCoAuthored(tx, fragment, 1, part)
	})
	requireLargerThanTheTextLimit(t, "the undo", undo)
	answered := len(page.statuses)
	page.sendOwnEdit(undo)
	page.awaitAnsweredZero(answered, "the undo that waits in part")
	awaitStoredMessage(t, r)
	waitForLandedAppends(t, r.service, r.room)

	service, live := openInAnotherProcess(t, r)
	waitingProcess{service: service, live: live, room: r.room}.receive(t, first)
	if got, want := markdownIn(live), markdownIn(writer); got != want {
		t.Fatalf("the document has %d bytes of text once the undo landed, want the %d of the page that sent it", len(got), len(want))
	}
}
