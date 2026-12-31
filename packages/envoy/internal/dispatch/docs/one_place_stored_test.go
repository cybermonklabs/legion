package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const twoPlacesText = "A blue sky.\n\nIntro.\n\nA blue sky.\n\nOther.\n\nTail.\n"

func storeTwoPlaces(t *testing.T, service *Service) *onePlaceDocument {
	t.Helper()
	d := newOnePlaceDocument(t, service, onePlaceText, "blue", onePlaceComments...)
	d.peerEdits(t, copyBlock(1, 0, freshBlockID))
	waitForLandedAppends(t, service, d.artifactID)
	d.requireDrawn(t, "before the document is stored", "A [blue] sky. | Intro. | A [blue] sky. | Other. | Tail.")
	settle(t, service.store, d.artifactID)
	return d
}

func serveStored(t *testing.T, d *onePlaceDocument) (*onePlaceDocument, string) {
	t.Helper()
	service := newTestServiceOn(t, storetest.SecondProcess(t, d.service.store))
	service.settle = time.Hour
	holdRoomsResident(t, service)
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	return &onePlaceDocument{service: service, artifactID: d.artifactID, anchors: d.anchors}, server.URL
}

type onePlaceWrites struct {
	updates, lastUpdate, versions, owed int
	rows                                string
}

func (d *onePlaceDocument) writes(t *testing.T) onePlaceWrites {
	t.Helper()
	var writes onePlaceWrites
	if err := d.service.store.Pool.QueryRow(context.Background(), `
		select (select count(*) from doc_updates where artifact_id = $1),
			(select coalesce(max(version), 0) from doc_updates where artifact_id = $1),
			(select count(*) from artifact_versions where artifact_id = $1),
			(select count(*) from doc_settlements_pending where artifact_id = $1)
	`, d.artifactID).Scan(&writes.updates, &writes.lastUpdate, &writes.versions, &writes.owed); err != nil {
		t.Fatalf("count the document's writes: %v", err)
	}
	for _, anchor := range d.anchors {
		writes.rows += d.row(t, anchor).raw + "\n"
	}
	return writes
}

func editOnPage(t *testing.T, page *docstest.Peer, edit onePlaceEdit) {
	t.Helper()
	fragment := page.Doc.GetXmlFragment(fragmentName)
	var edited error
	_, sent := page.Send(func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			edited = err
			return
		}
		edit(t, tree)
		edited = pmdoc.Update(txn, fragment, tree)
	})
	if edited != nil || sent != nil {
		t.Fatalf("edit the page's document: %v; send the edit: %v", edited, sent)
	}
}

func TestAReadOfADocumentStoredWithTwoPlacesWritesNothing(t *testing.T) {
	t.Parallel()
	first := newOnePlaceService(t)
	for _, row := range []struct {
		name string
		read func(t *testing.T, d *onePlaceDocument, url string)
	}{
		{"its text", func(t *testing.T, d *onePlaceDocument, _ string) {
			if text, err := d.service.Text(context.Background(), d.artifactID); err != nil || text != twoPlacesText {
				t.Fatalf("the stored document reads %q (%v), want %q", text, err, twoPlacesText)
			}
		}},
		{"a mark of it", func(t *testing.T, d *onePlaceDocument, _ string) {
			if _, err := d.service.VerifyMark(context.Background(), d.artifactID, MarkComment, d.anchors[0].id); err != nil {
				t.Fatalf("read the comment's mark: %v", err)
			}
		}},
		{"a page that shows it", func(t *testing.T, d *onePlaceDocument, url string) {
			connectWithScope(t, url, d.artifactID, "alice", "read-write", twoPlacesText).Close()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			d := storeTwoPlaces(t, first)
			before := d.writes(t)
			stored, url := serveStored(t, d)
			row.read(t, stored, url)
			if err := stored.service.Shutdown(context.Background()); err != nil {
				t.Fatalf("stop the service that read the document: %v", err)
			}
			if after := d.writes(t); after != before {
				t.Errorf("the read left the document's writes at %+v, want them unchanged at %+v", after, before)
			}
		})
	}
}

