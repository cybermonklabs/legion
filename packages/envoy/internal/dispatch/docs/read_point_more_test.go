package docs

// The rows read_point_test.go's own tests run that need a fixture of their own
// (dispatch://INFRA-7453, section 9): the two cold cases that count a catch-up
// (TestAColdWritesLaterOperationMeetsTheGuardsOfARoomThatOpened, plan line 298 and the Departures,
// line 636) and the three rows of a write whose operation abandoned
// (TestAFreshReadFollowsAnAbandonBeforeAnyAppend, plan line 308). Each is written as a row
// function the test in read_point_test.go runs with t.Run.
//
// One more head-only method these rows reach by reflection (callServiceHookForTest), beside the
// ones read_point_test.go's doc comment names:
//
//   - LiveWriteReleasesForTest() []byte: the service's count of released live operations by the
//     cause section 6 names, JSON `{"a counted catch-up": 1}`. A row reads it only after the
//     release it fails the base on, so a tree that holds no such method is the base, where the
//     row has already failed.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// readPointOtherProcessText is what the row's other process types into the block its catch-up
// then carries into the room.
const readPointOtherProcessText = "[the other process's words] "

// readPointForeignUpdate is the update another envoy-dispatch process appends for a document:
// made on the stored state by a client of its own, typing into the block that holds phrase. It is
// not appended here, so the row chooses when the store takes it.
func readPointForeignUpdate(t *testing.T, service *Service, artifactID, phrase, text string) []byte {
	t.Helper()
	peer := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(peer, readPointStoredState(t, service, artifactID), nil); err != nil {
		t.Fatalf("decode the stored history for the other process: %v", err)
	}
	synced := peer.StateVector()
	run, err := textOfBlock(peer.GetXmlFragment(fragmentName), readPointBlockHolding(t, service, artifactID, phrase))
	if err != nil {
		t.Fatalf("the text of the block the other process types into: %v", err)
	}
	peer.Transact(func(txn *crdt.Transaction) { run.Insert(txn, 0, text, nil) })
	return crdt.EncodeStateAsUpdateV1(peer, synced)
}

// readPointBehindLoadStore answers one load of its room with a history the store has already
// moved past: the state and the version the row read before the other process's row landed. A
// room that loads from it during a cold write holds less than the head, which is the second of
// the two cases where the write stays cold (plan line 636), and the row's catch-up then carries
// that row into the room. Every other load reads the store.
type readPointBehindLoadStore struct {
	VersionedStore
	room    string
	armed   atomic.Bool
	update  []byte
	version persistence.Version
}

// answerBefore arms the store to answer its room's next load with update at version.
func (s *readPointBehindLoadStore) answerBefore(update []byte, version persistence.Version) {
	s.update, s.version = update, version
	s.armed.Store(true)
}

func (s *readPointBehindLoadStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	if room == s.room && s.armed.CompareAndSwap(true, false) {
		return persistence.LoadResult{Update: s.update, Version: s.version}, nil
	}
	return s.VersionedStore.Load(ctx, room)
}

