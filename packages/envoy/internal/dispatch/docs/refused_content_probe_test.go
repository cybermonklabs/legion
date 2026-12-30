package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	readPointGuardProse = "Alpha paragraph holds enough words to edit without touching its neighbours.\n\n" +
		"Bravo paragraph holds enough words to edit without touching its neighbours.\n\n" +
		"Charlie paragraph holds enough words to edit without touching its neighbours.\n\n" +
		"Delta paragraph holds enough words to edit without touching its neighbours.\n"
	readPointGuardNewParagraph = "Foxtrot paragraph a browser typed with no block id yet."
)

var (
	readPointGuardAgent = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
)

func readPointGuardService(t *testing.T) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, readPointGuardProse)
	return service, artifactID
}

func readPointGuardWarmService(t *testing.T) (*Service, string) {
	t.Helper()
	service, artifactID := readPointGuardService(t)
	readPointGuardLoadRoom(t, service, artifactID)
	return service, artifactID
}

func readPointGuardLoadRoom(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
}

func readPointGuardBrowserWrites(t *testing.T, service *Service, artifactID, phrase string, write func(*crdt.Transaction, *crdt.YXmlText)) {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident, so no browser can type into it")
	}
	peer := crdt.New()
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatalf("sync the browser from the room: %v", err)
	}
	synced := peer.StateVector()
	var run *crdt.YXmlText
	peer.GetXmlFragment(fragmentName).EachChild(func(_ int, child crdt.XMLNode) bool {
		element, isElement := child.(*crdt.YXmlElement)
		if !isElement {
			return true
		}
		element.EachChild(func(_ int, inner crdt.XMLNode) bool {
			if text, isText := inner.(*crdt.YXmlText); isText && strings.Contains(text.ToString(), phrase) {
				run = text
			}
			return run == nil
		})
		return run == nil
	})
	if run == nil {
		t.Fatalf("no text run of the room holds %q", phrase)
	}
	peer.Transact(func(txn *crdt.Transaction) { write(txn, run) })
	if err := crdt.ApplyUpdateV1(room, crdt.EncodeStateAsUpdateV1(peer, synced), "peer"); err != nil {
		t.Fatalf("apply the browser's commit to the room: %v", err)
	}
}

func readPointGuardBrowserAddsParagraph(t *testing.T, service *Service, artifactID, text string) {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("the document's room is not resident, so no browser can type into it")
	}
	peer := crdt.New()
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		t.Fatalf("sync the browser from the room: %v", err)
	}
	synced := peer.StateVector()
	fragment := peer.GetXmlFragment(fragmentName)
	end := fragment.Len()
	peer.Transact(func(txn *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		fragment.InsertElement(txn, end, paragraph)
		run := crdt.NewYXmlText()
		paragraph.InsertText(txn, 0, run)
		run.Insert(txn, 0, text, nil)
	})
	if err := crdt.ApplyUpdateV1(room, crdt.EncodeStateAsUpdateV1(peer, synced), "peer"); err != nil {
		t.Fatalf("apply the browser's new paragraph to the room: %v", err)
	}
}