func TestADocumentStoredWithTwoPlacesIsSettledBeforeItsFirstEdit(t *testing.T) {
	t.Parallel()
	first := newOnePlaceService(t)
	const edited = "A blue sky.\n\nIntro.\n\nOther.\n\nTail.\n"
	agentDeletes := func(t *testing.T, d *onePlaceDocument) {
		t.Helper()
		if _, err := joinedApplyOps(d.service, d.artifactID, []model.EditOp{{Op: "delete", Block: d.anchors[0].block}}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
			t.Fatalf("delete the original: %v", err)
		}
	}
	for _, row := range []struct {
		name string
		edit func(t *testing.T, d *onePlaceDocument, url string)
	}{
		{"a page deletes the original", func(t *testing.T, d *onePlaceDocument, url string) {
			reader := connectWithScope(t, url, d.artifactID, "bob", "read-write", twoPlacesText)
			writer := connectWithScope(t, url, d.artifactID, "alice", "read-write", twoPlacesText)
			d.requireDrawn(t, "while two pages show the document", "A [blue] sky. | Intro. | A [blue] sky. | Other. | Tail.")
			var gone *pmdoc.Node
			editOnPage(t, writer, cutBlock(2, &gone))
			if err := reader.AwaitText(t, peerMarkdown, edited); err != nil {
				t.Fatalf("the other page: %v", err)
			}
		}},
		{"an agent deletes the original while a page shows the document", func(t *testing.T, d *onePlaceDocument, url string) {
			connectWithScope(t, url, d.artifactID, "bob", "read-write", twoPlacesText)
			d.requireDrawn(t, "while a page shows the document", "A [blue] sky. | Intro. | A [blue] sky. | Other. | Tail.")
			agentDeletes(t, d)
		}},
		{"an agent deletes the original with no page open", func(t *testing.T, d *onePlaceDocument, _ string) { agentDeletes(t, d) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			stored, url := serveStored(t, storeTwoPlaces(t, first))
			row.edit(t, stored, url)
			stored.settle(t)
			stored.require(t, onePlaceWant{drawn: "A blue sky. | Intro. | Other. | Tail.", quote: "blue"})
		})
	}
}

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

func TestAPageTypesInAStoredDocumentWhileAnAgentsWriteIsOpen(t *testing.T) {
	t.Parallel()
	stored, url := serveStored(t, storeTwoPlaces(t, newOnePlaceService(t)))
	page := connectWithScope(t, url, stored.artifactID, "alice", "read-write", twoPlacesText)
	if err := joinedWrite(stored.service, func(ctx context.Context) error {
		if _, err := stored.service.ApplyOps(ctx, stored.artifactID, []model.EditOp{{Op: "replace", Find: "Other.", With: "Other, by an agent."}}, reuseAgent, nil); err != nil {
			return err
		}
		editOnPage(t, page, changeWords(4, "Tail.", "Tail, typed."))
		waitFor(t, time.Minute, "the typed words to reach the room", func() bool {
			return strings.Contains(drawPlaces(liveTree(t, stored.service, stored.artifactID), "", ""), "Tail, typed.")
		})
		return nil
	}); err != nil {
		t.Fatalf("the agent's write: %v", err)
	}
	stored.settle(t)
	stored.require(t, onePlaceWant{drawn: "A blue sky. | Intro. | A [blue] sky. | Other, by an agent. | Tail, typed.", quote: "blue"})
}

func TestAPagesFirstEditDoesNotWaitForTheCloseOfItsOwnRoom(t *testing.T) {
	t.Parallel()
	d := storeTwoPlaces(t, newOnePlaceService(t))
	stored, url := serveStored(t, d)
	stored.service.settle = 10 * time.Millisecond
	page := connectWithScope(t, url, d.artifactID, "alice", "read-write", twoPlacesText)
	room := stored.service.srv.GetDoc(d.artifactID)
	replaceStoredHistory(t, d.service.store, d.artifactID, "Rebuilt.\n")
	editOnPage(t, page, changeWords(4, "Tail.", "Tail, typed."))
	waitFor(t, time.Minute, "the room on the replaced history to close", func() bool {
		return stored.service.srv.GetDoc(d.artifactID) != room
	})
}

