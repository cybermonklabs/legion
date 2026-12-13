package pmdoc

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// compactRun is a backtick run of a writing that holds at least one generated fence byte and is
// four or more backticks long: kept as three backticks at at, its true length beside it.
type compactRun struct {
	at, length int
}

type compactRuns struct {
	runs    []compactRun
	byStart map[int]int
}

var compactRunsKey = parser.NewContextKey()

// compactWriting keeps every byte of written except the runs that touch a fence byte and are four
// or more long, which it writes as three backticks and records. Raw-only runs stay as they are.
func compactWriting(written []byte, fences []oracleFence) ([]byte, *compactRuns) {
	fenceByte := make([]bool, len(written))
	for _, fence := range fences {
		for _, at := range []int{fence.open, fence.close} {
			for i := at; i < at+fence.width; i++ {
				fenceByte[i] = true
			}
		}
	}
	table := &compactRuns{byStart: map[int]int{}}
	compact := make([]byte, 0, len(written))
	for i := 0; i < len(written); {
		if written[i] != '`' {
			compact = append(compact, written[i])
			i++
			continue
		}
		start, generated := i, false
		for i < len(written) && written[i] == '`' {
			generated = generated || fenceByte[i]
			i++
		}
		if !generated || i-start < 4 {
			compact = append(compact, written[start:i]...)
			continue
		}
		table.byStart[len(compact)] = len(table.runs)
		table.runs = append(table.runs, compactRun{at: len(compact), length: i - start})
		compact = append(compact, "```"...)
	}
	return compact, table
}

// width is the true width of the compact backtick run of width bytes starting at at: a recorded
// run read from its start or from its second byte, after an escaped first backtick.
func (t *compactRuns) width(at, width int) int {
	if t == nil {
		return width
	}
	if index, ok := t.byStart[at]; ok && width == 3 {
		return t.runs[index].length
	}
	if index, ok := t.byStart[at-1]; ok && width == 2 {
		return t.runs[index].length - 1
	}
	return width
}

// trueOffset maps a compact offset to the writing's, and reports false at a recorded run's third
// byte, the one offset that stands for many.
func (t *compactRuns) trueOffset(at int) (int, bool) {
	if t == nil {
		return at, true
	}
	extra := 0
	for _, run := range t.runs {
		switch {
		case at <= run.at:
			return at + extra, true
		case at == run.at+1:
			return at + extra, true
		case at == run.at+2:
			return 0, false
		}
		extra += run.length - 3
	}
	return at + extra, true
}

// compactCodeSpanParser is goldmark v1.8.6's code-span parser (parser/code_span.go) with the
// opener's width and each candidate closer's width read through compactRuns.
type compactCodeSpanParser struct{}

func (compactCodeSpanParser) Trigger() []byte { return []byte{'`'} }

func (compactCodeSpanParser) Parse(parent ast.Node, block gmtext.Reader, pc parser.Context) ast.Node {
	table, _ := pc.Get(compactRunsKey).(*compactRuns)
	line, startSegment := block.PeekLine()
	opener := 0
	for ; opener < len(line) && line[opener] == '`'; opener++ {
	}
	openerWidth := table.width(startSegment.Start, opener)
	block.Advance(opener)
	l, pos := block.Position()
	node := ast.NewCodeSpan()
	for {
		line, segment := block.PeekLine()
		if line == nil {
			block.SetPosition(l, pos)
			return ast.NewTextSegment(startSegment.WithStop(startSegment.Start + opener))
		}
		for i := 0; i < len(line); i++ {
			if line[i] != '`' {
				continue
			}
			oldi := i
			for ; i < len(line) && line[i] == '`'; i++ {
			}
			if table.width(segment.Start+oldi, i-oldi) == openerWidth && (i >= len(line) || line[i] != '`') {
				segment = segment.WithStop(segment.Start + oldi)
				if !segment.IsEmpty() {
					node.AppendChild(node, ast.NewRawTextSegment(segment))
				}
				block.Advance(i)
				goto end
			}
		}
		node.AppendChild(node, ast.NewRawTextSegment(segment))
		block.AdvanceLine()
	}
end:
	if !node.IsBlank(block.Source()) {
		segment := node.FirstChild().(*ast.Text).Segment
		shouldTrimmed := !segment.IsEmpty() && isSpaceOrNewlineByte(block.Source()[segment.Start])
		segment = node.LastChild().(*ast.Text).Segment
		shouldTrimmed = shouldTrimmed && !segment.IsEmpty() && isSpaceOrNewlineByte(block.Source()[segment.Stop-1])
		if shouldTrimmed {
			first := node.FirstChild().(*ast.Text)
			first.Segment = first.Segment.WithStart(first.Segment.Start + 1)
			last := node.LastChild().(*ast.Text)
			last.Segment = last.Segment.WithStop(last.Segment.Stop - 1)
		}
	}
	return node
}

