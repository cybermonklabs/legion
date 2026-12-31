package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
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

func TestAnEditIsComparedWithTheDocumentAfterItsMarksArePlaced(t *testing.T) {
	t.Parallel()
	stored, _ := serveStored(t, storeTwoPlaces(t, newOnePlaceService(t)))
	open := stored.anchors[0]
	const drawn = "A blue sky. | Intro. | A [blue] sky. | Other. | Tail."
	var write batchWrite
	err := joinedWrite(stored.service, func(ctx context.Context) error {
		return stored.service.applyLiveOperation(ctx, stored.artifactID, model.Actor{Kind: "user", ID: "alice"}, write.options(),
			func(_ *crdt.Doc, current pmdoc.ValidDocument, _ func(func(*crdt.Transaction))) error {
				if got := drawPlaces(current.Node(), open.mark, open.id); got != drawn {
					t.Errorf("the edit starts at %q, want %q", got, drawn)
				}
				before, err := write.previous()
				if err != nil {
					return err
				}
				if got := drawPlaces(before.Tree, open.mark, open.id); got != drawn {
					t.Errorf("the edit is compared with %q, want %q", got, drawn)
				}
				return nil
			})
	})
	if !errors.Is(err, websocket.ErrNoChanges) {
		t.Fatalf("an edit that writes nothing: %v, want %v", err, websocket.ErrNoChanges)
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

func settleWhileTheCopyLockIsBusy(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	ctx := testwait.Context(t)
	holder, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the copy lock's holder: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := advisorystore.LockProjectCopies("DOC").Exec(ctx, holder); err != nil {
		t.Fatalf("take DOC's copy lock: %v", err)
	}
	settled := make(chan error, 1)
	go func() {
		settleNow(service, artifactID)
		settled <- nil
	}()
	waitForLockWait(t, ctx, service.store, copyLockWait, settled)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release DOC's copy lock: %v", err)
	}
	testwait.Receive(t, "the settlement to end", settled)
}

func TestASettlementThatRunsAgainKeepsThePlacesItDecided(t *testing.T) {
	t.Parallel()
	const asking = "\n:::ask{#region urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	for _, row := range []struct {
		name, markdown string
		edit           onePlaceEdit
		want           onePlaceWant
	}{
		{
			"the words twice in one paragraph", "Intro.\n\nblue then , done.\n\nTail.\n", copyWords(1, "blue", 1, "then "),
			onePlaceWant{drawn: "Intro. | blue then blue, done. | Tail.", quote: "blue", keeps: "blue then blue, done."},
		},
		{
			"a copy with the original's block id", onePlaceText, copyBlock(1, 0, sameBlockID),
			onePlaceWant{drawn: "A blue sky. | Intro. | A blue sky. | Other. | Tail.", quote: "blue", cleared: true},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service := newOnePlaceService(t)
			createDocument(t, service.store, "# The issue of the comments")
			d := &onePlaceDocument{service: service, artifactID: createProjectDocument(t, service.store, "# First")}
			seedServiceText(t, service, d.artifactID, row.markdown+asking)
			for _, kind := range onePlaceComments {
				d.anchorOn(t, "blue", kind)
			}
			settleCurrentGeneration(t, service, d.artifactID)
			d.peerEdits(t, row.edit, func(_ *testing.T, tree *pmdoc.Node) { tree.Children = tree.Children[:len(tree.Children)-1] })

			settleWhileTheCopyLockIsBusy(t, service, d.artifactID)

			d.require(t, row.want)
			for _, anchor := range d.anchors {
				if stored := d.row(t, anchor); !stored.orphaned {
					t.Errorf("%s is an orphan = false, want true: %s", anchor.name, stored.raw)
				}
			}
		})
	}
}

func TestACommentInDoubtGoesBackToTheDecidedOptionThatComesBack(t *testing.T) {
	t.Parallel()
	const words, line = "Leaves at eight", "Morning: Leaves at eight from platform two."
	for _, row := range []struct {
		name          string
		busy, inDoubt bool
	}{
		{"the option deleted, two copies outside the ask", false, true},
		{"the option deleted, two copies outside the ask, the copy lock busy", true, true},
		{"the other option deleted, a copy outside the ask", false, false},
		{"the other option deleted, a copy outside the ask, the copy lock busy", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service := newTestServiceOn(t, storetest.Open(t))
			createDocument(t, service.store, "# The issue of the comments")
			d := &onePlaceDocument{service: service, artifactID: createProjectDocument(t, service.store, "# Parcels")}
			openParcels(t, service, d.artifactID, parcelsDocument+"\n"+crewAsk)
			decideParcels(t, service, d.artifactID, true)
			settleCurrentGeneration(t, service, d.artifactID)
			for _, kind := range onePlaceComments {
				d.anchorOn(t, words, kind)
			}
			settleCurrentGeneration(t, service, d.artifactID)
			d.peerEdits(t, func(t *testing.T, tree *pmdoc.Node) {
				from := blockOfText(t, tree, line)
				copyWords(from, words, blockOfText(t, tree, "Context"), "Context")(t, tree)
				options := optionsOf(tree)
				if row.inDoubt {
					copyWords(from, words, blockOfText(t, tree, "Closing words."), "words.")(t, tree)
					options.Children = options.Children[1:]
				} else {
					options.Children = options.Children[:1]
				}
				tree.Children = tree.Children[:len(tree.Children)-1]
			})
			if row.busy {
				settleWhileTheCopyLockIsBusy(t, service, d.artifactID)
			} else {
				settleCurrentGeneration(t, service, d.artifactID)
			}

			settled := d.state(t)
			settleCurrentGeneration(t, service, d.artifactID)
			if again := d.state(t); again != settled {
				t.Errorf("a second settlement changed the document or a row:\n%s\nwas\n%s", again, settled)
			}
			tree := persistedProofTree(t, service.store, d.artifactID)
			at := blockOfText(t, tree, line)
			for _, anchor := range d.anchors {
				drawn, stored := drawPlaces(tree, anchor.mark, anchor.id), d.row(t, anchor)
				if anchor.closed && row.inDoubt {
					if len(markedBlocks(drawn)) != 0 || !stored.orphaned {
						t.Errorf("%s stands on\n\t%s\nand its row is %s, want no mark and an orphan", anchor.name, drawn, stored.raw)
					}
					continue
				}
				if !slices.Equal(markedBlocks(drawn), []int{at}) || stored.orphaned || namedBlock(tree, stored.block) != fmt.Sprintf("block %d", at) {
					t.Errorf("%s stands on\n\t%s\nand its row is %s, want it on the option that came back, block %d", anchor.name, drawn, stored.raw, at)
				}
				var refreshes int
				if err := service.store.Pool.QueryRow(context.Background(),
					`select count(*) from events where type = 'comment.anchor_refreshed' and strpos(payload::text, $1) > 0`, anchor.id).Scan(&refreshes); err != nil {
					t.Fatalf("count the refreshes of %s: %v", anchor.name, err)
				}
				if refreshes != 0 {
					t.Errorf("%s was refreshed %d times, want none: it stands where it stood", anchor.name, refreshes)
				}
			}
		})
	}
}
