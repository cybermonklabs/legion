package pmdoc

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

func TestParseForWriteRefusesADocumentItsRenderingReadsBackOtherwise(t *testing.T) {
	t.Parallel()
	for markdown, want := range map[string]error{
		"> [^n]: -\n> -\n":                    ErrMisreadRendering,
		"> [^n]: *\n> 10. text x[^n]\n":       ErrMisreadRendering,
		"2. [^N]:\n       12. *\n       --\n": ErrRenderingRefused,
	} {
		if _, err := Parse(markdown); err != nil {
			t.Fatalf("Parse(%q) = %v, want it read", markdown, err)
		}
		_, err := ParseForWrite(markdown, nil)
		if !errors.Is(err, want) {
			t.Errorf("ParseForWrite(%q) = %v, want %v", markdown, err, want)
		}
		if want == ErrRenderingRefused && !strings.Contains(err.Error(), "an empty list item followed by a blank line") {
			t.Errorf("ParseForWrite(%q) = %v, want it to name the shape its rendering holds", markdown, err)
		}
	}
}

//nolint:paralleltest // it replaces the default logger with logtest.SetDefault.
func TestARefusedWriteIsLoggedWithNoTextOfTheDocument(t *testing.T) {
	const address = "person-7@example.com"
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)
	doc := &Node{Type: "doc", Children: []*Node{{
		Type:     "paragraph",
		Attrs:    Attrs{BlockID: Some("b1")},
		Children: []*Node{{Type: "text", Text: "Registered by " + address + "."}},
	}}}
	back, err := ParseRendering("Registered by " + address + " twice.\n")
	if err != nil {
		t.Fatal(err)
	}
	found := misreads(doc, back, skip{})
	if len(found) != 1 {
		t.Fatalf("the paragraph has %d misreads, want one", len(found))
	}
	if err := refuseMisread(found[0], nil, nil); !errors.Is(err, ErrMisreadRendering) || !strings.Contains(err.Error(), address) {
		t.Fatalf("a paragraph stored as other words = %v; want ErrMisreadRendering quoting the text", err)
	}
	_, refusal := ParseRendering(":::callout{kind=\"" + address + "\"}\nRegistered.\n:::\n")
	if err := refuseMisread(misread{}, refusal, nil); !errors.Is(err, ErrRenderingRefused) || !strings.Contains(err.Error(), address) {
		t.Fatalf("a callout whose kind is an address = %v; want ErrRenderingRefused quoting the kind", err)
	}
	lines := map[string]map[string]string{}
	for _, record := range logs.Records() {
		if strings.Contains(record.Message, address) {
			t.Errorf("a log message holds document text: %q", record.Message)
		}
		attributes := map[string]string{}
		record.Attrs(func(attribute slog.Attr) bool {
			attributes[attribute.Key] = attribute.Value.String()
			if strings.Contains(attribute.Value.String(), address) {
				t.Errorf("the line %q holds document text in %s: %q", record.Message, attribute.Key, attribute.Value.String())
			}
			return true
		})
		lines[record.Message] = attributes
	}
	if got, want := lines["pmdoc: refused a write whose markdown reads back otherwise"], map[string]string{"block": "b1", "difference": "paragraph text"}; !maps.Equal(got, want) {
		t.Errorf("the misread's line holds %v, want %v", got, want)
	}
	if got, want := lines["pmdoc: refused a write whose markdown cannot be read back"], map[string]string{"refusal": ErrUnknownElement.Error()}; !maps.Equal(got, want) {
		t.Errorf("the refusal's line holds %v, want %v", got, want)
	}
}

func TestParsePadsAShortRowAndStoresWhatReadsBackAlike(t *testing.T) {
	t.Parallel()
	markdown := "| a | b | c | d |\n| :--- | :---: | ---: | --- |\n| x |\n"
	doc, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	row := doc.Children[0].Children[1]
	var got []any
	for _, cell := range row.Children {
		got = append(got, attrsOf[TableCellAttrs](cell.Attrs.Core).Alignment)
	}
	if want := []any{Some("left"), Some("center"), Some("right"), Null[string]()}; !slices.Equal(got, want) {
		t.Errorf("Parse(%q) pads the short row with alignments %v, want %v", markdown, got, want)
	}
	stored, err := ParseForWrite(markdown, nil)
	if err != nil {
		t.Fatalf("ParseForWrite(%q) = %v, want the table stored", markdown, err)
	}
	rendered, err := Render(stored)
	if err != nil {
		t.Fatal(err)
	}
	if want := "| a | b | c | d |\n| :--- | :---: | ---: | --- |\n| x |  |  |  |\n"; rendered != want {
		t.Errorf("the write stored %q, want the row written out padded, %q", rendered, want)
	}
	back, err := ParseRendering(rendered)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.Equal(back) {
		t.Errorf("the stored markdown %q reads back otherwise", rendered)
	}
}

