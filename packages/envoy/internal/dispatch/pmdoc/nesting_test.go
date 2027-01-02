package pmdoc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/yuin/goldmark/ast"
	gmtext "github.com/yuin/goldmark/text"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/stacktest"
)

const (
	expectedMaxNesting         = 100
	expectedMaxInlineNesting   = 100
	expectedMaxTreeDepth       = 1_000
	expectedMaxNodeAttrNesting = 100
	expectedMaxMarkAttrNesting = 99

	expectedMaxTypedNesting = 32
)

func TestParseRefusesMarkdownNestedPastTheBound(t *testing.T) {
	t.Parallel()
	parsers := blockMarkdownReaders()
	onOneLine := func(open string) func(int) string {
		return func(levels int) string { return strings.Repeat(open, levels) + "a" }
	}
	onePerLine := func(level func(int) string) func(int) string {
		return func(levels int) string {
			lines := make([]string, 0, levels)
			for depth := 1; depth <= levels; depth++ {
				lines = append(lines, level(depth))
			}
			return strings.Join(lines, "\n")
		}
	}
	firstLine := func(int) int { return 1 }
	lastLine := func(levels int) int { return levels }
	for _, test := range []struct {
		name     string
		markdown func(levels int) string
		blocks   int
		line     func(levels int) int
	}{
		{name: "quotes", markdown: onOneLine("> "), blocks: 1, line: firstLine},
		{name: "bare quotes", markdown: onOneLine(">"), blocks: 1, line: firstLine},
		{name: "lists", markdown: onOneLine("- "), blocks: 2, line: firstLine},
		{name: "callouts inside quotes", markdown: func(levels int) string {
			quotes := strings.Repeat("> ", levels-expectedMaxTypedNesting)
			return quotes + strings.ReplaceAll(nestedCallouts(expectedMaxTypedNesting), "\n", "\n"+quotes)
		}, blocks: 1, line: func(int) int { return expectedMaxTypedNesting }},
		{name: "quotes one per line", markdown: onePerLine(func(depth int) string {
			return strings.Repeat("> ", depth) + "a"
		}), blocks: 1, line: lastLine},
		{name: "lists one per line", markdown: onePerLine(func(depth int) string {
			return strings.Repeat("  ", depth-1) + "- a"
		}), blocks: 2, line: lastLine},
	} {
		t.Run(test.name, func(t *testing.T) {
			levels := expectedMaxNesting / test.blocks
			deepest, over := test.markdown(levels), test.markdown(levels+1)
			refusal := fmt.Sprintf("line %d opens a block inside %d blocks", test.line(levels+1), expectedMaxNesting)
			for _, reader := range parsers {
				t.Run(reader.name, func(t *testing.T) {
					if _, err := reader.parse(deepest); err != nil {
						t.Fatalf("%d nested blocks: %v, want them read", expectedMaxNesting, err)
					}
					_, err := reader.parse(over)
					if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
						t.Fatalf("%d nested blocks: %v, want ErrSchema saying %q", expectedMaxNesting+test.blocks, err, refusal)
					}
				})
			}
		})
	}
}

func TestParseReadsWhatOpensNoBlockPastTheBound(t *testing.T) {
	t.Parallel()
	deepest := strings.Repeat("> ", expectedMaxNesting)
	for _, test := range []struct {
		markdown string
		blocks   int
	}{
		{markdown: deepest + "a\n- b", blocks: 2},
		{markdown: deepest + "a\n\n- b", blocks: 2},
		{markdown: deepest + "a\n# b", blocks: 2},
		{markdown: deepest + "-x", blocks: 1},
		{markdown: deepest + "1x", blocks: 1},
		{markdown: deepest + "[link](https://example.com)", blocks: 1},
		{markdown: deepest + ":smile:", blocks: 1},
		{markdown: deepest + "a\n" + deepest + "-x", blocks: 1},
	} {
		for _, reader := range blockMarkdownReaders() {
			doc, err := reader.parse(test.markdown)
			if err != nil {
				t.Fatalf("%s of %q after %d nested quotes: %v, want it read", reader.name, test.markdown[len(deepest):], expectedMaxNesting, err)
			}
			if len(doc.Children) != test.blocks {
				t.Fatalf("%s of %q after %d nested quotes read as %d blocks at the document's level, want %d", reader.name, test.markdown[len(deepest):], expectedMaxNesting, len(doc.Children), test.blocks)
			}
		}
	}
}

func TestParseRefusesAListWithNoRoomForItsItem(t *testing.T) {
	t.Parallel()
	quotes := func(depth int) string { return strings.Repeat("> ", depth) }
	for _, test := range []struct {
		name     string
		markdown func(depth int) string
	}{
		{name: "next item", markdown: func(depth int) string { return quotes(depth) + "- a\n" + quotes(depth) + "- b\n" }},
		{name: "continued item", markdown: func(depth int) string { return quotes(depth) + "- a\n" + quotes(depth) + "  b\n" }},
		{name: "ordered list", markdown: func(depth int) string { return quotes(depth) + "1. a\n" + quotes(depth) + "2. b\n" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, reader := range blockMarkdownReaders() {
				t.Run(reader.name, func(t *testing.T) {
					if _, err := reader.parse(test.markdown(expectedMaxNesting - 2)); err != nil {
						t.Fatalf("a list and its item inside %d quotes: %v, want them read", expectedMaxNesting-2, err)
					}
					_, err := reader.parse(test.markdown(expectedMaxNesting - 1))
					refusal := fmt.Sprintf("line 1 opens a block inside %d blocks", expectedMaxNesting)
					if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
						t.Fatalf("a list and its item inside %d quotes: %v, want ErrSchema saying %q", expectedMaxNesting-1, err, refusal)
					}
				})
			}
		})
	}
}

