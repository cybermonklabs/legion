//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldObservers struct {
	holding atomic.Bool
	arrived chan struct{}
	proceed chan struct{}
	release func()
}

func holdEveryObserver(t *testing.T, service *Service, artifactID string) *heldObservers {
	t.Helper()
	held := &heldObservers{arrived: make(chan struct{}, 8), proceed: make(chan struct{})}
	held.release = sync.OnceFunc(func() {
		held.holding.Store(false)
		close(held.proceed)
	})
	testcleanup.Add(t, held.release)
	service.beforeObserveUpdate = func(room string) {
		if room != artifactID || !held.holding.Load() {
			return
		}
		held.arrived <- struct{}{}
		<-held.proceed
	}
	return held
}

func (h *heldObservers) hold() { h.holding.Store(true) }

func commitAsPeer(live *crdt.Doc, update []byte) <-chan error {
	done := make(chan error, 1)
	go func() { done <- crdt.ApplyUpdateV1(live, update, "peer") }()
	return done
}

func commitHeld(t *testing.T, room *classifiedRoom, held *heldObservers, edit func(*pmdoc.Node) *pmdoc.Node, entries int) (done <-chan error) {
	t.Helper()
	live := room.live(t)
	_, update := peerEdit(t, live, edit)
	done = commitAsPeer(live, update)
	testwait.Receive(t, fmt.Sprintf("commit %d's update observer to reach beforeObserveUpdate", entries), held.arrived)
	room.stream.awaitEntries(t, entries)
	return done
}

func awaitCommits(t *testing.T, commits map[string]<-chan error) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(commits)) {
		if err := testwait.Receive(t, "commit "+name+"'s apply to return", commits[name]); err != nil {
			t.Fatalf("commit %s: %v", name, err)
		}
	}
}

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

func TestAReadPointDeliversEveryCommitBeforeIt(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	room := newClassifiedRoom(t, identifiedFixture(t, classifiedProse))
	held := holdEveryObserver(t, room.service, room.artifactID)
	room.load(t)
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

// If this test fails because it is brittle, delete it.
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

func roomGenerationOf(state *roomState) uint64 {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.roomGeneration
}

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

type docEdit func(txn *crdt.Transaction, fragment *crdt.YXmlFragment, marks *crdt.YMap) error

func onFragment(edits ...blockEdit) docEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment, _ *crdt.YMap) error {
		for _, edit := range edits {
			if err := edit(txn, fragment); err != nil {
				return err
			}
		}
		return nil
	}
}

func setMarginRecord(markID string, record map[string]any, then ...blockEdit) docEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment, marks *crdt.YMap) error {
		marks.Set(txn, markID, record)
		return onFragment(then...)(txn, fragment, marks)
	}
}

func insertIntoBlock(id string, index int, text string) blockEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		run, err := textOfBlock(fragment, id)
		if err != nil {
			return err
		}
		run.Insert(txn, index, text, nil)
		return nil
	}
}

func deleteFrom(id string, index, length int) blockEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		run, err := textOfBlock(fragment, id)
		if err != nil {
			return err
		}
		run.Delete(txn, index, length)
		return nil
	}
}

func transactEdit(t *testing.T, doc *crdt.Doc, what string, edit docEdit) {
	t.Helper()
	fragment, marks := doc.GetXmlFragment(fragmentName), doc.GetMap(marksMapName)
	var editErr error
	doc.Transact(func(txn *crdt.Transaction) { editErr = edit(txn, fragment, marks) })
	if editErr != nil {
		t.Fatalf("make %s: %v", what, editErr)
	}
}

