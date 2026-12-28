package pmdoc

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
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

func TestRenderReadsEachWritingBackUnderAReaderOnce(t *testing.T) {
	const markdown = unreadableRun + "lorem ipsum\n"
	doc, err := Parse(markdown)
	if err != nil {
		t.Fatalf("Parse(%q) = %v", markdown, err)
	}
	type read struct {
		markdown string
		reader   inlineReader
	}
	reads := map[read]int{}
	readBackObserver = func(markdown string, reader inlineReader) { reads[read{markdown, reader}]++ }
	defer func() { readBackObserver = nil }()
	if _, err := Render(doc); err != nil {
		t.Fatalf("Render(Parse(%q)) = %v", markdown, err)
	}
	if len(reads) <= readBackReaderCount {
		t.Fatalf("Render(Parse(%q)) read back %d writings under a reader, want it to try its respellings", markdown, len(reads))
	}
	repeated, total := 0, 0
	for _, count := range reads {
		total += count
		if count > 1 {
			repeated++
		}
	}
	if repeated > 0 {
		t.Errorf("Render(Parse(%q)) made %d read-backs of %d writings under a reader, %d of them read more than once", markdown, total, len(reads), repeated)
	}
}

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

func TestAWriteReadsStoredSpansBackOnABudgetOfTheirOwn(t *testing.T) {
	t.Parallel()
	paragraph := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "New."}}}
	shortRow := spanTable([][2]int{{1, 1}, {1, 1}}, [][2]int{{1, 1}})
	spanned := documentBesideSpannedTable(100, 60)
	beside := documentAdding(spanned, paragraph)
	if _, err := FallBackMisreadWrite(spanned, beside, readsAlike(beside)); err != nil {
		t.Errorf("a paragraph beside a table spanning 5,940 cells: %v, want it stored", err)
	}
	short := documentAdding(spanned, shortRow)
	if _, err := FallBackMisreadWrite(spanned, short, readsAlike(short)); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "reads back otherwise") {
		t.Errorf("a short-rowed table beside a table spanning 5,940 cells: %v, want it refused as reading back otherwise", err)
	}
	past := documentBesideSpannedTable(1000, 101)
	pastBeside := documentAdding(past, paragraph)
	if _, err := FallBackMisreadWrite(past, pastBeside, readsAlike(pastBeside)); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "limit 100000") {
		t.Errorf("a paragraph beside a table spanning 100,899 cells: %v, want it refused naming the read-back limit", err)
	}
}

func readsAlike(after *Node) func() (*Node, error) {
	return func() (*Node, error) { return after, nil }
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

func TestMisreadNamesTheFirstRunWhoseMarksDiffer(t *testing.T) {
	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	doc := func(children ...*Node) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: children}}}
	}
	link := func(href string) Mark {
		return Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href), Title: Null[string]()}}}
	}
	strong, emphasis := Mark{Type: "strong"}, Mark{Type: "emphasis"}
	for _, test := range []struct {
		name            string
		written, back   *Node
		reason, differs string
	}{
		{
			name:    "a link gained",
			written: doc(text("Mail hosts@example.com now.")),
			back:    doc(text("Mail "), text("hosts@example.com", link("mailto:hosts@example.com")), text(" now.")),
			reason:  `a paragraph reads back with a link on "hosts@example.com"`,
			differs: `paragraph text with a link on "hosts@example.com"`,
		},
		{
			name:    "the same link gained among other words",
			written: doc(text("Write to hosts@example.com today.")),
			back:    doc(text("Write to "), text("hosts@example.com", link("mailto:hosts@example.com")), text(" today.")),
			reason:  `a paragraph reads back with a link on "hosts@example.com"`,
			differs: `paragraph text with a link on "hosts@example.com"`,
		},
		{
			name:    "a link lost",
			written: doc(text("www.a'"), text("b@c.test", link("mailto:b@c.test"))),
			back:    doc(text("www.a'b@c.test")),
			reason:  `a paragraph reads back without the link on "b@c.test"`,
			differs: `paragraph text without the link on "b@c.test"`,
		},
		{
			name:    "emphasis gained",
			written: doc(text("Ask the agent first.")),
			back:    doc(text("Ask the "), text("agent", emphasis), text(" first.")),
			reason:  `a paragraph reads back with emphasis on "agent"`,
			differs: `paragraph text with emphasis on "agent"`,
		},
		{
			name:    "bold lost",
			written: doc(text("Ask "), text("now", strong), text(".")),
			back:    doc(text("Ask now.")),
			reason:  `a paragraph reads back without bold on "now"`,
			differs: `paragraph text without bold on "now"`,
		},
		{
			name:    "the first of two runs whose marks differ",
			written: doc(text("Ask "), text("the", emphasis), text(" agent first.")),
			back:    doc(text("Ask the "), text("agent", strong), text(" first.")),
			reason:  `a paragraph reads back without emphasis on "the"`,
			differs: `paragraph text without emphasis on "the"`,
		},
		{
			name:    "a link to another target",
			written: doc(text("See "), text("the guide", link("https://a.test/guide")), text(".")),
			back:    doc(text("See "), text("the guide", link("https://b.test/guide")), text(".")),
			reason:  `a paragraph reads back linking "the guide" to "https://b.test/guide", not "https://a.test/guide"`,
			differs: `paragraph text linking "the guide" to "https://b.test/guide", not "https://a.test/guide"`,
		},
		{
			name:    "a text that differs",
			written: doc(text("a*b*c")),
			back:    doc(text("a"), text("b", emphasis), text("c")),
			reason:  `a paragraph reads back holding "abc", not "a*b*c"`,
			differs: `paragraph text "*b*" as "b"`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			found := misreads(test.written, test.back, skip{})
			if len(found) != 1 || found[0].reason != test.reason || found[0].differs != test.differs {
				t.Fatalf("misreads = %+v, want one with reason %q and differs %q", found, test.reason, test.differs)
			}
			if got := readDifference(test.written, test.back, skip{}); got != test.reason {
				t.Errorf("readDifference = %q, want %q", got, test.reason)
			}
		})
	}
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
	if verdict, err := RefuseMisreadStored(nil, "", linked, "[beta](https://b.example)\n"); err != nil || verdict.Refusal == nil {
		t.Errorf("another link address was judged %v, %v, want refusal", verdict.Refusal, err)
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
	verdict, err := RefuseMisreadStored(before, previous, settled, rendered)
	if err != nil || verdict.Refusal != nil {
		t.Fatalf("the settled text %q was refused: %v, %v", rendered, verdict.Refusal, err)
	}
	if want := []StoredMisread{{Block: browserAligned.ID(), Kind: "table_cell alignment"}}; !slices.Equal(verdict.Excused, want) {
		t.Errorf("excused %+v, want only the old alignment %+v", verdict.Excused, want)
	}
}