func TestParseRefusesAnUnsupportedDirectiveInTheDeepestQuoteForWhatItIs(t *testing.T) {
	t.Parallel()
	deepest := strings.Repeat("> ", expectedMaxNesting)
	for _, test := range []struct{ directive, reason string }{
		{directive: ":::bogus", reason: malformedDirectiveReason},
		{directive: "::leaf", reason: "leaf directives (::name) are not supported"},
		{directive: ":text{a}", reason: "text directives (:name{...}) are not supported"},
	} {
		for _, reader := range blockMarkdownReaders() {
			_, err := reader.parse(deepest + test.directive)
			if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), test.reason) {
				t.Errorf("%s of %q in the %dth quote: %v, want ErrSchema saying %q", reader.name, test.directive, expectedMaxNesting, err, test.reason)
			}
		}
	}
}

func TestInlineReadBackRefusesDefinitionsNestedPastTheBound(t *testing.T) {
	t.Parallel()
	definitions := func(depth int) string { return "a\n\n" + strings.Repeat("[^a]: ", depth) + "x" }
	if _, _, err := parseInlineWithDefinitions(definitions(expectedMaxNesting), []string{"a"}, inlineMarkdown); err != nil {
		t.Fatalf("a run before %d nested definitions: %v, want it read", expectedMaxNesting, err)
	}
	_, _, err := parseInlineWithDefinitions(definitions(expectedMaxNesting+1), []string{"a"}, inlineMarkdown)
	refusal := fmt.Sprintf("line 3 opens a block inside %d blocks", expectedMaxNesting)
	if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("a run before %d nested definitions: %v, want ErrSchema saying %q", expectedMaxNesting+1, err, refusal)
	}
}

type callerReader struct {
	name  string
	parse func(string) (*Node, error)
}

func blockMarkdownReaders() []callerReader {
	return []callerReader{
		{name: "document", parse: Parse},
		{name: "upload", parse: func(markdown string) (*Node, error) { return ParseForWrite(markdown, nil) }},
		{name: "fragment", parse: func(markdown string) (*Node, error) {
			return ParseFragmentHolding(markdown, true, NewWriteBudget(), nil)
		}},
	}
}

func TestParseRefusesInlineMarksNestedPastTheBound(t *testing.T) {
	t.Parallel()
	nested := func(marks int) string { return strings.Repeat("**", marks) + "x" + strings.Repeat("**", marks) }
	imageInLink := func(marks int) string { return "[![" + nested(marks) + "](u)](v)" }
	for _, reader := range inlineMarkReaders() {
		t.Run(reader.name, func(t *testing.T) {
			for _, markdown := range []string{nested(expectedMaxInlineNesting), imageInLink(expectedMaxInlineNesting - 2)} {
				if _, err := reader.parse(markdown); err != nil {
					t.Fatalf("%.40q…, nested %d marks deep: %v, want it read", markdown, expectedMaxInlineNesting, err)
				}
			}
			for _, test := range []struct {
				markdown string
				line     int
			}{
				{markdown: nested(expectedMaxInlineNesting + 1), line: 1},
				{markdown: imageInLink(expectedMaxInlineNesting - 1), line: 1},
				{markdown: imageInLink(expectedMaxInlineNesting), line: 1},
				{markdown: "a\n\n" + imageInLink(10_000), line: 3},
				{markdown: imageInLink(10_000) + "\n\n" + nested(expectedMaxInlineNesting+1), line: 1},
				{markdown: nested(expectedMaxInlineNesting+1) + "\n\n" + imageInLink(10_000), line: 1},
				{markdown: nested(expectedMaxInlineNesting+1) + "\n\n[^a]: " + imageInLink(10_000), line: 1},
				{markdown: imageInLink(10_000) + "\n\n[^a]: " + imageInLink(10_000), line: 1},
			} {
				_, err := reader.parse(test.markdown)
				if want := fmt.Sprintf("line %d starts text nested inside more than 100 inline marks", test.line); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), want) {
					t.Errorf("%.40q…: %v, want ErrSchema saying %q", test.markdown, err, want)
				}
			}
		})
	}
}

func TestInlineMarksNestNoDeeperThanTheBoundUnderASmallStack(t *testing.T) {
	t.Parallel()
	stacktest.Under(t, 16<<20, func(t *testing.T) {
		run := strings.Repeat("*", 2_000_000)
		for _, shape := range []struct{ name, markdown string }{
			{name: "paragraph", markdown: run + "x" + run},
			{name: "table cell", markdown: "| a |\n| --- |\n| `x\\| " + run + "x" + run + " |\n"},
			{name: "image in a link", markdown: "[![" + run + "x" + run + "](u)](v)"},
		} {
			for _, reader := range inlineMarkReaders() {
				t.Run(shape.name+"/"+reader.name, func(t *testing.T) {
					if _, err := reader.parse(shape.markdown); !errors.Is(err, ErrSchema) {
						t.Fatalf("a million nested inline marks: %v, want ErrSchema", err)
					}
				})
			}
		}
	})
}

func TestOrdinaryNestedInlineMarksReadAndRenderUnchanged(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		"**strong *and emphasis*, ~~struck~~ and `code`**\n",
		"[**a *b***](https://example.com)\n",
		"> **strong *and emphasis* and ~~struck~~**\n",
	} {
		doc, err := Parse(markdown)
		if err != nil {
			t.Fatalf("read %q: %v", markdown, err)
		}
		written, err := Render(doc)
		if err != nil {
			t.Fatalf("write %q: %v", markdown, err)
		}
		if written != markdown {
			t.Fatalf("%q wrote back as %q", markdown, written)
		}
	}
}

func TestARunOfBracketsTheirClosersTurnBackIntoTextIsOneText(t *testing.T) {
	t.Parallel()
	source := []byte(strings.Repeat("[", 15_000) + strings.Repeat("]", 15_000))
	pc, _ := blockReader.readContext(false, NewWriteBudget(), 0)
	root := readSource(blockReader.md.Parser(), source, pc)
	paragraph := root.FirstChild()
	if paragraph == nil || paragraph.Kind() != ast.KindParagraph || paragraph.NextSibling() != nil {
		t.Fatalf("the run read as %v, want one paragraph", root.FirstChild())
	}
	run, isText := paragraph.FirstChild().(*ast.Text)
	last, lastIsText := paragraph.LastChild().(*ast.Text)
	if count := paragraph.ChildCount(); count != 2 || !isText || !lastIsText ||
		run.Segment.Start != 0 || run.Segment.Stop != last.Segment.Start || last.Segment.Stop != len(source) {
		t.Fatalf("the run's paragraph holds %d inline nodes, want a text of every character but the last `]` and the line's last text", count)
	}
}

