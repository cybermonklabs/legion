//go:build testhooks

package docs

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"bytes"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
func TestAWarmWritesPublishTakesItsRenderingOnlyOnItsForksState(t *testing.T) {
	// Not parallel: countRenders records every document render the process makes, in the package variable documentRenders.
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

// add replays logged, the stream's next entry.
func (s *commitStream) add(t testing.TB, logged crdt.LoggedUpdate) {
	t.Helper()
	number := len(s.entries) + 1
	empty := bytes.Equal(logged.Update, emptyUpdateV1)
	var before []byte
	var pending crdt.PendingStats
	if empty {
		before, pending = crdt.EncodeStateAsUpdateV1(s.replay, nil), s.replay.PendingStats()
	}
	if err := crdt.ApplyUpdateV1(s.replay, logged.Update, nil); err != nil {
		t.Errorf("apply stream entry %d's update to the replay: %v", number, err)
	}
	if len(logged.Parked) > 0 {
		if err := crdt.ApplyUpdateV1(s.replay, logged.Parked, nil); err != nil {
			t.Errorf("apply stream entry %d's parked bytes to the replay: %v", number, err)
		}
	}
	entry := streamEntry{logged: logged}
	entry.replay = empty && len(logged.Guarded) == 0 && bytes.Equal(before, crdt.EncodeStateAsUpdateV1(s.replay, nil)) && samePending(pending, s.replay.PendingStats())
	if !entry.replay || replayTakesAPosition {
		s.position++
		entry.seq = s.position
	}
	rendered := renderReplay(s.replay)
	entry.changed = rendered.markdown == nil || s.current.markdown == nil || *rendered.markdown != *s.current.markdown
	entry.rendering, s.current = rendered, rendered
	s.entries = append(s.entries, entry)
}

// checkDeliveries holds the room instance's deliveries against its stream and the replay, by
// position and never by update bytes (a browser deletion can carry a repair's bytes): each entry
// has exactly one delivery, of that entry's commit, at its position by this tree's rule, and no
// delivery has no entry; and each delivery of a commit that takes a position has the replay's
// contentChanged, verdict and ask ids at that position, for a commit that changed the markdown and
// for one that did not. The k-th delivery is the k-th entry's: one drainer at a time takes the
// room's log, and it delivers what it took in log order.
func (s *commitStream) checkDeliveries(t *testing.T, record *deliveryRecord) {
	t.Helper()
	delivered := s.delivered(t, record)
	for index, entry := range s.entries {
		got := delivered[index]
		if !bytes.Equal(got.logged.Update, entry.logged.Update) || !bytes.Equal(got.logged.Parked, entry.logged.Parked) || !bytes.Equal(got.logged.Guarded, entry.logged.Guarded) || !sameOrigin(got.logged.Origin, entry.logged.Origin) {
			t.Errorf("delivery %d is of another commit than its stream entry: %s, want %s", index+1, describeDelivery(got), describeEntry(index, entry))
			continue
		}
		if got.seq != entry.seq {
			t.Errorf("%s was delivered at position %d, want %d", describeEntry(index, entry), got.seq, entry.seq)
		}
		if entry.replay && !replayTakesAPosition {
			continue
		}
		if got.contentChanged != entry.changed {
			t.Errorf("%s: its delivery says the markdown changed %t, the replay %t", describeEntry(index, entry), got.contentChanged, entry.changed)
		}
		if got.verdict != entry.rendering.verdict {
			t.Errorf("%s: its delivery's verdict is %s, the replay's %s", describeEntry(index, entry), got.verdict, entry.rendering.verdict)
		}
		if !slices.Equal(got.asks, entry.rendering.asks) {
			t.Errorf("%s: its delivery's ask ids are %q, the replay's %q", describeEntry(index, entry), got.asks, entry.rendering.asks)
		}
	}
	for index := len(s.entries); index < len(delivered); index++ {
		t.Errorf("%s has no stream entry", describeDelivery(delivered[index]))
	}
}

// newClassifiedRoomOn is newClassifiedRoom on service, which no room of artifactID has loaded.
func newClassifiedRoomOn(t *testing.T, service *Service, database *store.Store, artifactID string, fixture *pmdoc.Node) *classifiedRoom {
	t.Helper()
	service.settle = time.Hour
	holdRoomsResident(t, service)
	storeFixture(t, database, artifactID, fixture)
	return &classifiedRoom{
		service: service, database: database, artifactID: artifactID,
		record: recordDeliveries(t, service, artifactID),
		notes:  installNoteHook(t, service, artifactID),
	}
}

// liveCommitRows are the rows of TestEveryCommitIntoALiveRoomIsClassifiedOnce: one for each path
// into a live room with its real trigger and origin, the room's bootstrap, the negative rows, and
// the rows that hold the classification at one position each.
func liveCommitRows() []liveCommitRow {
	return []liveCommitRow{
		{name: "a browser update", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			peer := room.connect(t, "alice")
			from, touchesFrom := room.marks(t)
			typeAsPeer(t, peer, typeInto("Typed ", ids[2]))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[2]}}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "changed"}}},
				both:    func(t *testing.T) { room.stream.requireOrigins(t, from, originPeer) }}
		}},
		{name: "a browser edit followed by a decision id change with a nested reading", run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, classifiedProse+"\n"+classifiedAsk+"\n"+
				"::::decision{#d1}\nWe chose Friday.\n\n:::reading{#r1}\nThe agent reads it as Friday.\n:::\n::::\n")
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			peer := room.connect(t, "alice")
			from, touchesFrom := room.marks(t)
			typeAsPeer(t, peer, typeInto("Typed ", ids[2]))
			room.stream.awaitEntries(t, from+1)
			// Rereading the renamed decision must replace its cached id and keep its nested reading.
			typeAsPeer(t, peer, renameBlock("d1", "d2"))
			room.stream.awaitEntries(t, from+2)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[2]}}, {blocks: []string{"d2"}}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "changed"}}, {{ID: "d2", Kind: "changed"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originPeer, originPeer)
					for index, want := range [][]string{{"d1", "r1", "scope"}, {"d2", "r1", "scope"}} {
						entry := room.stream.entries[from+index]
						if !slices.Equal(entry.rendering.asks, want) || entry.rendering.verdict != "inside" {
							t.Errorf("%s, want the credited ids %q inside the schema", describeEntry(from+index, entry), want)
						}
					}
				}}
		}},
		{name: "the apply of a published agent edit", exercises: publishedWriteRows, run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			if _, err := joinedApplyOps(room.service, room.artifactID, []model.EditOp{{Op: "replace", Find: "Bravo paragraph holds", With: "Bravo paragraph now holds"}}, classifiedAgent, nil); err != nil {
				t.Fatalf("the agent's edit: %v", err)
			}
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[2]}}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "changed"}}},
				both:    func(t *testing.T) { room.stream.requireOrigins(t, from, originLiveWrite) }}
		}},
		{name: "the apply of a published margin write", exercises: publishedWriteRows, run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			if err := joinedWrite(room.service, func(ctx context.Context) error {
				_, err := room.service.MarkQuote(ctx, room.artifactID, MarkSpec{Kind: MarkComment, ID: "c-margin", By: classifiedAlice}, "Charlie paragraph", nil)
				return err
			}); err != nil {
				t.Fatalf("anchor the comment: %v", err)
			}
			if err := joinedWrite(room.service, func(ctx context.Context) error {
				return room.service.ProjectMark(ctx, room.artifactID, "c-margin", MarkRecord{
					Kind: "comment", By: "user:alice", CreatedAt: "2026-12-02T00:00:00Z", Text: "note",
				}, classifiedAlice)
			}); err != nil {
				t.Fatalf("write the comment's margin record: %v", err)
			}
			room.stream.awaitEntries(t, from+2)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[3]}}},
				// MarkQuote's commit changes the Charlie paragraph's text; ProjectMark's writes the
				// margin record, outside the document's fragment, and touches no block.
				touched: [][]touchedJSON{{{ID: ids[3], Kind: "changed"}}, {}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originLiveWrite, originLiveWrite)
					if margin := room.stream.entries[from+1]; margin.changed {
						t.Errorf("the margin write's %s changed the markdown, want it unchanged: the row writes no text", describeEntry(from+1, margin))
					}
				}}
		}},
		{name: "an anchored comment that leaves the markdown as it was in a room that holds an ask block", exercises: publishedWriteRows, run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, classifiedProse+"\n"+classifiedAsk)
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, touchesFrom := room.marks(t)
			if err := joinedWrite(room.service, func(ctx context.Context) error {
				if _, err := room.service.MarkQuote(ctx, room.artifactID, MarkSpec{Kind: MarkComment, ID: "c-anchored", By: classifiedAlice}, "Charlie paragraph", nil); err != nil {
					return err
				}
				return room.service.ProjectMark(ctx, room.artifactID, "c-anchored", MarkRecord{
					Kind: "comment", By: "user:alice", CreatedAt: "2026-12-02T00:00:00Z", Text: "note",
				}, classifiedAlice)
			}); err != nil {
				t.Fatalf("write the anchored comment: %v", err)
			}
			room.stream.awaitEntries(t, from+2)
			// MarkQuote's commit changes the Charlie paragraph's text; ProjectMark's writes the
			// margin record, outside the document's fragment, and touches no block.
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom, touches: []touchExpect{{blocks: []string{ids[3]}}}, touched: [][]touchedJSON{{{ID: ids[3], Kind: "changed"}}, {}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originLiveWrite, originLiveWrite)
				for index, entry := range room.stream.entries[from:] {
					if entry.changed || !slices.Equal(entry.rendering.asks, []string{"scope"}) {
						t.Errorf("%s, want the markdown unchanged with the ask block scope held", describeEntry(from+index, entry))
					}
				}
			}}
		}},
		{name: "the drain of parked structs", run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			waits, predecessor := parkedParagraph(t, room.live(t), "blk-parked", "A paragraph that waited.")
			for sent, update := range [][]byte{waits, predecessor} {
				if err := crdt.ApplyUpdateV1(room.live(t), update, directPeerOrigin); err != nil {
					t.Fatalf("apply update %d to the room: %v", sent+1, err)
				}
				room.stream.awaitEntries(t, from+sent+1)
			}
			pending := room.live(t).PendingStats()
			// An apply the page update check does not judge parks in ygo's ordinary queue, and the
			// commit that brings what it waited for drains it: the first commit only parks the
			// text, which changes no type; the second integrates the paragraph the text waited for,
			// which it inserts.
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{}, {{ID: "blk-parked", Kind: "inserted"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originDirectPeer, originDirectPeer)
					parked, drained := room.stream.entries[from], room.stream.entries[from+1]
					if !bytes.Equal(parked.logged.Update, emptyUpdateV1) || len(parked.logged.Parked) == 0 || len(parked.logged.Guarded) != 0 {
						t.Errorf("%s, want a commit that only parks, in the ordinary queue", describeEntry(from, parked))
					}
					if drained.rendering.markdown == nil || !strings.Contains(*drained.rendering.markdown, "A paragraph that waited.") || pending.Items != 0 {
						t.Errorf("%s, with %+v left parked in the room: want the one commit to integrate both updates", describeEntry(from+1, drained), pending)
					}
				}}
		}},
		{name: "the landing of a browser's guarded structs", run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			peer := room.connect(t, "alice")
			waits, predecessor := parkedParagraph(t, room.live(t), "blk-parked", "A paragraph that waited.")
			from, touchesFrom := room.marks(t)
			sendRaw(t, peer, waits)
			room.stream.awaitEntries(t, from+1)
			sendRaw(t, peer, predecessor)
			room.stream.awaitEntries(t, from+3)
			pending := room.live(t).PendingStats()
			// The page update check guards what a browser's update parks (installPageUpdateCheck),
			// so the first commit guards the text and changes no type; the second integrates the
			// paragraph the text waited for, which it inserts, and leaves the text guarded; ygo's
			// landing of the guarded text, judged, is the third commit, and changes the paragraph.
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}, {blocks: []string{"blk-parked"}}},
				touched: [][]touchedJSON{{}, {{ID: "blk-parked", Kind: "inserted"}}, {{ID: "blk-parked", Kind: "changed"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originPeer, originPeer, originLanding)
					guarded, predecessor, landed := room.stream.entries[from], room.stream.entries[from+1], room.stream.entries[from+2]
					if !bytes.Equal(guarded.logged.Update, emptyUpdateV1) || len(guarded.logged.Parked) != 0 || len(guarded.logged.Guarded) == 0 {
						t.Errorf("%s, want a commit that only guards the browser's text", describeEntry(from, guarded))
					}
					if predecessor.rendering.markdown == nil || strings.Contains(*predecessor.rendering.markdown, "A paragraph that waited.") {
						t.Errorf("%s, want the paragraph integrated without the guarded text", describeEntry(from+1, predecessor))
					}
					if landed.rendering.markdown == nil || !strings.Contains(*landed.rendering.markdown, "A paragraph that waited.") || pending.Items != 0 || pending.Guarded != 0 {
						t.Errorf("%s, with %+v left parked in the room: want the landing to integrate the guarded text", describeEntry(from+2, landed), pending)
					}
				}}
		}},
		{name: "the catch-up", exercises: []string{"Service.catchUpRoom", "Service.applyRemoteBatch"}, run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "# First")
			other := newTestServiceOn(t, storetest.SecondProcess(t, database))
			other.settle = time.Hour
			room := newClassifiedRoomOn(t, newTestServiceOn(t, database), database, artifactID, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			if _, err := joinedApplyOps(other, artifactID, []model.EditOp{{Op: "replace", Find: "Bravo paragraph holds", With: "Bravo paragraph now holds"}}, classifiedAgent, nil); err != nil {
				t.Fatalf("the other process's edit: %v", err)
			}
			waitForLandedAppends(t, other, artifactID)
			outcome, err := room.service.catchUpRoom(context.Background(), database.Pool, artifactID, room.live(t))
			if err != nil || outcome != catchUpApplied {
				t.Fatalf("catch the room up = %v, %v, want catchUpApplied", outcome, err)
			}
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[2]}}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "changed"}}},
				both:    func(t *testing.T) { room.stream.requireOrigins(t, from, originRemote) }}
		}},
		{name: "the marks sweep", exercises: []string{"Service.unmarkExpired"}, run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, classifiedProse)
			ids := topBlockIDs(fixture)
			fixture.Children[4].Children[0].Marks = []pmdoc.Mark{{Type: string(MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some("c-stray"), By: pmdoc.Some("user:ghost")}}}}
			room := newClassifiedRoom(t, fixture)
			// Every unrecorded mark has aged past the TTL at its first sighting.
			room.service.unrecordedMarkTTL = 0
			room.load(t)
			from, touchesFrom := room.marks(t)
			tree, err := room.liveTree(t)
			if err != nil {
				t.Fatalf("read the room: %v", err)
			}
			room.service.sweepUnrecordedMarks(room.artifactID, tree)
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[4]}}},
				touched: [][]touchedJSON{{{ID: ids[4], Kind: "changed"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originApply)
					swept, err := room.liveTree(t)
					if err != nil {
						t.Fatalf("read the swept room: %v", err)
					}
					if _, _, found := pmdoc.FindMark(swept, string(MarkComment), "c-stray"); found {
						t.Error("the sweep left the unrecorded comment mark in the room")
					}
				}}
		}},
		{name: "settlement's id stamping", exercises: append([]string{"settlement.applyStamp", "stampBlockIDs"}, repairRows...), run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, classifiedProse+"\n"+
				":::ask{#dup urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n\n"+
				":::ask{#twin urgency=\"med\" multiple=\"false\"}\nWhich zone?\n:::\n")
			ids := topBlockIDs(fixture)
			// The second ask repeats the first's id, which settlement's stamp renames.
			fixture.Children[len(fixture.Children)-1].Attrs.BlockID = pmdoc.Some("dup")
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, _ := room.marks(t)
			room.edit(t, typeInto("Edited ", ids[1]))
			settleCurrentGeneration(t, room.service, room.artifactID)
			waitForLandedAppends(t, room.service, room.artifactID)
			room.stream.take(t)
			stored := len(room.stream.entries)
			settled, err := room.liveTree(t)
			if err != nil {
				t.Fatalf("read the stamped room: %v", err)
			}
			settledIDs := topBlockIDs(settled)
			if len(settledIDs) != len(ids) {
				t.Fatalf("the stamped room holds the top-level blocks %q, want %d", settledIDs, len(ids))
			}
			return classifiedRow{room: room, from: from,
				// The room's edit changes the Alpha paragraph. Settlement's stamp renames the
				// repeated id of the second ask block, the last one: the note names that block by
				// the id it holds after the stamp, read from the room by its position.
				touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}, {{ID: settledIDs[len(ids)-1], Kind: "changed"}}},
				both: func(t *testing.T) {
					repairs := room.stream.entriesFrom(from, originRepair)
					if len(repairs) != 1 {
						t.Errorf("the settlement made %d identity repairs, want one: its stamp", len(repairs))
					}
					waitForLandedAppends(t, room.service, room.artifactID)
					room.stream.take(t)
					if len(room.stream.entries) != stored {
						t.Errorf("the room logged %d more commits once storeRepair had stored the stamp, want none", len(room.stream.entries)-stored)
					}
					stamped, err := room.liveTree(t)
					if err != nil {
						t.Fatalf("read the stamped room: %v", err)
					}
					if asks := askBlockIDs(stamped); len(asks) != 2 {
						t.Errorf("the stamped room holds the ask ids %q, want two: the stamp renames the repeat", sortedIDs(asks))
					}
				},
				head: func(t *testing.T) {
					t.Run("a note taken before the stamp keeps its ask ids", func(t *testing.T) {
						listed, err := commitNotesFor(room.service, room.artifactID)
						if err != nil {
							t.Error(err)
							return
						}
						edit := room.stream.entries[from]
						for _, note := range listed {
							if note.Seq == edit.seq && !slices.Equal(note.Asks, []string{"dup"}) {
								t.Errorf("the note of the edit before the stamp lists the ask ids %q once the stamp and recordStampedAskBlocks have run, want those it was made with, [dup]", note.Asks)
							}
						}
					})
				}}
		}},
		{name: "settlement's typed-block repair", exercises: append([]string{"settlement.commitRepairs", "settlementReconciliation.writeLive", "rewriteLive"}, repairRows...), run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, ":::ask{#ttl urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n")
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, _ := room.marks(t)
			// A browser leaves the first option without a label: settlement repairs the block.
			editLiveTree(t, room.service, room.artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children[0].Children[1].Children[0].Children[0].Children = []*pmdoc.Node{{Type: "text", Text: ": 60 seconds"}}
				return tree
			})
			settleCurrentGeneration(t, room.service, room.artifactID)
			waitForLandedAppends(t, room.service, room.artifactID)
			room.stream.take(t)
			stored := len(room.stream.entries)
			// The browser's edit rewrites the ask block's first option and settlement's repair the
			// ask block, each in place (pmdoc.Update keeps an element of the same type): each
			// changes that block.
			return classifiedRow{room: room, from: from, touched: [][]touchedJSON{{{ID: ids[0], Kind: "changed"}}, {{ID: ids[0], Kind: "changed"}}}, both: func(t *testing.T) {
				if repairs := room.stream.entriesFrom(from, originRepair); len(repairs) != 1 {
					t.Errorf("the settlement made %d identity repairs, want one: its typed-block repair", len(repairs))
				}
				waitForLandedAppends(t, room.service, room.artifactID)
				room.stream.take(t)
				if len(room.stream.entries) != stored {
					t.Errorf("the room logged %d more commits once storeRepair had stored the repair, want none", len(room.stream.entries)-stored)
				}
			}}
		}},
		{name: "the id backfill", exercises: append([]string{"Service.backfillBlockIDs", "stampBlockIDs"}, repairRows...), run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, classifiedProse)
			// The one block of the row's fixture with no id: the backfill stamps it.
			fixture.Children[2].Attrs.BlockID = pmdoc.Attr[string]{}
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, _ := room.marks(t)
			if report := room.service.backfillBlockIDs(context.Background(), room.artifactID); report.Err != nil || report.Stamped == 0 {
				t.Fatalf("backfill = %+v, want the block with no id stamped", report)
			}
			waitForLandedAppends(t, room.service, room.artifactID)
			room.stream.awaitEntries(t, from+1)
			stored := len(room.stream.entries)
			backfilled, err := room.liveTree(t)
			if err != nil {
				t.Fatalf("read the backfilled room: %v", err)
			}
			backfilledIDs := topBlockIDs(backfilled)
			if len(backfilledIDs) != len(fixture.Children) {
				t.Fatalf("the backfilled room holds the top-level blocks %q, want %d", backfilledIDs, len(fixture.Children))
			}
			// The backfill's stamp sets the third block's id: the note names that block by the id
			// it holds after the stamp, read from the room by its position.
			return classifiedRow{room: room, from: from, touched: [][]touchedJSON{{{ID: backfilledIDs[2], Kind: "changed"}}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originRepair)
				waitForLandedAppends(t, room.service, room.artifactID)
				room.stream.take(t)
				if len(room.stream.entries) != stored {
					t.Errorf("the room logged %d more commits once storeRepair had stored the backfill, want none", len(room.stream.entries)-stored)
				}
			}}
		}},
		{name: "ygo's format cleanup commit", run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, "# Format\n\nFormat me now.\n")
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			peer := room.connect(t, "alice")
			// The browser deletes the paragraph's text on a copy that has not seen the room's
			// format, so its update reaches formatted text the room holds: ygo cleans the room's
			// markers up in a commit of its own, after the browser's (TestUnit_UpdateLog_FormatCleanupIsLogged).
			offline := crdt.New()
			if err := crdt.ApplyUpdateV1(offline, crdt.EncodeStateAsUpdateV1(room.live(t), nil), nil); err != nil {
				t.Fatalf("copy the room: %v", err)
			}
			from, touchesFrom := room.marks(t)
			room.edit(t, formatText(ids[1], 7, 2, crdt.Attributes{"emphasis": crdt.Attributes{"marker": "*"}}))
			offlineFragment := offline.GetXmlFragment(fragmentName)
			var deleteErr error
			deletion := docspeer.Transact(offline, func(txn *crdt.Transaction) {
				run, err := textOfBlock(offlineFragment, ids[1])
				if err != nil {
					deleteErr = err
					return
				}
				run.Delete(txn, 0, len("Format me now."))
			})
			if deleteErr != nil {
				t.Fatalf("delete the browser's text: %v", deleteErr)
			}
			sendRaw(t, peer, deletion)
			// A keystroke after it, on the same connection, which the room applies after the
			// deletion and its cleanup.
			typeAsPeer(t, peer, typeInto("Now ", ids[0]))
			testwait.Until(t, "the room to log the browser's keystroke after its deletion", func() (int, bool) {
				room.stream.take(t)
				browser := len(room.stream.entriesFrom(from, originPeer))
				return browser, browser >= 2
			})
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				// The room's format, the browser's deletion and ygo's cleanup each change the
				// paragraph's text, and the keystroke the heading's.
				touches: []touchExpect{{blocks: []string{ids[1]}}, {blocks: []string{ids[1]}}, {blocks: []string{ids[1]}}, {blocks: []string{ids[0]}}},
				touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}, {{ID: ids[1], Kind: "changed"}}, {{ID: ids[1], Kind: "changed"}}, {{ID: ids[0], Kind: "changed"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originApply, originPeer, "<nil>", originPeer)
				}}
		}},
		{name: "a commit that only guards a browser's update", run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			peer := room.connect(t, "alice")
			waits, predecessor := parkedParagraph(t, room.live(t), "blk-parked", "A paragraph that waited.")
			stored := storedUpdateCount(t, room.database, room.artifactID)
			from, touchesFrom := room.marks(t)
			sendRaw(t, peer, waits)
			room.stream.awaitEntries(t, from+1)
			testwait.Until(t, "storeParked to store the guarded bytes", func() (int, bool) {
				count := storedUpdateCount(t, room.database, room.artifactID)
				return count, count >= stored+1
			})
			guarded := room.stream.entries[from]
			queued := queuedClassAt(room.service, room.artifactID, room.stream.load.instance, guarded.seq)
			// A reload as a room loads (loadRoomHistory): the stored history, which holds none of
			// the guarded bytes, since no ordinary apply may take them, and its guarded part, which
			// the reload guards again (onRoomReady) and holds while the paragraph is missing.
			loaded, err := loadRoomHistory(context.Background(), room.service.persistence, room.artifactID)
			if err != nil {
				t.Fatalf("load the stored history: %v", err)
			}
			reloaded := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(reloaded, loaded.Update, nil); err != nil {
				t.Fatalf("decode the stored history: %v", err)
			}
			history := reloaded.PendingStats()
			if err := reloaded.ApplyGuardedUpdateV1(loaded.guarded); err != nil {
				t.Fatalf("guard the stored history's guarded part: %v", err)
			}
			held := reloaded.PendingStats()
			// The update the guarded commit waited for: the commit that integrates it, and the
			// landing of the guarded text after it, are classified as the replay says, as every
			// other.
			sendRaw(t, peer, predecessor)
			room.stream.awaitEntries(t, from+3)
			// The commit that only guards changes no type: only the two after it are recorded.
			// The first note touches no block; the second names the paragraph its commit inserts,
			// and the landing's the paragraph its text changes.
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}, {blocks: []string{"blk-parked"}}},
				touched: [][]touchedJSON{{}, {{ID: "blk-parked", Kind: "inserted"}}, {{ID: "blk-parked", Kind: "changed"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originPeer, originPeer, originLanding)
					if !bytes.Equal(guarded.logged.Update, emptyUpdateV1) || len(guarded.logged.Parked) != 0 || len(guarded.logged.Guarded) == 0 {
						t.Errorf("%s, want a commit that only guards the browser's text", describeEntry(from, guarded))
					}
					if queued {
						t.Errorf("the room queued a class at the guarded commit's position %d, want none", guarded.seq)
					}
					if count := storedUpdateCount(t, room.database, room.artifactID); count < stored+1 {
						t.Errorf("the store holds %d updates, want the guarded bytes among them", count)
					}
					if history.Items != 0 || history.Guarded != 0 {
						t.Errorf("the stored history without its guarded part parks %+v, want nothing: no ordinary apply takes guarded bytes", history)
					}
					if held.Guarded == 0 {
						t.Errorf("a reload of the stored history with its guarded part parks %+v, want the text guarded", held)
					}
				}}
		}},
		{name: "the restore of a stored guarded part at the room's load", exercises: []string{"Service.onRoomReady"}, run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			ctx := context.Background()
			fixture, err := room.service.persistence.Load(ctx, room.artifactID)
			if err != nil {
				t.Fatalf("load the stored fixture: %v", err)
			}
			stored := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(stored, fixture.Update, nil); err != nil {
				t.Fatalf("decode the stored fixture: %v", err)
			}
			waits, predecessor := parkedParagraph(t, stored, "blk-restored", "A paragraph restored at load.")
			if _, err := NewPgVersioned(room.database).AppendGuardedUpdate(ctx, room.artifactID, waits); err != nil {
				t.Fatalf("store the paragraph's text guarded: %v", err)
			}
			room.load(t)
			guarded := room.live(t).PendingStats()
			from, touchesFrom := room.marks(t)
			peer := room.connect(t, "alice")
			sendRaw(t, peer, predecessor)
			room.stream.awaitEntries(t, from+2)
			testwait.Until(t, "the landing's store to move the text out of its guarded rows", func() (int, bool) {
				count := guardedMarkerCount(t, room.database, room.artifactID)
				return count, count == 0
			})
			pending := room.live(t).PendingStats()
			// The load decodes the stored history and cuts the guarded text out (loadRoomHistory);
			// the room's readiness guards it again (onRoomReady), which commits nothing while the
			// paragraph it waits on is missing. The browser's paragraph is the first commit, which
			// inserts it, and ygo's landing of the restored text, judged, the second, which changes
			// it.
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}, {blocks: []string{"blk-restored"}}},
				touched: [][]touchedJSON{{{ID: "blk-restored", Kind: "inserted"}}, {{ID: "blk-restored", Kind: "changed"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originPeer, originLanding)
					if from != 0 || guarded.Guarded == 0 {
						t.Errorf("the load made %d commits and guards %+v, want none and the restored text guarded", from, guarded)
					}
					landed := room.stream.entries[from+1]
					if landed.rendering.markdown == nil || !strings.Contains(*landed.rendering.markdown, "A paragraph restored at load.") || pending.Items != 0 || pending.Guarded != 0 {
						t.Errorf("%s, with %+v left parked in the room: want the landing to integrate the restored text", describeEntry(from+1, landed), pending)
					}
				}}
		}},
		{name: "a replayed parked delete", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			peer := room.connect(t, "alice")
			deletion := unknownDeleteRanges(1)
			stored := storedUpdateCount(t, room.database, room.artifactID)
			from, touchesFrom := room.marks(t)
			for sent := 1; sent <= 2; sent++ {
				sendRaw(t, peer, deletion)
				room.stream.awaitEntries(t, from+sent)
				testwait.Until(t, fmt.Sprintf("storeParked to store the parked bytes of send %d", sent), func() (int, bool) {
					count := storedUpdateCount(t, room.database, room.artifactID)
					return count, count >= stored+sent
				})
			}
			queuedAt := func(entry streamEntry) bool {
				return entry.seq != 0 && queuedClassAt(room.service, room.artifactID, room.stream.load.instance, entry.seq)
			}
			parked, replayed := room.stream.entries[from], room.stream.entries[from+1]
			queued := queuedAt(parked) || queuedAt(replayed)
			typeAsPeer(t, peer, typeInto("Typed ", ids[1]))
			room.stream.awaitEntries(t, from+3)
			// The parked delete and its replay change no type: only the keystroke is recorded. The
			// parked delete's note touches no block, and the replay takes no note.
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom, touches: []touchExpect{{blocks: []string{ids[1]}}}, touched: [][]touchedJSON{{}, {{ID: ids[1], Kind: "changed"}}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originPeer, originPeer, originPeer)
				if parked.replay || !bytes.Equal(parked.logged.Update, emptyUpdateV1) || len(parked.logged.Parked) == 0 {
					t.Errorf("%s, want a commit that only parks the delete", describeEntry(from, parked))
				}
				if !replayed.replay {
					t.Errorf("%s, want a replay", describeEntry(from+1, replayed))
				}
				if queued {
					t.Error("the room queued a class for the parked delete or its replay, want none")
				}
				keystroke := room.stream.entries[from+2]
				want := uint64(from + 2)
				if replayTakesAPosition {
					want = uint64(from + 3)
				}
				if keystroke.seq != want || !keystroke.changed {
					t.Errorf("%s, want a content change at position %d", describeEntry(from+2, keystroke), want)
				}
			}}
		}},
		{name: "InjectSchemaInvalidForTest", exercises: []string{"Service.InjectSchemaInvalidForTest"}, run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			if err := room.service.InjectSchemaInvalidForTest(context.Background(), room.artifactID); err != nil {
				t.Fatalf("inject the element outside the schema: %v", err)
			}
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				// The element the hook inserts carries no block id.
				touched: [][]touchedJSON{{{ID: "", Kind: "inserted"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originApply)
					if entry := room.stream.entries[from]; entry.rendering.verdict != "outside" {
						t.Errorf("%s, want a commit outside the schema", describeEntry(from, entry))
					}
				}}
		}},
		{name: "InjectUnknownElementForTest", exercises: []string{"Service.InjectUnknownElementForTest"}, run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			if err := room.service.InjectUnknownElementForTest(context.Background(), room.artifactID); err != nil {
				t.Fatalf("inject the element this build cannot read: %v", err)
			}
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				// The element the hook appends carries no block id.
				touched: [][]touchedJSON{{{ID: "", Kind: "inserted"}}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originApply)
					if entry := room.stream.entries[from]; entry.rendering.verdict != "unknown" {
						t.Errorf("%s, want a commit whose verdict is unknown", describeEntry(from, entry))
					}
				}}
		}},
		{name: "InjectEmptiedTaskForTest", exercises: []string{"Service.InjectEmptiedTaskForTest"}, run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, _ := room.marks(t)
			if err := room.service.InjectEmptiedTaskForTest(context.Background(), room.artifactID); err != nil {
				t.Fatalf("inject the emptied task: %v", err)
			}
			room.stream.awaitEntries(t, from+1)
			// The hook appends one task list after the fixture's blocks, with a block id it mints:
			// read from the room's last top-level block.
			tree, err := room.liveTree(t)
			if err != nil {
				t.Fatalf("read the room after the hook appended its task list: %v", err)
			}
			ids := topBlockIDs(tree)
			appended := ids[len(ids)-1]
			if appended == "" {
				t.Fatal("the room's last top-level block carries no block id after the hook appended its task list")
			}
			return classifiedRow{room: room, from: from, touched: [][]touchedJSON{{{ID: appended, Kind: "inserted"}}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originApply)
				if entry := room.stream.entries[from]; !entry.changed || entry.rendering.verdict != "inside" {
					t.Errorf("%s, want a content change inside the schema", describeEntry(from, entry))
				}
			}}
		}},
		{name: "SeedStoredVersionForTest", exercises: []string{"Service.seedLiveTree"}, run: func(t *testing.T) classifiedRow {
			// The hook writes a tree only into a live tree that holds nothing: the room holds the one
			// empty paragraph a document with no content holds (pmdoc.EmptyDocument), with a block id
			// none of the seeded tree's blocks carries, so each id the note names is one block's.
			empty := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("blk-empty")}}}}
			room := newClassifiedRoom(t, empty)
			room.load(t)
			// The hook takes the tree as a document's whole state in one Yjs V1 update.
			seeded := identifiedFixture(t, classifiedProse)
			ids := topBlockIDs(seeded)
			update, err := encodeDocumentTree(seeded)
			if err != nil {
				t.Fatalf("encode the seeded tree: %v", err)
			}
			from, touchesFrom := room.marks(t)
			if _, err := room.service.SeedStoredVersionForTest(context.Background(), room.artifactID, classifiedProse, update, SeedCounted); err != nil {
				t.Fatalf("seed the version and its tree: %v", err)
			}
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				// pmdoc.Update keeps the empty paragraph for the seeded tree's last block, a paragraph
				// too (an element of the same type), and inserts the heading and the three paragraphs
				// before it: the note names the kept paragraph by the id it holds after the commit.
				touched: [][]touchedJSON{{
					{ID: ids[0], Kind: "inserted"}, {ID: ids[1], Kind: "inserted"}, {ID: ids[2], Kind: "inserted"}, {ID: ids[3], Kind: "inserted"},
					{ID: ids[4], Kind: "changed"},
				}},
				both: func(t *testing.T) {
					room.stream.requireOrigins(t, from, originApply)
					if entry := room.stream.entries[from]; !entry.changed || entry.rendering.verdict != "inside" {
						t.Errorf("%s, want a content change inside the schema", describeEntry(from, entry))
					}
				}}
		}},
		{name: "the bootstrap from the store", exercises: []string{"decodeStoredState", "Service.onLoadDocument"}, run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			return bootstrapRow(t, room, ids, nil)
		}},
		{name: "the bootstrap from a socket admission's preload", exercises: []string{"decodeStoredState", "Service.onLoadDocument"}, run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			var renders atomic.Int64
			room.service.admissionRendered = func(name string) {
				if name == room.artifactID {
					renders.Add(1)
				}
			}
			room.server = newTestServer(t, room.service)
			// The socket's admission reads and renders the cold room, and offers both to the
			// room's load, which takes them (takePreload) and renders nothing itself.
			connectPeer(t, room.server.URL, room.artifactID, "alice")
			room.attach(t)
			return bootstrapRow(t, room, ids, func(t *testing.T) {
				if got := renders.Load(); got != 1 {
					t.Errorf("the socket's open rendered the document %d times, want once: the load took the admission's preload", got)
				}
			})
		}},
		{name: "a refused apply", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			shrinkPendingItems(t, room.service, nil)
			room.load(t)
			peer := room.connect(t, "alice")
			from, _ := room.marks(t)
			// More delete ranges than the room's pending queue takes: refused, and rolled back, so
			// it logs no commit and only the keystroke takes a note.
			sendRaw(t, peer, unknownDeleteRanges(testPendingItems+1))
			typeAsPeer(t, peer, typeInto("After ", ids[1]))
			room.stream.awaitEntries(t, from+1)
			pending := room.live(t).PendingStats()
			return classifiedRow{room: room, from: from, touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originPeer)
				if entry := room.stream.entries[from]; bytes.Equal(entry.logged.Update, emptyUpdateV1) || !entry.changed {
					t.Errorf("%s, want only the keystroke after the refused update", describeEntry(from, entry))
				}
				if pending.DeleteRanges != 0 {
					t.Errorf("the room parks %+v after the refused update, want nothing", pending)
				}
			}}
		}},
		{name: "an update the room already holds", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			peer := room.connect(t, "alice")
			from, _ := room.marks(t)
			// The update the room holds already commits nothing: only the keystroke takes a note.
			sendRaw(t, peer, crdt.EncodeStateAsUpdateV1(room.live(t), nil))
			typeAsPeer(t, peer, typeInto("After ", ids[1]))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}}, both: func(t *testing.T) {
				room.stream.requireOrigins(t, from, originPeer)
				if entry := room.stream.entries[from]; bytes.Equal(entry.logged.Update, emptyUpdateV1) || !entry.changed {
					t.Errorf("%s, want only the keystroke after the update the room held", describeEntry(from, entry))
				}
			}}
		}},
		{name: "a write into a private fork", exercises: []string{"Service.writeDocumentAskStates", "rewriteLive", "rewriteLiveWith"}, run: func(t *testing.T) classifiedRow {
			fixture := identifiedFixture(t, "Context\n\n"+regionBlock)
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			serveTwoBuilds(t, room.database)
			room.load(t)
			settleCurrentGeneration(t, room.service, room.artifactID)
			waitForLandedAppends(t, room.service, room.artifactID)
			from, _ := room.marks(t)
			closer := model.Actor{Kind: "user", ID: "carol"}
			region := blockAskOn(t, room.service, room.artifactID, "region")
			writeIssueAskStates(t, room.service, []model.Ask{withdrawnAsk(region, closer)}, closer, false)
			room.stream.awaitEntries(t, from+1)
			// The write's publish brings the withdrawn state of the region ask block, the second
			// block, into the room: it changes that block.
			return classifiedRow{room: room, from: from, touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}}, both: func(t *testing.T) {
				// The rewrite commits into the write's fork, with no origin; the room takes only
				// the write's publish.
				for index, entry := range room.stream.entries[from:] {
					if _, published := entry.logged.Origin.(*liveWriteOrigin); !published {
						t.Errorf("%s, want only the write's publish in the room", describeEntry(from+index, entry))
					}
				}
			}}
		}},
		{name: "the deletion of a block the room loaded with, as its first commit", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, deleteBlock(ids[2]))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "deleted"}}},
				both: func(t *testing.T) {
					if entry := room.stream.entries[from]; from != 0 || entry.seq != 1 {
						t.Errorf("%s is entry %d, want the room's first commit at position 1", describeEntry(from, entry), from+1)
					}
				}}
		}},
		{name: "an unchanged commit in a room that holds an ask block", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse+"\n"+classifiedAsk))
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, markQuote("Bravo paragraph", pmdoc.Mark{Type: string(MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some("c-quiet"), By: pmdoc.Some("user:alice")}}}))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[2]}}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "changed"}}},
				both: func(t *testing.T) {
					if entry := room.stream.entries[from]; entry.changed || !slices.Equal(entry.rendering.asks, []string{"scope"}) {
						t.Errorf("%s, want the markdown unchanged with the ask block scope held", describeEntry(from, entry))
					}
				}}
		}},
		{name: "an ask block's id changing from U+FFFD to U+0000", run: func(t *testing.T) classifiedRow {
			const replacement, nul = "a\uFFFDb", "a\x00b"
			fixture := identifiedFixture(t, classifiedProse+"\n"+classifiedAsk)
			fixture.Children[len(fixture.Children)-1].Attrs.BlockID = pmdoc.Some(replacement)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, renameBlock(replacement, nul))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{nul}}},
				// The rename changes the ask block: the note names it by the id it holds after the
				// commit.
				touched: [][]touchedJSON{{{ID: nul, Kind: "changed"}}},
				both: func(t *testing.T) {
					seeded, entry := room.stream.seeded, room.stream.entries[from]
					if !slices.Equal(seeded.asks, []string{replacement}) || !slices.Equal(entry.rendering.asks, []string{nul}) || entry.changed || entry.rendering.verdict != "inside" {
						t.Errorf("the room loaded with the ask ids %q and then %s, want the id changed under markdown that did not", seeded.asks, describeEntry(from, entry))
					}
				}}
		}},
		{name: "a non-empty XML text inserted into the fragment", run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, insertStrayText(2))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				// A text carries no block id.
				touched: [][]touchedJSON{{{ID: "", Kind: "inserted"}}},
				both: func(t *testing.T) {
					if entry := room.stream.entries[from]; entry.rendering.verdict != "outside" {
						t.Errorf("%s, want a commit outside the schema", describeEntry(from, entry))
					}
				}}
		}},
		{name: "two commits of different verdicts, the first's observer held until the second committed", run: heldObserverRow},
		{name: "an edit of 70 blocks", run: func(t *testing.T) classifiedRow {
			var markdown strings.Builder
			markdown.WriteString("# Seventy\n\n")
			for paragraph := 1; paragraph <= 72; paragraph++ {
				fmt.Fprintf(&markdown, "Paragraph %d holds words.\n\n", paragraph)
			}
			fixture := identifiedFixture(t, markdown.String())
			edited := topBlockIDs(fixture)[1:71]
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, typeInto("Edited ", edited...))
			room.stream.awaitEntries(t, from+1)
			touched := make([]touchedJSON, len(edited))
			for index, id := range edited {
				touched[index] = touchedJSON{ID: id, Kind: "changed"}
			}
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{touched}}
		}},
		{name: "a moved block", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, moveParagraphToEnd(ids[2], classifiedBravo))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{{ID: ids[2], Kind: "deleted"}, {ID: ids[2], Kind: "inserted"}}}}
		}},
		{name: "an insertion", run: func(t *testing.T) classifiedRow {
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, insertParagraph(2, "blk-inserted", "An inserted paragraph."))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{whole: true}},
				touched: [][]touchedJSON{{{ID: "blk-inserted", Kind: "inserted"}}}}
		}},
		{name: "a deletion", run: func(t *testing.T) classifiedRow {
			ids := topBlockIDs(identifiedFixture(t, classifiedProse))
			room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, typeInto("Edited ", ids[1]))
			room.edit(t, deleteBlock(ids[3]))
			room.stream.awaitEntries(t, from+2)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[1]}}, {whole: true}},
				touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}, {{ID: ids[3], Kind: "deleted"}}}}
		}},
		{name: "an edit a guard declines to splice", run: func(t *testing.T) classifiedRow {
			// Splice declines a document of fewer than two blocks (pmdoc.Layout.Splice), so the
			// base renders this edit whole.
			fixture := identifiedFixture(t, "Only paragraph holds words.\n")
			ids := topBlockIDs(fixture)
			room := newClassifiedRoom(t, fixture)
			room.load(t)
			from, touchesFrom := room.marks(t)
			room.edit(t, typeInto("Edited ", ids[0]))
			room.stream.awaitEntries(t, from+1)
			return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
				touches: []touchExpect{{blocks: []string{ids[0]}}},
				touched: [][]touchedJSON{{{ID: ids[0], Kind: "changed"}}}}
		}},
	}
}

