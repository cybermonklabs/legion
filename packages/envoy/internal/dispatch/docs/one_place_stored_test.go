package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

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
	for _, row := range []struct {
		name           string
		opened, loaded bool
	}{
		{"read under the lock", false, false},
		{"loaded before the lock", false, true},
		{"open on a page, and copied before the lock", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stored, url := serveStored(t, storeTwoPlaces(t, newOnePlaceService(t)))
			if row.opened {
				connectWithScope(t, url, stored.artifactID, "alice", "read-write", twoPlacesText)
			}
			ctx, edit := context.Background(), &preloadedEdit{}
			if row.loaded {
				var err error
				if ctx, err = loadEdit(ctx, stored.service, stored.artifactID); err != nil {
					t.Fatalf("load the document before the lock: %v", err)
				}
				edit = ctx.Value(preloadedEditKey{}).(*preloadedEdit)
				if copied := edit.room != nil; edit.read.tree.Node() == nil || copied != row.opened {
					t.Fatalf("the load read a tree: %t, from an open document: %t; want a tree, and %t", edit.read.tree.Node() != nil, copied, row.opened)
				}
			}
			open := stored.anchors[0]
			const drawn = "A blue sky. | Intro. | A [blue] sky. | Other. | Tail."
			var write batchWrite
			err := joinedWriteContext(ctx, stored.service, func(ctx context.Context) error {
				return stored.service.applyLiveOperation(ctx, stored.artifactID, model.Actor{Kind: "user", ID: "alice"}, write.options(),
					func(_ *crdt.Doc, current pmdoc.ValidDocument, previous func() (*pmdoc.RenderedDocument, error), _ func(func(*crdt.Transaction))) error {
						if edit.loaded.Doc != nil {
							t.Error("the edit did not take the document that was loaded before the lock")
						}
						if got := drawPlaces(current.Node(), open.mark, open.id); got != drawn {
							t.Errorf("the edit starts at %q, want %q", got, drawn)
						}
						before, err := previous()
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
		})
	}
}

func retype(at int, words, typed string) onePlaceEdit {
	return func(t *testing.T, tree *pmdoc.Node) {
		block := onePlaceTextblocks(tree)[at]
		for _, run := range block.Children {
			if strings.Contains(run.Text, words) {
				run.Text = strings.Replace(run.Text, words, typed, 1)
				return
			}
		}
		t.Fatalf("no run of block %d holds %q", at, words)
	}
}

func editOffline(t *testing.T, document *crdt.Doc, edits ...onePlaceEdit) {
	t.Helper()
	fragment := document.GetXmlFragment(fragmentName)
	for _, edit := range edits {
		var edited error
		document.Transact(func(txn *crdt.Transaction) {
			tree, err := pmdoc.ReadInTransaction(txn, fragment)
			if err != nil {
				edited = err
				return
			}
			edit(t, tree)
			edited = pmdoc.Update(txn, fragment, tree)
		})
		if edited != nil {
			t.Fatalf("edit the page's document: %v", edited)
		}
	}
}

func TestACopyThatIsTypedInAndItsOriginalDeletedInOnePackageReadsAsACutAndAPaste(t *testing.T) {
	t.Parallel()
	for name, edits := range map[string]func(held **pmdoc.Node) []onePlaceEdit{
		"copied, typed in, the original deleted": func(held **pmdoc.Node) []onePlaceEdit {
			return []onePlaceEdit{copyBlock(1, 0, sameBlockID), retype(0, "blue", "bluish"), cutBlock(2, held)}
		},
		"cut, pasted, typed in": func(held **pmdoc.Node) []onePlaceEdit {
			return []onePlaceEdit{cutBlock(1, held), putBlock(0, held), retype(0, "blue", "bluish")}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newOnePlaceDocument(t, newOnePlaceService(t), onePlaceText, "blue", onePlaceComments...)
			room := d.service.srv.GetDoc(d.artifactID)
			page := crdt.New()
			if err := crdt.ApplyUpdateV1(page, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
				t.Fatalf("open the page: %v", err)
			}
			before := page.StateVector()
			var held *pmdoc.Node
			editOffline(t, page, edits(&held)...)
			if err := crdt.ApplyUpdateV1(room, crdt.EncodeStateAsUpdateV1(page, before), "peer"); err != nil {
				t.Fatalf("send the page's edits: %v", err)
			}
			d.settle(t)
			d.require(t, onePlaceWant{drawn: "A [bluish] sky. | Intro. | Other. | Tail.", quote: "bluish"})
		})
	}
}

func storeCopyBehind(t *testing.T, first *Service, text, after string) *onePlaceDocument {
	t.Helper()
	d := newOnePlaceDocument(t, first, text, "blue", onePlaceComments...)
	d.peerEdits(t, func(t *testing.T, tree *pmdoc.Node) {
		copyWords(1, "blue", blockOfText(t, tree, after), after)(t, tree)
	})
	waitForLandedAppends(t, first, d.artifactID)
	settle(t, first.store, d.artifactID)
	return d
}

func (d *onePlaceDocument) readTokens(t *testing.T) (string, []model.EditBlockPrecondition) {
	t.Helper()
	_, document, blocks, err := d.service.TextWithTokenAndBlocks(context.Background(), d.artifactID)
	if err != nil {
		t.Fatalf("read the document with its tokens: %v", err)
	}
	tokens := make([]model.EditBlockPrecondition, 0, len(blocks))
	for _, block := range blocks {
		tokens = append(tokens, model.EditBlockPrecondition{ID: block.ID, Token: block.Token})
	}
	return document, tokens
}

func (d *onePlaceDocument) requireMarkedBlocks(t *testing.T, when string, want ...int) {
	t.Helper()
	tree := persistedProofTree(t, d.service.store, d.artifactID)
	for _, anchor := range d.anchors {
		if drawn := drawPlaces(tree, anchor.mark, anchor.id); !slices.Equal(markedBlocks(drawn), want) {
			t.Errorf("%s, %s stands on %q, want its mark on the blocks %v", when, anchor.name, drawn, want)
		}
	}
}

func TestAnEditThatNamesTheTokensJustReadIsTakenOnADocumentStoredWithTwoPlaces(t *testing.T) {
	t.Parallel()
	first := newOnePlaceService(t)
	ops := []model.EditOp{{Op: "replace", Find: "Other.", With: "Other, by an agent."}}
	for _, row := range []struct {
		name  string
		names func(document string, blocks []model.EditBlockPrecondition) model.EditPrecondition
	}{
		{"the token of the document", func(document string, _ []model.EditBlockPrecondition) model.EditPrecondition {
			return model.EditPrecondition{Document: document}
		}},
		{"the tokens of every block", func(_ string, blocks []model.EditBlockPrecondition) model.EditPrecondition {
			return model.EditPrecondition{Blocks: blocks}
		}},
	} {
		for _, open := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, a page open %t", row.name, open), func(t *testing.T) {
				stored, url := serveStored(t, storeTwoPlaces(t, first))
				if open {
					connectWithScope(t, url, stored.artifactID, "bob", "read-write", twoPlacesText)
				}
				guard := row.names(stored.readTokens(t))
				if _, err := joinedApplyOps(stored.service, stored.artifactID, ops, reuseAgent, &guard); err != nil {
					t.Fatalf("an edit that names what it just read: %v", err)
				}
				stored.requireMarkedBlocks(t, "after the edit", 2)
			})
		}
	}
}

func TestARefusedEditNamesTheTokensThatTheNextEditIsComparedWithOnADocumentStoredWithTwoPlaces(t *testing.T) {
	t.Parallel()
	first := newOnePlaceService(t)
	const text = "Intro.\n\nA blue sky.\n\n- Parent\n  - Nested\n\nTail.\n"
	for _, row := range []struct {
		name  string
		op    model.EditOp
		names func(tree *pmdoc.Node, blocks []model.EditBlockPrecondition) model.EditPrecondition
		next  func(guard model.EditPrecondition, refused *ErrPreconditionFailed) model.EditPrecondition
	}{
		{
			name: "the token of an older document",
			op:   model.EditOp{Op: "replace", Find: "Tail.", With: "Tail, by an agent."},
			names: func(*pmdoc.Node, []model.EditBlockPrecondition) model.EditPrecondition {
				return model.EditPrecondition{Document: "sha256:" + strings.Repeat("0", 64)}
			},
			next: func(_ model.EditPrecondition, refused *ErrPreconditionFailed) model.EditPrecondition {
				return model.EditPrecondition{Document: refused.CurrentDocument}
			},
		},
		{
			name: "no token of the list with the copy, which the edit deletes",
			op:   model.EditOp{Op: "delete", Find: "- Parent"},
			names: func(tree *pmdoc.Node, blocks []model.EditBlockPrecondition) model.EditPrecondition {
				parent := onePlaceTextblocks(tree)[2].ID()
				return model.EditPrecondition{Blocks: slices.DeleteFunc(blocks, func(block model.EditBlockPrecondition) bool { return block.ID != parent })}
			},
			next: func(guard model.EditPrecondition, refused *ErrPreconditionFailed) model.EditPrecondition {
				return model.EditPrecondition{Blocks: append(guard.Blocks, refused.Unguarded...)}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			stored, _ := serveStored(t, storeCopyBehind(t, first, text, "Nested"))
			document, blocks := stored.readTokens(t)
			guard := row.names(persistedProofTree(t, stored.service.store, stored.artifactID), blocks)
			_, err := joinedApplyOps(stored.service, stored.artifactID, []model.EditOp{row.op}, reuseAgent, &guard)
			var refused *ErrPreconditionFailed
			if !errors.As(err, &refused) || refused.CurrentDocument != document {
				t.Fatalf("the edit answers %v, want a refusal that names the token %s of the document as read", err, document)
			}
			stored.requireMarkedBlocks(t, "after the refusal", 1, 3)

			next := row.next(guard, refused)
			if _, err := joinedApplyOps(stored.service, stored.artifactID, []model.EditOp{row.op}, reuseAgent, &next); err != nil {
				t.Fatalf("the same edit with the tokens of its refusal: %v", err)
			}
			stored.requireMarkedBlocks(t, "after the edit", 1)
		})
	}
}