func inlineMarkReaders() []callerReader {
	return append(blockMarkdownReaders(), callerReader{name: "inline", parse: func(markdown string) (*Node, error) {
		_, err := ParseInline(markdown, NewWriteBudget())
		return nil, err
	}})
}

func nestedCallouts(depth int) string {
	var markdown strings.Builder
	for level := depth; level >= 1; level-- {
		markdown.WriteString(strings.Repeat(":", level+2) + `callout{kind="note" title="T"}` + "\n")
	}
	markdown.WriteString("a\n")
	for level := 1; level <= depth; level++ {
		markdown.WriteString(strings.Repeat(":", level+2) + "\n")
	}
	return markdown.String()
}

const (
	quoteGrowthStep  = 16
	quoteGrowthSlack = 3
)

// TestALineSeekersValueIsGoldmarks compares every value of a block's lines. The lines leave out
// what a quote writes before them, and one holds the columns that its tab has left.
func TestALineSeekersValueIsGoldmarks(t *testing.T) {
	t.Parallel()
	source := []byte("ab\n> cd\n>\tef\ngh")
	lines := gmtext.NewSegments()
	lines.AppendAll([]gmtext.Segment{
		gmtext.NewSegment(0, 3), gmtext.NewSegment(5, 8), gmtext.NewSegmentPadding(10, 13, 2), gmtext.NewSegment(13, 15),
	})
	goldmarks := gmtext.NewBlockReader(source, lines)
	ours := lineSeeker{Reader: goldmarks, lines: lines}
	for start := range source {
		for stop := start; stop <= len(source); stop++ {
			segment := gmtext.NewSegment(start, stop)
			if want, got := goldmarks.Value(segment), ours.Value(segment); !bytes.Equal(want, got) {
				t.Errorf("the value from %d to %d is %q, and goldmark's is %q", start, stop, got, want)
			}
		}
	}
}

func TestParseRefusesAMebibyteOfQuotesInBoundedTime(t *testing.T) {
	t.Parallel()
	const full = 1 << 20
	small := full / quoteGrowthStep
	for _, size := range []int{small, full} {
		if _, err := Parse(strings.Repeat(">", size)); !errors.Is(err, ErrSchema) {
			t.Fatalf("%d bytes of `>`: %v, want ErrSchema", size, err)
		}
	}
	if err := countedBuildReady(t); err != nil {
		t.Fatal(err)
	}
	leaf := quoteRefusalShapes()[0]
	var samples [2]countedSample
	for i, size := range leaf.sizes {
		samples[i] = readCountedLeafSample(t, t.Name(), leaf, size, nil)
	}
	before, after := samples[0], samples[1]
	if failure, projection := countedWrapFailure(leaf.name, before, small, "byte", quoteGrowthStep, ""); failure != "" {
		t.Fatal(failure)
	} else {
		t.Log(projection)
	}
	if before.operation == 0 || after.operation < before.operation {
		t.Fatalf("refusal statement counts are missing or decreasing: %d then %d", before.operation, after.operation)
	}
	for _, work := range []struct {
		name          string
		before, after uint64
	}{
		{"parser statements", before.operation, after.operation},
		{"allocated bytes", before.countedBytes, after.countedBytes},
		{"search bytes", before.searchedBytes, after.searchedBytes},
		{"scan bytes", before.scanBytes, after.scanBytes},
		{"standard-library search bytes", before.stdBytes, after.stdBytes},
		{"standard-library statements", before.stdStatements, after.stdStatements},
		{"bytes moved", before.moved, after.moved},
		{"bytes compared", before.compared, after.compared},
		{"bytes cleared", before.cleared, after.cleared},
		{"map steps", before.mapSteps, after.mapSteps},
		{"map hashed bytes", before.mapHashed, after.mapHashed},
	} {
		if work.before == 0 && work.after == 0 {
			continue
		}
		growth := float64(work.after) / float64(work.before)
		t.Logf("refusing %d then %d bytes of `>` counted %d then %d %s: %.2f times the work for %d times the bytes",
			small, full, work.before, work.after, work.name, growth, quoteGrowthStep)
		if work.before == 0 || growth > quoteGrowthStep*quoteGrowthSlack {
			t.Errorf("%s grew %.2f times, want at most %d", work.name, growth, quoteGrowthStep*quoteGrowthSlack)
		}
	}
	if before.spawned != 0 || after.spawned != 0 {
		t.Fatalf("refusals started %d and %d unmeasured goroutines", before.spawned, after.spawned)
	}
}

func quoteRefusalShapes() []countedShape {
	leaf := linearShape("quotes", "Parse", "byte")
	leaf.sizes = [2]int{(1 << 20) / quoteGrowthStep, 1 << 20}
	leaf.prepare = func(t *testing.T, size int) (int, int, func() countedResult) {
		markdown := strings.Repeat(">", size)
		return size, len(markdown), func() countedResult {
			if _, err := Parse(markdown); !errors.Is(err, ErrSchema) {
				t.Fatalf("%d bytes of `>`: %v, want ErrSchema", size, err)
			}
			return countedResult{text: "ErrSchema"}
		}
	}
	return []countedShape{leaf}
}

func TestNestedEmphasisAndStrongAreReadAtTheBoundAndRefusedOnePastIt(t *testing.T) {
	t.Parallel()
	for _, reader := range inlineMarkReaders() {
		t.Run(reader.name, func(t *testing.T) {
			for _, marker := range []string{"*", "**"} {
				if _, err := reader.parse(nestedEmphasis(marker, expectedMaxInlineNesting)); err != nil {
					t.Errorf("%q nested %d deep: %v, want it read", marker, expectedMaxInlineNesting, err)
				}
				if _, err := reader.parse(nestedEmphasis(marker, expectedMaxInlineNesting+1)); !refusedForInlineNesting(err) {
					t.Errorf("%q nested %d deep: %v, want ErrSchema saying %q", marker, expectedMaxInlineNesting+1, err, inlineNestingRefusal)
				}
			}
		})
	}
}