// TestAnEditOfTheSameTextOverABlockWithNoID: an edit leaves its text as it was and writes the id that
// another block lacked. A document's token holds no block id, so the edit answers that nothing changed.
func TestAnEditOfTheSameTextOverABlockWithNoID(t *testing.T) {
	t.Parallel()
	for _, named := range []bool{false, true} {
		t.Run(fmt.Sprintf("names the document it read %t", named), func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointGuardWarmService(t)
			readPointGuardBrowserAddsParagraph(t, service, artifactID, readPointGuardNewParagraph)
			added := func() *pmdoc.Node {
				t.Helper()
				tree, err := treeOf(service.srv.GetDoc(artifactID))
				if err != nil {
					t.Fatalf("read the live document: %v", err)
				}
				return tree.Children[len(tree.Children)-1]
			}
			if id := added().ID(); id != "" {
				t.Fatalf("the added paragraph has id %q before the edit, want none", id)
			}
			token, err := service.currentToken(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read the document's token: %v", err)
			}
			var precondition *model.EditPrecondition
			if named {
				precondition = &model.EditPrecondition{Document: token}
			}
			var outcome EditOutcome
			if err := joinedWrite(service, func(ctx context.Context) (err error) {
				outcome, err = service.ApplyOps(ctx, artifactID, []model.EditOp{{
					Op: "replace", Find: "Bravo paragraph holds", With: "Bravo paragraph holds",
				}}, readPointGuardAgent, precondition)
				return err
			}); err != nil {
				t.Fatalf("write the same text: %v", err)
			}
			if outcome.Changed || outcome.Token != token || !slices.Equal(outcome.Unchanged, []int{0}) {
				t.Errorf("the edit answers changed %t, token %q and unchanged operations %v, want false, %q and [0]", outcome.Changed, outcome.Token, outcome.Unchanged, token)
			}
			if last := added(); last.ID() == "" || pmdoc.TextContent(last) != readPointGuardNewParagraph {
				t.Errorf("the added paragraph has id %q and text %q, want a new id and its own text", last.ID(), pmdoc.TextContent(last))
			}
		})
	}
}

// TestAnEditBesideContentTheStrictReaderRefuses: a browser leaves an embed in one paragraph, which a
// read of the document passes over and the reader of a whole write refuses. An edit of another
// paragraph is refused, and one that deletes the paragraph is taken. While a block has no id, an
// edit that names the document it read reads all of it with that reader, so it refuses both.
func TestAnEditBesideContentTheStrictReaderRefuses(t *testing.T) {
	t.Parallel()
	const (
		holder  = "Charlie paragraph holds"
		refusal = "unsupported Yjs text embed string"
	)
	for _, named := range []bool{false, true} {
		for _, unstamped := range []bool{false, true} {
			t.Run(fmt.Sprintf("names the document it read %t/a block has no id %t", named, unstamped), func(t *testing.T) {
				t.Parallel()
				service, artifactID := readPointGuardWarmService(t)
				readPointGuardBrowserWrites(t, service, artifactID, holder, func(txn *crdt.Transaction, run *crdt.YXmlText) {
					run.InsertEmbed(txn, 0, "an embedded string", nil)
				})
				if unstamped {
					readPointGuardBrowserAddsParagraph(t, service, artifactID, readPointGuardNewParagraph)
				}
				tree, err := service.docTree(context.Background(), artifactID)
				if err != nil {
					t.Fatalf("read the document: %v", err)
				}
				apply := func(op model.EditOp) error {
					var precondition *model.EditPrecondition
					if named {
						token, err := service.currentToken(context.Background(), artifactID)
						if err != nil {
							t.Fatalf("read the document's token: %v", err)
						}
						precondition = &model.EditPrecondition{Document: token}
					}
					return joinedWrite(service, func(ctx context.Context) error {
						_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{op}, readPointGuardAgent, precondition)
						return err
					})
				}
				strict := named && unstamped
				requireRefused := func(what string, err error) {
					t.Helper()
					if err == nil || !strings.Contains(err.Error(), refusal) || errors.Is(err, ErrDocSchema) != strict || errors.Is(err, pmdoc.ErrSchema) == strict {
						t.Errorf("%s answers %v, want the refusal %q, with the document's own class %t", what, err, refusal, strict)
					}
				}
				requireRefused("an edit of another paragraph", apply(model.EditOp{Op: "replace", Find: "Bravo paragraph holds", With: "Bravo paragraph now holds"}))
				err = apply(model.EditOp{Op: "delete", Block: tree.Children[2].ID()})
				if strict {
					requireRefused("the deletion", err)
					return
				}
				if err != nil {
					t.Fatalf("delete the paragraph that holds the embed: %v", err)
				}
				if live := documentText(t, service, artifactID); strings.Contains(live, holder) || !strings.Contains(live, "Bravo paragraph holds") {
					t.Errorf("the document renders\n%s\nwant every paragraph but the deleted one", live)
				}
			})
		}
	}
}