func TestRenderKeepsABackslashInsideABareURL(t *testing.T) {
	t.Parallel()
	const chars = "!\"#$%&'()+,-./:;=>?@[]^_`{}~"
	var markdowns []string
	for _, char := range chars {
		markdowns = append(markdowns, "see https://x.com/a\\"+string(char)+"b c\n")
	}
	readings := engineReadings(t, markdowns)
	for index, markdown := range markdowns {
		doc, err := Parse(markdown)
		if err != nil {
			t.Fatalf("Parse(%q) = %v", markdown, err)
		}
		url := strings.TrimSuffix(strings.TrimPrefix(markdown, "see "), " c\n")
		if got, want := inlineSummary(doc.Children[0]), fmt.Sprintf("text %q | text %q link %s | text %q", "see ", url, url, " c"); got != want {
			t.Errorf("Parse(%q) = %s, want %q linked whole", markdown, got, url)
		}
		if engine := readings[index]; engine == nil || !engine.Equal(doc) {
			got, _ := engine.JSON()
			t.Errorf("the engine reads %q as %s, not as Go does", markdown, got)
		}
		rendered, err := Render(doc)
		if err != nil {
			t.Fatalf("Render(Parse(%q)) = %v", markdown, err)
		}
		if back, err := Parse(rendered); err != nil || !back.Equal(doc) {
			t.Errorf("Render(Parse(%q)) = %q, which reads back otherwise (%v)", markdown, rendered, err)
		}
		if !strings.ContainsRune("()`>", rune(chars[index])) && rendered != markdown {
			t.Errorf("Render(Parse(%q)) = %q, want it as written", markdown, rendered)
		}
		if _, err := ParseForWrite(markdown, nil); err != nil {
			t.Errorf("ParseForWrite(%q) = %v, want it stored", markdown, err)
		}
	}
}

func TestRenderKeepsAFusedRunThatReadsBack(t *testing.T) {
	t.Parallel()
	assertRenders(t, []struct{ markdown, want string }{
		{"*x**b***\n", "*x****b***\n"},
		{"_p x**b**_ q\n", "*p x****b*** q\n"},
		{"> *x**b***\n", "> *x****b***\n"},
		{"- *x**b***\n", "- *x****b***\n"},
		{"*a **b** c*\n", "*a&#32;****b****&#32;c*\n"},
		{"*a **b** c **d** e*\n", "*a&#32;****b****&#32;c&#32;****d****&#32;e*\n"},
		{"| *a **b** c* |\n| --- |\n", "| *a&#32;****b****&#32;c* |\n| --- |\n"},
		{"> _&#42; ~ it's **`` x ``**_\n", "> *\\* ~ it's&#32;****`x`***\n"},
	})
}

func TestRenderRespellsAFusedRunPlainlyBeforeKeepingMarksOpen(t *testing.T) {
	t.Parallel()
	assertRenders(t, []struct{ markdown, want string }{
		{"- ****1**a__1***\n", "- \\*\\*\\**1****a\\_\\_1***\n"},
		{"****b.**(c)***(c)\n", "\\*\\*\\**b.****(c)***(c)\n"},
		{"# ****a___(c)**(c)*** *\n", "# \\*\\*\\**a\\_\\_\\_(c)****(c)*** \\*\n"},
		{"> ****1**x's***b.*b.**\n", "> \\*\\**1****x's***b.*b.*\n"},
		{"_(c)****a**a_Note:*** __\n", "\\_(c)\\*\\*\\**a****a\\_Note:*** \\_\\_\n"},
	})
}

func TestRenderKeepsAMarkOpenWhereAFusedRunDoesNotReadBack(t *testing.T) {
	t.Parallel()
	assertRenders(t, []struct{ markdown, want string }{
		{"*a **b [l](https://e.com/u) c** d*\n", "*a **b [l](https://e.com/u) c** d*\n"},
		{"*a **b***\n", "*a **b***\n"},
		{"***a** b*\n", "***a** b*\n"},
		{"_**Note:** see below_\n", "***Note:** see below*\n"},
		{"x ***a** b* y\n", "x ***a** b* y\n"},
		{"[***a** b*](https://e.com/u)\n", "[***a** b*](https://e.com/u)\n"},
	})
}

const unreadableRun = "ax@y.zz</b>#!<b>_.~~a_**]-**@*&#x40;* **Which here?**Careful. http: www.q z@ http://a.bc ~x *a _b **a.**&#98; awww.q *a **b*** "

func assertRenders(t *testing.T, cases []struct{ markdown, want string }) {
	t.Helper()
	for _, c := range cases {
		doc, err := Parse(c.markdown)
		if err != nil {
			t.Fatalf("Parse(%q) = %v", c.markdown, err)
		}
		rendered, err := Render(doc)
		if err != nil {
			t.Fatalf("Render(Parse(%q)) = %v", c.markdown, err)
		}
		if rendered != c.want {
			t.Errorf("Render(Parse(%q)) = %q, want %q", c.markdown, rendered, c.want)
		}
		if _, err := ParseForWrite(c.markdown, nil); err != nil {
			t.Errorf("ParseForWrite(%q) = %v, want it stored", c.markdown, err)
		}
	}
}

