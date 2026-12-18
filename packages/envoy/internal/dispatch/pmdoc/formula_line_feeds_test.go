package pmdoc

import (
	"slices"
	"strings"
	"testing"
)

// formulaLineEndingRow is a text whose line endings outside its one display formula are CR LF,
// the text its reader reads once those are line feeds and the formula's body keeps its bytes, and
// the formula's source.
type formulaLineEndingRow struct {
	name, text, lineFed, source string
}

// dollarFenceLineEndingRows are dollar fences whose body holds a CR LF and a lone carriage return,
// in each container a display formula stands in, the last line ending as a CR LF, whose CR the
// formula holds, or as a line feed.
func dollarFenceLineEndingRows() []formulaLineEndingRow {
	return []formulaLineEndingRow{
		{"top level, a CR LF ending the last line",
			"Lead.\r\n\r\n$$\r\na\r\nb\rc\r\n$$\r\n\r\nAfter.\r\n",
			"Lead.\n\n$$\na\r\nb\rc\r\n$$\n\nAfter.\n", "a\r\nb\rc\r"},
		{"top level, a line feed ending the last line",
			"$$\r\na\r\nb\rc\n$$\r\n",
			"$$\na\r\nb\rc\n$$\n", "a\r\nb\rc"},
		{"tight list item",
			"- Item\r\n  $$\r\n  a\r\n  b\r  c\n  $$\r\n- Next\r\n",
			"- Item\n  $$\n  a\r\n  b\r  c\n  $$\n- Next\n", "a\r\nb\rc"},
		{"quote",
			"> $$\r\n> a\r\n> b\r> c\n> $$\r\n",
			"> $$\n> a\r\n> b\r> c\n> $$\n", "a\r\nb\rc"},
		{"footnote",
			"Text[^a].\r\n\r\n[^a]: Note.\r\n\r\n    $$\r\n    a\r\n    b\r    c\n    $$\r\n\r\nBelow.\r\n",
			"Text[^a].\n\n[^a]: Note.\n\n    $$\n    a\r\n    b\r    c\n    $$\n\nBelow.\n", "a\r\nb\rc"},
	}
}

// lineEndingsOf is the text a read of line endings answers, failing t where the read answers an
// error.
func lineEndingsOf(t *testing.T) func(string, error) string {
	return func(text string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatalf("read a text's line endings: %v", err)
		}
		return text
	}
}

// A stored rendering in the math grammar reads each line ending outside its display formula as a
// line feed and keeps every byte of the formula's body, so the version's read with blocks and its
// display read give the formula the source a read of the stored bytes gives, each carriage return
// included, at the top level, in a list item, a quote and a footnote. The same text in the base
// grammar holds no formula, and reads with line feeds alone.
func TestAStoredRenderingKeepsEachCarriageReturnOfItsDisplayFormula(t *testing.T) {
	t.Parallel()
	for _, row := range dollarFenceLineEndingRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			read := lineEndingsOf(t)
			lineFed := read(RenderingLineFeeds(row.text, true))
			if lineFed != row.lineFed {
				t.Fatalf("RenderingLineFeeds(%q, math) = %q, want %q", row.text, lineFed, row.lineFed)
			}
			want := []string{row.source}
			tree, err := ParseRendered(lineFed, true)
			if err != nil {
				t.Fatalf("read %q back: %v", lineFed, err)
			}
			if got := formulaSources(tree, "math_block"); !slices.Equal(got, want) {
				t.Errorf("%q reads the display sources %q, want %q", lineFed, got, want)
			}
			if got := formulaSources(DisplayRenderingGrammar(true).ReadForDisplay(row.text, DisplayVersion), "math_block"); !slices.Equal(got, want) {
				t.Errorf("the version display read of %q draws the display sources %q, want %q", row.text, got, want)
			}
			if got := read(RenderingLineFeeds(row.text, false)); got != LineFeeds(row.text) {
				t.Errorf("RenderingLineFeeds(%q, base) = %q, want LineFeeds' %q", row.text, got, LineFeeds(row.text))
			}
		})
	}
}

