package pmdoc

import (
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// mathBoundaryRow holds a live tree, Go's spelling of it, and the contextual tree that spelling
// reads back as. Where the browser's writer spells the tree otherwise, browserWritten is its
// spelling, and browserCanonical the tree that one reads back as where that is not canonical; each
// engine reads each spelling as the same tree. A row Go writes no spelling of holds an empty
// written, and canonical is then the tree the browser's spelling reads back as. The browser takes
// these full trees from the shared canonical-source file.
type mathBoundaryRow struct {
	name             string
	tree, canonical  *Node
	written          string
	browserWritten   string
	browserCanonical *Node
}

func mathBoundaryRows(t *testing.T) []mathBoundaryRow {
	t.Helper()
	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	formula := func(source string, marks ...Mark) *Node {
		return &Node{Type: "math_inline", Marks: marks, Children: mathText(source)}
	}
	para := func(children ...*Node) *Node { return &Node{Type: "paragraph", Children: children} }
	doc := func(blocks ...*Node) *Node { return &Node{Type: "doc", Children: blocks} }
	strong := Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}}}
	emphasis := Mark{Type: "emphasis", Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some("*")}}}
	link := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("u"), Title: Null[string]()}}}
	code := Mark{Type: "inlineCode"}
	rows := []mathBoundaryRow{}
	keep := func(name string, tree *Node, written string) {
		rows = append(rows, mathBoundaryRow{name: name, tree: tree, canonical: tree, written: written})
	}
	keep("prose brace", doc(para(formula(`\text{a`), text("}"))), "$\\text{a$\\}\n")
	keep("prose after formula", doc(para(formula(`\text{a`), text(" after } text."))), "$\\text{a$ after \\} text.\n")
	keep("every prose brace", doc(para(formula(`\text{a`), text("}}"))), "$\\text{a$\\}\\}\n")
	keep("nested prose braces", doc(para(formula(`\text{a{b`), text("}}}"))), "$\\text{a{b$}\\}\\}\n")
	keep("strong boundary", doc(para(formula(`\text{a`, strong), text("}", strong))), "**$\\text{a$\\}**\n")
	keep("emphasis boundary", doc(para(formula(`\text{a`, emphasis), text("}", emphasis))), "*$\\text{a$\\}*\n")
	keep("link boundary", doc(para(formula(`\text{a`, link), text("}", link))), "[$\\text{a$\\}](u)\n")
	keep("crossed marks", doc(para(formula(`\text{a`, strong), text(" after "), text("}}", emphasis))), "**$\\text{a$** after *\\}\\}*\n")
	keep("no later completing brace", doc(para(formula(`\text{a`))), "$\\text{a$\n")
	keep("ordinary open group", doc(para(formula(`\frac{a`), text("}"))), "$\\frac{a$}\n")
	keep("escaped text command", doc(para(formula(`\\text{a`), text("}"))), "$\\\\text{a$}\n")
	keep("complete held group", doc(para(formula(`\text{a $b$}`), text("}"))), "$\\text{a $b$}$}\n")
	keep("complete held group with verb", doc(para(formula(`\text{\verb|$|}`), text("}"))), "$\\text{\\verb|$|}$}\n")
	hardbreak := &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
	keep("real line ending", doc(para(formula(`\text{a`), hardbreak, text("}"))), "$\\text{a$\\\n}\n")
	// Both writers keep a hard break's line ending before inline HTML, so the HTML's `}` stands on
	// a later line than the formula and leaves its source as it is. The comment goes four spaces
	// past the paragraph's content, where it opens no block of HTML.
	inlineHTML := func(value string) *Node {
		return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
	}
	keep("hard break before raw HTML", doc(para(formula(`\text{a`), hardbreak, inlineHTML(`<i data-x="}">`))), "$\\text{a$\\\n<i data-x=\"}\">\n")
	keep("hard break before an HTML comment", doc(para(formula(`\text{a`), hardbreak, inlineHTML(`<!-- } -->`))), "$\\text{a$\\\n    <!-- } -->\n")
	image := func(src, alt string) *Node {
		return &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some(src), Alt: Some(alt), Title: Null[string]()}}}
	}
	keep("image alt brace", doc(para(formula(`\text{a`), text(" "), image("u", "}"))), "$\\text{a$ ![\\}](u)\n")
	keep("image alt punctuation", doc(para(formula(`\text{a`), text(" "), image("u", "*}*"))), "$\\text{a$ ![\\*\\}\\*](u)\n")
	escapedAlt := doc(para(formula(`\text{a`), text(" "), image("u", `\}`)))
	rows = append(rows, mathBoundaryRow{name: "escaped image alt", tree: escapedAlt, canonical: escapedAlt, written: "$\\text{a$ ![\\\\\\}](u)\n",
		// Both backslash runs hide this brace from heldTextGroups, and both readers keep the same
		// backslash and brace in alt.
		browserWritten: "$\\text{a$ ![\\\\}](u)\n"})
	for _, later := range []string{"}", "After } text.", "After text."} {
		keep("following paragraph "+later, doc(para(formula(`\text{a`)), para(text(later))), "$\\text{a$\n\n"+later+"\n")
	}
	for _, row := range []struct {
		name    string
		later   *Node
		written string
	}{
		{"later formula", formula("}"), "$}$"},
		{"later code span", text("}", code), "`}`"},
		{"later raw HTML", &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(`<i data-x="}">`)}}}, `<i data-x="}">`},
	} {
		rows = append(rows, mathBoundaryRow{name: row.name,
			tree:      doc(para(formula(`\text{a`), text(" "), row.later)),
			canonical: doc(para(formula(`\text {a`), text(" "), row.later)),
			written:   "$\\text {a$ " + row.written + "\n"})
	}
	// A `}` in a link's or an image's destination is written `\}`, which both readers decode as
	// `}`, so the formula keeps its source.
	keep("later link destination", doc(para(formula(`\text{a`), text(" "), text("link", Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("u}"), Title: Null[string]()}}}))), "$\\text{a$ [link](u\\})\n")
	keep("later image destination", doc(para(formula(`\text{a`), text(" "), image("u}", "a"))), "$\\text{a$ ![a](u\\})\n")
	rows = append(rows, mathBoundaryRow{name: "cascade through prose",
		tree:      doc(para(formula(`\text{a\text{b`), text("}"), formula("}"))),
		canonical: doc(para(formula(`\text {a\text {b`), text("}"), formula("}"))),
		written:   "$\\text {a\\text {b$}$}$\n"})
	www := text("www.a.b/}", Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("http://www.a.b/}"), Title: Null[string]()}}})
	// The www link is written as an explicit link, whose text and destination braces are both
	// written `\}`.
	keep("two incomplete formulas before a www link", doc(para(formula(`\text{a`), text(" "), formula(`\text{b`), text(" "), www)),
		"$\\text{a$ $\\text{b$ [www.a.b/\\}](http://www.a.b/\\})\n")
	for _, row := range []struct{ name, template, written string }{
		{"separate table cells", "| h | i |\n| --- | --- |\n| $X$ | } |\n", "| h | i |\n| --- | --- |\n| $\\text{a$ | } |\n"},
		{"same table cell prose", "| h |\n| --- |\n| $X$ } |\n", "| h |\n| --- |\n| $\\text{a$ \\} |\n"},
		{"same table cell formula", "| h |\n| --- |\n| $X$ $}$ |\n", "| h |\n| --- |\n| $\\text {a$ $}$ |\n"},
	} {
		tree, err := ParseRendered(row.template, true)
		if err != nil {
			t.Fatal(err)
		}
		Walk(tree, func(node *Node) bool {
			node.Attrs = node.Attrs.withoutID()
			if node.Type == "math_inline" && MathSource(node) == "X" {
				node.Children = mathText(`\text{a`)
			}
			return true
		})
		canonical, err := ParseRendered(row.written, true)
		if err != nil {
			t.Fatal(err)
		}
		Walk(canonical, func(node *Node) bool {
			node.Attrs = node.Attrs.withoutID()
			return true
		})
		rows = append(rows, mathBoundaryRow{name: row.name, tree: tree, canonical: canonical, written: row.written})
	}
	// A CR that no line feed follows ends a display formula's line for micromark, and so for Go's
	// reader there (lastLineColumns): both writers write the container's prefix after it, and each
	// engine reads the other's spelling, where the browser writes a blank line's prefix shorter,
	// a CR LF's blank line in a list item with none, and `*` for a bullet. The text after the
	// formula in its container shows that no CR ends the container.
	const quote, item = "> $$\n> X\n> $$\n> After.\n", "- Item\n  $$\n  X\n  $$\n- Next\n"
	for _, row := range []struct{ name, template, source, written, browserWritten string }{
		{"display lone CR in a quote", quote, "a\rb", "> $$\n> a\r> b\n> $$\n>\n> After.\n", ""},
		{"display verb delimited by CRs in a quote", quote, "\\verb\r$\\text{$x$}\r", "> $$\n> \\verb\r> $\\text{$x$}\r\n> $$\n>\n> After.\n", ""},
		{"display blank CR line in a quote", quote, "a\r\rb", "> $$\n> a\r> \r> b\n> $$\n>\n> After.\n", "> $$\n> a\r>\r> b\n> $$\n>\n> After.\n"},
		{"display last blank CR line in a quote", quote, "a\r\r", "> $$\n> a\r> \r\n> $$\n>\n> After.\n", "> $$\n> a\r>\r\n> $$\n>\n> After.\n"},
		{"display blank CR LF line in a quote", quote, "a\r\n\r\nb", "> $$\n> a\r\n> \r\n> b\n> $$\n>\n> After.\n", "> $$\n> a\r\n>\r\n> b\n> $$\n>\n> After.\n"},
		{"display lone CR in a list item", item, "a\rb", "- Item\n  $$\n  a\r  b\n  $$\n- Next\n", "* Item\n  $$\n  a\r  b\n  $$\n* Next\n"},
		{"display verb delimited by CRs in a list item", item, "\\verb\r$\\text{$x$}\r", "- Item\n  $$\n  \\verb\r  $\\text{$x$}\r\n  $$\n- Next\n", "* Item\n  $$\n  \\verb\r  $\\text{$x$}\r\n  $$\n* Next\n"},
		{"display blank CR line in a list item", item, "a\r\rb", "- Item\n  $$\n  a\r  \r  b\n  $$\n- Next\n", "* Item\n  $$\n  a\r\r  b\n  $$\n* Next\n"},
		{"display last blank CR line in a list item", item, "a\r\r", "- Item\n  $$\n  a\r  \r\n  $$\n- Next\n", "* Item\n  $$\n  a\r\r\n  $$\n* Next\n"},
		{"display blank CR LF line in a list item", item, "a\r\n\r\nb", "- Item\n  $$\n  a\r\n  \r\n  b\n  $$\n- Next\n", "* Item\n  $$\n  a\r\n\r\n  b\n  $$\n* Next\n"},
		{"display source of one CR in a list item", item, "\r", "- Item\n  $$\n  \r\n  $$\n- Next\n", "* Item\n  $$\n\r\n  $$\n* Next\n"},
		{"display tabs between lone CRs in a list item", item, "abc\r\t\t- x\r\ty", "- Item\n  $$\n  abc\r  \t\t- x\r  \ty\n  $$\n- Next\n", "* Item\n  $$\n  abc\r  \t\t- x\r  \ty\n  $$\n* Next\n"},
		{"display blank LF line in a footnote", "Text[^a].\n\n[^a]: Note.\n\n    $$\n    X\n    $$\n\nBelow.\n", "a\n\nb", "Text[^a].\n\n[^a]: Note.\n\n    $$\n    a\n\n    b\n    $$\n\nBelow.\n", ""},
		{"display blank CR line in a footnote", "Text[^a].\n\n[^a]: Note.\n\n    $$\n    X\n    $$\n\nBelow.\n", "a\r\rb", "Text[^a].\n\n[^a]: Note.\n\n    $$\n    a\r\r    b\n    $$\n\nBelow.\n", ""},
		{"display whitespace-only line in a footnote", "Text[^a].\n\n[^a]: Note.\n\n    $$\n    X\n    $$\n\nBelow.\n", "a\n \nb", "Text[^a].\n\n[^a]: Note.\n\n    $$\n    a\n \n    b\n    $$\n\nBelow.\n", ""},
		{"display whitespace-only CR LF line in a footnote", "Text[^a].\n\n[^a]: Note.\n\n    $$\n    X\n    $$\n\nBelow.\n", "a\r\n \r\nb", "Text[^a].\n\n[^a]: Note.\n\n    $$\n    a\r\n \r\n    b\n    $$\n\nBelow.\n", ""},
	} {
		template, err := ParseRendered(row.template, true)
		if err != nil {
			t.Fatal(err)
		}
		Walk(template, func(node *Node) bool {
			node.Attrs = node.Attrs.withoutID()
			return true
		})
		tree := withFormulaSource(t, template, "math_block", row.source)
		rows = append(rows, mathBoundaryRow{name: row.name, tree: tree, canonical: tree, written: row.written, browserWritten: row.browserWritten})
	}
	return rows
}

