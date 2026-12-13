package pmdoc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// logicalValue is segment's value in the full writing that compact stands for: the padding the
// native segment holds, then its bytes with each recorded run it covers at its true length. A
// segment covers a run whole, its first byte alone (a backtick a backslash escapes) or its last two
// bytes (the run read on after that escape); a segment bounded at a run's third byte stands for no
// single value, and ok is false.
func (t *compactRuns) logicalValue(compact []byte, segment gmtext.Segment) (value []byte, ok bool) {
	value = bytes.Repeat([]byte(" "), segment.Padding)
	at := segment.Start
	if t != nil {
		for _, run := range t.runs {
			from, to := max(segment.Start, run.at), min(segment.Stop, run.at+3)
			if from >= to {
				continue
			}
			value = append(value, compact[at:from]...)
			switch {
			case from == run.at && to == run.at+3:
				value = append(value, bytes.Repeat([]byte("`"), run.length)...)
			case from == run.at && to == run.at+1:
				value = append(value, '`')
			case from == run.at+1 && to == run.at+3:
				value = append(value, bytes.Repeat([]byte("`"), run.length-1)...)
			default:
				return nil, false
			}
			at = to
		}
	}
	value = append(value, compact[at:segment.Stop]...)
	if segment.ForceNewline && len(value) != 0 && value[len(value)-1] != '\n' {
		value = append(value, '\n')
	}
	return value, true
}

func (t *compactRuns) logicalSources(compact []byte, sources linkValueSources) (destination, title []byte, ok bool) {
	if sources.HasDestination {
		if destination, ok = t.logicalValue(compact, sources.Destination); !ok {
			return nil, nil, false
		}
	}
	if sources.Title != nil {
		for index := range sources.Title.Len() {
			value, ok := t.logicalValue(compact, sources.Title.At(index))
			if !ok {
				return nil, nil, false
			}
			title = append(title, value...)
		}
	}
	return destination, title, true
}

// parseWithLinkSources parses source in context and gives each Link's and Image's Destination and
// Title the logical values its native sources materialize to, counting what it rebuilt, the values
// that came from a reference, the titles joined from more than one segment and the padded segments.
func parseWithLinkSources(t *testing.T, reader parser.Parser, context parser.Context, source []byte, table *compactRuns, counts map[string]int) ast.Node {
	t.Helper()
	context.Set(compactRunsKey, table)
	recorded := map[ast.Node]linkValueSources{}
	context.Set(linkValueSourcesKey, linkValueSourceObserver(func(node ast.Node, sources linkValueSources) {
		recorded[node] = sources
	}))
	root, err := parseSource(reader, source, context)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		sources, ok := recorded[node]
		if !ok {
			return ast.WalkContinue, nil
		}
		if sources.Reference {
			counts["reference_values"]++
			return ast.WalkContinue, nil
		}
		if sources.Destination.Padding > 0 {
			counts["padded_segments"]++
		}
		if sources.Title != nil {
			if sources.Title.Len() > 1 {
				counts["title_joins"]++
			}
			for index := range sources.Title.Len() {
				if sources.Title.At(index).Padding > 0 {
					counts["padded_segments"]++
				}
			}
		}
		destination, title, ok := table.logicalSources(source, sources)
		if !ok {
			counts["third_byte_values"]++
			t.Errorf("a link value is bounded at a compact run's third byte: %+v", sources)
			return ast.WalkContinue, nil
		}
		switch link := node.(type) {
		case *ast.Link:
			link.Destination, link.Title = destination, title
		case *ast.Image:
			link.Destination, link.Title = destination, title
		}
		counts["rebuilt_values"]++
		return ast.WalkContinue, nil
	})
	return root
}

