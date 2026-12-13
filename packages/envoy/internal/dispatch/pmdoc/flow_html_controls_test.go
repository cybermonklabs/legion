package pmdoc

import "testing"

// Multiline HTML that is not a whole block of HTML on its own keeps the bytes the renderer wrote
// before multiline flow HTML took its holder's prefix: HTML that opens no block, HTML after words
// in its paragraph, HTML after a task item's checkbox, and values a reader takes as more than one
// block or as another value - a blank line in a block of kind 6, text after a raw block's end, a
// final line feed, spaces before the opening tag. A footnote definition keeps the bytes of every
// such paragraph, a whole block of HTML too, since the correction takes list items and quotes
// alone. Each row's markdown is the renderer's at the base the correction started from.
func TestMultilineHTMLOutsideAWholeFlowBlockKeepsItsBytes(t *testing.T) {
	t.Parallel()
	reference := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "x"}, {Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("a")}}}}}
	task := func(children ...*Node) *Node {
		return &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Checked: Some(false), Label: Some("•"), ListType: Some("bullet"), Spread: Some(false)}}, Children: children}
	}
	holders := map[string]func(*Node) *Node{
		"item": func(p *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{bulletList(false, listItem(false, p), listItem(false, paragraph("right")))}}
		},
		"quote": func(p *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{{Type: "blockquote", Children: []*Node{p}}, paragraph("right")}}
		},
		"task": func(p *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{bulletList(false, task(p), listItem(false, paragraph("right")))}}
		},
		"footnote": func(p *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{reference, footnoteDefinition("a", paragraph("words"), p), paragraph("right")}}
		},
	}
	for _, row := range []struct {
		value, holder string
		words         bool
		want          string
	}{
		{"<span a=\"\nfoo\n\">", "item", false, "- <span a=\"\nfoo\n\">\n- right\n"},
		{"<span a=\"\nfoo\n\">", "item", true, "- x <span a=\"\nfoo\n\">\n- right\n"},
		{"<span a=\"\nfoo\n\">", "quote", false, "> <span a=\"\nfoo\n\">\n\nright\n"},
		{"<span a=\"\nfoo\n\">", "quote", true, "> x <span a=\"\nfoo\n\">\n\nright\n"},
		{"<span a=\"\nfoo\n\">", "task", false, "- [ ] <span a=\"\nfoo\n\">\n- right\n"},
		{"<span a=\"\nfoo\n\">", "task", true, "- [ ] x <span a=\"\nfoo\n\">\n- right\n"},
		{"<div>\n\nbody\n</div>", "item", false, "- <div>\n\nbody\n</div>\n- right\n"},
		{"<div>\n\nbody\n</div>", "item", true, "- x <div>\n\nbody\n</div>\n- right\n"},
		{"<div>\n\nbody\n</div>", "quote", false, "> <div>\n\nbody\n</div>\n\nright\n"},
		{"<div>\n\nbody\n</div>", "quote", true, "> x <div>\n\nbody\n</div>\n\nright\n"},
		{"<div>\n\nbody\n</div>", "task", false, "- [ ] <div>\n\nbody\n</div>\n- right\n"},
		{"<div>\n\nbody\n</div>", "task", true, "- [ ] x <div>\n\nbody\n</div>\n- right\n"},
		{"<pre>\n</pre>\nmore", "item", false, "- <pre>\n</pre>\nmore\n- right\n"},
		{"<pre>\n</pre>\nmore", "item", true, "- x <pre>\n</pre>\nmore\n- right\n"},
		{"<pre>\n</pre>\nmore", "quote", false, "> <pre>\n</pre>\nmore\n\nright\n"},
		{"<pre>\n</pre>\nmore", "quote", true, "> x <pre>\n</pre>\nmore\n\nright\n"},
		{"<pre>\n</pre>\nmore", "task", false, "- [ ] <pre>\n</pre>\nmore\n- right\n"},
		{"<pre>\n</pre>\nmore", "task", true, "- [ ] x <pre>\n</pre>\nmore\n- right\n"},
		{"<pre>\ncode\n</pre>\n", "item", false, "- <pre>\ncode\n</pre>\n\n- right\n"},
		{"<pre>\ncode\n</pre>\n", "item", true, "- x <pre>\ncode\n</pre>\n\n- right\n"},
		{"<pre>\ncode\n</pre>\n", "quote", false, "> <pre>\ncode\n</pre>\n\n\nright\n"},
		{"<pre>\ncode\n</pre>\n", "quote", true, "> x <pre>\ncode\n</pre>\n\n\nright\n"},
		{"<pre>\ncode\n</pre>\n", "task", false, "- [ ] <pre>\ncode\n</pre>\n\n- right\n"},
		{"<pre>\ncode\n</pre>\n", "task", true, "- [ ] x <pre>\ncode\n</pre>\n\n- right\n"},
		{" <pre>\ncode\n</pre>", "item", false, "-  <pre>\ncode\n</pre>\n- right\n"},
		{" <pre>\ncode\n</pre>", "item", true, "- x  <pre>\ncode\n</pre>\n- right\n"},
		{" <pre>\ncode\n</pre>", "quote", false, ">  <pre>\ncode\n</pre>\n\nright\n"},
		{" <pre>\ncode\n</pre>", "quote", true, "> x  <pre>\ncode\n</pre>\n\nright\n"},
		{" <pre>\ncode\n</pre>", "task", false, "- [ ]  <pre>\ncode\n</pre>\n- right\n"},
		{" <pre>\ncode\n</pre>", "task", true, "- [ ] x  <pre>\ncode\n</pre>\n- right\n"},
		{"<pre>\ncode\n</pre>", "item", true, "- x <pre>\ncode\n</pre>\n- right\n"},
		{"<pre>\ncode\n</pre>", "quote", true, "> x <pre>\ncode\n</pre>\n\nright\n"},
		{"<pre>\ncode\n</pre>", "task", false, "- [ ] <pre>\ncode\n</pre>\n- right\n"},
		{"<pre>\ncode\n</pre>", "task", true, "- [ ] x <pre>\ncode\n</pre>\n- right\n"},
		{"<pre>\ncode\n</pre>", "footnote", false, "x[^a]\n\n[^a]: words\n\n    <pre>\ncode\n</pre>\n\nright\n"},
		{"<pre>\n\n  code  \n\tx\t\n> not a quote\n- not an item\n</pre>", "footnote", false, "x[^a]\n\n[^a]: words\n\n    <pre>\n\n  code  \n\tx\t\n> not a quote\n- not an item\n</pre>\n\nright\n"},
		{"<div>\nbody\n</div>", "footnote", false, "x[^a]\n\n[^a]: words\n\n    <div>\nbody\n</div>\n\nright\n"},
		{"<span>\nbody\n</span>", "footnote", false, "x[^a]\n\n[^a]: words\n\n    <span>\nbody\n</span>\n\nright\n"},
		{"<!--\n \t \nc\n-->", "footnote", false, "x[^a]\n\n[^a]: words\n\n    <!--\n \t \nc\n-->\n\nright\n"},
		{"<div a=\"\nfoo\n\">", "footnote", false, "x[^a]\n\n[^a]: words\n\n    <div a=\"\nfoo\n\">\n\nright\n"},
	} {
		html := &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(row.value)}}}
		p := &Node{Type: "paragraph", Children: []*Node{html}}
		if row.words {
			p.Children = []*Node{{Type: "text", Text: "x "}, html}
		}
		doc := holders[row.holder](p)
		markdown, _, err := RenderWithBlockOffsets(doc)
		if err != nil {
			t.Fatalf("%q in a %s (words %t): %v", row.value, row.holder, row.words, err)
		}
		laidOut, _, _, err := RenderWithLayout(doc)
		if err != nil {
			t.Fatalf("%q in a %s (words %t): %v", row.value, row.holder, row.words, err)
		}
		if markdown != row.want || laidOut != row.want {
			t.Errorf("%q in a %s (words %t) renders %q and lays out %q, want %q", row.value, row.holder, row.words, markdown, laidOut, row.want)
		}
	}
}