// heldObserverRow is two commits with different verdicts, A inside the schema and B outside it
// (InjectSchemaInvalidForTest), A's update observer held at beforeObserveUpdate until B has
// committed: B's drain classifies A against the state A left, not the state B left.
func heldObserverRow(t *testing.T) classifiedRow {
	ids := topBlockIDs(identifiedFixture(t, classifiedProse))
	room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
	var holding atomic.Bool
	held, proceed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	testcleanup.Add(t, release)
	room.service.beforeObserveUpdate = func(name string) {
		if name == room.artifactID && holding.CompareAndSwap(true, false) {
			close(held)
			<-proceed
		}
	}
	room.load(t)
	from, touchesFrom := room.marks(t)
	holding.Store(true)
	applied := make(chan error, 1)
	go func() { applied <- room.apply(typeInto("Inside ", ids[1])) }()
	testwait.Receive(t, "commit A's update observer to reach beforeObserveUpdate", held)
	room.stream.awaitEntries(t, from+1)
	position, positionErr := commitPositionFor(room.service, room.artifactID)
	if err := room.service.InjectSchemaInvalidForTest(context.Background(), room.artifactID); err != nil {
		t.Fatalf("commit B outside the schema: %v", err)
	}
	release()
	if err := testwait.Receive(t, "commit A's apply to return", applied); err != nil {
		t.Fatalf("commit A: %v", err)
	}
	room.stream.awaitEntries(t, from+2)
	return classifiedRow{room: room, from: from, touchesFrom: touchesFrom,
		touches: []touchExpect{{blocks: []string{ids[1]}}, {whole: true}},
		// A changes the Alpha paragraph; B inserts an element that carries no block id.
		touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}, {{ID: "", Kind: "inserted"}}},
		both: func(t *testing.T) {
			room.stream.requireOrigins(t, from, originApply, originApply)
			if a, b := room.stream.entries[from], room.stream.entries[from+1]; a.rendering.verdict != "inside" || b.rendering.verdict != "outside" {
				t.Errorf("A is %s and B %s, want A inside the schema and B outside it", describeEntry(from, a), describeEntry(from+1, b))
			}
		},
		head: func(t *testing.T) {
			t.Run("a read of the live document after A already sees its position", func(t *testing.T) {
				if positionErr != nil {
					t.Error(positionErr)
					return
				}
				if want := room.stream.entries[from].seq; position != want {
					t.Errorf("CommitPositionForTest read position %d with A's observer held, want A's, %d", position, want)
				}
			})
		}}
}

