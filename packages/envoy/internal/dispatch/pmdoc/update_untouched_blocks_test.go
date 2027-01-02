package pmdoc

import (
	"bytes"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

type blockEdit struct {
	t       *testing.T
	random  *rand.Rand
	touched map[string]bool
	remade  map[string]bool
	moves   int
	added   int
}

func newBlockEdit(t *testing.T, random *rand.Rand) *blockEdit {
	return &blockEdit{t: t, random: random, touched: map[string]bool{}, remade: map[string]bool{}}
}

func (e *blockEdit) touch(block *Node, remade bool) {
	if block.ID() != "" {
		e.touched[block.ID()] = true
		e.remade[block.ID()] = remade
	}
}

func (e *blockEdit) fresh(like *Node) *Node {
	e.added++
	block := cloneNode(like)
	named := 0
	Walk(block, func(node *Node) bool {
		switch {
		case len(node.Children) > 0 && node.Children[0].Type == "text":
			node.Children = []*Node{{Type: "text", Text: fmt.Sprintf("Added%d by the agent.", e.added)}}
			fallthrough
		case node.ID() != "":
			named++
			node.SetID(fmt.Sprintf("new-%d-%d", e.added, named))
		}
		return true
	})
	return block
}

func (e *blockEdit) insert(blocks []*Node, at int, like *Node) []*Node {
	return slices.Insert(blocks, at, e.fresh(like))
}

func (e *blockEdit) remove(blocks []*Node, at int) []*Node {
	e.touch(blocks[at], true)
	return slices.Delete(blocks, at, at+1)
}

func (e *blockEdit) move(blocks []*Node, from, to int) []*Node {
	e.moves++
	moved := blocks[from]
	return slices.Insert(e.remove(blocks, from), to, moved)
}

func (e *blockEdit) change(blocks []*Node, at int) []*Node {
	e.touch(blocks[at], false)
	runs := firstTextBlock(blocks[at]).Children
	runs[len(runs)-1].Text += " The agent adds this."
	return blocks
}

func (e *blockEdit) retype(blocks []*Node, at int) []*Node {
	e.touch(blocks[at], true)
	kinds := parsedBlocks(e.t, "# A heading\n\nA paragraph.\n")
	block := cloneNode(kinds[0])
	if blocks[at].Type == "heading" {
		block = cloneNode(kinds[1])
	}
	block.SetID(blocks[at].ID())
	block.Children = blocks[at].Children
	blocks[at] = block
	return blocks
}

func parsedBlocks(t *testing.T, markdown string) []*Node {
	t.Helper()
	tree, err := ParseWithBlockIDs(markdown, counterBlockIDs())
	if err != nil {
		t.Fatal(err)
	}
	return tree.Children
}

func firstTextBlock(node *Node) *Node {
	var found *Node
	Walk(node, func(child *Node) bool {
		if found == nil && len(child.Children) > 0 && child.Children[0].Type == "text" {
			found = child
		}
		return found == nil
	})
	return found
}

func commentEachBlock(tree *Node) {
	comments := 0
	Walk(tree, func(block *Node) bool {
		if len(block.Children) == 0 || block.Children[0].Type != "text" {
			return true
		}
		comments++
		words := block.Children[0]
		end := strings.IndexByte(words.Text+" ", ' ')
		id := fmt.Sprintf("comment-%d", comments)
		on := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(id), By: Some("user:alice")}}}
		parts := []*Node{{Type: "text", Text: words.Text[:end], Marks: []Mark{on}}}
		if end < len(words.Text) {
			parts = append(parts, &Node{Type: "text", Text: words.Text[end:]})
		}
		block.Children = slices.Concat(parts, block.Children[1:])
		return true
	})
}

func stayingBlocks(before, want *Node, remade map[string]bool) map[string]bool {
	first, next := blockIDCounts(before), blockIDCounts(want)
	staying := map[string]bool{}
	var within func(parent *Node)
	within = func(parent *Node) {
		for _, block := range parent.Children {
			if id := block.ID(); !remade[id] && first[id] == 1 && next[id] == 1 {
				staying[id] = true
				within(block)
			}
		}
	}
	within(before)
	return staying
}