func parkOnTheWritesItems(t *testing.T, ctx context.Context, room *classifiedRoom, peer *docstest.Peer, predict, browse docEdit, unsent ...[]byte) {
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
	for _, update := range unsent {
		if err := crdt.ApplyUpdateV1(browser, update, nil); err != nil {
			t.Fatalf("give the browser what the room does not have: %v", err)
		}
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
	held := len(parked.logged.Parked) > 0 || len(parked.logged.Guarded) > 0
	if peer == nil {
		held = len(parked.logged.Parked) > 0 && len(parked.logged.Guarded) == 0
	}
	if fmt.Sprintf("%T", parked.logged.Origin) != origin || !bytes.Equal(parked.logged.Update, emptyUpdateV1) || !held {
		t.Fatalf("%s, want the browser's update parked whole, waiting on the write's items", describeEntry(parks, parked))
	}
}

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

type joinedOperations func(ctx context.Context, room *classifiedRoom) error

func agentOperations(operations ...[]model.EditOp) joinedOperations {
	return func(ctx context.Context, room *classifiedRoom) error {
		for _, ops := range operations {
			if _, err := room.service.ApplyOps(ctx, room.artifactID, ops, classifiedAgent, nil); err != nil {
				return err
			}
		}
		return nil
	}
}

func replaceOp(find, with string) []model.EditOp {
	return []model.EditOp{{Op: "replace", Find: find, With: with}}
}

func writeJoined(t *testing.T, room *classifiedRoom, operations joinedOperations) {
	t.Helper()
	if err := joinedWrite(room.service, func(ctx context.Context) error { return operations(ctx, room) }); err != nil {
		t.Fatalf("the write: %v", err)
	}
}

func anchorComment(t *testing.T, room *classifiedRoom, markID, quote string) {
	t.Helper()
	if err := joinedWrite(room.service, func(ctx context.Context) error {
		_, err := room.service.MarkQuote(ctx, room.artifactID, MarkSpec{Kind: MarkComment, ID: markID, By: classifiedAlice}, quote, nil)
		return err
	}); err != nil {
		t.Fatalf("anchor the comment %s: %v", markID, err)
	}
}

func marginRecordOf(markID string) joinedOperations {
	return func(ctx context.Context, room *classifiedRoom) error {
		return room.service.ProjectMark(ctx, room.artifactID, markID, MarkRecord{
			Kind: "comment", By: "user:alice", CreatedAt: "2026-12-02T00:00:00Z", Text: "note",
		}, classifiedAlice)
	}
}

const (
	releasedAsk      = "release"
	releasedQuestion = "Which scope now, please?"
)

func appendParsed(markdown string) blockEdit {
	return func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		minted := 0
		parsed, err := pmdoc.ParseWithBlockIDs(markdown, func() string {
			minted++
			return fmt.Sprintf("blk-appended-%d", minted)
		})
		if err != nil {
			return err
		}
		tree, err := treeOfTransaction(txn, fragment)
		if err != nil {
			return err
		}
		tree.Children = append(tree.Children, parsed.Children...)
		return pmdoc.Update(txn, fragment, tree)
	}
}

func releasedAskEdits() (predict, browse docEdit) {
	return onFragment(insertIntoBlock("scope", len("Which scope"), " now")),
		onFragment(insertIntoBlock("scope", len("Which scope now"), ", please"),
			appendParsed(":::ask{#"+releasedAsk+" urgency=\"med\" multiple=\"false\"}\nWhich release?\n:::\n"))
}

type releasedParkRow struct {
	name            string
	markdown        string
	prepare         func(t *testing.T, room *classifiedRoom)
	park            func(ids []string) (predict, browse docEdit)
	write           joinedOperations
	direct, guarded []string
	released        string
	check           func(t *testing.T, room *classifiedRoom, from int)
}