// checkStoredOnce holds the document's stored rows after version head (storedHead) as the room's
// commits from stream entry from on: each stored once, in commit order, as a content change.
func checkStoredOnce(t *testing.T, room *classifiedRoom, head int64, from int) []historyRow {
	t.Helper()
	var stored []historyRow
	for _, row := range storedHistory(t, room.database, room.artifactID) {
		if row.version > head {
			stored = append(stored, row)
		}
	}
	entries := room.stream.entries[from:]
	if len(stored) != len(entries) {
		t.Errorf("the store holds %d rows after version %d, want the room's %d commits from stream entry %d, each once", len(stored), head, len(entries), from+1)
	}
	for index, row := range stored {
		if index >= len(entries) {
			break
		}
		if !bytes.Equal(row.update, entries[index].logged.Update) {
			t.Errorf("stored row %d (version %d) holds %d bytes that are not the update of %s", index+1, row.version, len(row.update), describeEntry(from+index, entries[index]))
		}
		if !row.contentChanged {
			t.Errorf("stored row %d (version %d) is stored as no content change, want the content change of %s", index+1, row.version, describeEntry(from+index, entries[index]))
		}
	}
	return stored
}

// take drains the stream's log and moves the replay through what it handed over, in commit order.
func (s *commitStream) take(t testing.TB) {
	t.Helper()
	s.mu.Lock()
	base, updates := s.load.stream.Drain()
	s.taken += len(updates)
	s.mu.Unlock()
	if base != nil && s.replay == nil {
		s.base = bytes.Clone(base)
		s.replay = newDocumentCopy()
		if err := crdt.ApplyUpdateV1(s.replay, base, nil); err != nil {
			t.Fatalf("seed the replay with the stream's base: %v", err)
		}
		s.seeded = renderReplay(s.replay)
		s.current = s.seeded
	}
	for _, logged := range updates {
		if s.replay == nil {
			t.Fatal("the room logged a commit before its log recorded a base")
		}
		s.add(t, cloneLoggedUpdate(logged))
	}
}

