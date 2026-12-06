package pmdoc

import (
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// mathBoundaryRow holds a live tree, the contextual tree its writer reads back, and its spelling.
// The browser takes these full trees from the shared canonical-source file.
type mathBoundaryRow struct {
	name            string
	tree, canonical *Node
	written         string
}

func mathBoundaryRows(t *testing.T) []mathBoundaryRow {
	t.Helper()
	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	formula := func(source string, marks ...Mark) *Node {
		return &Node{Type: "math_inline", Marks: marks, Children: mathText(source)}
	}
	para := func(children ...*Node) *Node { return &Node{Type: "paragraph", Children: children} }
	doc := func(blocks ...*Node) *Node { return &Node{Type: "doc", Children: blocks} }
	strong := Mark{Type: "strong", Attrs: Attrs{"marker": "*"}}
	emphasis := Mark{Type: "emphasis", Attrs: Attrs{"marker": "*"}}
	link := Mark{Type: "link", Attrs: Attrs{"href": "u", "title": nil}}
	code := Mark{Type: "inlineCode"}
	rows := []mathBoundaryRow{}
	keep := func(name string, tree *Node, written string) {
		rows = append(rows, mathBoundaryRow{name, tree, tree, written})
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
	keep("real line ending", doc(para(formula(`\text{a`), &Node{Type: "hardbreak", Attrs: Attrs{"isInline": false}}, text("}"))), "$\\text{a$\\\n}\n")
	keep("image alt brace", doc(para(formula(`\text{a`), text(" "), &Node{Type: "image", Attrs: Attrs{"src": "u", "alt": "}", "title": nil}})), "$\\text{a$ ![\\}](u)\n")
	keep("image alt punctuation", doc(para(formula(`\text{a`), text(" "), &Node{Type: "image", Attrs: Attrs{"src": "u", "alt": "*}*", "title": nil}})), "$\\text{a$ ![\\*\\}\\*](u)\n")
	keep("escaped image alt", doc(para(formula(`\text{a`), text(" "), &Node{Type: "image", Attrs: Attrs{"src": "u", "alt": `\}`, "title": nil}})), "$\\text{a$ ![\\\\\\}](u)\n")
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
		{"later raw HTML", &Node{Type: "html", Attrs: Attrs{"value": `<i data-x="}">`}}, `<i data-x="}">`},
		{"later link destination", text("link", Mark{Type: "link", Attrs: Attrs{"href": "u}", "title": nil}}), "[link](u})"},
		{"later image destination", &Node{Type: "image", Attrs: Attrs{"src": "u}", "alt": "a", "title": nil}}, "![a](u})"},
	} {
		rows = append(rows, mathBoundaryRow{row.name,
			doc(para(formula(`\text{a`), text(" "), row.later)),
			doc(para(formula(`\text {a`), text(" "), row.later)),
			"$\\text {a$ " + row.written + "\n"})
	}
	rows = append(rows, mathBoundaryRow{"cascade through prose",
		doc(para(formula(`\text{a\text{b`), text("}"), formula("}"))),
		doc(para(formula(`\text {a\text {b`), text("}"), formula("}"))),
		"$\\text {a\\text {b$}$}$\n"})
	www := text("www.a.b/}", Mark{Type: "link", Attrs: Attrs{"href": "http://www.a.b/}", "title": nil}})
	rows = append(rows, mathBoundaryRow{"two incomplete formulas before a www link",
		doc(para(formula(`\text{a`), text(" "), formula(`\text{b`), text(" "), www)),
		doc(para(formula(`\text {a`), text(" "), formula(`\text {b`), text(" "), www)),
		"$\\text {a$ $\\text {b$ [www.a.b/}](http://www.a.b/})\n"})
	for _, row := range []struct{ name, template, written string }{
		{"separate table cells", "| h | i |\n| --- | --- |\n| $X$ | } |\n", "| h | i |\n| --- | --- |\n| $\\text{a$ | } |\n"},
		{"same table cell prose", "| h |\n| --- |\n| $X$ } |\n", "| h |\n| --- |\n| $\\text{a$ \\} |\n"},
		{"same table cell formula", "| h |\n| --- |\n| $X$ $}$ |\n", "| h |\n| --- |\n| $\\text {a$ $}$ |\n"},
	} {
		tree, err := parseMathRendering(row.template, true)
		if err != nil {
			t.Fatal(err)
		}
		Walk(tree, func(node *Node) bool {
			delete(node.Attrs, "blockId")
			if node.Type == "math_inline" && MathSource(node) == "X" {
				node.Children = mathText(`\text{a`)
			}
			return true
		})
		canonical, err := parseMathRendering(row.written, true)
		if err != nil {
			t.Fatal(err)
		}
		Walk(canonical, func(node *Node) bool {
			delete(node.Attrs, "blockId")
			return true
		})
		rows = append(rows, mathBoundaryRow{row.name, tree, canonical, row.written})
	}
	return rows
}

// Each boundary reads as its full contextual tree after two writes, not merely without an error.
func TestMathHeldTextGroupBoundariesReadBack(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	for _, row := range mathBoundaryRows(t) {
		t.Run(row.name, func(t *testing.T) {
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
	for _, row := range mathBoundaryRows(t) {
		if row.name != "later formula" && row.name != "prose after formula" {
			continue
		}
		tree := cloneNode(row.tree)
		tree.Children[0].Children = append(tree.Children[0].Children[:1], append([]*Node{{Type: "hardbreak", Attrs: Attrs{"isInline": true}}}, tree.Children[0].Children[1:]...)...)
		want := row.written
		if row.name == "later formula" {
			want = "$\\text {a$  $}$\n"
		} else {
			want = "$\\text{a$  after \\} text.\n"
		}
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
						err = MarkRange(txn, fragment, r, Mark{Type: "proofComment", Attrs: Attrs{"by": "user:bob", "id": id}})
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
			{Type: "text", Text: row.url, Marks: []Mark{{Type: "link", Attrs: Attrs{"href": row.href, "title": nil}}}},
		}}}}
		if written, err := Render(tree); err != nil || written != row.written {
			t.Fatalf("%q beside %q = %q, %v; want %q", row.source, row.url, written, err, row.written)
		}
	}
}
