package pmdoc

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/yuin/goldmark/ast"
)

// goBlockReading is how goldmark's block parser, which the native writer and the display share,
// reads markdown, in the shape of the browser editor's block-level reading (engineBlock): every
// block with its index path among its container's blocks, the kind of each container above it,
// and a block of HTML's value or a paragraph's source text. Parse refuses a block of HTML, so the
// tree is read before its schema conversion.
func goBlockReading(markdown string) []engineBlock {
	source := []byte(markdown)
	context, _ := blockReader.readContext(false, NewWriteBudget(), 0)
	root := readSource(blockReader.md.Parser(), source, context)
	var blocks []engineBlock
	var walk func(container ast.Node, path string, holders []string)
	walk = func(container ast.Node, path string, holders []string) {
		index := 0
		for node := container.FirstChild(); node != nil; node = node.NextSibling() {
			if node.Type() != ast.TypeBlock {
				continue
			}
			at := fmt.Sprint(index)
			if path != "" {
				at = path + "." + at
			}
			index++
			block := engineBlock{Path: at, Holders: holders, Type: node.Kind().String()}
			switch value := node.(type) {
			case *ast.HTMLBlock:
				block.Type, block.Flow, block.Text = "html", true, displayHTMLOf(value, source).value
			case *ast.Paragraph, *ast.TextBlock:
				block.Type, block.Text = "paragraph", strings.TrimRight(segmentsText(node.Lines(), source), "\n")
			}
			blocks = append(blocks, block)
			walk(node, at, append(holders[:len(holders):len(holders)], node.Kind().String()))
		}
	}
	walk(root, "", nil)
	return blocks
}

// placementRow is a row whose HTML value, written as the base wrote it, leaves its holder and
// takes the block after it with it. places names, by its text, each paragraph the row's tree puts
// around the HTML and the path of the container that must hold it; holder is the path of the
// container that holds the HTML paragraph.
type placementRow struct {
	name   string
	doc    func(html *Node) *Node
	value  string
	words  bool
	holder string
	places map[string]string
	fence  bool
	// spread is each list's and list item's spread both readers must read, by its path among the
	// document's nodes.
	spread map[string]bool
	// base is the base's writing, which loses a place in both readers.
	base string
}

// listSpreads is each list and list item of doc with its spread, by its path among the document's
// nodes.
func listSpreads(doc *Node) map[string]bool {
	spreads := map[string]bool{}
	var walk func(n *Node, path string)
	walk = func(n *Node, path string) {
		for index, child := range n.Children {
			at := fmt.Sprint(index)
			if path != "" {
				at = path + "." + at
			}
			switch core := child.Attrs.Core.(type) {
			case BulletListAttrs:
				spreads[at] = core.Spread.Value()
			case OrderedListAttrs:
				spreads[at] = core.Spread.Value()
			case ListItemAttrs:
				spreads[at] = core.Spread.Value()
			}
			walk(child, at)
		}
	}
	walk(doc, "")
	return spreads
}

// misplaced answers, for one reader's blocks, each paragraph of row.places that has no paragraph
// of its own or stands outside its container, and a typed block's closing fence read as text.
func (row placementRow) misplaced(blocks []engineBlock) []string {
	var wrong []string
	for text, want := range row.places {
		found := false
		for _, block := range blocks {
			if block.Type == "paragraph" && block.Text == text {
				found = true
				if parentPath(block.Path) != want {
					wrong = append(wrong, fmt.Sprintf("%s under %q, want %q", text, parentPath(block.Path), want))
				}
			}
		}
		if !found {
			wrong = append(wrong, text+": no paragraph of its own")
		}
	}
	for _, block := range blocks {
		if row.fence && block.Type == "paragraph" && strings.Contains(block.Text, ":::") {
			wrong = append(wrong, fmt.Sprintf("closing fence read as text in %q", block.Text))
		}
	}
	return wrong
}

func parentPath(path string) string {
	if at := strings.LastIndexByte(path, '.'); at >= 0 {
		return path[:at]
	}
	return ""
}

// valueParts answers the blocks one reader reads in the HTML's holder other than the paragraphs of
// row.places: each paragraph, whose HTML inside a line is in its text, and each block of HTML.
func (row placementRow) valueParts(blocks []engineBlock) []engineBlock {
	var parts []engineBlock
	for _, block := range blocks {
		inHolder := strings.HasPrefix(block.Path, row.holder+".")
		_, placed := row.places[block.Text]
		if inHolder && !placed && (block.Type == "paragraph" || block.Type == "html" && block.Flow) {
			parts = append(parts, block)
		}
	}
	return parts
}

