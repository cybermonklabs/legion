package docs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const nearCapHTML = 20

func lowerItemCap(t *testing.T) {
	t.Helper()
	updateItemCap = 1 << 12
	testcleanup.Add(t, func() { updateItemCap = maxUpdateItems })
}

func nearCapHistory(t *testing.T, service *Service, artifactID string, room func(tree *pmdoc.Node) int, extra ...*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	return nearCapHistoryHolding(t, service, artifactID, nearCapHTML, room, extra...)
}

func nearCapHistoryHolding(t *testing.T, service *Service, artifactID string, html int, room func(tree *pmdoc.Node) int, extra ...*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	tree := &pmdoc.Node{Type: "doc"}
	for range html {
		tree.Children = append(tree.Children, htmlAfterText())
	}
	tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "after"}}})
	tree.Children = append(tree.Children, extra...)
	tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "p" + strings.Repeat("abcdefghij", 10)}}})
	pmdoc.EnsureBlockIDs(tree)
	target := updateItemCap
	if room != nil {
		target -= room(tree)
	}
	appendUpdates(t, NewPgVersioned(service.store), artifactID, historyOf(t, tree, target))
	return tree
}

func historyOf(t *testing.T, tree *pmdoc.Node, structs int) []byte {
	t.Helper()
	writer := crdt.New(crdt.WithClientID(7))
	writeTreeInto(t, writer, tree)
	blocks := writer.GetXmlFragment(fragmentName).Children()
	text := blocks[len(blocks)-1].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
	typed := structs - writer.StructCount()
	writer.Transact(func(txn *crdt.Transaction) {
		for range typed {
			text.Insert(txn, 0, "x", nil)
		}
		text.Delete(txn, 0, typed)
	})
	stored := crdt.EncodeStateAsUpdateV1(writer, nil)
	replay := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(replay, stored, nil); err != nil {
		t.Fatalf("the history does not decode: %v", err)
	}
	if written, replayed := writer.StructCount(), replay.StructCount(); written != structs || replayed != structs {
		t.Fatalf("the history holds %d structs and replays as %d, want %d", written, replayed, structs)
	}
	return stored
}

func writeTreeInto(t *testing.T, doc *crdt.Doc, tree *pmdoc.Node) {
	t.Helper()
	fragment := doc.GetXmlFragment(fragmentName)
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		t.Fatalf("write a tree: %v", err)
	}
}

func insertRoom(t *testing.T, inserted *pmdoc.Node) func(*pmdoc.Node) int {
	return func(last *pmdoc.Node) int {
		pmdoc.EnsureBlockIDs(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{inserted}})
		scratch := crdt.New()
		writeTreeInto(t, scratch, last)
		before := scratch.StructCount()
		writeTreeInto(t, scratch, &pmdoc.Node{Type: "doc", Children: append(slices.Clone(last.Children), inserted)})
		return scratch.StructCount() - before + nearCapHTML/2
	}
}

func titleFallbackRoom(t *testing.T, inserted *pmdoc.Node) func(*pmdoc.Node) int {
	return func(last *pmdoc.Node) int {
		pmdoc.EnsureBlockIDs(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{inserted}})
		scratch := crdt.New()
		writeTreeInto(t, scratch, last)
		before := scratch.StructCount()
		writeTreeInto(t, scratch, withSpacedTitles(&pmdoc.Node{Type: "doc", Children: append(slices.Clone(last.Children), inserted)}, false))
		return scratch.StructCount() - before - 1
	}
}

func deletedText(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	long := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: strings.Repeat("long ", maxUpdateItems/5+1024)}}}}}
	pmdoc.EnsureBlockIDs(long)
	storeTrees(t, service, artifactID, long, htmlBeforeAParagraph())
}

func storeTrees(t *testing.T, service *Service, artifactID string, trees ...*pmdoc.Node) {
	t.Helper()
	writer := crdt.New(crdt.WithClientID(7))
	for _, tree := range trees {
		writeTreeInto(t, writer, tree)
	}
	appendUpdates(t, NewPgVersioned(service.store), artifactID, crdt.EncodeStateAsUpdateV1(writer, nil))
}

func htmlNode(value string) *pmdoc.Node {
	return &pmdoc.Node{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some(value)}}}
}

func htmlAfterText() *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "x"}, htmlNode("~~~")}}
}

func htmlBeforeAParagraph() *pmdoc.Node {
	tree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{htmlNode("~~~")}},
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "after"}}},
	}}
	pmdoc.EnsureBlockIDs(tree)
	return tree
}

func withHTMLParagraph(tree *pmdoc.Node, value string) *pmdoc.Node {
	tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{htmlNode(value)}})
	pmdoc.EnsureBlockIDs(tree)
	return tree
}

func holdsHTML(tree *pmdoc.Node, value string) bool {
	held := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		html, ok := node.Attrs.Core.(pmdoc.HTMLAttrs)
		held = node.Type == "html" && ok && html.Value.Value() == value
		return !held
	})
	return held
}