func TestAnEditThatChangesNothingAnswersWithTheTokenThatTheNextEditIsComparedWith(t *testing.T) {
	t.Parallel()
	first := newOnePlaceService(t)
	for _, guarded := range []bool{true, false} {
		t.Run(fmt.Sprintf("under a token %t", guarded), func(t *testing.T) {
			stored, _ := serveStored(t, storeTwoPlaces(t, first))
			document, _ := stored.readTokens(t)
			var guard *model.EditPrecondition
			if guarded {
				guard = &model.EditPrecondition{Document: document}
			}
			same, err := joinedApplyOps(stored.service, stored.artifactID, []model.EditOp{{Op: "replace", Find: "Other.", With: "Other."}}, reuseAgent, guard)
			if err != nil || same.Changed || same.Token != document {
				t.Fatalf("an edit that changes nothing answers %+v, %v, want no change and the token %s of the document as read", same, err, document)
			}
			stored.requireMarkedBlocks(t, "after the edit that changes nothing", 0, 2)
			next := model.EditPrecondition{Document: same.Token}
			if _, err := joinedApplyOps(stored.service, stored.artifactID, []model.EditOp{{Op: "replace", Find: "Other.", With: "Other, by an agent."}}, reuseAgent, &next); err != nil {
				t.Fatalf("the next edit under the token of that answer: %v", err)
			}
			stored.requireMarkedBlocks(t, "after the next edit", 2)
		})
	}
}

func TestATablesRowOrColumnIsDeletedUnderATokenWhereACopyIsStored(t *testing.T) {
	t.Parallel()
	first := newOnePlaceService(t)
	const text = "Intro.\n\nA blue sky.\n\n| Key | Value |\n| --- | --- |\n| one | first |\n| two | second |\n| three | third |\n\nTail.\n"
	for _, row := range []struct {
		name, cell, op, index string
		loaded                bool
	}{
		{"the row with the copy", "two", "delete_row", "2", false},
		{"the row with the copy, loaded before the lock", "two", "delete_row", "2", true},
		{"another row", "two", "delete_row", "1", true},
		{"the column with the copy", "second", "delete_column", "1", true},
		{"another column", "second", "delete_column", "0", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			stored, _ := serveStored(t, storeCopyBehind(t, first, text, row.cell))
			document, _ := stored.readTokens(t)
			tree := persistedProofTree(t, stored.service.store, stored.artifactID)
			table := tree.Children[slices.IndexFunc(tree.Children, func(block *pmdoc.Node) bool { return block.Type == "table" })]
			ctx := context.Background()
			if row.loaded {
				var err error
				if ctx, err = loadEdit(ctx, stored.service, stored.artifactID); err != nil {
					t.Fatalf("load the document before the lock: %v", err)
				}
			}
			ops := []model.EditOp{{Op: row.op, Block: table.ID(), Index: []byte(row.index)}}
			if err := joinedWriteContext(ctx, stored.service, func(joined context.Context) error {
				_, err := stored.service.ApplyOps(joined, stored.artifactID, ops, reuseAgent, &model.EditPrecondition{Document: document})
				return err
			}); err != nil {
				t.Fatalf("delete %s under the token just read: %v", row.name, err)
			}
			stored.requireMarkedBlocks(t, "after the edit", 1)
		})
	}
}

func TestAMarkOnAReviewedDocumentIsComparedWithTheDocumentAsStoredWithTwoPlaces(t *testing.T) {
	t.Parallel()
	first := newOnePlaceService(t)
	for _, reviewed := range []bool{true, false} {
		t.Run(fmt.Sprintf("the document as reviewed %t", reviewed), func(t *testing.T) {
			stored, _ := serveStored(t, storeTwoPlaces(t, first))
			document, _ := stored.readTokens(t)
			if !reviewed {
				document = "sha256:" + strings.Repeat("0", 64)
			}
			err := joinedWrite(stored.service, func(ctx context.Context) error {
				_, err := stored.service.MarkQuote(WithReviewedDocument(ctx, document), stored.artifactID,
					MarkSpec{Kind: MarkComment, ID: uuid.NewString(), By: model.Actor{Kind: "user", ID: "alice"}}, "Other.", nil)
				return err
			})
			var refused *ErrPreconditionFailed
			if reviewed != (err == nil) || errors.As(err, &refused) == reviewed {
				t.Fatalf("a comment on the reviewed document answers %v, want it taken %t", err, reviewed)
			}
		})
	}
}

func TestAPageTypesInAStoredDocumentWhileAnAgentsWriteIsOpen(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		edit  onePlaceEdit
		drawn string
	}{
		{"words in another paragraph", changeWords(4, "Tail.", "Tail, typed."), "A blue sky. | Intro. | A [blue] sky. | Other, by an agent. | Tail, typed."},
		{"the paragraph of the comments deleted", cutOutBlock(2), "A blue sky. | Intro. | Other, by an agent. | Tail."},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stored, url := serveStored(t, storeTwoPlaces(t, newOnePlaceService(t)))
			page := connectWithScope(t, url, stored.artifactID, "alice", "read-write", twoPlacesText)
			if err := joinedWrite(stored.service, func(ctx context.Context) error {
				if _, err := stored.service.ApplyOps(ctx, stored.artifactID, []model.EditOp{{Op: "replace", Find: "Other.", With: "Other, by an agent."}}, reuseAgent, nil); err != nil {
					return err
				}
				editOnPage(t, page, row.edit)
				pagesText := strings.NewReplacer("[", "", "]", "", "Other, by an agent.", "Other.")
				waitFor(t, time.Minute, "the page's edit to reach the room", func() bool {
					return pagesText.Replace(drawPlaces(liveTree(t, stored.service, stored.artifactID), "", "")) == pagesText.Replace(row.drawn)
				})
				return nil
			}); err != nil {
				t.Fatalf("the agent's write: %v", err)
			}
			stored.settle(t)
			stored.require(t, onePlaceWant{drawn: row.drawn, quote: "blue"})
		})
	}
}

func TestAPagesNextEditIsSettledFirstWhereAnAgentsOpenWriteKeptTheFirstFromIt(t *testing.T) {
	t.Parallel()
	stored, url := serveStored(t, storeTwoPlaces(t, newOnePlaceService(t)))
	page := connectWithScope(t, url, stored.artifactID, "alice", "read-write", twoPlacesText)
	writes := func(write *liveWrite) {
		state := stored.service.lockState(stored.artifactID)
		state.liveWriter = write
		stored.service.unlockState(stored.artifactID, state)
	}
	writes(&liveWrite{})
	editOnPage(t, page, changeWords(4, "Tail.", "Tail, typed."))
	reaches := func(text string) {
		waitFor(t, time.Minute, "the page's edit to reach the room", func() bool {
			return drawPlaces(liveTree(t, stored.service, stored.artifactID), "", "") == text
		})
	}
	reaches("A blue sky. | Intro. | A blue sky. | Other. | Tail, typed.")
	writes(nil)

	editOnPage(t, page, cutOutBlock(2))
	reaches("A blue sky. | Intro. | Other. | Tail, typed.")

	stored.settle(t)
	stored.require(t, onePlaceWant{drawn: "A blue sky. | Intro. | Other. | Tail, typed.", quote: "blue"})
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
			onePlaceWant{drawn: "Intro. | [blue] then [blue], done. | Tail.", quote: "blue"},
		},
		{
			"a copy with the original's block id", onePlaceText, copyBlock(1, 0, sameBlockID),
			onePlaceWant{drawn: "A [blue] sky. | Intro. | A [blue] sky. | Other. | Tail.", quote: "blue", cleared: true},
		},
		{
			"a copy above with a block id of its own", onePlaceText, copyBlock(1, 0, freshBlockID),
			onePlaceWant{drawn: "A blue sky. | Intro. | A [blue] sky. | Other. | Tail.", quote: "blue"},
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
		})
	}
}

