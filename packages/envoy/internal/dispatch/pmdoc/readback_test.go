package pmdoc

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// A document a caller writes is stored as its rendering, so one whose rendering does not read back
// as the document is refused rather than stored: the next read of what was stored would give
// another document, or refuse it. Each document here is read as the browser editor's engine reads
// it; the first two read back as another document (ErrMisreadRendering) and the third's rendering
// no reader of this package reads at all, which is refused by the shape's own name
// (ErrRenderingRefused), since that is what its author can act on.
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

// Read-back refusals keep the writer's quoted text but log only a block and difference kind
// or a refusal class, never the document text.
func TestARefusedWriteIsLoggedWithNoTextOfTheDocument(t *testing.T) {
	// Not parallel: it replaces the default logger with logtest.SetDefault.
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

// A short table row is padded to the header's width, and a padded cell takes its column's
// alignment: the rendering writes it as a cell of that column, which reads back with the column's
// alignment, so a padded cell holding another would store a table that reads back otherwise.
//
// The padding is a normalisation the document write makes, not a reading of the markdown the
// browser editor's parser shares: that parser reads a short row as the cells it writes, and
// prosemirror-tables' fixTables pads it as this reader does at a reader's own edit of the table
// in that editor (an edit, a paste, an undo or a redo), not at a load or at another writer's
// change (packages/proof-editor/src/table-editing.ts; PadTables in blocks.go says how). What is
// stored is what both read
// alike, which is what this pins: the row is written out padded, and that markdown reads back as
// the tree it was stored from. Measured against the engine over the 99 documents of this class
// found in a 50,000-document sample: 99 of 99 of their stored renderings read alike in both
// parsers (sjawhar/legion#2507).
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

// A backslash inside a bare URL is the URL's, as GFM and the browser editor's parser read it:
// `https://x.com/a\_b` links `https://x.com/a\_b` whole. The renderer writes a bare URL's bytes as
// they are, so the document is stored as written and reads back as it was read, in both parsers;
// a URL holding a parenthesis, a backtick or `>`, which no bare URL is written with, is written as
// a link both read back.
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

// A fused delimiter run that reads back is written as the writer before sjawhar/legion#1464
// writes it: the parser splits it as written, and the browser editor's parser reads the same
// bytes as the same tree.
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

// A fused run that does not read back is written again in the plain respellings, as the writer
// before sjawhar/legion#1464 writes it, before any spelling that keeps marks open: that writer's
// escaped bytes read back in both parsers, so a keep-open spelling tried first changed a document
// that writer stores correctly.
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

// A fused run that does not read back is written with no mark the next text still carries closed
// and opened again between them: open marks stay open, and a text opens first the marks the text
// after it carries.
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

// unreadableRun is a paragraph's text that reads back in no spelling runSpellings lists and calls
// for every family of them (runNeeds): a tilde, a bare URL, a scheme's colon, a `www.` and an `@` in
// text, bold whose punctuation inside it stands beside a letter outside it, a delimiter run fused
// between nested marks, and an email link.
const unreadableRun = "ax@y.zz</b>#!<b>_.~~a_**]-**@*&#x40;* **Which here?**Careful. http: www.q z@ http://a.bc ~x *a _b **a.**&#98; awww.q *a **b*** "

// A run that reads back in no spelling is written in every one, and many write the same bytes: a
// flag can change nothing in the run, and a writing that fails under a reader fails under it at
// each later step too. Each markdown is read back under each reader at most once, so a write that
// fails every spelling costs a read for each distinct writing, not for each spelling and step.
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

// assertRenders requires each markdown to render as want and to be stored by ParseForWrite.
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

// A write into a document reads it back before and after with the tables' spans unwritten
// (RefuseMisreadWrite), so a stored row whose cell spans columns is written short and padded on
// each read-back. Those cells are the stored document's, not the write's, so each read-back has a
// budget of its own: beside a stored table whose spans cover 5,940 cells a paragraph is stored and
// a table whose body row is shorter than its header is still refused as reading back otherwise,
// and beside one whose read-back would pad more than a read-back's budget the write is refused,
// naming the limit, rather than stored without the check.
func TestRefuseMisreadWriteReadsStoredSpansBackOnABudgetOfTheirOwn(t *testing.T) {
	t.Parallel()
	paragraph := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "New."}}}
	shortRow := spanTable([][2]int{{1, 1}, {1, 1}}, [][2]int{{1, 1}})
	spanned := documentBesideSpannedTable(100, 60)
	if err := RefuseMisreadWrite(spanned, documentAdding(spanned, paragraph)); err != nil {
		t.Errorf("a paragraph beside a table spanning 5,940 cells: %v, want it stored", err)
	}
	if err := RefuseMisreadWrite(spanned, documentAdding(spanned, shortRow)); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "reads back otherwise") {
		t.Errorf("a short-rowed table beside a table spanning 5,940 cells: %v, want it refused as reading back otherwise", err)
	}
	past := documentBesideSpannedTable(1000, 101)
	if err := RefuseMisreadWrite(past, documentAdding(past, paragraph)); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), "limit 100000") {
		t.Errorf("a paragraph beside a table spanning 100,899 cells: %v, want it refused naming the read-back limit", err)
	}
}

