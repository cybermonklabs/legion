//go:build testhooks

package docs

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheFirstEditsOfTwoPagesSettleAStoredDocumentOnce(t *testing.T) {
	t.Parallel()
	stored, url := serveStored(t, storeTwoPlaces(t, newOnePlaceService(t)))
	var settlements atomic.Int32
	stored.service.afterSettleRead = func(string) { settlements.Add(1) }
	alice := connectWithScope(t, url, stored.artifactID, "alice", "read-write", twoPlacesText)
	bob := connectWithScope(t, url, stored.artifactID, "bob", "read-write", twoPlacesText)
	editOnPage(t, alice, changeWords(3, "Other.", "Other, by Alice."))
	editOnPage(t, bob, changeWords(4, "Tail.", "Tail, by Bob."))
	for name, page := range map[string]*docstest.Peer{"alice": alice, "bob": bob} {
		if err := page.AwaitText(t, peerMarkdown, "A blue sky.\n\nIntro.\n\nA blue sky.\n\nOther, by Alice.\n\nTail, by Bob.\n"); err != nil {
			t.Fatalf("the page of %s: %v", name, err)
		}
	}
	stored.requireDrawn(t, "after both first edits", "A blue sky. | Intro. | A [blue] sky. | Other, by Alice. | Tail, by Bob.")
	if ran := settlements.Load(); ran != 1 {
		t.Errorf("the two first edits ran %d settlements, want one", ran)
	}
}

const twoPlacesTyped = "A blue sky.\n\nIntro.\n\nA blue sky.\n\nOther.\n\nTail, typed.\n"

func TestAPagesFirstEditLandsWhereTheItemLimitRefusesTheSettlementBeforeIt(t *testing.T) {
	t.Parallel()
	stored, url := serveStored(t, storeTwoPlaces(t, newOnePlaceService(t)))
	limit := stored.service.roomItemLimit
	stored.service.roomItemLimit = 1
	var settlements atomic.Int32
	stored.service.afterSettleRead = func(string) { settlements.Add(1) }
	reader := connectWithScope(t, url, stored.artifactID, "bob", "read-write", twoPlacesText)
	writer := connectWithScope(t, url, stored.artifactID, "alice", "read-write", twoPlacesText)
	editOnPage(t, writer, changeWords(4, "Tail.", "Tail, typed."))
	if err := reader.AwaitText(t, peerMarkdown, twoPlacesTyped); err != nil {
		t.Fatalf("the other page: %v", err)
	}
	if ran := settlements.Load(); ran != 1 {
		t.Fatalf("the first edit ran %d settlements, want the one that the item limit refuses", ran)
	}
	stored.requireDrawn(t, "after the refused settlement", "A [blue] sky. | Intro. | A [blue] sky. | Other. | Tail, typed.")
	waitForLandedAppends(t, stored.service, stored.artifactID)
	stored.service.roomItemLimit = limit
	stored.settle(t)
	stored.require(t, onePlaceWant{drawn: "A blue sky. | Intro. | A [blue] sky. | Other. | Tail, typed.", quote: "blue"})
}

func TestAPageBringsItsFirstEditBackWhereTheRoomFailsInTheSettlementBeforeIt(t *testing.T) {
	t.Parallel()
	stored, url := serveStored(t, storeTwoPlaces(t, newOnePlaceService(t)))
	failed := make(chan struct{})
	stored.service.afterSettleRead = onFirst(stored.artifactID, func() {
		stored.service.failRoom(stored.artifactID, errors.New("test: fail the room in the settlement before the page's edit"))
		close(failed)
	})
	page := connectWithScope(t, url, stored.artifactID, "alice", "read-write", twoPlacesText)
	editOnPage(t, page, changeWords(4, "Tail.", "Tail, typed."))
	testwait.Receive(t, "the room to fail in the settlement before the page's edit", failed)
	page.Close()
	waitFor(t, time.Minute, "the failed room to go", func() bool { return !stored.service.roomFailed(stored.artifactID) })
	back := connectWithScope(t, url, stored.artifactID, "alice", "read-write", twoPlacesText)
	if err := back.Write(ygsync.EncodeUpdate(crdt.EncodeStateAsUpdateV1(page.Doc, nil))); err != nil {
		t.Fatalf("send the page's document again: %v", err)
	}
	waitFor(t, time.Minute, "the typed words to reach the new room", func() bool {
		return strings.Contains(drawPlaces(liveTree(t, stored.service, stored.artifactID), "", ""), "Tail, typed.")
	})
	stored.requireDrawn(t, "after the page came back", "A blue sky. | Intro. | A [blue] sky. | Other. | Tail, typed.")
	stored.settle(t)
	stored.require(t, onePlaceWant{drawn: "A blue sky. | Intro. | A [blue] sky. | Other. | Tail, typed.", quote: "blue"})
}

