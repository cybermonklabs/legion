package pmdoc

import "testing"

// Multiline HTML that is not a whole block of HTML on its own keeps the bytes and the range the
// renderer wrote before multiline flow HTML took its holder's prefix: HTML that opens no block,
// HTML after words in its paragraph, HTML after a task item's checkbox, and values a reader takes
// as more than one block or as another value - a blank line in a block of kind 6, text after a
// raw block's end, a final line feed, spaces before the opening tag. HTML of one line keeps its
// bytes in every holder. A footnote definition keeps the bytes of every such paragraph, a whole
// block of HTML too, since the correction takes list items and quotes alone, and so does a typed
// block, whose lines carry no prefix of their own. Each row's markdown and HTML paragraph range
// are the renderer's at the base the correction started from.
func TestMultilineHTMLOutsideAWholeFlowBlockKeepsItsBytes(t *testing.T) {
	t.Parallel()
	reference := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "x"}, {Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("a")}}}}}
	task := func(children ...*Node) *Node {
		return &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Checked: Some(false), Label: Some("•"), ListType: Some("bullet"), Spread: Some(false)}}, Children: children}
	}
	quote := func(children ...*Node) *Node { return &Node{Type: "blockquote", Children: children} }
	holders := map[string]func(*Node) *Node{
		"item": func(p *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{bulletList(false, listItem(false, p), listItem(false, paragraph("right")))}}
		},
		"quote": func(p *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{quote(p), paragraph("right")}}
		},
		"task": func(p *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{bulletList(false, task(p), listItem(false, paragraph("right")))}}
		},
		"footnote": func(p *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{reference, footnoteDefinition("a", paragraph("words"), p), paragraph("right")}}
		},
		"footnote in item": func(p *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{bulletList(false, listItem(false, reference, footnoteDefinition("a", paragraph("words"), p, paragraph("after"))), listItem(false, paragraph("right")))}}
		},
		"quote in footnote": func(p *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{reference, footnoteDefinition("a", quote(paragraph("words"), p, paragraph("after"))), paragraph("right")}}
		},
		"typed": func(p *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{{Type: "requirement", Attrs: Attrs{BlockID: Some("r1")}, Children: []*Node{paragraph("words"), p, paragraph("after")}}, paragraph("right")}}
		},
	}
	for _, row := range []struct {
		value, holder string
		words         bool
		want          string
		from, to      int
	}{
		{"<span a=\"\nfoo\n\">", "item", false, "- <span a=\"\nfoo\n\">\n- right\n", 2, 18},
		{"<span a=\"\nfoo\n\">", "item", true, "- x <span a=\"\nfoo\n\">\n- right\n", 2, 20},
		{"<span a=\"\nfoo\n\">", "quote", false, "> <span a=\"\nfoo\n\">\n\nright\n", 2, 18},
		{"<span a=\"\nfoo\n\">", "quote", true, "> x <span a=\"\nfoo\n\">\n\nright\n", 2, 20},
		{"<span a=\"\nfoo\n\">", "task", false, "- [ ] <span a=\"\nfoo\n\">\n- right\n", 6, 22},
		{"<span a=\"\nfoo\n\">", "task", true, "- [ ] x <span a=\"\nfoo\n\">\n- right\n", 6, 24},
		{"<div>\n\nbody\n</div>", "item", false, "- <div>\n\nbody\n</div>\n- right\n", 2, 20},
		{"<div>\n\nbody\n</div>", "item", true, "- x <div>\n\nbody\n</div>\n- right\n", 2, 22},
		{"<div>\n\nbody\n</div>", "quote", false, "> <div>\n\nbody\n</div>\n\nright\n", 2, 20},
		{"<div>\n\nbody\n</div>", "quote", true, "> x <div>\n\nbody\n</div>\n\nright\n", 2, 22},
		{"<div>\n\nbody\n</div>", "task", false, "- [ ] <div>\n\nbody\n</div>\n- right\n", 6, 24},
		{"<div>\n\nbody\n</div>", "task", true, "- [ ] x <div>\n\nbody\n</div>\n- right\n", 6, 26},
		{"<pre>\n</pre>\nmore", "item", false, "- <pre>\n</pre>\nmore\n- right\n", 2, 19},
		{"<pre>\n</pre>\nmore", "item", true, "- x <pre>\n</pre>\nmore\n- right\n", 2, 21},
		{"<pre>\n</pre>\nmore", "quote", false, "> <pre>\n</pre>\nmore\n\nright\n", 2, 19},
		{"<pre>\n</pre>\nmore", "quote", true, "> x <pre>\n</pre>\nmore\n\nright\n", 2, 21},
		{"<pre>\n</pre>\nmore", "task", false, "- [ ] <pre>\n</pre>\nmore\n- right\n", 6, 23},
		{"<pre>\n</pre>\nmore", "task", true, "- [ ] x <pre>\n</pre>\nmore\n- right\n", 6, 25},
		{"<pre>\ncode\n</pre>\n", "item", false, "- <pre>\ncode\n</pre>\n\n- right\n", 2, 20},
		{"<pre>\ncode\n</pre>\n", "item", true, "- x <pre>\ncode\n</pre>\n\n- right\n", 2, 22},
		{"<pre>\ncode\n</pre>\n", "quote", false, "> <pre>\ncode\n</pre>\n\n\nright\n", 2, 20},
		{"<pre>\ncode\n</pre>\n", "quote", true, "> x <pre>\ncode\n</pre>\n\n\nright\n", 2, 22},
		{"<pre>\ncode\n</pre>\n", "task", false, "- [ ] <pre>\ncode\n</pre>\n\n- right\n", 6, 24},
		{"<pre>\ncode\n</pre>\n", "task", true, "- [ ] x <pre>\ncode\n</pre>\n\n- right\n", 6, 26},
		{" <pre>\ncode\n</pre>", "item", false, "-  <pre>\ncode\n</pre>\n- right\n", 2, 20},
		{" <pre>\ncode\n</pre>", "item", true, "- x  <pre>\ncode\n</pre>\n- right\n", 2, 22},
		{" <pre>\ncode\n</pre>", "quote", false, ">  <pre>\ncode\n</pre>\n\nright\n", 2, 20},
		{" <pre>\ncode\n</pre>", "quote", true, "> x  <pre>\ncode\n</pre>\n\nright\n", 2, 22},
		{" <pre>\ncode\n</pre>", "task", false, "- [ ]  <pre>\ncode\n</pre>\n- right\n", 6, 24},
		{" <pre>\ncode\n</pre>", "task", true, "- [ ] x  <pre>\ncode\n</pre>\n- right\n", 6, 26},
		{"<pre>\ncode\n</pre>", "item", true, "- x <pre>\ncode\n</pre>\n- right\n", 2, 21},
		{"<pre>\ncode\n</pre>", "quote", true, "> x <pre>\ncode\n</pre>\n\nright\n", 2, 21},
		{"<pre>\ncode\n</pre>", "task", false, "- [ ] <pre>\ncode\n</pre>\n- right\n", 6, 23},
		{"<pre>\ncode\n</pre>", "task", true, "- [ ] x <pre>\ncode\n</pre>\n- right\n", 6, 25},
		{"<pre>\ncode\n</pre>", "footnote", false, "x[^a]\n\n[^a]: words\n\n    <pre>\ncode\n</pre>\n\nright\n", 24, 41},
		{"<pre>\n\n  code  \n\tx\t\n> not a quote\n- not an item\n</pre>", "footnote", false, "x[^a]\n\n[^a]: words\n\n    <pre>\n\n  code  \n\tx\t\n> not a quote\n- not an item\n</pre>\n\nright\n", 24, 78},
		{"<div>\nbody\n</div>", "footnote", false, "x[^a]\n\n[^a]: words\n\n    <div>\nbody\n</div>\n\nright\n", 24, 41},
		{"<span>\nbody\n</span>", "footnote", false, "x[^a]\n\n[^a]: words\n\n    <span>\nbody\n</span>\n\nright\n", 24, 43},
		{"<!--\n \t \nc\n-->", "footnote", false, "x[^a]\n\n[^a]: words\n\n    <!--\n \t \nc\n-->\n\nright\n", 24, 38},
		{"<div a=\"\nfoo\n\">", "footnote", false, "x[^a]\n\n[^a]: words\n\n    <div a=\"\nfoo\n\">\n\nright\n", 24, 39},
		{"<div>\n", "item", false, "- <div>\n\n- right\n", 2, 8},
		{"<div>\n", "quote", false, "> <div>\n\n\nright\n", 2, 8},
		{"<div>\n", "footnote", false, "x[^a]\n\n[^a]: words\n\n    <div>\n\n\nright\n", 24, 30},
		{"<div>\n", "footnote in item", false, "- x[^a]\n  [^a]: words\n\n      <div>\n\n\n      after\n- right\n", 29, 35},
		{"<div>\n", "quote in footnote", false, "x[^a]\n\n[^a]: > words\n    >\n    > <div>\n\n    >\n    > after\n\nright\n", 33, 39},
		{"<div>\n", "typed", false, ":::requirement{#r1}\nwords\n\n<div>\n\n\nafter\n:::\n\nright\n", 27, 33},
		{"<div>", "item", false, "- <div>\n- right\n", 2, 7},
		{"<div>", "quote", false, "> <div>\n\nright\n", 2, 7},
		{"<div>", "footnote", false, "x[^a]\n\n[^a]: words\n\n    <div>\n\nright\n", 24, 29},
		{"<div>", "footnote in item", false, "- x[^a]\n  [^a]: words\n\n      <div>\n\n      after\n- right\n", 29, 34},
		{"<div>", "quote in footnote", false, "x[^a]\n\n[^a]: > words\n    >\n    > <div>\n    >\n    > after\n\nright\n", 33, 38},
		{"<div>", "typed", false, ":::requirement{#r1}\nwords\n\n<div>\n\nafter\n:::\n\nright\n", 27, 32},
		{"<pre>", "item", false, "- <pre>\n- right\n", 2, 7},
		{"<pre>", "quote", false, "> <pre>\n\nright\n", 2, 7},
		{"<pre>", "footnote", false, "x[^a]\n\n[^a]: words\n\n    <pre>\n\nright\n", 24, 29},
		{"<pre>", "footnote in item", false, "- x[^a]\n  [^a]: words\n\n      <pre>\n\n      after\n- right\n", 29, 34},
		{"<pre>", "quote in footnote", false, "x[^a]\n\n[^a]: > words\n    >\n    > <pre>\n    >\n    > after\n\nright\n", 33, 38},
		{"<pre>", "typed", false, ":::requirement{#r1}\nwords\n\n<pre>\n\nafter\n:::\n\nright\n", 27, 32},
		{"<span>", "item", false, "- <span>\n- right\n", 2, 8},
		{"<span>", "quote", false, "> <span>\n\nright\n", 2, 8},
		{"<span>", "footnote", false, "x[^a]\n\n[^a]: words\n\n    <span>\n\nright\n", 24, 30},
		{"<span>", "footnote in item", false, "- x[^a]\n  [^a]: words\n\n      <span>\n\n      after\n- right\n", 29, 35},
		{"<span>", "quote in footnote", false, "x[^a]\n\n[^a]: > words\n    >\n    > <span>\n    >\n    > after\n\nright\n", 33, 39},
		{"<span>", "typed", false, ":::requirement{#r1}\nwords\n\n<span>\n\nafter\n:::\n\nright\n", 27, 33},
		{"<div a=\"b\">", "item", false, "- <div a=\"b\">\n- right\n", 2, 13},
		{"<div a=\"b\">", "quote", false, "> <div a=\"b\">\n\nright\n", 2, 13},
		{"<div a=\"b\">", "footnote", false, "x[^a]\n\n[^a]: words\n\n    <div a=\"b\">\n\nright\n", 24, 35},
		{"<div a=\"b\">", "footnote in item", false, "- x[^a]\n  [^a]: words\n\n      <div a=\"b\">\n\n      after\n- right\n", 29, 40},
		{"<div a=\"b\">", "quote in footnote", false, "x[^a]\n\n[^a]: > words\n    >\n    > <div a=\"b\">\n    >\n    > after\n\nright\n", 33, 44},
		{"<div a=\"b\">", "typed", false, ":::requirement{#r1}\nwords\n\n<div a=\"b\">\n\nafter\n:::\n\nright\n", 27, 38},
		{"<!-- c -->", "item", false, "- <!-- c -->\n- right\n", 2, 12},
		{"<!-- c -->", "quote", false, "> <!-- c -->\n\nright\n", 2, 12},
		{"<!-- c -->", "footnote", false, "x[^a]\n\n[^a]: words\n\n    <!-- c -->\n\nright\n", 24, 34},
		{"<!-- c -->", "footnote in item", false, "- x[^a]\n  [^a]: words\n\n      <!-- c -->\n\n      after\n- right\n", 29, 39},
		{"<!-- c -->", "quote in footnote", false, "x[^a]\n\n[^a]: > words\n    >\n    > <!-- c -->\n    >\n    > after\n\nright\n", 33, 43},
		{"<!-- c -->", "typed", false, ":::requirement{#r1}\nwords\n\n<!-- c -->\n\nafter\n:::\n\nright\n", 27, 37},
		{"<pre>\ncode\n</pre>", "typed", false, ":::requirement{#r1}\nwords\n\n<pre>\ncode\n</pre>\n\nafter\n:::\n\nright\n", 27, 44},
		{"<pre>\n\n  code  \n\tx\t\n> not a quote\n- not an item\n</pre>", "typed", false, ":::requirement{#r1}\nwords\n\n<pre>\n\n  code  \n\tx\t\n> not a quote\n- not an item\n</pre>\n\nafter\n:::\n\nright\n", 27, 81},
		{"<div>\nbody\n</div>", "typed", false, ":::requirement{#r1}\nwords\n\n<div>\nbody\n</div>\n\nafter\n:::\n\nright\n", 27, 44},
		{"<span>\nbody\n</span>", "typed", false, ":::requirement{#r1}\nwords\n\n<span>\nbody\n</span>\n\nafter\n:::\n\nright\n", 27, 46},
		{"<!--\n \t \nc\n-->", "typed", false, ":::requirement{#r1}\nwords\n\n<!--\n \t \nc\n-->\n\nafter\n:::\n\nright\n", 27, 41},
		{"<div a=\"\nfoo\n\">", "typed", false, ":::requirement{#r1}\nwords\n\n<div a=\"\nfoo\n\">\n\nafter\n:::\n\nright\n", 27, 42},
	} {
		html := &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(row.value)}}}
		p := &Node{Type: "paragraph", Children: []*Node{html}}
		if row.words {
			p.Children = []*Node{{Type: "text", Text: "x "}, html}
		}
		p.Attrs.BlockID = Some("html")
		doc := holders[row.holder](p)
		markdown, offsets, err := RenderWithBlockOffsets(doc)
		if err != nil {
			t.Fatalf("%q in a %s (words %t): %v", row.value, row.holder, row.words, err)
		}
		laidOut, laidOffsets, _, err := RenderWithLayout(doc)
		if err != nil {
			t.Fatalf("%q in a %s (words %t): %v", row.value, row.holder, row.words, err)
		}
		if markdown != row.want || laidOut != row.want {
			t.Errorf("%q in a %s (words %t) renders %q and lays out %q, want %q", row.value, row.holder, row.words, markdown, laidOut, row.want)
		}
		for _, writer := range [][]BlockOffset{offsets, laidOffsets} {
			for _, offset := range writer {
				if offset.ID == "html" && (offset.From != row.from || offset.To != row.to) {
					t.Errorf("%q in a %s (words %t): the HTML paragraph's range is %d..%d, want %d..%d", row.value, row.holder, row.words, offset.From, offset.To, row.from, row.to)
				}
			}
		}
	}
}