// documentBesideSpannedTable is a paragraph and a table under a header of width cells, each of
// its rows one cell spanning the header.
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

// documentAdding is doc with block written after its last.
func documentAdding(doc, block *Node) *Node {
	return &Node{Type: "doc", Children: append(slices.Clone(doc.Children), block)}
}

// A version's stored markdown keeps the spelling of the renderer that wrote it, so a stored text
// reads as a rendering where this build reads it and renders it again as that rendering: renderer
// version 1's loose list, two blank lines between its items, reads as the one blank line this build
// writes. The line feeds either side ends in do not count, so a fragment cut from a document
// compares with its own slice. Other text reads as another rendering, and a stored text this build
// reads as no document reads as nothing, not even as its own bytes: nothing was rendered of it.
// A slice keeps the marker its place in the document gave it - a list after a list of its kind is
// written with that kind's other marker, `*` or `N)` - which the same list read alone does not, so
// where the stored text renders otherwise the rendering is read alone and rendered again too: a
// list stored with the other marker reads as its slice written with that marker, and as the same
// list written with the first, but not as a list of other items.
//
// A fragment read alone (FragmentReadsAs) reads as readsAsRendering reads it, a loose list in
// another spelling and a list written with the other marker among them, except where either side
// holds `[^`: literal text shaped like a footnote reference, escaped because its document defines
// the label, and a reference to that label read alone as one, though the two documents that hold
// them read as two trees.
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

// Marker attributes are not written, but link addresses still are.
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
		// Rendering must not normalize the marker attributes in the caller's tree.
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

// The empty link lets both readers keep a box on an emptied task before another paragraph.
// Settlement must not clear that state before the stored text is judged.
func TestAnEditDeletingATasksWordsBeforeAParagraphKeepsTheTask(t *testing.T) {
	t.Parallel()
	for _, state := range []struct {
		box     string
		checked bool
	}{{"[ ]", false}, {"[x]", true}} {
		for _, row := range []struct {
			name string
			edit treeEdit
		}{
			{"Gone deleted", deleting("Gone")},
			{"Gone replaced by two hard breaks", insertingBreaks("Gone", 2, true, noSoftBreak)},
		} {
			t.Run(state.box+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				before, err := Parse("- " + state.box + " Gone\n\n  After\n")
				if err != nil {
					t.Fatal(err)
				}
				EnsureBlockIDs(before)
				previous := mustRender(t, before)
				doc := cloneNode(before)
				row.edit(t, doc)
				settled := SettleDerived(before, doc, nil)
				if checked, task := attrsOf[ListItemAttrs](settled.Children[0].Children[0].Attrs.Core).Checked.Get(); !task || checked != state.checked {
					t.Errorf("the settled item has checked %v (task %v), want %v", checked, task, state.checked)
				}
				rendered := mustRender(t, settled)
				if want := "- " + state.box + " []()\n\n  After\n"; rendered != want {
					t.Errorf("the settled tree is stored as %q, want %q", rendered, want)
				}
				verdict, err := RefuseMisreadStored(before, previous, settled, rendered)
				if err != nil || verdict.Refusal != nil {
					t.Fatalf("the settled text %q was refused: %v, %v", rendered, verdict.Refusal, err)
				}
				back, err := Parse(rendered)
				if err != nil {
					t.Fatalf("Parse(%q): %v", rendered, err)
				}
				want := &Node{Type: "doc", Children: []*Node{bulletList(false, taskItem(state.checked, paragraph(""), paragraph("After")))}}
				treeWriting{writer: "Go", markdown: rendered}.check(t, "Go", back, want)
			})
		}
	}
}