// Text a caller writes on a build that creates math - a fragment, a comment's body - keeps every
// byte of its display formula's body, a dollar fence's and a math fence's alike, and reads each
// line ending around it as a line feed: the write and the display read both give the formula the
// source its own bytes read as (mathFenceEndingRows: a math fence holds none of its last line
// ending, a CR LF taken off whole).
func TestAWrittenTextKeepsEachCarriageReturnOfItsDisplayFormula(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	read := lineEndingsOf(t)
	rows := dollarFenceLineEndingRows()
	for _, fence := range mathFenceEndingRows() {
		rows = append(rows, formulaLineEndingRow{
			name:   "math fence " + strings.ReplaceAll(fence.Markdown, "\r", "␍"),
			text:   "Lead.\r\n\r\n" + fence.Markdown + "\r\nAfter.\r\n",
			source: fence.Source,
		})
	}
	for _, row := range rows {
		want := []string{row.source}
		written, err := ParseFragment(row.text, false, NewWriteBudget())
		if err != nil {
			t.Fatalf("%s: write %q: %v", row.name, row.text, err)
		}
		if got := formulaSources(written, "math_block"); !slices.Equal(got, want) {
			t.Errorf("%s: a write of %q reads the display sources %q, want %q", row.name, row.text, got, want)
		}
		stored := read(DisplayGrammarNow().LineFeeds(row.text))
		if row.lineFed != "" && stored != row.lineFed {
			t.Errorf("%s: a body %q is stored as %q, want %q", row.name, row.text, stored, row.lineFed)
		}
		if LineFeeds(stored) != LineFeeds(row.text) {
			t.Errorf("%s: a body %q is stored as %q, which reads other line endings than LineFeeds' %q", row.name, row.text, stored, LineFeeds(row.text))
		}
		if got := formulaSources(ReadForDisplay(stored, DisplayBody), "math_block"); !slices.Equal(got, want) {
			t.Errorf("%s: the stored body %q draws the display sources %q, want %q", row.name, stored, got, want)
		}
		if fragment := read(FragmentLineFeeds(row.text, nil)); fragment != stored {
			t.Errorf("%s: an edit's %q reaches the document as %q, want the body's %q", row.name, row.text, fragment, stored)
		}
	}
}

// A whole document's replacement text on a build that creates math (ParseWrittenAsReplacement)
// keeps every byte of its display formula's body and reads each line ending around it as a line
// feed, as a fragment's write does: the tree it gives and the read-back of the rendering it is
// stored as both hold the formula with the source its own bytes read as, at the top level, in a
// list item, a quote and a footnote.
func TestAReplacementTextKeepsEachCarriageReturnOfItsDisplayFormula(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	for _, row := range dollarFenceLineEndingRows() {
		want := []string{row.source}
		doc, read, err := ParseWrittenAsReplacement(row.text)
		if err != nil {
			t.Fatalf("%s: replace with %q: %v", row.name, row.text, err)
		}
		if got := formulaSources(doc, "math_block"); !slices.Equal(got, want) {
			t.Errorf("%s: a replacement %q reads the display sources %q, want %q", row.name, row.text, got, want)
		}
		if got := formulaSources(read.Tree, "math_block"); !slices.Equal(got, want) {
			t.Errorf("%s: the replacement %q is stored as %q, which reads back the display sources %q, want %q", row.name, row.text, read.Markdown, got, want)
		}
	}
}

