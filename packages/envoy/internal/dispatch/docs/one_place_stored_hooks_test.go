//go:build testhooks

package docs

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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

func TestTheFirstEditOfAStoredDocumentWaitsForNoOtherDocumentsSettlement(t *testing.T) {
	t.Parallel()
	stored, url := serveStored(t, storeTwoPlaces(t, newOnePlaceService(t)))
	others := oweSettlements(t, stored.service, fourAtATime+1)[1:]
	gate := gateSettlements(t, stored.service)
	gated := stored.service.afterSettleRead
	stored.service.afterSettleRead = func(room string) {
		if room != stored.artifactID {
			gated(room)
		}
	}
	for _, other := range others {
		armSettlement(stored.service, other)
	}
	gate.awaitRunning(t, fourAtATime)
	page := connectWithScope(t, url, stored.artifactID, "alice", "read-write", twoPlacesText)
	editOnPage(t, page, changeWords(4, "Tail.", "Tail, typed."))
	if err := page.AwaitText(t, peerMarkdown, "A blue sky.\n\nIntro.\n\nA blue sky.\n\nOther.\n\nTail, typed.\n"); err != nil {
		t.Fatalf("the page: %v", err)
	}
	testwait.Until(t, "the comment to stand in its paragraph while four settlements run", func() (string, bool) {
		drawn := drawPlaces(liveTree(t, stored.service, stored.artifactID), stored.anchors[0].mark, stored.anchors[0].id)
		return drawn, drawn == "A blue sky. | Intro. | A [blue] sky. | Other. | Tail, typed."
	})
	gate.requireFourAtMost(t)
	gate.open()
	awaitSettled(t, stored.service, "the four others", others...)
}

func TestAPagesFirstEditLandsWhereTheItemLimitRefusesTheSettlementBeforeIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		edit            onePlaceEdit
		landed, settled string
	}{
		{"words in another paragraph", changeWords(4, "Tail.", "Tail, typed."),
			"A [blue] sky. | Intro. | A [blue] sky. | Other. | Tail, typed.", "A blue sky. | Intro. | A [blue] sky. | Other. | Tail, typed."},
		{"the paragraph of the comments deleted", cutOutBlock(2),
			"A [blue] sky. | Intro. | Other. | Tail.", "A [blue] sky. | Intro. | Other. | Tail."},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stored, url := serveStored(t, storeTwoPlaces(t, newOnePlaceService(t)))
			limit := stored.service.roomItemLimit
			stored.service.roomItemLimit = 1
			var settlements atomic.Int32
			stored.service.afterSettleRead = func(string) { settlements.Add(1) }
			reader := connectWithScope(t, url, stored.artifactID, "bob", "read-write", twoPlacesText)
			writer := connectWithScope(t, url, stored.artifactID, "alice", "read-write", twoPlacesText)
			editOnPage(t, writer, row.edit)
			if err := reader.AwaitText(t, peerMarkdown, strings.NewReplacer("[", "", "]", "", " | ", "\n\n").Replace(row.landed)+"\n"); err != nil {
				t.Fatalf("the other page: %v", err)
			}
			if ran := settlements.Load(); ran != 1 {
				t.Fatalf("the first edit ran %d settlements, want the one that the item limit refuses", ran)
			}
			stored.requireDrawn(t, "after the refused settlement", row.landed)
			waitForLandedAppends(t, stored.service, stored.artifactID)
			stored.service.roomItemLimit = limit
			stored.settle(t)
			stored.require(t, onePlaceWant{drawn: row.settled, quote: "blue"})
		})
	}
}

func TestAPageBringsItsFirstEditBackWhereTheRoomFailsInTheSettlementBeforeIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		edit  onePlaceEdit
		drawn string
	}{
		{"words in another paragraph", changeWords(4, "Tail.", "Tail, typed."), "A blue sky. | Intro. | A [blue] sky. | Other. | Tail, typed."},
		{"the paragraph of the comments deleted", cutOutBlock(2), "A blue sky. | Intro. | Other. | Tail."},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stored, url := serveStored(t, storeTwoPlaces(t, newOnePlaceService(t)))
			failed := make(chan struct{})
			stored.service.afterSettleRead = onFirst(stored.artifactID, func() {
				stored.service.failRoom(stored.artifactID, errors.New("test: fail the room in the settlement before the page's edit"))
				close(failed)
			})
			page := connectWithScope(t, url, stored.artifactID, "alice", "read-write", twoPlacesText)
			editOnPage(t, page, row.edit)
			testwait.Receive(t, "the room to fail in the settlement before the page's edit", failed)
			page.Close()
			waitFor(t, time.Minute, "the failed room to go", func() bool { return !stored.service.roomFailed(stored.artifactID) })
			back := connectWithScope(t, url, stored.artifactID, "alice", "read-write", twoPlacesText)
			if err := back.Write(ygsync.EncodeUpdate(crdt.EncodeStateAsUpdateV1(page.Doc, nil))); err != nil {
				t.Fatalf("send the page's document again: %v", err)
			}
			waitFor(t, time.Minute, "the page's edit to reach the new room", func() bool {
				return drawPlaces(liveTree(t, stored.service, stored.artifactID), "", "") == strings.NewReplacer("[", "", "]", "").Replace(row.drawn)
			})
			stored.requireDrawn(t, "after the page came back", row.drawn)
			stored.settle(t)
			stored.require(t, onePlaceWant{drawn: row.drawn, quote: "blue"})
		})
	}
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