func TestRefuseMisreadWriteReadsStoredSpansBackOnABudgetOfTheirOwn(t *testing.T) {
	t.Parallel()
	paragraph := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "New."}}}
	shortRow := spanTable([][2]int{{1, 1}, {1, 1}}, [][2]int{{1, 1}})
	spanned := documentBesideSpannedTable(100, 60)
	if err := RefuseMisreadWrite(spanned, documentAdding(spanned, paragraph), nil); err != nil {
		t.Errorf("a paragraph beside a table spanning 5,940 cells: %v, want it stored", err)
	}
	if err := RefuseMisreadWrite(spanned, documentAdding(spanned, shortRow), nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "reads back otherwise") {
		t.Errorf("a short-rowed table beside a table spanning 5,940 cells: %v, want it refused as reading back otherwise", err)
	}
	past := documentBesideSpannedTable(1000, 101)
	if err := RefuseMisreadWrite(past, documentAdding(past, paragraph), nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "limit 100000") {
		t.Errorf("a paragraph beside a table spanning 100,899 cells: %v, want it refused naming the read-back limit", err)
	}
}

func documentBesideSpannedTable(width, rows int) *Node {
	header := make([][2]int, width)
	for index := range header {
		header[index] = [2]int{1, 1}
	}
	spans := [][][2]int{header}
	for range rows {
		spans = append(spans, [][2]int{{width, 1}})
	}
	doc := &Node{Type: "doc", Children: []*Node{
		{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Before."}}},
		spanTable(spans...),
	}}
	EnsureBlockIDs(doc)
	return doc
}

func documentAdding(doc, block *Node) *Node {
	return &Node{Type: "doc", Children: append(slices.Clone(doc.Children), block)}
}

func TestAStoredTextReadsAsAnotherSpellingOfTheSameTree(t *testing.T) {
	const unclosed = ":::callout{#b7 kind=\"note\" title=\"T\"}\nBody.\n"
	const unknown = ":::future_block{#b1}\nBody.\n:::\n"
	for _, test := range []struct {
		name                 string
		stored, rendering    string
		reads, fragmentReads bool
	}{
		{"renderer version 1's loose list", "- a\n\n\n- b\n", "- a\n\n- b\n", true, true},
		{"a loose list whose first items stand together", "- a\n- b\n\n- c\n", "- a\n\n- b\n\n- c\n", true, true},
		{"this build's own rendering", "- a\n\n- b\n", "- a\n\n- b\n", true, true},
		{"other text", "- a\n\n\n- c\n", "- a\n\n- b\n", false, false},
		{"a stored text with no final line feed", "- a\n\n\n- b", "- a\n\n- b\n", true, true},
		{"a rendering with more final line feeds", "- a\n\n\n- b\n", "- a\n\n- b\n\n\n", true, true},
		{"a rendering with none", "- a\n\n\n- b\n\n", "- a\n\n- b", true, true},
		{"an unclosed typed block", unclosed, unclosed, false, false},
		{"a typed block the schema does not name", unknown, unknown, false, false},
		{"a loose-list fragment in another spelling", "- a\n- b\n\n- c", "- a\n\n- b\n\n- c", true, true},
		{"footnote-shaped text and a reference, cut from documents that define the label", `see \[^1] here`, "see [^1] here", true, false},
		{"footnote-shaped text and a reference in documents that define the label",
			"see \\[^1] here\n\n[^1]: A note.\n", "see [^1] here\n\n[^1]: A note.\n", false, false},
		{"text that holds `[^` on one side only", `see \[\^1] here`, "see [^1] here", true, false},
		{"a bullet list written with the other marker", "* a\n* b\n\n* c", "* a\n\n* b\n\n* c", true, true},
		{"an ordered list written with the other marker", "1) a\n2) b\n\n3) c", "1) a\n\n2) b\n\n3) c", true, true},
		{"a list written with the other marker and the same list with the first", "* a\n* b\n\n* c", "- a\n\n- b\n\n- c", true, true},
		{"a list written with the other marker whose items differ", "* a\n* b\n\n* c", "* a\n\n* b\n\n* d", false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := readsAsRendering(test.stored, test.rendering); got != test.reads {
				t.Fatalf("readsAsRendering(%q, %q) = %t, want %t", test.stored, test.rendering, got, test.reads)
			}
			if got := FragmentReadsAs(test.stored, test.rendering); got != test.fragmentReads {
				t.Fatalf("FragmentReadsAs(%q, %q) = %t, want %t", test.stored, test.rendering, got, test.fragmentReads)
			}
		})
	}
	for _, stored := range []string{unclosed, unknown} {
		if rendering, read, err := RenderingOf(stored); read || err == nil || rendering != "" {
			t.Errorf("RenderingOf(%q) = %q, read %t, %v; want nothing read and the refusal", stored, rendering, read, err)
		}
	}
}

