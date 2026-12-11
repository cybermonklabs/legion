package pmdoc

import (
	"encoding/json"
	"strings"
	"testing"
)

// sublistBlocks are the blocks an item with words can hold first in its sublist's first item, after
// that item's empty paragraph: a code block, a footnote definition, a quote, a heading, a rule, a
// table and a typed block. Each is the lines of the sub-item that holds it as the input writes them
// (lines), as Go's Render writes them (goLines) and as both Proof writers write them (proofLines),
// the last two given where they differ from the first; the type of the node it reads as; and the
// words of the item after it (next, `Q` when unset). The table is left-aligned: the live editor
// holds a cell it reads from a Y.Doc without an alignment as left-aligned, whatever list it stands
// in. Both Proof writers write a bullet list whose item opens with a rule with `-` (proofBullet),
// since their `*` would make the marker line a rule.
var sublistBlocks = []struct {
	name, node                 string
	lines, goLines, proofLines []string
	proofBullet, next          string
}{
	{name: "code block", node: "code_block", lines: []string{"```", "x", "```"}},
	{name: "footnote definition", node: "footnote_definition", lines: []string{"[^n]: note"}, next: "Q[^n]"},
	{name: "quote", node: "blockquote", lines: []string{"> q"}},
	{name: "heading", node: "heading", lines: []string{"# h"}},
	{name: "rule", node: "hr", lines: []string{"***"}, proofBullet: "-"},
	{
		name: "table", node: "table",
		lines:      []string{"| a | b |", "| :- | :- |", "| c | d |"},
		goLines:    []string{"| a | b |", "| :--- | :--- |", "| c | d |"},
		proofLines: []string{"| a  | b  |", "| :- | :- |", "| c  | d  |"},
	},
	{name: "callout", node: "callout", lines: []string{`:::callout{#c1 kind="note" title="T"}`, "Body.", ":::"}},
}

// sublistLayout is how a writing lays out an item with words `P` whose sublist's first item holds
// a block, and a second item after it.
type sublistLayout struct {
	// ordered writes `1.` and `2.`; otherwise bullet marks the outer list and subBullet the sublist.
	ordered           bool
	bullet, subBullet string
	// onMarker writes the block's first line on the sub-item's marker line (`- P\n  - > q\n- Q\n`);
	// otherwise the marker stands alone after a blank line and the block follows it
	// (`* P\n\n  *\n    > q\n* Q\n`).
	onMarker bool
	// spread writes a blank line and then the paragraph `y` after the block, in the sub-item.
	spread bool
}

// write writes block's lines in layout, then next as the second item's words.
func (layout sublistLayout) write(lines []string, next string) string {
	parent, sub, second := layout.bullet+" ", layout.subBullet+" ", layout.bullet+" "
	if layout.ordered {
		parent, sub, second = "1. ", "1. ", "2. "
	}
	indent := strings.Repeat(" ", len(parent))
	deeper := indent + strings.Repeat(" ", len(sub))
	var out strings.Builder
	out.WriteString(parent + "P\n")
	if layout.onMarker {
		out.WriteString(indent + sub + lines[0] + "\n")
		lines = lines[1:]
	} else {
		out.WriteString("\n" + indent + strings.TrimSpace(sub) + "\n")
	}
	for _, line := range lines {
		out.WriteString(deeper + line + "\n")
	}
	if layout.spread {
		out.WriteString("\n" + deeper + "y\n")
	}
	out.WriteString(second + next + "\n")
	return out.String()
}

// comparedTree is node as an exact-tree row compares it: every node, attribute, mark and text, in
// the JSON both readers' trees encode to, with block ids left out, and spread too unless
// withSpread. A blank line between an item's words and its sublist reads back as the item spread,
// which is what keeps a tight sublist's first item; a spread first item is kept without one.
func comparedTree(t *testing.T, node *Node, withSpread bool) string {
	t.Helper()
	tree := withoutBlockIDs(node)
	if !withSpread {
		Walk(tree, func(n *Node) bool {
			n.ClearListSpread()
			return true
		})
	}
	encoded, err := json.Marshal(tree.toJSON())
	if err != nil {
		t.Fatalf("the JSON of a tree: %v", err)
	}
	return string(encoded)
}

