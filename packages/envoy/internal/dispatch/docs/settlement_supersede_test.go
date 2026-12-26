package docs

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A settlement whose room moves to a new generation once the settlement has read it, before its
// stamp's check, ends there only where the move superseded the room. After a quiesce or an
// eviction, which move the room's supersede mark with its generation (supersedeLocked), it ends as
// a settlement of an older room: it makes no other try, counts no retry and no deferral and writes
// no version, and the document still owes the edit it read. After a new arming alone, as an
// edit's update observer makes (scheduleSettle), which moves no supersede mark, it versions what
// it read in its one try.
func TestASettlementWhoseRoomMovesAfterItsReadEndsOnlyWhereTheMoveSupersededIt(t *testing.T) {
	t.Parallel()
	for _, move := range []struct {
		name       string
		move       func(service *Service, room string) error
		supersedes bool
	}{
		{"a quiesce", func(service *Service, _ string) error { return service.Quiesce(context.Background()) }, true},
		{"an eviction", func(service *Service, room string) error { return service.Evict(context.Background(), room) }, true},
		{"a new arming", func(service *Service, room string) error { service.scheduleSettle(room); return nil }, false},
	} {
		t.Run(move.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID, _ := roundTripService(t)
			registry := metrics.New()
			service.RegisterSpellingEvents(registry)
			seedRoom(t, service, artifactID, craftedDocument, nil)
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("load the document's room: %v", err)
			}
			editAsPeer(t, service, artifactID, appendParagraph("Typed."))
			waitForLandedAppends(t, service, artifactID)
			before := latestVersionNumber(t, service, artifactID)
			var tries atomic.Int32
			service.afterSettleReadBeforeLock = func(room string) {
				if room == artifactID {
					tries.Add(1)
				}
			}
			moved := make(chan error, 1)
			service.afterSettleRead = onFirst(artifactID, func() {
				state := service.room(artifactID)
				state.mu.Lock()
				read, readSupersede := state.roomGeneration, state.supersede
				state.mu.Unlock()
				go func() { moved <- move.move(service, artifactID) }()
				testwait.Until(t, move.name+" to move the room's generation past the settlement's read", func() (uint64, bool) {
					state.mu.Lock()
					defer state.mu.Unlock()
					return state.roomGeneration, state.roomGeneration != read
				})
				state.mu.Lock()
				superseded := state.supersede != readSupersede
				state.mu.Unlock()
				if superseded != move.supersedes {
					t.Errorf("%s moved the room's supersede mark = %t, want %t", move.name, superseded, move.supersedes)
				}
			})

			settleNow(service, artifactID)
			if err := testwait.Receive(t, move.name+" to end", moved); err != nil {
				t.Fatalf("%s: %v", move.name, err)
			}
			if counts := spellingEventCounts(t, registry); tries.Load() != 1 || counts[spellingEventRetry] != 0 || counts[spellingEventDeferral] != 0 {
				t.Fatalf("the settlement made %d tries and the series counts %v, want one try, no retry and no deferral", tries.Load(), counts)
			}
			latest := latestVersionNumber(t, service, artifactID)
			if !move.supersedes {
				if stored := latestVersionMarkdown(t, service, artifactID); latest != before+1 || !strings.Contains(stored, "Typed.") {
					t.Fatalf("latest version = %d storing %q, want %d holding the typed paragraph: a new arming alone leaves the settlement to version what it read", latest, stored, before+1)
				}
				return
			}
			if latest != before {
				t.Fatalf("latest version = %d, want %d: a settlement of an older room versions nothing", latest, before)
			}
			if owed, err := settlementPending(context.Background(), service.store.Pool, artifactID); err != nil || !owed {
				t.Fatalf("the document owes a settlement: %v (%v), want it owing the edit the settlement read", owed, err)
			}
		})
	}
}