// newClassifiedRoom is a room of fixture on a database and a service of its own. No room holds it
// yet.
func newClassifiedRoom(t *testing.T, fixture *pmdoc.Node) *classifiedRoom {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service := newTestServiceOn(t, database)
	return newClassifiedRoomOn(t, service, database, artifactID, fixture)
}

// checkBothTrees runs the row's assertions that hold in both trees.
func (row classifiedRow) checkBothTrees(t *testing.T) {
	t.Helper()
	room := row.room
	room.stream.checkDeliveries(t, room.record)
	for index, loaded := range room.record.loads() {
		if len(loaded.bootstrap) == 0 {
			t.Errorf("the bootstrap log of load %d holds no entry, want the load's decode of its stored state", index+1)
		}
		for entry, logged := range loaded.bootstrap {
			if logged.Note != nil {
				t.Errorf("bootstrap entry %d of load %d carries the note %v, want none: the room arms its note after its bootstrap", entry+1, index+1, logged.Note)
			}
		}
	}
	if row.touches != nil {
		room.touches.check(t, row.touchesFrom, row.touches)
	}
	if row.both != nil {
		row.both(t)
	}
}

// TestEveryCommitIntoALiveRoomIsClassifiedOnce holds the class each commit into a live room gets
// against an independent replay of the room's own commits, by room instance and commit position,
// for each path into a live room with its real trigger and origin. Each row checks, in both trees,
// that every logged commit has exactly one delivery at its position and no delivery has no logged
// commit, with the replay's markdown change, verdict and ask ids there; and, at the head only, the
// commit note each commit carries (CommitNotesForTest, afterCommitNote), which the base lacks. A
// base run fails each row's "head only" subtests, each naming what it did not find, and passes its
// "both trees" subtest.
func TestEveryCommitIntoALiveRoomIsClassifiedOnce(t *testing.T) {
	t.Parallel()
	for _, row := range liveCommitRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			checked := row.run(t)
			t.Run("both trees", checked.checkBothTrees)
			t.Run("head only", checked.checkHeadOnly)
		})
	}
}

