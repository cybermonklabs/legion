//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A room's update log can hold a commit ygo called no observer for, OnUpdate included: one whose
// observer events ygo could not build (crdt.LoggedUpdate.Unobserved). No call of the room's
// persistence ever takes a class for such a commit, so the room's drain queues none for it and
// fails the room (classifyDrained, errUnobservedCommit), rather than leave a class that keeps the
// room from settling or going idle while ygo answers every later frame of the room 0. The
// failure's eviction ends alice's socket, and no class of the failed room is left for the record
// that replaces it to wait on. In the room that loads from the store in its place, bob's later
// edit is stored, the document settles with it, and the service goes idle.
//
// ygo makes such a commit only when building its observer events panics, which no caller outside
// ygo can make it do: ygo's own test reaches that panic through its internal seam package. So the
// test marks one real commit unobserved where the room's own drain hands it over. It wraps the
// room's classifier (roomRendering.classify), under the room's deliver, so the drain the room's
// update observer runs for alice's keystroke hands classifyDrained that keystroke's logged entry
// with Unobserved set, and every other entry as it is. ygo did call the keystroke's observers, so
// its persistence still hands the update on; the test asserts nothing of that update's store.
//
// Control: classifyDrained without its Unobserved branch queues the keystroke's class, which for a
// commit ygo really left unobserved no store would ever take. The test then fails as soon as the
// drain has delivered the keystroke, at the assertion that the room queued no class at the
// keystroke's position.
func TestARoomFailsAndRecoversWhenItsLogHoldsAnUnobservedCommit(t *testing.T) {
	t.Parallel()
	const unobservedText, laterText = "A paragraph no observer saw.", "A paragraph typed in the reloaded room."
	logs, logger := testLogger(slog.LevelWarn)
	service, artifactID := newTestServiceTo(t, logger)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	server := newTestServer(t, service)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", roomMarkdown(t, service, artifactID))
	// No append and no settlement of the seed is left to run beside the room's failure.
	awaitServiceIdle(t, service, "the seeded room to go idle")

	rendering := service.renderingOf(service.srv.GetDoc(artifactID))
	if rendering == nil || rendering.cursor == nil {
		t.Fatal("alice's room holds no rendering state its load made")
	}
	failing := rendering.cursor
	// The commit position of every class the room instance alice types into queues.
	var queuedMu sync.Mutex
	var queued []uint64
	service.OnClassQueuedForTest(func(room string, cursor *roomCursor, seq uint64, _, _ bool) {
		if room == artifactID && cursor == failing {
			queuedMu.Lock()
			queued = append(queued, seq)
			queuedMu.Unlock()
		}
	})
	testcleanup.Add(t, func() { service.OnClassQueuedForTest(nil) })
	// position and outcome are written before delivered closes and read after it.
	var marked atomic.Bool
	var position uint64
	var outcome drainedOutcome
	delivered := make(chan struct{})
	rendering.deliver.Lock()
	classify := rendering.classify
	rendering.classify = func(logged crdt.LoggedUpdate, seq uint64, changed bool, asks map[string]struct{}) (bool, bool, bool) {
		if !bytes.Contains(logged.Update, []byte(unobservedText)) || !marked.CompareAndSwap(false, true) {
			return classify(logged, seq, changed, asks)
		}
		logged.Unobserved = true
		settles, credited, local := classify(logged, seq, changed, asks)
		position, outcome = seq, drainedOutcome{settles: settles, changed: credited, local: local}
		close(delivered)
		return settles, credited, local
	}
	rendering.deliver.Unlock()
	requireNoClassQueued := func(when string) {
		t.Helper()
		queuedMu.Lock()
		defer queuedMu.Unlock()
		if slices.Contains(queued, position) {
			t.Fatalf("%s, the room has queued a class for the commit marked unobserved, at position %d: no store takes the class of a commit no observer saw, so the room would never settle or go idle", when, position)
		}
	}

	logged := logs.Len()
	if _, err := alice.Send(typeParagraph(alice.Doc, unobservedText)); err != nil {
		t.Fatalf("send alice's keystroke: %v", err)
	}
	testwait.Receive(t, "the room's drain to deliver alice's keystroke marked unobserved", delivered)
	requireNoClassQueued("once the drain delivered the commit")
	if outcome != (drainedOutcome{}) {
		t.Fatalf("the commit marked unobserved was classified %+v, want no settlement, content change or edit of this process owed", outcome)
	}
	want := fmt.Sprintf(`level=WARN msg="dispatch: a document room failed" room=%s error=unobserved_commit`, artifactID)
	if failures := loggedLines(logs.String()[logged:], `msg="dispatch: a document room failed"`); !slices.Equal(failures, []string{want}) {
		t.Fatalf("the room's failures logged %q, want the one the commit marked unobserved fails it with, %q", failures, want)
	}

	awaitRecovered(t, service, artifactID)
	testwait.Receive(t, "the failed room's eviction to end alice's socket", alice.Ended)
	if service.roomFailed(artifactID) {
		t.Fatal("the room's record still carries the failure once its eviction is done")
	}
	if service.hasPendingUpdates(artifactID) || service.hasDurableAppend(artifactID) {
		t.Fatal("the record that replaced the failed room's waits on an update of the failed room")
	}

	// bob's keystroke types a paragraph at the start of the document, which the room integrates
	// whatever of the room's document bob holds by then: the test waits for none of it, since the
	// update ygo's persistence was still handed for alice's keystroke carries no class, so no mark
	// gates it (roomCursor.refusalDropped), and it can reach the store and the room after any read
	// of the room's text the test made.
	bob := connectPeer(t, server.URL, artifactID, "bob")
	if granted, err := bob.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion())); err != nil || granted != "read-write" {
		t.Fatalf("bob's browser was granted %q (%v), want read-write", granted, err)
	}
	if _, err := bob.Send(typeParagraph(bob.Doc, laterText)); err != nil {
		t.Fatalf("send bob's keystroke: %v", err)
	}
	testwait.Until(t, "bob's keystroke to be stored", func() (string, bool) {
		history := storedHistory(t, service.store, artifactID)
		return fmt.Sprintf("%d stored updates, none carrying %q", len(history), laterText), historyCarries(history, laterText)
	})
	testwait.Until(t, "the document to settle with bob's keystroke", func() (string, bool) {
		owed, err := settlementPending(t.Context(), service.store.Pool, artifactID)
		latest := latestVersionMarkdown(t, service, artifactID)
		return fmt.Sprintf("settlement owed=%t (%v), latest version %q", owed, err, latest), err == nil && !owed && strings.Contains(latest, laterText)
	})
	awaitServiceIdle(t, service, "the service to go idle once the document settled")
	requireNoClassQueued("once the service is idle")
}