func TestAMarksMarkerIsLeftOutOfTheReadBack(t *testing.T) {
	t.Parallel()
	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	marked := func(kind string, marker Attr[string]) Mark {
		var core CoreMarkAttrs = StrongAttrs{Marker: marker}
		if kind == "emphasis" {
			core = EmphasisAttrs{Marker: marker}
		}
		return Mark{Type: kind, Attrs: MarkAttrs{Core: core}}
	}
	for _, row := range []struct {
		name  string
		nodes []*Node
		want  string
	}{
		{"bold control", []*Node{text("Theta "), text("beta", marked("strong", Some("*"))), text(" kappa.")}, "Theta **beta** kappa.\n"},
		{"bold without marker", []*Node{text("Theta "), text("beta", marked("strong", Attr[string]{})), text(" kappa.")}, "Theta **beta** kappa.\n"},
		{"bold underscore", []*Node{text("Theta "), text("beta", marked("strong", Some("_"))), text(" kappa.")}, "Theta **beta** kappa.\n"},
		{"italic without marker", []*Node{text("Theta "), text("beta", marked("emphasis", Attr[string]{})), text(" kappa.")}, "Theta *beta* kappa.\n"},
		{"italic underscore", []*Node{text("Theta "), text("beta", marked("emphasis", Some("_"))), text(" kappa.")}, "Theta *beta* kappa.\n"},
		{"unmarked bold beside star", []*Node{text("Theta "), text("beta", marked("strong", Attr[string]{})), text("iota", marked("strong", Some("*"))), text(" kappa.")}, "Theta **betaiota** kappa.\n"},
		{"underscore bold beside star", []*Node{text("Theta "), text("beta", marked("strong", Some("_"))), text("iota", marked("strong", Some("*"))), text(" kappa.")}, "Theta **betaiota** kappa.\n"},
		{"underscore italic beside star", []*Node{text("Theta "), text("beta", marked("emphasis", Some("_"))), text("iota", marked("emphasis", Some("*"))), text(" kappa.")}, "Theta *betaiota* kappa.\n"},
	} {
		doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: row.nodes}}}
		marker := row.nodes[1].Marks[0]
		rendered, err := Render(doc)
		if err != nil || rendered != row.want {
			t.Errorf("%s: Render = %q, %v, want %q", row.name, rendered, err, row.want)
			continue
		}
		if err := RefuseMisreadDocument(doc); err != nil {
			t.Errorf("%s: the rendering does not read back: %v", row.name, err)
		}
		if !sameMark(doc.Children[0].Children[1].Marks[0], marker) {
			t.Errorf("%s: rendering changed the caller's marker", row.name)
		}
	}
	linked := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
		text("beta", Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://a.example"), Title: Null[string]()}}}),
	}}}}
	if verdict, err := RefuseMisreadStored(nil, "", linked, "[beta](https://b.example)\n", nil); err != nil || verdict.Refusal == nil {
		t.Errorf("another link address was judged %v, %v, want refusal", verdict.Refusal, err)
	}
}

func TestAHeadingsIDIsLeftOutOfTheReadBack(t *testing.T) {
	t.Parallel()
	const markdown = "## Plan\n\nText.\n"
	doc, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	core := doc.Children[0].Attrs.Core.(HeadingAttrs)
	core.ID = Some("plan")
	doc.Children[0].Attrs.Core = core
	if verdict, err := RefuseMisreadStored(nil, "", doc, markdown, nil); err != nil || verdict.Refusal != nil || !verdict.Reading.Known() {
		t.Errorf("a heading with an id was judged %+v, %v, want its document to read back", verdict, err)
	}
	for _, test := range []struct{ markdown, differs string }{
		{"# Plan\n\nText.\n", "a heading reads back with level 1, not 2"},
		{"## Plans\n\nText.\n", `a heading reads back holding "Plans", not "Plan"`},
	} {
		if verdict, err := RefuseMisreadStored(nil, "", doc, test.markdown, nil); err != nil || verdict.Refusal == nil || !strings.Contains(verdict.Refusal.Error(), test.differs) {
			t.Errorf("a heading with an id was judged %+v, %v against %q, want the refusal %q", verdict, err, test.markdown, test.differs)
		}
	}
}

func TestAHeadingsIDLeavesTheBlocksPairedAsTheyWere(t *testing.T) {
	t.Parallel()
	document := func(blocks ...*Node) *Node { return &Node{Type: "doc", Children: blocks} }
	parsed, err := Parse("Intro.\n\n> One.\n>\n> Two.\n\n## Plan\n")
	if err != nil {
		t.Fatal(err)
	}
	EnsureBlockIDs(parsed)
	intro, quote, heading := parsed.Children[0], parsed.Children[1], parsed.Children[2]
	core := attrsOf[HeadingAttrs](heading.Attrs.Core)
	core.ID = Some("plan")
	heading.Attrs.Core = core
	front := &Node{Type: "frontmatter", Attrs: Attrs{BlockID: Some("front")}, Children: []*Node{{Type: "text", Text: "---\n## Plan\n---"}}}
	emptied := cloneNode(quote)
	for _, paragraph := range emptied.Children {
		paragraph.Children = nil
	}
	for _, test := range []struct {
		name          string
		before, after *Node
		refused       string
	}{
		{"a quote that loses its words and with them its paragraphs", document(intro, front, quote, heading), document(intro, front, emptied, heading), quote.ID()},
		{"a quote that moves before the heading", document(intro, front, heading, quote), document(intro, front, quote, heading), ""},
	} {
		previous, err := Render(test.before)
		if err != nil {
			t.Fatal(err)
		}
		markdown, err := Render(test.after)
		if err != nil {
			t.Fatal(err)
		}
		verdict, err := RefuseMisreadStored(test.before, previous, test.after, markdown, nil)
		if err != nil || verdict.Block != test.refused || (verdict.Refusal != nil) != (test.refused != "") {
			t.Errorf("%s: refused %v at the block %q (%v), want a refusal at %q alone", test.name, verdict.Refusal, verdict.Block, err, test.refused)
		}
	}
}