// TestEveryLiveCommitSiteHasARow lists, by enclosing function, every call in the package's
// non-test files that can commit into a document - Server.Apply, applyCaptured, applySuppressed,
// applyRemoteBatch, publishLiveUpdate, rewriteLive, crdt.ApplyUpdateV1 and every ygo transaction -
// and fails naming each one that is no row of TestEveryCommitIntoALiveRoomIsClassifiedOnce (each
// row names the functions it exercises), no call on a document that is no room's
// (nonRoomCommitSites), and no Server.Apply or empty Transact that commits nothing
// (commitNothingApplies, commitNothingTransactions, whose callbacks it reads).
func TestEveryLiveCommitSiteHasARow(t *testing.T) {
	t.Parallel()
	exercised := map[string][]string{}
	for _, row := range liveCommitRows() {
		for _, function := range row.exercises {
			exercised[function] = append(exercised[function], row.name)
		}
	}
	writers := slices.Concat(commitCallNames, transactionCallNames)
	for function := range exercised {
		writers = append(writers, function[strings.LastIndex(function, ".")+1:])
	}
	sites := liveCommitSites(t, ".")
	if len(sites) == 0 {
		t.Fatal("the package's files hold no call that commits into a document: the parse read nothing")
	}
	for _, site := range sites {
		if rows := exercised[site.function]; len(rows) > 0 {
			t.Logf("%s: %s in %s: the rows %q", site.position, site.call, site.function, rows)
			continue
		}
		if document := nonRoomCommitSites[site.function]; document != "" {
			t.Logf("%s: %s in %s: %s, no room's", site.position, site.call, site.function, document)
			continue
		}
		if site.call == "srv.Apply" && slices.Contains(commitNothingApplies, site.function) {
			reason := applyCallbackWrites(site, writers)
			if reason == "" {
				t.Logf("%s: %s in %s: commits nothing", site.position, site.call, site.function)
				continue
			}
			t.Errorf("%s: the call of %s in %s is listed as one that commits nothing, but %s", site.position, site.call, site.function, reason)
			continue
		}
		if slices.Contains(transactionCallNames, site.call) && slices.Contains(commitNothingTransactions, site.function) {
			reason := emptyTransactionWrites(site)
			if reason == "" {
				t.Logf("%s: %s in %s: commits nothing", site.position, site.call, site.function)
				continue
			}
			t.Errorf("%s: the call of %s in %s is listed as one that commits nothing, but %s", site.position, site.call, site.function, reason)
			continue
		}
		t.Errorf("%s: the call of %s in %s maps to no row of TestEveryCommitIntoALiveRoomIsClassifiedOnce, no listed document that is no room's, and no listed call that commits nothing",
			site.position, site.call, site.function)
	}
}

// TestAReadPointDeliversEveryCommitBeforeIt holds that a read point delivers every commit before it
// itself, whatever the commits' own observers have done. With every update observer of the
// room held at beforeObserveUpdate, commits A and B land, and the class recorder holds neither. A
// version's capture (SnapshotVersion: captureLiveTextAndAuthors, readPoint, flushThrough) then runs, and the
// recorder holds A and B, once each and as the replay classifies them, while the observers are
// still held: the read point's own drain delivered them. The version's stored rows hold A and B
// once each, in commit order, each a content change credited to the one browser connected while
// it was made and classified, whom the version lists; and the version's head is after both. Once
// the observers are released the recorder still holds one delivery for each, and the store each
// once. Both trees.
func TestAReadPointDeliversEveryCommitBeforeIt(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
	held := holdEveryObserver(t, room.service, room.artifactID)
	room.load(t)
	// Bob is the one browser connected while A and B are made and classified, so the room credits
	// each of them to him (creditContentChange).
	room.service.addConnection(room.artifactID, 1, bob)
	testcleanup.Add(t, func() { room.service.removeConnection(room.artifactID, 1) })
	from, _ := room.marks(t)
	head := storedHead(t, room.database, room.artifactID)
	held.hold()
	commits := map[string]<-chan error{
		"A": commitHeld(t, room, held, replaceRun("Alpha paragraph holds words.", "Alpha paragraph holds the words of A."), from+1),
	}
	commits["B"] = commitHeld(t, room, held, replaceRun("Bravo paragraph holds words.", "Bravo paragraph holds the words of B."), from+2)
	if delivered := room.stream.deliveriesIn(room.record); len(delivered) != from {
		t.Fatalf("with every observer held the recorder holds %d deliveries, want the %d before A", len(delivered), from)
	}
	var version VersionResult
	if err := joinedWrite(room.service, func(ctx context.Context) (err error) {
		version, err = room.service.SnapshotVersion(ctx, room.artifactID, classifiedAgent)
		return err
	}); err != nil {
		t.Fatalf("take the room's version: %v", err)
	}
	t.Run("the read point delivered A and B with their observers held", func(t *testing.T) {
		logDeliveries(t, room, from)
		room.stream.checkDeliveries(t, room.record)
	})
	t.Run("the version stored A and B once each, in commit order, with their credit", func(t *testing.T) {
		stored := checkStoredOnce(t, room, head, from)
		if !version.Wrote {
			t.Fatal("the snapshot wrote no version, want one holding A and B")
		}
		var versionHead int64
		if err := room.database.Pool.QueryRow(context.Background(),
			`select coalesce(doc_update_version, 0) from artifact_versions where artifact_id = $1 and number = $2`,
			room.artifactID, version.Version.Number).Scan(&versionHead); err != nil {
			t.Fatalf("read the version's head: %v", err)
		}
		if len(stored) > 0 && versionHead < stored[len(stored)-1].version {
			t.Errorf("version %d records the head %d, want B's row, %d, or after", version.Version.Number, versionHead, stored[len(stored)-1].version)
		}
		if !slices.ContainsFunc(version.Version.Authors, func(author model.Actor) bool { return author.Kind == bob.Kind && author.ID == bob.ID }) {
			t.Errorf("version %d lists the authors %+v, want bob among them: his browser was the room's one connection while A and B were made and classified", version.Version.Number, version.Version.Authors)
		}
	})
	held.release()
	awaitCommits(t, commits)
	waitForLandedAppends(t, room.service, room.artifactID)
	t.Run("once released, the observers delivered and stored nothing more", func(t *testing.T) {
		room.stream.checkDeliveries(t, room.record)
		checkStoredOnce(t, room, head, from)
	})
}

// TestARoomQueryDeliversACommitItsObserverHasNotReached holds that the room query's read of the
// room's unstored updates delivers what it lists itself: with every update observer of the room
// held at beforeObserveUpdate, commit A lands, and the class recorder does not hold it; the room
// query's unstoredSnapshot answers A among the room's unstored updates, and the recorder holds A's
// delivery, as the replay classifies it, while its observer is still held, so the query's drain
// (observeRoomDoc) delivered it; and once the observer is released the recorder holds exactly one
// delivery at A's position. Both trees.
func TestARoomQueryDeliversACommitItsObserverHasNotReached(t *testing.T) {
	t.Parallel()
	room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
	held := holdEveryObserver(t, room.service, room.artifactID)
	room.load(t)
	from, _ := room.marks(t)
	held.hold()
	commits := map[string]<-chan error{
		"A": commitHeld(t, room, held, replaceRun("Charlie paragraph holds words.", "Charlie paragraph holds the words of A."), from+1),
	}
	a := room.stream.entries[from]
	if delivered := room.stream.deliveriesIn(room.record); len(delivered) != from {
		t.Fatalf("with A's observer held the recorder holds %d deliveries, want the %d before A", len(delivered), from)
	}
	unstored := room.service.unstoredSnapshot(room.artifactID, room.live(t))
	t.Run("the query answered A among the room's unstored updates", func(t *testing.T) {
		if !slices.ContainsFunc(unstored, func(class *queuedClass) bool {
			return class.seq == a.seq && bytes.Equal(class.update, a.logged.Update)
		}) {
			t.Errorf("the room query listed %d unstored updates, none of them %s", len(unstored), describeEntry(from, a))
		}
	})
	t.Run("the query's drain delivered A with its observer held", func(t *testing.T) {
		logDeliveries(t, room, from)
		room.stream.checkDeliveries(t, room.record)
	})
	held.release()
	awaitCommits(t, commits)
	t.Run("once released, the recorder holds one delivery at A's position", func(t *testing.T) {
		room.stream.checkDeliveries(t, room.record)
		at := 0
		for _, delivered := range room.stream.deliveriesIn(room.record) {
			if delivered.seq == a.seq {
				at++
			}
		}
		if at != 1 {
			t.Errorf("the recorder holds %d deliveries at A's position %d, want exactly one", at, a.seq)
		}
	})
}

