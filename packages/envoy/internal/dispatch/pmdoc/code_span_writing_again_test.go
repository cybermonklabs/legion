package pmdoc

import (
	"fmt"
	"strings"
	"testing"
)

// TestCodeSpanWritingAgainEqualsTheSearch holds every writing again of a run (codeLineRun.write)
// whose segments the search groups as it grouped the first writing's, and which keeps no line
// ending whose next line reads short (codeLinesReadShort), to the writing inlineWithEscapes'
// whole search makes of the same nodes, over the corpus and over runs whose text Go reads back
// when it writes it, at the top level, in a quote and in a list item in a quote, with the default
// budgets and with budgets small enough that the safe rule writes most runs. Catches: a writing
// again that keeps spellings where the search would choose others, which would change Go's bytes
// from those a full writing again writes. A writing whose joined CRLF moves a group (writeAsFirst)
// may differ from the search's; one that does must read back as the search's does
// (readsAsTheSearch). A writing that keeps a line reading short is never kept, and is counted.
func TestCodeSpanWritingAgainEqualsTheSearch(t *testing.T) {
	// Not parallel: sets rewriteAsFirstCheck and changes the work budgets and the default logger.
	writings, differing, moved, movedDiffering, readShort := 0, 0, 0, 0, 0
	var first string
	rewriteAsFirstCheck = func(asFirst, searched, prefix string, groupsKept, short bool) {
		if short {
			readShort++
			return
		}
		if !groupsKept {
			moved++
			if asFirst != searched {
				movedDiffering++
				if reason := readsAsTheSearch(asFirst, searched, prefix); reason != "" {
					t.Errorf("kept spellings wrote %q, the search %q: %s", asFirst, searched, reason)
				}
			}
			return
		}
		writings++
		if asFirst != searched {
			differing++
			if first == "" {
				first = fmt.Sprintf("kept spellings wrote %q, the search %q", asFirst, searched)
			}
		}
	}
	t.Cleanup(func() { rewriteAsFirstCheck = nil })

	var docs []*Node
	for _, document := range corpusMarkdown(t) {
		doc, err := Parse(document.markdown)
		if err != nil {
			t.Fatalf("%s: %v", document.name, err)
		}
		docs = append(docs, doc)
	}
	// paragraph is the inline nodes of a paragraph of markdown, as written.
	paragraph := func(markdown string) []*Node {
		doc, err := Parse(markdown)
		if err != nil {
			t.Fatal(err)
		}
		return asWritten(doc).Children[0].Children
	}
	texts := [][]*Node{
		{textNode(strings.Repeat("http://a.b @c ", 30), nil)},
		{textNode("a_b@c.dd\\.@y.zz x /www. y ", nil)},
		{textNode("~a~ *b* _c_ ", nil)},
		{textNode("x ", nil)},
		// No one spelling reads this back (noOneSpelling), so its run is written by segments.
		append(paragraph(noOneSpelling), textNode(" ", nil)),
	}
	var bold []*Node
	for range 20 {
		bold = append(bold, textNode("!", []Mark{{Type: "strong"}}), textNode("😀", []Mark{{Type: "emphasis"}}))
	}
	texts = append(texts, append(bold, textNode(" ", nil)))
	afters := [][]*Node{
		nil,
		{textNode(" "+strings.Repeat("http://a.b @c ", 300), nil)},
		// Groups of segments past segmentGroupBytes, which a joined CRLF can move.
		append([]*Node{textNode(" mail a@b.cc or see www.example.com "+strings.Repeat("plain words ", 400), nil)}, paragraph("a*a*~*~*~")...),
	}
	codes := []string{"b\n# a\nc", "b\r\n# a\r\nc", "b\n- a\n|-\nc", "a|b\n---\n-|-\nc", "\n# a", "b\n  \n c", "b\n```\nc",
		// Later lines a quote's prefix, or its marker, leads.
		"b\n> a\nc", "b\r\n> a\r\nc", "b\n>a\n> > c"}
	quote := func(block *Node) *Node { return &Node{Type: "blockquote", Children: []*Node{block}} }
	item := func(block *Node) *Node {
		return &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(1.0), Spread: Some(false)}}, Children: []*Node{
			{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Label: Some("•"), ListType: Some("bullet"), Checked: Null[bool](), Spread: Some(false)}}, Children: []*Node{block}},
		}}
	}
	places := []func(*Node) *Node{
		func(p *Node) *Node { return p },
		quote,
		func(p *Node) *Node { return quote(item(p)) },
	}
	for index, place := range places {
		for _, text := range texts {
			for _, code := range codes {
				for _, after := range afters {
					if index > 0 && after != nil {
						continue
					}
					nodes := append(append(append([]*Node{}, text...), textNode(code, []Mark{{Type: "inlineCode"}})), after...)
					// Two paragraphs: under the small budgets, the second is written past the bound.
					docs = append(docs, &Node{Type: "doc", Children: []*Node{
						place(&Node{Type: "paragraph", Children: nodes}),
						place(&Node{Type: "paragraph", Children: nodes}),
					}})
				}
			}
		}
	}

	for _, limits := range [][2]int{{codeLineReadBudget, codeLineWritingBudget}, {40, 3}, {0, 0}} {
		codeBudgetLimits(t, limits[0], limits[1])
		for _, doc := range docs {
			if _, err := Render(doc); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Logf("writings again checked: %d; with a group moved: %d, of which %d differ from the search's; keeping a line that reads short: %d", writings, moved, movedDiffering, readShort)
	if differing != 0 {
		t.Fatalf("%d of %d writings again differ from the search; first: %s", differing, writings, first)
	}
	if writings < 100 {
		t.Fatalf("only %d writings again were checked", writings)
	}
}

// readsAsTheSearch is how written, a run's writing whose later lines stand behind prefix, reads
// back otherwise than searched, the search's writing of the same nodes, by Go's reader or by
// ParseForWrite, each reading the run's own lines (blockLine takes the prefix off, as
// readsBackUnder does), or "" where each reads the two as the same tree or refuses both: a run's
// text that Go reads as another tree, such as a bare URL it reads as a link, is read so in the
// search's writing too.
func readsAsTheSearch(written, searched, prefix string) string {
	lines := func(markdown string) string {
		var out strings.Builder
		for start := 0; start < len(markdown); {
			stop, next := blockLine([]byte(markdown), start, prefix)
			out.WriteString(markdown[start:stop])
			start = next
		}
		return out.String()
	}
	kept, search := lines(written), lines(searched)
	for _, reader := range []struct {
		name string
		read func(string) (*Node, error)
	}{
		{"Go's reader", ParseRendering},
		{"ParseForWrite", func(markdown string) (*Node, error) { return ParseForWrite(markdown, nil) }},
	} {
		keptTree, keptErr := reader.read(kept)
		searchTree, searchErr := reader.read(search)
		if (keptErr == nil) != (searchErr == nil) || keptErr == nil && !keptTree.Equal(searchTree) {
			return fmt.Sprintf("%s reads them as different trees (%v, %v)", reader.name, keptErr, searchErr)
		}
	}
	return ""
}

// TestCodeSpanWritingAgainReadsNothingBack holds each writing again of a run, before the bound and
// by the safe rule past it, to reading none of the run's text back: paragraphs of text Go reads
// back when it writes it, each written again for a code line that opens a list item, read back
// as many bytes as the same paragraphs with that line ending a space from the start. Catches: a
// writing again that searches the text's spellings once more, which costs the render about main's
// whole writing of the run each time.
func TestCodeSpanWritingAgainReadsNothingBack(t *testing.T) {
	// Not parallel: sets the process-wide readBackObserver and changes the work budgets.
	render := func(code string) (read int, work codeLineWork) {
		doc := &Node{Type: "doc"}
		for range 40 {
			doc.Children = append(doc.Children, &Node{Type: "paragraph", Children: []*Node{
				textNode(strings.Repeat("http://a.b @c ", 20), nil),
				{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}},
				textNode(code, []Mark{{Type: "inlineCode"}}),
			}})
		}
		readBackObserver = func(markdown string, _ inlineReader) { read += len(markdown) }
		defer func() { readBackObserver = nil }()
		return read, *codeBudgetWork(t, doc).codeWork
	}
	for _, limits := range [][2]int{{codeLineReadBudget, codeLineWritingBudget}, {0, 0}} {
		codeBudgetLimits(t, limits[0], limits[1])
		joined, work := render("a\n- b")
		if work.writings < 40 && !work.spent {
			t.Fatalf("B=%d W=%d: %d writings again, want one or more a run: %+v", limits[0], limits[1], work.writings, work)
		}
		if spaced, _ := render("a - b"); joined != spaced {
			t.Errorf("B=%d W=%d: the runs written again read back %d bytes, the runs written once %d", limits[0], limits[1], joined, spaced)
		}
	}
}
