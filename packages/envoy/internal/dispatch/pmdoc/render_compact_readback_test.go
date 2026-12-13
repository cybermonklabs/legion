package pmdoc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// compactInlineReader is newInlineReader(rules) with goldmark's code-span parser replaced by type by
// compactCodeSpanParser, alone and with footnote definitions.
func compactInlineReader(rules delimiterRules) inlineReader {
	options := func() []parser.Option {
		codeSpanType := reflect.TypeOf(parser.NewCodeSpanParser())
		inline := inlineParsers(rules)
		for index, prioritized := range inline {
			if reflect.TypeOf(prioritized.Value) == codeSpanType {
				inline[index].Value = compactCodeSpanParser{}
			}
		}
		return []parser.Option{
			parser.WithBlockParsers(
				util.Prioritized(elementBlockCounter{}, -1),
				util.Prioritized(lineRecordingParagraph{parser.NewParagraphParser()}, 1000),
			),
			parser.WithInlineParsers(inline...),
			parser.WithInlineParsers(util.Prioritized(elementInlineCounter{}, -1)),
			parser.WithInlineParsers(linkifyParsers()...),
		}
	}
	return inlineReader{
		run:             parser.NewParser(options()...),
		withDefinitions: parser.NewParser(append(options(), footnoteParserOptions()...)...),
	}
}

// signatureBackticks is how many backticks signature's strings hold in all, and the longest run of
// them any one holds.
func signatureBackticks(signature []string) (total, longest int) {
	for _, entry := range signature {
		run := 0
		for index := range len(entry) {
			if entry[index] != '`' {
				run = 0
				continue
			}
			total++
			run++
			longest = max(longest, run)
		}
	}
	return total, longest
}

// expansionPlan is the width each compact run takes in the logical source a compact read is
// converted from: its true length where a value the signature compares holds it, at most the cap
// where a value the signature may compare holds it, and its compact three bytes elsewhere: a code
// span's fence, link syntax, or a value the signature never compares (an image's alt and title).
type expansionPlan struct {
	table   *compactRuns
	widths  []int
	counted []bool
	budget  int
	cap     int
	over    bool
	capped  int
}

func newExpansionPlan(table *compactRuns, budget, longest int) *expansionPlan {
	widths := make([]int, len(table.runs))
	for index := range widths {
		widths[index] = 3
	}
	return &expansionPlan{table: table, widths: widths, counted: make([]bool, len(table.runs)), budget: budget, cap: longest + 1}
}

// covered calls each with every run whose third byte segment holds, and how many of its logical
// backticks the segment holds: all of them, or all but the first a backslash escaped.
func (p *expansionPlan) covered(segment gmtext.Segment, each func(index, backticks int)) {
	for index, run := range p.table.runs {
		if run.at+2 < segment.Start || run.at+2 >= segment.Stop {
			continue
		}
		backticks := run.length
		if segment.Start > run.at {
			backticks--
		}
		each(index, backticks)
	}
}

// compared is a segment whose value the signature certainly holds: each run in it is written at its
// true length and spends that many backticks of the signature's, which a read whose signature
// equals it cannot exceed.
func (p *expansionPlan) compared(segment gmtext.Segment) {
	p.covered(segment, func(index, backticks int) {
		p.widths[index] = p.table.runs[index].length
		if !p.counted[index] {
			p.counted[index] = true
			p.budget -= backticks
			p.over = p.over || p.budget < 0
		}
	})
}

// mayCompare is a segment whose value the signature holds only where the value reaches it: each run
// in it is written at its true length up to one past the signature's longest run, which the value
// then holds in one piece, so the read is unequal at the cap as it is at the true length.
func (p *expansionPlan) mayCompare(segment gmtext.Segment) {
	p.covered(segment, func(index, _ int) {
		width := min(p.table.runs[index].length, p.cap)
		if width > p.widths[index] {
			if width < p.table.runs[index].length {
				p.capped++
			}
			p.widths[index] = width
		}
	})
}

