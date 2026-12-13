package text

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// A body that writes the same party inside code and outside it names it: the occurrence outside
// carries no mark, which is what keeps it a delivering party (api.commentPartiesOf).
func TestExtractMarksEachOccurrenceOnItsOwn(t *testing.T) {
	body := "Run `dispatch://role/reviewer` and ask dispatch://role/reviewer about it."
	located := mustExtractAt(t, body, NewOrigins("https://dispatch.test"))
	if len(located) != 2 {
		t.Fatalf("read %#v, want both occurrences", located)
	}
	if !located[0].InCode || located[1].InCode {
		t.Errorf("read InCode=%t then %t, want true then false", located[0].InCode, located[1].InCode)
	}
}

// Code ranges are read once per body, however many references stand in them, and they run in
// order so a reference's offset can be looked up in them.
func TestCodeRangesAreOrderedAndDisjoint(t *testing.T) {
	body := "`a` and `b`\n\n```\nfenced `x`\n```\n\n    indented `y`\n\nlast `z`"
	ranges := mustCodeRanges(t, body)
	if len(ranges) != 5 {
		t.Fatalf("CodeRanges(%q) = %#v, want five", body, ranges)
	}
	for index, candidate := range ranges {
		if candidate.Start >= candidate.End {
			t.Errorf("range %d is empty: %#v", index, candidate)
		}
		if index > 0 && ranges[index-1].End > candidate.Start {
			t.Errorf("range %d starts inside range %d: %#v", index, index-1, ranges)
		}
	}
	// The fenced block's own backticks open no span: the block took them.
	if got := body[ranges[2].Start:ranges[2].End]; got != "```\nfenced `x`\n```\n" {
		t.Errorf("the fenced range is %q", got)
	}
	if got := body[ranges[3].Start:ranges[3].End]; !strings.HasPrefix(got, "    indented") {
		t.Errorf("the indented range is %q", got)
	}
}

// CodeRanges tells the fenced and the indented block from the three spans around them, and each
// span's opening backticks end where its content begins.
func TestCodeRangesTellABlockFromASpan(t *testing.T) {
	body := "`a` and `b`\n\n```\nfenced `x`\n```\n\n    indented `y`\n\nlast `z`"
	ranges := mustCodeRanges(t, body)
	if len(ranges) != 5 {
		t.Fatalf("CodeRanges(%q) = %#v, want five", body, ranges)
	}
	if got := []bool{ranges[0].Block, ranges[1].Block, ranges[2].Block, ranges[3].Block, ranges[4].Block}; !reflect.DeepEqual(got, []bool{false, false, true, true, false}) {
		t.Errorf("CodeRanges(%q) tells blocks %v, want the fenced and the indented block alone", body, got)
	}
	for _, span := range []CodeRange{ranges[0], ranges[1], ranges[4]} {
		if span.Opener != span.Start+1 {
			t.Errorf("CodeRanges(%q) places the span %#v with its opener ending at %d, want %d", body, span, span.Opener, span.Start+1)
		}
	}
}