func elementsByID(frag *crdt.YXmlFragment, into map[string]*crdt.YXmlElement) map[string]*crdt.YXmlElement {
	for _, child := range frag.Children() {
		if element, ok := child.(*crdt.YXmlElement); ok {
			if id, ok := element.GetAttribute(BlockIDAttr); ok {
				into[id] = element
			}
			elementsByID(&element.YXmlFragment, into)
		}
	}
	return into
}

func textsByID(tree *Node) map[string]string {
	texts := map[string]string{}
	Walk(tree, func(block *Node) bool {
		if block.ID() != "" && len(block.Children) > 0 && block.Children[0].Type == "text" {
			texts[block.ID()] = TextContent(block)
		}
		return true
	})
	return texts
}

func typeALetterInEach(t *testing.T, page *crdt.Doc, blocks map[string]bool) []byte {
	t.Helper()
	before := page.StateVector()
	elements := elementsByID(page.GetXmlFragment("prosemirror"), map[string]*crdt.YXmlElement{})
	page.Transact(func(txn *crdt.Transaction) {
		for id := range blocks {
			if children := elements[id].Children(); len(children) > 0 {
				if words, ok := children[0].(*crdt.YXmlText); ok {
					words.Insert(txn, 1, "W", nil)
				}
			}
		}
	})
	return crdt.EncodeStateAsUpdateV1(page, before)
}

func withTheLetterInEach(tree *Node, blocks map[string]bool) *Node {
	typed := cloneNode(tree)
	Walk(typed, func(block *Node) bool {
		if blocks[block.ID()] && len(block.Children) > 0 && block.Children[0].Type == "text" {
			words := block.Children[0]
			words.Text = words.Text[:1] + "W" + words.Text[1:]
		}
		return true
	})
	return typed
}