// A settlement that stamps block ids into its room, read while a live write was open, whose write
// finishes after the read and before the stamp's check, commits its stamp alone and starts again:
// the write's finish moved the room's supersede mark past the read and no generation
// (finishLiveWrite), so the same run's second try versions the write's text and the stamped
// block, leaving the document owing no settlement. The write's publish waits at its update
// observer until the settlement has read the room, so the read holds the write's text and the
// publish arms no settlement of its own; the write changes one paragraph's text in place, so the
// browser's block it did not touch still lacks its id at the read.
func TestASettlementWhoseStampAFinishedLiveWriteOutdatesStartsAgainAndVersionsTheWrite(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, "Typed with no block id.\n"))
	waitForLandedAppends(t, service, artifactID)
	stopEditTimerBeforeResumption(service, artifactID)

	published := make(chan chan struct{}, 1)
	var holding atomic.Bool
	holding.Store(true)
	service.beforeObserveUpdate = func(room string) {
		if room != artifactID || !holding.CompareAndSwap(true, false) {
			return
		}
		proceed := make(chan struct{})
		published <- proceed
		<-proceed
	}
	written := make(chan error, 1)
	go func() {
		written <- joinedWrite(service, func(ctx context.Context) error {
			return service.applyLive(ctx, artifactID, storedOrderAgent, func(doc *crdt.Doc, _ pmdoc.ValidDocument, transact func(func(*crdt.Transaction)), _ pmdoc.Form) error {
				text := openingText(doc, "First.")
				if text == nil {
					return errors.New("no paragraph opens with First.")
				}
				transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "Written by the agent. ", nil) })
				return nil
			})
		})
	}()
	proceed := testwait.Receive(t, "the agent's publish to reach its update observer", published)
	release := sync.OnceFunc(func() { close(proceed) })
	testcleanup.Add(t, release)

	state := service.room(artifactID)
	state.mu.Lock()
	generation, supersede := state.roomGeneration, state.supersede
	state.mu.Unlock()
	var tries, finishedIn, unstamped atomic.Int32
	var readHoldsWrite atomic.Bool
	service.afterSettleReadBeforeLock = func(room string) {
		if room == artifactID {
			tries.Add(1)
		}
	}
	service.afterSettleTreeRead = func(room string, read *pmdoc.Node) {
		if room != artifactID || tries.Load() != 1 {
			return
		}
		unstamped.Store(int32(pmdoc.BlockIDRepairCount(read)))
		markdown, err := pmdoc.Render(read)
		readHoldsWrite.Store(err == nil && strings.Contains(markdown, "Written by the agent."))
	}
	service.afterSettleRead = onFirst(artifactID, func() {
		release()
		if err := testwait.Receive(t, "the agent's write to publish and finish", written); err != nil {
			t.Fatalf("the agent's write: %v", err)
		}
		finishedIn.Store(tries.Load())
		state.mu.Lock()
		open, moved, superseded := state.liveWriter != nil, state.roomGeneration != generation, state.supersede != supersede
		state.mu.Unlock()
		if open || moved || !superseded {
			t.Fatalf("after the write ended it holds the room = %t, the room's generation moved = %t, its supersede mark moved = %t; want only the last: this test is for a write whose finish alone outdates the settlement", open, moved, superseded)
		}
	})
	before := latestVersionNumber(t, service, artifactID)

	settleNow(service, artifactID)
	service.afterSettleRead, service.afterSettleReadBeforeLock, service.afterSettleTreeRead = nil, nil, nil
	if unstamped.Load() == 0 || !readHoldsWrite.Load() {
		t.Fatalf("the settlement's first read lacks %d block ids and holds the write's text = %t, want a block to stamp and the text: this test proves nothing otherwise", unstamped.Load(), readHoldsWrite.Load())
	}
	if finishedIn.Load() != 1 || tries.Load() != 2 {
		t.Fatalf("the write finished in try %d of the settlement's %d, want in the first of two: the first commits the stamp alone, the second versions", finishedIn.Load(), tries.Load())
	}
	if latest := latestVersionNumber(t, service, artifactID); latest != before+1 {
		t.Fatalf("latest version = %d, want %d, the settlement's own", latest, before+1)
	}
	stored := latestVersionMarkdown(t, service, artifactID)
	for _, want := range []string{"Written by the agent. First.", "Typed with no block id."} {
		if !strings.Contains(stored, want) {
			t.Fatalf("the settlement's version stores %q, want %q among it", stored, want)
		}
	}
	if repairs := pmdoc.BlockIDRepairCount(liveTree(t, service, artifactID)); repairs != 0 {
		t.Fatalf("the room still lacks %d block ids, want the stamp written", repairs)
	}
	if owed, err := settlementPending(context.Background(), service.store.Pool, artifactID); err != nil || owed {
		t.Fatalf("the document owes a settlement: %v (%v), want none once the settlement versioned the write", owed, err)
	}
}