func (p *expansionPlan) sources(sources linkValueSources, mark func(gmtext.Segment), title bool) {
	if sources.Reference {
		return
	}
	if sources.HasDestination {
		mark(sources.Destination)
	}
	if title && sources.Title != nil {
		for index := range sources.Title.Len() {
			mark(sources.Title.At(index))
		}
	}
}

// logicalSource is compact with each run at its planned width, and the offset map from compact.
type logicalSource struct {
	bytes  []byte
	starts []int
	shifts []int
}

func (p *expansionPlan) build(compact []byte) logicalSource {
	var logical logicalSource
	size := len(compact)
	for index, width := range p.widths {
		size += width - 3
		if width != 3 {
			logical.starts = append(logical.starts, p.table.runs[index].at)
			logical.shifts = append(logical.shifts, size-len(compact))
		}
	}
	logical.bytes = make([]byte, 0, size)
	at := 0
	for index, run := range p.table.runs {
		logical.bytes = append(logical.bytes, compact[at:run.at]...)
		logical.bytes = append(logical.bytes, bytes.Repeat([]byte("`"), p.widths[index])...)
		at = run.at + 3
	}
	logical.bytes = append(logical.bytes, compact[at:]...)
	return logical
}

// offset maps a compact offset to the logical source's; an offset at a widened run's third byte
// stands for no one offset and is refused.
func (l logicalSource) offset(at int) (int, bool) {
	index := sort.SearchInts(l.starts, at-2)
	if index < len(l.starts) && l.starts[index] == at-2 {
		return 0, false
	}
	before := sort.SearchInts(l.starts, at-2) - 1
	if before < 0 {
		return at, true
	}
	return at + l.shifts[before], true
}

func (l logicalSource) segment(segment gmtext.Segment) (gmtext.Segment, bool) {
	start, startOK := l.offset(segment.Start)
	stop, stopOK := l.offset(segment.Stop)
	segment.Start, segment.Stop = start, stop
	return segment, startOK && stopOK
}

// certainlyCompared reports whether link's href and title reach the signature: a text the link
// marks holds a character neither the line's end nor its breaks can take away, or a code span.
func certainlyCompared(link ast.Node, source []byte) bool {
	found := false
	_ = ast.Walk(link, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering || node == link {
			return ast.WalkContinue, nil
		}
		switch current := node.(type) {
		case *ast.Image, *ast.AutoLink:
			return ast.WalkSkipChildren, nil
		case *ast.CodeSpan:
			found = true
			return ast.WalkStop, nil
		case *ast.Text:
			if strings.Trim(string(current.Segment.Value(source)), " \t\n\\") != "" {
				found = true
				return ast.WalkStop, nil
			}
		}
		return ast.WalkContinue, nil
	})
	return found
}

func autoLinkSegment(link *ast.AutoLink, source []byte) gmtext.Segment {
	label := link.Label(source)
	at := cap(source) - cap(label)
	return gmtext.NewSegment(at, at+len(label))
}

type compactRead struct {
	nodes        []*Node
	err          error
	diverged     bool
	over         bool
	capped       int
	materialized int
	sourceBytes  int
}