// TestAForkPairsItsStateWithItsCommitPosition holds that a write's fork is the room at the commit
// position its read answers (forkPoint). A writer that commits to the room from inside the fork's
// live-document read - started from the head's afterForkPointPosition hook, after the read took
// the position and before it copies, and parked in the document's write lock before the hook
// returns - commits after the copy: the fork's state vector and encoded state equal the replay,
// onto the room's loaded state, of the updates the class recorder delivered through the point
// forkPoint answered, and the writer's commit lands at the next position. That row needs the hook,
// so at the base it fails naming OnForkPointPositionForTest. A requested point the room has moved
// past answers errForkReleased, in both trees.
func TestAForkPairsItsStateWithItsCommitPosition(t *testing.T) {
	t.Parallel()
	t.Run("a requested point the room has moved past", func(t *testing.T) {
		t.Parallel()
		ids := topBlockIDs(identifiedFixture(t, classifiedProse))
		room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
		room.load(t)
		live := room.live(t)
		room.edit(t, typeInto("Edited ", ids[1]))
		room.stream.awaitEntries(t, 1)
		_, point, _, err := room.service.forkPoint(room.artifactID, live, forkWriteClient, nil)
		if err != nil {
			t.Fatalf("fork the room: %v", err)
		}
		if want := room.stream.entries[0].seq; any(point.cursor) != room.stream.load.instance || point.seq != want {
			t.Fatalf("the fork read answered position %d of %p, want %d of the instance the room loaded", point.seq, point.cursor, want)
		}
		standing, at, _, err := room.service.forkPoint(room.artifactID, live, forkWriteClient, &point)
		if err != nil || standing == nil || at != point {
			t.Fatalf("forkPoint at the point the room still stands at answered a fork %t at %+v and %v, want a fork at %+v", standing != nil, at, err, point)
		}
		room.edit(t, typeInto("Again ", ids[2]))
		room.stream.awaitEntries(t, 2)
		moved, _, _, err := room.service.forkPoint(room.artifactID, live, forkWriteClient, &point)
		if !errors.Is(err, errForkReleased) || moved != nil {
			t.Errorf("forkPoint at a point the room has moved past answered a fork %t and %v, want no fork and errForkReleased", moved != nil, err)
		}
		room.stream.checkDeliveries(t, room.record)
	})
	t.Run("a writer waiting on the document's write lock", func(t *testing.T) {
		t.Parallel()
		ids := topBlockIDs(identifiedFixture(t, classifiedProse))
		room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
		var armed atomic.Pointer[func()]
		installRoomHook(t, room.service, "OnForkPointPositionForTest", func(name string) {
			if name != room.artifactID {
				return
			}
			if write := armed.Swap(nil); write != nil {
				(*write)()
			}
		})
		room.load(t)
		live := room.live(t)
		room.edit(t, typeInto("Edited ", ids[1]))
		room.edit(t, typeInto("Again ", ids[2]))
		room.stream.awaitEntries(t, 2)
		_, update := peerEdit(t, live, replaceRun("Delta paragraph holds words.", "Delta paragraph holds the words the writer wrote."))
		written := make(chan error, 1)
		started := false
		var parkErr error
		// Run by the hook inside forkPoint's read, on this goroutine: it fails nothing itself,
		// since the read holds the document's lock until the hook returns.
		wait := func() {
			started = true
			writer := make(chan uint64, 1)
			go commitAsWaitingWriter(live, update, writer, written)
			parkErr = awaitParkedInDocumentWrite(t, <-writer, written)
		}
		armed.Store(&wait)
		fork, point, _, err := room.service.forkPoint(room.artifactID, live, forkWriteClient, nil)
		if !started {
			t.Fatal("forkPoint never called afterForkPointPosition for the room")
		}
		if parkErr != nil {
			// Past a park error the writer did not commit where this test needs it, so the checks
			// below would test nothing.
			t.Fatal(parkErr)
		}
		if err != nil {
			t.Fatalf("fork the room: %v", err)
		}
		if err := testwait.Receive(t, "the waiting writer's commit", written); err != nil {
			t.Fatalf("the waiting writer's commit: %v", err)
		}
		room.stream.awaitEntries(t, 3)
		before, writer := room.stream.entries[1], room.stream.entries[2]
		if any(point.cursor) != room.stream.load.instance || point.seq != before.seq {
			t.Errorf("the fork read answered position %d of %p, want %d of the instance the room loaded: the last commit before the writer's", point.seq, point.cursor, before.seq)
		}
		if fmt.Sprintf("%T", writer.logged.Origin) != originDirectPeer || writer.seq != point.seq+1 {
			t.Errorf("the writer's commit is %s, want the browser's commit at the next position, %d", describeEntry(2, writer), point.seq+1)
		}
		replay := newDocumentCopy()
		if err := crdt.ApplyUpdateV1(replay, room.stream.load.state, nil); err != nil {
			t.Fatalf("seed the replay with the room's loaded state: %v", err)
		}
		for _, delivered := range room.stream.deliveriesIn(room.record) {
			if delivered.seq == 0 || delivered.seq > point.seq {
				continue
			}
			if err := crdt.ApplyUpdateV1(replay, delivered.logged.Update, nil); err != nil {
				t.Fatalf("replay %s: %v", describeDelivery(delivered), err)
			}
			if len(delivered.logged.Parked) > 0 {
				if err := crdt.ApplyUpdateV1(replay, delivered.logged.Parked, nil); err != nil {
					t.Fatalf("replay what %s parked: %v", describeDelivery(delivered), err)
				}
			}
		}
		if got, want := fork.StateVector(), replay.StateVector(); !maps.Equal(got, want) {
			t.Errorf("the fork stands at %v, want the replay's %v through position %d", got, want, point.seq)
		}
		if got, want := crdt.EncodeStateAsUpdateV1(fork, nil), crdt.EncodeStateAsUpdateV1(replay, nil); !bytes.Equal(got, want) {
			t.Errorf("the fork encodes to %d bytes that are not the replay's %d through position %d", len(got), len(want), point.seq)
		}
		room.stream.checkDeliveries(t, room.record)
	})
}

// TestAPublishThatReleasesAParkedEditIsClassifiedByItsState holds that a published write's commit is
// classified by the state it left where its apply released a browser's parked edit, and so is the
// commit that releases it where the room guarded it. In each row a browser's edit is parked in the
// room before the write reads its fork, waiting on an item only the write's published update carries
// (parkOnTheWritesItems): a margin write's publish that releases a parked edit of a paragraph; an
// agent edit's publish that releases a parked edit of an ask block; and a write of two operations
// whose first publish releases the parked edit of an ask block and whose second publish changes
// another block, where the second commit's ask ids still hold the released ask. Each row runs twice.
// Where an apply the page update check does not judge parks the edit, in ygo's ordinary queue, the
// write's publish releases it in its own commit. Where the browser sends it through its socket, the
// check guards its structs, and its deletions park in the ordinary queue: the publish's commit
// integrates the write and those deletions, and ygo's landing of the guarded structs, judged, is the
// commit after it. Each delivery is compared with the replay at its position, and logged beside it.
// At the head every row matches the replay. At the base the margin row is expected to report the
// commit unchanged (changedBy's marginOnly return) and the agent rows the write's own rendering,
// where the replica still stands at the fork's mark (the park came before the fork read): it fails
// there, and its log is the base's result, which decides nothing.
func TestAPublishThatReleasesAParkedEditIsClassifiedByItsState(t *testing.T) {
	t.Parallel()
	for _, row := range releasedParkRows() {
		for _, route := range []struct {
			name    string
			socket  bool
			origins []string
		}{
			{name: "parked by an apply the check does not judge", origins: row.direct},
			{name: "sent through the browser's socket", socket: true, origins: row.guarded},
		} {
			t.Run(row.name+"/"+route.name, func(t *testing.T) {
				t.Parallel()
				fixture := identifiedFixture(t, row.markdown)
				ids := topBlockIDs(fixture)
				room := newClassifiedRoom(t, fixture)
				room.load(t)
				var peer *docstest.Peer
				if route.socket {
					peer = room.connect(t, "alice")
				}
				if row.prepare != nil {
					row.prepare(t, room)
				}
				from, _ := room.marks(t)
				predict, browse := row.park(ids)
				writeJoined(t, room, func(ctx context.Context, room *classifiedRoom) error {
					parkOnTheWritesItems(t, ctx, room, peer, predict, browse)
					return row.write(ctx, room)
				})
				room.stream.awaitEntries(t, from+len(route.origins))
				room.stream.requireOrigins(t, from, route.origins...)
				requireReleased(t, room, row.released)
				logDeliveries(t, room, from)
				room.stream.checkDeliveries(t, room.record)
				if row.check != nil {
					row.check(t, room, from)
				}
			})
		}
	}
}

// awaitEntries waits until the stream holds at least n entries.
func (s *commitStream) awaitEntries(t *testing.T, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the room to log %d commits since its load", n), func() (int, bool) {
		s.take(t)
		return len(s.entries), len(s.entries) >= n
	})
}

// delivered waits until record holds a delivery to this room instance for every entry the stream
// has logged by then, and until the room says it has classified every commit it took where the
// recorder asks it (recordedLoad.classified), and answers those deliveries. Every entry is
// delivered in both trees, a replay too: the base's drain classifies every entry it takes, and the
// head hands each one, replays included, to its delivery hook. A head drain records a delivery
// before its classifier queues the delivery's class, so a count of deliveries alone is met while
// the last drain is between the two, and a read then finds that delivery with no queued class. It
// takes the stream's entries, then asks the room, then reads the deliveries: a room that answered
// yes had ended the drain of every entry taken before, so each read delivery of those entries holds
// whatever class its drain queued.
func (s *commitStream) delivered(t *testing.T, record *deliveryRecord) []deliveredClass {
	t.Helper()
	var mine []deliveredClass
	testwait.Until(t, "a delivery of every commit the room logged, with the room's classification of each", func() (string, bool) {
		s.take(t)
		classified := s.load.classified == nil || s.load.classified()
		mine = s.deliveriesIn(record)
		return fmt.Sprintf("%d deliveries of %d logged commits, every commit classified %t", len(mine), len(s.entries), classified),
			classified && len(mine) >= len(s.entries)
	})
	return mine
}

// marks is where the row's own commits start: the stream's entries and the touch watch's records
// so far.
func (r *classifiedRoom) marks(t *testing.T) (entries, touches int) {
	t.Helper()
	r.stream.take(t)
	return len(r.stream.entries), r.touches.count()
}

// bootstrapRow checks a room that has just loaded, from the store or from a socket admission's
// preload, then makes its first commit: the load's decode is in the bootstrap log (checkBothTrees),
// and the stream holds no entry and the recorder no delivery between the load's return and that
// commit, which is position 1 of a stream whose base is the state the load returned with.
func bootstrapRow(t *testing.T, room *classifiedRoom, ids []string, both func(t *testing.T)) classifiedRow {
	t.Helper()
	room.stream.take(t)
	entriesBefore, deliveriesBefore := len(room.stream.entries), len(room.stream.deliveriesIn(room.record))
	touchesFrom := room.touches.count()
	room.edit(t, typeInto("Edited ", ids[1]))
	room.stream.awaitEntries(t, 1)
	return classifiedRow{room: room, touchesFrom: touchesFrom, touches: []touchExpect{{blocks: []string{ids[1]}}}, touched: [][]touchedJSON{{{ID: ids[1], Kind: "changed"}}}, both: func(t *testing.T) {
		if entriesBefore != 0 || deliveriesBefore != 0 {
			t.Errorf("between the load's return and the first commit the stream held %d entries and the recorder %d deliveries, want none", entriesBefore, deliveriesBefore)
		}
		if !bytes.Equal(room.stream.base, room.stream.load.state) {
			t.Error("the stream's base is not the state the load returned with: something committed between the load's return and the first commit")
		}
		if first := room.stream.entries[0]; first.seq != 1 {
			t.Errorf("the first commit is %s, want position 1", describeEntry(0, first))
		}
		if both != nil {
			both(t)
		}
	}}
}