func TestTheFirstEditOfADocumentWithOnePlaceRunsNoSettlement(t *testing.T) {
	t.Parallel()
	first := newOnePlaceService(t)
	d := newOnePlaceDocument(t, first, onePlaceText, "blue sky", onePlaceComments...)
	d.peerEdits(t, func(t *testing.T, tree *pmdoc.Node) {
		for _, run := range takeRuns(t, onePlaceTextblocks(tree)[1], "blue") {
			run.Marks = append(run.Marks, pmdoc.Mark{Type: "strong"})
		}
	})
	d.settle(t)
	stored, url := serveStored(t, d)
	var settlements atomic.Int32
	stored.service.afterSettleRead = func(string) { settlements.Add(1) }
	page := connectWithScope(t, url, d.artifactID, "alice", "read-write", "Intro.\n\nA **blue** sky.\n\nOther.\n\nTail.\n")
	editOnPage(t, page, changeWords(3, "Tail.", "Tail, typed."))
	waitFor(t, time.Minute, "the typed words to reach the room", func() bool {
		return strings.Contains(drawPlaces(liveTree(t, stored.service, d.artifactID), "", ""), "Tail, typed.")
	})
	if ran := settlements.Load(); ran != 0 {
		t.Errorf("the first edit ran %d settlements, want none", ran)
	}
}

func holdFromPage(t *testing.T, d *onePlaceDocument, edit func()) (release func()) {
	t.Helper()
	release = holdIssue(t, d.service.store, d.issue(t))
	edit()
	waitFor(t, time.Minute, "the page's settlement to wait in memory, with the issue's holder on the only connection in use", func() bool {
		inLine, inMemory := d.service.store.Pool.WritersWaitingForTest()
		return inLine == 0 && inMemory == 1 && d.service.store.Pool.Stat().AcquiredConns() == 1
	})
	return release
}

func (d *onePlaceDocument) issue(t *testing.T) string {
	t.Helper()
	var issue string
	if err := d.service.store.Pool.QueryRow(testwait.Context(t), `select issue_key from artifacts where id = $1`, d.artifactID).Scan(&issue); err != nil {
		t.Fatalf("read the document's issue: %v", err)
	}
	return issue
}

func settleForTheClose(t *testing.T, d *onePlaceDocument) <-chan error {
	t.Helper()
	pages, issue := waitingSettlement(d.service, d.artifactID), d.issue(t)
	if _, err := d.service.store.Pool.Exec(testwait.Context(t), `insert into doc_settlements_pending (artifact_id) values ($1) on conflict do nothing`, d.artifactID); err != nil {
		t.Fatalf("store that the document owes a settlement: %v", err)
	}
	d.service.issueSettleBudget = time.Minute
	settled := make(chan error, 1)
	go func() { settled <- d.service.SettleIssueDocuments(testwait.Context(t), issue) }()
	waitFor(t, time.Minute, "the close's settlement to take the place of the page's", func() bool {
		waiting := waitingSettlement(d.service, d.artifactID)
		return waiting != nil && waiting != pages
	})
	return settled
}