// Each boundary reads as its full contextual tree after two writes, not merely without an error,
// and the browser's spelling reads as the tree the browser reads it as.
func TestMathHeldTextGroupBoundariesReadBack(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	for _, row := range mathBoundaryRows(t) {
		t.Run(row.name, func(t *testing.T) {
			if row.browserWritten != "" {
				want := row.browserCanonical
				if want == nil {
					want = row.canonical
				}
				if back, err := ParseRendering(row.browserWritten); err != nil || !back.Equal(want) {
					t.Fatalf("read the browser's %q = %#v, %v; want its full contextual tree", row.browserWritten, back, err)
				}
			}
			if row.written == "" {
				return
			}
			current := row.tree
			for pass := range 2 {
				written, err := Render(current)
				if err != nil || written != row.written {
					t.Fatalf("write %d = %q, %v; want %q", pass, written, err, row.written)
				}
				back, err := ParseRendering(written)
				if err != nil || !back.Equal(row.canonical) {
					t.Fatalf("read %d from %q = %#v, %v; want full contextual tree", pass, written, back, err)
				}
				if readBack, err := ReadBack(current); err != nil || !readBack.Equal(row.canonical) {
					t.Fatalf("ReadBack %d = %#v, %v", pass, readBack, err)
				}
				if clean := StripAnchorMarks(current); !clean.Equal(row.canonical) {
					t.Fatalf("StripAnchorMarks %d did not use contextual sources", pass)
				}
				current = back
			}
			doc, fragment := writeTree(t, row.tree)
			_ = doc
			read, err := Read(fragment)
			if err != nil || !read.Equal(row.canonical) {
				t.Fatalf("room read = %#v, %v; want full contextual tree", read, err)
			}
		})
	}
}