func TestARefusedUploadReadsAlikeWithAndWithoutTheIDThatAPageGaveAHeading(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, live, upload string }{
		{"a heading of the document", "# Plan\n\nText.\n", "# Plan\n\nx <!a\nz>\n===\n"},
		{"a heading in a quote", "> # Plan\n>\n> Text.\n", "> # Plan\n>\n> x <!a\n> z>\n> ===\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			live := parsedDoc(t, test.live)
			_, bare := ParseForWrite(test.upload, live)
			if !errors.Is(bare, ErrMisreadRendering) {
				t.Fatalf("ParseForWrite(%q) = %v, want %v", test.upload, bare, ErrMisreadRendering)
			}
			if _, err := ParseForWrite(test.upload, nameHeadings(live, "plan")); err == nil || err.Error() != bare.Error() {
				t.Errorf("over a heading that a page named, ParseForWrite(%q) = %v, want %v", test.upload, err, bare)
			}
		})
	}
}

func TestAPartOfEmptyParagraphsAloneReadsBack(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown string
		paragraphs     func(block *Node) *Node
	}{
		{"a quote", "> One.\n>\n> Two.\n", func(block *Node) *Node { return block }},
		{"a list item", "- One.\n\n  Two.\n", func(block *Node) *Node { return block.Children[0] }},
		{"a callout", ":::callout{kind=\"note\"}\nOne.\n\nTwo.\n:::\n", func(block *Node) *Node { return block }},
	} {
		for _, headingID := range []string{"", "plan"} {
			half, err := Parse("## Plan\n\n" + test.markdown + "\nText.\n")
			if err != nil {
				t.Fatal(err)
			}
			EnsureBlockIDs(half)
			if headingID != "" {
				core := attrsOf[HeadingAttrs](half.Children[0].Attrs.Core)
				core.ID = Some(headingID)
				half.Children[0].Attrs.Core = core
			}
			test.paragraphs(half.Children[1]).Children[0].Children = nil
			half = SettleDerived(half, half, nil)
			emptied := cloneNode(half)
			test.paragraphs(emptied.Children[1]).Children[1].Children = nil
			emptied = SettleDerived(half, emptied, nil)
			beside := cloneNode(emptied)
			beside.Children[2].Children[0].Text = "Text, changed."
			for _, edit := range []struct {
				name          string
				before, after *Node
			}{{"the edit that empties it", half, emptied}, {"an edit beside it", emptied, beside}} {
				what := fmt.Sprintf("%s of empty paragraphs, a heading with the id %q, %s", test.name, headingID, edit.name)
				if err := RefuseMisreadWrite(edit.before, edit.after, nil); err != nil {
					t.Errorf("%s: the operation was refused: %v", what, err)
				}
				if _, verdict := judgeEditedText(t, edit.before, edit.after); verdict.Refusal != nil || len(verdict.Excused) > 0 || !verdict.Reading.Known() {
					t.Errorf("%s: refused %v, excused %v, want its text read back as the document", what, verdict.Refusal, verdict.Excused)
				}
			}
		}
	}
}

func judgeEditedText(t *testing.T, before, after *Node) (string, StoredVerdict) {
	t.Helper()
	previous, err := Render(before)
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := Render(after)
	if err != nil {
		t.Fatal(err)
	}
	verdict, err := RefuseMisreadStored(before, previous, after, markdown, nil)
	if err != nil {
		t.Fatal(err)
	}
	return markdown, verdict
}

func TestADocumentOfEmptyParagraphsAloneReadsBack(t *testing.T) {
	t.Parallel()
	before, err := Parse("One.\n\nTwo.\n")
	if err != nil {
		t.Fatal(err)
	}
	EnsureBlockIDs(before)
	before.Children[0].Children = nil
	after := cloneNode(before)
	after.Children[1].Children = nil
	if _, verdict := judgeEditedText(t, before, after); verdict.Refusal != nil || len(verdict.Excused) > 0 || !verdict.Reading.Known() {
		t.Errorf("refused %v, excused %v, want its text read back as the document", verdict.Refusal, verdict.Excused)
	}
}

func TestOnlyATaskKeepsAnEmptyFirstParagraphOverAnother(t *testing.T) {
	t.Parallel()
	spread := func(item *Node) *Node {
		setListSpread(item, Some(true))
		return synthDoc(bulletList(false, item))
	}
	item := synthDoc(bulletList(false, listItem(false, paragraph(""), paragraph("b"))))
	open := spread(taskItem(false, paragraph(""), paragraph("b")))
	done := spread(taskItem(true, paragraph(""), paragraph("b")))
	for _, row := range []struct {
		name     string
		doc      *Node
		markdown string
		refused  bool
	}{
		{"an item", item, mustRender(t, item), false},
		{"an open task", open, mustRender(t, open), false},
		{"a done task", done, mustRender(t, done), false},
		{"a task that loses the paragraph", open, "- [ ] b\n", true},
	} {
		if verdict, err := RefuseMisreadStored(nil, "", row.doc, row.markdown, nil); err != nil || (verdict.Refusal != nil) != row.refused {
			t.Errorf("%s written as %q is judged %+v (%v), want refused %v", row.name, row.markdown, verdict, err, row.refused)
		}
	}
}