func nestedEmphasis(marker string, depth int) string {
	return strings.Repeat(marker+"a ", depth) + "b" + strings.Repeat(" c"+marker, depth)
}

var inlineNestingRefusal = fmt.Sprintf("line 1 starts text nested inside more than %d inline marks", expectedMaxInlineNesting)

func refusedForInlineNesting(err error) bool {
	return errors.Is(err, ErrSchema) && strings.Contains(err.Error(), inlineNestingRefusal)
}

const openAnchor = `<span data-proof="comment" data-id="c1" data-by="user:alice">`

func openAnchors(count int) string {
	kinds := []string{
		openAnchor,
		`<span data-proof="suggestion" data-id="s1" data-by="user:alice" data-kind="replace">`,
		`<span data-dispatch="ask" data-id="a1" data-by="user:alice">`,
	}
	var markdown strings.Builder
	for index := range count {
		markdown.WriteString(kinds[index%len(kinds)])
	}
	return markdown.String()
}

type openMarksShape struct {
	name     string
	nested   int
	markdown func(marks int) string
	text     string
}

func openMarksShapes() []openMarksShape {
	const nested = 60
	strong := func(content string) string {
		return strings.Repeat("**", nested) + content + strings.Repeat("**", nested)
	}
	return []openMarksShape{
		{name: "anchors side by side", text: "a b", markdown: func(marks int) string { return "a " + openAnchors(marks) + "b" }},
		{name: "anchors inside strong marks", nested: nested, text: "b", markdown: func(marks int) string { return strong(openAnchors(marks-nested) + "b") }},
		{name: "strong marks inside anchors", nested: nested, text: "a b", markdown: func(marks int) string { return "a " + openAnchors(marks-nested) + strong("b") }},
		{name: "an anchor closed only inside a strong mark", nested: 1, text: "a bcd", markdown: func(marks int) string {
			const before = expectedMaxInlineNesting - 1
			return "a " + openAnchors(before) + "**b</span>c**" + openAnchors(marks-before) + "d"
		}},
		{name: "an autolink inside anchors", text: "a https://a.example", markdown: func(marks int) string {
			return "a " + openAnchors(marks-1) + "<https://a.example>"
		}},
		{name: "a bare address inside anchors", text: "a https://a.example", markdown: func(marks int) string {
			return "a" + openAnchors(marks-1) + " https://a.example"
		}},
	}
}

func TestOpenMarksShapesNestAsDeepAsTheySay(t *testing.T) {
	t.Parallel()
	for _, shape := range openMarksShapes() {
		pc, _ := blockReader.readContext(false, NewWriteBudget(), 0)
		paragraph := readSource(blockReader.md.Parser(), []byte(shape.markdown(expectedMaxInlineNesting+1)), pc).FirstChild()
		deepest := 0
		for child := paragraph.FirstChild(); child != nil; child = child.NextSibling() {
			deepest = max(deepest, markNesting(child, nil))
		}
		if deepest != shape.nested {
			t.Errorf("%s: the text nests inside %d inline nodes, want %d", shape.name, deepest, shape.nested)
		}
	}
}

func openMarkReaders() []callerReader {
	bounded := slices.DeleteFunc(inlineMarkReaders(), func(reader callerReader) bool { return reader.name == "document" })
	return append(bounded,
		callerReader{name: "table row", parse: func(markdown string) (*Node, error) {
			_, read, err := parseTableRows("| "+markdown+" |", 1, nil, NewWriteBudget())
			if err == nil && !read {
				err = errors.New("the markdown is no table row")
			}
			return nil, err
		}},
	)
}

func fieldReaders() []callerReader {
	return []callerReader{
		{name: "source starts", parse: func(markdown string) (*Node, error) {
			doc, _, err := ParseWithSourceStarts(markdown)
			return doc, err
		}},
		{name: "field", parse: ParseField},
		{name: "field rendering", parse: ParseFieldRendering},
	}
}

func displayReaders() []callerReader {
	var readers []callerReader
	for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody, DisplayAnswer} {
		readers = append(readers, callerReader{name: fmt.Sprintf("display mode %d", mode), parse: func(markdown string) (*Node, error) {
			doc := ReadForDisplay(markdown, mode)
			return doc, doc.Validate()
		}})
	}
	return readers
}

func TestMarksOpenAtOnePlaceAreReadAtTheBoundAndRefusedOnePastIt(t *testing.T) {
	t.Parallel()
	for _, shape := range openMarksShapes() {
		for _, reader := range openMarkReaders() {
			t.Run(shape.name+"/"+reader.name, func(t *testing.T) {
				if _, err := reader.parse(shape.markdown(expectedMaxInlineNesting)); err != nil {
					t.Errorf("%d marks open at one place: %v, want them read", expectedMaxInlineNesting, err)
				}
				if _, err := reader.parse(shape.markdown(expectedMaxInlineNesting + 1)); !refusedForInlineNesting(err) {
					t.Errorf("%d marks open at one place: %v, want ErrSchema saying %q", expectedMaxInlineNesting+1, err, inlineNestingRefusal)
				}
			})
		}
	}
	_, err := ParseForWrite("a\n\nb "+openAnchors(expectedMaxInlineNesting+1)+"c", nil)
	if want := "line 3 starts text nested inside more than 100 inline marks"; !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), want) {
		t.Errorf("%d marks open in the second paragraph: %v, want ErrSchema saying %q", expectedMaxInlineNesting+1, err, want)
	}
}

func TestAFieldIsReadBehindAByteOrderMarkAndRefusesMarksNestedPastTheBound(t *testing.T) {
	t.Parallel()
	for _, reader := range []callerReader{{name: "field", parse: ParseField}, {name: "field rendering", parse: ParseFieldRendering}} {
		t.Run(reader.name, func(t *testing.T) {
			if _, err := reader.parse(nestedEmphasis("**", expectedMaxInlineNesting+1)); !refusedForInlineNesting(err) {
				t.Errorf("%d nested marks: %v, want ErrSchema saying %q", expectedMaxInlineNesting+1, err, inlineNestingRefusal)
			}
			doc, err := reader.parse("\ufeff# a")
			if err != nil {
				t.Fatalf("a heading behind a byte-order mark: %v, want it read", err)
			}
			if doc.Children[0].Type != "heading" {
				t.Errorf("a heading behind a byte-order mark reads as a %s", doc.Children[0].Type)
			}
		})
	}
}

