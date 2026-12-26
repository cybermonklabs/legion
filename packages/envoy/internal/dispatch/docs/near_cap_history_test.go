package docs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// nearCapHTML is how many paragraphs, each the text x and an HTML value `~~~`, the last tree of a
// history nearCapHistory builds holds: each one's spelling rewrites its paragraph, so the rewrite of
// them all adds that many structs or more. The value follows text so that the release before reads
// it back inside its own paragraph: an API write beside it is then judged as that release judges
// it, and taken. Alone in its paragraph, `~~~` would open a fence there, and that release refuses
// every write that changes the blocks after it.
const nearCapHTML = 20

// nearCapHistory stores a history of artifactID whose state holds maxUpdateItems structs less what
// room answers for its last tree (none for a nil room). It is built as
// TestAnUploadPastTheDecodeCapRebuildsTheDocument builds one - versions of letter paragraphs each
// written over the last in a scratch document (pmdoc.Update), stored as one update - with a last
// tree of nearCapHTML paragraphs each the text x and an HTML value `~~~`, then a paragraph, the
// blocks of extra, a paragraph of padding text, and filler paragraphs and the deletions of
// characters of the padding that bring the state to the count, one struct at a time at the end.
// It returns that last tree.
func nearCapHistory(t *testing.T, service *Service, artifactID string, room func(last *pmdoc.Node) int, extra ...*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	return nearCapHistoryHolding(t, service, artifactID, nearCapHTML, room, extra...)
}

// nearCapHistoryHolding is nearCapHistory whose last tree opens with html paragraphs of the text x
// and an HTML value `~~~` (htmlAfterText) in place of nearCapHTML.
func nearCapHistoryHolding(t *testing.T, service *Service, artifactID string, html int, room func(last *pmdoc.Node) int, extra ...*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	write := func(doc *crdt.Doc, tree *pmdoc.Node) { writeTreeInto(t, doc, tree) }
	var fixed []*pmdoc.Node
	for range html {
		fixed = append(fixed, htmlAfterText())
	}
	fixed = append(fixed, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "after"}}})
	fixed = append(fixed, extra...)
	padding := []byte("p" + strings.Repeat("abcdefghij", 10))
	kept := slices.Repeat([]bool{true}, len(padding))
	paddingNode := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text"}}}
	var fillers []*pmdoc.Node
	last := func(fillerCount int) *pmdoc.Node {
		var text strings.Builder
		for index, char := range padding {
			if kept[index] {
				text.WriteByte(char)
			}
		}
		paddingNode.Children[0].Text = text.String()
		for len(fillers) < fillerCount {
			fillers = append(fillers, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "f"}}})
		}
		tree := &pmdoc.Node{Type: "doc", Children: append(append(slices.Clone(fixed), paddingNode), fillers[:fillerCount]...)}
		pmdoc.EnsureBlockIDs(tree)
		return tree
	}
	target := maxUpdateItems
	if room != nil {
		target -= room(last(0))
	}

	writer := crdt.New(crdt.WithClientID(7))
	version := func(index int) *pmdoc.Node {
		return parsed(t, strings.Repeat(string(rune('a'+index%26))+"\n\n", 4096))
	}
	write(writer, version(0))
	first := writer.StructCount()
	write(writer, version(1))
	added := writer.StructCount() - first
	for index := 2; writer.StructCount()+2*added < target; index++ {
		write(writer, version(index))
	}
	fillerCount := 0
	write(writer, last(fillerCount))
	for per := 0; ; {
		gap := target - writer.StructCount()
		if per > 0 && gap < 2*per+8 {
			break
		}
		step := 1
		if per > 0 {
			step = (gap - per - 8) / per
		}
		before := writer.StructCount()
		fillerCount += step
		write(writer, last(fillerCount))
		if per == 0 {
			per = writer.StructCount() - before
		}
	}
	interior := 1
	for steps := 0; writer.StructCount() < target; steps++ {
		if steps == 32 {
			t.Fatalf("the history holds %d structs after %d deletions, want %d", writer.StructCount(), steps, target)
		}
		if target-writer.StructCount() >= 2 {
			kept[interior] = false
			interior += 2
		} else {
			kept[len(kept)-1] = false
		}
		write(writer, last(fillerCount))
	}
	if count := writer.StructCount(); count != target {
		t.Fatalf("the history holds %d structs, want %d", count, target)
	}
	tree := last(fillerCount)
	stored := crdt.EncodeStateAsUpdateV1(writer, nil)
	writer = nil
	replay := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(replay, stored, nil); err != nil {
		t.Fatalf("the history does not decode: %v", err)
	}
	if count := replay.StructCount(); count != target {
		t.Fatalf("the history replays as %d structs, want the %d it was written with", count, target)
	}
	replay = nil
	appendUpdates(t, NewPgVersioned(service.store), artifactID, stored)
	return tree
}

// writeTreeInto writes tree into doc's document fragment in one transaction (pmdoc.Update).
func writeTreeInto(t *testing.T, doc *crdt.Doc, tree *pmdoc.Node) {
	t.Helper()
	fragment := doc.GetXmlFragment(fragmentName)
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		t.Fatalf("write a tree: %v", err)
	}
}

// insertRoom is the room nearCapHistory leaves for an insert of inserted after its last tree: the
// structs a write of that tree with inserted after it adds, and half of nearCapHTML more, so the
// insert as written fits and its spelling's rewrite of every HTML value too does not.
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

