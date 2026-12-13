package pmdoc

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
)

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
	table := &compactRuns{}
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
		table.runs = append(table.runs, compactRun{at: len(compact), length: i - start})
		compact = append(compact, "```"...)
	}
	return compact, table
}

// compactRunReader is inlineParserOptions with goldmark's code-span parser replaced by type.
func compactRunReader(rules delimiterRules) parser.Parser {
	return compactInlineReader(rules).run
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
// same tree as goldmark's own (copy drift).
func TestCompactCodeSpanCopyReadsAsGoldmark(t *testing.T) {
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
			}
		}
	}
	recorded, _ := json.Marshal(counts)
	fmt.Println("COMPACT_RUN_COUNTS=" + string(recorded))
}