// A room instance whose drain met a commit ygo logged unobserved holds that commit, which no store
// will, and every later update of the instance can build on it. The drain marks the instance
// before it fails the room (classifyDrained, roomCursor.dropRefused), and the gate refuses every
// run of a marked instance. The failure's eviction hands the classes no persistence call has
// taken yet to the record registered in its place (handOverFailedRoomLocked), and ygo's stranded
// persistence can hand one of them on once that record carries no failure. Such a call finds its
// class there and the instance marked, and stores nothing: the update's text is in no stored row,
// the store's head stays where it was, the call reports the update not stored, and every record
// of the room counts nothing left to append.
//
// The test hands classifyDrained an unobserved entry, as the room's drain does. While the
// failure's eviction is held, it queues the class of a later browser update of the same instance,
// as the rest of that drain does; the later update is made on a peer that holds the unobserved
// commit, so it builds on that commit. Once the eviction has handed the record over, the test
// hands the later update to the room's persistence, as ygo's late call does: a call that starts
// while the room is failed drops the update before the mark is read.
//
// Control: classifyDrained without its dropRefused call stores the later update at the head, an
// update whose predecessor the store never holds. The test then fails at the assertion that no
// stored row carries the later update's text, and at the head's and the report's after it.
func TestAStrandedUpdateOfAnInstanceThatLoggedAnUnobservedCommitIsNotStored(t *testing.T) {
	t.Parallel()
	const unobservedText, laterText = "A paragraph no observer saw.", "A paragraph typed after it."
	ctx := t.Context()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service, _ := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "First.\n")
	settleCurrentGeneration(t, service, artifactID)
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	live := service.srv.GetDoc(artifactID)
	instance := service.instanceOf(live)
	if instance == nil {
		t.Fatal("the resident room lists no instance")
	}
	before := storedHead(t, database, artifactID)

	// The failed room's eviction waits until the later update's class is queued, so the eviction
	// hands that class over as it hands a class the drain queued behind the unobserved commit.
	evicting := make(chan struct{})
	letEviction := make(chan struct{})
	var evictOnce, letOnce sync.Once
	release := func() { letOnce.Do(func() { close(letEviction) }) }
	testcleanup.Add(t, release)
	service.beforeFailedEviction = func(room string) {
		if room != artifactID {
			return
		}
		evictOnce.Do(func() { close(evicting) })
		<-letEviction
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 11, bob)
	testcleanup.Add(t, func() { service.removeConnection(artifactID, 11) })

	unobservedPeer, unobserved := peerEdit(t, live, appendBlocks(t, unobservedText+"\n"))
	_, later := peerEdit(t, unobservedPeer, appendBlocks(t, laterText+"\n"))
	failed := service.room(artifactID)
	// A browser's update names the peer ygo applied it for (creditContentChange).
	browser := &browserOrigin{}
	logged := crdt.LoggedUpdate{Update: unobserved, Origin: browser, Unobserved: true}
	if settles, changed, local := service.classifyDrained(artifactID, instance, logged, 1, true, nil); settles || changed || local {
		t.Fatalf("the unobserved commit was classified settles=%t changed=%t local=%t, want no settlement, content change or edit of this process owed", settles, changed, local)
	}
	if failed.failure() == nil {
		t.Fatal("the unobserved commit did not fail the room, so no eviction hands its record over")
	}
	testwait.Receive(t, "the failed room's eviction to start", evicting)
	credit := service.creditContentChange(artifactID, browser, &instance.hold, nil)
	queued := service.queueUpdateClass(artifactID, later,
		documentUpdateClass{seq: 2, contentChanged: true, durable: true, credit: credit, cursor: &instance.cursor, instance: instance}, false)
	instance.listUnstored(queued)
	release()
	awaitRecovered(t, service, artifactID)
	successor := service.room(artifactID)
	if successor == failed {
		t.Fatal("the failed room's record was kept, so no call is made after a hand-over")
	}
	successor.mu.Lock()
	carried := slices.Contains(successor.updateClasses, queued)
	successor.mu.Unlock()
	if !carried {
		t.Fatal("the record that replaced the failed room's carries no class of the later update, so the late call tests nothing")
	}

	// ygo's late call, after the hand-over: the record it reads carries no failure.
	adapter := &servicePersistenceAdapter{store: service.persistence, service: service}
	stored, err := adapter.StoreUpdateStored(ctx, artifactID, later)
	if err != nil {
		t.Fatalf("the late call of the later update = %v, want it dropped with no error", err)
	}

	if historyCarries(storedHistory(t, database, artifactID), laterText) {
		t.Errorf("a stored row carries %q, an update built on a commit no store holds", laterText)
	}
	if head := storedHead(t, database, artifactID); head != before {
		t.Errorf("the store's head is %d after the late call, want %d: something of the marked instance was stored", head, before)
	}
	if stored {
		t.Error("the late call reported the later update stored")
	}
	credit.state.mu.Lock()
	landed := credit.done
	credit.state.mu.Unlock()
	if !landed {
		t.Error("the later update's credit never landed")
	}
	for _, record := range []struct {
		name  string
		state *roomState
	}{
		{"the failed room's record", failed},
		{"the record that replaced it", successor},
		{"the document's record now", service.room(artifactID)},
	} {
		record.state.mu.Lock()
		pending, appends, inflight := record.state.pendingUpdates, record.state.durableAppends.Load(), len(record.state.inflight)
		record.state.mu.Unlock()
		if pending != 0 || appends != 0 || inflight != 0 {
			t.Errorf("%s counts %d pending updates, %d durable appends and %d in-flight credits, want none", record.name, pending, appends, inflight)
		}
	}
}