func stayingBlocksFault(t *testing.T, before, want *Node, remade map[string]bool, upload bool) string {
	t.Helper()
	doc, fragment := writeTree(t, before, crdt.WithClientID(1))
	page := trialDocument(t, crdt.EncodeStateAsUpdateV1(doc, nil), 2)
	staying := stayingBlocks(before, want, remade)
	typed := typeALetterInEach(t, page, staying)
	held := elementsByID(fragment, map[string]*crdt.YXmlElement{})
	stored, err := ReadUnshared(fragment)
	if err != nil {
		t.Fatal(err)
	}
	next, err := ValidateDocument(want, "a test's edit")
	if err != nil {
		t.Fatal(err)
	}
	vector := doc.StateVector()
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		if upload {
			return UpdateDocument(txn, fragment, next, stored.Node())
		}
		runs := (&RenderedDocument{Tree: stored.Node()}).RunsTo(want)
		written, err := UpdateEditedDocument(txn, fragment, stored, runs, next, stored.Node())
		if err == nil && !written.Node().EqualWithBlockIDs(want) {
			t.Error("the write answers another document than it wrote")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	written := crdt.EncodeStateAsUpdateV1(doc, vector)
	if got, err := Read(fragment); err != nil || !got.EqualWithBlockIDs(want) {
		t.Fatalf("the write stores another document than the edit made (%v)", err)
	}

	elements := elementsByID(fragment, map[string]*crdt.YXmlElement{})
	expected := asStored(t, withTheLetterInEach(want, staying))
	if err := crdt.ApplyUpdateV1(doc, typed, nil); err != nil {
		t.Fatal(err)
	}
	if err := crdt.ApplyUpdateV1(page, written, nil); err != nil {
		t.Fatal(err)
	}
	wanted, merged := textsByID(expected), textsByID(readTrialTree(t, doc))
	letters, other, rewritten := 0, 0, 0
	for id := range staying {
		if merged[id] != wanted[id] {
			letters++
		}
		if elements[id] != held[id] {
			other++
		}
		if bytes.Contains(written, []byte(id)) {
			rewritten++
		}
	}
	if letters > 0 || other > 0 || rewritten > 0 {
		return fmt.Sprintf("of %d blocks that stay, %d lost their letter to another block, %d stand in another element, and the change of %d bytes writes %d",
			len(staying), letters, other, len(written), rewritten)
	}
	for name, peer := range map[string]*crdt.Doc{"the server": doc, "the page": page} {
		if !readTrialTree(t, peer).EqualWithBlockIDs(expected) {
			return name + " does not read each typed letter, with its comment, in the block where it was typed"
		}
	}
	return ""
}

func TestAnEditLeavesEachBlockThatStaysInItsElement(t *testing.T) {
	t.Parallel()
	const blocks = 40
	numbered := func(form string) string {
		var lines strings.Builder
		for number := range blocks {
			fmt.Fprintf(&lines, form, number)
		}
		return lines.String()
	}
	columns := func(cell func(number int) string) string {
		var row strings.Builder
		for number := range blocks {
			fmt.Fprintf(&row, "| %s ", cell(number))
		}
		return row.String() + "|\n"
	}
	row := columns(func(number int) string { return fmt.Sprintf("Cell%d of its row.", number) })
	first := func(doc *Node) []*Node { return doc.Children[:1] }
	places := []struct {
		name       string
		markdown   string
		containers func(doc *Node) []*Node
		heads      int
	}{
		{"the document", numbered("Block%d says something.\n\n"), func(doc *Node) []*Node { return []*Node{doc} }, 0},
		{"a callout", ":::callout{kind=\"note\"}\n" + numbered("Block%d says something.\n\n") + ":::\n", first, 0},
		{"a quote", numbered("> Block%d says something.\n>\n"), first, 0},
		{"a list", numbered("- Block%d says something.\n"), first, 0},
		{"the rows of a table", "| A | B |\n| --- | --- |\n" + numbered("| Row%d says something. | So. |\n"), first, 1},
		{
			"the columns of a table",
			row + columns(func(int) string { return "---" }) + row + row,
			func(doc *Node) []*Node { return doc.Children[0].Children }, 0,
		},
	}
	edits := []struct {
		name string
		make func(e *blockEdit, blocks []*Node, first int) []*Node
	}{
		{"adds one before the second and changes the third", func(e *blockEdit, blocks []*Node, first int) []*Node {
			return e.insert(e.change(blocks, first+2), first+1, blocks[first])
		}},
		{"adds one before the second and changes the second and the third", func(e *blockEdit, blocks []*Node, first int) []*Node {
			return e.insert(e.change(e.change(blocks, first+2), first+1), first+1, blocks[first])
		}},
		{"deletes the first and changes the third", func(e *blockEdit, blocks []*Node, first int) []*Node {
			return e.remove(e.change(blocks, first+2), first)
		}},
		{"changes the first, adds one after the second and changes the fourth", func(e *blockEdit, blocks []*Node, first int) []*Node {
			return e.insert(e.change(e.change(blocks, first+3), first), first+2, blocks[first+1])
		}},
		{"moves the third to the front", func(e *blockEdit, blocks []*Node, first int) []*Node {
			return e.move(blocks, first+2, first)
		}},
		{"moves the first behind the third", func(e *blockEdit, blocks []*Node, first int) []*Node {
			return e.move(blocks, first, first+2)
		}},
		{"deletes the first and adds one at the end", func(e *blockEdit, blocks []*Node, first int) []*Node {
			return e.remove(e.insert(blocks, len(blocks), blocks[first]), first)
		}},
		{"deletes the first and changes the last", func(e *blockEdit, blocks []*Node, first int) []*Node {
			return e.remove(e.change(blocks, len(blocks)-1), first)
		}},
		{"deletes the first and the last", func(e *blockEdit, blocks []*Node, first int) []*Node {
			return e.remove(e.remove(blocks, len(blocks)-1), first)
		}},
		{"adds one in front and changes the last", func(e *blockEdit, blocks []*Node, first int) []*Node {
			return e.insert(e.change(blocks, len(blocks)-1), first, blocks[first])
		}},
		{"adds one in front and one at the end", func(e *blockEdit, blocks []*Node, first int) []*Node {
			return e.insert(e.insert(blocks, len(blocks), blocks[first]), first, blocks[first])
		}},
		{"moves the first to the end", func(e *blockEdit, blocks []*Node, first int) []*Node {
			return e.move(blocks, first, len(blocks)-1)
		}},
		{"moves the last to the front", func(e *blockEdit, blocks []*Node, first int) []*Node {
			return e.move(blocks, len(blocks)-1, first)
		}},
		{"changes the first and the last", func(e *blockEdit, blocks []*Node, first int) []*Node {
			return e.change(e.change(blocks, len(blocks)-1), first)
		}},
	}
	for _, place := range places {
		for _, edit := range edits {
			for _, writer := range []string{"an edit", "an upload"} {
				t.Run(fmt.Sprintf("%s %s in %s", writer, edit.name, place.name), func(t *testing.T) {
					t.Parallel()
					before := &Node{Type: "doc", Children: parsedBlocks(t, place.markdown)}
					commentEachBlock(before)
					want := cloneNode(before)
					e := newBlockEdit(t, nil)
					for _, container := range place.containers(want) {
						container.Children = edit.make(e, container.Children, place.heads)
					}
					if fault := stayingBlocksFault(t, before, want, e.remade, writer == "an upload"); fault != "" {
						t.Error(fault)
					}
				})
			}
		}
	}
}

func writeBlocks(t *testing.T, doc *crdt.Doc, fragment *crdt.YXmlFragment, want []*Node) {
	t.Helper()
	next, err := ValidateDocument(&Node{Type: "doc", Children: want}, "a test's edit")
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return UpdateDocument(txn, fragment, next, next.Node()) }); err != nil {
		t.Fatal(err)
	}
	if got, err := Read(fragment); err != nil || !got.EqualWithBlockIDs(next.Node()) {
		t.Fatalf("the write stores another document than the edit made (%v)", err)
	}
}