// readPointColdCatchUpRow is one row of the two cold cases of
// TestAColdWritesLaterOperationMeetsTheGuardsOfARoomThatOpened: a cold write with a catch-up
// commit of its room between its two operations, where that catch-up touched the second
// operation's target (released, with the cause counted) or another block (the write commits).
//
// loadsBehind picks the case: false is a resident room the other process's row left behind the
// stored head, which the base forks the store past (readFork, roomBehindHead, docs/livewrite.go:510-513)
// and whose catch-up at the head does not bring it to the head; true is a room that loads during
// the cold write holding less than the head (readPointBehindLoadStore). In both the write reads
// the store at the head, so the catch-up carries into the room a row the write already read: the
// release is for a commit of the room, not for a change the write lacks (plan line 636).
//
// At the base the write holds the fork it read from the store and no commit of the room reaches
// it, so the targeted row's second operation is taken: it fails through the marker.
func readPointColdCatchUpRow(t *testing.T, loadsBehind, targeted bool) {
	t.Parallel()
	phrase := "Charlie paragraph holds"
	if targeted {
		phrase = "Bravo paragraph holds"
	}

	var service *Service
	var artifactID string
	behind := &readPointBehindLoadStore{}
	if loadsBehind {
		service, artifactID = readPointServiceOnStore(t, readPointProse, func(base VersionedStore) VersionedStore {
			behind.VersionedStore = base
			return behind
		})
		behind.room = artifactID
	} else {
		service, artifactID = readPointService(t, readPointProse)
	}
	closeDocumentRoom(t, service, artifactID)
	foreign := readPointForeignUpdate(t, service, artifactID, phrase, readPointOtherProcessText)
	before, head := readPointStoredState(t, service, artifactID), storedHead(t, service.store, artifactID)

	if !loadsBehind {
		// The room loads at the head it stands at, and the other process's row lands after it.
		readPointLoadRoom(t, service, artifactID)
		waitForLandedAppends(t, service, artifactID)
	}
	if _, err := service.persistence.AppendUpdate(context.Background(), artifactID, foreign); err != nil {
		t.Fatalf("append the other process's update: %v", err)
	}
	// The read point the write will take: the store at the head, which the write's own cold fork
	// reads through the same Load the row arms below for the room alone.
	state := readPointStoredState(t, service, artifactID)
	versions := readPointVersions(t, service, artifactID)
	if !loadsBehind && !roomBehind(t, service, artifactID) {
		t.Fatal("the room stands at the head after the other process's row, so the write would not fork the store")
	}

	var version int
	var updates [][]byte
	err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		if write := joinedLiveWrite(ctx, artifactID); write == nil || !write.cold {
			t.Fatal("the write did not fork the store, so the row is not one of the two cold cases")
		}
		if loadsBehind {
			// Armed only now, after the write's own fork read the store at the head: the room's
			// load answers the history as it stood before the other process's row.
			behind.answerBefore(before, persistence.Version(head))
			readPointLoadRoom(t, service, artifactID)
			if !roomBehind(t, service, artifactID) {
				t.Fatal("the room that loaded during the cold write stands at the head, so no catch-up of it can commit")
			}
		}
		live := service.srv.GetDoc(artifactID)
		if live == nil {
			t.Fatal("no room is resident, so no catch-up can commit into one")
		}
		// The catch-up commit between the two operations: it carries the other process's row
		// into the room, which the write read from the store already.
		outcome, err := service.catchUpRoom(ctx, service.store.Pool, artifactID, live)
		if err != nil {
			return fmt.Errorf("the room's catch-up: %w", err)
		}
		if outcome != catchUpApplied {
			t.Fatalf("the room's catch-up answered %v, want it applied: the row needs a catch-up commit between the two operations", outcome)
		}
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds")...); err != nil {
			return err
		}
		if targeted {
			return errTookTheOperation
		}
		updates = readPointWriteUpdates(t, ctx, artifactID)
		result, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
		if err != nil {
			return fmt.Errorf("the version: %w", err)
		}
		version = result.Version.Number
		return nil
	})

	if targeted {
		readPointRequireReleased(t, "the release of a cold write's later operation",
			"a counted catch-up of the second operation's target", err)
		readPointCountsRelease(t, service, "a counted catch-up")
		if now := readPointVersions(t, service, artifactID); now != versions {
			t.Errorf("the released write left version %d, want the document still at %d", now, versions)
		}
		readPointNotCredited(t, service, artifactID)
		return
	}
	if err != nil {
		t.Fatalf("the cold write beside a counted catch-up of another block: %v", err)
	}
	markdown, token := readPointRendering(t, readPointReplayOf(t, state, updates))
	readPointHoldsVersion(t, service, artifactID, version, markdown, token)
	if !strings.Contains(markdown, readPointOtherProcessText) {
		t.Errorf("the write's version renders\n%s\nwant the other process's row, which the write read from the store, in it", markdown)
	}
	live := readPointLiveText(t, service, artifactID)
	for _, want := range []string{readPointOtherProcessText, "Alpha paragraph now holds", "Bravo paragraph now holds"} {
		if !strings.Contains(live, want) {
			t.Errorf("the room renders\n%s\nwant %q in it", live, want)
		}
	}
}