func TestACommentOnADecidedOptionThatComesBackKeepsItsRow(t *testing.T) {
	t.Parallel()
	const words, line = "Leaves at eight", "Morning: Leaves at eight from platform two."
	for _, row := range []struct {
		name          string
		busy, deleted bool
		copies        int
	}{
		{"the option deleted, a copy outside the ask", false, true, 1},
		{"the option deleted, a copy outside the ask, the copy lock busy", true, true, 1},
		{"the option deleted, two copies outside the ask", false, true, 2},
		{"the option deleted, two copies outside the ask, the copy lock busy", true, true, 2},
		{"the other option deleted, a copy outside the ask", false, false, 1},
		{"the other option deleted, a copy outside the ask, the copy lock busy", true, false, 1},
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
				if row.copies == 2 {
					copyWords(from, words, blockOfText(t, tree, "Closing words."), "words.")(t, tree)
				}
				if row.deleted {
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
				standsIn, names, moves := []int{at}, at, 0
				if row.deleted {
					standsIn = []int{blockOfText(t, tree, "Context"+words)}
					if row.copies == 2 {
						standsIn = append(standsIn, blockOfText(t, tree, "Closing words."+words))
					} else {
						names, moves = standsIn[0], 1
					}
				}
				if !slices.Equal(markedBlocks(drawn), standsIn) || stored.orphaned || stored.quote != words || namedBlock(tree, stored.block) != fmt.Sprintf("block %d", names) {
					t.Errorf("%s stands on\n\t%s\nand its row is %s, want it on %v, and block %d in its row",
						anchor.name, drawn, stored.raw, standsIn, names)
				}
				var refreshes int
				if err := service.store.Pool.QueryRow(context.Background(),
					`select count(*) from events where type = 'comment.anchor_refreshed' and strpos(payload::text, $1) > 0`, anchor.id).Scan(&refreshes); err != nil {
					t.Fatalf("count the refreshes of %s: %v", anchor.name, err)
				}
				if refreshes != moves {
					t.Errorf("%s was refreshed %d times, want %d", anchor.name, refreshes, moves)
				}
			}
		})
	}
}

func TestAnUploadKeepsEachCommentOfOneMarkOnItsOwnWords(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	for _, row := range []struct {
		name, find, with, drawn string
		blue, green             int
	}{
		{"another paragraph changes", "Tail.", "Tail, changed.", "Intro. | A [blue] sky. | A [green] sea. | Tail, changed.", 1, 2},
		{"the first comment's paragraph changes", "A blue sky.", "One blue sky.", "Intro. | One [blue] sky. | A [green] sea. | Tail.", 1, 2},
		{"the second comment's paragraph changes", "A green sea.", "One green sea.", "Intro. | A [blue] sky. | One [green] sea. | Tail.", 1, 2},
		{"both paragraphs change", "A blue sky.\n\nA green sea.", "One blue sky.\n\nOne green sea.", "Intro. | One [blue] sky. | One [green] sea. | Tail.", 1, 2},
		{"both paragraphs change, and the first comment's words go", "A blue sky.\n\nA green sea.", "A red sky.\n\nOne green sea.", "Intro. | A red sky. | One [green] sea. | Tail.", -1, 2},
		{"a paragraph above both is new", "Intro.", "Intro.\n\nNew.", "Intro. | New. | A [blue] sky. | A [green] sea. | Tail.", 2, 3},
		{"the first comment's words go", "A blue sky.", "A red sky.", "Intro. | A red sky. | A [green] sea. | Tail.", -1, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			d := newTwoCommentsOnOneMark(t, service, "blue", "green")
			d.upload(t, row.find, row.with)
			d.settle(t)
			d.requireTwoComments(t, row.drawn, row.blue, row.green)
		})
	}
}

func TestACommentTakesNoWordsOfAnotherCommentOnItsMark(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	for _, row := range []struct{ name, first, second string }{
		{"the other quote is a part of its own", "deep blue", "blue"},
		{"its quote is a part of the other", "blue", "blue green"},
		{"the two quotes are equal", "blue", "blue"},
	} {
		for _, way := range []struct {
			name string
			edit func(*testing.T, *onePlaceDocument)
		}{
			{"an upload", func(t *testing.T, d *onePlaceDocument) { d.upload(t, "A "+row.first+" sky.", "A red sky.") }},
			{"typing", func(t *testing.T, d *onePlaceDocument) {
				d.peerEdits(t, deleteWords(1, row.first), pasteUnmarked(1, "A ", "red"))
			}},
		} {
			t.Run(row.name+", "+way.name, func(t *testing.T) {
				d := newTwoCommentsOnOneMark(t, service, row.first, row.second)
				way.edit(t, d)
				d.settle(t)
				settled := d.state(t)
				d.requireTwoComments(t, "Intro. | A red sky. | A ["+row.second+"] sea. | Tail.", -1, 2)

				d.settle(t)

				if again := d.state(t); again != settled {
					t.Errorf("a second settlement changed the document or a row:\n%s\nwas\n%s", again, settled)
				}
			})
		}
	}
}

func newTwoCommentsOnOneMark(t *testing.T, service *Service, first, second string) *onePlaceDocument {
	t.Helper()
	d := newOnePlaceDocumentOnOccurrence(t, service, "Intro.\n\nA "+first+" sky.\n\nA "+second+" sea.\n\nTail.\n", first, 0, onePlaceOpenComment)
	mark, block := d.anchors[0].id, ""
	d.peerEdits(t, func(t *testing.T, tree *pmdoc.Node) {
		below := onePlaceTextblocks(tree)[2]
		block = below.ID()
		for _, run := range takeRuns(t, below, second) {
			run.Marks = append(run.Marks, pmdoc.Mark{Type: string(MarkComment), Attrs: testRecordMarkAttrs(mark, "user:alice")})
		}
	})
	id := uuid.NewString()
	d.record(t, onePlaceOpenComment, id, Anchored{Quote: second, BlockID: block})
	if _, err := service.store.Pool.Exec(context.Background(),
		`update comments set anchor = jsonb_set(anchor, '{mark_id}', to_jsonb($2::text)) where id = $1`, id, mark); err != nil {
		t.Fatalf("put the second comment on the mark of the first: %v", err)
	}
	d.settle(t)
	d.requireTwoComments(t, "Intro. | A ["+first+"] sky. | A ["+second+"] sea. | Tail.", 1, 2)
	return d
}

func (d *onePlaceDocument) requireTwoComments(t *testing.T, drawn string, blocks ...int) {
	t.Helper()
	tree := persistedProofTree(t, d.service.store, d.artifactID)
	if got := drawPlaces(tree, MarkComment, d.anchors[0].id); got != drawn {
		t.Errorf("the mark stands on\n\t%s\nwant\n\t%s", got, drawn)
	}
	for index, want := range blocks {
		quote, stored := d.anchors[index].quote, d.row(t, d.anchors[index])
		if stored.orphaned != (want < 0) || stored.quote != quote {
			t.Errorf("comment %d, on %q, has the row %s, want its quote and an orphan = %t", index, quote, stored.raw, want < 0)
		}
		if block := namedBlock(tree, stored.block); want >= 0 && block != fmt.Sprintf("block %d", want) {
			t.Errorf("comment %d, on %q, names %s, want block %d", index, quote, block, want)
		}
	}
}

func TestACommentOnAnOptionsLineThatAnOldPagePastesTwiceStaysOnBothCopies(t *testing.T) {
	t.Parallel()
	const words = "Leaves at eight"
	for _, row := range []struct {
		name    string
		deleted bool
	}{
		{"the line cut out of its option", false},
		{"the option deleted", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service := newTestServiceOn(t, storetest.Open(t))
			createDocument(t, service.store, "# The issue of the comments")
			d := &onePlaceDocument{service: service, artifactID: createProjectDocument(t, service.store, "# Parcels")}
			openParcels(t, service, d.artifactID, parcelsDocument)
			decideParcels(t, service, d.artifactID, true)
			settleCurrentGeneration(t, service, d.artifactID)
			for _, kind := range onePlaceComments {
				d.anchorOn(t, words, kind)
			}
			settleCurrentGeneration(t, service, d.artifactID)
			d.peerEdits(t, func(_ *testing.T, tree *pmdoc.Node) {
				options := optionsOf(tree)
				cut := options.Children[0].Children[0]
				tree.Children = append(tree.Children, copyOfNode(cut), copyOfNode(cut))
				if row.deleted {
					options.Children = options.Children[1:]
				} else {
					options.Children[0].Children[0] = &pmdoc.Node{Type: "paragraph"}
				}
			})

			settleCurrentGeneration(t, service, d.artifactID)

			settled := d.state(t)
			settleCurrentGeneration(t, service, d.artifactID)
			if again := d.state(t); again != settled {
				t.Errorf("a second settlement changed the document or a row:\n%s\nwas\n%s", again, settled)
			}
			tree := persistedProofTree(t, service.store, d.artifactID)
			copies := onePlaceTextblocks(tree)
			for _, anchor := range d.anchors {
				drawn, stored := drawPlaces(tree, anchor.mark, anchor.id), d.row(t, anchor)
				if !slices.Equal(markedBlocks(drawn), []int{len(copies) - 2, len(copies) - 1}) || stored.quote != words || stored.orphaned || stored.block != "" {
					t.Errorf("%s stands on\n\t%s\nwith the row %s, want it on both copies, and no block in its row", anchor.name, drawn, stored.raw)
				}
			}
		})
	}
}