func releasedParkRows() []releasedParkRow {
	askEdit := replaceOp("Which scope?", "Which scope now?")
	return []releasedParkRow{
		{
			name:     "a margin write's publish that releases a parked edit of a paragraph",
			markdown: classifiedProse,
			prepare:  func(t *testing.T, room *classifiedRoom) { anchorComment(t, room, "c-released", "Bravo paragraph") },
			park: func(ids []string) (docEdit, docEdit) {
				return setMarginRecord("c-released", map[string]any{"kind": "comment"}),
					setMarginRecord("c-released", map[string]any{"kind": "comment", "by": "user:alice", "text": "a browser's edit of the note"},
						typeInto("Released ", ids[3]))
			},
			write:    marginRecordOf("c-released"),
			direct:   []string{originDirectPeer, originLiveWrite},
			guarded:  []string{originPeer, originLiveWrite, originLanding},
			released: "Released Charlie paragraph holds words.",
		},
		{
			name:     "an agent edit's publish that releases a parked edit of an ask block",
			markdown: classifiedProse + "\n" + classifiedAsk,
			park:     func([]string) (docEdit, docEdit) { return releasedAskEdits() },
			write:    agentOperations(askEdit),
			direct:   []string{originDirectPeer, originLiveWrite},
			guarded:  []string{originPeer, originLiveWrite, originLanding},
			released: releasedQuestion,
		},
		{
			name:     "a write of two operations whose first publish releases a parked edit of an ask block and whose second changes another block",
			markdown: classifiedProse + "\n" + classifiedAsk,
			park:     func([]string) (docEdit, docEdit) { return releasedAskEdits() },
			write:    agentOperations(askEdit, replaceOp("Bravo paragraph holds", "Bravo paragraph now holds")),
			direct:   []string{originDirectPeer, originLiveWrite, originLiveWrite},
			guarded:  []string{originPeer, originLiveWrite, originLanding, originLiveWrite},
			released: releasedQuestion,
			check: func(t *testing.T, room *classifiedRoom, from int) {
				last := len(room.stream.entries) - 1
				if second := room.stream.entries[last]; !slices.Contains(second.rendering.asks, releasedAsk) {
					t.Fatalf("the replay holds the ask ids %q at %s, want the released ask %s among them", second.rendering.asks, describeEntry(last, second), releasedAsk)
				}
				if delivered := room.stream.deliveriesIn(room.record); last < len(delivered) && !slices.Contains(delivered[last].asks, releasedAsk) {
					t.Errorf("the second publish's %s, want the released ask %s among its ask ids", describeDelivery(delivered[last]), releasedAsk)
				}
			},
		},
	}
}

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

func TestAPublishThatReleasesAPartOfAParkedEditIsStoredWithItsRest(t *testing.T) {
	t.Parallel()
	fixture := identifiedFixture(t, classifiedProse)
	ids := topBlockIDs(fixture)
	room := newClassifiedRoom(t, fixture)
	room.load(t)
	alice, bob := room.connect(t, "alice"), room.connect(t, "bob")
	anchorComment(t, room, "c-released", "Bravo paragraph")
	const typist crdt.ClientID = 71
	writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(room.live(t), nil), typist)
	before := writer.StateVector()
	transactEdit(t, writer, "text that the room does not have", onFragment(typeInto("Second ", ids[4])))
	unsent := crdt.EncodeStateAsUpdateV1(writer, before)

	from, _ := room.marks(t)
	writeJoined(t, room, func(ctx context.Context, room *classifiedRoom) error {
		parkOnTheWritesItems(t, ctx, room, alice, setMarginRecord("c-released", map[string]any{"kind": "comment"}),
			setMarginRecord("c-released", map[string]any{"kind": "comment", "by": "user:alice", "text": "a browser's edit of the note"},
				typeInto("Released ", ids[3]), typeInto("First ", ids[4])), unsent)
		return marginRecordOf("c-released")(ctx, room)
	})
	room.stream.awaitEntries(t, from+3)
	waitForLandedAppends(t, room.service, room.artifactID)
	sendRaw(t, bob, unsent)
	room.stream.awaitEntries(t, from+5)
	room.stream.requireOrigins(t, from, originPeer, originLiveWrite, originLanding, originPeer, originLanding)
	waitForLandedAppends(t, room.service, room.artifactID)

	requireReleased(t, room, "Released Charlie paragraph holds words.")
	requireReleased(t, room, "First Second Delta paragraph holds words.")
	if loads := len(room.record.loads()); loads != 1 {
		t.Fatalf("the room loaded %d times, want its first load alone", loads)
	}
	requireStoredMessages(t, NewPgVersioned(room.database), room.artifactID, "once the whole edit has landed,")
}

func readResident(t *testing.T, room *classifiedRoom, blockID string) residentReads {
	t.Helper()
	ctx := t.Context()
	var reads residentReads
	_, reads.blocks = room.service.Blocks(ctx, room.artifactID)
	reads.textMarkdown, _, reads.text = room.service.TextWithBlocks(ctx, room.artifactID)
	reads.tokenMarkdown, _, _, reads.token = room.service.TextWithTokenAndBlocks(ctx, room.artifactID)
	_, reads.path = room.service.BlockPath(ctx, room.artifactID, blockID)
	return reads
}

