//go:build testhooks

package docs

import (
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestADroppedUpdateGetsNoReceiptAndItsSocketIsClosedWith4412(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		failed bool
		margin time.Duration
		drop   func(t *testing.T, r *droppedAnswerRoom)
	}{
		{name: "room-failed", failed: true, drop: func(t *testing.T, r *droppedAnswerRoom) {
			r.service.failRoom(r.artifactID, errors.New("test: fail the room before the page's edit"))
			r.requireDropped(t, "An edit of a room that has failed.")
		}},
		{name: "issue-closed-refuses-the-run-whole", drop: func(t *testing.T, r *droppedAnswerRoom) {
			writeIssueClosedAgo(t, r.database, "DOC-1", closeMargin+30*time.Second)
			r.requireDropped(t, "An edit made after the close.")
		}},
		{name: "issue-closed-refuses-an-edit-that-waits-in-part", drop: func(t *testing.T, r *droppedAnswerRoom) {
			const text = "An edit made after the close."
			writeIssueClosedAgo(t, r.database, "DOC-1", closeMargin+30*time.Second)
			r.requireUpdateDropped(t, text, mergedEdits(t, typedParagraph(t, text), waitingPart()))
			if rows := storedRowsOf(t, r.database, r.artifactID, waitingPartClient); rows != 0 {
				t.Fatalf("%d stored updates carry the part of the dropped edit that waits", rows)
			}
		}},
		{name: "past-the-close-cut", margin: closeCutTestMargin, drop: func(t *testing.T, r *droppedAnswerRoom) {
			const inTime, afterTheClose = "typed in time", "typed after the close"
			queued := queueAKeystrokeEachSideOfTheClose(t, r.database, r.service, r.artifactID, "", closeCutTestMargin, func(_, text string) {
				sendUpdate(t, r.page, r.artifactID, typedParagraph(t, text))
			})
			if through, _, _ := r.service.roomBatchThrough(r.artifactID, queued[0], false); through != queued[1].seq {
				t.Fatalf("the batch of the first keystroke runs through position %d, not the second keystroke's %d: the two are not one run the close cuts", through, queued[1].seq)
			}
			r.service.hooks.releasePersistenceHold(r.artifactID)
			testwait.Receive(t, "the close for the room's closed issue to start", r.refusing)
			if !historyCarries(storedHistory(t, r.service.store, r.artifactID), inTime) {
				t.Fatal("no stored update carries the keystroke the room took in time")
			}
			r.requireUnstored(t, afterTheClose)
		}},
		{name: "append-failed", failed: true, drop: func(t *testing.T, r *droppedAnswerRoom) {
			failDocumentCommits(t, r.database, r.artifactID)
			r.requireDropped(t, "An edit whose append fails.")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newDroppedAnswerRoom(t, row.margin)
			row.drop(t, r)
			r.requireTheClose(t, row.failed)
		})
	}
}

type droppedAnswerRoom struct {
	service            *Service
	database           *store.Store
	artifactID         string
	page               *gws.Conn
	answers            *answerWatch
	evicting, refusing chan struct{}
	release            func()
}

func newDroppedAnswerRoom(t *testing.T, margin time.Duration) *droppedAnswerRoom {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newHeldAppendsServiceWithCloseMargin(t, database, margin)
	r := &droppedAnswerRoom{
		service:    service,
		database:   database,
		artifactID: artifactID,
		evicting:   make(chan struct{}),
		refusing:   make(chan struct{}),
	}
	let := make(chan struct{})
	var released, evicted, refused sync.Once
	r.release = func() { released.Do(func() { close(let) }) }
	testcleanup.Add(t, r.release)
	service.beforeFailedEviction = func(room string) {
		if room == artifactID {
			evicted.Do(func() { close(r.evicting) })
			<-let
		}
	}
	service.beforeRefusedAppendClose = func(room string) {
		if room == artifactID {
			refused.Do(func() { close(r.refusing) })
			<-let
		}
	}
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	r.page = mustDialPage(t, server.URL, artifactID, page(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()))
	if !tokenWritable(t, r.page, artifactID, strconv.Itoa(pmdoc.SchemaVersion())) {
		t.Fatal("the room answered the page's token read-only")
	}
	if !probeWritable(t, r.page, artifactID) {
		t.Fatal("the room answered the page's probe 0: the page's socket is read-only, so a 0 for its edit would not be the drop's")
	}
	waitForLandedAppends(t, service, artifactID)
	r.answers = watchAnswers(r.page)
	return r
}

func (r *droppedAnswerRoom) requireDropped(t *testing.T, text string) {
	t.Helper()
	r.requireUpdateDropped(t, text, typedParagraph(t, text))
}

func (r *droppedAnswerRoom) requireUpdateDropped(t *testing.T, text string, update []byte) {
	t.Helper()
	sendUpdate(t, r.page, r.artifactID, update)
	r.answers.pingAnsweredFirst(t, r.page, r.artifactID, "the page's Ping is answered after its dropped edit",
		fmt.Sprintf("no SyncStatus 1: the room answered the dropped edit %q 1", text))
	r.requireUnstored(t, text)
}

func (r *droppedAnswerRoom) requireUnstored(t *testing.T, text string) {
	t.Helper()
	if historyCarries(storedHistory(t, r.service.store, r.artifactID), text) {
		t.Fatalf("a stored update carries the edit %q, which the room dropped", text)
	}
}

func (r *droppedAnswerRoom) requireTheClose(t *testing.T, failed bool) {
	t.Helper()
	started, other, what := r.refusing, r.evicting, "the close for the room's closed issue"
	if failed {
		started, other, what = r.evicting, r.refusing, "the failed room's eviction"
	}
	testwait.Receive(t, what+" to start", started)
	select {
	case <-other:
		t.Errorf("both the failed room's eviction and the close for the room's closed issue started, want only %s", what)
	default:
	}
	r.release()
	r.answers.requireClosedWithNoReceipt(t, "the page's socket", contracts.DocumentAdmissionRevokedCloseCode)
}