// withNativeLinkParser is inline with goldmark's own link parser in the slot the localized copy
// holds, inside the same imageNesting wrapper, so a read with it is the read the copy replaced.
func withNativeLinkParser(t *testing.T, inline []util.PrioritizedValue) []util.PrioritizedValue {
	t.Helper()
	replaced := 0
	for index, prioritized := range inline {
		if _, ok := prioritized.Value.(imageNesting); ok {
			inline[index].Value = imageNesting{parser.NewLinkParser().(goldmarkLinkParser)}
			replaced++
		}
	}
	if replaced != 1 {
		t.Fatalf("%d link recognizers in the inline parsers, want 1", replaced)
	}
	return inline
}

// nativeLinkInlineReader is newInlineReader(rules) with goldmark's own link parser.
func nativeLinkInlineReader(t *testing.T, rules delimiterRules) inlineReader {
	t.Helper()
	options := func() []parser.Option {
		return []parser.Option{
			parser.WithBlockParsers(
				util.Prioritized(elementBlockCounter{}, -1),
				util.Prioritized(lineRecordingParagraph{parser.NewParagraphParser()}, 1000),
			),
			parser.WithInlineParsers(withNativeLinkParser(t, inlineParsers(rules))...),
			parser.WithInlineParsers(util.Prioritized(elementInlineCounter{}, -1)),
			parser.WithInlineParsers(linkifyParsers()...),
		}
	}
	return inlineReader{
		run:             parser.NewParser(options()...),
		withDefinitions: parser.NewParser(append(options(), footnoteParserOptions()...)...),
	}
}

// nativeLinkMarkdownReader is blockReader, or displayReader where display is set, with goldmark's
// own link parser.
func nativeLinkMarkdownReader(t *testing.T, display bool) markdownReader {
	t.Helper()
	blocks := []util.PrioritizedValue{
		util.Prioritized(elementBlockCounter{}, -1),
		util.Prioritized(frontmatterAttempt{nestingGuard{BlockParser: &typedDirectiveParser{display: display}}}, 950),
		util.Prioritized(lineRecordingParagraph{parser.NewParagraphParser()}, 999),
	}
	if !display {
		blocks = append(blocks, util.Prioritized(&unsupportedDirectiveParser{}, 900))
	}
	return markdownReader{display: display, md: goldmark.New(
		goldmark.WithParser(parser.NewParser(
			parser.WithBlockParsers(blockParsers()...),
			parser.WithInlineParsers(withNativeLinkParser(t, inlineParsers(editorRules))...),
			parser.WithParagraphTransformers(util.Prioritized(linkReferenceDefinitions{parser.LinkReferenceParagraphTransformer}, 100)),
		)),
		goldmark.WithExtensions(linkify{}, lazyAwareTable{}, taskList{}, footnotes{}),
		goldmark.WithParserOptions(
			parser.WithBlockParsers(blocks...),
			parser.WithInlineParsers(util.Prioritized(elementInlineCounter{}, -1)),
		),
	)}
}

type linkRow struct {
	name, written string
	// fences are the generated fences the row is compacted around; nil takes the code spans
	// goldmark pairs in the full writing (nativeFences).
	fences []oracleFence
}