func TestACommentOnAChangedWordThatLeavesADecidedOptionIsAnOrphanInTheSameSettlement(t *testing.T) {
	t.Parallel()
	const words, line = "Leaves at eight", "Morning: Leaves at eight from platform two."
	for _, row := range []struct {
		name    string
		deleted bool
	}{
		{"the word cut out of its option", false},
		{"the option deleted", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service := newTestServiceOn(t, storetest.Open(t))
			createDocument(t, service.store, "# The issue of the comments")
			d := &onePlaceDocument{service: service, artifactID: createProjectDocument(t, service.store, "# Parcels")}
			openParcels(t, service, d.artifactID, parcelsDocument)
			decideParcels(t, service, d.artifactID, true)
			settleCurrentGeneration(t, service, d.artifactID)
			for _, kind := range onePlaceComments {
				d.anchorOn(t, words, kind)
			}
			settleCurrentGeneration(t, service, d.artifactID)
			d.peerEdits(t, func(t *testing.T, tree *pmdoc.Node) {
				closing := blockOfText(t, tree, "Closing words.")
				moveWords(blockOfText(t, tree, line), words, closing, "words.")(t, tree)
				changeWords(closing, words, "Starts at nine")(t, tree)
				if row.deleted {
					options := optionsOf(tree)
					options.Children = options.Children[1:]
				}
			})

			settleCurrentGeneration(t, service, d.artifactID)

			settled := d.state(t)
			settleCurrentGeneration(t, service, d.artifactID)
			if again := d.state(t); again != settled {
				t.Errorf("a second settlement changed the document or a row:\n%s\nwas\n%s", again, settled)
			}
			tree := persistedProofTree(t, service.store, d.artifactID)
			blockOfText(t, tree, line)
			blockOfText(t, tree, "Closing words.Starts at nine")
			for _, anchor := range d.anchors {
				drawn, stored := drawPlaces(tree, anchor.mark, anchor.id), d.row(t, anchor)
				if len(markedBlocks(drawn)) != 0 || !stored.orphaned || stored.quote != words {
					t.Errorf("%s stands on\n\t%s\nand its row is %s, want no mark and an orphan with its quote", anchor.name, drawn, stored.raw)
				}
			}
		})
	}
}

type onePlacePieces struct {
	name, markdown string
	blocks         []int
	apart          []onePlaceEdit
	stored         onePlaceWant
	change         onePlaceEdit
	changed        onePlaceWant
	accepted       string
}

