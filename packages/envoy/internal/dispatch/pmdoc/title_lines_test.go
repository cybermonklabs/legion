package pmdoc

import (
	"fmt"
	"strings"
	"testing"
)

func TestATitlesLineFeedReadsBackInEveryBlock(t *testing.T) {
	t.Parallel()
	var texts, titles []string
	for _, place := range []string{"%s\n", "# %s\n", "| h |\n| --- |\n| %s |\n", "- %s\n", "> %s\n"} {
		for _, shape := range []string{`[x](https://u.test "%s")`, `![x](https://u.test "%s")`} {
			for _, title := range []string{"a\nb", "a\n\nb", "a\n# b"} {
				written := strings.ReplaceAll(title, "\n", "&#10;")
				texts, titles = append(texts, fmt.Sprintf(place, fmt.Sprintf(shape, written))), append(titles, title)
			}
		}
	}
	for index, doc := range parseAsTheEngine(t, texts) {
		if doc == nil {
			continue
		}
		text := texts[index]
		if held, certain := titlesOverLines(doc); !held || certain != titles[index] {
			t.Errorf("%q reads with the title %q, want %q", text, certain, titles[index])
		}
		if rendered := mustRender(t, doc); rendered != text {
			t.Errorf("Render() = %q, want %q", rendered, text)
		}
		if _, err := ParseForWrite(text, nil); err != nil {
			t.Errorf("an upload of %q is refused: %v", text, err)
		}
	}
}

func titledDocument(t *testing.T, head string, bytes int) *Node {
	t.Helper()
	const line = "The harbour gate opens at eight and closes when the last boat of the evening is in.\n\n"
	left := bytes - len(head) - len("\n")
	text := head + strings.Repeat(line, left/len(line)-1)
	text += strings.Repeat("a", bytes-len(text)-len("\n")) + "\n"
	doc, err := ParseRendering(text)
	if err != nil {
		t.Fatal(err)
	}
	EnsureBlockIDs(doc)
	return doc
}

func grownTo(t *testing.T, head string, bytes int) *Node {
	t.Helper()
	doc := titledDocument(t, head, MaxDocumentBytes/2)
	doc.Children[len(doc.Children)-1].Children[0].Text += strings.Repeat("a", bytes-len(mustRender(t, doc)))
	return doc
}

func TestATitlesLineFeedsAreReferencesOnlyWhereTheDocumentHoldsThem(t *testing.T) {
	t.Parallel()
	for _, head := range []struct{ name, text string }{
		{"a link", "[x](https://u.test \"a&#10;b\")\n\n"},
		{"an image and a link over two texts", "![x](https://u.test \"a&#10;b\") [x *y*](https://u.test \"c&#10;d\")\n\n"},
		{"a run written again for its angle", "[x](https://u.test \"a&#10;b\") \\<https://v.test>\n\n"},
		{"a run no first spelling reads back", "[x](https://u.test \"a&#10;b\") p &#126;\\\\&#97;*&#126;* a*a*~*~*~*~\n\n"},
		{"a blank line, a heading and a cell", "[x](https://u.test \"a&#10;&#10;b\")\n\n# ![x](https://u.test \"a&#10;b\")\n\n| h |\n| --- |\n| [x](https://u.test \"a&#10;b\") |\n\n"},
	} {
		for _, over := range []int{0, 1} {
			t.Run(fmt.Sprintf("%s, %d bytes over", head.name, over), func(t *testing.T) {
				t.Parallel()
				doc := grownTo(t, head.text, MaxDocumentBytes+over)
				referenced, err := renderTitles(doc, maxSpanCells, true, false, false)
				if err != nil || referenced.b.Len() != MaxDocumentBytes+over {
					t.Fatalf("with references the document is %d bytes (%v), want %d", referenced.b.Len(), err, MaxDocumentBytes+over)
				}
				want := referenced.b.String()
				if over > 0 {
					want = strings.ReplaceAll(want, titleLineFeed, "\n")
				}
				markdown, _, layout, err := RenderWithLayout(doc)
				if err != nil || markdown != want {
					t.Fatalf("RenderWithLayout() is %d bytes opening %.90q (%v), want %d opening %.90q", len(markdown), markdown, err, len(want), want)
				}
				if raw, err := RawTitles(doc, markdown); err != nil || raw != (over > 0) {
					t.Errorf("RawTitles() = %v, %v, want %v", raw, err, over > 0)
				}
				if layout.incremental == (over > 0) {
					t.Errorf("a splice may start from this layout: %v", layout.incremental)
				}
			})
		}
	}
}