// linkRows are the hand-written writings of links, images and references the corpus may not
// hold: titles over several lines in each delimiter, angle and empty destinations, escapes and
// entities, generated runs inside titles and destinations, the three reference forms with a
// definition's title over two lines, and labels on both sides of goldmark's 999-character bounds.
func linkRows() []linkRow {
	five, eight := strings.Repeat("`", 5), strings.Repeat("`", 8)
	runsIn := func(name, written string) linkRow {
		first := strings.Index(written, five)
		second := first + len(five) + strings.Index(written[first+len(five):], five)
		return linkRow{name, written, []oracleFence{{first, second, 5}}}
	}
	codeLabel := "a " + five + "x" + five + " b"
	definition := "\n[r]: /u \"t1\nt2\"\n[" + codeLabel + "]: </v w> 't3\nt4'"
	long := strings.Repeat("x", 986) + " " + eight + "y" + eight
	return []linkRow{
		{"title-double-two-lines", "[a](/u \"t1\nt2\")", nil},
		{"title-single-three-lines", "[a](/u 't1\nt2\nt3')", nil},
		{"title-paren-two-lines", "[a](/u (t1\nt2))", nil},
		{"image-angle-title-lines", "![a](<d e> \"t\nu\")", nil},
		{"destination-next-line", "[a](\n/u\n\"t\")", nil},
		{"empty-destinations", "[a]() [b](<>)", nil},
		{"escapes-entities", "[a](/u\\)x&amp; \"t\\\"q&quot;\nr\")", nil},
		{"image-in-link", "[![i](/s \"x\ny\")](/u \"z\")", nil},
		runsIn("generated-runs-in-title-lines", "[a](/u \"t "+five+"\n"+five+" u\")"),
		runsIn("generated-runs-in-destination", "[a](/"+five+"x"+five+")"),
		runsIn("generated-runs-in-angle-destination", "[a](<"+five+" x "+five+">)"),
		{"code-span-label-to-title", "[a " + five + "](/u \"" + five + "\")", nil},
		{"reference-full", "[" + codeLabel + "][r]" + definition, nil},
		{"reference-collapsed", "[" + codeLabel + "][]" + definition, nil},
		{"reference-shortcut", "[" + codeLabel + "]" + definition, nil},
		{"reference-image", "![" + codeLabel + "][r]" + definition, nil},
		{"linkify-in-label", "[www.example.com a@b.co](/u \"t1\nt2\") www.example.org", nil},
		{"long-label-shortcut", "[" + long + "]\n[" + long + "]: /u \"t1\nt2\"", nil},
		{"long-label-full", "[a][" + long + "]\n[" + long + "]: /u \"t1\nt2\"", nil},
		{"long-label-collapsed", "[" + long + "][]\n[" + long + "]: /u \"t1\nt2\"", nil},
		{"nested-open-labels-999", "[" + strings.Repeat("x", 997) + "[[a](/u \"t1\nt2\")]]", nil},
		{"nested-open-labels-998", "[" + strings.Repeat("x", 996) + "[[a](/u \"t1\nt2\")]]", nil},
	}
}

// documentLinkRows are documents whose references resolve, since a document's reader installs
// link reference definitions: the three forms and an image, titles over lines, definitions in a
// list item indented by tabs, and labels at the 999-character bound.
func documentLinkRows() []string {
	label999, label1000 := strings.Repeat("y", 999), strings.Repeat("y", 1000)
	return []string{
		"[a][r] [b][] [r] ![i][r]\n\n[r]: /u \"t1\nt2\"\n[b]: </v w> 'x\ny'\n",
		"-\t[a][r] [r]\n\n-\t[r]: /u \"t1\n\t\tt2\"\n",
		"> [a][r]\n>\n> [r]: /u (t1\n> t2)\n",
		"[" + label999 + "] [" + label1000 + "]\n\n[" + label999 + "]: /u \"t\"\n[" + label1000 + "]: /v \"w\"\n",
	}
}

// nativeFences are the code spans goldmark pairs in written, as generated fences.
func nativeFences(written []byte) []oracleFence {
	var facts []nativeCodeFact
	if _, err := parseSource(nativeFactReader(editorRules, &facts).run, written, parser.NewContext()); err != nil {
		return nil
	}
	var fences []oracleFence
	for _, fact := range facts {
		if fact.close >= 0 {
			fences = append(fences, oracleFence{fact.open, fact.close, fact.width})
		}
	}
	return fences
}