// readPointCountsRelease fails the test unless the service counted one release under cause, and
// does nothing in a tree whose service holds no such count, which is the base: a row calls it
// only after the release it fails the base on.
func readPointCountsRelease(t *testing.T, service *Service, cause string) {
	t.Helper()
	values, held := callServiceHookForTest(t, service, "LiveWriteReleasesForTest")
	if !held {
		return
	}
	encoded, _ := values[0].Interface().([]byte)
	counts := map[string]int{}
	if err := json.Unmarshal(encoded, &counts); err != nil {
		t.Fatalf("decode the released-write counts %s: %v", encoded, err)
	}
	if counts[cause] != 1 {
		t.Errorf("the service counts %d releases under %q, want the row's one: %s", counts[cause], cause, encoded)
	}
}

// readPointParkedWaitingOn is readPointParkedOnTheWrite (read_point_helpers_test.go) with the
// text the scratch document stands in for the write's first operation given by the row: a row
// whose predicted text is longer than what that operation really inserts leaves the browser's
// update waiting on a clock of the write's client that the operation never reaches, so the park
// outlives an abandon's replay of that operation.
func readPointParkedWaitingOn(t *testing.T, service *Service, artifactID, phrase string, write *liveWrite, predicted string, park func(txn *crdt.Transaction, run *crdt.YXmlText)) {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident, so nothing can park in it")
	}
	blockID := readPointBlockHolding(t, service, artifactID, phrase)
	scratch, err := buildFork(write.clientID, crdt.EncodeStateAsUpdateV1(room, nil))
	if err != nil {
		t.Fatalf("decode the room as the write's client: %v", err)
	}
	if scratch.ClientID() != write.clientID {
		t.Fatalf("the room decoded as the write's client %d authors as %d, so no park could wait on the write's items",
			write.clientID, scratch.ClientID())
	}
	scratchRun, err := textOfBlock(scratch.GetXmlFragment(fragmentName), blockID)
	if err != nil {
		t.Fatalf("the text of the block the park stands on: %v", err)
	}
	scratch.Transact(func(txn *crdt.Transaction) { scratchRun.Insert(txn, 0, predicted, nil) })

	browser := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(browser, crdt.EncodeStateAsUpdateV1(scratch, nil), nil); err != nil {
		t.Fatalf("give the browser what the write's first operation is to make: %v", err)
	}
	at := browser.StateVector()
	browserRun, err := textOfBlock(browser.GetXmlFragment(fragmentName), blockID)
	if err != nil {
		t.Fatalf("the text of that block on the browser's copy: %v", err)
	}
	browser.Transact(func(txn *crdt.Transaction) { park(txn, browserRun) })

	stats := room.PendingStats()
	if err := crdt.ApplyUpdateV1(room, crdt.EncodeStateAsUpdateV1(browser, at), "peer"); err != nil {
		t.Fatalf("send the room the browser's update: %v", err)
	}
	if after := room.PendingStats(); after.Items == stats.Items && after.DeleteRanges == stats.DeleteRanges {
		t.Fatalf("the room parked nothing of the browser's update (%+v), so the row's parked edit is not parked", after)
	}
}

// readPointHeavyAuthor is an author carrying more text than a document's anchor marks may hold:
// a mark of theirs is refused by the growth weigh once the operation has changed the write's
// state, which is what abandons it (docs/fork_released_test.go).
func readPointHeavyAuthor() model.Actor {
	return model.Actor{Kind: "session", ID: "s" + strings.Repeat("a", maxAnchorBytes)}
}

