package docs

import (
	"bytes"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
	// update ygo's persistence was still handed for alice's keystroke can reach the store and the
	// room after any read of the room's text the test made.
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

// awaitServiceIdle waits until service runs no document work (IdleForTest), asking again while a
// settlement runs or is armed, which IdleForTest answers at once with an error naming it.
func awaitServiceIdle(t *testing.T, service *Service, what string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		err := service.IdleForTest(testwait.Context(t))
		return fmt.Sprint(err), err == nil
	})
}
