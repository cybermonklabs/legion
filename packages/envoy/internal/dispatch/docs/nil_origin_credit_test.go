package docs

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	nilOriginParagraph = "Paragraph 0 opens"
	nilOriginWord      = "enough"
)

type nilOriginCommit struct {
	origin       string
	classes      int
	changed      bool
	durable      bool
	credited     bool
	creditSeq    uint64
	authors      []string
	lastActor    string
	roomCredited bool
	roomAuthors  []string
	after        creditState
}

func (c nilOriginCommit) String() string {
	credit := "credit=none"
	if c.credited {
		credit = fmt.Sprintf("credit=#%d authors=%v lastActor=%s", c.creditSeq, c.authors, c.lastActor)
	}
	roomCredit := "roomCredit=none"
	if c.roomCredited {
		roomCredit = fmt.Sprintf("roomCredit=authors=%v", c.roomAuthors)
	}
	return fmt.Sprintf("origin=%s classes=%d changed=%t durable=%t %s %s | room after: %s",
		c.origin, c.classes, c.changed, c.durable, credit, roomCredit, c.after)
}

type creditState struct {
	connected []string
	creditSeq uint64
	inflight  []string
	lastActor string
	unsettled bool
	asks      int
}

func (s creditState) String() string {
	return fmt.Sprintf("connected=%v creditSeq=%d inflight=%v lastActor=%s unsettled=%t askAuthors=%d",
		s.connected, s.creditSeq, s.inflight, s.lastActor, s.unsettled, s.asks)
}

func readCreditState(service *Service, room string) creditState {
	state := service.lockExistingState(room)
	if state == nil {
		return creditState{lastActor: "none"}
	}
	defer service.unlockState(room, state)
	snapshot := creditState{
		creditSeq: state.creditSeq.Load(),
		lastActor: describeActor(state.lastActor),
		unsettled: state.unsettled,
		asks:      len(state.askAuthors),
	}
	for _, actor := range state.connected {
		snapshot.connected = append(snapshot.connected, actorKey(actor))
	}
	slices.Sort(snapshot.connected)
	for seq, record := range state.inflight {
		snapshot.inflight = append(snapshot.inflight, fmt.Sprintf("#%d authors=%v lastActor=%s consumed=%t",
			seq, sortedActorKeys(record.authors), describeActor(record.lastActor), record.consumed))
	}
	slices.Sort(snapshot.inflight)
	return snapshot
}

func sortedActorKeys(authors map[string]model.Actor) []string {
	keys := make([]string, 0, len(authors))
	for key := range authors {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func actorKeysOf(actors []model.Actor) []string {
	keys := make([]string, 0, len(actors))
	for _, actor := range actors {
		keys = append(keys, actorKey(actor))
	}
	slices.Sort(keys)
	return keys
}

func describeActor(actor *model.Actor) string {
	if actor == nil {
		return "none"
	}
	return actorKey(*actor)
}

func describeOrigin(origin any) string {
	switch typed := origin.(type) {
	case nil:
		return "nil"
	case string:
		return fmt.Sprintf("%q", typed)
	case *liveWriteOrigin:
		return "live write"
	case *identityClosureOrigin:
		return "identity repair"
	default:
		return fmt.Sprintf("%T", origin)
	}
}

type nilOriginWatch struct {
	service *Service
	room    string

	mu   sync.Mutex
	seen []nilOriginCommit
}

func watchNilOriginCredits(t *testing.T, service *Service, artifactID string) *nilOriginWatch {
	t.Helper()
	watch := &nilOriginWatch{service: service, room: artifactID}
	load := service.srv.OnLoadDocument
	service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		if err := load(ctx, room, doc); err != nil {
			return err
		}
		if room != artifactID {
			return nil
		}
		doc.OnUpdate(func(update []byte, origin any) { watch.record(update, origin) })
		return nil
	}
	return watch
}

func (w *nilOriginWatch) record(update []byte, origin any) {
	commit := nilOriginCommit{origin: describeOrigin(origin), lastActor: "none"}
	if state := w.service.lockExistingState(w.room); state != nil {
		for _, class := range state.updateClasses {
			if !bytes.Equal(class.update, update) {
				continue
			}
			commit.classes++
			commit.changed, commit.durable = class.contentChanged, class.durable
			if class.credit != nil {
				commit.credited = true
				commit.creditSeq = class.credit.record.seq
				commit.authors = sortedActorKeys(class.credit.record.authors)
				commit.lastActor = describeActor(class.credit.record.lastActor)
			}
			if class.roomCredit != nil {
				commit.roomCredited = true
				commit.roomAuthors = sortedActorKeys(class.roomCredit.record.authors)
			}
		}
		w.service.unlockState(w.room, state)
	}
	commit.after = readCreditState(w.service, w.room)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seen = append(w.seen, commit)
}

func (w *nilOriginWatch) mark() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.seen)
}