// readPointAbandonDrainedParkRow is the row of TestAFreshReadFollowsAnAbandonBeforeAnyAppend
// whose abandon rebuild replays a parked delete of paragraph A and whose next operation edits
// only paragraph B: the stored markdown and the version's token are the base's, which the test
// replays for itself - the read point's state, the parked delete in it, with the write's recorded
// updates applied as the rebuild applies them.
func readPointAbandonDrainedParkRow(t *testing.T) {
	t.Parallel()
	service, artifactID := readPointWarmService(t, readPointProse)
	inserted := "Alpha paragraph " + readPointPredictedInsert + "holds"

	var state []byte
	var version int
	var updates [][]byte
	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := service.JoinWrite(ctx, artifactID); err != nil {
			return fmt.Errorf("open the transaction's write: %w", err)
		}
		write := joinedLiveWrite(ctx, artifactID)
		if write == nil {
			t.Fatal("the transaction holds no write to the document")
		}
		readPointParkedOnTheWrite(t, service, artifactID, "Alpha paragraph holds", write,
			func(txn *crdt.Transaction, run *crdt.YXmlText) { run.Delete(txn, 0, len(readPointPredictedInsert)) })
		// The read point with the parked delete in it: the abandon's replay applies the write's
		// recorded update again as a remote update, which retries that parked work, and this
		// replay applies it the same way.
		state = readPointRoomState(t, service, artifactID)

		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph "+readPointPredictedInsert+"holds")...); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		_, refused := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c-heavy-drained", By: readPointHeavyAuthor()}, "Delta paragraph", nil)
		if !errors.Is(refused, ErrDocumentTooLarge) {
			return fmt.Errorf("the second operation answered %v, want the growth refusal that abandons the write's state", refused)
		}
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds")...); err != nil {
			return fmt.Errorf("the operation after the abandon, over another paragraph: %w", err)
		}
		updates = readPointWriteUpdates(t, ctx, artifactID)
		result, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
		if err != nil {
			return fmt.Errorf("the version: %w", err)
		}
		version = result.Version.Number
		return nil
	}); err != nil {
		t.Fatalf("the write whose second operation abandoned: %v", err)
	}

	markdown, token := readPointRendering(t, readPointReplayOf(t, state, updates))
	readPointHoldsVersion(t, service, artifactID, version, markdown, token)
	if !strings.Contains(markdown, "Bravo paragraph now holds") {
		t.Errorf("the write's version renders\n%s\nwant the operation after the abandon in it", markdown)
	}
	if strings.Contains(markdown, inserted) {
		t.Errorf("the write's version renders\n%s\nwant the text the replay's parked delete took out of it", markdown)
	}
	// What the store holds is not the version's text here, and that is the base's answer: the
	// write's rebuilt fork replayed the parked delete and so dropped the first operation's
	// words from the state it versioned, while the store takes that operation's update at the
	// publish and keeps them.
	waitForLandedAppends(t, service, artifactID)
	stored := storedMarkdown(t, service.store, artifactID)
	if !strings.Contains(stored, "Bravo paragraph now holds") {
		t.Errorf("the stored document renders\n%s\nwant the operation after the abandon in it", stored)
	}
	if !strings.Contains(stored, inserted) {
		t.Errorf("the stored document renders\n%s\nwant the first operation's words in it, as at the base", stored)
	}
	t.Logf("the room renders\n%s", readPointLiveText(t, service, artifactID))
}