func TestZZFirstEditOfAStoredDocument(t *testing.T) {
	const comments, samples = 100, 2
	var text strings.Builder
	commented := func() {
		for index := range comments {
			fmt.Fprintf(&text, "Comment %d is anchored on all the words of its own paragraph.\n\n", index)
		}
	}
	commented()
	for index := 0; text.Len() < pmdoc.MaxDocumentBytes-40<<10; index++ {
		fmt.Fprintf(&text, "Paragraph %d has **bold words**, _slanted ones_ and an address, [the page](https://a.example/page/%d), and then some more words that make it as long as a usual paragraph of a document is.\n\n", index, index)
	}
	commented()
	text.WriteString("Tail.\n")
	parsed, err := pmdoc.Parse(text.String())
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := pmdoc.Render(parsed)
	if err != nil {
		t.Fatal(err)
	}
	first := newOnePlaceService(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	number := 0
	store := func(places int) (*onePlaceDocument, int) {
		t.Helper()
		number++
		d := newOnePlaceText(t, first, text.String())
		settleCurrentGeneration(t, first, d.artifactID)
		var ids, anchors []string
		blocks := 0
		editLiveTree(t, first, d.artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			blocks = len(tree.Children)
			for index := range comments {
				id := fmt.Sprintf("00000000-0000-4000-8000-%06d%06d", number, index)
				for _, at := range []int{index, blocks - 1 - comments + index}[:places] {
					tree.Children[at].Children[0].Marks = []pmdoc.Mark{{Type: string(MarkComment), Attrs: testRecordMarkAttrs(id, "user:alice")}}
				}
				block := tree.Children[index].ID()
				anchor, err := json.Marshal(model.Anchor{ArtifactID: d.artifactID, MarkID: id, Version: 1, Quote: tree.Children[index].Children[0].Text, BlockID: &block})
				if err != nil {
					t.Fatal(err)
				}
				ids, anchors = append(ids, id), append(anchors, string(anchor))
			}
			return tree
		})
		if _, err := first.store.Pool.Exec(context.Background(), `
			insert into comments (id, issue_key, author, body, anchor)
			select seeded.id, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', seeded.anchor::jsonb
			from unnest($1::uuid[], $2::text[]) as seeded(id, anchor)
		`, ids, anchors); err != nil {
			t.Fatal(err)
		}
		waitForLandedAppends(t, first, d.artifactID)
		settle(t, first.store, d.artifactID)
		return d, blocks
	}
	edits := []struct {
		name string
		edit func(d *onePlaceDocument, page *docstest.Peer, blocks int) time.Duration
	}{
		{"a page's first edit", func(d *onePlaceDocument, page *docstest.Peer, blocks int) time.Duration {
			editOnPage(t, page, changeWords(blocks-1, "Tail.", "Tail, typed."))
			began, asked := time.Now(), 0
			if err := page.AwaitText(t, func(*docstest.Peer) string { asked++; return fmt.Sprint(asked) }, "2"); err != nil {
				t.Fatal(err)
			}
			return time.Since(began)
		}},
		{"an agent's first edit", func(d *onePlaceDocument, _ *docstest.Peer, _ int) time.Duration {
			began := time.Now()
			if _, err := joinedApplyOps(d.service, d.artifactID, []model.EditOp{{Op: "replace", Find: "Tail.", With: "Tail, typed."}}, alice, nil); err != nil {
				t.Fatal(err)
			}
			return time.Since(began)
		}},
	}
	for _, edit := range edits {
		for range samples {
			for _, places := range []int{1, 2} {
				d, blocks := store(places)
				stored, url := serveStored(t, d)
				var settlements atomic.Int32
				stored.service.afterSettleRead = func(string) { settlements.Add(1) }
				page := connectWithScope(t, url, stored.artifactID, "alice", "read-write", canonical)
				took := edit.edit(stored, page, blocks)
				room := stored.service.srv.GetDoc(stored.artifactID)
				tree, err := pmdoc.Read(room.GetXmlFragment(fragmentName))
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("ZZ %s, %d bytes, %d blocks, %d comments on %d places each: %v; settlements %d, marks left %d, typed %t",
					edit.name, text.Len(), blocks, comments, places, took.Round(time.Millisecond), settlements.Load(), len(pmdoc.ListMarks(tree)),
					tree.Children[len(tree.Children)-1].Children[0].Text == "Tail, typed.")
				page.Close()
			}
		}
	}
	t.Error("ZZ measured")
}