// holdsSublistOpeningWith reports whether doc is an item with the words `P` whose sublist's first
// item holds an empty paragraph and then a node of type block - and, when spread, is spread and
// holds the paragraph `y` after it - the shape each row writes.
func holdsSublistOpeningWith(doc *Node, block string, spread bool) bool {
	if len(doc.Children) == 0 || !isList(doc.Children[0]) || len(doc.Children[0].Children) == 0 {
		return false
	}
	item := doc.Children[0].Children[0]
	if len(item.Children) != 2 || item.Children[0].Type != "paragraph" || TextContent(item.Children[0]) != "P" {
		return false
	}
	sublist := item.Children[1]
	if !isList(sublist) || len(sublist.Children) == 0 {
		return false
	}
	first := sublist.Children[0]
	blocks := first.Children
	if spread {
		if !listSpread(first).Value() || len(blocks) != 3 || TextContent(blocks[2]) != "y" {
			return false
		}
		blocks = blocks[:2]
	}
	return len(blocks) == 2 && blocks[0].Type == "paragraph" && len(blocks[0].Children) == 0 && blocks[1].Type == block
}

// An item with words whose sublist's first item holds an empty paragraph and then another block -
// a code block, a footnote definition, a quote, a heading, a rule, a table or a typed block - keeps
// that sublist through each writer: Go's Render and the Proof editor's two serializers each write
// the tree so that Go's Parse and the browser editor's engine read it back as the same tree, the
// sublist under the item with its block in its first item and the item's words unchanged. The
// rows are the seven blocks in a bullet and in an ordered list, first with every list tight, as
// the editor's Enter and Tab make it, then with the sublist's first item spread by a paragraph
// after the block. The Proof editor's writers are the live editor's (`createProofEditor`, gen.ts's
// `serialize`), the one a person's browser runs, and the headless engine's (`createHeadlessProof`,
// gen.ts's `serialize-headless`), which writes the fixtures' rendered_by_milkdown. A bare marker
// interrupts no paragraph, so in a tight sublist both put a blank line between the item's words
// and the sub-item's marker (`nonInterruptingSublistJoin`,
// packages/proof-editor/src/empty-list-paragraph.ts), but before a heading, which both write on
// the sub-item's marker line (`writesSecondBlockOnMarkerLine`). In a spread one a blank line after
// the bare marker would end the sub-item there, so both write the block on the sub-item's marker
// line (`withSpreadSubItemsOnMarkerLine`), as Go writes it in both.
// Each row also holds each writer to its exact Markdown, and a spread row's trees keep `spread`.
func TestEachWriterKeepsASublistWhoseFirstItemOpensWithABlock(t *testing.T) {
	t.Parallel()
	type row struct {
		name, markdown, block, proof, goWrites string
		spread                                 bool
		tree                                   *Node
	}
	var rows []row
	for _, spread := range []bool{false, true} {
		for _, ordered := range []bool{false, true} {
			for _, block := range sublistBlocks {
				name := block.name + ", bullet"
				if ordered {
					name = block.name + ", ordered"
				}
				if spread {
					name += ", spread"
				}
				goLines, proofLines, next := block.goLines, block.proofLines, block.next
				if goLines == nil {
					goLines = block.lines
				}
				if proofLines == nil {
					proofLines = block.lines
				}
				if next == "" {
					next = "Q"
				}
				written := sublistLayout{ordered: ordered, bullet: "-", subBullet: "-", onMarker: true, spread: spread}
				// Both Proof writers write a heading on the marker line in a tight row too
				// (`writesSecondBlockOnMarkerLine`), as Go does.
				onMarker := spread || block.node == "heading"
				proof := sublistLayout{ordered: ordered, bullet: "*", subBullet: "*", onMarker: onMarker, spread: spread}
				if spread && block.proofBullet != "" {
					proof.subBullet = block.proofBullet
				}
				rows = append(rows, row{
					name:     name,
					markdown: written.write(block.lines, next),
					block:    block.node,
					spread:   spread,
					proof:    proof.write(proofLines, next),
					goWrites: written.write(goLines, next),
				})
			}
		}
	}
	docs := make([]string, len(rows))
	for index := range rows {
		row := &rows[index]
		doc, err := ParseWithBlockIDs(row.markdown, counterBlockIDs())
		if err != nil {
			t.Fatalf("%s: ParseWithBlockIDs(%q): %v", row.name, row.markdown, err)
		}
		if !row.spread {
			Walk(doc, func(node *Node) bool {
				switch node.Type {
				case "bullet_list", "ordered_list", "list_item":
					setListSpread(node, Some(false))
				}
				return true
			})
		}
		if !holdsSublistOpeningWith(doc, row.block, row.spread) {
			t.Fatalf("%s: Go does not read %q as an item with words whose sublist's first item holds an empty paragraph and then a %s", row.name, row.markdown, row.block)
		}
		encoded, err := doc.JSON()
		if err != nil {
			t.Fatalf("%s: the JSON of %q's tree: %v", row.name, row.markdown, err)
		}
		row.tree, docs[index] = doc, string(encoded)
	}
	live, headless := liveProofWritings(t, docs), headlessProofWritings(t, docs)
	renderings := make([]string, len(rows))
	for index, row := range rows {
		rendered, err := Render(row.tree)
		if err != nil {
			t.Fatalf("%s: Go does not render %q's tree: %v", row.name, row.markdown, err)
		}
		renderings[index] = rendered
	}
	// The engine reads each input, to give the tree its reading must come back as, and each
	// writer's Markdown.
	const perRow = 4
	markdowns := make([]string, 0, perRow*len(rows))
	for index, row := range rows {
		markdowns = append(markdowns, row.markdown, live[index], renderings[index], headless[index])
	}
	readings := engineReadings(t, markdowns)
	for index, row := range rows {
		engineInput := readings[perRow*index]
		if engineInput == nil || !holdsSublistOpeningWith(engineInput, row.block, row.spread) {
			t.Fatalf("%s: the engine does not read %q as an item with words whose sublist's first item holds an empty paragraph and then a %s", row.name, row.markdown, row.block)
		}
		goWant, engineWant := comparedTree(t, row.tree, row.spread), comparedTree(t, engineInput, row.spread)
		// The headless writer writes every row byte for byte as the live editor does: both hand
		// remark the list item through `sublistOnMarkerLineSchema` and join with
		// `nonInterruptingSublistJoin`. So both are held to the same Markdown, and each is read
		// back from the Markdown it wrote itself.
		for _, written := range []struct {
			writer, markdown, want string
			engine                 *Node
		}{
			{"the live Proof editor", live[index], row.proof, readings[perRow*index+1]},
			{"Go's Render", renderings[index], row.goWrites, readings[perRow*index+2]},
			{"the headless Proof writer", headless[index], row.proof, readings[perRow*index+3]},
		} {
			t.Run(row.name+"/"+written.writer, func(t *testing.T) {
				if written.markdown != written.want {
					t.Errorf("%s writes %q's tree as %q, want %q", written.writer, row.markdown, written.markdown, written.want)
				}
				if back, err := Parse(written.markdown); err != nil {
					t.Errorf("%s writes %q's tree as %q, which Go does not read: %v", written.writer, row.markdown, written.markdown, err)
				} else if got := comparedTree(t, back, row.spread); got != goWant {
					t.Errorf("%s writes %q's tree as %q, which Go reads back as\n\t%s\nwant\n\t%s", written.writer, row.markdown, written.markdown, got, goWant)
				}
				if written.engine == nil {
					t.Errorf("%s writes %q's tree as %q, which the engine does not read", written.writer, row.markdown, written.markdown)
				} else if got := comparedTree(t, written.engine, row.spread); got != engineWant {
					t.Errorf("%s writes %q's tree as %q, which the engine reads back as\n\t%s\nwant\n\t%s", written.writer, row.markdown, written.markdown, got, engineWant)
				}
			})
		}
	}
}