// The Go reader's half of the shared code range table: in each body, whose inline raw HTML or
// autolinks decide where a code span opens, or which starts with a byte order mark the parser
// drops before the first line, CodeRanges reads the code its row lists, which is what the browser
// editor's parse draws as code there. The table is generated from `DISPATCH_CODE_RANGES` in
// `@legion/contracts`, which
// `packages/contracts/src/dispatch-code-ranges.test.ts` holds this file to, and the dashboard's
// codeRanges walks the same rows (code-ranges.test.ts); the table's doc comment says what each
// group of rows shows.
func TestCodeRangesMatchTheSharedCodeTable(t *testing.T) {
	raw, err := os.ReadFile("testdata/dispatch-code-ranges.json")
	if err != nil {
		t.Fatalf("read table: %v", err)
	}
	var rows []struct {
		Name string   `json:"name"`
		Body string   `json:"body"`
		Code []string `json:"code"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("parse table: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("the shared code range table is empty")
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			if got := codeTexts(t, row.Body); !reflect.DeepEqual(got, row.Code) {
				t.Errorf("CodeRanges(%q) reads the code %q; want %q", row.Body, got, row.Code)
			}
		})
	}
}

// codeTexts is the text of each code range CodeRanges reads in body, in order.
func codeTexts(t *testing.T, body string) []string {
	var texts []string
	for _, code := range mustCodeRanges(t, body) {
		texts = append(texts, body[code.Start:code.End])
	}
	return texts
}

// ReadSyntax reads a text behind a byte order mark as the text without it, each link three bytes
// on: the reference definition on the line behind the mark defines `[w]`, so `[w]` below it is a
// link. Behind two marks the line is a paragraph, which defines nothing, so `[w]` is text and the
// one link is the inline one, six bytes on. The dashboard's link reader reads no reference
// definition, so no shared table holds this text.
func TestReadSyntaxReadsLinksPastOneLeadingByteOrderMark(t *testing.T) {
	const body = "[w]: https://x\n\n[w] and [v](dispatch://CORE-1)"
	links := func(body string) []LinkRange {
		t.Helper()
		syntax, err := ReadSyntax(body)
		if err != nil {
			t.Fatalf("ReadSyntax(%q): %v", body, err)
		}
		return syntax.Links
	}
	moved := func(link LinkRange, by int) LinkRange {
		link.Open, link.Words, link.Close = link.Open+by, link.Words+by, link.Close+by
		if link.Address[0] >= 0 {
			link.Address = [2]int{link.Address[0] + by, link.Address[1] + by}
		}
		return link
	}
	plain := links(body)
	if len(plain) != 2 {
		t.Fatalf("ReadSyntax(%q) reads the links %+v, want the reference link and the inline link", body, plain)
	}
	want := []LinkRange{moved(plain[0], 3), moved(plain[1], 3)}
	if got := links("\ufeff" + body); !slices.Equal(got, want) {
		t.Errorf("ReadSyntax(%q) reads the links %+v, want %+v", "\ufeff"+body, got, want)
	}
	inline := moved(plain[1], 6)
	if got := links("\ufeff\ufeff" + body); !slices.Equal(got, []LinkRange{inline}) {
		t.Errorf("ReadSyntax(%q) reads the links %+v, want %+v alone", "\ufeff\ufeff"+body, got, inline)
	}
}

func TestReadSyntaxKeepsReferenceLinkPlaces(t *testing.T) {
	const body = "[w]: https://x\n\n[w] and [v](dispatch://CORE-1)"
	syntax, err := ReadSyntax(body)
	if err != nil {
		t.Fatal(err)
	}
	want := []LinkRange{
		{Open: 16, Words: 18, Close: 19, Address: [2]int{-1, -1}},
		{Open: 24, Words: 26, Close: 46, Address: [2]int{28, 45}},
	}
	if !slices.Equal(syntax.Links, want) {
		t.Fatalf("ReadSyntax(%q) reads %+v, want %+v", body, syntax.Links, want)
	}
}

// A body near the 1 MiB request cap of openers that close nowhere inside their paragraph, each
// kind's closer standing past a blank line, is read in one pass. The bound is generous for a
// loaded machine; a reader that searched again from every opener takes minutes on these bodies.
func TestCodeRangesReadUnclosedInlineHTMLInLinearTime(t *testing.T) {
	const size = 1 << 20
	for _, test := range []struct{ name, unit, tail string }{
		{"comments", "<!-- ", "\n\n-->"},
		{"processing instructions", "<? ", "\n\n?>"},
		{"CDATA sections", "<![CDATA[ ", "\n\n]]>"},
		{"declarations", "<!a ", "\n\nb>"},
		{"declarations on quoted lines", "> <!a\n", "\nb>"},
		{"open tags", "<a b='", "\n\n'>"},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := strings.Repeat(test.unit, size/len(test.unit)) + test.tail
			start := time.Now()
			mustCodeRanges(t, body)
			if elapsed := time.Since(start); elapsed > 3*time.Second {
				t.Errorf("CodeRanges() took %s on a %d-byte body; want one pass", elapsed, len(body))
			}
		})
	}
}

// mustCodeRanges is CodeRanges(body), failing t where the engine reads no syntax tree.
func mustCodeRanges(t testing.TB, body string) []CodeRange {
	t.Helper()
	ranges, err := CodeRanges(body)
	if err != nil {
		t.Fatalf("CodeRanges(%.80q): %v", body, err)
	}
	return ranges
}

// mustExtractAt is ExtractAt(body, origins), failing t where the engine reads no syntax tree.
func mustExtractAt(t testing.TB, body string, origins Origins) []Located {
	t.Helper()
	located, err := ExtractAt(body, origins)
	if err != nil {
		t.Fatalf("ExtractAt(%.80q): %v", body, err)
	}
	return located
}

// mustExtract is Extract(body, origins), failing t where the engine reads no syntax tree.
func mustExtract(t testing.TB, body string, origins Origins) []Ref {
	t.Helper()
	refs, err := Extract(body, origins)
	if err != nil {
		t.Fatalf("Extract(%.80q): %v", body, err)
	}
	return refs
}

// mustReferenceAt is ReferenceAt(body, offset) cut by body's own syntax, failing t where the
// engine reads none.
func mustReferenceAt(t testing.TB, body string, offset int) string {
	t.Helper()
	syntax, err := ReadSyntax(body)
	if err != nil {
		t.Fatalf("ReadSyntax(%.80q): %v", body, err)
	}
	return ReferenceAt(body, offset, syntax)
}