func moveOutOfTheList(item int) onePlaceEdit {
	return func(_ *testing.T, tree *pmdoc.Node) {
		list := tree.Children[1]
		moved := list.Children[item].Children[0]
		list.Children = slices.Delete(slices.Clone(list.Children), item, item+1)
		tree.Children = slices.Insert(tree.Children, 2, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Between."}}}, moved)
	}
}

var onePlaceInPieces = []onePlacePieces{
	{"two paragraphs, one written between", "Intro.\n\nblue sky\n\ngreen sea\n\nTail.\n", []int{1, 2}, []onePlaceEdit{writeBehind(1, "Between.")},
		onePlaceWant{drawn: "Intro. | [blue sky] | Between. | [green sea] | Tail.", quote: "blue sky", names: "no block of the document"},
		changeWords(1, "blue", "azure"),
		onePlaceWant{drawn: "Intro. | [azure sky] | Between. | [green sea] | Tail.", quote: "azure sky green sea", names: "no block of the document"}, ""},
	{"three paragraphs, the middle one moved", "Intro.\n\nblue sky\n\ngreen sea\n\nred sun\n\nTail.\n", []int{1, 2, 3}, []onePlaceEdit{moveBlock(2, 4)},
		onePlaceWant{drawn: "Intro. | [blue sky] | [red sun] | Tail. | [green sea]", quote: "blue sky red sun", names: "no block of the document"},
		changeWords(2, "red", "low"),
		onePlaceWant{drawn: "Intro. | [blue sky] | [low sun] | Tail. | [green sea]", quote: "blue sky low sun green sea", names: "no block of the document"}, ""},
	{"two paragraphs, the second holds the words of the first", "Intro.\n\nblue\n\nblue sky\n\nTail.\n", []int{1, 2}, []onePlaceEdit{writeBehind(1, "Between.")},
		onePlaceWant{drawn: "Intro. | [blue] | Between. | [blue sky] | Tail.", quote: "blue", names: "no block of the document"},
		changeWords(1, "blue", "azure"),
		onePlaceWant{drawn: "Intro. | [azure] | Between. | [blue sky] | Tail.", quote: "blue", names: "no block of the document"}, ""},
	{"one paragraph, words written inside", "Intro.\n\nblue sky\n\nTail.\n", []int{1}, []onePlaceEdit{pasteUnmarked(1, "blue", " big")},
		onePlaceWant{drawn: "Intro. | [blue] big[ sky] | Tail.", quote: "blue", names: "block 1"},
		changeWords(1, "blue", "azure"),
		onePlaceWant{drawn: "Intro. | [azure] big[ sky] | Tail.", quote: "azure sky", names: "block 1"}, ""},
	{"one paragraph, words written behind a small first word", "Intro.\n\nthe blue sky is the limit\n\nTail.\n", []int{1}, []onePlaceEdit{pasteUnmarked(1, "the", " very")},
		onePlaceWant{drawn: "Intro. | [the] very[ blue sky is the limit] | Tail.", quote: "the", names: "block 1"},
		changeWords(1, "the", "that"),
		onePlaceWant{drawn: "Intro. | [that] very[ blue sky is the limit] | Tail.", quote: "the", names: "block 1"}, ""},
	{"one paragraph, Enter inside and a paragraph written between", "Intro.\n\nblue sky\n\nTail.\n", []int{1}, []onePlaceEdit{splitBlock(1, " sky"), writeBehind(1, "Between.")},
		onePlaceWant{drawn: "Intro. | [blue] | Between. | [ sky] | Tail.", quote: "blue", names: "block 1"},
		changeWords(1, "blue", "azure"),
		onePlaceWant{drawn: "Intro. | [azure] | Between. | [ sky] | Tail.", quote: "azure", names: "block 1"}, ""},
	{"two alike list items, one written between", "Intro.\n\n- Check the left pump\n- Check the right pump\n\nTail.\n", []int{1, 2}, []onePlaceEdit{writeBehind(1, "Between")},
		onePlaceWant{drawn: "Intro. | [Check the left pump] | Between | [Check the right pump] | Tail.", quote: "Check the left pump", names: "bullet_list"},
		changeWords(1, "left", "old"),
		onePlaceWant{drawn: "Intro. | [Check the old pump] | Between | [Check the right pump] | Tail.", quote: "Check the old pump Check the right pump", names: "bullet_list"}, ""},
	{"two list items, a word written behind the first", "Intro.\n\n- blue sky\n- green sea\n\nTail.\n", []int{1, 2}, []onePlaceEdit{pasteUnmarked(1, "blue sky", " now")},
		onePlaceWant{drawn: "Intro. | [blue sky] now | [green sea] | Tail.", quote: "blue sky", names: "bullet_list"},
		changeWords(1, "blue", "azure"),
		onePlaceWant{drawn: "Intro. | [azure sky] now | [green sea] | Tail.", quote: "azure sky green sea", names: "bullet_list"}, ""},
	{"two list items, the second moved out of the list", "Intro.\n\n- blue sky\n- green sea\n- red sun\n\nTail.\n", []int{1, 2}, []onePlaceEdit{moveOutOfTheList(1)},
		onePlaceWant{drawn: "Intro. | [blue sky] | red sun | Between. | [green sea] | Tail.", quote: "blue sky", names: "bullet_list"},
		changeWords(1, "blue", "azure"),
		onePlaceWant{drawn: "Intro. | [azure sky] | red sun | Between. | [green sea] | Tail.", quote: "azure sky", names: "bullet_list"}, ""},
	{"two list items, the first moved out of the list, and the second begins with its words", "Intro.\n\n- Check\n- Check the right pump\n- red sun\n\nTail.\n", []int{1, 2}, []onePlaceEdit{moveOutOfTheList(0)},
		onePlaceWant{drawn: "Intro. | [Check the right pump] | red sun | Between. | [Check] | Tail.", quote: "Check", names: "bullet_list"},
		changeWords(4, "Check", "Look"),
		onePlaceWant{drawn: "Intro. | [Check the right pump] | red sun | Between. | [Look] | Tail.", quote: "Check", names: "bullet_list"}, ""},
	{"two list items of equal words, the first moved out of the list", "Intro.\n\n- blue sky\n- blue sky\n- red sun\n\nTail.\n", []int{1, 2}, []onePlaceEdit{moveOutOfTheList(0)},
		onePlaceWant{drawn: "Intro. | [blue sky] | red sun | Between. | [blue sky] | Tail.", quote: "blue sky", names: "bullet_list"},
		changeWords(4, "blue", "azure"),
		onePlaceWant{drawn: "Intro. | [blue sky] | red sun | Between. | [azure sky] | Tail.", quote: "blue sky", names: "bullet_list"}, ""},
	{"two list items of equal words, the first moved out of the list, and a word pasted into the second", "Intro.\n\n- blue sky\n- blue sky\n- red sun\n\nTail.\n", []int{1, 2}, []onePlaceEdit{moveOutOfTheList(0), pasteUnmarked(1, "blue", " big")},
		onePlaceWant{drawn: "Intro. | [blue] big[ sky] | red sun | Between. | [blue sky] | Tail.", quote: "blue sky", names: "bullet_list"},
		changeWords(4, "blue", "azure"),
		onePlaceWant{drawn: "Intro. | [blue] big[ sky] | red sun | Between. | [azure sky] | Tail.", quote: "blue sky", names: "bullet_list"}, ""},
	{"two paragraphs of a quote, one written between", "Intro.\n\n> blue sky\n>\n> green sea\n\nTail.\n", []int{1, 2}, []onePlaceEdit{writeBehind(1, "Between.")},
		onePlaceWant{drawn: "Intro. | [blue sky] | Between. | [green sea] | Tail.", quote: "blue sky", names: "blockquote"},
		changeWords(1, "blue", "azure"),
		onePlaceWant{drawn: "Intro. | [azure sky] | Between. | [green sea] | Tail.", quote: "azure sky green sea", names: "blockquote"}, ""},
	{"two paragraphs of a callout, one written between", "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"\"}\nblue sky\n\ngreen sea\n:::\n\nTail.\n", []int{1, 2}, []onePlaceEdit{writeBehind(1, "Between.")},
		onePlaceWant{drawn: "Intro. | [blue sky] | Between. | [green sea] | Tail.", quote: "blue sky", names: "callout"},
		changeWords(1, "blue", "azure"),
		onePlaceWant{drawn: "Intro. | [azure sky] | Between. | [green sea] | Tail.", quote: "azure sky green sea", names: "callout"}, ""},
	{"two cells of a table row, a word written behind the first", "Intro.\n\n| h1 | h2 |\n| :--- | :--- |\n| blue sky | green sea |\n\nTail.\n", []int{3, 4}, []onePlaceEdit{pasteUnmarked(3, "blue sky", " now")},
		onePlaceWant{drawn: "Intro. | h1 | h2 | [blue sky] now | [green sea] | Tail.", quote: "blue sky", names: "table_row"},
		changeWords(3, "blue", "azure"),
		onePlaceWant{drawn: "Intro. | h1 | h2 | [azure sky] now | [green sea] | Tail.", quote: "azure sky green sea", names: "table_row"}, ""},
	{"two paragraphs of equal words, one written between", "Intro.\n\nblue sky\n\nblue sky\n\nTail.\n", []int{1, 2}, []onePlaceEdit{writeBehind(1, "Between.")},
		onePlaceWant{drawn: "Intro. | [blue sky] | Between. | [blue sky] | Tail.", quote: "blue sky", names: "no block of the document"},
		changeWords(1, "blue", "azure"),
		onePlaceWant{drawn: "Intro. | [azure sky] | Between. | [blue sky] | Tail.", quote: "blue sky", names: "no block of the document"}, ""},
	{"two list items of equal words, one written between", "Intro.\n\n- blue sky\n- blue sky\n\nTail.\n", []int{1, 2}, []onePlaceEdit{writeBehind(1, "Between")},
		onePlaceWant{drawn: "Intro. | [blue sky] | Between | [blue sky] | Tail.", quote: "blue sky", names: "bullet_list"},
		changeWords(1, "blue", "azure"),
		onePlaceWant{drawn: "Intro. | [azure sky] | Between | [blue sky] | Tail.", quote: "blue sky", names: "bullet_list"}, ""},
	{"two cells of equal words, a word written behind the first", "Intro.\n\n| h1 | h2 |\n| :--- | :--- |\n| yes | yes |\n\nTail.\n", []int{3, 4}, []onePlaceEdit{pasteUnmarked(3, "yes", " now")},
		onePlaceWant{drawn: "Intro. | h1 | h2 | [yes] now | [yes] | Tail.", quote: "yes", names: "table_row"},
		changeWords(3, "yes", "no"),
		onePlaceWant{drawn: "Intro. | h1 | h2 | [no] now | [yes] | Tail.", quote: "yes", names: "table_row"}, ""},
}

func (p onePlacePieces) store(t *testing.T, service *Service, kinds ...onePlaceKind) *onePlaceDocument {
	t.Helper()
	d := newOnePlaceText(t, service, p.markdown)
	for _, kind := range kinds {
		d.anchorOnBlocks(t, kind, p.blocks...)
	}
	d.peerEdits(t, p.apart...)
	d.storeQuote(t, p.stored.quote)
	for index := range d.anchors {
		d.anchors[index].quote = p.stored.quote
	}
	return d
}

func TestASuggestionStoredInPiecesIsOnePlaceOnceNothingStandsBetweenThem(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	for _, row := range []struct{ name, pieces, drawn, quote string }{
		{"two paragraphs", "two paragraphs, one written between", "Intro. | [blue sky] | [green sea] | Tail.", "blue sky green sea"},
		{"two paragraphs of a quote", "two paragraphs of a quote, one written between", "Intro. | [blue sky] | [green sea] | Tail.", "blue sky green sea"},
		{"the second holds a word of the first", "two paragraphs, the second holds the words of the first", "Intro. | [blue] | [blue sky] | Tail.", "blue"},
	} {
		at := slices.IndexFunc(onePlaceInPieces, func(pieces onePlacePieces) bool { return pieces.name == row.pieces })
		stored := onePlaceInPieces[at]
		for _, kind := range []onePlaceKind{onePlaceReplace, onePlaceDelete} {
			t.Run(row.name+"/"+kind.name, func(t *testing.T) {
				d := stored.store(t, service, kind)
				d.settle(t)
				d.require(t, stored.stored)
				d.requireRefusedAccept(t, bob)
				d.peerEdits(t, func(_ *testing.T, tree *pmdoc.Node) {
					pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
						node.Children = slices.DeleteFunc(node.Children, func(child *pmdoc.Node) bool {
							return child.Type == "paragraph" && pmdoc.TextContent(child) == "Between."
						})
						return true
					})
				})
				d.settle(t)
				d.require(t, onePlaceWant{drawn: row.drawn, quote: row.quote, names: stored.stored.names})
				if row.quote == stored.stored.quote {
					d.requireRefusedAccept(t, bob)
					return
				}
				if err := d.accept(bob); err != nil {
					t.Fatalf("accept the suggestion: %v", err)
				}
				left := pmdoc.TextContent(liveTree(t, service, d.artifactID))
				if strings.Contains(left, "blue") || strings.Contains(left, "sea") || !strings.Contains(left, "Intro.") || !strings.Contains(left, "Tail.") {
					t.Errorf("after the accept the document reads %q, want both pieces gone and the rest there", left)
				}
			})
		}
	}
}