// titleFallbackRoom is the room nearCapHistory leaves for an insert of inserted after its last tree
// that the fallback of each of that tree's link titles passes by one struct: the structs a write of
// that tree with inserted after it adds, each title's line feeds spaces (withSpacedTitles), less
// one, so the insert as written fits and its spelling within the byte bound does not.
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

// deletedText stores a history of artifactID whose clock sum passes maxUpdateItems through long
// text written and deleted, while its structs stay far under it, its tree holding an HTML value
// `~~~` before a paragraph, each block with its id.
func deletedText(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	long := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: strings.Repeat("long ", maxUpdateItems/5+1024)}}}}}
	pmdoc.EnsureBlockIDs(long)
	storeTrees(t, service, artifactID, long, htmlBeforeAParagraph())
}

// storeTrees stores a history of artifactID that writes each of trees in turn in a scratch document
// of client 7, as one update.
func storeTrees(t *testing.T, service *Service, artifactID string, trees ...*pmdoc.Node) {
	t.Helper()
	writer := crdt.New(crdt.WithClientID(7))
	for _, tree := range trees {
		writeTreeInto(t, writer, tree)
	}
	appendUpdates(t, NewPgVersioned(service.store), artifactID, crdt.EncodeStateAsUpdateV1(writer, nil))
}

// htmlNode is an inline HTML node of value.
func htmlNode(value string) *pmdoc.Node {
	return &pmdoc.Node{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some(value)}}}
}

// htmlAfterText is a paragraph of the text x and an HTML value `~~~`, as nearCapHistory writes each
// of its HTML values.
func htmlAfterText() *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "x"}, htmlNode("~~~")}}
}

// htmlBeforeAParagraph is a tree holding an HTML value `~~~` before a paragraph, with block ids.
func htmlBeforeAParagraph() *pmdoc.Node {
	tree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{htmlNode("~~~")}},
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "after"}}},
	}}
	pmdoc.EnsureBlockIDs(tree)
	return tree
}

// withHTMLParagraph is tree with a paragraph holding an HTML node of value after its blocks, given
// a block id as a browser's editor gives each block it adds.
func withHTMLParagraph(tree *pmdoc.Node, value string) *pmdoc.Node {
	tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{htmlNode(value)}})
	pmdoc.EnsureBlockIDs(tree)
	return tree
}

// holdsHTML reports whether tree holds an HTML node of value.
func holdsHTML(tree *pmdoc.Node, value string) bool {
	held := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		html, ok := node.Attrs.Core.(pmdoc.HTMLAttrs)
		held = node.Type == "html" && ok && html.Value.Value() == value
		return !held
	})
	return held
}

// holdsTitle reports whether tree holds a link whose title is title.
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

// titledParagraph is a paragraph holding a link whose title is title, as a browser's editor writes a
// title holding a line feed.
func titledParagraph(title string) *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
		{Type: "text", Text: "see "},
		{Type: "text", Text: "x", Marks: []pmdoc.Mark{{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some(title)}}}}},
	}}
}

// nearBoundText is a paragraph of plain text 48 KiB short of pmdoc.MaxDocumentBytes, one struct in
// a history however long: the rest of a near-cap history's last tree, its fillers among them, and a
// paragraph a row sizes (paddedParagraph) take the document to within a few bytes of the bound.
func nearBoundText() *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: strings.Repeat("filler ", (pmdoc.MaxDocumentBytes-48<<10)/7) + "end"}}}
}

// paddedParagraph is text and as many x after it as bring measure of tree, with a paragraph of
// them after its blocks, to want bytes.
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

// nearCapStoredTree is the stored history's tree, read in newDocumentCopy, which fails unless it
// decodes.
func nearCapStoredTree(t *testing.T, service *Service, artifactID string) *pmdoc.Node {
	t.Helper()
	loaded, err := NewPgVersioned(service.store).Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load the stored history: %v", err)
	}
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
		t.Fatalf("the stored history does not decode: %v", err)
	}
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// historyHead is the lowest stored update version of a document and the count of its retired
// clients, which a rebuild would replace and add to.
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

// requireHistoryKept fails unless artifactID's stored history was neither replaced nor given a
// retired client since head, and it decodes.
func requireHistoryKept(t *testing.T, service *Service, artifactID string, head historyHead) {
	t.Helper()
	if now := historyHeadOf(t, service, artifactID); now != head {
		t.Fatalf("the stored history's head is %+v, was %+v: it was rebuilt", now, head)
	}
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

// heldAs is tree as a document holds it: written into a scratch document and read back, which joins
// the adjacent text a spelling leaves where it replaced a node with text.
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

// withNamedLosses is a copy of tree with the losses the near-cap rows name: each HTML node is the
// text of its value, and each line feed of a link's title a space.
func withNamedLosses(tree *pmdoc.Node) *pmdoc.Node {
	return withSpacedTitles(tree, true)
}

// withSpacedTitles is a copy of tree with each line feed of a link's title a space and, where
// htmlText is set, each HTML node the text of its value.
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

// namedLossRendering is the rendering of tree with each link title's line feeds spaces
// (withSpacedTitles), as long as the base's rendering of tree: the base writes a title's line
// feeds as they stand, in the bytes the spaces take, and an HTML value after text in the bytes this
// build's nearest spelling writes it in.
func namedLossRendering(tree *pmdoc.Node) (string, error) {
	return pmdoc.Render(withSpacedTitles(tree, false))
}
