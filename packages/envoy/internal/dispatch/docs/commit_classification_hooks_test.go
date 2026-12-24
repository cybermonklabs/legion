//go:build testhooks

package docs

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestATreeReadLeavesTheSettlementOfACommitPastItsPoint(t *testing.T) {
	t.Parallel()
	const settle = time.Hour
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	fake := clocktest.New(time.Now())
	deps := testServiceDeps(database)
	deps.Settle, deps.Clock = settle, fake
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	var armed atomic.Pointer[func()]
	installRoomHook(t, service, "OnReadPointDrainForTest", func(room string) {
		if room != artifactID {
			return
		}
		if land := armed.Swap(nil); land != nil {
			(*land)()
		}
	})
	room := newClassifiedRoomOn(t, service, database, artifactID, identifiedFixture(t, classifiedProse))
	held := holdEveryObserver(t, service, artifactID)
	room.load(t)
	live := room.live(t)
	from, _ := room.marks(t)
	fake.Advance(time.Minute)
	held.hold()
	commits := map[string]<-chan error{
		"A": commitHeld(t, room, held, replaceRun("Alpha paragraph holds words.", "Alpha paragraph holds the words of A."), from+1),
	}
	_, updateB := peerEdit(t, live, replaceRun("Bravo paragraph holds words.", "Bravo paragraph holds the words of B."))
	var landErr error
	land := func() {
		commits["B"] = commitAsPeer(live, updateB)
		select {
		case <-held.arrived:
		case <-testwait.Context(t).Done():
			landErr = errors.New("commit B's update observer never reached beforeObserveUpdate inside beforeReadPointDrain")
		}
	}
	armed.Store(&land)
	state := service.room(artifactID)
	generation := roomGenerationOf(state)
	read, err := service.readSettlementTree(state, live, artifactID, nil, false)
	switch {
	case commits["B"] == nil:
		t.Fatal("the tree read never called beforeReadPointDrain for the room")
	case landErr != nil:
		t.Fatal(landErr)
	case err != nil:
		t.Fatalf("read the settlement's tree: %v", err)
	}
	due := fake.Now().Add(settle)
	room.stream.awaitEntries(t, from+2)
	t.Run("the read point's drain delivered A and B with their observers held", func(t *testing.T) {
		logDeliveries(t, room, from)
		room.stream.checkDeliveries(t, room.record)
	})
	t.Run("the tree holds A and not B", func(t *testing.T) {
		if a := room.stream.entries[from]; any(read.point.cursor) != room.stream.load.instance || read.point.seq != a.seq {
			t.Errorf("the tree read is at position %d of %p, want A's, %d of the instance the room loaded", read.point.seq, read.point.cursor, a.seq)
		}
		markdown, _, err := pmdoc.RenderWithBlockOffsets(read.tree)
		if err != nil {
			t.Fatalf("render the tree read: %v", err)
		}
		if !strings.Contains(markdown, "the words of A") || strings.Contains(markdown, "the words of B") {
			t.Errorf("the tree read renders %q, want A's commit in it and B's not", markdown)
		}
	})
	t.Run("a settlement is armed for B", func(t *testing.T) {
		if roomGenerationOf(state) == generation {
			t.Error("the tree read armed no settlement: the room's generation stands where it stood before it")
		}
		fake.AwaitArmedAt(t, "the settlement armed for B", due)
	})
	held.release()
	awaitCommits(t, commits)
	fake.Advance(settle)
	t.Run("B is settled once the settle delay passes", func(t *testing.T) {
		testwait.Until(t, "the room's settlement to version B", func() (string, bool) {
			markdown := latestVersionMarkdown(t, service, artifactID)
			return markdown, strings.Contains(markdown, "the words of B")
		})
	})
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // countRenders records every document render the process makes, in the package variable documentRenders.
func TestAWarmWritesPublishTakesItsRenderingOnlyOnItsForksState(t *testing.T) {
	for _, row := range warmWriteRows() {
		t.Run(row.name, func(t *testing.T) {
			fixture := identifiedFixture(t, row.markdown(t))
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			if row.stored != nil {
				if _, err := NewPgVersioned(room.database).AppendUpdate(context.Background(), room.artifactID, row.stored(t, room, ids)); err != nil {
					t.Fatalf("store the row's update after its fixture: %v", err)
				}
			}
			room.load(t)
			write := row.prepare(t, room, ids)
			room.landAppends(t)
			reused, hasReused := residentReadCounter(t, room.service, "NoteReusedForTest")
			renders := countRenders(t)
			if _, err := room.service.Blocks(t.Context(), room.artifactID); err != nil {
				t.Fatalf("read the version before the write: %v", err)
			}
			from, _ := room.marks(t)
			var reusedBefore, reusedAfter int64
			if hasReused {
				reusedBefore = reused()
			}
			counted := len(renders())
			write(t)
			room.landAppends(t)
			reads := readResident(t, room, ids[0])
			rendered := renders()[counted:]
			if hasReused {
				reusedAfter = reused()
			}
			t.Logf("the write and the four resident reads rendered %d times, at most %d wanted:\n%s", len(rendered), row.renders, renderedList(rendered))
			check := func(t *testing.T) {
				logDeliveries(t, room, from)
				room.stream.checkDeliveries(t, room.record)
				if len(rendered) > row.renders {
					t.Errorf("the write and the four resident reads rendered %d times, want at most %d", len(rendered), row.renders)
				}
				reads.check(t, room)
				if row.check != nil {
					row.check(t, room, from)
				}
			}
			if row.headOnly {
				t.Run("head only", check)
			} else {
				t.Run("both trees", check)
			}
			t.Run("noteReused, head only", func(t *testing.T) {
				if !hasReused {
					t.Fatal("missing NoteReusedForTest counter on *Service")
				}
				if got := reusedAfter - reusedBefore; got != row.reused {
					t.Errorf("noteReused rose by %d across the write, want %d: one for each publish that takes its rendering", got, row.reused)
				}
			})
		})
	}
}