func (w *nilOriginWatch) since(mark int) []nilOriginCommit {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.seen[mark:])
}

func loggedSince(sh *renderShadow, m renderMeasure) []*shadowUpdate {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	var all []*shadowUpdate
	for _, room := range sh.rooms {
		all = append(all, room.updates...)
	}
	return slices.Clone(all[m.updates:])
}

func reportLogged(t *testing.T, logged []*shadowUpdate, seen []nilOriginCommit) {
	t.Helper()
	t.Logf("the room logged %d update(s)", len(logged))
	for index, update := range logged {
		t.Logf("  logged %d: origin=%s observed=%d classes=%d classified changed=%t, the shadow's own render says changed=%t",
			index, describeOrigin(update.origin), update.observed, update.classes, update.class, update.changed)
	}
	for index, commit := range seen {
		t.Logf("  commit %d: %s", index, commit)
	}
	if len(logged) != len(seen) {
		t.Errorf("the room logged %d updates and the service's observer ran for %d", len(logged), len(seen))
	}
}

func paragraphLine(t *testing.T, markdown, prefix string) string {
	t.Helper()
	for line := range strings.SplitSeq(markdown, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	t.Fatalf("the rendering holds no line starting %q", prefix)
	return ""
}

// TestRenderReuseANilOriginCommitCreditsNoOne holds that a commit no one made - one ygo makes for
// the room itself, with no origin - credits no browser. It holds on both paths: where the room's
// observer classifies the commit as a content change, and where it classifies it as no change.
func TestRenderReuseANilOriginCommitCreditsNoOne(t *testing.T) {
	t.Parallel()
	t.Run("the browser's delete of a bold run it never saw", testADeleteThatDanglesABoldRun)
	t.Run("a nil-origin commit that changes the text", testANilOriginCommitThatChangesTheText)
	t.Run("a nil-origin commit an open write's shadow counts as changed", testANilOriginCommitAnOpenWritesShadowMeasures)
}

func testADeleteThatDanglesABoldRun(t *testing.T) {
	service, artifactID, sh := newRenderReuseService(t)
	watch := watchNilOriginCredits(t, service, artifactID)

	browsers := []model.Actor{reuseAlice, reuseBob}
	sent := map[string]bool{}
	deleter := newRoomPeer(t, service, artifactID, 1, browsers[0], sent)
	newRoomPeer(t, service, artifactID, 2, browsers[1], sent)
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the browsers loaded no room")
	}

	bolder := newRoomPeer(t, service, artifactID, 99, model.Actor{Kind: "user", ID: "mallory"}, nil)
	service.removeConnection(artifactID, 99)
	bolded := bolder.text(nilOriginParagraph)
	boldAt := strings.Index(bolded.ToString(), nilOriginWord)
	if boldAt < 0 {
		t.Fatalf("the paragraph %q holds no %q to bold", nilOriginParagraph, nilOriginWord)
	}
	bolder.send(func(txn *crdt.Transaction) {
		bolded.Format(txn, boldAt, len(nilOriginWord), crdt.Attributes{"strong": map[string]any{}})
	})
	waitForLandedAppends(t, service, artifactID)
	boldLine := paragraphLine(t, roomMarkdown(t, service, artifactID), nilOriginParagraph)
	if !strings.Contains(boldLine, "**"+nilOriginWord+"**") {
		t.Fatalf("the room's paragraph reads %q, which holds no bold %q", boldLine, nilOriginWord)
	}
	t.Logf("the room's paragraph before the delete: %q", boldLine)

	deleted := deleter.text(nilOriginParagraph)
	if at := strings.Index(deleted.ToString(), nilOriginWord); at != boldAt {
		t.Fatalf("the deleting browser holds %q at %d, the bold run stands at %d", nilOriginWord, at, boldAt)
	}
	var peerCommits [][]byte
	var peerOrigins []string
	deleter.doc.OnUpdate(func(update []byte, origin any) {
		peerCommits = append(peerCommits, bytes.Clone(update))
		peerOrigins = append(peerOrigins, describeOrigin(origin))
	})
	deleter.doc.Transact(func(txn *crdt.Transaction) { deleted.Delete(txn, boldAt, len(nilOriginWord)) })
	if len(peerCommits) == 0 {
		t.Fatal("the browser's delete committed nothing")
	}
	t.Logf("the browser's own document committed %d update(s) for its delete, origins %v", len(peerCommits), peerOrigins)

	before := readCreditState(service, artifactID)
	beforePending := pendingAuthorRows(t, service.store, artifactID)
	t.Logf("before the browser's update, the room: %s", before)
	t.Logf("before the browser's update, the durable pending authors: %v", actorKeysOf(beforePending))

	m := sh.measure()
	mark := watch.mark()
	if err := crdt.ApplyUpdateV1(room, peerCommits[0], "peer"); err != nil {
		t.Fatalf("apply the browser's update to the room: %v", err)
	}
	logged, seen := loggedSince(sh, m), watch.since(mark)
	reportLogged(t, logged, seen)
	if len(logged) != 2 || len(seen) != 2 {
		t.Fatalf("the browser's delete left %d logged update(s) and %d observed commit(s), want two of each: the browser's own and ygo's cleanup of the markers it left covering nothing (reearth/ygo #284)",
			len(logged), len(seen))
	}

	browserCommit := seen[0]
	want := actorKeysOf(browsers)
	if browserCommit.origin != `"peer"` {
		t.Errorf("the first logged update's origin is %s, want the browser's", browserCommit.origin)
	}
	if !browserCommit.changed {
		t.Error("the browser's own delete was classified as changing nothing")
	}
	if !browserCommit.credited || !slices.Equal(browserCommit.authors, want) {
		t.Errorf("the browser's update credited %v (credited=%t), want the connected browsers %v",
			browserCommit.authors, browserCommit.credited, want)
	}

	cleanup := seen[1]
	if cleanup.origin != "nil" {
		t.Errorf("the second logged update has origin %s, want the cleanup's nil: nothing else commits on the room here", cleanup.origin)
	}
	if cleanup.classes != 1 {
		t.Errorf("the room recorded %d classes for the cleanup, want one: with none, what it was classified as says nothing", cleanup.classes)
	} else if cleanup.changed {
		t.Error("the cleanup was classified as a content change: it deletes the formatting markers the delete left covering no text, which no rendering carries")
	}

	waitForLandedAppends(t, service, artifactID)
	after := readCreditState(service, artifactID)
	afterPending := pendingAuthorRows(t, service.store, artifactID)
	t.Logf("after the browser's update, the room: %s", after)
	t.Logf("after the browser's update, the durable pending authors: %v", actorKeysOf(afterPending))
	wantPending := append(actorKeysOf(beforePending), want...)
	slices.Sort(wantPending)
	if got := actorKeysOf(afterPending); !slices.Equal(got, wantPending) {
		t.Errorf("the durable pending authors are %v, want %v: the browser's own update owes its connected browsers and nothing else does",
			got, wantPending)
	}

	sh.check(t)
	shadowHoldsTheRoom(t, sh, room, service.renderingOf(room), "the browser's delete and ygo's cleanup of it")
	line := paragraphLine(t, roomMarkdown(t, service, artifactID), nilOriginParagraph)
	t.Logf("the room's paragraph after the delete: %q", line)
	if strings.Contains(line, nilOriginWord) || strings.Contains(line, "**") {
		t.Errorf("the room's paragraph reads %q: the deleted bold run is still there", line)
	}
}