// A block replacement that lands in a list item's only paragraph leaves that paragraph's empty
// halves around the blocks it writes, and with halves the settlement drops each one that carries
// no block id (dropUnwrittenHalves), the first too, though the item would write an empty first
// paragraph before a paragraph: the halves hold nothing the write wrote.
func TestASplicesEmptyHalfBeforeAParagraphInAnItemGoes(t *testing.T) {
	t.Parallel()
	before, err := Parse("- Body.\n- two\n")
	if err != nil {
		t.Fatal(err)
	}
	EnsureBlockIDs(before)
	doc := cloneNode(before)
	doc.Children[0].Children[0].Children = []*Node{paragraph(""), paragraph("a"), paragraph("b"), paragraph("")}
	settled := AgreeWithReadBack(before, doc, 0, 0, true)
	want := &Node{Type: "doc", Children: []*Node{bulletList(false, listItem(true, paragraph("a"), paragraph("b")), listItem(false, paragraph("two")))}}
	if got, wantTree := itemTreeOf(settled), itemTreeOf(want); !reflect.DeepEqual(got, wantTree) {
		t.Errorf("the settlement holds\n\t%s\nwant\n\t%s", got, wantTree)
	}
	if rendered := mustRender(t, settled); rendered != "- a\n\n  b\n- two\n" {
		t.Errorf("the settlement renders as %q, want %q", rendered, "- a\n\n  b\n- two\n")
	}
}

