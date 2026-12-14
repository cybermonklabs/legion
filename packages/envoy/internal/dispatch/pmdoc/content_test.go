package pmdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"testing"
)

// contentProjectionPair is two native trees and whether their content digests must be equal.
type contentProjectionPair struct {
	name string
	a, b *Node
	same bool
}

// runContentPairs holds each pair to its expected equality under digest. Both trees must be
// supported native trees (Validate), so no pair passes on a shape no writer stores.
func runContentPairs(t *testing.T, digest func(*Node) ([32]byte, error), pairs []contentProjectionPair) {
	t.Helper()
	for _, pair := range pairs {
		t.Run(pair.name, func(t *testing.T) {
			for _, tree := range []*Node{pair.a, pair.b} {
				if err := tree.Validate(); err != nil {
					t.Fatalf("fixture is outside the schema: %v", err)
				}
			}
			left, err := digest(pair.a)
			if err != nil {
				t.Fatalf("digest of the first tree: %v", err)
			}
			right, err := digest(pair.b)
			if err != nil {
				t.Fatalf("digest of the second tree: %v", err)
			}
			if same := left == right; same != pair.same {
				t.Errorf("digests equal = %v, want %v (%x, %x)", same, pair.same, left, right)
			}
		})
	}
}

func TestContentProjection(t *testing.T) {
	t.Parallel()

	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	hardBreak := func() *Node { return &Node{Type: "hardbreak"} }
	softBreak := func() *Node {
		return &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(true)}}}
	}
	para := func(inline ...*Node) *Node { return &Node{Type: "paragraph", Children: inline} }
	heading := func(level float64, inline ...*Node) *Node {
		return &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(level)}}, Children: inline}
	}
	image := func(src, alt, title string) *Node {
		return &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some(src), Alt: Some(alt), Title: Some(title)}}}
	}
	html := func(value string) *Node {
		return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
	}
	footnoteRef := func(label string) *Node {
		return &Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some(label)}}}
	}
	code := func(language string, lines ...string) *Node {
		block := &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some(language)}}}
		for _, line := range lines {
			block.Children = append(block.Children, text(line))
		}
		return block
	}
	doc := func(blocks ...*Node) *Node { return &Node{Type: "doc", Children: blocks} }
	quote := func(blocks ...*Node) *Node { return &Node{Type: "blockquote", Children: blocks} }
	item := func(checked any, spread bool, blocks ...*Node) *Node {
		state := Null[bool]()
		if value, ok := checked.(bool); ok {
			state = Some(value)
		}
		return &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Label: Some("•"), ListType: Some("bullet"), Checked: state, Spread: Some(spread)}}, Children: blocks}
	}
	ordered := func(order float64, items ...*Node) *Node {
		return &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(order), Spread: Some(false)}}, Children: items}
	}
	typed := func(typeName, id string, values BlockValues, children ...*Node) *Node {
		return &Node{Type: typeName, Attrs: Attrs{BlockID: Some(id), Block: values}, Children: children}
	}
	cell := func(kind string, core TableCellAttrs, inline ...*Node) *Node {
		return &Node{Type: kind, Attrs: Attrs{Core: core}, Children: []*Node{para(inline...)}}
	}
	plainCell := TableCellAttrs{Colspan: Some(1.0), Rowspan: Some(1.0), Alignment: Null[string]()}
	aligned := func(alignment string) TableCellAttrs {
		core := plainCell
		core.Alignment = Some(alignment)
		return core
	}
	table := func(header []*Node, rows ...[]*Node) *Node {
		children := []*Node{{Type: "table_header_row", Children: header}}
		for _, row := range rows {
			children = append(children, &Node{Type: "table_row", Children: row})
		}
		return &Node{Type: "table", Children: children}
	}

	strong := Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}}}
	emphasis := Mark{Type: "emphasis", Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some("*")}}}
	inlineCode := Mark{Type: "inlineCode"}
	comment := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c-1"), By: Some("user:alice")}}}
	link := func(href string, title Attr[string]) Mark {
		return Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href), Title: title}}}
	}

	t.Run("empty_prefix", func(t *testing.T) {
		t.Parallel()
		empty := func() *Node { return para() }
		after := func() *Node { return para(text("After")) }
		inItem := func(checked any, blocks ...*Node) *Node {
			return doc(bulletList(false, item(checked, false, blocks...)))
		}
		var pairs []contentProjectionPair
		for _, state := range []struct {
			label   string
			checked any
		}{{"plain", nil}, {"unchecked", false}, {"checked", true}} {
			c := state.checked
			pairs = append(pairs,
				contentProjectionPair{"one empty paragraph before After is After, " + state.label, inItem(c, empty(), after()), inItem(c, after()), true},
				contentProjectionPair{"two empty paragraphs before After are not After, " + state.label, inItem(c, empty(), empty(), after()), inItem(c, after()), false},
				contentProjectionPair{"a hard-break-only opener is not After, " + state.label, inItem(c, para(hardBreak()), after()), inItem(c, after()), false},
				contentProjectionPair{"an opener of hard breaks is not After, " + state.label, inItem(c, para(hardBreak(), hardBreak()), after()), inItem(c, after()), false},
				contentProjectionPair{"a soft-break-only opener is not After, " + state.label, inItem(c, para(softBreak()), after()), inItem(c, after()), false},
				contentProjectionPair{"a line-feed-only opener is not After, " + state.label, inItem(c, para(text("\n")), after()), inItem(c, after()), false},
			)
		}
		annotated := &Node{Type: "paragraph", Attrs: Attrs{carried: carriedAttrs{"futureAnnotation": "note"}}}
		identified := &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some("p-0")}}
		pairs = append(pairs,
			contentProjectionPair{"an opener holding only an unwritten annotation is empty", inItem(nil, annotated, after()), inItem(nil, after()), true},
			contentProjectionPair{"an opener holding only an untyped block id is empty", inItem(nil, identified, after()), inItem(nil, after()), true},
			contentProjectionPair{"an opener holding only empty text under a comment mark is empty", inItem(nil, para(text("", comment)), after()), inItem(nil, after()), true},
			contentProjectionPair{"the blocks after After stay", inItem(nil, empty(), after(), code("", "x")), inItem(nil, after(), code("", "x")), true},
			contentProjectionPair{"the blocks after After still count", inItem(nil, empty(), after(), code("", "x")), inItem(nil, after()), false},
			contentProjectionPair{"an opener with written text is not After", inItem(nil, para(text("x")), after()), inItem(nil, after()), false},
			contentProjectionPair{"an opener holding a written mark is not After", inItem(nil, para(text("", strong)), after()), inItem(nil, after()), false},
			contentProjectionPair{"an opener holding text and a hard break is not After", inItem(nil, para(text("x"), hardBreak()), after()), inItem(nil, after()), false},
			contentProjectionPair{"a checkbox on the named case is content", inItem(false, empty(), after()), inItem(nil, empty(), after()), false},
			contentProjectionPair{"the checked value on the named case is content", inItem(true, empty(), after()), inItem(false, empty(), after()), false},
			contentProjectionPair{"the checked value on a sole empty child is content", inItem(true, empty()), inItem(false, empty()), false},
			contentProjectionPair{"the checked value on an empty opener before code is content", inItem(true, empty(), code("", "x")), inItem(false, empty(), code("", "x")), false},
			contentProjectionPair{"the checked value on an empty opener before a list is content",
				inItem(true, empty(), bulletList(false, item(nil, false, after()))), inItem(false, empty(), bulletList(false, item(nil, false, after()))), false},
		)
		runContentPairs(t, ContentDigest, pairs)

		// The child selection itself, on the node: which children P keeps of a list item.
		keeps := func(name string, item *Node, kept ...*Node) {
			t.Run(name, func(t *testing.T) {
				got := contentChildren(item)
				if len(got) != len(kept) {
					t.Fatalf("P keeps %d children, want %d", len(got), len(kept))
				}
				for index := range kept {
					if got[index] != kept[index] {
						t.Errorf("child %d: P keeps %p (%s), want %p (%s)", index, got[index], got[index].Type, kept[index], kept[index].Type)
					}
				}
			})
		}
		soleEmpty := empty()
		keeps("a sole empty child stays", item(nil, false, soleEmpty), soleEmpty)
		emptyBeforeCode, codeAfter := empty(), code("", "x")
		keeps("an empty opener before code stays", item(nil, false, emptyBeforeCode, codeAfter), emptyBeforeCode, codeAfter)
		emptyBeforeList, listAfter := empty(), bulletList(false, item(nil, false, after()))
		keeps("an empty opener before a list stays", item(nil, false, emptyBeforeList, listAfter), emptyBeforeList, listAfter)
		first, second, last := empty(), empty(), after()
		keeps("two empty openers stay", item(nil, false, first, second, last), first, second, last)
		breakOpener, breakAfter := para(hardBreak()), after()
		keeps("a hard-break-only opener stays", item(nil, false, breakOpener, breakAfter), breakOpener, breakAfter)
		named, namedAfter := empty(), after()
		keeps("the one empty opener before a paragraph goes", item(true, false, named, namedAfter), namedAfter)
	})

	t.Run("final_break_suffix", func(t *testing.T) {
		t.Parallel()
		a := func() *Node { return text("a") }
		pic := func() *Node { return image("p.png", "a picture", "") }
		runContentPairs(t, ContentDigest, []contentProjectionPair{
			{"a paragraph's final hard break is no content", doc(para(a(), hardBreak())), doc(para(a())), true},
			{"a paragraph's final run of hard breaks is no content", doc(para(a(), hardBreak(), hardBreak(), hardBreak())), doc(para(a())), true},
			{"a paragraph's final soft break is no content", doc(para(a(), softBreak())), doc(para(a())), true},
			{"a final run of soft and hard breaks is no content", doc(para(a(), hardBreak(), softBreak())), doc(para(a())), true},
			{"an image before a paragraph's final breaks", doc(para(pic(), hardBreak(), hardBreak())), doc(para(pic())), true},
			{"inline HTML before a paragraph's final break", doc(para(html("<br>"), hardBreak())), doc(para(html("<br>"))), true},
			{"a footnote reference before a paragraph's final break", doc(para(footnoteRef("n"), hardBreak())), doc(para(footnoteRef("n"))), true},
			{"a heading's final hard break is no content", doc(heading(2, a(), hardBreak())), doc(heading(2, a())), true},
			{"a heading's final run of breaks is no content", doc(heading(1, a(), hardBreak(), softBreak(), hardBreak())), doc(heading(1, a())), true},
			{"an image before a heading's final break", doc(heading(3, pic(), hardBreak())), doc(heading(3, pic())), true},
			{"a hard-break-only paragraph is not empty", doc(para(hardBreak())), doc(para()), false},
			{"a paragraph of hard breaks is not empty", doc(para(hardBreak(), hardBreak())), doc(para()), false},
			{"a soft-break-only paragraph is not empty", doc(para(softBreak())), doc(para()), false},
			{"a hard-break-only heading is not empty", doc(heading(2, hardBreak())), doc(heading(2)), false},
			{"an internal hard break is content", doc(para(a(), hardBreak(), text("b"))), doc(para(text("ab"))), false},
			{"an internal hard break is no space", doc(para(a(), hardBreak(), text("b"))), doc(para(text("a b"))), false},
			{"a literal backslash is no final break", doc(para(text(`a\`))), doc(para(a(), hardBreak())), false},
			{"changed HTML before a final break is content", doc(para(a(), html("<b>"), hardBreak())), doc(para(a(), html("<i>"))), false},
			{"changed text before a final break is content", doc(para(text("a"), hardBreak())), doc(para(text("b"))), false},
			{"a mark before a final break is content", doc(para(text("a", strong), hardBreak())), doc(para(a())), false},
			{"a heading level beside a final break is content", doc(heading(1, a(), hardBreak())), doc(heading(2, a())), false},
		})
	})

	t.Run("written_text", func(t *testing.T) {
		t.Parallel()
		runContentPairs(t, ContentDigest, []contentProjectionPair{
			{"U+0000 reads as U+FFFD", doc(para(text("a\x00b"))), doc(para(text("a\uFFFDb"))), true},
			{"U+0000 in a link reads as U+FFFD", doc(para(text("a", link("https://x\x00", Null[string]())))), doc(para(text("a", link("https://x\uFFFD", Null[string]())))), true},
			{"a soft break reads as a space", doc(para(text("a"), softBreak(), text("b"))), doc(para(text("a b"))), true},
			{"a line feed in text reads as a hard break", doc(para(text("a\nb"))), doc(para(text("a"), hardBreak(), text("b"))), true},
			{"a line feed before a final break goes with it", doc(para(text("a\n"), hardBreak())), doc(para(text("a"))), true},
			{"a line feed in inline code stays in the code", doc(para(text("a\nb", inlineCode))), doc(para(text("a", inlineCode), hardBreak(), text("b", inlineCode))), false},
			{"a lone CR in inline code reads as a line feed", doc(para(text("a\rb", inlineCode))), doc(para(text("a\nb", inlineCode))), true},
			{"a lone CR in inline HTML reads as a line feed", doc(para(html("<a\rb>"))), doc(para(html("<a\nb>"))), true},
			{"a lone CR in a code block reads as a line feed", doc(code("", "a\rb")), doc(code("", "a\nb")), true},
			{"a code language's later lines are the code's", doc(code("go\nx", "y")), doc(code("go", "x\ny")), true},
			{"code split into runs reads as one", doc(code("go", "a", "b")), doc(code("go", "ab")), true},
			{"empty unmarked text is nothing", doc(para(text("a"), text(""))), doc(para(text("a"))), true},
			{"split runs under one mark read as one", doc(para(text("a", strong), text("b", strong))), doc(para(text("ab", strong))), true},
		})
	})

	t.Run("marks", func(t *testing.T) {
		t.Parallel()
		authored := Mark{Type: "proofAuthored", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("a-1"), By: Some("human:alice")}}}
		underscored := Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("_")}}}
		strongCarrying := Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}, carried: carriedAttrs{"weight": 700.0}}}
		codeCarrying := Mark{Type: "inlineCode", Attrs: MarkAttrs{carried: carriedAttrs{"language": "go"}}}
		struck := Mark{Type: "strike_through"}
		struckCarrying := Mark{Type: "strike_through", Attrs: MarkAttrs{carried: carriedAttrs{"style": "double"}}}
		linkCarrying := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://x"), Title: Null[string]()}, carried: carriedAttrs{"target": "_blank"}}}
		runContentPairs(t, ContentDigest, []contentProjectionPair{
			{"a comment mark is no content", doc(para(text("a", comment))), doc(para(text("a"))), true},
			{"an authorship mark is no content", doc(para(text("a", authored))), doc(para(text("a"))), true},
			{"runs a comment mark splits read as one", doc(para(text("a"), text("b", comment))), doc(para(text("ab"))), true},
			{"a strong marker is no content", doc(para(text("a", underscored))), doc(para(text("a", strong))), true},
			{"carried attributes of a strong mark are no content", doc(para(text("a", strongCarrying))), doc(para(text("a", strong))), true},
			{"carried attributes of inline code are no content", doc(para(text("a", codeCarrying))), doc(para(text("a", inlineCode))), true},
			{"carried attributes of a strikethrough are no content", doc(para(text("a", struckCarrying))), doc(para(text("a", struck))), true},
			{"carried attributes of a link are no content", doc(para(text("a", linkCarrying))), doc(para(text("a", link("https://x", Null[string]())))), true},
			{"an absent link title reads as an empty one", doc(para(text("a", link("https://x", Null[string]())))), doc(para(text("a", link("https://x", Some(""))))), true},
			{"mark order is no content", doc(para(text("a", strong, emphasis))), doc(para(text("a", emphasis, strong))), true},
			{"a link's address is content", doc(para(text("a", link("https://x", Null[string]())))), doc(para(text("a", link("https://y", Null[string]())))), false},
			{"a link's title is content", doc(para(text("a", link("https://x", Some("one"))))), doc(para(text("a", link("https://x", Some("two"))))), false},
			{"strong is not emphasis", doc(para(text("a", strong))), doc(para(text("a", emphasis))), false},
			{"a strong mark is content", doc(para(text("a", strong))), doc(para(text("a"))), false},
			{"a strikethrough is content", doc(para(text("a", struck))), doc(para(text("a"))), false},
			{"inline code is content", doc(para(text("a", inlineCode))), doc(para(text("a"))), false},
			{"a link is content", doc(para(text("a", link("https://x", Null[string]())))), doc(para(text("a"))), false},
		})
	})

	t.Run("attributes", func(t *testing.T) {
		t.Parallel()
		identified := func(id string) *Node {
			return &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some(id)}, Children: []*Node{text("a")}}
		}
		annotated := &Node{Type: "paragraph", Attrs: Attrs{carried: carriedAttrs{"futureAnnotation": "note"}}, Children: []*Node{text("a")}}
		shadowed := &Node{Type: "heading", Attrs: decodeNodeAttrs("heading", map[string]any{"level": "2"}, false, false), Children: []*Node{text("a")}}
		idHeading := func(id string) *Node {
			return &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{ID: Some(id), Level: Some(2.0)}}, Children: []*Node{text("a")}}
		}
		question := func() []*Node {
			return []*Node{para(text("Which?")), bulletList(false, item(nil, false, para(text("REST"))), item(nil, false, para(text("gRPC"))))}
		}
		ask := func(values BlockValues) *Node { return typed("ask", "ask-1", values, question()...) }
		requirement := func(id string) *Node { return typed("requirement", id, nil, para(text("The requirement text."))) }
		widths := plainCell
		widths.Colwidth = Some([]float64{120})
		spanning := func(colspan, rowspan float64) TableCellAttrs {
			core := plainCell
			core.Colspan, core.Rowspan = Some(colspan), Some(rowspan)
			return core
		}
		grid := func(core TableCellAttrs) *Node {
			return table([]*Node{cell("table_header", plainCell, text("h")), cell("table_header", plainCell, text("i"))},
				[]*Node{cell("table_cell", core, text("c")), cell("table_cell", plainCell, text("d"))},
				[]*Node{cell("table_cell", plainCell, text("e")), cell("table_cell", plainCell, text("f"))})
		}
		labelled := func(label, listType string) *Node {
			return &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Label: Some(label), ListType: Some(listType), Checked: Null[bool](), Spread: Some(false)}}, Children: []*Node{para(text("a"))}}
		}
		footnote := func(reference, label string) *Node {
			return doc(para(text("See"), footnoteRef(reference)), footnoteDefinition(label, para(text("The note."))))
		}
		runContentPairs(t, ContentDigest, []contentProjectionPair{
			{"an untyped block id is no content", doc(identified("p-1")), doc(identified("p-2")), true},
			{"an unwritten carried attribute is no content", doc(annotated), doc(para(text("a"))), true},
			{"a malformed value shadowing a typed accessor is no content", doc(shadowed), doc(heading(1, text("a"))), true},
			{"a markdown:false server attribute is no content", doc(ask(BlockValues{"invalid": "a diagnostic"})), doc(ask(nil)), true},
			{"a heading id is no content", doc(idHeading("h-1")), doc(idHeading("h-2")), true},
			{"a table colwidth is no content", doc(grid(widths)), doc(grid(plainCell)), true},
			{"a list item's label and listType are no content", doc(bulletList(false, labelled("1.", "ordered"))), doc(bulletList(false, labelled("•", "bullet"))), true},
			{"a typed attribute at its written default is no content", doc(ask(BlockValues{"urgency": "med"})), doc(ask(nil)), true},
			{"a null server attribute reads as absent", doc(ask(BlockValues{"answered_by": nil})), doc(ask(nil)), true},
			{"a typed block id is content", doc(requirement("req-1")), doc(requirement("req-2")), false},
			{"written server state is content", doc(ask(BlockValues{"state": "answered", "answered_by": "user:alice", "answered_at": "2026-09-12T13:20:00Z"})), doc(ask(BlockValues{"state": "open"})), false},
			{"a written typed attribute is content", doc(ask(BlockValues{"urgency": "high"})), doc(ask(BlockValues{"urgency": "low"})), false},
			{"a footnote reference label is content", footnote("a", "n"), footnote("b", "n"), false},
			{"a footnote definition label is content", footnote("n", "a"), footnote("n", "b"), false},
			{"a heading level is content", doc(heading(1, text("a"))), doc(heading(2, text("a"))), false},
			{"a code language is content", doc(code("go", "x")), doc(code("rust", "x")), false},
			{"an image source is content", doc(para(image("a.png", "alt", "t"))), doc(para(image("b.png", "alt", "t"))), false},
			{"an image alt is content", doc(para(image("a.png", "one", "t"))), doc(para(image("a.png", "two", "t"))), false},
			{"an image title is content", doc(para(image("a.png", "alt", "one"))), doc(para(image("a.png", "alt", "two"))), false},
			{"an HTML value is content", doc(para(html("<b>"))), doc(para(html("<i>"))), false},
			{"an ordered list's start is content", doc(ordered(1, item(nil, false, para(text("a"))))), doc(ordered(3, item(nil, false, para(text("a"))))), false},
			{"a checkbox is content", doc(bulletList(false, item(false, false, para(text("a"))))), doc(bulletList(false, item(nil, false, para(text("a"))))), false},
			{"the checked value is content", doc(bulletList(false, item(true, false, para(text("a"))))), doc(bulletList(false, item(false, false, para(text("a"))))), false},
			{"a cell's colspan is content", doc(grid(spanning(2, 1))), doc(grid(plainCell)), false},
			{"a cell's rowspan is content", doc(grid(spanning(1, 2))), doc(grid(plainCell)), false},
		})
	})

	t.Run("layout", func(t *testing.T) {
		t.Parallel()
		a, b := func() *Node { return para(text("a")) }, func() *Node { return para(text("b")) }
		callout := func() *Node { return typed("callout", "t-1", BlockValues{"kind": "note"}, para(text("Inside."))) }
		headerOnly := func(alignment TableCellAttrs) *Node {
			return table([]*Node{cell("table_header", alignment, text("h"))}, []*Node{cell("table_cell", plainCell, text("c"))})
		}
		bodyAligned := func(alignment TableCellAttrs) *Node {
			return table([]*Node{cell("table_header", plainCell, text("h"))}, []*Node{cell("table_cell", alignment, text("c"))})
		}
		widened := func(alignment TableCellAttrs) *Node {
			return table([]*Node{cell("table_header", plainCell, text("h"))}, []*Node{cell("table_cell", plainCell, text("c")), cell("table_cell", alignment, text("d"))})
		}
		runContentPairs(t, ContentDigest, []contentProjectionPair{
			{"a one-item list's spread is unwritten", doc(bulletList(true, item(nil, false, a()))), doc(bulletList(false, item(nil, false, a()))), true},
			{"a one-paragraph item's spread is unwritten",
				doc(bulletList(false, item(nil, true, a()), item(nil, true, b()))), doc(bulletList(false, item(nil, false, a()), item(nil, false, b()))), true},
			{"a two-item list's spread is written",
				doc(bulletList(true, item(nil, false, a()), item(nil, false, b()))), doc(bulletList(false, item(nil, false, a()), item(nil, false, b()))), false},
			{"a paragraph then a heading keep their item's written spread",
				doc(bulletList(false, item(nil, true, a(), heading(2, text("h"))))), doc(bulletList(false, item(nil, false, a(), heading(2, text("h"))))), false},
			{"a paragraph then a paragraph separate their item",
				doc(bulletList(false, item(nil, true, a(), b()))), doc(bulletList(false, item(nil, false, a(), b()))), true},
			{"a quote then a paragraph separate their item",
				doc(bulletList(false, item(nil, true, a(), quote(b()), para(text("c"))))), doc(bulletList(false, item(nil, false, a(), quote(b()), para(text("c"))))), true},
			{"a list that ends its quote keeps its written spread",
				doc(quote(bulletList(true, item(nil, false, a())))), doc(quote(bulletList(false, item(nil, false, a())))), false},
			{"a footnote definition owns the lines between its list's items",
				doc(footnoteDefinition("n", bulletList(true, item(nil, false, a()), item(nil, false, b())))),
				doc(footnoteDefinition("n", bulletList(false, item(nil, false, a()), item(nil, false, b())))), true},
			{"in a footnote definition the line after an item spreads that item",
				doc(footnoteDefinition("n", bulletList(false, item(nil, true, a()), item(nil, false, b())))),
				doc(footnoteDefinition("n", bulletList(false, item(nil, false, a()), item(nil, false, b())))), false},
			{"a sole typed block keeps its item's written spread",
				doc(bulletList(false, item(nil, true, para(), callout()))), doc(bulletList(false, item(nil, false, para(), callout()))), false},
			{"a sole typed block holding an empty paragraph keeps its item's written spread",
				doc(bulletList(false, item(nil, true, para(), typed("callout", "t-1", nil, para())))),
				doc(bulletList(false, item(nil, false, para(), typed("callout", "t-1", nil, para())))), false},
			{"a list in a footnote definition in a quote keeps the spread the lines after it write",
				doc(quote(footnoteDefinition("n", a(), bulletList(true, item(nil, false, a()), item(nil, false, b())), para(text("c"))))),
				doc(quote(footnoteDefinition("n", a(), bulletList(false, item(nil, false, a()), item(nil, false, b())), para(text("c"))))), false},
			{"in a footnote definition the lines after a list before a quote spread its last item",
				doc(footnoteDefinition("n", bulletList(false, item(nil, false, a()), item(nil, true, b())), quote(para(text("c"))))),
				doc(footnoteDefinition("n", bulletList(false, item(nil, false, a()), item(nil, false, b())), quote(para(text("c"))))), false},
			{"a header cell's alignment is written", doc(headerOnly(aligned("left"))), doc(headerOnly(plainCell)), false},
			{"a body cell's own alignment is unwritten", doc(bodyAligned(aligned("right"))), doc(bodyAligned(plainCell)), true},
			{"a body cell that widens the header writes its alignment", doc(widened(aligned("right"))), doc(widened(plainCell)), false},
		})
		// Corner shapes of the corpus where the reader reads a spread past the plain rules, each
		// built with the spread under test true and false. Whether a pair is equal is what the
		// browser editor's parser reads back from the renderer's markdown of the two trees.
		note := func() *Node { return footnoteDefinition("m", para()) }
		boxed := func(children ...*Node) *Node {
			return typed("callout", "t-1", BlockValues{"kind": "note"}, children...)
		}
		numbered := func(items ...*Node) *Node { return ordered(1, items...) }
		for _, shape := range []struct {
			name  string
			build func(spread bool) *Node
			same  bool
		}{
			{"a quoted item opening with an empty footnote definition before a paragraph is spread", func(s bool) *Node {
				return doc(quote(bulletList(false, item(nil, s, para(), note())), para(text("x"))))
			}, true},
			{"a quoted list whose first item opens with an empty footnote definition stays tight", func(s bool) *Node {
				return doc(quote(bulletList(s, item(nil, false, para(), note()), item(nil, false, b()))))
			}, true},
			{"a quoted item opening with an empty footnote definition before a quote is spread", func(s bool) *Node {
				return doc(quote(bulletList(false, item(nil, s, para(), note())), quote(para(text("q")))))
			}, true},
			{"a quoted item holding an empty footnote definition then a quote is spread", func(s bool) *Node {
				return doc(quote(bulletList(false, item(nil, s, para(), note(), quote(para(text("q")))))))
			}, true},
			{"a quoted item holding an empty footnote definition then a list is spread", func(s bool) *Node {
				return doc(quote(bulletList(false, item(nil, s, para(), note(), bulletList(false, item(nil, false, b()))))))
			}, true},
			{"a typed block alone in a quoted item leaves it tight", func(s bool) *Node {
				return doc(quote(bulletList(false, item(nil, s, para(), boxed(bulletList(false, item(nil, false, a())))), item(nil, false, b()))))
			}, true},
			{"a typed block alone in a quoted ordered item leaves it tight", func(s bool) *Node {
				return doc(quote(numbered(item(nil, s, para(), boxed(numbered(item(nil, false, a())))), item(nil, false, b()))))
			}, true},
			{"a typed block alone in an item in a quote in a quote leaves it tight", func(s bool) *Node {
				return doc(quote(quote(bulletList(false, item(nil, s, para(), boxed(numbered(item(nil, false, a())))), item(nil, false, b())))))
			}, true},
			{"a list in a typed block in a quote is spread", func(s bool) *Node {
				return doc(quote(boxed(bulletList(s, item(nil, false, a())), para(text("x")))))
			}, true},
			{"a list in a quote in a typed block in a quote is spread", func(s bool) *Node {
				return doc(quote(boxed(quote(bulletList(s, item(nil, false, a())), b()))))
			}, true},
			{"nested empty items in a quote stay tight", func(s bool) *Node {
				return doc(quote(bulletList(false, item(nil, false, para(text("Alpha"))), item(nil, false, para(), bulletList(false, item(nil, false, para(),
					bulletList(s, item(nil, false, para()), item(nil, false, para(text("Bravo"))))))))))
			}, true},
			{"an empty item in a list in a typed block in a footnote definition keeps its written spread", func(s bool) *Node {
				return doc(footnoteDefinition("n", boxed(bulletList(false, item(nil, false, a()), item(nil, s, para())), para(text("x")))))
			}, false},
			{"a quoted item holding code, a list and a footnote definition keeps its written spread", func(s bool) *Node {
				return doc(quote(bulletList(false, item(nil, s, para(), code("", "indented"), numbered(item(nil, false, a())), footnoteDefinition("f", b())))))
			}, false},
			{"a quoted ordered item opening with a footnote definition holding a list keeps its written spread", func(s bool) *Node {
				return doc(quote(numbered(item(nil, s, para(), footnoteDefinition("e", bulletList(false, item(nil, false, para(), code("", "e")))))), para(text("Tail"))))
			}, false},
		} {
			runContentPairs(t, ContentDigest, []contentProjectionPair{{shape.name, shape.build(true), shape.build(false), shape.same}})
		}
	})

	t.Run("ab_collision", func(t *testing.T) {
		t.Parallel()
		// Trees A and B of the collision reachability probe, which every Markdown writer spells
		// "- <pre>\n\ncode\n</pre>\n" (SHA-256 169dabafde4b1629f25c7b272fb108bb6ded400f085fe566e07b8fffb50d1170).
		// Generator: the probe's run 20261213T140951Z-49c6a355c8d3-c1ef at revision
		// 49c6a355c8d3758573cd917e23fd7599fdb0198b. Each tree here is the probe's TokenJSON read as
		// ProseMirror JSON, and the fixture digest is the SHA-256 of its TokenJSON, which the probe
		// recorded as the document token.
		fixtures := []struct {
			name, tokenJSON, token string
		}{
			{
				"A",
				`{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"html","attrs":{"value":"\u003cpre\u003e\n\ncode\n\u003c/pre\u003e"}}]}]}]}]}`,
				"075a7ea165b5487fe9bd967dc1bb5d69d7e5bf723f93a02c62d13256efbff718",
			},
			{
				"B",
				`{"type":"doc","content":[{"type":"bullet_list","attrs":{"spread":false},"content":[{"type":"list_item","attrs":{"label":"•","listType":"bullet","spread":false},"content":[{"type":"paragraph","content":[{"type":"html","attrs":{"value":"\u003cpre\u003e"}}]}]}]},{"type":"paragraph","content":[{"type":"html","attrs":{"value":"code\n\u003c/pre\u003e"}}]}]}`,
				"748961f903ccdbcdd073031fd7390ca54a0d7dc6081ff2e02a159d0c870cac2d",
			},
		}
		trees := make([]*Node, len(fixtures))
		for index, fixture := range fixtures {
			tree, err := FromJSON([]byte(fixture.tokenJSON))
			if err != nil {
				t.Fatalf("tree %s: %v", fixture.name, err)
			}
			token, err := tree.TokenJSON()
			if err != nil {
				t.Fatalf("tree %s: %v", fixture.name, err)
			}
			if sum := sha256.Sum256(token); hex.EncodeToString(sum[:]) != fixture.token {
				t.Fatalf("tree %s is not the probe's: its token is %x, the probe recorded %s", fixture.name, sum, fixture.token)
			}
			trees[index] = tree
		}
		runContentPairs(t, ContentDigest, []contentProjectionPair{{"trees A and B differ", trees[0], trees[1], false}})
	})

	t.Run("decision", func(t *testing.T) {
		t.Parallel()
		reading := func(id, words string) *Node { return typed("reading", id, nil, para(text(words))) }
		decision := func(values BlockValues, children ...*Node) *Node {
			return typed("decision", "d-1", values, children...)
		}
		words := func() *Node { return para(text("We ship REST first.")) }
		ask := func(id string, values BlockValues, children ...*Node) *Node {
			return typed("ask", id, values, children...)
		}
		question := func(words string) []*Node {
			return []*Node{para(text(words)), bulletList(false, item(nil, false, para(text("REST"))), item(nil, false, para(text("gRPC"))))}
		}
		section := func(note string) *Node {
			return doc(heading(2, text("Transport")), para(text("We ship REST"), footnoteRef("why")), footnoteDefinition("why", para(text(note))))
		}
		runContentPairs(t, DecisionContentDigest, []contentProjectionPair{
			{"a decision's closing readings are not its words",
				decision(BlockValues{"uncertainty": "low"}, words(), reading("r-1", "Read once."), reading("r-2", "Read twice.")),
				decision(BlockValues{"uncertainty": "low"}, words()), true},
			{"a decision's server attributes are not its words",
				decision(BlockValues{"decided_by": "user:alice", "kept_by": "user:bob", "kept_text_sum": "sha256:0"}, words()), decision(nil, words()), true},
			{"a decision's own words are content", decision(nil, words()), decision(nil, para(text("We ship gRPC first."))), false},
			{"a decision's written attribute is content", decision(BlockValues{"uncertainty": "low"}, words()), decision(BlockValues{"uncertainty": "high"}, words()), false},
			{"a decision's id is content", decision(nil, words()), typed("decision", "d-2", nil, words()), false},
			{"an ask's attributes are not its words",
				ask("ask-1", BlockValues{"urgency": "high", "state": "answered", "answered_by": "user:alice", "answered_at": "2026-09-12T13:20:00Z"}, question("Which?")...),
				ask("ask-1", nil, question("Which?")...), true},
			{"an ask's id is not its words", ask("ask-1", nil, question("Which?")...), ask("ask-2", nil, question("Which?")...), true},
			{"an ask's closing readings are not its words", ask("ask-1", nil, append(question("Which?"), reading("r-1", "Read."))...), ask("ask-1", nil, question("Which?")...), true},
			{"an ask's question is content", ask("ask-1", nil, question("Which?")...), ask("ask-1", nil, question("Which one?")...), false},
			{"a section keeps its footnote context", section("REST is simpler."), section("REST is older."), false},
		})
		t.Run("a section's digest is its content digest", func(t *testing.T) {
			got, err := DecisionContentDigest(section("REST is simpler."))
			if err != nil {
				t.Fatal(err)
			}
			want, err := ContentDigest(section("REST is simpler."))
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("DecisionContentDigest of a section is %x, its ContentDigest %x", got, want)
			}
		})
		t.Run("a decision's digest is the content digest of its own words", func(t *testing.T) {
			bare := decision(BlockValues{"uncertainty": "low"}, words())
			got, err := DecisionContentDigest(decision(BlockValues{"uncertainty": "low", "kept_by": "user:bob"}, words(), reading("r-1", "Read.")))
			if err != nil {
				t.Fatal(err)
			}
			want, err := ContentDigest(doc(bare))
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("DecisionContentDigest is %x, the content digest of the decision alone %x", got, want)
			}
		})
		t.Run("a block that is no decision input is refused", func(t *testing.T) {
			if _, err := DecisionContentDigest(words()); err == nil {
				t.Error("DecisionContentDigest of a paragraph answered a digest")
			}
		})
	})

	t.Run("admitted", func(t *testing.T) {
		t.Parallel()
		nonfiniteSpan := plainCell
		nonfiniteSpan.Colspan = Some(math.NaN())
		grid := func(core TableCellAttrs) *Node {
			return table([]*Node{cell("table_header", plainCell, text("h"))}, []*Node{cell("table_cell", core, text("c"))})
		}
		withoutSpan := plainCell
		withoutSpan.Colspan = Attr[float64]{}
		infiniteStart := &Node{Type: "ordered_list", Attrs: decodeNodeAttrs("ordered_list", map[string]any{"order": math.Inf(1)}, false, false),
			Children: []*Node{item(nil, false, para(text("a")))}}
		// An ask whose question a browser edit put after its options: Validate keeps it, and so
		// must the projection.
		reordered := typed("ask", "ask-1", nil, bulletList(false, item(nil, false, para(text("REST")))), para(text("Which?")))
		runContentPairs(t, ContentDigest, []contentProjectionPair{
			{"a non-finite colspan reads as the writer reads it", doc(grid(nonfiniteSpan)), doc(grid(withoutSpan)), true},
			{"a non-finite list start reads as the writer reads it", doc(infiniteStart), doc(ordered(1, item(nil, false, para(text("a"))))), true},
			{"an ask off its written content rule has a digest", doc(reordered), doc(typed("ask", "ask-1", nil, para(text("Which?")), bulletList(false, item(nil, false, para(text("REST")))))), false},
		})
	})

	t.Run("serialization", func(t *testing.T) {
		t.Parallel()
		task := func(steps, owner string) *Node {
			return typed("plan_task", "task-1", BlockValues{"steps": steps, "owner": owner}, para(text("Do it.")))
		}
		runContentPairs(t, ContentDigest, []contentProjectionPair{
			{"text split between two paragraphs elsewhere", doc(para(text("ab")), para(text("c"))), doc(para(text("a")), para(text("bc"))), false},
			{"text split at another mark boundary", doc(para(text("a", strong), text("b"))), doc(para(text("a"), text("b", strong))), false},
			{"typed attribute values split elsewhere", doc(task("ab", "c")), doc(task("a", "bc")), false},
			{"a block and the same text inline", doc(para(text("a")), para(text("b"))), doc(para(text("a"), hardBreak(), text("b"))), false},
		})
		t.Run("the projection leaves its tree as it was", func(t *testing.T) {
			tree := doc(bulletList(false, item(true, false, para(), para(text("After"), hardBreak()))), para(text("a", comment), softBreak(), text("b\x00")))
			before := cloneNode(tree)
			first, err := ContentDigest(tree)
			if err != nil {
				t.Fatal(err)
			}
			second, err := ContentDigest(tree)
			if err != nil {
				t.Fatal(err)
			}
			if first != second {
				t.Errorf("two digests of one tree differ: %x, %x", first, second)
			}
			if !tree.EqualWithBlockIDs(before) {
				t.Error("ContentDigest changed the tree it projected")
			}
		})
		t.Run("no tree is refused", func(t *testing.T) {
			if _, err := ContentDigest(nil); err == nil {
				t.Error("ContentDigest of no tree answered a digest")
			}
			if _, err := DecisionContentDigest(nil); err == nil {
				t.Error("DecisionContentDigest of no tree answered a digest")
			}
		})
		// A node type the projection does not list must refuse, never project by omission: an
		// unknown node left out would let two trees that differ only in it compare equal.
		t.Run("an unlisted node type is refused", func(t *testing.T) {
			unlisted := func() *Node { return &Node{Type: "math_block", Children: []*Node{text("x^2")}} }
			if _, err := ContentDigest(doc(para(text("a")), unlisted())); !errors.Is(err, ErrSchema) {
				t.Errorf("ContentDigest of a tree holding an unlisted node answered %v, want ErrSchema", err)
			}
			if _, err := DecisionContentDigest(typed("decision", "d-1", nil, para(text("We ship REST first.")), unlisted())); !errors.Is(err, ErrSchema) {
				t.Errorf("DecisionContentDigest of a decision holding an unlisted node answered %v, want ErrSchema", err)
			}
		})
	})
}