func holdsTitle(tree *pmdoc.Node, title string) bool {
	held := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		for _, mark := range node.Marks {
			if link, ok := mark.Attrs.Core.(pmdoc.LinkAttrs); ok && mark.Type == "link" && link.Title.Value() == title {
				held = true
			}
		}
		return !held
	})
	return held
}

func titledParagraph(title string) *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
		{Type: "text", Text: "see "},
		{Type: "text", Text: "x", Marks: []pmdoc.Mark{{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some(title)}}}}},
	}}
}

func nearBoundText() *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: strings.Repeat("filler ", (pmdoc.MaxDocumentBytes-48<<10)/7) + "end"}}}
}

func paddedParagraph(t *testing.T, tree *pmdoc.Node, text string, want int, measure func(*pmdoc.Node) (string, error)) string {
	t.Helper()
	measured := func(text string) int {
		with := &pmdoc.Node{Type: "doc", Children: append(slices.Clone(tree.Children), &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}})}
		markdown, err := measure(with)
		if err != nil {
			t.Fatal(err)
		}
		return len(markdown)
	}
	pad := want - measured(text)
	if pad < 0 {
		t.Fatalf("the document is %d bytes with the paragraph %q, want at most %d", want-pad, text, want)
	}
	padded := text + strings.Repeat("x", pad)
	if got := measured(padded); got != want {
		t.Fatalf("the document is %d bytes with its padded paragraph, want %d", got, want)
	}
	return padded
}

func nearCapStoredTree(t *testing.T, service *Service, artifactID string) *pmdoc.Node {
	t.Helper()
	doc := loadDocument(t, NewPgVersioned(service.store), artifactID).Doc
	if structs := doc.StructCount(); structs > updateItemCap {
		t.Fatalf("the stored history holds %d structs, past the cap of %d", structs, updateItemCap)
	}
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

type historyHead struct{ first, retired int }

func historyHeadOf(t *testing.T, service *Service, artifactID string) historyHead {
	t.Helper()
	var head historyHead
	if err := service.store.Pool.QueryRow(context.Background(), `
		select coalesce(min(version), 0), (select count(*) from doc_retired_clients where artifact_id = $1)
		from doc_updates where artifact_id = $1
	`, artifactID).Scan(&head.first, &head.retired); err != nil {
		t.Fatalf("read the stored history's head: %v", err)
	}
	return head
}

func requireNotRebuilt(t *testing.T, service *Service, artifactID string, head historyHead) {
	t.Helper()
	if now := historyHeadOf(t, service, artifactID); now != head {
		t.Fatalf("the stored history's head is %+v, was %+v: it was rebuilt", now, head)
	}
}

func requireHistoryKept(t *testing.T, service *Service, artifactID string, head historyHead) {
	t.Helper()
	requireNotRebuilt(t, service, artifactID, head)
	nearCapStoredTree(t, service, artifactID)
}

func versionNumber(t *testing.T, service *Service, artifactID string) int {
	t.Helper()
	var number int
	if err := service.store.Pool.QueryRow(context.Background(), `select coalesce(max(number), 0) from artifact_versions where artifact_id = $1`, artifactID).Scan(&number); err != nil {
		t.Fatalf("read the latest version's number: %v", err)
	}
	return number
}

func heldAs(t *testing.T, tree *pmdoc.Node) *pmdoc.Node {
	t.Helper()
	doc := crdt.New()
	writeTreeInto(t, doc, tree)
	held, err := treeOf(doc)
	if err != nil {
		t.Fatal(err)
	}
	return held
}

func withNamedLosses(tree *pmdoc.Node) *pmdoc.Node {
	return withSpacedTitles(tree, true)
}

func withSpacedTitles(tree *pmdoc.Node, htmlText bool) *pmdoc.Node {
	if html, ok := tree.Attrs.Core.(pmdoc.HTMLAttrs); ok && htmlText && tree.Type == "html" {
		return &pmdoc.Node{Type: "text", Text: html.Value.Value()}
	}
	copied := *tree
	copied.Marks = slices.Clone(tree.Marks)
	for index, mark := range copied.Marks {
		if link, ok := mark.Attrs.Core.(pmdoc.LinkAttrs); ok && mark.Type == "link" && strings.Contains(link.Title.Value(), "\n") {
			link.Title = pmdoc.Some(strings.ReplaceAll(link.Title.Value(), "\n", " "))
			copied.Marks[index].Attrs.Core = link
		}
	}
	copied.Children = make([]*pmdoc.Node, len(tree.Children))
	for index, child := range tree.Children {
		copied.Children[index] = withSpacedTitles(child, htmlText)
	}
	return &copied
}

func namedLossRendering(tree *pmdoc.Node) (string, error) {
	return pmdoc.Render(withSpacedTitles(tree, false))
}