// readCompact is parseInlineWithDefinitions' read of the writing compact and table stand for,
// compared lazily with signature: the compact bytes are parsed with the run table, the values the
// signature compares get each run they hold at its true length within the signature's own count of
// backticks, the tree is moved onto that logical source and converted as the full read converts it.
func readCompact(compact []byte, table *compactRuns, labels, signature []string, reader inlineReader) (read compactRead) {
	source := compact
	parse := reader.run
	if len(labels) > 0 {
		source = []byte(WithStandInDefinitions(string(compact), labels))
		parse = reader.withDefinitions
	}
	read.sourceBytes = len(source)
	context := parser.NewContext()
	context.Set(compactRunsKey, table)
	sources := map[ast.Node]linkValueSources{}
	context.Set(linkValueSourcesKey, linkValueSourceObserver(func(node ast.Node, observed linkValueSources) {
		sources[node] = observed
	}))
	root, err := parseSource(parse, source, context)
	read.diverged = context.Get(flankingDivergenceKey) != nil
	if err != nil {
		read.err = err
		return read
	}
	budget, longest := signatureBackticks(signature)
	plan := newExpansionPlan(table, budget, longest)
	if first := root.FirstChild(); first != nil {
		var walk func(node ast.Node, inImage bool)
		walk = func(node ast.Node, inImage bool) {
			switch current := node.(type) {
			case *ast.Text:
				if !inImage {
					plan.compared(current.Segment)
				}
			case *ast.RawHTML:
				if !inImage {
					for index := range current.Segments.Len() {
						plan.compared(current.Segments.At(index))
					}
				}
			case *ast.AutoLink:
				if !inImage {
					plan.compared(autoLinkSegment(current, source))
				}
			case *ast.Link:
				if !inImage {
					if certainlyCompared(current, source) {
						plan.sources(sources[current], plan.compared, true)
					} else {
						plan.sources(sources[current], plan.mayCompare, true)
					}
				}
			case *ast.Image:
				if !inImage {
					plan.sources(sources[current], plan.compared, false)
				}
				inImage = true
			}
			for child := node.FirstChild(); child != nil; child = child.NextSibling() {
				walk(child, inImage)
			}
		}
		walk(first, false)
	}
	read.capped = plan.capped
	if plan.over {
		read.over = true
		return read
	}
	logical := plan.build(source)
	read.materialized = len(logical.bytes)
	if err := moveOnto(root, sources, source, logical); err != nil {
		read.err = err
		return read
	}
	read.nodes, read.err = convertCompactRead(root, logical.bytes, len(labels) > 0)
	return read
}

// moveOnto moves every source offset root holds from the compact source onto logical: text and raw
// HTML segments, an autolink's label, every block's lines, the lines the parse recorded on the root,
// and each link's and image's values, read again from their segments.
func moveOnto(root ast.Node, sources map[ast.Node]linkValueSources, compact []byte, logical logicalSource) error {
	var failed error
	moved := func(segment gmtext.Segment) gmtext.Segment {
		result, ok := logical.segment(segment)
		if !ok && failed == nil {
			failed = fmt.Errorf("segment %v is bounded at a widened run's third byte", segment)
		}
		return result
	}
	var autolinks []*ast.AutoLink
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if node.Type() != ast.TypeInline {
			lines := node.Lines()
			for index := range lines.Len() {
				lines.Set(index, moved(lines.At(index)))
			}
		}
		switch current := node.(type) {
		case *ast.Text:
			current.Segment = moved(current.Segment)
		case *ast.RawHTML:
			for index := range current.Segments.Len() {
				current.Segments.Set(index, moved(current.Segments.At(index)))
			}
		case *ast.AutoLink:
			autolinks = append(autolinks, current)
		case *ast.Link:
			if observed, ok := sources[current]; ok {
				current.Destination, current.Title = movedValues(observed, logical.bytes, moved, current.Destination, current.Title)
			}
		case *ast.Image:
			if observed, ok := sources[current]; ok {
				current.Destination, current.Title = movedValues(observed, logical.bytes, moved, current.Destination, current.Title)
			}
		}
		return ast.WalkContinue, nil
	})
	for _, link := range autolinks {
		replaced := ast.NewAutoLink(link.AutoLinkType, ast.NewTextSegment(moved(autoLinkSegment(link, compact))))
		replaced.Protocol = link.Protocol
		for _, attribute := range link.Attributes() {
			replaced.SetAttribute(attribute.Name, attribute.Value)
		}
		link.Parent().ReplaceChild(link.Parent(), link, replaced)
	}
	if recorded, ok := root.AttributeString(string(untrimmedLinesAttr)); ok {
		lines := map[int]gmtext.Segment{}
		for start, line := range recorded.(map[int]gmtext.Segment) {
			lines[moved(gmtext.NewSegment(start, start)).Start] = moved(line)
		}
		root.SetAttribute(untrimmedLinesAttr, lines)
	}
	if recorded, ok := root.AttributeString(string(htmlFlowLinesAttr)); ok {
		if kinds, _ := recorded.(map[int]ast.HTMLBlockType); kinds != nil {
			lines := map[int]ast.HTMLBlockType{}
			for start, kind := range kinds {
				lines[moved(gmtext.NewSegment(start, start)).Start] = kind
			}
			root.SetAttribute(htmlFlowLinesAttr, lines)
		}
	}
	return failed
}