func textsByPlace(node *Node, place string) []string {
	place += node.Type
	if len(node.Children) > 0 && !isBlockNodeType(node.Children[0].Type) {
		return []string{place + ": " + TextContent(node)}
	}
	texts := []string{place}
	for _, child := range node.Children {
		texts = append(texts, textsByPlace(child, place+"/")...)
	}
	return texts
}

func TestATextWithMoreMarksOpenThanTheBoundIsReadAsWrittenWhereItStands(t *testing.T) {
	t.Parallel()
	places := []struct{ name, block string }{
		{name: "paragraph", block: "%s"},
		{name: "heading", block: "## %s"},
		{name: "list item", block: "- one\n- %s\n- three"},
		{name: "task", block: "- [ ] one\n- [x] %s"},
		{name: "quote", block: "> one\n>\n> %s"},
		{name: "table cell", block: "| one | %s |\n| --- | --- |\n| two | three |"},
		{name: "typed block", block: ":::callout{}\none\n\n%s\n:::"},
		{name: "footnote", block: "one[^n]\n\n[^n]: %s"},
	}
	for _, reader := range append(fieldReaders(), displayReaders()...) {
		for _, place := range places {
			t.Run(reader.name+"/"+place.name, func(t *testing.T) {
				for _, shape := range openMarksShapes() {
					read := func(written string) *Node {
						doc, err := reader.parse(fmt.Sprintf(place.block, written) + "\n\n**after**\n")
						if err != nil {
							t.Fatalf("%s: %v, want it read", shape.name, err)
						}
						return doc
					}
					past := shape.markdown(expectedMaxInlineNesting + 1)
					want, held := textsByPlace(read(shape.markdown(expectedMaxInlineNesting)), ""), 0
					for index, text := range want {
						if at, ok := strings.CutSuffix(text, ": "+shape.text); ok {
							want[index], held = at+": "+past, held+1
						}
					}
					if held != 1 {
						t.Fatalf("%s at the bound: %d texts read %q in %q, want one", shape.name, held, shape.text, want)
					}
					doc := read(past)
					if got := textsByPlace(doc, ""); !slices.Equal(got, want) {
						t.Errorf("%s past the bound reads as\n%q\nwant\n%q", shape.name, got, want)
					}
					Walk(doc, func(node *Node) bool {
						if node.Type == "text" && len(node.Marks) != 0 && node.Text != "after" {
							t.Errorf("%s past the bound: the text %q has %d marks, want none", shape.name, node.Text, len(node.Marks))
						}
						if node.Type == "text" && node.Text == "after" && !HasMark(node, "strong") {
							t.Errorf("%s past the bound: the block after it lost its formatting", shape.name)
						}
						return true
					})
				}
			})
		}
	}
}

func TestATextWithMoreMarksOnItsPiecesThanTheLimitIsReadAsWritten(t *testing.T) {
	t.Parallel()
	const marks, spans = expectedMaxInlineNesting - 1, 256
	for _, test := range []struct {
		name  string
		most  int
		block func(units int) string
	}{
		{name: "marks past the fifth on each piece", most: MaxDocumentElements / crowdedUnitWeight(marks), block: func(units int) string { return crowdedPieces(marks, units) }},
		{name: "a span's long attribute on each piece", most: spans / 2, block: func(units int) string {
			return `a <span data-proof="comment" data-id="` + strings.Repeat("i", MaxDisplayLinkBytes/spans) + `">` + strings.Repeat("x*y*", units)
		}},
	} {
		for _, reader := range append(fieldReaders(), displayReaders()...) {
			t.Run(test.name+"/"+reader.name, func(t *testing.T) {
				read := func(text string) *Node {
					doc, err := reader.parse("**before**\n\n- **one**\n- " + text + "\n- **three**\n\n**after**\n")
					if err != nil {
						t.Fatal(err)
					}
					return doc
				}
				for units, shown := range map[int]string{test.most: "a " + strings.Repeat("xy", test.most), test.most + 1: test.block(test.most + 1)} {
					want := textsByPlace(read("w"), "")
					for index, text := range want {
						if at, ok := strings.CutSuffix(text, ": w"); ok {
							want[index] = at + ": " + shown
						}
					}
					doc := read(test.block(units))
					if got := textsByPlace(doc, ""); !slices.Equal(got, want) {
						t.Errorf("%d units read as %.400q, want %.400q", units, got, want)
					}
					Walk(doc, func(node *Node) bool {
						if slices.Contains([]string{"before", "one", "three", "after"}, node.Text) && !HasMark(node, "strong") {
							t.Errorf("%d units: the text %q beside them lost its formatting", units, node.Text)
						}
						return true
					})
				}
			})
		}
	}
}

func TestTextsWithCrowdedPiecesShareTheLimitAndTakeNoneOfItFromTheOthers(t *testing.T) {
	t.Parallel()
	const marks, others = expectedMaxInlineNesting - 1, 2000
	half := crowdedPieces(marks, MaxDocumentElements/crowdedUnitWeight(marks)/2)
	check := func(t *testing.T, doc *Node) {
		t.Helper()
		for index, written := range []bool{false, false, true} {
			if got := TextContent(doc.Children[index]) == half; got != written {
				t.Errorf("text %d is read as it is written: %t, want %t", index, got, written)
			}
		}
		for index, block := range doc.Children[3 : 3+others] {
			if len(block.Children) != 1 || !HasMark(block.Children[0], "strong") {
				t.Fatalf("the ordinary text %d lost its formatting", index)
			}
		}
	}
	body := strings.Repeat(half+"\n\n", 3) + strings.Repeat("**a**\n\n", others)
	for _, reader := range append(fieldReaders(), displayReaders()...) {
		t.Run(reader.name, func(t *testing.T) {
			doc, err := reader.parse(body)
			if err != nil {
				t.Fatal(err)
			}
			check(t, doc)
		})
	}
	for _, reader := range displayReaders() {
		t.Run(reader.name+"/beside a table that is shown as its text", func(t *testing.T) {
			doc, err := reader.parse(body + tablePaddingBomb(200))
			if err != nil {
				t.Fatal(err)
			}
			if last := doc.Children[len(doc.Children)-1]; last.Type == "table" {
				t.Fatal("the table is drawn, so the texts were not read one by one")
			}
			check(t, doc)
		})
	}
}

