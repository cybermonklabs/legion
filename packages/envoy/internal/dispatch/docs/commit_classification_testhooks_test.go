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

// TestATreeReadLeavesTheSettlementOfACommitPastItsPoint holds that a settlement's tree read
// (readSettlementTree, treePoint) leaves a commit its tree does not hold the settlement that
// commit's own observer would have armed. With every update observer held at beforeObserveUpdate,
// commit A lands, and the tree read reads the room at A; inside the head's beforeReadPointDrain
// hook, after the read and before its drain, a browser's commit B lands, its observer held too.
// The read point's drain then delivers A and B, as the replay classifies them; the tree holds A
// and not B; and a settlement is armed for B (scheduleSettle, as B's own observer would have armed
// it), the settle delay ahead on the service's clock, so B is settled once the test releases its
// observer and moves the clock past that delay. The tree read arms none for A, whose change its
// tree holds (followUp false, as a settlement's first read passes). Head only: at the base it fails
// naming OnReadPointDrainForTest.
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
	// A settlement armed from here on is due apart from one the room's load may have armed.
	fake.Advance(time.Minute)
	held.hold()
	commits := map[string]<-chan error{
		"A": commitHeld(t, room, held, replaceRun("Alpha paragraph holds words.", "Alpha paragraph holds the words of A."), from+1),
	}
	_, updateB := peerEdit(t, live, replaceRun("Bravo paragraph holds words.", "Bravo paragraph holds the words of B."))
	var landErr error
	// Run by the hook on this goroutine, after the read and before its drain.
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

// TestAWarmWritesPublishTakesItsRenderingOnlyOnItsForksState holds that a warm write's publish
// takes the write's own rendering exactly where the room's state is the fork's, so the version a
// warm agent edit makes renders once where its splice declines, and renders from the room's state
// everywhere else. Each row counts the renders (countRenders) across the write and four resident
// reads after it (Blocks, TextWithBlocks, TextWithTokenAndBlocks, BlockPath), as
// TestAResidentRoomRendersOncePerVersion does, holds the two reads that answer markdown as the
// replay's, and compares each delivered class with the replay at its position (checkDeliveries).
// The room's appends land before the count starts and again between the write and the reads
// (classifiedRoom.landAppends), so the shadow's measure of a foreign commit falls inside the count
// and no read meets an append's cursor window: without that wait the keystroke row rendered 3, 5
// or 6 times in CI, as the keystroke's append landed after the reads (it read its batch before
// the publish queued its suppression slot, and lingered), before them, or with a read inside its
// cursor window.
// The rows where the publish takes its rendering make at most one render for each operation of the
// write: an agent edit of a one-paragraph document; one of the 100 KiB prose fixture's footnote
// definition, which a splice guard declines; a write of two operations; and an agent edit in a room
// that guarded a peer's update and landed it before the write's fork read, and in one that holds
// a peer's struct guarded on another client's clock, which the publish leaves guarded, so the two
// state vectors are equal. A margin write takes no rendering, and the note renders nothing for its
// publish, so it and the reads render at most once. The rows where the publish does not take its
// rendering make the note's whole render on top of the write's, and the two renders of the write's
// shadow that measures the foreign commit (warmWriteRow.renders): a browser keystroke between the
// write's fork read and its publish, and a write of two operations whose first publish is followed
// by ygo's format cleanup commit. These pass in both trees. Three rows are head only: a publish that
// releases a struct an apply the page update check does not judge parked on the write's own item,
// so the room's state vector is ahead of the fork's, and a room that holds a parked deletion of the
// write's own items at the fork read (noPendingDeletes), where the base takes the write's rendering;
// and a publish in a room that guarded a browser's struct on the write's own item, which leaves the
// room's state the fork's and so takes the write's rendering, after which ygo lands the struct in a
// commit the note renders (installPageUpdateCheck). Each row's noteReused (NoteReusedForTest)
// rises by one for each publish that takes a rendering and by none for any other: head only.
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
			// The version before the write, read as the resident render test reads it first.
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