func TestReadersHoldOneLinkRecognizer(t *testing.T) {
	nativeType := reflect.TypeOf(parser.NewLinkParser())
	for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
		recognizers := 0
		for _, prioritized := range inlineParsers(rules) {
			if reflect.TypeOf(prioritized.Value) == nativeType {
				t.Errorf("rules %d: goldmark's link parser is registered beside the copy", rules)
			}
			nesting, ok := prioritized.Value.(imageNesting)
			if !ok {
				continue
			}
			recognizers++
			if _, copied := nesting.goldmarkLinkParser.(*linkParser); !copied || prioritized.Priority != 200 {
				t.Errorf("rules %d: imageNesting wraps %T at %d, want the localized copy at 200", rules, nesting.goldmarkLinkParser, prioritized.Priority)
			}
		}
		if recognizers != 1 {
			t.Errorf("rules %d: %d link recognizers, want 1", rules, recognizers)
		}
	}
}

// inlineParity compares the copy's read of written with goldmark's link parser's under one reader
// variant: the tree, the error, and what the read counts on a budget whose guard it can reach.
func inlineParity(copied, native inlineReader, written []byte) string {
	copiedRoot, copyErr := parseSource(copied.run, written, parser.NewContext())
	original, err := parseSource(native.run, written, parser.NewContext())
	if fmt.Sprint(copyErr) != fmt.Sprint(err) {
		return fmt.Sprintf("error %v, native %v", copyErr, err)
	}
	if err == nil {
		if difference := sameTree(original, copiedRoot, nil, written, written); difference != "" {
			return difference
		}
	}
	for _, limit := range []int{3, MaxDocumentElements} {
		copyBudget := &WriteBudget{limit: maxTablePaddingCells, scope: "this write", elements: newElementCount(limit)}
		nativeBudget := &WriteBudget{limit: maxTablePaddingCells, scope: "this write", elements: newElementCount(limit)}
		copyNodes, copyErr := readInline(string(written), copied.run, parser.NewContext(), copyBudget)
		nodes, err := readInline(string(written), native.run, parser.NewContext(), nativeBudget)
		copyJSON, _ := json.Marshal(copyNodes)
		nativeJSON, _ := json.Marshal(nodes)
		if fmt.Sprint(copyErr) != fmt.Sprint(err) || !bytes.Equal(copyJSON, nativeJSON) || copyBudget.elements != nativeBudget.elements {
			return fmt.Sprintf("limit %d: error %v / %v, counts %+v / %+v", limit, copyErr, err, copyBudget.elements, nativeBudget.elements)
		}
	}
	return ""
}

// documentParity compares the copy's read of source with goldmark's link parser's by reader: the
// tree, the error, the parse count's state and what the read spends.
func documentParity(t *testing.T, copied, native markdownReader, source []byte) string {
	t.Helper()
	for _, limit := range []int{8, MaxDocumentElements} {
		copyBudget := &WriteBudget{limit: maxTablePaddingCells, scope: "this write", elements: newElementCount(limit)}
		nativeBudget := &WriteBudget{limit: maxTablePaddingCells, scope: "this write", elements: newElementCount(limit)}
		copyRoot, copyCount, _, copyErr := copied.read(source, false, copyBudget, 0)
		root, count, _, err := native.read(source, false, nativeBudget, 0)
		if fmt.Sprint(copyErr) != fmt.Sprint(err) {
			return fmt.Sprintf("limit %d: error %v, native %v", limit, copyErr, err)
		}
		if err != nil {
			continue
		}
		if difference := sameTree(root, copyRoot, nil, source, source); difference != "" {
			return fmt.Sprintf("limit %d: %s", limit, difference)
		}
		copyCount.weigh(copyRoot, source)
		count.weigh(root, source)
		if (copyCount == nil) != (count == nil) || copyBudget.elements != nativeBudget.elements || copyBudget.cells != nativeBudget.cells || copyBudget.tables != nativeBudget.tables {
			return fmt.Sprintf("limit %d: spent %+v / %+v", limit, copyBudget.elements, nativeBudget.elements)
		}
		if count != nil && (copyCount.at != count.at || copyCount.last != count.last || copyCount.stopped != count.stopped) {
			return fmt.Sprintf("limit %d: count at %d last %d stopped %t, native %d %d %t", limit, copyCount.at, copyCount.last, copyCount.stopped, count.at, count.last, count.stopped)
		}
	}
	return ""
}

