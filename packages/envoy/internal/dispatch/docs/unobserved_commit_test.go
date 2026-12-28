//go:build testhooks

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

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARoomFailsAndRecoversWhenItsLogHoldsAnUnobservedCommit(t *testing.T) {
	t.Parallel()
	const unobservedText, laterText = "A paragraph no observer saw.", "A paragraph typed in the reloaded room."
	logs, logger := testLogger(slog.LevelWarn)
	service, artifactID := newTestServiceTo(t, logger)
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	server := newTestServer(t, service)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", roomMarkdown(t, service, artifactID))
	awaitServiceIdle(t, service, "the seeded room to go idle")

	rendering := service.renderingOf(service.srv.GetDoc(artifactID))
	if rendering == nil || rendering.cursor == nil {
		t.Fatal("alice's room holds no rendering state its load made")
	}
	failing := rendering.cursor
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

func awaitServiceIdle(t *testing.T, service *Service, what string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		err := service.IdleForTest(testwait.Context(t))
		return fmt.Sprint(err), err == nil
	})
}