func isSpaceOrNewlineByte(c byte) bool { return c == ' ' || c == '\n' }

// compactRunReader is inlineParserOptions with goldmark's code-span parser replaced by type.
func compactRunReader(rules delimiterRules) parser.Parser {
	codeSpanType := reflect.TypeOf(parser.NewCodeSpanParser())
	inline := inlineParsers(rules)
	for index, prioritized := range inline {
		if reflect.TypeOf(prioritized.Value) == codeSpanType {
			inline[index].Value = compactCodeSpanParser{}
		}
	}
	return parser.NewParser(
		parser.WithBlockParsers(
			util.Prioritized(elementBlockCounter{}, -1),
			util.Prioritized(lineRecordingParagraph{parser.NewParagraphParser()}, 1000),
		),
		parser.WithInlineParsers(inline...),
		parser.WithInlineParsers(util.Prioritized(elementInlineCounter{}, -1)),
		parser.WithInlineParsers(linkifyParsers()...),
	)
}

// sameTree compares a compact parse, its offsets mapped, with the native parse of the writing, node
// by node: kinds, child counts, text segments and line-break flags, link and image destinations,
// titles and references, and raw segments. It names the first difference.
func sameTree(native, compact ast.Node, table *compactRuns, nativeSource, compactSource []byte) string {
	if native.Kind() != compact.Kind() || native.ChildCount() != compact.ChildCount() {
		return fmt.Sprintf("%s(%d) against %s(%d)", native.Kind(), native.ChildCount(), compact.Kind(), compact.ChildCount())
	}
	segment := func(want, got gmtext.Segment) string {
		start, startOK := table.trueOffset(got.Start)
		stop, stopOK := table.trueOffset(got.Stop)
		if !startOK || !stopOK {
			return fmt.Sprintf("a segment boundary at a compact run's third byte: %v", got)
		}
		if start != want.Start || stop != want.Stop || got.Padding != want.Padding {
			return fmt.Sprintf("segment %v maps to %d-%d, native %v", got, start, stop, want)
		}
		return ""
	}
	switch want := native.(type) {
	case *ast.Text:
		got := compact.(*ast.Text)
		if want.SoftLineBreak() != got.SoftLineBreak() || want.HardLineBreak() != got.HardLineBreak() || want.IsRaw() != got.IsRaw() {
			return "text flags differ"
		}
		if difference := segment(want.Segment, got.Segment); difference != "" {
			return difference
		}
	case *ast.Link:
		got := compact.(*ast.Link)
		if string(want.Destination) != string(got.Destination) || string(want.Title) != string(got.Title) {
			return fmt.Sprintf("link destination/title native %q/%q, compact %q/%q", want.Destination, want.Title, got.Destination, got.Title)
		}
		if difference := referenceDifference(want.Reference, got.Reference); difference != "" {
			return "link " + difference
		}
	case *ast.Image:
		got := compact.(*ast.Image)
		if string(want.Destination) != string(got.Destination) || string(want.Title) != string(got.Title) {
			return fmt.Sprintf("image destination/title native %q/%q, compact %q/%q", want.Destination, want.Title, got.Destination, got.Title)
		}
		if difference := referenceDifference(want.Reference, got.Reference); difference != "" {
			return "image " + difference
		}
	case *ast.AutoLink:
		got := compact.(*ast.AutoLink)
		wantLabel, gotLabel := want.Label(nativeSource), got.Label(compactSource)
		at := cap(compactSource) - cap(gotLabel)
		mapped := gmtext.NewSegment(at, at+len(gotLabel))
		wantAt := cap(nativeSource) - cap(wantLabel)
		if difference := segment(gmtext.NewSegment(wantAt, wantAt+len(wantLabel)), mapped); difference != "" {
			return "autolink " + difference
		}
	case *ast.RawHTML:
		got := compact.(*ast.RawHTML)
		if want.Segments.Len() != got.Segments.Len() {
			return "raw HTML segment count differs"
		}
		for i := range want.Segments.Len() {
			if difference := segment(want.Segments.At(i), got.Segments.At(i)); difference != "" {
				return difference
			}
		}
	}
	for wantChild, gotChild := native.FirstChild(), compact.FirstChild(); wantChild != nil; wantChild, gotChild = wantChild.NextSibling(), gotChild.NextSibling() {
		if difference := sameTree(wantChild, gotChild, table, nativeSource, compactSource); difference != "" {
			return difference
		}
	}
	return ""
}