// awaitServiceIdle waits until service runs no document work (IdleForTest), asking again while a
// settlement runs or is armed, which IdleForTest answers at once with an error naming it.
func awaitServiceIdle(t *testing.T, service *Service, what string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		err := service.IdleForTest(testwait.Context(t))
		return fmt.Sprint(err), err == nil
	})
}

// A version's capture reads the room at an exact commit position and then drains the room's log
// (captureLiveTextAndAuthors, readPoint). When that drain is the first to meet a commit ygo logged
// unobserved, it marks the instance and fails the room (classifyDrained) after the state was read,
// and that state holds the commit, which no store will. The capture then versions the stored
// document, as it does for an instance marked before its read: the version holds the store's text
// and not the commit's.
//
// The test holds the update observer of a browser's commit before it drains (beforeObserveUpdate),
// so the commit is in the room's state and still in its log. It wraps the room's classifier, as
// TestARoomFailsAndRecoversWhenItsLogHoldsAnUnobservedCommit does, so the entry of that commit
// reaches classifyDrained with Unobserved set, but only from a drain that starts after a read point
// was read (beforeReadPointDrain): an observer's drain that met the entry first hands it over as it
// is, and the test fails as testing nothing. It then names a version (NamedVersion), whose capture
// is that read, and reads the version it wrote.
//
// Control: captureLiveTextAndAuthors without its check of the mark after readPoint versions the
// state the read took. The test then fails at the assertion that the version holds no text of the
// unobserved commit.
func TestAVersionWhoseReadFirstDrainsAnUnobservedCommitHoldsTheStoresText(t *testing.T) {
	t.Parallel()
	const storedText, unobservedText = "A paragraph the store holds.", "A paragraph no observer saw."
	ctx := t.Context()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, storedText+"\n")
	settleCurrentGeneration(t, service, artifactID)
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	live := service.srv.GetDoc(artifactID)
	rendering := service.renderingOf(live)
	if rendering == nil {
		t.Fatal("the resident room holds no rendering state its load made")
	}

	// The browser's commit's update observer waits here, before it drains the room's log.
	held := make(chan struct{})
	proceed := make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	testcleanup.Add(t, release)
	var holding atomic.Bool
	holding.Store(true)
	service.beforeObserveUpdate = func(room string) {
		if room == artifactID && holding.CompareAndSwap(true, false) {
			close(held)
			<-proceed
		}
	}
	// draining is set once a read point has been read and its drain is about to run.
	var draining, marked atomic.Bool
	rendering.deliver.Lock()
	classify := rendering.classify
	rendering.classify = func(logged crdt.LoggedUpdate, seq uint64, changed bool, asks map[string]struct{}) (bool, bool, bool) {
		if draining.Load() && bytes.Contains(logged.Update, []byte(unobservedText)) && marked.CompareAndSwap(false, true) {
			logged.Unobserved = true
		}
		return classify(logged, seq, changed, asks)
	}
	rendering.deliver.Unlock()

	_, update := peerEdit(t, live, appendBlocks(t, unobservedText+"\n"))
	applied := commitAsPeer(live, update)
	testwait.Receive(t, "the browser's commit to reach its update observer", held)
	service.OnReadPointDrainForTest(func(room string) {
		if room == artifactID {
			draining.Store(true)
		}
	})
	testcleanup.Add(t, func() { service.OnReadPointDrainForTest(nil) })
	var result VersionResult
	if err := joinedWrite(service, func(ctx context.Context) error {
		var err error
		result, err = service.NamedVersion(ctx, artifactID, "Named while the room held an unobserved commit", model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatalf("name a version: %v", err)
	}
	if !marked.Load() {
		t.Fatal("no drain that started after a read point delivered the browser's commit, so this tests nothing")
	}

	var markdown string
	if err := service.store.Pool.QueryRow(ctx, `
		select markdown from artifact_versions where artifact_id = $1 and number = $2
	`, artifactID, result.Version.Number).Scan(&markdown); err != nil {
		t.Fatalf("read version %d: %v", result.Version.Number, err)
	}
	if strings.Contains(markdown, unobservedText) {
		t.Errorf("version %d holds %q, a commit no store holds: %q", result.Version.Number, unobservedText, markdown)
	}
	if !strings.Contains(markdown, storedText) {
		t.Errorf("version %d is %q, want the store's text, %q", result.Version.Number, markdown, storedText)
	}
	release()
	if err := testwait.Receive(t, "the browser's commit to finish applying", applied); err != nil {
		t.Fatalf("apply the browser's commit: %v", err)
	}
}