func TestANewBlockInThePlaceOfADeletedOneTakesItsElement(t *testing.T) {
	t.Parallel()
	before := parsedBlocks(t, "Block0 stays.\n\nBlock1 goes.\n\nBlock2 stays.\n\nBlock3 changes.\n")
	doc, fragment := writeTree(t, &Node{Type: "doc", Children: before}, crdt.WithClientID(1))
	page := trialDocument(t, crdt.EncodeStateAsUpdateV1(doc, nil), 2)
	typed := typeALetterInEach(t, page, map[string]bool{before[1].ID(): true})
	held := elementsByID(fragment, map[string]*crdt.YXmlElement{})
	e := newBlockEdit(t, nil)
	added := e.fresh(before[1])
	want := []*Node{before[0], added, before[2], cloneNode(before[3])}
	writeBlocks(t, doc, fragment, e.change(want, 3))
	if now := elementsByID(fragment, map[string]*crdt.YXmlElement{}); now[added.ID()] != held[before[1].ID()] {
		t.Error("the new block does not stand in the element of the block that it replaces")
	}
	if err := crdt.ApplyUpdateV1(doc, typed, nil); err != nil {
		t.Fatal(err)
	}
	if got := TextContent(readTrialTree(t, doc).Children[1]); !strings.Contains(got, "W") {
		t.Errorf("the new block reads %q without the letter that a page typed in the old one", got)
	}
}

func TestABlockBehindAnEmptyTextThatStaysIsWrittenInItsPlace(t *testing.T) {
	t.Parallel()
	blocks := parsedBlocks(t, "## Some words\n\n## More words\n")
	doc, fragment := writeTree(t, &Node{Type: "doc", Children: blocks[:1]}, crdt.WithClientID(1))
	doc.Transact(func(txn *crdt.Transaction) { fragment.InsertText(txn, 0, crdt.NewYXmlText()) })
	held := fragment.Children()
	changed := cloneNode(blocks[0])
	changed.Children[0].Text = "Other words"
	writeBlocks(t, doc, fragment, []*Node{changed, blocks[1]})
	if now := fragment.Children(); len(now) != 3 || now[0] != held[0] || now[1] != held[1] {
		t.Errorf("the write leaves %d children, want the empty text, the heading in its element and the new one", len(now))
	}
}

func TestGeneratedEditsLeaveEachBlockThatStaysInItsElement(t *testing.T) {
	t.Parallel()
	const documents, workers = 600, 8
	for worker := range workers {
		t.Run(fmt.Sprint("worker ", worker), func(t *testing.T) {
			t.Parallel()
			failed, edited, firstFault := 0, 0, ""
			for number := worker; number < documents; number += workers {
				random := rand.New(rand.NewPCG(7430, uint64(number)))
				before := drawnBlocks(t, random)
				want, e := drawnEdit(t, random, before)
				if want.EqualWithBlockIDs(before) {
					continue
				}
				edited++
				if fault := stayingBlocksFault(t, before, want, e.remade, random.IntN(2) == 0); fault != "" {
					failed++
					if firstFault == "" {
						firstFault = fmt.Sprintf("document %d: %s", number, fault)
					}
				}
			}
			if failed > 0 {
				t.Errorf("%d of %d edits fail, first %s", failed, edited, firstFault)
			}
			if edited < documents/workers/2 {
				t.Errorf("only %d edits change a document", edited)
			}
		})
	}
}

