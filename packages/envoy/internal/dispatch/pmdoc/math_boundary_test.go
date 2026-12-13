package pmdoc

import (
	"fmt"
	"slices"
	"strings"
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
	// stored is the contextual tree before text line feeds are written as hard breaks. Only
	// the text-LF row differs from canonical; both trees keep exactly the same formula sources.
	stored *Node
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
	// Prose closers remain escaped even above an ordinary opener while a held group lies below.
	keep("nested prose braces", doc(para(formula(`\text{a{b`), text("}}}"))), "$\\text{a{b$\\}\\}\\}\n")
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
	rows = append(rows, mathBoundaryRow{name: "text line ending before raw HTML",
		tree:      doc(para(formula(`\text{a`), text("x\n"), inlineHTML(`<i data-x="}">`))),
		canonical: doc(para(formula(`\text{a`), text("x"), hardbreak, inlineHTML(`<i data-x="}">`))),
		stored:    doc(para(formula(`\text{a`), text("x\n"), inlineHTML(`<i data-x="}">`))),
		written:   "$\\text{a$x\\\n<i data-x=\"}\">\n"})
	rows = append(rows, mathBoundaryRow{name: "verb before adjacent raw HTML",
		tree:      doc(para(formula(`\verb|\text{a|`), inlineHTML(`<i data-x="}">`))),
		canonical: doc(para(formula(`\verb|\text|\verb|{a|`), inlineHTML(`<i data-x="}">`))),
		written:   "$\\verb|\\text|\\verb|{a|$<i data-x=\"}\">\n"})
	// A raw `}` delimiter cannot be copied at the split: each part chooses a safe delimiter
	// through verbSpelling, including the part ending in a literal backslash.
	rows = append(rows, mathBoundaryRow{name: "brace-delimited verb before adjacent raw HTML",
		tree:      doc(para(formula(`\verb}\text{a\}`), inlineHTML(`<i data-x="}">`))),
		canonical: doc(para(formula(`\verb|\text|\verb|{a\|`), inlineHTML(`<i data-x="}">`))),
		written:   "$\\verb|\\text|\\verb|{a\\|$<i data-x=\"}\">\n"})
	// A consuming command or script still receives one argument, not only the first split part.
	// The operator's limits must remain attached to that operator.
	for _, row := range []struct{ name, source, canonical string }{
		{"operator", `\mathop\verb|\text{a|\limits`, `\mathop{\verb|\text|\verb|{a|}\limits`},
		{"superscript", `x^\verb|\text{a|`, `x^{\verb|\text|\verb|{a|}`},
		{"subscript", `x_\verb|\text{a|`, `x_{\verb|\text|\verb|{a|}`},
	} {
		rows = append(rows, mathBoundaryRow{name: row.name + " argument before adjacent raw HTML",
			tree:      doc(para(formula(row.source), inlineHTML(`<i data-x="}">`))),
			canonical: doc(para(formula(row.canonical), inlineHTML(`<i data-x="}">`))),
			written:   "$" + row.canonical + "$<i data-x=\"}\">\n"})
	}
	keep("code padding before a non-heading", doc(para(formula(`\verb|\text{a|`), text("#}", code))),
		"$\\verb|\\text{a|$`\n#} `\n")
	rows = append(rows, mathBoundaryRow{name: "code padding refused before a heading",
		tree:      doc(para(formula(`\verb|\text{a|`), text("# }", code))),
		canonical: doc(para(formula(`\verb|\text|\verb|{a|`), text("# }", code))),
		written:   "$\\verb|\\text|\\verb|{a|$`# }`\n"})
	// The library's code writer would write this value's line feed before `#` as a space. A code
	// span the scan reads keeps it in the browser too, where its next line continues the paragraph.
	keep("padded code keeps a line feed before a protected character",
		doc(para(formula(`\text{a`), text("}\n#x", code))), "$\\text{a$`\n}\n#x `\n")
	// Padding must keep every value line, not only the line holding the triggering brace. Here
	// the last line plus the padding space and fence is a list opener, so padding is refused.
	rows = append(rows, mathBoundaryRow{name: "code padding refuses a last-line list opener",
		tree:      doc(para(formula(`\verb|\text{a|`), text("}\nx`y``z\n-", code))),
		canonical: doc(para(formula(`\verb|\text|\verb|{a|`), text("}\nx`y``z\n-", code))),
		written:   "$\\verb|\\text|\\verb|{a|$```}\nx`y``z\n-```\n"})
	// Goldmark alone opens an HTML block at meta, even after the line's indentation.
	rows = append(rows, mathBoundaryRow{name: "code padding refuses indented meta",
		tree:      doc(para(formula(`\verb|\text{a|`), text("  <meta x>}", code))),
		canonical: doc(para(formula(`\verb|\text|\verb|{a|`), text("  <meta x>}", code))),
		written:   "$\\verb|\\text|\\verb|{a|$`  <meta x>}`\n"})
	keep("code padding reuses repeated line verdicts",
		doc(para(formula(`\verb|\text{a|`), text("}\nx\nx\nx", code))),
		"$\\verb|\\text{a|$`\n}\nx\nx\nx `\n")
	// Unlike verb content, a real open text group is already a KaTeX error and may be spaced
	// in an editor-only tree with no line slot.
	rows = append(rows, mathBoundaryRow{name: "refused text group before adjacent raw HTML",
		tree:      doc(para(formula(`\text{a`), inlineHTML(`<i data-x="}">`))),
		canonical: doc(para(formula(`\text {a`), inlineHTML(`<i data-x="}">`))),
		written:   "$\\text {a$<i data-x=\"}\">\n"})
	label := Attrs{Core: FootnoteAttrs{Label: Some("a}")}}
	keep("stored math grammar escapes dollars and footnote braces",
		doc(para(formula("x"), text(" $ "), &Node{Type: "footnote_reference", Attrs: label}, text(".")),
			&Node{Type: "footnote_definition", Attrs: label, Children: []*Node{para(text("Note."))}}),
		"$x$ \\$ [^a\\}].\n\n[^a\\}]: Note.\n")
	// The scan reads a label as its writer writes it: the backslash doubled before punctuation and
	// the brace escaped, so the label's brace closes no held group in either engine.
	backslashLabel := Attrs{Core: FootnoteAttrs{Label: Some(`\}`)}}
	keep("footnote label backslash beside a held group",
		doc(para(formula(`\text{a`), text(" "), &Node{Type: "footnote_reference", Attrs: backslashLabel}, text(".")),
			&Node{Type: "footnote_definition", Attrs: backslashLabel, Children: []*Node{para(text("Note."))}}),
		"$\\text{a$ [^\\\\\\}].\n\n[^\\\\\\}]: Note.\n")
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
		// A fence of three backticks opens no code block behind the strong delimiter, so the space
		// before this code stays a slot (opensBlockAfter).
		{"later strong code span with a fence", text("}\nx`y``z", code, strong), "**```}\nx`y``z```**"},
	} {
		// Each tree is Markdown-readable with a soft line ending at its space. Keep the source,
		// rather than recording the old spaced-opener fallback.
		keep(row.name, doc(para(formula(`\text{a`), text(" "), row.later)), "$\\text{a$\n"+row.written+"\n")
	}
	// A `}` in a link's or an image's destination is written `\}`, which both readers decode as
	// `}`, so the formula keeps its source.
	keep("later link destination", doc(para(formula(`\text{a`), text(" "), text("link", Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("u}"), Title: Null[string]()}}}))), "$\\text{a$ [link](u\\})\n")
	keep("later image destination", doc(para(formula(`\text{a`), text(" "), image("u}", "a"))), "$\\text{a$ ![a](u\\})\n")
	rows = append(rows, mathBoundaryRow{name: "cascade through prose",
		tree: doc(para(formula(`\text{a\text{b`), text("}"), formula("}"))),
		// Only the inner refused group needs spacing. Keep the prose closer escaped so it cannot
		// expose the outer held group to the later formula's brace.
		canonical: doc(para(formula(`\text{a\text {b`), text("}"), formula("}"))),
		written:   "$\\text{a\\text {b$\\}$}$\n"})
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
	// Seed 2026121121, indices 8848 and 12100. The outer dollars are text, not a formula:
	// only `$x$` pairs. Writing the text's first dollar as `\$` must not let the preceding
	// GFM URL absorb it and that formula. These rows start with the Markdown reading, not a
	// hand-built approximation of its code span and table-pipe escapes. A document holding a
	// formula writes a protocol URL's address in angle brackets whatever follows it, so the
	// boundary scan's bounded check (writeInlineRun) meets a bare www link, which the last row
	// holds.
	for _, row := range []struct{ name, link, code string }{
		{"angle URL before a text dollar in a cell 8848", "<https://u/a%7D>", "\\alpha\\verb\\|=$ "},
		{"angle URL before a text dollar in a cell 12100", "<https://u/a%7D>", "\\alpha\\verb*!\\!\\verb*!\\|\\!\\verb*!\\|\\!\\verb*!\\|;b!$ "},
		{"www link before a text dollar in a cell", "[www.u.b/a](http://www.u.b/a)", "\\alpha\\verb\\|=$ "},
	} {
		markdown := "| h |\n| --- |\n| Before " + row.link + "$\\text{$x$}\\text{\\char`" + row.code + "`}` after. |\n"
		tree, err := ParseRendered(markdown, true)
		if err != nil {
			t.Fatal(err)
		}
		if formulas := formulaSources(tree, "math_inline"); len(formulas) != 1 || formulas[0] != "x" {
			t.Fatalf("%s reads the formulas %q, want x", row.name, formulas)
		}
		Walk(tree, func(node *Node) bool {
			node.Attrs = node.Attrs.withoutID()
			return true
		})
		keep(row.name, tree, "| h |\n| --- |\n| Before "+row.link+"\\$\\text{$x$}\\text{\\char`"+row.code+"`}\\` after. |\n")
	}
	// These Markdown-readable spans hold no run of one backtick. A boundary slot uses that
	// short fence instead of Go's ordinary three-backtick fence, which would start a block.
	// A line four columns in opens no HTML block in either reader, so padding keeps the source.
	// A bare www link bounded off the text after it is an explicit link to the scan too, whose
	// label and destination braces are escaped as prose above the ordinary `{` is.
	for _, row := range []struct{ name, markdown, written string }{
		{"short boundary fence before a last-line dash", "$\\text{a$\n`}\n``\n-`\n", ""},
		{"short boundary fence before a list-like value", "$\\text{a$\n`- }\n``z`\n", ""},
		{"short boundary fence before indented meta", "$\\text{a$\n`  <meta x>}\n``z`\n", ""},
		{"code padding before meta four columns in", "$\\text{a$`\n    <meta x>} `\n", ""},
		{"code padding before a div line four columns in", "$\\text{a$`\n}\n    <div y> `\n", ""},
		{"bounded www link after a prose brace", "$\\text{a$ { [www.a.b/x}](http://www.a.b/x\\})x\n",
			"$\\text{a$ { [www.a.b/x\\}](http://www.a.b/x\\})x\n"},
	} {
		tree, err := ParseRendered(row.markdown, true)
		if err != nil {
			t.Fatal(err)
		}
		if formulas := formulaSources(tree, "math_inline"); len(formulas) != 1 || formulas[0] != `\text{a` {
			t.Fatalf("%s reads the formulas %q, want the held source", row.name, formulas)
		}
		Walk(tree, func(node *Node) bool {
			node.Attrs = node.Attrs.withoutID()
			return true
		})
		written := row.written
		if written == "" {
			written = row.markdown
		}
		keep(row.name, tree, written)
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
				stored := row.canonical
				if pass == 0 && row.stored != nil {
					stored = row.stored
				}
				if clean := StripAnchorMarks(current); !clean.Equal(stored) {
					t.Fatalf("StripAnchorMarks %d did not use contextual sources", pass)
				}
				current = back
			}
			doc, fragment := writeTree(t, row.tree)
			_ = doc
			read, err := Read(fragment)
			stored := row.canonical
			if row.stored != nil {
				stored = row.stored
			}
			if err != nil || !read.Equal(stored) {
				t.Fatalf("room read = %#v, %v; want full contextual tree", read, err)
			}
		})
	}
}