func movedValues(sources linkValueSources, logical []byte, moved func(gmtext.Segment) gmtext.Segment, destination, title []byte) ([]byte, []byte) {
	if sources.Reference {
		return destination, title
	}
	destination, title = nil, nil
	if sources.HasDestination {
		segment := moved(sources.Destination)
		destination = segment.Value(logical)
	}
	if sources.Title != nil {
		for index := range sources.Title.Len() {
			segment := moved(sources.Title.At(index))
			title = append(title, segment.Value(logical)...)
		}
	}
	return destination, title
}

// convertCompactRead is the end of readInline, or of parseInlineWithDefinitions where definitions
// were read, on the moved tree and its logical source.
func convertCompactRead(root ast.Node, source []byte, definitions bool) (nodes []*Node, err error) {
	defer recoverPanic(&nodes, &err, "reading inline markdown")
	if definitions {
		first, ok := root.FirstChild().(*ast.Paragraph)
		if !ok {
			return nil, fmt.Errorf("%w: inline markdown does not read as a paragraph", ErrSchema)
		}
		paragraph, err := convert(first, source, 1, footnoteLabels(root))
		if err != nil {
			return nil, err
		}
		sortNodeMarks(paragraph)
		return paragraph.Children, nil
	}
	dropHTMLFlowLines(root)
	if root.ChildCount() > 1 {
		return nil, fmt.Errorf("%w: inline markdown forms %d paragraphs", ErrSchema, root.ChildCount())
	}
	if root.ChildCount() == 0 {
		return nil, nil
	}
	if dropped := textOutside(root.FirstChild(), source); dropped != "" {
		return nil, fmt.Errorf("%w: inline markdown holds text outside its paragraph, %q, which would be lost", ErrSchema, dropped)
	}
	paragraph, err := convert(root.FirstChild(), source, 1, nil)
	if err != nil {
		return nil, err
	}
	sortNodeMarks(paragraph)
	return paragraph.Children, nil
}

// readBackDepth is readsBackUnder's depth for a writing with no container prefix, from read, which
// answers whether the writing reads back under a reader variant and whether it diverged.
func readBackDepth(source string, read func(delimiterRules) (bool, bool)) int {
	reads, diverged := read(editorRules)
	if !reads {
		return 0
	}
	if strings.Contains(source, "~") {
		if reads, diverged = read(storedRules); !reads {
			return 1
		}
	}
	if diverged {
		if reads, _ = read(flankingRules); !reads {
			return 2
		}
	}
	return readBackReaderCount
}