type warmWriteRow struct {
	name     string
	markdown func(t *testing.T) string
	stored   func(t *testing.T, room *classifiedRoom, ids []string) []byte
	prepare  func(t *testing.T, room *classifiedRoom, ids []string) (write func(t *testing.T))
	renders  int
	reused   int64
	headOnly bool
	check    func(t *testing.T, room *classifiedRoom, from int)
}

const (
	warmParagraph = "Only paragraph holds words.\n"
	warmFootnote  = "A closing paragraph cites a footnote.[^closing]\n\n[^closing]: The footnote definition holds words.\n"
)

func leadingRedundantMarkers(t *testing.T, room *classifiedRoom, id, word string) []byte {
	t.Helper()
	loaded, err := room.service.persistence.Load(context.Background(), room.artifactID)
	if err != nil {
		t.Fatalf("load the stored history: %v", err)
	}
	seed := loaded.Update
	formatted, offline := newDocumentCopy(), newDocumentCopy()
	for _, doc := range []*crdt.Doc{formatted, offline} {
		if err := crdt.ApplyUpdateV1(doc, seed, nil); err != nil {
			t.Fatalf("decode the stored history: %v", err)
		}
	}
	seeded := formatted.StateVector()
	transactEdit(t, formatted, "the emphasis of "+word, onFragment(formatText(id, 0, len(word), crdt.Attributes{"emphasis": crdt.Attributes{"marker": "*"}})))
	transactEdit(t, offline, "the deletion of "+word, onFragment(deleteFrom(id, 0, len(word)+1)))
	if err := crdt.ApplyUpdateV1(formatted, crdt.EncodeStateAsUpdateV1(offline, seeded), nil); err != nil {
		t.Fatalf("merge the deletion of %s into its emphasis: %v", word, err)
	}
	return crdt.EncodeStateAsUpdateV1(formatted, seeded)
}

func warmWriteRows() []warmWriteRow {
	paragraph := func(*testing.T) string { return warmParagraph }
	agentEdit := agentOperations(replaceOp("Only paragraph holds", "Only paragraph now holds"))
	writing := func(operations joinedOperations) func(*testing.T, *classifiedRoom, []string) func(*testing.T) {
		return func(_ *testing.T, room *classifiedRoom, _ []string) func(*testing.T) {
			return func(t *testing.T) { writeJoined(t, room, operations) }
		}
	}
	origins := func(origins ...string) func(*testing.T, *classifiedRoom, int) {
		return func(t *testing.T, room *classifiedRoom, from int) { room.stream.requireOrigins(t, from, origins...) }
	}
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
					room.service.afterLiveCommit = onFirst(room.artifactID, func() {
						editAsPeer(t, room.service, room.artifactID, replaceRun("words.", "words, typed."))
					})
					defer func() { room.service.afterLiveCommit = nil }()
					writeJoined(t, room, agentEdit)
				}
			},
			renders: 5, reused: 0,
			check: origins(originDirectPeer, originLiveWrite),
		},
		{
			name:     "a write of two operations whose first publish is followed by ygo's format cleanup commit",
			markdown: paragraph,
			stored: func(t *testing.T, room *classifiedRoom, ids []string) []byte {
				return leadingRedundantMarkers(t, room, ids[0], "Only")
			},
			prepare: writing(agentOperations(replaceOp("holds words.", "holds *words*."), replaceOp("paragraph holds", "paragraph now holds"))),
			renders: 6, reused: 1,
			check: origins(originLiveWrite, "<nil>", originLiveWrite),
		},
		{
			name:     "an agent edit of a one-paragraph document whose publish releases a struct an unjudged apply parked on the write's own item",
			markdown: paragraph,
			prepare: parkedOnTheWrite(false, func(id string) blockEdit {
				return insertIntoBlock(id, len("Only paragraph now "), "really ")
			}),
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
			renders: 2, reused: 0, headOnly: true,
			check: func(t *testing.T, room *classifiedRoom, from int) {
				room.stream.requireOrigins(t, from, originPeer, originLiveWrite)
				requireReleased(t, room, "Only paragraph holds words.")
				if publish := room.stream.entries[len(room.stream.entries)-1]; publish.changed {
					t.Errorf("the publish's %s changed the markdown, want it unchanged: the parked deletion took what it inserted", describeEntry(len(room.stream.entries)-1, publish))
				}
			},
		},
	}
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