func TestAnEmptyTaskIsPartedFromABlockThatWouldJoinIt(t *testing.T) {
	t.Parallel()
	empty := func() *Node { return taskItem(false, paragraph("")) }
	for _, row := range []struct {
		name string
		doc  *Node
		want string
	}{
		{"an empty task from an empty bullet", synthDoc(bulletList(false, taskItem(false, paragraph(""), bulletList(false, listItem(false, paragraph("")))))), "- [ ] []()\n\n  - \n"},
		{"an empty task from a list that starts at 3", synthDoc(bulletList(false, taskItem(false, paragraph(""), &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(3.0), Spread: Some(false)}}, Children: []*Node{listItem(false, paragraph("b"))}}))), "- [ ] []()\n\n  3. b\n"},
		{"a list that ends in an empty task from a paragraph of its item", synthDoc(bulletList(false, listItem(false, paragraph("a"), bulletList(false, empty()), paragraph("b")))), "- a\n  - [ ] []()\n\n  b\n"},
	} {
		markdown := mustRender(t, row.doc)
		if markdown != row.want {
			t.Errorf("%s: Render() = %q, want %q", row.name, markdown, row.want)
		}
		back, err := ParseRendering(markdown)
		if err != nil {
			t.Fatalf("%s: ParseRendering(%q) = %v", row.name, markdown, err)
		}
		if difference := readDifference(asWritten(row.doc), back, spreadAside); difference != "" {
			t.Errorf("%s: %q reads back otherwise: %s", row.name, markdown, difference)
		}
	}
}

func TestEmptyParagraphsWhoseTextDoesNotParseAreRefused(t *testing.T) {
	t.Parallel()
	before, err := Parse("- Outer.\n\n  - Inner.\n\n    Two.\n\n    Three.\n\n  After.\n")
	if err != nil {
		t.Fatal(err)
	}
	EnsureBlockIDs(before)
	inner := func(doc *Node) *Node { return doc.Children[0].Children[0].Children[1].Children[0] }
	inner(before).Children[1].Children, inner(before).Children[2].Children = nil, nil
	before = SettleDerived(before, before, nil)
	after := cloneNode(before)
	inner(after).Children[0].Children = nil
	after = SettleDerived(before, after, nil)
	markdown, verdict := judgeEditedText(t, before, after)
	if _, err := Parse(markdown); !errors.Is(err, ErrSchema) {
		t.Fatalf("the text %q parses (%v), so nothing here is tested", markdown, err)
	}
	if verdict.Refusal == nil || verdict.Block != "" {
		t.Errorf("the text %q was refused with %v at the block %q, want a refusal that names no block", markdown, verdict.Refusal, verdict.Block)
	}
}

func TestAnEditsTableCellsTakeTheAlignmentTheirMarkdownReadsBackWith(t *testing.T) {
	t.Parallel()
	cellIn := func(row *Node) *Node { return row.Children[0] }
	before, err := Parse("| h |\n| :- |\n| old |\n| kept |\n")
	if err != nil {
		t.Fatal(err)
	}
	EnsureBlockIDs(before)
	table := before.Children[0]
	browserAligned := cellIn(table.Children[2])
	aligned := attrsOf[TableCellAttrs](browserAligned.Attrs.Core)
	aligned.Alignment = Some("center")
	browserAligned.Attrs.Core = aligned
	previous, err := Render(before)
	if err != nil {
		t.Fatal(err)
	}
	doc := cloneNode(before)
	added := cloneNode(doc.Children[0].Children[1])
	added.Attrs = Attrs{}
	cellIn(added).Attrs = Attrs{Core: TableCellAttrs{Alignment: Null[string](), Colspan: Some(float64(1)), Rowspan: Some(float64(1)), Colwidth: Null[[]float64]()}}
	cellIn(added).Children[0].Children = []*Node{{Type: "text", Text: "new"}}
	doc.Children[0].Children = append(doc.Children[0].Children, added)
	EnsureBlockIDs(doc)
	settled := SettleDerived(before, doc, nil)
	rows := settled.Children[0].Children
	if alignment := attrsOf[TableCellAttrs](cellIn(rows[3]).Attrs.Core).Alignment.Value(); alignment != "left" {
		t.Errorf("the new cell's alignment = %v, want left", alignment)
	}
	if alignment := attrsOf[TableCellAttrs](cellIn(rows[2]).Attrs.Core).Alignment.Value(); alignment != "center" {
		t.Errorf("the untouched cell's alignment = %v, want center", alignment)
	}
	if alignment := attrsOf[TableCellAttrs](cellIn(doc.Children[0].Children[3]).Attrs.Core).Alignment; alignment != Null[string]() {
		t.Errorf("SettleDerived changed its input's new cell to %v", alignment)
	}
	rendered, err := Render(settled)
	if err != nil {
		t.Fatal(err)
	}
	verdict, err := RefuseMisreadStored(before, previous, settled, rendered, nil)
	if err != nil || verdict.Refusal != nil {
		t.Fatalf("the settled text %q was refused: %v, %v", rendered, verdict.Refusal, err)
	}
	if want := []StoredMisread{{Block: browserAligned.ID(), Kind: "table_cell alignment"}}; !slices.Equal(verdict.Excused, want) {
		t.Errorf("excused %+v, want only the old alignment %+v", verdict.Excused, want)
	}
}

