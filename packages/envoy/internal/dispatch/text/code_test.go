package text

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cputest"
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

// codeRangesGrowth is the most times the thread CPU time of a read may grow where its body grows
// four times: about 4 for one pass over the body, and about 16 for a search again from every
// opener.
const codeRangesGrowth = 7.6

// codeRangesControlSize is the size of the body the control reads again from each opener on:
// small enough that its reads, one for each opener, take seconds, and large enough that each
// read's fixed cost does not hide the growth of its work.
const codeRangesControlSize = 4 << 10

// A body near the 1 MiB request cap of openers that close nowhere inside their paragraph, each
// kind's closer standing past a blank line, is read in one pass: from a quarter of the body to the
// whole, the thread CPU time of the read grows at most codeRangesGrowth times, where a reader that
// searched again from every opener would grow about 16 times. The control is such a reader, a read
// of a smaller body again from each of its openers on, and the verdict must fail it.
//
// The verdict is the growth, not a bound on the time: the read runs in the engine, and its time is
// the speed of the runner and the load beside it, on which any bound fails a correct reader once
// the runner is slow enough. Check c-engine-limits holds the read's absolute cost, in its part
// (6): the server's CPU time per request on the routes that read a body.
func TestCodeRangesReadUnclosedInlineHTMLInLinearTime(t *testing.T) {
	const size = 1 << 20
	type row struct{ name, unit, tail string }
	// The control reads open tags: each of their units starts with its opener, and their read
	// costs far more a byte than the first four rows', so the work of the control's reads, and not
	// each read's fixed cost, decides its growth.
	control := row{"open tags", "<a b='", "\n\n'>"}
	rows := []row{
		{"comments", "<!-- ", "\n\n-->"},
		{"processing instructions", "<? ", "\n\n?>"},
		{"CDATA sections", "<![CDATA[ ", "\n\n]]>"},
		{"declarations", "<!a ", "\n\nb>"},
		{"declarations on quoted lines", "> <!a\n", "\nb>"},
		control,
	}
	bodyOf := func(test row, bytes int) string {
		return strings.Repeat(test.unit, bytes/len(test.unit)) + test.tail
	}
	for _, test := range rows {
		t.Run(test.name, func(t *testing.T) {
			whole := bodyOf(test, size)
			read := func(body string) { mustCodeRanges(t, body) }
			growth, quarterCPU, wholeCPU := codeRangesGrowthOf(t, read, bodyOf(test, size/4), whole)
			if growth > codeRangesGrowth {
				t.Errorf("CodeRanges() took %v of thread CPU on a %d-byte body, %.2f times its %v on a quarter of it; want at most %.1f times, one pass",
					wholeCPU, len(whole), growth, quarterCPU, codeRangesGrowth)
			}
		})
	}
	t.Run("a reader that reads again from every opener", func(t *testing.T) {
		fromEveryOpener := func(body string) {
			for start := 0; start < len(body)-len(control.tail); start += len(control.unit) {
				mustCodeRanges(t, body[start:])
			}
		}
		growth, quarterCPU, wholeCPU := codeRangesGrowthOf(t, fromEveryOpener,
			bodyOf(control, codeRangesControlSize/4), bodyOf(control, codeRangesControlSize))
		if growth <= codeRangesGrowth {
			t.Errorf("CodeRanges() of %s from each opener on took %v of thread CPU, %.2f times its %v on a quarter of the body; want more than %.1f times, or the verdict passes a reader that searches again from every opener",
				control.name, wholeCPU, growth, quarterCPU, codeRangesGrowth)
		}
	})
}

// codeRangesGrowthOf is how many times the thread CPU time of read grows from small to large, and
// the two times, each one reading of cputest.MeasureThread: the engine reads on the thread of its
// caller, so neither a wait for a core nor the work of another goroutine is in it. A first read of
// small, unmeasured, starts the engine and compiles its code, which a first reading would count.
func codeRangesGrowthOf(t *testing.T, read func(body string), small, large string) (growth float64, smallCPU, largeCPU time.Duration) {
	t.Helper()
	read(small)
	cpu := func(body string) time.Duration {
		return cputest.MeasureThread(func(runs int) func() {
			return func() {
				for range runs {
					read(body)
				}
			}
		})
	}
	smallCPU, largeCPU = cpu(small), cpu(large)
	growth = float64(largeCPU) / float64(smallCPU)
	t.Logf("thread CPU: %d bytes %v, %d bytes %v: %.2f times", len(small), smallCPU, len(large), largeCPU, growth)
	return growth, smallCPU, largeCPU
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