func testANilOriginCommitThatChangesTheText(t *testing.T) {
	service, artifactID, sh := newRenderReuseService(t)
	watch := watchNilOriginCredits(t, service, artifactID)

	alice := newRoomPeer(t, service, artifactID, 1, reuseAlice, nil)
	typed := alice.text(nilOriginParagraph)
	alice.send(func(txn *crdt.Transaction) { typed.Insert(txn, typed.Len(), " and typed.", nil) })
	waitForLandedAppends(t, service, artifactID)
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the browser loaded no room")
	}
	newRoomPeer(t, service, artifactID, 2, reuseBob, nil)

	before := readCreditState(service, artifactID)
	beforePending := pendingAuthorRows(t, service.store, artifactID)
	t.Logf("before the nil-origin commit, the room: %s", before)
	t.Logf("before the nil-origin commit, the durable pending authors: %v", actorKeysOf(beforePending))
	if before.lastActor != actorKey(reuseAlice) {
		t.Fatalf("the room's latest edit source is %s, want the browser that typed alone, %s", before.lastActor, actorKey(reuseAlice))
	}

	m := sh.measure()
	mark := watch.mark()
	writeInRoom(t, service, artifactID, "the cleanup ygo commits", noOrigin, func(fragment *crdt.YXmlFragment) func(*crdt.Transaction) {
		text := xmlTextWithPrefix(t, fragment, nilOriginParagraph)
		at := text.Len()
		return func(txn *crdt.Transaction) { text.Insert(txn, at, " Cleaned up.", nil) }
	})
	logged, seen := loggedSince(sh, m), watch.since(mark)
	reportLogged(t, logged, seen)
	if len(seen) != 1 || len(logged) != 1 {
		t.Fatalf("the nil-origin transaction left %d logged update(s) and %d observed commit(s), want one of each", len(logged), len(seen))
	}
	commit := seen[0]
	if commit.origin != "nil" || describeOrigin(logged[0].origin) != "nil" {
		t.Fatalf("the commit's origin is %s (the room logged %s), want nil: the transaction named no origin at all",
			commit.origin, describeOrigin(logged[0].origin))
	}
	if !commit.changed {
		t.Fatal("the room did not classify the nil-origin commit, which writes text, as a content change, so this test no longer reaches the credit path")
	}
	if commit.credited {
		t.Errorf("the nil-origin commit credited %v: ygo's own cleanup transaction is nobody's edit (reearth/ygo #284)", commit.authors)
	}
	after := commit.after
	if after.creditSeq != before.creditSeq {
		t.Errorf("the nil-origin commit took in-flight credit #%d, the room stood at #%d", after.creditSeq, before.creditSeq)
	}
	if !slices.Equal(after.inflight, before.inflight) {
		t.Errorf("the room's in-flight credits are %v, were %v", after.inflight, before.inflight)
	}
	if after.lastActor != before.lastActor {
		t.Errorf("the nil-origin commit left the room's latest edit source %s, want %s unchanged", after.lastActor, before.lastActor)
	}
	if after.asks != before.asks {
		t.Errorf("the nil-origin commit left %d ask-block authors, were %d", after.asks, before.asks)
	}

	waitForLandedAppends(t, service, artifactID)
	afterPending := pendingAuthorRows(t, service.store, artifactID)
	t.Logf("after the nil-origin commit, the room: %s", readCreditState(service, artifactID))
	t.Logf("after the nil-origin commit, the durable pending authors: %v", actorKeysOf(afterPending))
	if !slices.Equal(actorKeysOf(afterPending), actorKeysOf(beforePending)) {
		t.Errorf("the durable pending authors moved from %v to %v: the nil-origin commit owes no one",
			actorKeysOf(beforePending), actorKeysOf(afterPending))
	}

	alice.send(func(txn *crdt.Transaction) { typed.Insert(txn, typed.Len(), "!", nil) })
	waitForLandedAppends(t, service, artifactID)
	sh.check(t)
	shadowHoldsTheRoom(t, sh, room, service.renderingOf(room), "the nil-origin commit and the keystroke after it")
}