func TestATextLeftAsWrittenKeepsItsLines(t *testing.T) {
	t.Parallel()
	second := `*b* \* &amp; ` + openAnchors(expectedMaxInlineNesting+1) + "c"
	for _, test := range []struct {
		name string
		read func(string) (*Node, error)
		want []string
	}{
		{name: "field", read: ParseField, want: []string{"text a " + second}},
		{name: "answer", read: displayReaders()[3].parse, want: []string{"text a", "hardbreak ", "text " + second}},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := test.read("  a\n  " + second)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, child := range doc.Children[0].Children {
				got = append(got, child.Type+" "+child.Text)
			}
			if !slices.Equal(got, test.want) {
				t.Errorf("the lines read as %q, want %q", got, test.want)
			}
		})
	}
}

func TestAQuoteWithMoreMarksOpenThanTheBoundIsNotReadAsMarkdown(t *testing.T) {
	t.Parallel()
	for marks, want := range map[int]bool{expectedMaxInlineNesting: true, expectedMaxInlineNesting + 1: false} {
		if _, read := renderedMarkdownQuote("**a** " + openAnchors(marks) + "b"); read != want {
			t.Errorf("a quote with %d marks open at one place is read as markdown: %t, want %t", marks, read, want)
		}
	}
}

func TestATaskWithMoreMarksOpenThanTheBoundHoldsNoTaskForm(t *testing.T) {
	t.Parallel()
	for marks, want := range map[int]bool{expectedMaxInlineNesting: true, expectedMaxInlineNesting + 1: false} {
		reading := ReadTaskFormComments("- [ ] " + openAnchors(marks) + TaskFormComment + "\n")
		if len(reading.Comments) != 1 || reading.Comments[0].Form != want {
			t.Errorf("a task with %d marks open at one place reads as %+v, want one comment with Form %t", marks, reading, want)
		}
	}
}

func TestFootnoteLabelsAreReadBesideTextWithMoreMarksOpenThanTheBound(t *testing.T) {
	t.Parallel()
	for _, marks := range []int{expectedMaxInlineNesting, expectedMaxInlineNesting + 1} {
		if labels := DefinedFootnoteLabels("a " + openAnchors(marks) + "b[^n]\n\n[^n]: c\n"); !slices.Equal(labels, []string{"n"}) {
			t.Errorf("text with %d marks open at one place defines the footnotes %q, want n", marks, labels)
		}
	}
}

func TestMarksThatAreNotOpenAtOnePlaceDoNotAddUp(t *testing.T) {
	t.Parallel()
	const past = expectedMaxInlineNesting + 1
	for _, test := range []struct{ name, markdown string }{
		{name: "an anchor opens after another closed", markdown: "a " + openAnchors(expectedMaxInlineNesting) + "b</span>" + openAnchor + "c"},
		{name: "each anchor ends with the strong mark around it", markdown: strings.Repeat("**"+openAnchor+"a** ", past) + "b"},
		{name: "tags in an image's alternative text", markdown: "![a " + openAnchors(past) + "b](i.png)"},
		{name: "formatting in an image's alternative text, and a link around an image", markdown: "a " + openAnchors(expectedMaxInlineNesting) + "![*b*](i.png) [![*b*](i.png)](https://a.example) c"},
		{name: "tags in code", markdown: "a `" + openAnchors(past) + "` b"},
	} {
		for _, reader := range openMarkReaders() {
			t.Run(test.name+"/"+reader.name, func(t *testing.T) {
				if _, err := reader.parse(test.markdown); err != nil {
					t.Errorf("%v, want it read", err)
				}
			})
		}
		for _, reader := range append(fieldReaders(), displayReaders()...) {
			t.Run(test.name+"/"+reader.name, func(t *testing.T) {
				doc, err := reader.parse(test.markdown)
				if err != nil {
					t.Fatalf("%v, want it read", err)
				}
				if got := TextContent(doc.Children[0]); got == test.markdown {
					t.Errorf("the text is read as it is written: %q", got)
				}
			})
		}
	}
	if _, err := ParseForWrite("a "+openAnchors(expectedMaxInlineNesting)+"b\n\nc "+openAnchor+"d", nil); err != nil {
		t.Errorf("%d marks open in one paragraph and one in the next: %v, want them read", expectedMaxInlineNesting, err)
	}
}

func TestStoredTextWithMoreMarksOpenThanTheBoundIsReadWithAllOfThem(t *testing.T) {
	t.Parallel()
	const past = expectedMaxInlineNesting + 1
	for _, test := range []struct{ name, markdown, last string }{
		{name: "anchors side by side", markdown: "a " + openAnchors(past) + "b", last: "b"},
		{name: "an anchor closed only inside a strong mark", markdown: "a " + openAnchors(past-2) + "**b</span>c**" + openAnchors(2) + "d", last: "d"},
	} {
		for _, reader := range []callerReader{{name: "document", parse: Parse}, {name: "rendering", parse: ParseRendering}} {
			t.Run(test.name+"/"+reader.name, func(t *testing.T) {
				doc, err := reader.parse(test.markdown)
				if err != nil {
					t.Fatalf("%d marks open at one place: %v, want them read", past, err)
				}
				texts := doc.Children[0].Children
				if last := texts[len(texts)-1]; last.Text != test.last || len(last.Marks) != past {
					t.Fatalf("the last text is %q under %d marks, want %q under %d", last.Text, len(last.Marks), test.last, past)
				}
			})
		}
	}
}