func TestRawTitlesAreToldFromTheSameWordsElsewhere(t *testing.T) {
	t.Parallel()
	for _, head := range []struct{ name, text string }{
		{"in an address", "# [x](u \"a&#10;b\")\n\n[y](<v \"a&#10;b\">)\n\n"},
		{"with a reference in a block of code", "[x](u \"a&#10;b\")\n\n```\n \"a&#10;b\"\n```\n\n"},
		{"with a line feed in a block of code", "[x](u \"a&#10;b\")\n\n```\n \"a\nb\"\n```\n\n"},
		{"nowhere, where the references change the spelling beside them too", "\\_[x](u \"a&#10;&#10;b\")\\_\n\n"},
	} {
		for _, over := range []int{0, 1, 100} {
			t.Run(fmt.Sprintf("%s, %d bytes over", head.name, over), func(t *testing.T) {
				t.Parallel()
				doc := grownTo(t, head.text, MaxDocumentBytes+over)
				markdown := mustRender(t, doc)
				if raw := strings.Contains(markdown, "[x](u \"a\n"); raw != (over > 0) {
					t.Fatalf("Render() opens %.60q, want its title with a raw line feed: %v", markdown, over > 0)
				}
				if raw, err := RawTitles(doc, markdown); err != nil || raw != (over > 0) {
					t.Errorf("RawTitles() = %v, %v, want %v", raw, err, over > 0)
				}
			})
		}
	}
}

func TestRawTitlesAsksATitleThatIsWritten(t *testing.T) {
	t.Parallel()
	address := titledText("https://a.test", "c\nd")
	address.Marks = append(address.Marks, Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://a.test")}}})
	for name, unwritten := range map[string]*Node{
		"on a lone line feed":                 {Type: "paragraph", Children: []*Node{{Type: "text", Text: "x"}, titledText("\n", "c\nd"), {Type: "text", Text: "y"}}},
		"in front matter":                     {Type: "frontmatter", Children: []*Node{titledText("---\nk: v\n---", "c\nd")}},
		"beside a link of the text to itself": {Type: "paragraph", Children: []*Node{address}},
	} {
		for over, elsewhere := range map[int]string{0: "c\nd", 1: "c&#10;d"} {
			t.Run(fmt.Sprintf("%s, %d bytes over", name, over), func(t *testing.T) {
				t.Parallel()
				doc := grownTo(t, "```\n \""+elsewhere+"\"\n```\n\n[x](u \"a&#10;b\")\n\n", MaxDocumentBytes+1)
				doc.Children = append([]*Node{cloneNode(unwritten)}, doc.Children...)
				EnsureBlockIDs(doc)
				last := doc.Children[len(doc.Children)-1].Children[0]
				last.Text = last.Text[:len(last.Text)-len(mustRenderReferenced(t, doc))+MaxDocumentBytes+over]
				markdown := mustRender(t, doc)
				if strings.Contains(markdown, "[x](u \"a\nb\")") != (over > 0) || strings.Contains(markdown, "(u \"c") {
					t.Fatalf("Render() opens %.90q, want the second title alone, with its line feed as it is: %v", markdown, over > 0)
				}
				if raw, err := RawTitles(doc, markdown); err != nil || raw != (over > 0) {
					t.Errorf("RawTitles() = %v, %v, want %v", raw, err, over > 0)
				}
			})
		}
		t.Run(name+", alone", func(t *testing.T) {
			t.Parallel()
			doc := &Node{Type: "doc", Children: []*Node{cloneNode(unwritten), {Type: "paragraph", Children: []*Node{{Type: "text", Text: "z"}}}}}
			if raw, err := RawTitles(doc, mustRender(t, doc)); err != nil || raw {
				t.Errorf("RawTitles() = %v, %v, want false for a text that holds no title", raw, err)
			}
		})
	}
}

func TestARawTextFarBelowTheBoundIsToldByItsTitle(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
		titledText("x", "a\n\nb"), {Type: "text", Text: "*" + strings.Repeat("~", 180_000) + "*"},
	}}}}
	markdown := mustRender(t, doc)
	if referenced := len(mustRenderReferenced(t, doc)); referenced <= MaxDocumentBytes || len(markdown) > MaxDocumentBytes/5 {
		t.Fatalf("the document is %d bytes with references and stored as %d, want it past the bound and below a fifth of it", referenced, len(markdown))
	}
	if raw, err := RawTitles(doc, markdown); err != nil || !raw {
		t.Errorf("RawTitles() = %v, %v, want true", raw, err)
	}
}