func TestACommentStoredInPiecesKeepsEachOfThem(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	afterAnEdit := func(want onePlaceWant) onePlaceWant {
		want.drawn = strings.Replace(want.drawn, "Tail.", "End.", 1)
		return want
	}
	kinds := append([]onePlaceKind{onePlaceReplace}, onePlaceEveryRow[:4]...)
	for _, row := range onePlaceInPieces {
		t.Run(row.name, func(t *testing.T) {
			t.Run("a settlement, and one after a change of the first piece", func(t *testing.T) {
				d := row.store(t, service, kinds...)
				d.settle(t)
				d.require(t, row.stored)
				d.requireRefusedAccept(t, bob)
				d.peerEdits(t, row.change)
				d.settle(t)
				d.require(t, row.changed)
				if row.accepted == "" {
					d.requireRefusedAccept(t, bob)
					return
				}
				if err := d.accept(bob); err != nil {
					t.Fatalf("accept the replace: %v", err)
				}
				d.anchors = d.anchors[:1]
				d.requireDrawnUntilSettled(t, "after the accept", row.accepted)
			})
			t.Run("an accept before any settlement", func(t *testing.T) {
				row.store(t, service, onePlaceReplace).requireRefusedAccept(t, bob)
			})
			t.Run("an upload", func(t *testing.T) {
				d := row.store(t, service, onePlaceOpenComment, onePlaceOpenAsk, onePlaceReplace)
				d.upload(t, "Tail.", "End.")
				d.settle(t)
				d.require(t, afterAnEdit(row.stored))
			})
			t.Run("the first edit of a page", func(t *testing.T) {
				stored := row.store(t, service, kinds...)
				waitForLandedAppends(t, service, stored.artifactID)
				d, url := serveStored(t, stored)
				markdown, err := d.service.Text(context.Background(), d.artifactID)
				if err != nil {
					t.Fatalf("read the text that the page opens: %v", err)
				}
				reader := connectWithScope(t, url, d.artifactID, "bob", "read-write", markdown)
				writer := connectWithScope(t, url, d.artifactID, "alice", "read-write", markdown)
				editOnPage(t, writer, changeWords(slices.Index(strings.Split(row.stored.drawn, " | "), "Tail."), "Tail.", "End."))
				if err := reader.AwaitText(t, peerMarkdown, strings.Replace(markdown, "Tail.", "End.", 1)); err != nil {
					t.Fatalf("the other page: %v", err)
				}
				d.settle(t)
				d.require(t, afterAnEdit(row.stored))
			})
		})
	}
	t.Run("the close of the issue", func(t *testing.T) {
		service := newOnePlaceService(t)
		stored := make([]*onePlaceDocument, len(onePlaceInPieces))
		for index, row := range onePlaceInPieces {
			stored[index] = row.store(t, service, kinds...)
			waitForLandedAppends(t, service, stored[index].artifactID)
		}
		if err := service.SettleIssueDocuments(context.Background(), "DOC-1"); err != nil {
			t.Fatalf("settle the issue's documents before it closes: %v", err)
		}
		for index, row := range onePlaceInPieces {
			t.Run(row.name, func(t *testing.T) { stored[index].require(t, row.stored) })
		}
	})
}

func TestASettlementGivesNoRowTheWordsOfAnotherPieceAsItsQuote(t *testing.T) {
	t.Parallel()
	d := newOnePlaceDocument(t, newOnePlaceService(t), "Intro.\n\nblue sky\n\nTail.\n", "blue sky", onePlaceComments...)
	d.run(t, []onePlaceStep{
		{[]onePlaceEdit{splitBlock(1, "sky"), writeBehind(1, "Between."), changeWords(1, "blue ", "sky")},
			onePlaceWant{drawn: "Intro. | [sky] | Between. | [sky] | Tail.", quote: "blue sky", names: "block 1"}},
		{[]onePlaceEdit{changeWords(4, "Tail.", "End.")},
			onePlaceWant{drawn: "Intro. | [sky] | Between. | [sky] | End.", quote: "blue sky", names: "block 1"}},
	})
}

func TestAnUploadLeavesACommentOnItsOwnWordsAlone(t *testing.T) {
	t.Parallel()
	const pumps, three = "Intro.\n\nPumps\n\nPumps leak in winter.\n\nTail.\n", "Intro.\n\nred hen\n\nthe fox\n\nred sun\n\nTail.\n"
	const tail, alike = "Intro.\n\nblue sky\n\nred sun\n\nTail.\n", "Intro.\n\nblue sky\n\nblue sky\n\nTail.\n"
	behindOne, behindTwo := []onePlaceEdit{writeBehind(1, "Between.")}, []onePlaceEdit{writeBehind(2, "Between.")}
	const around = "Intro.\n\nblue sky\n\nred hill\n\ngreen sea\n\nTail.\n"
	code := []onePlaceEdit{writeParagraph(2, ""), func(_ *testing.T, tree *pmdoc.Node) {
		block := &pmdoc.Node{Type: "code_block", Children: []*pmdoc.Node{{Type: "text", Text: pmdoc.TextContent(tree.Children[3])}}}
		block.SetID(tree.Children[3].ID())
		tree.Children[3] = block
	}}
	notes, suggestions := []onePlaceKind{onePlaceOpenComment, onePlaceOpenAsk}, []onePlaceKind{onePlaceReplace, onePlaceDelete}
	all := slices.Concat(notes, suggestions)
	service := newOnePlaceService(t)
	for _, row := range []struct {
		name, markdown string
		blocks         []int
		apart          []onePlaceEdit
		quote          string
		find, with     string
		want           onePlaceWant
		accepts        bool
		kinds          []onePlaceKind
	}{
		{"a word changed in a paragraph beside it that begins with its words", pumps, []int{1, 2}, behindOne, "Pumps",
			"in winter", "in summer", onePlaceWant{drawn: "Intro. | [Pumps] | Between. | Pumps leak in summer. | Tail.", quote: "Pumps"}, true, all},
		{"the same in a list", "Intro.\n\n- Pumps\n- Pumps leak in winter.\n\nTail.\n", []int{1, 2}, behindOne, "Pumps",
			"in winter", "in summer", onePlaceWant{drawn: "Intro. | [Pumps] | Between. | Pumps leak in summer. | Tail.", quote: "Pumps"}, true, all},
		{"the same in a table row", "Intro.\n\n| h1 | h2 |\n| :--- | :--- |\n| Pumps | Pumps leak in winter. |\n\nTail.\n", []int{3, 4}, []onePlaceEdit{pasteUnmarked(3, "Pumps", " today")}, "Pumps",
			"in winter", "in summer", onePlaceWant{drawn: "Intro. | h1 | h2 | [Pumps] today | Pumps leak in summer. | Tail.", quote: "Pumps"}, true, all},
		{"a word changed in a paragraph beside it without its words", strings.Replace(pumps, "Pumps leak", "Valves leak", 1), []int{1, 2}, behindOne, "Pumps",
			"in winter", "in summer", onePlaceWant{drawn: "Intro. | [Pumps] | Between. | Valves leak in summer. | Tail.", quote: "Pumps"}, true, all},

		{"the first of its two paragraphs changed", three, []int{1, 2, 3}, behindTwo, "red hen the fox",
			"red hen", "red old hen", onePlaceWant{drawn: "Intro. | red old hen | [the fox] | Between. | [red sun] | Tail.", quote: "the fox red sun"}, false, notes},
		{"the first of its two paragraphs changed", three, []int{1, 2, 3}, behindTwo, "red hen the fox",
			"red hen", "red old hen", onePlaceWant{drawn: "Intro. | red old hen | the fox | Between. | red sun | Tail.", quote: "red hen the fox"}, false, suggestions},
		{"the second of its two paragraphs changed", three, []int{1, 2, 3}, behindTwo, "red hen the fox",
			"the fox", "the old fox", onePlaceWant{drawn: "Intro. | [red hen] | the old fox | Between. | [red sun] | Tail.", quote: "red hen red sun"}, false, notes},
		{"the second of its two paragraphs changed", three, []int{1, 2, 3}, behindTwo, "red hen the fox",
			"the fox", "the old fox", onePlaceWant{drawn: "Intro. | red hen | the old fox | Between. | red sun | Tail.", quote: "red hen the fox"}, false, suggestions},
		{"both of its two paragraphs changed", three, []int{1, 2, 3}, behindTwo, "red hen the fox",
			"red hen\n\nthe fox", "red old hen\n\nthe old fox", onePlaceWant{drawn: "Intro. | red old hen | the old fox | Between. | red sun | Tail.", quote: "red hen the fox"}, false, all},
		{"both of its two paragraphs deleted", three, []int{1, 2, 3}, behindTwo, "red hen the fox",
			"red hen\n\nthe fox\n\n", "", onePlaceWant{drawn: "Intro. | Between. | red sun | Tail.", quote: "red hen the fox"}, false, all},
		{"its paragraph changed", tail, []int{1, 2}, behindOne, "blue sky",
			"blue sky", "azure sky", onePlaceWant{drawn: "Intro. | azure sky | Between. | red sun | Tail.", quote: "blue sky"}, false, all},
		{"its paragraph deleted", tail, []int{1, 2}, behindOne, "blue sky",
			"blue sky\n\n", "", onePlaceWant{drawn: "Intro. | Between. | red sun | Tail.", quote: "blue sky"}, false, all},
		{"the first of two equal paragraphs changed", alike, []int{1, 2}, behindOne, "blue sky",
			"blue sky\n\nBetween.", "azure sky\n\nBetween.", onePlaceWant{drawn: "Intro. | azure sky | Between. | [blue sky] | Tail.", quote: "blue sky"}, false, notes},
		{"the first of two equal paragraphs changed", alike, []int{1, 2}, behindOne, "blue sky",
			"blue sky\n\nBetween.", "azure sky\n\nBetween.", onePlaceWant{drawn: "Intro. | azure sky | Between. | blue sky | Tail.", quote: "blue sky"}, false, suggestions},

		{"a line at the end, an empty paragraph and a code block between its paragraphs", around, []int{1, 2, 3}, code, "blue sky red hill green sea",
			"Tail.", "New.\n\nTail.", onePlaceWant{drawn: "Intro. | [blue sky] | [green sea] | New. | Tail.", quote: "blue sky red hill green sea"}, true, all},
		{"the paragraph before a code block changed", around, []int{1, 2, 3}, code, "blue sky red hill green sea",
			"blue sky", "azure sky", onePlaceWant{drawn: "Intro. | azure sky | [green sea] | Tail.", quote: "green sea"}, false, notes},
		{"the paragraph before a code block changed", around, []int{1, 2, 3}, code, "blue sky red hill green sea",
			"blue sky", "azure sky", onePlaceWant{drawn: "Intro. | azure sky | green sea | Tail.", quote: "blue sky red hill green sea"}, false, suggestions},
		{"the paragraph behind a code block changed", around, []int{1, 2, 3}, code, "blue sky red hill green sea",
			"green sea", "grey sea", onePlaceWant{drawn: "Intro. | [blue sky] | grey sea | Tail.", quote: "blue sky"}, true, all},
		{"the paragraphs before and behind a code block changed", around, []int{1, 2, 3}, code, "blue sky red hill green sea",
			"blue sky\n\n\n\n```\nred hill\n```\n\ngreen sea", "azure sky\n\n\n\n```\nred hill\n```\n\ngrey sea", onePlaceWant{drawn: "Intro. | azure sky | grey sea | Tail.", quote: "blue sky red hill green sea"}, false, all},
	} {
		for _, kind := range row.kinds {
			t.Run(kind.name+", "+row.name, func(t *testing.T) {
				d := onePlacePieces{markdown: row.markdown, blocks: row.blocks, apart: row.apart, stored: onePlaceWant{quote: row.quote}}.store(t, service, kind)
				d.upload(t, row.find, row.with)
				d.settle(t)
				d.require(t, row.want)
				if kind.suggests != "" && !row.accepts {
					d.requireRefusedAccept(t, model.Actor{Kind: "user", ID: "bob"})
				}
				d.peerEdits(t, changeWords(len(onePlaceTextblocks(liveTree(t, service, d.artifactID)))-1, "Tail.", "End."))
				d.settle(t)
				want := row.want
				want.drawn = strings.Replace(want.drawn, "Tail.", "End.", 1)
				d.require(t, want)
			})
		}
	}
}