func TestAnEditedCellKeepsEachOldDifference(t *testing.T) {
	t.Parallel()
	before, err := Parse("| h |\n| :- |\n| old |\n")
	if err != nil {
		t.Fatal(err)
	}
	EnsureBlockIDs(before)
	edited := func(text, alignment string, width float64) *Node {
		doc := cloneNode(before)
		cell := doc.Children[0].Children[1].Children[0]
		core := attrsOf[TableCellAttrs](cell.Attrs.Core)
		core.Alignment, core.Colwidth = Some(alignment), Some([]float64{width})
		cell.Attrs.Core = core
		cell.Children[0].Children = []*Node{{Type: "text", Text: text}}
		return doc
	}
	pasted := edited("old", "center", 120)
	previous, err := Render(pasted)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name    string
		width   float64
		refused bool
	}{
		{"the width it had", 120, false},
		{"another width", 80, true},
	} {
		after := edited("new", "left", test.width)
		rendered, err := Render(after)
		if err != nil {
			t.Fatal(err)
		}
		verdict, err := RefuseMisreadStored(pasted, previous, after, rendered, nil)
		if err != nil || (verdict.Refusal != nil) != test.refused {
			t.Errorf("a cell that loses its old alignment and holds %s: refused %v (%v), want refused %t", test.name, verdict.Refusal, err, test.refused)
		}
	}
}

func textParagraph(id, text string, marks ...Mark) *Node {
	return &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some(id)}, Children: []*Node{{Type: "text", Text: text, Marks: marks}}}
}

func unlinkedAddresses(count int) []*Node {
	blocks := make([]*Node, count)
	for index := range blocks {
		blocks[index] = textParagraph(fmt.Sprintf("address-%d", index), fmt.Sprintf("https://example.com/%d", index))
	}
	return blocks
}

func blocksReadAsOneCodeBlock() []*Node {
	return []*Node{textParagraph("struck", "x", Mark{Type: "strike_through"}, Mark{Type: "strike_through"}), textParagraph("last", "Last.")}
}

var longParagraph = "https://example.com/long " + strings.Repeat("word ", 20_000) + "end."

func documentBesideMisreadBlocks(short int, tail ...*Node) *Node {
	doc := &Node{Type: "doc", Children: append([]*Node{textParagraph("long", longParagraph)}, unlinkedAddresses(8)...)}
	for index := range short {
		doc.Children = append(doc.Children, textParagraph(fmt.Sprintf("short-%d", index), fmt.Sprintf("Short %d.", index)))
	}
	doc.Children = append(doc.Children, tail...)
	return doc
}