func TestTreesDeeperThanTheBoundAreOutsideTheSchema(t *testing.T) {
	t.Parallel()
	chain := func(textLevel int) *Node {
		text := &Node{Type: "text", Text: "a", Marks: []Mark{{
			Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1")}, carried: carriedAttrs{"nested": crafted.NestedValue(expectedMaxMarkAttrNesting)}},
		}}}
		node := &Node{Type: "paragraph", Children: []*Node{text}}
		for range textLevel - 2 {
			node = &Node{Type: "blockquote", Children: []*Node{node}}
		}
		return &Node{Type: "doc", Children: []*Node{node}}
	}

	deepest := chain(expectedMaxTreeDepth)
	if err := deepest.Validate(); err != nil {
		t.Fatalf("a tree %d deep: %v, want it valid", expectedMaxTreeDepth, err)
	}
	if _, err := Render(deepest); err != nil {
		t.Fatalf("render a tree %d deep: %v", expectedMaxTreeDepth, err)
	}
	token, err := EncodeTokenJSON(deepest, nil)
	if err != nil || !json.Valid(token) {
		t.Fatalf("token of a tree %d deep: valid JSON %t, %v; want JSON encoding/json reads", expectedMaxTreeDepth, json.Valid(token), err)
	}
	over := chain(expectedMaxTreeDepth + 1)
	if err := over.Validate(); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), fmt.Sprint(expectedMaxTreeDepth)) {
		t.Fatalf("a tree %d deep: %v, want ErrSchema naming the bound", expectedMaxTreeDepth+1, err)
	}

	for _, test := range []struct {
		name      string
		textLevel int
		want      error
	}{
		{name: "at the bound", textLevel: expectedMaxTreeDepth},
		{name: "over the bound", textLevel: expectedMaxTreeDepth + 1, want: ErrSchema},
	} {
		t.Run(test.name, func(t *testing.T) {
			ydoc := crdt.New()
			fragment := ydoc.GetXmlFragment("prosemirror")
			ydoc.Transact(func(txn *crdt.Transaction) {
				crafted.WriteDeepChain(txn, fragment, test.textLevel, "a")
			})
			_, err := Read(fragment)
			if test.want == nil && err != nil {
				t.Fatalf("read back a chain %d deep: %v, want it valid", test.textLevel, err)
			}
			if test.want != nil && !errors.Is(err, test.want) {
				t.Fatalf("read back a chain %d deep: %v, want %v", test.textLevel, err, test.want)
			}
		})
	}
}

func TestReadRefusesAMillionLevelCRDTTreeWithoutOverflow(t *testing.T) {
	t.Parallel()
	ydoc := crdt.New()
	fragment := ydoc.GetXmlFragment("prosemirror")
	ydoc.Transact(func(txn *crdt.Transaction) {
		crafted.WriteDeepChain(txn, fragment, 1_000_000, "a")
	})

	_, err := Read(fragment)
	if past := fmt.Sprintf("a node %d levels deep", expectedMaxTreeDepth+1); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), past) {
		t.Fatalf("read a million-level CRDT tree: %v, want ErrSchema at level %d", err, expectedMaxTreeDepth+1)
	}
}

func TestLiveTreeWalksStopAtTheDepthBoundUnderASmallStack(t *testing.T) {
	t.Parallel()
	stacktest.Under(t, 16<<20, func(t *testing.T) {
		for _, test := range []struct {
			name      string
			textLevel int
			refused   bool
		}{
			{name: "at the bound", textLevel: expectedMaxTreeDepth},
			{name: "its text one past the bound", textLevel: expectedMaxTreeDepth + 1, refused: true},
			{name: "far past the bound", textLevel: 300_000, refused: true},
		} {
			t.Run(test.name, func(t *testing.T) {
				ydoc := crdt.New()
				fragment := ydoc.GetXmlFragment("prosemirror")
				ydoc.Transact(func(txn *crdt.Transaction) {
					crafted.WriteDeepChain(txn, fragment, test.textLevel, "a")
				})
				text := Range{From: test.textLevel - 1, To: test.textLevel}
				comment := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1")}}}
				var marked, unmarked error
				ydoc.Transact(func(txn *crdt.Transaction) {
					marked = MarkRange(txn, fragment, text, comment)
					unmarked = Unmark(txn, fragment, comment.Type, "c1")
				})
				_, authored := AuthoredTextRuns(fragment, ydoc.ClientID(), 0, nil)
				_, read := Read(fragment)
				_, unshared := ReadUnshared(fragment)
				past := fmt.Sprintf("a node %d levels deep", expectedMaxTreeDepth+1)
				for _, walk := range []struct {
					name string
					err  error
				}{{"Read", read}, {"ReadUnshared", unshared}, {"MarkRange", marked}, {"Unmark", unmarked}, {"AuthoredTextRuns", authored}} {
					if test.refused && (!errors.Is(walk.err, ErrSchema) || !strings.Contains(walk.err.Error(), past)) {
						t.Errorf("%s of a chain %d deep: %v, want ErrSchema saying %q", walk.name, test.textLevel, walk.err, past)
					}
					if !test.refused && walk.err != nil {
						t.Errorf("%s of a chain %d deep: %v, want it walked", walk.name, test.textLevel, walk.err)
					}
				}
			})
		}
	})
}