func TestAnUploadPutsNoMarkOnWordsWithoutIt(t *testing.T) {
	t.Parallel()
	const paragraphs, one = "Intro.\n\nblue sky\n\ngreen sea\n\nTail.\n", "Intro.\n\nblue sky\n\nTail.\n"
	service := newOnePlaceService(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	inTheFirst, inTheSecond := pasteUnmarked(1, "blue ", "big "), pasteUnmarked(2, "green ", "deep ")
	for _, row := range []struct {
		name, markdown string
		blocks         []int
		pasted         []onePlaceEdit
		find, with     string
		drawn          string
	}{
		{"inside the first of two paragraphs", paragraphs, []int{1, 2}, []onePlaceEdit{inTheFirst},
			"Tail.", "End.", "Intro. | [blue ]big [sky] | [green sea] | End."},
		{"inside the second of two paragraphs", paragraphs, []int{1, 2}, []onePlaceEdit{inTheSecond},
			"Tail.", "End.", "Intro. | [blue sky] | [green ]deep [sea] | End."},
		{"inside the first of two list items", "Intro.\n\n- blue sky\n- green sea\n\nTail.\n", []int{1, 2}, []onePlaceEdit{inTheFirst},
			"Tail.", "End.", "Intro. | [blue ]big [sky] | [green sea] | End."},
		{"inside the first of two cells", "Intro.\n\n| h1 | h2 |\n| :--- | :--- |\n| blue sky | green sea |\n\nTail.\n", []int{3, 4}, []onePlaceEdit{pasteUnmarked(3, "blue ", "big ")},
			"Tail.", "End.", "Intro. | h1 | h2 | [blue ]big [sky] | [green sea] | End."},
		{"inside its one paragraph", one, []int{1}, []onePlaceEdit{inTheFirst},
			"Tail.", "End.", "Intro. | [blue ]big [sky] | End."},
		{"inside the first of two paragraphs, which the upload changes", paragraphs, []int{1, 2}, []onePlaceEdit{inTheFirst, pasteUnmarked(1, "sky", " now")},
			"sky now", "sky then", "Intro. | [blue ]big [sky] then | [green sea] | Tail."},
		{"inside its one paragraph, which the upload changes", one, []int{1}, []onePlaceEdit{inTheFirst, pasteUnmarked(1, "sky", " now")},
			"sky now", "sky then", "Intro. | [blue ]big [sky] then | Tail."},
	} {
		for _, kind := range []onePlaceKind{onePlaceReplace, onePlaceDelete, onePlaceOpenComment, onePlaceOpenAsk} {
			for _, settled := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %s, a settlement before it %t", kind.name, row.name, settled), func(t *testing.T) {
					d := newOnePlaceText(t, service, row.markdown)
					d.anchorOnBlocks(t, kind, row.blocks...)
					d.peerEdits(t, row.pasted...)
					if settled {
						d.settle(t)
					}
					d.upload(t, row.find, row.with)
					if drawn := drawPlaces(liveTree(t, service, d.artifactID), d.anchors[0].mark, d.anchors[0].id); drawn != row.drawn {
						t.Errorf("after the upload the marks stand on\n\t%s\nwant\n\t%s", drawn, row.drawn)
					}
					if kind.suggests != "" {
						d.requireRefusedAccept(t, bob)
					}
				})
			}
		}
	}
}

func TestAWordPastedIntoMarkedTextKeepsTheTextAndEachCommentOnIt(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	pasted := pasteUnmarked(1, "blue ", "zzbig ")
	for _, row := range []struct {
		name, quote       string
		edits             []onePlaceEdit
		find, with, drawn string
		accepted          string
	}{
		{"a pasted word", "blue sky", []onePlaceEdit{pasted}, "", "", "Intro. | A [blue ]zzbig [sky] over town. | Other. | Tail.", ""},
		{"a pasted word, an upload changes the paragraph beside it", "blue sky", []onePlaceEdit{pasted},
			"over town.", "over town today.", "Intro. | A [blue ]zzbig [sky] over town today. | Other. | Tail.", ""},
		{"a pasted word, which the upload changes", "blue sky", []onePlaceEdit{pasted},
			"zzbig", "zzbug", "Intro. | A [blue ]zzbug [sky] over town. | Other. | Tail.", ""},
		{"a pasted word, an upload changes another paragraph", "blue sky", []onePlaceEdit{pasted},
			"Tail.", "End.", "Intro. | A [blue ]zzbig [sky] over town. | Other. | End.", ""},
		{"a pasted word, a marked copy stands elsewhere", "blue sky", []onePlaceEdit{copyWords(1, "blue sky", 2, "Other."), pasted},
			"", "", "Intro. | A [blue ]zzbig [sky] over town. | Other.blue sky | Tail.", ""},
		{"a pasted word, deleted again", "blue sky", []onePlaceEdit{pasted, deleteWords(1, "zzbig ")},
			"", "", "Intro. | A [blue sky] over town. | Other. | Tail.", "Intro. | A [green] over town. | Other. | Tail."},
		{"a pasted space", "blue sky", []onePlaceEdit{pasteUnmarked(1, "blue ", " ")},
			"", "", "Intro. | A [blue ] [sky] over town. | Other. | Tail.", "Intro. | A [green] over town. | Other. | Tail."},
		{"a word of the quote without the mark", "blue zzbig sky", []onePlaceEdit{unmarkWords(1, "zzbig ")},
			"", "", "Intro. | A [blue ]zzbig [sky] over town. | Other. | Tail.", "Intro. | A [green] over town. | Other. | Tail."},
	} {
		for _, settled := range []string{"no settlement", "a settlement after each edit", "a settlement before the accept"} {
			if settled == "no settlement" && strings.Contains(row.name, "copy") {
				continue
			}
			t.Run(row.name+", "+settled, func(t *testing.T) {
				d := newOnePlaceText(t, service, "Intro.\n\nA "+row.quote+" over town.\n\nOther.\n\nTail.\n")
				kinds := []onePlaceKind{onePlaceReplace, onePlaceOpenComment, onePlaceOpenAsk}
				if row.find == "" {
					kinds = append(kinds, onePlaceResolvedComment)
				}
				for _, kind := range kinds {
					d.anchorOn(t, row.quote, kind)
				}
				for _, edit := range row.edits {
					d.peerEdits(t, edit)
					if settled == "a settlement after each edit" {
						d.settle(t)
					}
				}
				if row.find != "" {
					d.upload(t, row.find, row.with)
				}
				if settled == "a settlement before the accept" {
					d.settle(t)
				}
				d.requireDrawn(t, "before the accept", row.drawn)
				if row.accepted == "" {
					d.requireRefusedAccept(t, bob)
					d.settle(t)
					d.requireDrawn(t, "after the refused accept", row.drawn)
				} else {
					if err := d.accept(bob); err != nil {
						t.Fatalf("accept the suggestion: %v", err)
					}
					d.anchors = d.anchors[1:]
					d.requireDrawn(t, "after the accept", row.accepted)
					d.settle(t)
				}
				for _, anchor := range d.anchors {
					if stored := d.row(t, anchor); stored.orphaned || row.accepted == "" && stored.quote != row.quote {
						t.Errorf("%s is %s, want it on its own words %q", anchor.name, stored.raw, row.quote)
					}
				}
			})
		}
	}
}