// parkOnTheWritesItems parks in the room a browser's update that waits on what the joined
// transaction's write to the room's document is to make, before that write's first operation reads
// its fork (forkLive). It opens the write (JoinWrite), whose client id each of its operations
// authors its items under (openLiveWrite, warmFork); makes on scratch - the room's state decoded as
// that client, as a fork's decode is built (buildFork) - what the write's operations will make
// (predict), whose items are the write's own, of the same ids, since an operation's change is the
// same on the same state; and makes the browser's edit (browse) on a copy holding scratch. The
// update carries what browse made alone, and the room parks all of it: a struct that waits on the
// write's items and every later struct of the browser's, since a client's structs integrate in
// clock order, and a deletion of the write's items. Sent through peer, the page update check judges
// the update, so the room guards its structs (crdt.LoggedUpdate.Guarded) and parks its deletions in
// ygo's ordinary queue (installPageUpdateCheck); with peer nil, the update is applied to the room
// itself under directPeerOrigin, which the check does not judge, and all of it parks in the
// ordinary queue. It returns once the room has logged the commit that parked it.
func parkOnTheWritesItems(t *testing.T, ctx context.Context, room *classifiedRoom, peer *docstest.Peer, predict, browse docEdit) {
	t.Helper()
	if err := room.service.JoinWrite(ctx, room.artifactID); err != nil {
		t.Fatalf("open the transaction's write: %v", err)
	}
	write := joinedLiveWrite(ctx, room.artifactID)
	if write == nil {
		t.Fatal("the transaction holds no write to the document once JoinWrite returned")
	}
	scratch, err := buildFork(write.clientID, crdt.EncodeStateAsUpdateV1(room.live(t), nil))
	if err != nil {
		t.Fatalf("decode the room as the write's client: %v", err)
	}
	if scratch.ClientID() != write.clientID {
		t.Fatalf("the room decoded as the write's client %d authors as %d", write.clientID, scratch.ClientID())
	}
	transactEdit(t, scratch, "what the write is to make", predict)
	browser := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(browser, crdt.EncodeStateAsUpdateV1(scratch, nil), nil); err != nil {
		t.Fatalf("give the browser what the write is to make: %v", err)
	}
	predicted := browser.StateVector()
	transactEdit(t, browser, "the browser's edit", browse)
	room.stream.take(t)
	parks := len(room.stream.entries)
	update := crdt.EncodeStateAsUpdateV1(browser, predicted)
	origin := originPeer
	if peer == nil {
		origin = originDirectPeer
		if err := crdt.ApplyUpdateV1(room.live(t), update, directPeerOrigin); err != nil {
			t.Fatalf("apply the browser's update to the room: %v", err)
		}
	} else {
		sendRaw(t, peer, update)
	}
	room.stream.awaitEntries(t, parks+1)
	parked := room.stream.entries[parks]
	// The socket's park holds its structs guarded and its deletions in the ordinary queue; the
	// direct apply's holds all of it in the ordinary queue and guards nothing.
	held := len(parked.logged.Parked) > 0 || len(parked.logged.Guarded) > 0
	if peer == nil {
		held = len(parked.logged.Parked) > 0 && len(parked.logged.Guarded) == 0
	}
	if fmt.Sprintf("%T", parked.logged.Origin) != origin || !bytes.Equal(parked.logged.Update, emptyUpdateV1) || !held {
		t.Fatalf("%s, want the browser's update parked whole, waiting on the write's items", describeEntry(parks, parked))
	}
}

// requireReleased fails the test unless the room holds nothing parked or guarded once the write
// has published and the replay of the room's commits renders released: the publish, or the guarded
// landing it let run, released the browser's edit.
func requireReleased(t *testing.T, room *classifiedRoom, released string) {
	t.Helper()
	if pending := room.live(t).PendingStats(); pending.Items != 0 || pending.Guarded != 0 || pending.DeleteRanges != 0 {
		t.Fatalf("the room parks %+v once the write has published, want nothing: the browser's edit was not released", pending)
	}
	room.stream.take(t)
	if current := room.stream.current.markdown; current == nil || !strings.Contains(*current, released) {
		t.Fatalf("the replay of the room's commits renders %s, want %q in it", describeMarkdown(current), released)
	}
}

// check holds the reads as the replay of the room's commits: each answered, and the markdown each
// answered is the replay's whole render.
func (reads residentReads) check(t *testing.T, room *classifiedRoom) {
	t.Helper()
	for _, read := range []struct {
		name string
		err  error
	}{{"Blocks", reads.blocks}, {"TextWithBlocks", reads.text}, {"TextWithTokenAndBlocks", reads.token}, {"BlockPath", reads.path}} {
		if read.err != nil {
			t.Errorf("the resident read %s after the write: %v", read.name, read.err)
		}
	}
	room.stream.take(t)
	want := room.stream.current.markdown
	if want == nil {
		t.Fatal("the replay of the room's commits renders nothing")
	}
	if reads.text == nil && reads.textMarkdown != *want {
		t.Errorf("TextWithBlocks answered %q after the write, want the replay's %q", reads.textMarkdown, *want)
	}
	if reads.token == nil && reads.tokenMarkdown != *want {
		t.Errorf("TextWithTokenAndBlocks answered %q after the write, want the replay's %q", reads.tokenMarkdown, *want)
	}
}

// warmWriteRows are the rows of TestAWarmWritesPublishTakesItsRenderingOnlyOnItsForksState.
func warmWriteRows() []warmWriteRow {
	paragraph := func(*testing.T) string { return warmParagraph }
	agentEdit := agentOperations(replaceOp("Only paragraph holds", "Only paragraph now holds"))
	// writing is a row whose write is operations alone, with nothing readied before it.
	writing := func(operations joinedOperations) func(*testing.T, *classifiedRoom, []string) func(*testing.T) {
		return func(_ *testing.T, room *classifiedRoom, _ []string) func(*testing.T) {
			return func(t *testing.T) { writeJoined(t, room, operations) }
		}
	}
	origins := func(origins ...string) func(*testing.T, *classifiedRoom, int) {
		return func(t *testing.T, room *classifiedRoom, from int) { room.stream.requireOrigins(t, from, origins...) }
	}
	// parkedPeer connects a browser that sends the room a paragraph's text before the paragraph,
	// which the room guards (installPageUpdateCheck), and then, where integrate says so, the
	// paragraph, which integrates, and after which ygo lands the guarded text in a commit of its
	// own (parkedParagraph).
	parkedPeer := func(t *testing.T, room *classifiedRoom, integrate bool) {
		t.Helper()
		peer := room.connect(t, "alice")
		waits, predecessor := parkedParagraph(t, room.live(t), "blk-parked", "A paragraph that waited.")
		room.stream.take(t)
		sent := len(room.stream.entries)
		sendRaw(t, peer, waits)
		room.stream.awaitEntries(t, sent+1)
		if integrate {
			sendRaw(t, peer, predecessor)
			room.stream.awaitEntries(t, sent+3)
			room.stream.requireOrigins(t, sent, originPeer, originPeer, originLanding)
		}
		if pending := room.live(t).PendingStats(); (pending.Items+pending.Guarded > 0) == integrate {
			t.Fatalf("the room parks %+v before the write, want the paragraph's text parked %t", pending, !integrate)
		}
	}
	// parkedOnTheWrite is a row whose write's publish meets the browser's edit browse makes of the
	// paragraph id names, parked before the write's fork read and waiting on the agent edit's own
	// items: "now " inserted into the paragraph (parkOnTheWritesItems). The browser sends it
	// through its socket where socket says so, and the room guards its structs; otherwise an
	// apply the page update check does not judge parks it in ygo's ordinary queue.
	parkedOnTheWrite := func(socket bool, browse func(id string) blockEdit) func(*testing.T, *classifiedRoom, []string) func(*testing.T) {
		return func(t *testing.T, room *classifiedRoom, ids []string) func(*testing.T) {
			var peer *docstest.Peer
			if socket {
				peer = room.connect(t, "alice")
			}
			predict := onFragment(insertIntoBlock(ids[0], len("Only paragraph "), "now "))
			return func(t *testing.T) {
				writeJoined(t, room, func(ctx context.Context, room *classifiedRoom) error {
					parkOnTheWritesItems(t, ctx, room, peer, predict, onFragment(browse(ids[0])))
					return agentEdit(ctx, room)
				})
			}
		}
	}
	return []warmWriteRow{
		{
			name:     "an agent edit of a one-paragraph document",
			markdown: paragraph, prepare: writing(agentEdit), renders: 1, reused: 1,
			check: origins(originLiveWrite),
		},
		{
			name: "an agent edit of the footnote definition of the 100 KiB prose fixture",
			markdown: func(t *testing.T) string {
				return proseFixture100KiB(t) + warmFootnote
			},
			prepare: writing(agentOperations(replaceOp("The footnote definition holds words.", "The footnote definition holds edited words."))),
			renders: 1, reused: 1,
			check: origins(originLiveWrite),
		},
		{
			name:     "a write of two operations on a one-paragraph document",
			markdown: paragraph,
			prepare:  writing(agentOperations(replaceOp("Only paragraph holds", "Only paragraph now holds"), replaceOp("holds words.", "holds more words."))),
			renders:  2, reused: 2,
			check: origins(originLiveWrite, originLiveWrite),
		},
		{
			name:     "an agent edit of a one-paragraph document in a room that parked a peer's update and integrated it before the fork read",
			markdown: paragraph,
			prepare: func(t *testing.T, room *classifiedRoom, ids []string) func(*testing.T) {
				parkedPeer(t, room, true)
				return writing(agentEdit)(t, room, ids)
			},
			renders: 1, reused: 1,
			check: origins(originLiveWrite),
		},
		{
			name:     "an agent edit of a one-paragraph document in a room that holds a peer's parked struct the publish leaves parked",
			markdown: paragraph,
			prepare: func(t *testing.T, room *classifiedRoom, ids []string) func(*testing.T) {
				parkedPeer(t, room, false)
				return writing(agentEdit)(t, room, ids)
			},
			renders: 1, reused: 1,
			check: func(t *testing.T, room *classifiedRoom, from int) {
				room.stream.requireOrigins(t, from, originLiveWrite)
				if pending := room.live(t).PendingStats(); pending.Items+pending.Guarded == 0 {
					t.Errorf("the room parks %+v after the write, want the peer's text still guarded: it waits on the peer's own paragraph", pending)
				}
			},
		},
		{
			name:     "a margin write on a one-paragraph document",
			markdown: paragraph,
			prepare: func(t *testing.T, room *classifiedRoom, ids []string) func(*testing.T) {
				anchorComment(t, room, "c-warm", "Only paragraph")
				return writing(marginRecordOf("c-warm"))(t, room, ids)
			},
			renders: 1, reused: 0,
			check: func(t *testing.T, room *classifiedRoom, from int) {
				room.stream.requireOrigins(t, from, originLiveWrite)
				if margin := room.stream.entries[from]; margin.changed {
					t.Errorf("the margin write's %s changed the markdown, want it unchanged", describeEntry(from, margin))
				}
			},
		},
		{
			name:     "a browser keystroke between the write's fork read and its publish",
			markdown: paragraph,
			prepare: func(_ *testing.T, room *classifiedRoom, _ []string) func(*testing.T) {
				return func(t *testing.T) {
					// The keystroke lands once the write has committed and before its publish, as
					// TestStoredOrderEditBetweenCommitAndPublishIntoADeletedParagraph places it.
					room.service.afterLiveCommit = onFirst(room.artifactID, func() {
						editAsPeer(t, room.service, room.artifactID, replaceRun("words.", "words, typed."))
					})
					defer func() { room.service.afterLiveCommit = nil }()
					writeJoined(t, room, agentEdit)
				}
			},
			// The write's render; the two renders of the write's fork by its shadow, which
			// measures the keystroke's class there, before it and after it, as the room's append
			// stores the keystroke inside the wait (roomShadow.measure, classifiedRoom.landAppends);
			// and the whole renders of the keystroke's commit and of the publish after it.
			renders: 5, reused: 0,
			check: origins(originDirectPeer, originLiveWrite),
		},
		{
			name:     "a write of two operations whose first publish is followed by ygo's format cleanup commit",
			markdown: paragraph,
			stored: func(t *testing.T, room *classifiedRoom, ids []string) []byte {
				return leadingRedundantMarkers(t, room, ids[0], "Only")
			},
			// The first operation emphasizes a word, so the room's apply of its publish formats
			// the paragraph's text, and ygo's cleanup deletes the redundant markers it opens with.
			prepare: writing(agentOperations(replaceOp("holds words.", "holds *words*."), replaceOp("paragraph holds", "paragraph now holds"))),
			// The write's two renders; the two renders of the write's fork by its shadow, which
			// measures the cleanup commit's class there, before it and after it, as the room's
			// append stores that commit inside the wait (roomShadow.measure,
			// classifiedRoom.landAppends); and the whole renders of the cleanup commit and of the
			// second publish after it.
			renders: 6, reused: 1,
			check: origins(originLiveWrite, "<nil>", originLiveWrite),
		},
		{
			name:     "an agent edit of a one-paragraph document whose publish releases a struct an unjudged apply parked on the write's own item",
			markdown: paragraph,
			prepare: parkedOnTheWrite(false, func(id string) blockEdit {
				return insertIntoBlock(id, len("Only paragraph now "), "really ")
			}),
			// The write's render, and the note's whole render of the state its publish left.
			renders: 2, reused: 0, headOnly: true,
			check: func(t *testing.T, room *classifiedRoom, from int) {
				room.stream.requireOrigins(t, from, originDirectPeer, originLiveWrite)
				requireReleased(t, room, "Only paragraph now really holds words.")
			},
		},
		{
			name:     "an agent edit of a one-paragraph document whose publish lets ygo land a browser's struct the room guarded on the write's own item",
			markdown: paragraph,
			prepare: parkedOnTheWrite(true, func(id string) blockEdit {
				return insertIntoBlock(id, len("Only paragraph now "), "really ")
			}),
			// The publish leaves the guarded struct out of the room's state, which is the fork's,
			// so it takes the write's rendering; the write's render, and the note's render of the
			// landing's commit after the publish.
			renders: 2, reused: 1, headOnly: true,
			check: func(t *testing.T, room *classifiedRoom, from int) {
				room.stream.requireOrigins(t, from, originPeer, originLiveWrite, originLanding)
				requireReleased(t, room, "Only paragraph now really holds words.")
			},
		},
		{
			name:     "an agent edit of a one-paragraph document in a room that holds a parked delete range of the write's own items at the fork read",
			markdown: paragraph,
			prepare: parkedOnTheWrite(true, func(id string) blockEdit {
				return deleteFrom(id, len("Only paragraph "), len("now "))
			}),
			// The write's render, and the note's whole render of the state its publish left.
			renders: 2, reused: 0, headOnly: true,
			check: func(t *testing.T, room *classifiedRoom, from int) {
				room.stream.requireOrigins(t, from, originPeer, originLiveWrite)
				// The publish integrates the write's items, and the parked deletion of them with
				// them, so its commit leaves the markdown as it was.
				requireReleased(t, room, "Only paragraph holds words.")
				if publish := room.stream.entries[len(room.stream.entries)-1]; publish.changed {
					t.Errorf("the publish's %s changed the markdown, want it unchanged: the parked deletion took what it inserted", describeEntry(len(room.stream.entries)-1, publish))
				}
			},
		},
	}
}