func bytesAllocatedBy(run func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	run()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

//nolint:paralleltest // it reads the process's allocation counters (runtime.ReadMemStats), which tests running beside it would move.
func TestAnEditBesideMisreadBlocksQuotesThemForNoOtherBlock(t *testing.T) {
	for _, test := range []struct {
		name     string
		tail     []*Node
		unpaired bool
	}{
		{"as many blocks read back", nil, false},
		{"another number of blocks reads back", blocksReadAsOneCodeBlock(), true},
	} {
		allocated := func(short int) uint64 {
			t.Helper()
			before := documentBesideMisreadBlocks(short, test.tail...)
			after := cloneNode(before)
			after.Children[9].Children[0].Text = "Edited 0."
			previous, markdown := renderedMarkdown(t, before), renderedMarkdown(t, after)
			var writeErr, storedErr error
			var verdict StoredVerdict
			bytes := bytesAllocatedBy(func() {
				writeErr = RefuseMisreadWrite(before, after, nil)
				verdict, storedErr = RefuseMisreadStored(before, previous, after, markdown, nil)
			})
			if writeErr != nil || storedErr != nil || verdict.Refusal != nil {
				t.Fatalf("%s, %d short paragraphs: the edit is refused: %.200v, %.200v, %v", test.name, short, writeErr, verdict.Refusal, storedErr)
			}
			misread := 9
			if test.unpaired {
				misread = len(after.Children)
			}
			if len(verdict.Excused) != misread {
				t.Fatalf("%s, %d short paragraphs: %d blocks read back otherwise, want %d", test.name, short, len(verdict.Excused), misread)
			}
			return bytes
		}
		fewer, more := allocated(1_000), allocated(2_000)
		t.Logf("%s: the edit allocates %d bytes beside 1,000 short paragraphs and %d beside 2,000", test.name, fewer, more)
		if most := fewer + 1_000*uint64(len(longParagraph)); more > most {
			t.Errorf("%s: the edit allocates %d bytes beside 1,000 short paragraphs and %d beside 2,000, want at most %d: less than the long paragraph for each short one",
				test.name, fewer, more, most)
		}
	}
}

//nolint:paralleltest // it reads the process's allocation counters (runtime.ReadMemStats), which tests running beside it would move.
func TestMisreadBlocksAreFoundWithNoCopyOfTheirText(t *testing.T) {
	doc := documentBesideMisreadBlocks(0, blocksReadAsOneCodeBlock()...)
	markdown, written := renderedMarkdown(t, doc), asWritten(doc)
	var kept WrittenReadBack
	if reading, refused, err := storedMisread(doc, markdown, &kept); len(reading.found) != len(doc.Children) || refused != nil || err != nil {
		t.Fatalf("%d blocks read back otherwise (%v, %v), want all %d", len(reading.found), refused, err, len(doc.Children))
	}
	for name, find := range map[string]func(){
		"the blocks of a text that is already read": func() { _, _, _ = storedMisread(doc, markdown, &kept) },
		"the attributes that drift":                 func() { attributeDrift(written, kept.Tree) },
	} {
		if allocated := bytesAllocatedBy(find); allocated >= uint64(len(longParagraph)) {
			t.Errorf("finding %s allocates %d bytes, want fewer than the %d of the long paragraph", name, allocated, len(longParagraph))
		}
	}
}

func TestAnUnpairedBlockIsRefusedInTheWordsOfItsOwnComparison(t *testing.T) {
	t.Parallel()
	document := func(blocks ...*Node) *Node { return &Node{Type: "doc", Children: blocks} }
	one, two, three := textParagraph("one", "One."), textParagraph("two", "Two."), textParagraph("three", "Three.")
	for _, test := range []struct {
		name, markdown string
		doc            *Node
		block, says    string
	}{
		{"a text that holds a block more names the block before it and quotes the one after", "One.\n\nMore.\n\nTwo.\n", document(one, two), "one", `a paragraph reads back holding "More.", not "Two."`},
		{"a text that holds a block less names that block", "One.\n\nThree.\n", document(one, two, three), "two", `a paragraph reads back holding "Three.", not "Two."`},
		{"a text that ends early", "One.\n\nTwo.\n", document(one, two, three), "three", "a paragraph reads back as nothing"},
		{"a text that ends late", "One.\n\nTwo.\n", document(one), "one", "the document's end reads back as a paragraph"},
	} {
		verdict, err := RefuseMisreadStored(nil, "", test.doc, test.markdown, nil)
		if err != nil {
			t.Fatal(err)
		}
		if want := ErrMisreadRendering.Error() + " (" + test.says + ")"; verdict.Block != test.block || verdict.Refusal == nil || verdict.Refusal.Error() != want {
			t.Errorf("%s: refused %v at the block %q, want %q at %q", test.name, verdict.Refusal, verdict.Block, want, test.block)
		}
	}
	whole := document(append([]*Node{one}, blocksReadAsOneCodeBlock()...)...)
	if err, want := RefuseMisreadDocument(whole), ErrMisreadRendering.Error()+" (a paragraph reads back as a code block)"; err == nil || err.Error() != want {
		t.Errorf("a document whose last two blocks read back as one is refused as %v, want %q", err, want)
	}
}

func TestABlockThatEditsAddPastTheAlignmentIsRefusedInTheWordsOfItsOwnComparison(t *testing.T) {
	t.Parallel()
	tightListOfTwoParagraphs := func(id string, first *Node) *Node {
		item := &Node{
			Type:     "list_item",
			Attrs:    Attrs{BlockID: Some(id + "-item"), Core: ListItemAttrs{Checked: Null[bool](), Label: Some("•"), ListType: Some("bullet"), Spread: Some(false)}},
			Children: []*Node{first, textParagraph(id+"-second", "Second.")},
		}
		return &Node{Type: "bullet_list", Attrs: Attrs{BlockID: Some(id), Core: BulletListAttrs{Spread: Some(false)}}, Children: []*Node{item}}
	}
	linkedAddress := textParagraph("linked", "https://example.com/0", Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://example.com/0"), Title: Null[string]()}}})
	lists := append([]*Node{
		tightListOfTwoParagraphs("paired", textParagraph("paired-first", "First.")),
		tightListOfTwoParagraphs("unpaired", textParagraph("unpaired-first", "https://example.com/list")),
	}, unlinkedAddresses(8)...)
	for _, test := range []struct {
		name          string
		held, added   []*Node
		write, stored string
		block         string
	}{
		{"a block alike the one it is compared with", unlinkedAddresses(9), []*Node{linkedAddress}, "", "", "linked"},
		{
			"another block after one alike", unlinkedAddresses(9), []*Node{linkedAddress, textParagraph("new", "New.")},
			"", `a paragraph reads back holding "https://example.com/0", not "New."`, "new",
		},
		{
			"another block alone", unlinkedAddresses(9), []*Node{textParagraph("new", "New.")},
			`a paragraph reads back holding "https://example.com/0", not "New."`, `a paragraph reads back holding "https://example.com/0", not "New."`, "new",
		},
		{
			"a list beside one whose spacing already read back otherwise", lists, []*Node{tightListOfTwoParagraphs("new", textParagraph("new-first", "New."))},
			`a paragraph reads back holding "https://example.com/list", not "New."`, "a list item reads back with spread true, not false", "new",
		},
	} {
		document := func(added ...*Node) *Node {
			return &Node{Type: "doc", Children: slices.Concat(test.held, added, blocksReadAsOneCodeBlock())}
		}
		before, after := document(), document(test.added...)
		refusal := func(says string) string {
			if says == "" {
				return fmt.Sprint(nil)
			}
			return ErrMisreadRendering.Error() + " (" + says + ")"
		}
		if err := RefuseMisreadWrite(before, after, nil); fmt.Sprint(err) != refusal(test.write) {
			t.Errorf("%s: the operation answers %v, want %s", test.name, err, refusal(test.write))
		}
		if _, verdict := judgeEditedText(t, before, after); fmt.Sprint(verdict.Refusal) != refusal(test.stored) || verdict.Block != test.block {
			t.Errorf("%s: the stored text answers %v at the block %q, want %s at %q", test.name, verdict.Refusal, verdict.Block, refusal(test.stored), test.block)
		}
	}
}