func TestAnUploadThatWrapsOneParagraphOfACommentLeavesEachMarkOnItsWords(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	const drawn = "Intro. | [blue sky] | [green sea now] | Tail."
	for _, row := range []struct{ name, markdown, find, with, drawn string }{
		{"the first out of a quote block", "> blue sky\n\ngreen sea", "> blue sky", "blue sky", drawn},
		{"the first into a quote block", "blue sky\n\ngreen sea", "blue sky", "> blue sky", drawn},
		{"the last out of a quote block", "blue sky\n\n> green sea", "> green sea now", "green sea now", drawn},
		{"the last into a quote block", "blue sky\n\ngreen sea", "green sea now", "> green sea now", drawn},
		{"the last one list level down", "- blue sky\n- green sea", "- green sea now", "  - green sea now", drawn},
		{"the last one list level up", "- blue sky\n  - green sea", "  - green sea now", "- green sea now", drawn},
		{"the middle of three into a quote block", "blue sky\n\ngreen sea\n\nred sun", "green sea now", "> green sea now", "Intro. | [blue sky] | [green sea now] | [red sun] | Tail."},
	} {
		for _, kind := range []onePlaceKind{onePlaceReplace, onePlaceDelete, onePlaceOpenComment, onePlaceOpenAsk} {
			for _, settled := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, %s, a settlement before it %t", kind.name, row.name, settled), func(t *testing.T) {
					d := newOnePlaceText(t, service, "Intro.\n\n"+row.markdown+"\n\nTail.\n")
					d.anchorOnBlocks(t, kind, markedBlocks(row.drawn)...)
					d.peerEdits(t, changeWords(2, "sea", "sea now"))
					if settled {
						d.settle(t)
					}
					d.upload(t, row.find, row.with)
					d.requireDrawn(t, "after the upload", row.drawn)
					if kind.suggests == "" {
						return
					}
					if err := d.accept(bob); err != nil {
						t.Fatalf("accept %s: %v", kind.name, err)
					}
					left := withoutSpace(strings.ReplaceAll(drawPlaces(liveTree(t, service, d.artifactID), "", ""), "|", ""))
					if want := "Intro." + kind.with + "Tail."; left != want {
						t.Errorf("the accept of %s left the text %q, want %q", kind.name, left, want)
					}
				})
			}
		}
	}
}

func TestARowThatKeptItsWholeQuoteKeepsEachPieceOfIt(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	for _, row := range onePlaceInPieces {
		t.Run(row.name, func(t *testing.T) {
			d := newOnePlaceText(t, service, row.markdown)
			for _, kind := range []onePlaceKind{onePlaceResolvedComment, onePlaceAnsweredAsk} {
				d.anchorOnBlocks(t, kind, row.blocks...)
			}
			d.peerEdits(t, row.apart...)
			d.settle(t)
			d.require(t, row.stored)
		})
	}
}

func TestACopyOfAllTheListItemsOfACommentLosesItsMark(t *testing.T) {
	t.Parallel()
	const list = "Intro.\n\n- blue sky\n- green sea\n\nTail.\n"
	for _, row := range []struct {
		name  string
		to    int
		drawn string
	}{
		{"above it", 0, "blue sky | green sea | Intro. | [blue sky] | [green sea] | Tail."},
		{"below it", 3, "Intro. | [blue sky] | [green sea] | Tail. | blue sky | green sea"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := newOnePlaceText(t, newOnePlaceService(t), list)
			for _, kind := range append([]onePlaceKind{onePlaceReplace}, onePlaceComments...) {
				d.anchorOnBlocks(t, kind, 1, 2)
			}
			d.settle(t)
			d.peerEdits(t, copyBlock(1, row.to, func(copied *pmdoc.Node) {
				pmdoc.Walk(copied, func(node *pmdoc.Node) bool {
					if node.ID() != "" {
						freshBlockID(node)
					}
					return true
				})
			}))
			d.settle(t)
			d.require(t, onePlaceWant{drawn: row.drawn, quote: "blue sky green sea", names: "bullet_list"})
			if err := d.accept(model.Actor{Kind: "user", ID: "bob"}); err != nil {
				t.Errorf("accept the suggestion: %v", err)
			}
		})
	}
}

func TestOnlyTextThatIsTheQuoteIsACopy(t *testing.T) {
	t.Parallel()
	const one, two = "Intro.\n\nblue sky\n\nTail.\n", "Intro.\n\nblue sky\n\nblue sky\n\nTail.\n"
	apart := []onePlaceEdit{pasteUnmarked(1, "blue ", "big ")}
	for _, row := range []struct {
		name  string
		row   onePlacePieces
		copy  onePlaceEdit
		wants onePlaceWant
	}{
		{"the quote with its space at the end", onePlacePieces{markdown: one, blocks: []int{1}, apart: apart, stored: onePlaceWant{quote: "blue "}}, copyWords(1, "blue ", 0, "Intro."),
			onePlaceWant{drawn: "Intro.blue  | [blue ]big [sky] | Tail.", quote: "blue", names: "block 1"}},
		{"the quote without its space at the end", onePlacePieces{markdown: one, blocks: []int{1}, apart: apart, stored: onePlaceWant{quote: "blue "}}, copyWords(1, "blue", 0, "Intro."),
			onePlaceWant{drawn: "Intro.[blue] | [blue ]big [sky] | Tail.", quote: "blue", names: "block 1"}},
		{"two paragraphs that are the quote, and no named block", onePlacePieces{markdown: two, blocks: []int{1, 2}, stored: onePlaceWant{quote: "blue sky"}}, writeBehind(1, "Between."),
			onePlaceWant{drawn: "Intro. | [blue sky] | Between. | [blue sky] | Tail.", quote: "blue sky"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			d := row.row.store(t, newOnePlaceService(t), onePlaceEveryRow...)
			d.peerEdits(t, row.copy)
			d.settle(t)
			d.require(t, row.wants)
			for _, anchor := range d.anchors {
				if stored := d.row(t, anchor); stored.quote != anchor.quote {
					t.Errorf("the quote of %s = %q, want %q as it was stored", anchor.name, stored.quote, anchor.quote)
				}
			}
		})
	}
}

//nolint:paralleltest // it counts the bytes the process allocates (runtime.ReadMemStats), which a test beside it would add to.
func TestManyCommentsOnOneMarkAreSearchedOnce(t *testing.T) {
	const paragraphs, comments = 2_000, 100
	mark := pmdoc.Mark{Type: string(MarkComment), Attrs: testRecordMarkAttrs("c1", "user:alice")}
	tree := &pmdoc.Node{Type: "doc"}
	for range paragraphs {
		tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "blue", Marks: []pmdoc.Mark{mark}}, {Type: "text", Text: " sky"}}})
	}
	allocated := func(comments int, quoteOf func(index int) string) uint64 {
		rows := make([]anchoredMark, comments)
		for index := range rows {
			rows[index] = anchoredMark{id: uploadCommentID(index), markType: mark.Type, anchor: model.Anchor{MarkID: "c1", Quote: quoteOf(index)}}
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		decision, err := decidePlaces(tree, rows)
		runtime.ReadMemStats(&after)
		if err != nil || decision.outside || len(decision.doubtful) > 0 {
			t.Fatalf("%d comments on one mark: %v, marks taken off: %t, %d rows in doubt; want each to keep every mark", comments, err, decision.outside, len(decision.doubtful))
		}
		return after.TotalAlloc - before.TotalAlloc
	}
	equal := func(int) string { return "blue" }
	one, many := allocated(1, equal), allocated(comments, equal)
	apart := allocated(comments, func(index int) string { return strings.Repeat("blue ", index) + "blue" })
	t.Logf("%d marked paragraphs: 1 comment %d bytes, %d comments %d bytes, with quotes of their own %d", paragraphs, one, comments, many, apart)
	if many > 2*one {
		t.Errorf("%d comments on one mark allocated %d bytes, more than 2 times the %d of one comment", comments, many, one)
	}
	if apart < 10*one {
		t.Errorf("%d comments with quotes of their own allocated %d bytes, less than 10 times the %d of one comment: the test does not count the searches", comments, apart, one)
	}
}