// checkNotes holds the head's commit notes against the stream and the replay, in subtests of their
// own: each fails at the base naming what it did not find.
func (s *commitStream) checkNotes(t *testing.T, service *Service, artifactID string, record *deliveryRecord, hook *noteHook) {
	t.Helper()
	delivered := s.delivered(t, record)
	t.Run("each commit carries its note on the stream", func(t *testing.T) {
		for index, entry := range s.entries {
			if entry.replay {
				if entry.logged.Note != nil {
					t.Errorf("%s is a replay and carries the note %v, want none", describeEntry(index, entry), entry.logged.Note)
				}
				continue
			}
			note, err := noteOf(entry)
			if err != nil {
				t.Errorf("%s carries %v", describeEntry(index, entry), err)
				continue
			}
			if note.Seq != entry.seq || note.ContentChanged != entry.changed || note.Verdict != entry.rendering.verdict || !slices.Equal(note.Asks, entry.rendering.asks) {
				t.Errorf("%s carries the note %+v, want its position, the replay's change, verdict and ask ids", describeEntry(index, entry), note)
			}
			if index < len(delivered) {
				if got, err := decodeCommitNote(delivered[index].note); err != nil || !reflect.DeepEqual(got, note) {
					t.Errorf("the delivery of %s carries %+v (%v), want its commit's note %+v", describeEntry(index, entry), got, err, note)
				}
			}
		}
	})
	t.Run("CommitNotesForTest lists each note at its position", func(t *testing.T) {
		listed, err := commitNotesFor(service, artifactID)
		if err != nil {
			t.Error(err)
			return
		}
		var want []commitNoteJSON
		for _, entry := range s.entries {
			if entry.replay {
				continue
			}
			note, err := noteOf(entry)
			if err != nil {
				t.Errorf("the stream's note to compare with: %v", err)
				return
			}
			want = append(want, note)
		}
		if !reflect.DeepEqual(listed, want) {
			t.Errorf("CommitNotesForTest lists %+v, want the stream's notes %+v", listed, want)
		}
	})
	t.Run("afterCommitNote saw each note complete under the lock", func(t *testing.T) {
		if hook.err != nil {
			t.Error(hook.err)
			return
		}
		seen := hook.seenNotes()
		next := 0
		for index, entry := range s.entries {
			if entry.replay {
				continue
			}
			if next >= len(seen) {
				t.Errorf("afterCommitNote never saw the note of %s", describeEntry(index, entry))
				continue
			}
			got, err := decodeCommitNote(seen[next].note)
			want, wantErr := noteOf(entry)
			if err != nil || wantErr != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("afterCommitNote saw %+v (%v) for %s, which carries %+v (%v)", got, err, describeEntry(index, entry), want, wantErr)
			}
			if seen[next].logged != index {
				t.Errorf("afterCommitNote saw the note of %s with %d entries logged, want %d: it ran past the document's lock, once ygo had logged the commit",
					describeEntry(index, entry), seen[next].logged, index)
			}
			next++
		}
		if next < len(seen) {
			t.Errorf("afterCommitNote saw %d notes for %d logged commits: notes of no logged commit", len(seen), next)
		}
	})
	t.Run("each delivery queued the note's class", func(t *testing.T) {
		if _, err := headMethod(service, "OnClassQueuedForTest"); err != nil {
			t.Errorf("%v: no delivery's queued class was seen where it was queued", err)
			return
		}
		for index, entry := range s.entries {
			if index >= len(delivered) {
				break
			}
			queued := delivered[index].queued
			if entry.replay || bytes.Equal(entry.logged.Update, emptyUpdateV1) {
				if queued != nil {
					t.Errorf("%s queued the class %+v, want none: it commits no update the room's persistence takes", describeEntry(index, entry), *queued)
				}
				continue
			}
			if queued == nil {
				t.Errorf("%s queued no class", describeEntry(index, entry))
				continue
			}
			switch entry.logged.Origin.(type) {
			case *liveWriteOrigin, *remoteUpdateOrigin, *identityClosureOrigin:
				if !queued.stored {
					t.Errorf("%s queued its class unstored, want it queued stored: its writer stores it", describeEntry(index, entry))
				}
			default:
				if queued.stored {
					t.Errorf("%s queued its class stored, want it unstored: only the room holds it", describeEntry(index, entry))
				}
			}
			if note, err := noteOf(entry); err == nil && queued.contentChanged != note.ContentChanged {
				t.Errorf("%s queued contentChanged %t, its note says %t", describeEntry(index, entry), queued.contentChanged, note.ContentChanged)
			}
		}
	})
}

// commitHeld makes edit as a browser's update to the room (commitAsPeer) while held holds the
// room's observers, and returns once the room has logged entries commits since its load and the
// commit's observer is held. done is the commit's result, which comes once held is released.
func commitHeld(t *testing.T, room *classifiedRoom, held *heldObservers, edit func(*pmdoc.Node) *pmdoc.Node, entries int) (done <-chan error) {
	t.Helper()
	live := room.live(t)
	_, update := peerEdit(t, live, edit)
	done = commitAsPeer(live, update)
	testwait.Receive(t, fmt.Sprintf("commit %d's update observer to reach beforeObserveUpdate", entries), held.arrived)
	room.stream.awaitEntries(t, entries)
	return done
}

// logDeliveries logs each of the room's commits from stream entry from on beside its delivery, so
// a run shows what its tree delivered against what the replay gave, whether or not they agree.
func logDeliveries(t *testing.T, room *classifiedRoom, from int) {
	t.Helper()
	delivered := room.stream.delivered(t, room.record)
	for index := from; index < len(room.stream.entries); index++ {
		entry := room.stream.entries[index]
		if index >= len(delivered) {
			t.Logf("the replay: %s; delivered: nothing", describeEntry(index, entry))
			continue
		}
		t.Logf("the replay: %s; delivered: %s", describeEntry(index, entry), describeDelivery(delivered[index]))
	}
}

// checkHeadOnly runs the row's assertions that only the head passes.
func (row classifiedRow) checkHeadOnly(t *testing.T) {
	t.Helper()
	room := row.room
	room.stream.checkNotes(t, room.service, room.artifactID, room.record, room.notes)
	t.Run("each note names the blocks its commit touched", func(t *testing.T) {
		if row.touched == nil {
			t.Error("the row names no touched blocks: want one list for each of its commits that takes a note")
			return
		}
		taken := 0
		for index, entry := range room.stream.entries[row.from:] {
			if entry.replay {
				continue
			}
			taken++
			if taken > len(row.touched) {
				t.Errorf("%s takes a note past the %d commits the row names touched blocks for", describeEntry(row.from+index, entry), len(row.touched))
				continue
			}
			want := row.touched[taken-1]
			if want == nil {
				t.Errorf("the row names no touched blocks for %s: want a list, empty where it touched none", describeEntry(row.from+index, entry))
				continue
			}
			note, err := noteOf(entry)
			if err != nil {
				t.Errorf("%s carries %v", describeEntry(row.from+index, entry), err)
				continue
			}
			if got := note.Touched; !reflect.DeepEqual(got, sortTouched(want)) {
				t.Errorf("%s: its note touched %+v, want %+v", describeEntry(row.from+index, entry), got, sortTouched(want))
			}
		}
		if taken != len(row.touched) {
			t.Errorf("the row made %d commits that take a note, want %d", taken, len(row.touched))
		}
	})
	if row.head != nil {
		row.head(t)
	}
}