// The compact read of every recorded writing, its generated runs compressed, reads back under each
// reader variant exactly where the full writing's read does, to the same nodes, error and
// divergence, and gives the same depth, while it builds no logical source past the compact bytes and
// the signature's own backticks; a read it refuses on that count is one the full read refuses too.
func TestCompactReadBackMatchesTheFullRead(t *testing.T) {
	counts := map[string]int{}
	full := map[delimiterRules]inlineReader{editorRules: inlineMarkdown, storedRules: storedMarkdown, flankingRules: flankingMarkdown}
	compacts := map[delimiterRules]inlineReader{}
	for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
		compacts[rules] = compactInlineReader(rules)
	}
	check := func(name string, nodes []*Node, written []byte, fences []oracleFence) {
		compact, table := compactWriting(written, fences)
		labels, signature := referencedLabels(nodes), inlineSignature(nodes)
		budget, _ := signatureBackticks(signature)
		if len(table.runs) > 0 {
			counts["compressed_writings"]++
		}
		for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
			fullNodes, fullDiverged, fullErr := parseInlineWithDefinitions(string(written), labels, full[rules])
			fullReads := fullErr == nil && slices.Equal(inlineSignature(fullNodes), signature)
			read := readCompact(compact, table, labels, signature, compacts[rules])
			reads := !read.over && read.err == nil && slices.Equal(inlineSignature(read.nodes), signature)
			counts["reads"]++
			if read.over {
				counts["over_budget"]++
			}
			counts["capped_runs"] += read.capped
			if reads != fullReads || read.diverged != fullDiverged {
				counts["verdict_differences"]++
				t.Errorf("%s rules %d: compact reads %t diverged %t (over %t, error %v), full reads %t diverged %t (error %v); writing %.500q; compact %.500q; runs %v",
					name, rules, reads, read.diverged, read.over, read.err, fullReads, fullDiverged, fullErr, written, compact, table.runs)
				continue
			}
			if !read.over {
				compactJSON, _ := json.Marshal(read.nodes)
				fullJSON, _ := json.Marshal(fullNodes)
				if !bytes.Equal(compactJSON, fullJSON) || fmt.Sprint(read.err) != fmt.Sprint(fullErr) {
					counts["read_differences"]++
					t.Errorf("%s rules %d: compact read %s (%v), full read %s (%v); writing %.500q", name, rules, compactJSON, read.err, fullJSON, fullErr, written)
				}
				if read.capped == 0 && read.materialized > read.sourceBytes+budget {
					counts["over_materialized"]++
					t.Errorf("%s rules %d: built %d logical bytes from %d source bytes and %d signature backticks", name, rules, read.materialized, read.sourceBytes, budget)
				}
				counts["materialized_bytes"] += read.materialized
			}
			counts["full_bytes"] += len(written)
			counts["compact_bytes"] += len(compact)
		}
		fullDepth := readBackDepth(string(written), func(rules delimiterRules) (bool, bool) {
			parsed, diverged, err := parseInlineWithDefinitions(string(written), labels, full[rules])
			return err == nil && slices.Equal(inlineSignature(parsed), signature), diverged
		})
		compactDepth := readBackDepth(string(written), func(rules delimiterRules) (bool, bool) {
			read := readCompact(compact, table, labels, signature, compacts[rules])
			return !read.over && read.err == nil && slices.Equal(inlineSignature(read.nodes), signature), read.diverged
		})
		if fullDepth != compactDepth {
			counts["depth_differences"]++
			t.Errorf("%s: compact depth %d, full depth %d; writing %.500q", name, compactDepth, fullDepth, written)
		}
		counts["writings"]++
	}
	five := strings.Repeat("`", 5)
	for _, row := range []struct {
		name, written string
		fences        []oracleFence
	}{
		{"alt-three-beside-five", "![a```b](x)**" + five + "p``q" + five + "**" + five + " ````x " + five,
			[]oracleFence{{13, 22, 5}, {29, 41, 5}}},
		{"alt-five-beside-cross-node-five", "![a`````b](x)**" + five + " `` " + five + "**``` `` ```",
			[]oracleFence{{15, 24, 5}, {31, 38, 3}}},
		{"escaped-backtick-beside-five", "![a```b](x)**\\`" + five + "p`q" + five + "**" + five + " ````x " + five,
			[]oracleFence{{15, 23, 5}, {30, 42, 5}}},
	} {
		written := []byte(row.written)
		nodes, err := ParseInline(row.written, nil)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		check(row.name, nodes, written, row.fences)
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
				fences, located := oracleSpans(block.Children, writing.spelling, writing.written)
				if !located {
					counts["unlocated"]++
					continue
				}
				check(sample.name, block.Children, writing.written, fences)
			}
		}
	}
	recorded, _ := json.Marshal(counts)
	fmt.Println("COMPACT_READ_COUNTS=" + string(recorded))
}