func referenceDifference(want, got *ast.ReferenceLink) string {
	if (want == nil) != (got == nil) {
		return fmt.Sprintf("reference native %v, compact %v", want, got)
	}
	if want != nil && (want.Type != got.Type || string(want.Value) != string(got.Value)) {
		return fmt.Sprintf("reference native %d %q, compact %d %q", want.Type, want.Value, got.Type, got.Value)
	}
	return ""
}

func compactParse(t *testing.T, rules delimiterRules, compact []byte, table *compactRuns) ast.Node {
	t.Helper()
	context := parser.NewContext()
	context.Set(compactRunsKey, table)
	root, err := parseSource(compactRunReader(rules), compact, context)
	if err != nil {
		t.Fatalf("compact parse: %v", err)
	}
	return root
}

func nativeParse(t *testing.T, rules delimiterRules, written []byte) ast.Node {
	t.Helper()
	root, err := parseSource(newInlineReader(rules).run, written, parser.NewContext())
	if err != nil {
		t.Fatalf("native parse: %v", err)
	}
	return root
}

// The three trees on which shortened fences changed a reader's depth, each written in full with its
// fence positions, read compactly by every reader variant, must give native goldmark's tree on the
// full writing.
func TestCompactRunsReadTheFailingTreesAsTheFullWriting(t *testing.T) {
	five := strings.Repeat("`", 5)
	cases := []struct {
		name, written string
		fences        []oracleFence
	}{
		{"alt-three-beside-five", "![a```b](x)**" + five + "p``q" + five + "**" + five + " ````x " + five,
			[]oracleFence{{13, 22, 5}, {29, 41, 5}}},
		{"alt-five-beside-cross-node-five", "![a`````b](x)**" + five + " `` " + five + "**``` `` ```",
			[]oracleFence{{15, 24, 5}, {31, 38, 3}}},
		{"escaped-backtick-beside-five", "![a```b](x)**\\`" + five + "p`q" + five + "**" + five + " ````x " + five,
			[]oracleFence{{15, 23, 5}, {30, 42, 5}}},
	}
	for _, test := range cases {
		written := []byte(test.written)
		compact, table := compactWriting(written, test.fences)
		if len(table.runs) == 0 {
			t.Fatalf("%s: nothing compressed", test.name)
		}
		for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
			if difference := sameTree(nativeParse(t, rules, written), compactParse(t, rules, compact, table), table, written, compact); difference != "" {
				t.Errorf("%s rules %d: %s; compact %q runs %v", test.name, rules, difference, compact, table.runs)
			}
		}
	}
}

// With nothing compressed, the replaced code-span parser gives every recorded sample writing the
// same tree as goldmark's own (copy drift). Over the located writings, compressing the runs that
// touch a fence gives the same tree as the full writing, no segment stops at a compressed run's
// third byte, and every reader variant agrees.
func TestCompactRunsReadTheRecordedWritingsAsTheFullWriting(t *testing.T) {
	counts := map[string]int{}
	for _, sample := range renderSamples(t) {
		encoded, err := sample.doc.JSON()
		if err != nil {
			t.Fatal(err)
		}
		doc, err := FromJSON(encoded)
		if err != nil {
			continue
		}
		doc = asWritten(doc)
		labels := definedFootnoteLabels(doc)
		for _, block := range doc.Children {
			if block.Type != "paragraph" || len(block.Children) == 0 {
				continue
			}
			for _, writing := range oracleWritings(block.Children, labels) {
				counts["writings"]++
				for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
					if difference := sameTree(nativeParse(t, rules, writing.written), compactParse(t, rules, writing.written, nil), nil, writing.written, writing.written); difference != "" {
						counts["copy_drift"]++
						t.Errorf("%s copy drift, rules %d: %s", sample.name, rules, difference)
					}
				}
				fences, located := oracleSpans(block.Children, writing.spelling, writing.written)
				if !located {
					counts["unlocated"]++
					continue
				}
				compact, table := compactWriting(writing.written, fences)
				if len(table.runs) == 0 {
					counts["nothing_compressed"]++
					continue
				}
				counts["compressed_writings"]++
				counts["compressed_runs"] += len(table.runs)
				counts["full_bytes"] += len(writing.written)
				counts["compact_bytes"] += len(compact)
				for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
					if difference := sameTree(nativeParse(t, rules, writing.written), compactParse(t, rules, compact, table), table, writing.written, compact); difference != "" {
						counts["tree_differences"]++
						t.Errorf("%s rules %d: %s; writing %.700q; compact %.700q; runs %v", sample.name, rules, difference, writing.written, compact, table.runs)
					}
				}
			}
		}
	}
	recorded, _ := json.Marshal(counts)
	fmt.Println("COMPACT_RUN_COUNTS=" + string(recorded))
}
