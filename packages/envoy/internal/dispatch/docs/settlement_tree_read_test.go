package docs

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func settlementTreeReads(t *testing.T, at corpusRoom) error {
	t.Helper()
	state, point, _, err := at.service.readPoint(at.room, at.live)
	if err != nil {
		t.Fatalf("%s: read the room's point: %v", at.stage, err)
	}
	want, wantErr := stateTree(state)
	got, gotPoint, _, gotErr := at.service.treePoint(at.room, at.live)
	if describeError(gotErr) != describeError(wantErr) {
		t.Fatalf("%s: the tree read answered %s, want the read point's %s", at.stage, describeError(gotErr), describeError(wantErr))
	}
	if gotPoint != point {
		t.Fatalf("%s: the tree read stands at %+v, want the read point's %+v", at.stage, gotPoint, point)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: the tree read's tree is not the read point's:\n got %s\nwant %s", at.stage, treeMarkdown(got), treeMarkdown(want))
	}
	return gotErr
}

func describeError(err error) string {
	if err == nil {
		return "no error"
	}
	return fmt.Sprintf("%T: %v", err, err)
}

// A room is driven through the corpus (driveCorpusRooms), read at each point the driver compares
// at: before the room's first transaction and after each of its browser edits.
func TestTheSettlementTreeReadMatchesTheReadPointsTreeAcrossTheCorpus(t *testing.T) {
	t.Parallel()
	reads, documents := driveCorpusRooms(t, func(t *testing.T, at corpusRoom) {
		if err := settlementTreeReads(t, at); err != nil {
			t.Fatalf("%s: both reads of a corpus document answered %s, want the tree", at.stage, describeError(err))
		}
	})
	t.Logf("%d reads compared over %d corpus documents", reads, documents)
}

// A room whose document is outside the schema or holds an element this build cannot read:
// treePoint, readPoint (through stateTree) and liveTree refuse it alike, with OutsideSchemaError
// for an element outside the schema and NewerContentError for an unknown element.
func TestTheSettlementTreeReadOfARoomOutsideTheSchemaRefusesItAsTheReadPointDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		element string
		check   func(t *testing.T, what string, err error)
	}{
		{
			name:    "outside the schema",
			element: "callout",
			check: func(t *testing.T, what string, err error) {
				var outside *OutsideSchemaError
				if !errors.As(err, &outside) {
					t.Fatalf("%s answered %s, want OutsideSchemaError", what, describeError(err))
				}
			},
		},
		{
			name:    "newer content",
			element: "settlement_newer_block",
			check: func(t *testing.T, what string, err error) {
				var newer *NewerContentError
				if !errors.As(err, &newer) {
					t.Fatalf("%s answered %s, want NewerContentError", what, describeError(err))
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service := &Service{}
			live := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(live, newProofHistory(t, 1).write("## Heading\n\nA paragraph.\n"), nil); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			rendering := benchmarkRendering(t, service, "room", live)
			fragment := live.GetXmlFragment(fragmentName)
			live.Transact(func(txn *crdt.Transaction) {
				fragment.InsertElement(txn, 0, crdt.NewYXmlElement(row.element))
			})
			rendering.observe()

			err := settlementTreeReads(t, corpusRoom{service, rendering, "room", live, "a room " + row.name})
			row.check(t, "treePoint and readPoint", err)

			tree, liveErr := service.liveTree(live)
			if tree != nil {
				t.Fatalf("liveTree returned a tree for a room %s, want a refusal", row.name)
			}
			row.check(t, "liveTree", liveErr)
			if describeError(liveErr) != describeError(err) {
				t.Fatalf("liveTree answered %s, want treePoint's %s", describeError(liveErr), describeError(err))
			}
		})
	}
}