// The ten rows below lose a block's place at the base: Go's block reader and the browser editor
// both read the block after the HTML, the next item or a typed block's closing fence outside the
// container the tree puts it in. They are not whole blocks of HTML in their holder, so they stay
// outside the flow correction, and the renderer still keeps each of those blocks in its
// container. Each reader is judged on its own, neither being the other's oracle. A value's
// characters stay in order; a container's prefix and the lines between blocks are Markdown, and
// each row says which of the value's characters the readers take as Markdown too:
//   - a `<div>` and a line feed, as each reader reads `<div>` at the base: the line feed;
//   - a value a reader reads as more than one block: the line endings where it splits, and the
//     checkbox of a task item;
//   - `<pre>\ncode\n</pre>\n`: the value's last line ending, which no block of HTML holds;
//   - ` <pre>\ncode\n</pre>`: the space before `<pre>`, which both readers take as the item's
//     indentation.
//
// Both readers must read each list's and item's spread as the row names it, in the document each
// reads; no other attribute is judged. A blank line inside a value that reads as more than one
// block falls between two blocks of its item, which spreads that item alone. Each base writing is
// the renderer's at the commit the correction started from, and each reader misplaces a block in
// it, which shows that the check catches the loss.
func TestMultilineHTMLThatLeavesItsHolderKeepsTheBlocksAfterItInPlace(t *testing.T) {
	t.Parallel()
	reference := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "x"}, {Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("a")}}}}}
	quote := func(children ...*Node) *Node { return &Node{Type: "blockquote", Children: children} }
	task := func(children ...*Node) *Node {
		return &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Checked: Some(false), Label: Some("•"), ListType: Some("bullet"), Spread: Some(false)}}, Children: children}
	}
	item := func(html *Node) *Node {
		return &Node{Type: "doc", Children: []*Node{bulletList(false, listItem(false, html), listItem(false, paragraph("right")))}}
	}
	taskItem := func(html *Node) *Node {
		return &Node{Type: "doc", Children: []*Node{bulletList(false, task(html), listItem(false, paragraph("right")))}}
	}
	inItem := map[string]string{"right": "0.1"}
	tight := map[string]bool{"0": false, "0.0": false, "0.1": false}
	splitItem := map[string]bool{"0": false, "0.0": true, "0.1": false}
	rows := []placementRow{
		{
			name: "a quote in a footnote definition", value: "<div>\n", holder: "1.0",
			doc: func(html *Node) *Node {
				return &Node{Type: "doc", Children: []*Node{reference, footnoteDefinition("a", quote(paragraph("words"), html, paragraph("after"))), paragraph("right")}}
			},
			places: map[string]string{"words": "1.0", "after": "1.0", "right": ""},
			spread: map[string]bool{},
			base:   "x[^a]\n\n[^a]: > words\n    >\n    > <div>\n\n    >\n    > after\n\nright\n",
		},
		{
			name: "a typed block in a quote", value: "<div>\n", holder: "0.0", fence: true,
			doc: func(html *Node) *Node {
				return &Node{Type: "doc", Children: []*Node{quote(&Node{Type: "requirement", Attrs: Attrs{BlockID: Some("r1")}, Children: []*Node{paragraph("words"), html, paragraph("after")}}), paragraph("right")}}
			},
			places: map[string]string{"words": "0.0", "after": "0.0", "right": ""},
			spread: map[string]bool{},
			base:   "> :::requirement{#r1}\n> words\n>\n> <div>\n\n>\n> after\n> :::\n\nright\n",
		},
		{
			name: "a quote in a callout", value: "<div>\n", holder: "0.0", fence: true,
			doc: func(html *Node) *Node {
				return &Node{Type: "doc", Children: []*Node{{Type: "callout", Attrs: Attrs{BlockID: Some("c1")}, Children: []*Node{quote(paragraph("words"), html, paragraph("after")), paragraph("tail")}}, paragraph("right")}}
			},
			places: map[string]string{"words": "0.0", "after": "0.0", "tail": "0", "right": ""},
			spread: map[string]bool{},
			base:   ":::callout{#c1 kind=\"note\" title=\"\"}\n> words\n>\n> <div>\n\n>\n> after\n\ntail\n:::\n\nright\n",
		},
		{name: "an item", value: "<div>\n\nbody\n</div>", holder: "0.0", doc: item, places: inItem, spread: splitItem, base: "- <div>\n\nbody\n</div>\n- right\n"},
		{name: "an item", value: "<div>\n\nbody\n</div>", words: true, holder: "0.0", doc: item, places: inItem, spread: splitItem, base: "- x <div>\n\nbody\n</div>\n- right\n"},
		{name: "a task item", value: "<div>\n\nbody\n</div>", holder: "0.0", doc: taskItem, places: inItem, spread: splitItem, base: "- [ ] <div>\n\nbody\n</div>\n- right\n"},
		{name: "a task item", value: "<div>\n\nbody\n</div>", words: true, holder: "0.0", doc: taskItem, places: inItem, spread: splitItem, base: "- [ ] x <div>\n\nbody\n</div>\n- right\n"},
		{name: "an item", value: "<pre>\n</pre>\nmore", holder: "0.0", doc: item, places: inItem, spread: tight, base: "- <pre>\n</pre>\nmore\n- right\n"},
		{name: "an item", value: "<pre>\ncode\n</pre>\n", holder: "0.0", doc: item, places: inItem, spread: tight, base: "- <pre>\ncode\n</pre>\n\n- right\n"},
		{name: "an item", value: " <pre>\ncode\n</pre>", holder: "0.0", doc: item, places: inItem, spread: tight, base: "-  <pre>\ncode\n</pre>\n- right\n"},
	}
	// The exact writing of the two rows whose value keeps a character only as Markdown.
	exact := map[string]string{
		"<pre>\ncode\n</pre>\n": "- <pre>\n  code\n  </pre>\n- right\n",
		" <pre>\ncode\n</pre>":  "-  <pre>\n   code\n   </pre>\n- right\n",
	}
	written := make([]string, len(rows))
	for index, row := range rows {
		html := &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(row.value)}}}
		p := &Node{Type: "paragraph", Children: []*Node{html}}
		if row.words {
			p.Children = []*Node{{Type: "text", Text: "x "}, html}
		}
		p.Attrs.BlockID = Some("html")
		markdown, offsets, err := RenderWithBlockOffsets(row.doc(p))
		if err != nil {
			t.Fatalf("%q in %s (words %t): %v", row.value, row.name, row.words, err)
		}
		laidOut, laidOffsets, _, err := RenderWithLayout(row.doc(p))
		if err != nil {
			t.Fatalf("%q in %s (words %t): %v", row.value, row.name, row.words, err)
		}
		if laidOut != markdown || !reflect.DeepEqual(laidOffsets, offsets) {
			t.Errorf("%q in %s (words %t): RenderWithLayout answers %q %v, RenderWithBlockOffsets %q %v", row.value, row.name, row.words, laidOut, laidOffsets, markdown, offsets)
		}
		if want, ok := exact[row.value]; ok && markdown != want {
			t.Errorf("%q in %s renders %q, want %q", row.value, row.name, markdown, want)
		}
		written[index] = markdown
	}
	bases := make([]string, len(rows))
	for index, row := range rows {
		bases[index] = row.base
	}
	engineWritten := engineBlockReadings(t, written)
	engineBases := engineBlockReadings(t, bases)
	engineDocs := engineReadings(t, written)
	for index, row := range rows {
		label := fmt.Sprintf("%q in %s (words %t)", row.value, row.name, row.words)
		goDoc, err := FromJSON(DisplayJSON(written[index], DisplayLatest))
		if err != nil {
			t.Fatalf("%s: Go's display reading of %q: %v", label, written[index], err)
		}
		readers := []struct {
			name          string
			written, base []engineBlock
			doc           *Node
		}{
			{"Go's block reader", goBlockReading(written[index]), goBlockReading(row.base), goDoc},
			{"the browser editor", engineWritten[index], engineBases[index], engineDocs[index]},
		}
		for _, reader := range readers {
			if len(row.misplaced(reader.base)) == 0 {
				t.Errorf("%s: %s keeps every block in place in the base writing %q, which loses one", label, reader.name, row.base)
			}
			if wrong := row.misplaced(reader.written); len(wrong) > 0 {
				t.Errorf("%s writes %q, where %s misplaces: %s", label, written[index], reader.name, strings.Join(wrong, "; "))
			}
			if reader.doc == nil {
				t.Errorf("%s writes %q, which %s cannot read as a document", label, written[index], reader.name)
			} else if got := listSpreads(reader.doc); !reflect.DeepEqual(got, row.spread) {
				t.Errorf("%s writes %q, where %s reads the spreads %v, want %v", label, written[index], reader.name, got, row.spread)
			}
			parts := row.valueParts(reader.written)
			switch row.value {
			case "<div>\n", "<pre>\ncode\n</pre>\n", " <pre>\ncode\n</pre>":
				// One block of HTML in the holder: the value without the one character its row names.
				want := strings.TrimPrefix(strings.TrimSuffix(row.value, "\n"), " ")
				if len(parts) != 1 || parts[0].Type != "html" || parts[0].Text != want || parentPath(parts[0].Path) != row.holder {
					t.Errorf("%s writes %q, where %s reads %+v in the HTML's holder, want one block of HTML %q", label, written[index], reader.name, parts, want)
				}
			default:
				want := row.value
				if row.words {
					want = "x " + want
				}
				if !splitAtLineEndings(want, parts) {
					t.Errorf("%s writes %q, where %s holds %+v in the HTML's holder, which are not %q split at its line endings", label, written[index], reader.name, parts, want)
				}
			}
		}
	}
}

// splitAtLineEndings reports whether parts hold value whole, in order, each part beginning where
// the line endings after the one before it end, the first after a task item's checkbox, which
// Go's block reader keeps in the paragraph's text.
func splitAtLineEndings(value string, parts []engineBlock) bool {
	rest := value
	for index, part := range parts {
		text := part.Text
		if index == 0 {
			text = strings.TrimPrefix(text, "[ ] ")
		}
		rest = strings.TrimLeft(rest, "\n")
		if text == "" || !strings.HasPrefix(rest, text) {
			return false
		}
		rest = rest[len(text):]
	}
	return len(parts) > 0 && strings.Trim(rest, "\n") == ""
}