// A text in the base grammar, with CR LF line endings and a paragraph between `$$` lines, reads
// exactly as it read before display formulas kept their bytes: each reader reads LineFeeds of it,
// and the write and the display read make the trees they make of that copy.
func TestABaseGrammarTextWithCarriageReturnsReadsAsItsLineFeedCopy(t *testing.T) {
	t.Parallel()
	const text = "Lead.\r\n\r\n$$\r\na\r\nb\rc\r\n$$\r\n\r\nAfter.\r\n"
	lineFed := LineFeeds(text)
	read := lineEndingsOf(t)
	for name, got := range map[string]string{
		"a stored rendering":   read(RenderingLineFeeds(text, false)),
		"a body":               read(DisplayGrammarNow().LineFeeds(text)),
		"a version":            read(DisplayRenderingGrammar(false).LineFeeds(text)),
		"a fragment":           read(FragmentLineFeeds(text, nil)),
		"a written document":   read(blockReader.lineFeeds(text, true, dropLeadingMark)),
		"a document's display": read(displayReader.withMath(false, false).lineFeeds(text, true, dropLeadingMark)),
	} {
		if got != lineFed {
			t.Errorf("%s reads %q as %q, want LineFeeds' %q", name, text, got, lineFed)
		}
	}
	written, err := ParseForWrite(text, nil)
	if err != nil {
		t.Fatal(err)
	}
	copied, err := ParseForWrite(lineFed, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, gotErr := Render(written)
	wanted, wantedErr := Render(copied)
	if gotErr != nil || wantedErr != nil || got != wanted || len(formulaSources(written, "math_block")) != 0 {
		t.Errorf("a write of %q is stored as %q (%v), want its line-feed copy's %q (%v)", text, got, gotErr, wanted, wantedErr)
	}
	if shown, copied := ReadForDisplay(text, DisplayBody), ReadForDisplay(lineFed, DisplayBody); !shown.Equal(copied) {
		got, _ := shown.JSON()
		wanted, _ := copied.JSON()
		t.Errorf("the display read of %q draws\n%s\nwant its line-feed copy's\n%s", text, got, wanted)
	}
}

// A display formula's kept CR LFs leave every place the display read draws code where it stands in
// the text: the code span after the formula is the bytes of the text that spell it.
func TestADisplayFormulasCarriageReturnsLeaveTheCodeAfterItInPlace(t *testing.T) {
	t.Parallel()
	const text = "$$\r\na\r\nb\r\n$$\r\n\r\nSee `code` here.\r\n"
	places := readDisplayPlaces(text, DisplayVersion, DisplayRenderingGrammar(true), snippetStart, snippetStop)
	at := strings.Index(text, "code`")
	if want := []textRange{{at, at + len("code")}}; !slices.Equal(places.code, want) {
		t.Errorf("the display read of %q draws code at %v, want %v, the bytes %q", text, places.code, want, "code")
	}
}

// A text whose CR LFs its writer keeps - an architecture note's prose, written through
// DisplayGrammar.LoneCRLineFeeds - keeps every byte of its display formula's body on a build that
// creates math, a CR LF and a lone carriage return among them, and is written with each other lone
// carriage return a line feed and each other CR LF as it stands, so the display read of it gives the
// formula the source the text wrote. A text that holds no lone carriage return is answered as it is,
// and in the base grammar, which reads no formula, the text is LoneCRLineFeeds of it.
func TestALoneCRWriteKeepsEachCarriageReturnOfItsDisplayFormula(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	read := lineEndingsOf(t)
	const text = "Lead.\r\r$$\ra\r\nb\rc\n$$\r\nAfter.\r"
	const written = "Lead.\n\n$$\na\r\nb\rc\n$$\r\nAfter.\n"
	if got := read(DisplayGrammarNow().LoneCRLineFeeds(text)); got != written {
		t.Errorf("DisplayGrammarNow().LoneCRLineFeeds(%q) = %q, want %q", text, got, written)
	}
	if got, want := formulaSources(ReadForDisplay(written, DisplayLatest), "math_block"), []string{"a\r\nb\rc"}; !slices.Equal(got, want) {
		t.Errorf("the written text %q draws the display sources %q, want %q", written, got, want)
	}
	const crlf = "Lead.\r\n\r\n$$\r\na\r\nb\r\n$$\r\n"
	if got := read(DisplayGrammarNow().LoneCRLineFeeds(crlf)); got != crlf {
		t.Errorf("DisplayGrammarNow().LoneCRLineFeeds(%q) = %q, want the text as it is", crlf, got)
	}
	if got := read(DisplayRenderingGrammar(false).LoneCRLineFeeds(text)); got != LoneCRLineFeeds(text) {
		t.Errorf("the base grammar's LoneCRLineFeeds(%q) = %q, want LoneCRLineFeeds' %q", text, got, LoneCRLineFeeds(text))
	}
}

// A whole text's leading U+FEFF is dropped before display formulas are found. Its formula keeps
// every carriage return in the stored body, replacement, read-back and display read. In a fragment
// that mark is content, so only the last fence opens a formula, with an empty body.
func TestLeadingByteOrderMarkKeepsFormulaCarriageReturns(t *testing.T) {
	defer CreateStagedForTest()()
	const markdown = "\ufeff$$\r\na\r\nb\rc\n$$\r\n"
	const normalized = "\ufeff$$\na\r\nb\rc\n$$\n"
	const source = "a\r\nb\rc"
	read := lineEndingsOf(t)
	for name, got := range map[string]string{
		"rendering": read(RenderingLineFeeds(markdown, true)),
		"body":      read(DisplayGrammarNow().LineFeeds(markdown)),
	} {
		if got != normalized {
			t.Errorf("%s normalizes %q to %q, want %q", name, markdown, got, normalized)
		}
	}
	doc, back, err := ParseWrittenAsReplacement(markdown)
	if err != nil {
		t.Fatalf("replace with %q: %v", markdown, err)
	}
	for name, tree := range map[string]*Node{
		"replacement": doc,
		"read-back":   back.Tree,
		"display":     DisplayRenderingGrammar(true).ReadForDisplay(markdown, DisplayVersion),
	} {
		if got := formulaSources(tree, "math_block"); !slices.Equal(got, []string{source}) {
			t.Errorf("%s reads formula sources %q, want %q", name, got, source)
		}
	}
	fragment, err := ParseFragment(markdown, true, NewWriteBudget())
	if err != nil {
		t.Fatal(err)
	}
	if got := formulaSources(fragment, "math_block"); !slices.Equal(got, []string{""}) {
		t.Errorf("a fragment's leading U+FEFF is content, but reads formulas %q, want only the empty formula its last fence opens", got)
	}
}