// The localized copy reads every recorded writing, every hand-written row and every document as
// goldmark's own link parser does in its slot, under each reader variant: the same tree, links'
// values and references included, the same error, and the same element counts.
func TestLinkParserCopyReadsAsGoldmark(t *testing.T) {
	counts := map[string]int{}
	copies := map[delimiterRules]inlineReader{editorRules: inlineMarkdown, storedRules: storedMarkdown, flankingRules: flankingMarkdown}
	natives := map[delimiterRules]inlineReader{}
	for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
		natives[rules] = nativeLinkInlineReader(t, rules)
	}
	check := func(name string, written []byte) {
		for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
			if difference := inlineParity(copies[rules], natives[rules], written); difference != "" {
				counts["inline_differences"]++
				t.Errorf("%s rules %d: %s; writing %.400q", name, rules, difference, written)
			}
		}
		counts["inline_writings"]++
	}
	for _, row := range linkRows() {
		check(row.name, []byte(row.written))
	}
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
				check(sample.name, writing.written)
			}
		}
	}
	documents := documentLinkRows()
	for _, row := range linkRows() {
		documents = append(documents, row.written)
	}
	paths, err := filepath.Glob("testdata/corpus/*.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		markdown, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		documents = append(documents, string(markdown))
	}
	readers := []struct {
		name           string
		copied, native markdownReader
	}{
		{"block", blockReader, nativeLinkMarkdownReader(t, false)},
		{"display", displayReader, nativeLinkMarkdownReader(t, true)},
	}
	for index, document := range documents {
		for _, reader := range readers {
			if difference := documentParity(t, reader.copied, reader.native, []byte(document)); difference != "" {
				counts["document_differences"]++
				t.Errorf("document %d %s reader: %s; source %.400q", index, reader.name, difference, document)
			}
		}
		counts["documents"]++
	}
	recorded, _ := json.Marshal(counts)
	fmt.Println("LINK_COPY_COUNTS=" + string(recorded))
}

// The native sources materialize every link and image value exactly as the parser did: on the
// full writings themselves, the rebuilt values equal the native ones; on the compact writings,
// they equal the full writing's native values, so the compact tree is the full tree.
func TestCompactRunsLinkValuesMatchTheFullWriting(t *testing.T) {
	counts := map[string]int{}
	copies := map[delimiterRules]inlineReader{editorRules: inlineMarkdown, storedRules: storedMarkdown, flankingRules: flankingMarkdown}
	compacts := map[delimiterRules]parser.Parser{}
	for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
		compacts[rules] = compactRunReader(rules)
	}
	for index, document := range documentLinkRows() {
		source := []byte(document)
		nativeContext, _ := blockReader.readContext(false, NewWriteBudget(), 0)
		native, err := parseSource(blockReader.md.Parser(), source, nativeContext)
		if err != nil {
			t.Fatalf("document %d: %v", index, err)
		}
		rebuiltContext, _ := blockReader.readContext(false, NewWriteBudget(), 0)
		rebuilt := parseWithLinkSources(t, blockReader.md.Parser(), rebuiltContext, source, nil, counts)
		if difference := sameTree(native, rebuilt, nil, source, source); difference != "" {
			t.Errorf("document %d: the native sources do not rebuild the native values: %s", index, difference)
		}
	}
	if counts["reference_values"] == 0 {
		t.Errorf("no reference link or image value was observed")
	}
	check := func(name string, written []byte, fences []oracleFence) bool {
		for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
			native, err := parseSource(copies[rules].run, written, parser.NewContext())
			if err != nil {
				t.Fatalf("%s rules %d: %v", name, rules, err)
			}
			rebuilt := parseWithLinkSources(t, copies[rules].run, parser.NewContext(), written, nil, counts)
			if difference := sameTree(native, rebuilt, nil, written, written); difference != "" {
				counts["native_recipe_differences"]++
				t.Errorf("%s rules %d: the native sources do not rebuild the native values: %s; writing %.400q", name, rules, difference, written)
			}
		}
		compact, table := compactWriting(written, fences)
		if len(table.runs) == 0 {
			return false
		}
		counts["compressed_writings"]++
		for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
			native, err := parseSource(copies[rules].run, written, parser.NewContext())
			if err != nil {
				t.Fatalf("%s rules %d: %v", name, rules, err)
			}
			rebuilt := parseWithLinkSources(t, compacts[rules], parser.NewContext(), compact, table, counts)
			if difference := sameTree(native, rebuilt, table, written, compact); difference != "" {
				counts["tree_differences"]++
				t.Errorf("%s rules %d: %s; writing %.700q; compact %.700q; runs %v", name, rules, difference, written, compact, table.runs)
			}
		}
		return true
	}
	for _, row := range linkRows() {
		written := []byte(row.written)
		fences := row.fences
		if fences == nil {
			fences = nativeFences(written)
		}
		compressed := check(row.name, written, fences)
		if row.fences != nil && !compressed {
			t.Errorf("%s: its generated runs were not compressed", row.name)
		}
		if compressed {
			counts["compressed_rows"]++
		}
		counts["rows"]++
	}
	if counts["title_joins"] == 0 {
		t.Errorf("no title joined from more than one segment was rebuilt")
	}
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
				fences, located := oracleSpans(block.Children, writing.spelling, writing.written)
				if !located {
					counts["unlocated"]++
					fences = nil
				}
				check(sample.name, writing.written, fences)
			}
		}
	}
	recorded, _ := json.Marshal(counts)
	fmt.Println("COMPACT_LINK_COUNTS=" + string(recorded))
}