func TestAPagesFirstEditWaitsForTheSettlementThatPlacesTheMarks(t *testing.T) {
	t.Parallel()
	first := newOnePlaceService(t)
	settleAside := func(d *onePlaceDocument) <-chan error {
		settled := make(chan error, 1)
		go func() {
			settleNow(d.service, d.artifactID)
			settled <- nil
		}()
		return settled
	}
	landed := func(t *testing.T, d *onePlaceDocument) bool {
		return len(onePlaceTextblocks(liveTree(t, d.service, d.artifactID))) == 4
	}
	for _, row := range []struct {
		name string
		edit func(t *testing.T, d *onePlaceDocument, url string, deleteOriginal func())
	}{
		{"the last settlement of the document was stopped a moment ago", func(t *testing.T, d *onePlaceDocument, _ string, deleteOriginal func()) {
			if _, err := d.service.store.Pool.Exec(context.Background(), `
				insert into doc_settlements_pending (artifact_id, stops, retry_at) values ($1, 1, now() + interval '1 hour')
			`, d.artifactID); err != nil {
				t.Fatalf("store that the document's settlement was stopped: %v", err)
			}
			deleteOriginal()
		}},
		{"another settlement of the document runs", func(t *testing.T, d *onePlaceDocument, _ string, deleteOriginal func()) {
			reading, goOn := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(goOn) })
			testcleanup.Add(t, release)
			d.service.afterSettleRead = onFirst(d.artifactID, func() {
				close(reading)
				<-goOn
			})
			settled := settleAside(d)
			testwait.Receive(t, "the other settlement to read the document", reading)
			deleteOriginal()
			waitFor(t, time.Minute, "the edit to wait for a settlement, or to land", func() bool {
				return waitingSettlement(d.service, d.artifactID) != nil || landed(t, d)
			})
			release()
			testwait.Receive(t, "the other settlement to end", settled)
		}},
		{"the settlement of a timer comes while the page's own waits", func(t *testing.T, d *onePlaceDocument, url string, deleteOriginal func()) {
			release := holdFromPage(t, d, deleteOriginal)
			connectWithScope(t, url, d.artifactID, "carol", "read-write", twoPlacesText)
			settled := settleAside(d)
			waitFor(t, time.Minute, "the timer's settlement to leave, or the edit to land", func() bool { return len(settled) > 0 || landed(t, d) })
			release()
			testwait.Receive(t, "the timer's settlement to end", settled)
		}},
		{"the document is due again while the page's settlement waits", func(t *testing.T, d *onePlaceDocument, _ string, deleteOriginal func()) {
			release := holdFromPage(t, d, deleteOriginal)
			d.service.scheduleSettle(d.artifactID)
			release()
		}},
		{"the settlement of the issue's close takes the place of the page's own", func(t *testing.T, d *onePlaceDocument, _ string, deleteOriginal func()) {
			awaits := make(chan struct{})
			d.service.awaitingSettlement = onFirst(d.artifactID, func() { close(awaits) })
			release := holdFromPage(t, d, deleteOriginal)
			settled := settleForTheClose(t, d)
			waitFor(t, time.Minute, "the edit to wait for the close's settlement, or to land", func() bool {
				select {
				case <-awaits:
					return true
				default:
					return landed(t, d)
				}
			})
			release()
			if err := testwait.Receive(t, "the close's settlement to end", settled); err != nil {
				t.Errorf("settle the issue's documents for its close: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			stored, url := serveStored(t, storeTwoPlaces(t, first))
			reader := connectWithScope(t, url, stored.artifactID, "bob", "read-write", twoPlacesText)
			writer := connectWithScope(t, url, stored.artifactID, "alice", "read-write", twoPlacesText)
			row.edit(t, stored, url, func() {
				var gone *pmdoc.Node
				editOnPage(t, writer, cutBlock(2, &gone))
			})
			if err := reader.AwaitText(t, peerMarkdown, "A blue sky.\n\nIntro.\n\nOther.\n\nTail.\n"); err != nil {
				t.Fatalf("the other page: %v", err)
			}
			stored.settle(t)
			stored.require(t, onePlaceWant{drawn: "A blue sky. | Intro. | Other. | Tail.", quote: "blue"})
		})
	}
}

func TestTheSettlementThatAPagesFirstEditWaitsForDoesNotCloseTheRoom(t *testing.T) {
	t.Parallel()
	first := storeTwoPlaces(t, newOnePlaceService(t))
	d, url := serveStored(t, first)
	d.service.settle = 10 * time.Millisecond
	page := connectWithScope(t, url, d.artifactID, "alice", "read-write", twoPlacesText)
	room := d.service.srv.GetDoc(d.artifactID)
	d.service.afterRoomCloseReserved = func(room string) {
		if running := runningSettlement(d.service, room); running != nil && running.pageWaits {
			t.Error("the settlement that the page waits for closes the page's room")
		}
	}
	replaceStoredHistory(t, first.service.store, d.artifactID, "Rebuilt.\n")
	release := holdFromPage(t, d, func() { editOnPage(t, page, changeWords(4, "Tail.", "Tail, typed.")) })
	settled := settleForTheClose(t, d)
	release()
	testwait.Receive(t, "the close's settlement to end", settled)
	waitFor(t, time.Minute, "the room on the replaced history to close", func() bool {
		return d.service.srv.GetDoc(d.artifactID) != room
	})
}