func TestMathSoftBreakKeepsFormulaBytesAtALineSlot(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	// spellings is Go's spelling of each named row's tree with a soft break after its formula.
	spellings := map[string]string{
		"later formula":       "$\\text{a$&#32;\n$}$\n",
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
			// A level-3 heading has no line slot, so this retains the contextual-width check.
			tree, err := Parse("### Before $a$ after words $b$ tail words.\n\nNext words.\n")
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
		{`\text{a`, "https://a.b/}", "https://a.b/}", "$\\text{a$\n<https://a.b/}>\n"},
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
	// A level-3 heading has no line slot, so the explicit link the scan selects (boundaryWWWNodes)
	// is what keeps the www link's braces escapable and both formulas' bytes: written bare, the
	// link's `}` would close the second formula's group, which would then be written apart.
	heading := &Node{Type: "doc", Children: []*Node{{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(3.0)}}, Children: []*Node{
		{Type: "math_inline", Children: mathText(`\text{a`)},
		{Type: "text", Text: " "},
		{Type: "math_inline", Children: mathText(`\text{b`)},
		{Type: "text", Text: " "},
		{Type: "text", Text: "www.a.b/}", Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("http://www.a.b/}"), Title: Null[string]()}}}}},
	}}}}
	const want = "### $\\text{a$ $\\text{b$ [www.a.b/\\}](http://www.a.b/\\})\n"
	written, err := Render(heading)
	if err != nil || written != want {
		t.Fatalf("the level-3 heading is written %q, %v; want %q", written, err, want)
	}
	back, err := ParseRendered(written, true)
	if err != nil {
		t.Fatalf("read %q: %v", written, err)
	}
	if got := formulaSources(back, "math_inline"); len(got) != 2 || got[0] != `\text{a` || got[1] != `\text{b` {
		t.Fatalf("%q reads back the formulas %q, want %q and %q", written, got, `\text{a`, `\text{b`)
	}
}