// Paragraph Close trims leading spaces from every line, so inline link values hold padding 0 in
// practice. This test exercises nonzero padding directly so a broken padding path is still caught.
func TestLinkValueSourceKeepsSegmentPadding(t *testing.T) {
	compact := []byte("```x```")
	table := &compactRuns{runs: []compactRun{{0, 5}, {4, 5}}, byStart: map[int]int{0: 0, 4: 1}}
	padded := gmtext.NewSegmentPadding(0, len(compact), 2)
	sources := linkValueSources{
		Destination:    lineValueSegment(padded, 0, 2+len(compact)),
		HasDestination: true,
	}
	destination, _, ok := table.logicalSources(compact, sources)
	if !ok {
		t.Fatalf("padded destination %+v is refused", sources.Destination)
	}
	if want := "  `````x`````"; string(destination) != want {
		t.Errorf("padded destination = %q, want %q", destination, want)
	}
	if slice := lineValueSegment(padded, 1, 2+len(compact)); slice.Padding != 1 || slice.Start != 0 || slice.Stop != len(compact) {
		t.Errorf("slice inside padding = %+v, want padding 1 start 0 stop %d", slice, len(compact))
	}
}

// A segment holds a compact run whole, its escaped first backtick alone, or the two backticks read
// on after that escape; a segment bounded at the run's third byte, which stands for every byte past
// the second, has no single value.
func TestLogicalValueCoversRunPortions(t *testing.T) {
	compact := []byte("a```b")
	table := &compactRuns{runs: []compactRun{{1, 6}}, byStart: map[int]int{1: 0}}
	for _, test := range []struct {
		start, stop int
		want        string
		ok          bool
	}{
		{0, 5, "a``````b", true},
		{1, 4, "``````", true},
		{0, 2, "a`", true},
		{2, 5, "`````b", true},
		{1, 3, "", false},
		{3, 5, "", false},
	} {
		value, ok := table.logicalValue(compact, gmtext.NewSegment(test.start, test.stop))
		if ok != test.ok || ok && string(value) != test.want {
			t.Errorf("segment %d-%d = %q, %t; want %q, %t", test.start, test.stop, value, ok, test.want, test.ok)
		}
	}
}