// readPointAbandonParkedDependencyRow is the row whose browser edit is still parked through the
// abandon's rebuild - it waits on a clock of the write's client that the first operation never
// reached - and whose operation after that rebuild records an insertion long enough to supply it:
// the joined read after that insertion, and the version, leave it parked, as at the base, whose
// rebuilt fork takes its later operations locally and retries nothing.
func readPointAbandonParkedDependencyRow(t *testing.T) {
	t.Parallel()
	const parked = "[the browser's parked words] "
	service, artifactID := readPointWarmService(t, readPointProse)

	var state []byte
	var version int
	var updates [][]byte
	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := service.JoinWrite(ctx, artifactID); err != nil {
			return fmt.Errorf("open the transaction's write: %w", err)
		}
		write := joinedLiveWrite(ctx, artifactID)
		if write == nil {
			t.Fatal("the transaction holds no write to the document")
		}
		// The browser's edit waits on the write's client at a clock past what its first
		// operation authors, so the abandon's replay of that operation leaves it parked.
		readPointParkedWaitingOn(t, service, artifactID, "Alpha paragraph holds", write, "now and then ",
			func(txn *crdt.Transaction, run *crdt.YXmlText) { run.Insert(txn, 12, parked, nil) })
		state = readPointRoomState(t, service, artifactID)

		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph "+readPointPredictedInsert+"holds")...); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		_, refused := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c-heavy-parked", By: readPointHeavyAuthor()}, "Delta paragraph", nil)
		if !errors.Is(refused, ErrDocumentTooLarge) {
			return fmt.Errorf("the second operation answered %v, want the growth refusal that abandons the write's state", refused)
		}
		// An insertion recorded after the abandon rebuild, long enough to carry the clocks the
		// parked edit waits on where the rebuild left the write authoring as it did.
		if err := readPointApply(ctx, service, artifactID, readPointReplaceOp(
			"Bravo paragraph holds", "Bravo paragraph holds, with a sentence the write inserted after its rebuild,")...); err != nil {
			return fmt.Errorf("the operation after the abandon: %w", err)
		}
		updates = readPointWriteUpdates(t, ctx, artifactID)
		token, err := service.currentToken(ctx, artifactID)
		if err != nil {
			return fmt.Errorf("the joined read after that insertion: %w", err)
		}
		_, want := readPointRendering(t, readPointReplayOf(t, state, updates))
		if token != want {
			t.Errorf("the joined read after the insertion answered the token %q, want the read point's with the write's updates, %q", token, want)
		}
		result, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
		if err != nil {
			return fmt.Errorf("the version: %w", err)
		}
		version = result.Version.Number
		return nil
	}); err != nil {
		t.Fatalf("the write whose parked edit outlived its abandon: %v", err)
	}

	markdown, token := readPointRendering(t, readPointReplayOf(t, state, updates))
	readPointHoldsVersion(t, service, artifactID, version, markdown, token)
	if strings.Contains(markdown, parked) {
		t.Errorf("the write's version renders\n%s\nwant the browser's edit left parked", markdown)
	}
}

// readPointAbandonRotatedClientRow is the row whose abandon replay rotates the write's client ID,
// with a delete parked for the old author's next clock: the operation after the rebuild inserts
// text under the new client, which that delete cannot take, and through the publish the insertion
// survives in the room and in the store, as at the base.
func readPointAbandonRotatedClientRow(t *testing.T) {
	t.Parallel()
	const inserted = ", with a sentence the write inserted after its rebuild,"
	service, artifactID := readPointWarmService(t, readPointProse)

	var opened, authored crdt.ClientID
	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := service.JoinWrite(ctx, artifactID); err != nil {
			return fmt.Errorf("open the transaction's write: %w", err)
		}
		write := joinedLiveWrite(ctx, artifactID)
		if write == nil {
			t.Fatal("the transaction holds no write to the document")
		}
		opened = write.clientID
		// A delete parked for the old author's next clocks: the range runs past what the first
		// operation authors, so nothing the rebuild replays resolves it.
		readPointParkedWaitingOn(t, service, artifactID, "Alpha paragraph holds", write, "now and then ",
			func(txn *crdt.Transaction, run *crdt.YXmlText) { run.Delete(txn, 4, 9) })

		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph "+readPointPredictedInsert+"holds")...); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		_, refused := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c-heavy-rotated", By: readPointHeavyAuthor()}, "Delta paragraph", nil)
		if !errors.Is(refused, ErrDocumentTooLarge) {
			return fmt.Errorf("the second operation answered %v, want the growth refusal that abandons the write's state", refused)
		}
		if err := readPointApply(ctx, service, artifactID, readPointReplaceOp(
			"Bravo paragraph holds", "Bravo paragraph holds"+inserted)...); err != nil {
			return fmt.Errorf("the operation after the abandon: %w", err)
		}
		authored = write.clientID
		_, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
		return err
	}); err != nil {
		t.Fatalf("the write whose abandon replay rotated its client: %v", err)
	}

	if authored == opened {
		t.Errorf("the write still authors as %d after its abandon replay, want the client that replay takes (rebuildFork)", opened)
	}
	live := readPointLiveText(t, service, artifactID)
	if !strings.Contains(live, inserted) {
		t.Errorf("the room renders\n%s\nwant the insertion the write made after its rebuild: the parked delete names the old author's clocks", live)
	}
	waitForLandedAppends(t, service, artifactID)
	if stored := storedMarkdown(t, service.store, artifactID); !strings.Contains(stored, inserted) {
		t.Errorf("the stored document renders\n%s\nwant the insertion the write made after its rebuild", stored)
	}
}