// The adjacent HTML tree is editor-only: no line slot can keep its raw brace away from the
// formula. Read uses a split verb, while an unrelated room edit keeps the source as typed.
func TestMathBoundaryVerbSplitKeepsTypingAndMarkPositions(t *testing.T) {
	for _, build := range mathBuilds {
		t.Run(build.name, func(t *testing.T) {
			restore := CreateStagedForTest()
			tree, err := Parse("Before $a$<i data-x=\"}\"> after words.\n\nNext words.\n")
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
			typeInto(doc, source, `\verb|\text{a|`)
			read, err := Read(fragment)
			if err != nil {
				t.Fatal(err)
			}
			if got := MathSource(read.Children[0].Children[1]); got != `\verb|\text|\verb|{a|` {
				t.Fatalf("contextual source = %q, want the content-preserving verb split", got)
			}
			for _, quote := range []string{"after words", "Next words"} {
				r, err := FindQuote(read, quote, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				doc.Transact(func(txn *crdt.Transaction) {
					err = MarkRange(txn, fragment, r, Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(quote), By: Some("user:bob")}}})
				})
				if err != nil {
					t.Fatal(err)
				}
				marked, err := Read(fragment)
				if err != nil {
					t.Fatal(err)
				}
				if got, text, ok := FindMark(marked, "proofComment", quote); !ok || got != r || text != quote {
					t.Fatalf("mark %q = %+v %q %t; want %+v", quote, got, text, ok, r)
				}
			}
			read.Children[1].Children[0].Text = "Next words, unrelated edit."
			writeUpdate(t, doc, fragment, read)
			if kept, _ := formulaElement(t, fragment); kept != formula || roomSource(doc, formula) != `\verb|\text{a|` {
				t.Fatalf("unrelated edit rewrote live source to %q", roomSource(doc, formula))
			}
		})
	}
}