// An item whose first paragraph is written as nothing, empty or of hard breaks alone, and whose
// second block is a paragraph, empty or not, is stored as every writer writes it: each paragraph
// of the leading run as an empty link, a task's box before the first, and the block after the run,
// of any kind, after a blank line. The write's checks take it holding every block and its box: a
// whole document's write (ParseForWrite, RefuseMisreadDocument), an edit's stored text
// (SettleDerived, RefuseMisreadStored) and an accept's settlement (AgreeWithReadBack), which keeps
// each paragraph the item holds under a block id.
func TestALeadingRunOfEmptyParagraphsIsStoredWhole(t *testing.T) {
	t.Parallel()
	empty := func() *Node { return paragraph("") }
	hardBreak := func() *Node {
		return &Node{Type: "paragraph", Children: []*Node{{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}}}
	}
	code := func() *Node {
		return &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}, Children: []*Node{{Type: "text", Text: "c"}}}
	}
	table := func() *Node {
		cell := func(kind, text string) *Node {
			return &Node{Type: kind, Attrs: Attrs{Core: TableCellAttrs{Alignment: Null[string](), Colspan: Some(float64(1)), Rowspan: Some(float64(1)), Colwidth: Null[[]float64]()}}, Children: []*Node{paragraph(text)}}
		}
		return &Node{Type: "table", Children: []*Node{
			{Type: "table_header_row", Children: []*Node{cell("table_header", "a")}},
			{Type: "table_row", Children: []*Node{cell("table_cell", "b")}},
		}}
	}
	for _, row := range []struct {
		name, box string
		checked   any
		first     func() *Node
		// seed and written are the item's lines after its two paragraphs, before the edit and as
		// Render writes them.
		seed, written string
		after         func() *Node
	}{
		{"two empty paragraphs before After", "", nil, empty, "\n  After\n", "\n  After\n", func() *Node { return paragraph("After") }},
		{"a paragraph of a hard break and an empty one before After", "", nil, hardBreak, "\n  After\n", "\n  After\n", func() *Node { return paragraph("After") }},
		{"only two empty paragraphs", "", nil, empty, "", "", nil},
		{"a checked task's only two empty paragraphs", "[x] ", true, empty, "", "", nil},
		{"an unchecked task's two empty paragraphs before a code block", "[ ] ", false, empty, "\n  ```\n  c\n  ```\n", "\n  ```\n  c\n  ```\n", code},
		{"a checked task's two empty paragraphs before a quote", "[x] ", true, empty, "\n  > q\n", "\n  > q\n", func() *Node { return &Node{Type: "blockquote", Children: []*Node{paragraph("q")}} }},
		{"a checked task's two empty paragraphs before a table", "[x] ", true, empty, "\n  | a |\n  | - |\n  | b |\n", "\n  | a |\n  | --- |\n  | b |\n", table},
		{"a checked task's two empty paragraphs before a list", "[x] ", true, hardBreak, "\n  - c\n", "\n  - c\n", func() *Node { return bulletList(false, listItem(false, paragraph("c"))) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			children := func(first *Node) []*Node {
				blocks := []*Node{first, paragraph("")}
				if row.after != nil {
					blocks = append(blocks, row.after())
				}
				return blocks
			}
			want := &Node{Type: "doc", Children: []*Node{bulletList(false, taskItem(row.checked, children(paragraph(""))...))}}
			bytes := "- " + row.box + "[]()\n\n  []()\n" + row.written

			doc := &Node{Type: "doc", Children: []*Node{bulletList(false, taskItem(row.checked, children(row.first())...))}}
			EnsureBlockIDs(doc)
			markdown := mustRender(t, doc)
			if markdown != bytes {
				t.Errorf("Render = %q, want %q", markdown, bytes)
			}
			read, err := ParseForWrite(markdown, nil)
			if err != nil {
				t.Fatalf("ParseForWrite(%q): %v", markdown, err)
			}
			treeWriting{writer: "Go", markdown: markdown}.check(t, "Go", read, want)
			if err := RefuseMisreadDocument(doc); err != nil {
				t.Errorf("RefuseMisreadDocument: %v", err)
			}

			before, err := Parse("- " + row.box + "Gone\n\n  Y\n" + row.seed)
			if err != nil {
				t.Fatal(err)
			}
			EnsureBlockIDs(before)
			edited := cloneNode(before)
			item := edited.Children[0].Children[0]
			item.Children[0].Children = row.first().Children
			item.Children[1].Children = nil
			settled := SettleDerived(before, edited, nil)
			stored := mustRender(t, settled)
			if stored != bytes {
				t.Errorf("the edit's stored text is %q, want %q", stored, bytes)
			}
			verdict, err := RefuseMisreadStored(before, mustRender(t, before), settled, stored)
			if err != nil || verdict.Refusal != nil {
				t.Fatalf("the edit's stored text %q was refused: %v, %v", stored, verdict.Refusal, err)
			}
			back, err := Parse(stored)
			if err != nil {
				t.Fatalf("Parse(%q): %v", stored, err)
			}
			treeWriting{writer: "Go", markdown: stored}.check(t, "Go", back, want)

			for _, halves := range []bool{false, true} {
				agreed := AgreeWithReadBack(before, edited, 0, 0, halves)
				if got, held := len(agreed.Children[0].Children[0].Children), len(item.Children); got != held {
					t.Errorf("AgreeWithReadBack with halves %v leaves the item %d blocks, want its %d", halves, got, held)
				}
				if rendered := mustRender(t, agreed); rendered != bytes {
					t.Errorf("AgreeWithReadBack with halves %v renders as %q, want %q", halves, rendered, bytes)
				}
			}
		})
	}
}