func testANilOriginCommitAnOpenWritesShadowMeasures(t *testing.T) {
	service, artifactID, sh := newRenderReuseService(t)
	watch := watchNilOriginCredits(t, service, artifactID)

	bob := newRoomPeer(t, service, artifactID, 2, reuseBob, nil)
	typed := bob.text(nilOriginParagraph)
	bob.send(func(txn *crdt.Transaction) { typed.Insert(txn, typed.Len(), " and typed.", nil) })
	waitForLandedAppends(t, service, artifactID)
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the browser loaded no room")
	}

	state := service.lockState(artifactID)
	state.liveWriter = &liveWrite{}
	service.unlockState(artifactID, state)
	defer func() {
		state := service.lockState(artifactID)
		state.liveWriter = nil
		service.unlockState(artifactID, state)
	}()

	m := sh.measure()
	mark := watch.mark()
	const cleaned = " Cleaned up."
	writeInRoom(t, service, artifactID, "the cleanup ygo commits under an open write", noOrigin, func(fragment *crdt.YXmlFragment) func(*crdt.Transaction) {
		text := xmlTextWithPrefix(t, fragment, nilOriginParagraph)
		at := text.Len()
		return func(txn *crdt.Transaction) {
			text.Insert(txn, at, cleaned, nil)
			text.Delete(txn, at, len(cleaned))
		}
	})
	logged, seen := loggedSince(sh, m), watch.since(mark)
	reportLogged(t, logged, seen)
	if len(seen) != 1 || len(logged) != 1 {
		t.Fatalf("the nil-origin transaction left %d logged update(s) and %d observed commit(s), want one of each", len(logged), len(seen))
	}
	commit := seen[0]
	if commit.origin != "nil" || describeOrigin(logged[0].origin) != "nil" {
		t.Fatalf("the commit's origin is %s (the room logged %s), want nil: the transaction named no origin at all",
			commit.origin, describeOrigin(logged[0].origin))
	}
	if commit.changed {
		t.Fatal("the room classified the nil-origin commit as a content change, so this test no longer reaches the shadow's credit (unchangedCredit)")
	}
	if commit.roomCredited {
		t.Errorf("the nil-origin commit carries %v for the open write's shadow: ygo's own cleanup transaction is nobody's edit (reearth/ygo #284)",
			commit.roomAuthors)
	}
	waitForLandedAppends(t, service, artifactID)

	sh.check(t)
	shadowHoldsTheRoom(t, sh, room, service.renderingOf(room), "the nil-origin commit under an open write")
}