func titledText(text, title string) *Node {
	return &Node{Type: "text", Text: text, Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("u"), Title: Some(title)}}}}}
}

func mustRenderReferenced(t *testing.T, doc *Node) string {
	t.Helper()
	r, err := renderTitles(doc, maxSpanCells, true, false, false)
	if err != nil {
		t.Fatal(err)
	}
	return r.b.String()
}

func TestAnEditPastTheBoundIsJudgedInTheSpellingItIsStoredIn(t *testing.T) {
	t.Parallel()
	for _, title := range []string{"a&#10;b", "a&#10;&#10;b", "a&#10;&#10;<div>&#10;&#10;b"} {
		for _, place := range []string{"%s\n\n", "# %s\n\n", "| h |\n| --- |\n| %s |\n\n", "- %s\n\n"} {
			head := fmt.Sprintf(place, "[x](https://u.test \""+title+"\")")
			t.Run(head, func(t *testing.T) {
				t.Parallel()
				before := grownTo(t, head, MaxDocumentBytes)
				after := cloneNode(before)
				after.Children[len(after.Children)-1].Children[0].Text += "b"
				verdict, err := RefuseMisreadStored(before, mustRender(t, before), after, mustRender(t, after))
				if err != nil || verdict.Refusal != nil {
					t.Errorf("RefuseMisreadStored() = %v, %v, want an edit beside the title taken", verdict.Refusal, err)
				}
				if err := RefuseMisreadWrite(before, after); err != nil {
					t.Errorf("RefuseMisreadWrite() = %v, want an edit beside the title taken", err)
				}
			})
		}
	}
	const broken = "[x](https://u.test \"a&#10;&#10;b\")\n\n"
	after := grownTo(t, broken, MaxDocumentBytes+1)
	before := cloneNode(after)
	before.Children = before.Children[1:]
	if verdict, err := RefuseMisreadStored(before, mustRender(t, before), after, mustRender(t, after)); err != nil || verdict.Refusal == nil {
		t.Errorf("RefuseMisreadStored() = %v, %v, want an edit that adds a title the text does not read back refused", verdict.Refusal, err)
	}
}

func TestASpliceThatTakesATitledDocumentOverTheBoundRendersItWhole(t *testing.T) {
	t.Parallel()
	doc := titledDocument(t, "[x](https://u.test \"a&#10;b\")\n\n", MaxDocumentBytes)
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	last := len(doc.Children) - 1
	for _, row := range []struct {
		text    string
		splices bool
	}{{"b", false}, {"", true}} {
		edited := cloneNode(doc.Children[last])
		edited.Children[0].Text += row.text
		spliced, _, _, ok := layout.Splice(markdown, offsets, []BlockRun{{BlockKept, last}, {BlockChanged, 1}}, func(int) (*Node, error) { return edited, nil })
		if ok != row.splices || ok && spliced != markdown {
			t.Errorf("a splice that adds %q answers %d bytes, %v; want %v", row.text, len(spliced), ok, row.splices)
		}
	}
}

func TestALinkedImagesTitlesAreReferencesPastTheBoundToo(t *testing.T) {
	t.Parallel()
	const linked, plain = "[![x](i \"a&#10;&#10;b\")](https://u.test \"c&#10;&#10;d\")", "[y](https://u.test \"e&#10;f\")"
	doc := grownTo(t, linked+" "+plain+"\n\n", MaxDocumentBytes+1)
	markdown := mustRender(t, doc)
	want := linked + " " + strings.ReplaceAll(plain, titleLineFeed, "\n") + "\n\n"
	if !strings.HasPrefix(markdown, want) {
		t.Errorf("Render() opens %.110q, want %q", markdown, want)
	}
	if raw, err := RawTitles(doc, markdown); err != nil || !raw {
		t.Errorf("RawTitles() = %v, %v, want true", raw, err)
	}
	if held, certain := titlesOverLines(doc); !held || certain != "e\nf" {
		t.Errorf("titlesOverLines() = %v, %q, want the title of the link that is no image's", held, certain)
	}
	unlinked, _ := WithoutImageLinks(doc)
	if markdown := mustRender(t, unlinked); !strings.HasPrefix(markdown, "![x](i \"a&#10;&#10;b\") "+plain) {
		t.Errorf("Render() without the image's link opens %.90q, want both titles with references", markdown)
	}
}