func editRoomDocument(t *testing.T, live *crdt.Doc, edit func(*pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	fragment := live.GetXmlFragment(fragmentName)
	tree, err := pmdoc.Read(fragment)
	if err != nil {
		t.Fatalf("read the room's tree to edit it: %v", err)
	}
	want := edit(tree)
	live.Transact(func(txn *crdt.Transaction) {
		if err := pmdoc.Update(txn, fragment, want); err != nil {
			t.Fatalf("write the edit into the room: %v", err)
		}
	})
}

func typeIntoLastParagraph(t *testing.T, live *crdt.Doc, text string) {
	t.Helper()
	target := lastParagraphText(t, live)
	live.Transact(func(txn *crdt.Transaction) { target.Insert(txn, 0, text, nil) })
}

func deleteFromLastParagraph(t *testing.T, live *crdt.Doc) {
	t.Helper()
	target := lastParagraphText(t, live)
	live.Transact(func(txn *crdt.Transaction) { target.Delete(txn, 0, 1) })
}

func lastParagraphText(t *testing.T, live *crdt.Doc) *crdt.YXmlText {
	t.Helper()
	texts := paragraphTexts(live)
	if len(texts) == 0 {
		t.Fatal("the room holds no paragraph text to type into")
	}
	return texts[len(texts)-1]
}

// A resident room the service serves, with the marks, the anchor and the table a real document
// carries: the service's settlement read (treePoint) is the read point's state decoded and read
// (atPoint, stateTree), at the same point in the same room instance.
func TestTheSettlementTreeReadOfAResidentRoomMatchesTheReadPointsTree(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "# Settlement read\n\n"+
		"A paragraph with **bold**, *emphasis*, `code`, a [link](https://example.com) and anchored words here.\n\n"+
		"| Column | Value |\n| --- | --- |\n| row | cell |\n| other | **cell** |\n\n"+
		"- first item\n- second item with `code`\n")
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: MarkComment, ID: "c-settlement-read", By: model.Actor{Kind: "user", ID: "alice"},
	}, "anchored words", nil); err != nil {
		t.Fatalf("anchor a comment: %v", err)
	}
	bob := model.Actor{Kind: "session", ID: "bob-session"}
	editAsConnectedPeer(t, service, artifactID, 1, bob, replaceRun("cell", "cell edited"))
	editAsConnectedPeer(t, service, artifactID, 2, bob, appendBlocks(t, "A line the browser typed.\n"))

	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatal("the room is not resident")
	}
	var encoded []byte
	point, _, _, err := service.atPoint(artifactID, live, func(_ roomPoint, view *crdt.ApplyView) {
		encoded = view.EncodeStateAsUpdateV1()
	})
	if err != nil {
		t.Fatalf("read the room's point: %v", err)
	}
	want, wantErr := stateTree(encoded)
	got, gotPoint, _, gotErr := service.treePoint(artifactID, live)
	if describeError(gotErr) != describeError(wantErr) {
		t.Fatalf("the tree read answered %s, want the read point's %s", describeError(gotErr), describeError(wantErr))
	}
	if gotPoint != point {
		t.Fatalf("the tree read is at %+v, want the read point's %+v", gotPoint, point)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the tree read's tree is not the read point's:\n got %s\nwant %s", treeMarkdown(got), treeMarkdown(want))
	}
	if anchors := marksOfType(got, string(MarkComment)); anchors != 1 {
		t.Fatalf("the read tree carries %d anchor marks, want the one the comment anchored", anchors)
	}
	markdown, err := documentMarkdown(got)
	if err != nil {
		t.Fatalf("render the read tree: %v", err)
	}
	for _, want := range []string{"| row | cell edited |", "A line the browser typed.", "**bold**"} {
		if !strings.Contains(markdown, want) {
			t.Fatalf("the read tree renders %q, want %q in it", markdown, want)
		}
	}
}

func marksOfType(tree *pmdoc.Node, name string) int {
	if tree == nil {
		return 0
	}
	count := 0
	for _, mark := range tree.Marks {
		if mark.Type == name {
			count++
		}
	}
	for _, child := range tree.Children {
		count += marksOfType(child, name)
	}
	return count
}
