//go:build testhooks

package docs

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func TestASettlementThatAnEditOvertakesWritesNoRowOfACommentWhoseOptionComesBack(t *testing.T) {
	t.Parallel()
	const words = "Leaves at eight"
	for _, row := range []struct {
		name   string
		during func(service *Service, edit func())
	}{
		{"an edit right after the block ids", func(service *Service, edit func()) {
			edits := 0
			service.afterSettleStamp = func(string) {
				if edits++; edits == 1 {
					edit()
				}
			}
		}},
		{"an edit after each count of the repairs", func(service *Service, edit func()) {
			counts := 0
			service.afterSettleItemsCounted = func() {
				if counts++; 1 < counts && counts <= 1+itemCountAttempts {
					edit()
				}
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service := newTestServiceOn(t, storetest.Open(t))
			createDocument(t, service.store, "# The issue of the comments")
			d := &onePlaceDocument{service: service, artifactID: createProjectDocument(t, service.store, "# Parcels")}
			openParcels(t, service, d.artifactID, parcelsDocument+"\n"+crewAsk)
			decideParcels(t, service, d.artifactID, true)
			settleCurrentGeneration(t, service, d.artifactID)
			for _, kind := range []onePlaceKind{onePlaceOpenComment, onePlaceOpenAsk} {
				d.anchorOn(t, words, kind)
			}
			settleCurrentGeneration(t, service, d.artifactID)
			d.peerEdits(t, func(_ *testing.T, tree *pmdoc.Node) { optionsOf(tree).Children = optionsOf(tree).Children[1:] })
			editAsPeer(t, service, d.artifactID, appendUnidentifiedBlocks(t, "Typed while no one was connected.\n"))
			waitForLandedAppends(t, service, d.artifactID)
			refreshed := func() (events int) {
				if err := service.store.Pool.QueryRow(t.Context(), `select count(*) from events where type like '%.anchor_refreshed'`).Scan(&events); err != nil {
					t.Fatalf("count the events of the anchors: %v", err)
				}
				return events
			}
			rows := func() (rows []string) {
				for _, anchor := range d.anchors {
					rows = append(rows, d.row(t, anchor).raw)
				}
				return rows
			}
			events, stored, edits := refreshed(), rows(), 0
			row.during(service, func() {
				edits++
				editAsPeer(t, service, d.artifactID, appendBlocks(t, fmt.Sprintf("Typed meanwhile, line %d.\n", edits)))
			})

			settleNow(service, d.artifactID)

			if now := rows(); edits == 0 || !slices.Equal(now, stored) || refreshed() != events {
				t.Errorf("after %d edits that overtook the settlement the rows are\n%s\nwith %d events more, want them as before, without an event:\n%s",
					edits, strings.Join(now, "\n"), refreshed()-events, strings.Join(stored, "\n"))
			}
			settleCurrentGeneration(t, service, d.artifactID)
			tree := persistedProofTree(t, service.store, d.artifactID)
			at := blockOfText(t, tree, "Morning: "+words+" from platform two.")
			for index, anchor := range d.anchors {
				if drawn, now := drawPlaces(tree, anchor.mark, anchor.id), d.row(t, anchor); !slices.Equal(markedBlocks(drawn), []int{at}) || now.raw != stored[index] {
					t.Errorf("after the next settlement %s stands on\n\t%s\nwith the row %s, want it on the option that came back, with the row %s", anchor.name, drawn, now.raw, stored[index])
				}
			}
			if now := refreshed(); now != events {
				t.Errorf("the two settlements published %d events of the anchors, want none", now-events)
			}
		})
	}
}