// TestWrittenByKeepsTheLinkOfAnAddressAFormulaDocumentWritesAsALink: a document holding a formula
// writes an address the angle brackets cannot hold, one holding an ASCII control, as an explicit
// link (writtenAsAddress), so the marks a replace's weighing reads for that text written over
// `see ` (TextblockAt.WrittenBy) hold the link; a document with no formula writes the address as
// its text, under no link of its own.
func TestWrittenByKeepsTheLinkOfAnAddressAFormulaDocumentWritesAsALink(t *testing.T) {
	t.Parallel()
	const address = "https://e.example/a\u0001b"
	for _, test := range []struct {
		name    string
		formula bool
	}{{"holding a formula", true}, {"with no formula", false}} {
		t.Run(test.name, func(t *testing.T) {
			link := &Node{Type: "text", Text: address, Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(address), Title: Null[string]()}}}}}
			see := &Node{Type: "text", Text: "see "}
			children := []*Node{see}
			if test.formula {
				children = append([]*Node{{Type: "math_inline", Children: mathText("x")}, {Type: "text", Text: " "}}, children...)
			}
			from := 1
			for _, node := range children[:len(children)-1] {
				from += nodeSize(node)
			}
			doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: children}}}
			at, ok := ContainingTextblock(doc, from)
			if !ok {
				t.Fatalf("no textblock at %d", from)
			}
			if written := at.WrittenBy(Range{From: from, To: from + nodeSize(see)}, []*Node{link}); containsMark(written.First, "link") != test.formula {
				t.Fatalf("WrittenBy(%q).First = %+v, want the link held: %t", address, written.First, test.formula)
			}
		})
	}
}