func TestMathSoftBreakKeepsTheFormulaBoundaryOnItsLine(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	// spellings is Go's spelling of each named row's tree with a soft break after its formula.
	spellings := map[string]string{
		"later formula":       "$\\text {a$  $}$\n",
		"prose after formula": "$\\text{a$  after \\} text.\n",
	}
	for _, row := range mathBoundaryRows(t) {
		want, named := spellings[row.name]
		if !named {
			continue
		}
		delete(spellings, row.name)
		tree := cloneNode(row.tree)
		tree.Children[0].Children = append(tree.Children[0].Children[:1], append([]*Node{{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(true)}}}}, tree.Children[0].Children[1:]...)...)
		written, err := Render(tree)
		if err != nil || written != want {
			t.Fatalf("%s soft break = %q, %v; want %q", row.name, written, err, want)
		}
		expected, err := ParseRendering(want)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			back, err := ReadBack(tree)
			if err != nil || !back.Equal(expected) {
				t.Fatalf("%s soft break full read-back: %v", row.name, err)
			}
			tree = back
		}
	}
	for name := range spellings {
		t.Errorf("no boundary row is named %q", name)
	}
}

// A room retains typed source as the contextual spelling appears and disappears. Marks after it
// use the width Read gives it, including the one space inserted at the boundary.
func TestMathContextualSourceKeepsTypingAndMarkPositions(t *testing.T) {
	// Each row seeds a room on a creating build, then exercises that room on its named build.
	for _, build := range mathBuilds {
		t.Run(build.name, func(t *testing.T) {
			restore := CreateStagedForTest()
			tree, err := Parse("Before $a$ after words $b$ tail words.\n\nNext words.\n")
			if err != nil {
				t.Fatal(err)
			}
			doc, fragment := writeTree(t, tree)
			if !build.creating {
				restore()
			} else {
				defer restore()
			}
			formula, source := formulaElement(t, fragment)
			typeInto(doc, source, `\text{a`)
			for transition, later := range []string{"}", "b", "}"} {
				read, err := Read(fragment)
				if err != nil {
					t.Fatal(err)
				}
				read.Children[0].Children[3].Children = mathText(later)
				writeUpdate(t, doc, fragment, read)
				read, err = Read(fragment)
				if err != nil {
					t.Fatal(err)
				}
				want := `\text{a`
				if later == "}" {
					want = `\text {a`
				}
				if got := MathSource(read.Children[0].Children[1]); got != want {
					t.Fatalf("transition %d source = %q, want %q", transition, got, want)
				}
				for _, quote := range []string{"after words", "tail words", "Next words"} {
					r, err := FindQuote(read, quote, nil, nil)
					if err != nil {
						t.Fatal(err)
					}
					id := fmt.Sprintf("boundary-%d-%s", transition, quote)
					doc.Transact(func(txn *crdt.Transaction) {
						err = MarkRange(txn, fragment, r, Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(id), By: Some("user:bob")}}})
					})
					if err != nil {
						t.Fatal(err)
					}
					after, err := Read(fragment)
					if err != nil {
						t.Fatal(err)
					}
					if found, marked, ok := FindMark(after, "proofComment", id); !ok || found != r || marked != quote {
						t.Fatalf("transition %d mark %q = %+v %q %t; want %+v", transition, quote, found, marked, ok, r)
					}
				}
				read.Children[1].Children[0].Text = fmt.Sprintf("Next words, edit %d.", transition)
				writeUpdate(t, doc, fragment, read)
				if kept, _ := formulaElement(t, fragment); kept != formula || roomSource(doc, formula) != `\text{a` {
					t.Fatalf("transition %d rewrote typed source to %q", transition, roomSource(doc, formula))
				}
			}
		})
	}
}

func TestMathWWWSpellingChangesOnlyAtAHeldGroupBoundary(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	for _, row := range []struct{ source, url, href, written string }{
		{"x", "www.a.b/}", "http://www.a.b/}", "$x$ www.a.b/}\n"},
		{`\text{ok}`, "www.a.b/}", "http://www.a.b/}", "$\\text{ok}$ www.a.b/}\n"},
		{`\text{a`, "www.a.b/{x}", "http://www.a.b/{x}", "$\\text{a$ www.a.b/{x}\n"},
		{`\text{a`, "https://a.b/}", "https://a.b/}", "$\\text {a$ https://a.b/}\n"},
	} {
		tree := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
			{Type: "math_inline", Children: mathText(row.source)},
			{Type: "text", Text: " "},
			{Type: "text", Text: row.url, Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(row.href), Title: Null[string]()}}}}},
		}}}}
		if written, err := Render(tree); err != nil || written != row.written {
			t.Fatalf("%q beside %q = %q, %v; want %q", row.source, row.url, written, err, row.written)
		}
	}
}