func TestAttributesNestedPastTheBoundAreOutsideTheSchema(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, what string, nesting, bound int, err error) {
		t.Helper()
		if nesting <= bound && err != nil {
			t.Fatalf("%s nesting %d: %v, want it valid", what, nesting, err)
		}
		if nesting > bound && (!errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), fmt.Sprintf("more than %d arrays", bound))) {
			t.Fatalf("%s nesting %d: %v, want ErrSchema naming the bound", what, nesting, err)
		}
	}
	for _, nesting := range []int{expectedMaxNodeAttrNesting, expectedMaxNodeAttrNesting + 1} {
		t.Run(fmt.Sprintf("a node attribute nesting %d", nesting), func(t *testing.T) {
			node := &Node{Type: "doc", Children: []*Node{{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(1.0)}, carried: carriedAttrs{"nested": crafted.NestedValue(nesting)}}, Children: []*Node{{Type: "text", Text: "a"}}}}}
			check(t, "a node attribute", nesting, expectedMaxNodeAttrNesting, node.Validate())
		})
	}
	for _, nesting := range []int{expectedMaxMarkAttrNesting, expectedMaxMarkAttrNesting + 1} {
		t.Run(fmt.Sprintf("a mark attribute nesting %d", nesting), func(t *testing.T) {
			check(t, "a mark attribute", nesting, expectedMaxMarkAttrNesting, linkedText(crafted.NestedValue(nesting)).Validate())
			_, err := Read(liveLinkedText(t, crafted.NestedValue(nesting)).GetXmlFragment("prosemirror"))
			check(t, "a live mark attribute", nesting, expectedMaxMarkAttrNesting, err)
		})
	}
}

func linkedText(nested any) *Node {
	return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{
		Type: "text", Text: "a", Marks: []Mark{{Type: "link", Attrs: linkAttrs(nested)}},
	}}}}}
}

func linkAttrs(nested any) MarkAttrs {
	return MarkAttrs{Core: LinkAttrs{Href: Some("https://example.com")}, carried: carriedAttrs{"nested": nested}}
}

func liveLinkedText(t *testing.T, nested any) *crdt.Doc {
	t.Helper()
	writer := crdt.New()
	fragment := writer.GetXmlFragment("prosemirror")
	writer.Transact(func(txn *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		fragment.InsertElement(txn, 0, paragraph)
		text := crdt.NewYXmlText()
		paragraph.InsertText(txn, 0, text)
		text.Insert(txn, 0, "a", nil)
	})
	received := crdt.New()
	if err := crdt.ApplyUpdateV1(received, crdt.EncodeStateAsUpdateV1(writer, nil), nil); err != nil {
		t.Fatalf("apply the client's text: %v", err)
	}
	link, err := crafted.NestedLinkUpdate(writer, nested)
	if err != nil {
		t.Fatalf("write the client's link: %v", err)
	}
	if err := crdt.ApplyUpdateV1(received, link, nil); err != nil {
		t.Fatalf("apply the client's link: %v", err)
	}
	return received
}

func TestEveryWriterKeepsAttributeValuesWithinYgosDepth(t *testing.T) {
	t.Parallel()
	heading := func(text *Node, attrs Attrs) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "heading", Attrs: attrs, Children: []*Node{text}}}}
	}
	plainText := func() *Node { return &Node{Type: "text", Text: "a"} }
	linked := func(nesting int) *Node {
		return &Node{Type: "text", Text: "a", Marks: []Mark{{Type: "link", Attrs: linkAttrs(crafted.NestedValue(nesting))}}}
	}
	level := func(nested any) Attrs {
		return Attrs{Core: HeadingAttrs{Level: Some(1.0)}, carried: carriedAttrs{"nested": nested}}
	}
	for _, test := range []struct {
		name  string
		bound int
		write func(t *testing.T, txn *crdt.Transaction, fragment *crdt.YXmlFragment, nesting int) error
	}{
		{"Update inserting marked text", expectedMaxMarkAttrNesting, func(t *testing.T, txn *crdt.Transaction, fragment *crdt.YXmlFragment, nesting int) error {
			return Update(txn, fragment, heading(linked(nesting), level(nil)))
		}},
		{"Update marking text it keeps", expectedMaxMarkAttrNesting, func(t *testing.T, txn *crdt.Transaction, fragment *crdt.YXmlFragment, nesting int) error {
			if err := Update(txn, fragment, heading(plainText(), level(nil))); err != nil {
				t.Fatalf("write the unmarked text: %v", err)
			}
			return Update(txn, fragment, heading(linked(nesting), level(nil)))
		}},
		{"Update writing a node attribute", expectedMaxNodeAttrNesting, func(t *testing.T, txn *crdt.Transaction, fragment *crdt.YXmlFragment, nesting int) error {
			return Update(txn, fragment, heading(plainText(), level(crafted.NestedValue(nesting))))
		}},
		{"Update changing a node attribute", expectedMaxNodeAttrNesting, func(t *testing.T, txn *crdt.Transaction, fragment *crdt.YXmlFragment, nesting int) error {
			if err := Update(txn, fragment, heading(plainText(), level(nil))); err != nil {
				t.Fatalf("write the heading: %v", err)
			}
			return Update(txn, fragment, heading(plainText(), level(crafted.NestedValue(nesting))))
		}},
		{"MarkRange", expectedMaxMarkAttrNesting, func(t *testing.T, txn *crdt.Transaction, fragment *crdt.YXmlFragment, nesting int) error {
			if err := Update(txn, fragment, heading(plainText(), level(nil))); err != nil {
				t.Fatalf("write the text: %v", err)
			}
			return MarkRange(txn, fragment, Range{From: 1, To: 2}, Mark{Type: "link", Attrs: linkAttrs(crafted.NestedValue(nesting))})
		}},
	} {
		for _, nesting := range []int{test.bound, test.bound + 1} {
			t.Run(fmt.Sprintf("%s nesting %d", test.name, nesting), func(t *testing.T) {
				doc := crdt.New()
				fragment := doc.GetXmlFragment("prosemirror")
				var err error
				doc.Transact(func(txn *crdt.Transaction) { err = test.write(t, txn, fragment, nesting) })
				if nesting > test.bound {
					if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), fmt.Sprintf("more than %d arrays", test.bound)) {
						t.Fatalf("write nesting %d: %v, want ErrSchema naming the bound", nesting, err)
					}
					return
				}
				if err != nil {
					t.Fatalf("write nesting %d: %v, want it written", nesting, err)
				}
				received := crdt.New()
				if err := crdt.ApplyUpdateV1(received, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
					t.Fatalf("a peer applies the write: %v", err)
				}
				for name, document := range map[string]*crdt.Doc{"the writer": doc, "a peer": received} {
					if _, err := Read(document.GetXmlFragment("prosemirror")); err != nil {
						t.Fatalf("%s reads the write back: %v", name, err)
					}
				}
			})
		}
	}
}