// TestKeptOnSpaceFollowsTheWritersMarkOrder: a replace inside a bold or italic span keeps a part of
// the span on a space (TextblockAt.KeptOnSpace) exactly where the writer then closes the span at
// that space, which it writes as a character reference, one for each part. A document holding a
// formula once the replace is written keeps an open mark open into a text that carries it
// (continuingMarks), so a link or a bold mark the written text opens inside the span leaves it
// whole; a document with no formula writes a link outside bold and bold outside italic, and splits
// the span. Later rows remove the document's only formula, write its first, break a kept part's
// line, where the writer opens the next line's marks afresh, end a kept part at a line feed the
// writer writes as a hard break, which it closes the span at, and keep an empty formula, which the
// writer drops, both in a document holding a formula and in one with no other.
func TestKeptOnSpaceFollowsTheWritersMarkOrder(t *testing.T) {
	t.Parallel()
	const address = "https://e.example/a\u0001b"
	text := func(value string, kinds ...string) *Node {
		node := &Node{Type: "text", Text: value}
		for _, kind := range kinds {
			node.Marks = append(node.Marks, Mark{Type: kind})
		}
		return node
	}
	linked := func(node *Node, href string) *Node {
		node.Marks = append(node.Marks, Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href), Title: Null[string]()}}})
		return node
	}
	formula := func(kinds ...string) *Node {
		node := &Node{Type: "math_inline", Children: mathText("x")}
		for _, kind := range kinds {
			node.Marks = append(node.Marks, Mark{Type: kind})
		}
		return node
	}
	plainLead := func() []*Node { return []*Node{text("y ")} }
	formulaLead := func() []*Node { return []*Node{formula(), text(" ")} }
	// replace is a paragraph, lead then the span's text before the find, under it and after it, and
	// the text written over the find.
	type replace struct{ lead, before, found, after, written []*Node }
	inBold := func(lead []*Node, written ...*Node) replace {
		return replace{lead, []*Node{text("Sami ", "strong")}, []*Node{text("said", "strong")}, []*Node{text(" bold", "strong")}, written}
	}
	inItalic := func(lead []*Node, written ...*Node) replace {
		return replace{lead, []*Node{text("keep ", "emphasis")}, []*Node{text("this", "emphasis")}, []*Node{text(" text", "emphasis")}, written}
	}
	aroundTheFormula := func(written ...*Node) replace {
		return replace{plainLead(), []*Node{text("left ", "strong")}, []*Node{text("A ", "strong"), formula("strong"), text(" B", "strong")}, []*Node{text(" right", "strong")}, written}
	}
	bothParts, boldParts := []string{"keep ", " text"}, []string{"Sami ", " bold"}
	for _, row := range []struct {
		name, mark string
		edit       func() replace
		kept       []string
	}{
		{"a link written bold in a bold span/no formula", "strong", func() replace { return inBold(plainLead(), linked(text("X", "strong"), "u")) }, boldParts},
		{"a link written bold in a bold span/beside a formula", "strong", func() replace { return inBold(formulaLead(), linked(text("X", "strong"), "u")) }, nil},
		{"bold written in an italic span/no formula", "emphasis", func() replace { return inItalic(plainLead(), text("that", "emphasis", "strong")) }, bothParts},
		{"bold written in an italic span/beside a formula", "emphasis", func() replace { return inItalic(formulaLead(), text("that", "emphasis", "strong")) }, nil},
		{"an address holding a control written bold in a bold span/no formula", "strong", func() replace { return inBold(plainLead(), linked(text(address, "strong"), address)) }, nil},
		{"an address holding a control written bold in a bold span/beside a formula", "strong", func() replace { return inBold(formulaLead(), linked(text(address, "strong"), address)) }, nil},
		{"plain text in a bold span/no formula", "strong", func() replace { return inBold(plainLead(), text("X")) }, boldParts},
		{"plain text in a bold span/beside a formula", "strong", func() replace { return inBold(formulaLead(), text("X")) }, boldParts},
		{"a link written bold over the only formula", "strong", func() replace { return aroundTheFormula(linked(text("X", "strong"), "u")) }, []string{"left ", " right"}},
		{"an address holding a control written bold over the only formula", "strong", func() replace { return aroundTheFormula(linked(text(address, "strong"), address)) }, nil},
		{"a first formula and a link written bold in a bold span", "strong", func() replace { return inBold(plainLead(), formula("strong"), linked(text("X", "strong"), "u")) }, nil},
		{"a line of a kept part that a link opens", "strong", func() replace {
			return replace{formulaLead(), []*Node{text("Sami ", "strong"), linked(text("see\nthe ", "strong"), "u")}, []*Node{text("said", "strong")}, []*Node{text(" bold", "strong")}, []*Node{text("X", "strong")}}
		}, []string{"Sami see\nthe "}},
		{"a line feed written as a hard break at a kept part's end", "strong", func() replace {
			return replace{plainLead(), []*Node{text("line one\n", "strong")}, []*Node{text("said bold", "strong")}, nil, []*Node{text("X")}}
		}, nil},
		{"a line feed written as a hard break at a kept part's start", "strong", func() replace {
			return replace{plainLead(), nil, []*Node{text("said", "strong")}, []*Node{text("\nbold", "strong")}, []*Node{text("X")}}
		}, nil},
		{"an empty formula under a link at a kept part's end/beside a formula", "strong", func() replace {
			empty := linked(&Node{Type: "math_inline", Children: mathText(" "), Marks: []Mark{{Type: "strong"}}}, "v")
			return replace{formulaLead(), []*Node{text("Sami ", "strong"), empty}, []*Node{text("said", "strong")}, []*Node{text(" bold", "strong")}, []*Node{text("X", "strong")}}
		}, nil},
		{"an empty formula without the link a kept part opened outside the span", "strong", func() replace {
			empty := &Node{Type: "math_inline", Children: mathText(" "), Marks: []Mark{{Type: "strong"}}}
			lead := append(formulaLead(), linked(text("see "), "u"))
			return replace{lead, []*Node{linked(text("Sami ", "strong"), "u"), empty}, []*Node{text("said", "strong")}, []*Node{text(" bold", "strong")}, []*Node{text("X", "strong")}}
		}, []string{"Sami  "}},
		{"an empty formula under a link at a kept part's end/no other formula", "strong", func() replace {
			empty := linked(&Node{Type: "math_inline", Children: mathText(" "), Marks: []Mark{{Type: "strong"}}}, "v")
			return replace{plainLead(), []*Node{text("Sami ", "strong"), empty}, []*Node{text("said", "strong")}, []*Node{text(" bold", "strong")}, []*Node{text("X", "strong")}}
		}, nil},
		{"an empty formula at a kept part's end before plain text", "strong", func() replace {
			empty := &Node{Type: "math_inline", Children: mathText(" "), Marks: []Mark{{Type: "strong"}}}
			return replace{plainLead(), []*Node{text("Sami ", "strong"), empty}, []*Node{text("said", "strong")}, []*Node{text(" bold", "strong")}, []*Node{text("X")}}
		}, []string{"Sami  ", " bold"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			edit := row.edit()
			document := func(parts ...[]*Node) *Node {
				var children []*Node
				for _, part := range parts {
					children = append(children, part...)
				}
				return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: children}}}
			}
			size := func(nodes []*Node) int {
				total := 0
				for _, node := range nodes {
					total += nodeSize(node)
				}
				return total
			}
			from := 1 + size(edit.lead)
			span := Range{From: from, To: from + size(edit.before) + size(edit.found) + size(edit.after)}
			r := Range{From: from + size(edit.before), To: from + size(edit.before) + size(edit.found)}
			at, ok := ContainingTextblock(document(edit.lead, edit.before, edit.found, edit.after), r.From)
			if !ok {
				t.Fatalf("no textblock at %d", r.From)
			}
			kept := at.KeptOnSpace(Mark{Type: row.mark}, span, r, at.WrittenBy(r, edit.written))
			markdown, err := Render(document(edit.lead, edit.before, edit.written, edit.after))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(kept, row.kept) || strings.Count(markdown, "&#32;") != len(row.kept) {
				t.Fatalf("kept %q, and the writer writes %q; want kept %q, each written with a character reference", kept, markdown, row.kept)
			}
		})
	}
}