func drawnBlocks(t *testing.T, random *rand.Rand) *Node {
	t.Helper()
	var markdown strings.Builder
	number := 0
	several := func(form string) {
		for range 4 + random.IntN(9) {
			number++
			fmt.Fprintf(&markdown, form, number)
		}
	}
	for range 6 + random.IntN(20) {
		switch random.IntN(10) {
		case 0:
			markdown.WriteString(":::callout{kind=\"note\"}\n")
			several("Block%d says something.\n\n")
			markdown.WriteString(":::\n\n")
		case 1:
			several("> Block%d says something.\n>\n")
		case 2:
			several("- Block%d says something.\n")
		case 3:
			markdown.WriteString("| A | B |\n| --- | --- |\n")
			several("| Row%d says something. | So. |\n")
		case 4:
			number++
			fmt.Fprintf(&markdown, "## Heading%d says something\n", number)
		}
		number++
		fmt.Fprintf(&markdown, "\nBlock%d says something.\n\n", number)
	}
	before := &Node{Type: "doc", Children: parsedBlocks(t, markdown.String())}
	commentEachBlock(before)
	if random.IntN(3) == 0 {
		for range 1 + random.IntN(3) {
			block := before.Children[random.IntN(len(before.Children))]
			if random.IntN(2) == 0 {
				block.Attrs = block.Attrs.withoutID()
			} else if id := before.Children[random.IntN(len(before.Children))].ID(); id != "" {
				block.SetID(id)
			}
		}
	}
	return before
}

func drawnEdit(t *testing.T, random *rand.Rand, before *Node) (*Node, *blockEdit) {
	t.Helper()
	want := cloneNode(before)
	e := newBlockEdit(t, random)
	want.Children = e.several(want.Children, 0)
	for _, block := range want.Children {
		if len(block.Children) < 4 || random.IntN(2) == 0 || e.touched[block.ID()] {
			continue
		}
		heads := 0
		if block.Type == "table" {
			heads = 1
		}
		block.Children = e.several(block.Children, heads)
	}
	return want, e
}

func (e *blockEdit) several(blocks []*Node, heads int) []*Node {
	for {
		trial := newBlockEdit(e.t, e.random)
		trial.added = e.added
		next := make([]*Node, len(blocks))
		for index, block := range blocks {
			next[index] = cloneNode(block)
		}
		for range e.random.IntN(5) {
			next = trial.one(next, heads)
		}
		if trial.passedBlocksAreMore(blocks, next) {
			maps.Copy(e.touched, trial.touched)
			maps.Copy(e.remade, trial.remade)
			e.added = trial.added
			return next
		}
	}
}

func (e *blockEdit) one(blocks []*Node, heads int) []*Node {
	var open []int
	for index := heads; index < len(blocks); index++ {
		if id := blocks[index].ID(); !e.touched[id] && !strings.HasPrefix(id, "new-") {
			open = append(open, index)
		}
	}
	if len(open) < 2 {
		return blocks
	}
	at := open[e.random.IntN(len(open))]
	plain := blocks[at].Type == "paragraph" || blocks[at].Type == "heading"
	to := heads + e.random.IntN(len(blocks)-heads)
	switch kind := e.random.IntN(5); {
	case kind == 0:
		return e.remove(blocks, at)
	case kind == 1:
		return e.insert(blocks, to, blocks[at])
	case kind == 2:
		return e.move(blocks, at, to)
	case kind == 3 && plain:
		return e.retype(blocks, at)
	default:
		return e.change(blocks, at)
	}
}

func (e *blockEdit) passedBlocksAreMore(before, after []*Node) bool {
	held := blockIDCounts(&Node{Type: "doc", Children: before})
	stays := func(block *Node) bool { return held[block.ID()] == 1 && !e.touched[block.ID()] }
	placesOf := func(blocks []*Node) map[string]int {
		places, passed := map[string]int{}, 0
		for _, block := range blocks {
			if stays(block) {
				passed++
			} else if block.ID() != "" {
				places[block.ID()] = passed
			}
		}
		return places
	}
	was, now := placesOf(before), placesOf(after)
	for id, place := range now {
		if old, stood := was[id]; stood && place != old && max(place-old, old-place) <= e.moves {
			return false
		}
	}
	return true
}
