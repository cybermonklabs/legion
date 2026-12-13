package pmdoc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// compactInlineReader is newInlineReader(rules) with goldmark's code-span parser replaced by type by
// codeSpanParser, alone and with footnote definitions.
func compactInlineReader(rules delimiterRules) inlineReader {
	options := func() []parser.Option {
		codeSpanType := reflect.TypeOf(parser.NewCodeSpanParser())
		inline := inlineParsers(rules)
		for index, prioritized := range inline {
			if reflect.TypeOf(prioritized.Value) == codeSpanType {
				inline[index].Value = codeSpanParser{}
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

func autoLinkSegment(link *ast.AutoLink, source []byte) gmtext.Segment {
	label := link.Label(source)
	at := cap(source) - cap(label)
	return gmtext.NewSegment(at, at+len(label))
}

// sentinelCandidates are the code points a sentinel is written with, in the order they are tried.
// None is ASCII, whitespace or a surrogate, so the conversion reads one only as a character of the
// value it is copied into: it never escapes, trims, splits or decodes it.
var sentinelCandidates = [][2]rune{{0xE000, 0xF8FF}, {0xF0000, 0xFFFFD}, {0x100000, 0x10FFFD}, {0x100, 0xD7FF}, {0xF900, 0xEFFFF}}

// sentinelRune is the first candidate that source, the characters its references decode to and
// signature all lack, so that every one the conversion leaves in a value opens or closes a
// sentinel. ok is false only where they hold every candidate.
func sentinelRune(source []byte, signature []string) (lead rune, ok bool) {
	visit := func(each func(rune) bool) bool {
		for at := 0; at < len(source); {
			char, size := utf8.DecodeRune(source[at:])
			if !each(char) {
				return false
			}
			if source[at] == '&' {
				if _, characters, found := characterReferenceAt(source, at); found {
					for _, decoded := range characters {
						if !each(decoded) {
							return false
						}
					}
				}
			}
			at += size
		}
		for _, entry := range signature {
			for _, char := range entry {
				if !each(char) {
					return false
				}
			}
		}
		return true
	}
	first := sentinelCandidates[0][0]
	if visit(func(char rune) bool { return char != first }) {
		return first, true
	}
	present := map[rune]bool{}
	visit(func(char rune) bool {
		present[char] = true
		return true
	})
	for _, candidates := range sentinelCandidates {
		for char := candidates[0]; char <= candidates[1]; char++ {
			if !present[char] && !unicode.IsSpace(char) {
				return char, true
			}
		}
	}
	return 0, false
}

// markedSource is a compact source with each run a value holds written as one real backtick, then a
// sentinel for the rest of the run's backticks: the lead rune, their count in decimal, the lead
// rune. The first backtick stays real so that a backslash before the run escapes it as it escapes
// the full run's first. A run nothing copies into a value, a code span's fence, keeps its three
// compact bytes.
type markedSource struct {
	bytes []byte
	lead  []byte
	// ats is the compact offset of each run written with a sentinel, in order; firsts and ends are
	// where its second byte and its end land in bytes.
	ats, firsts, ends []int
}

func appendSentinel(marked, lead []byte, count int) []byte {
	marked = append(marked, lead...)
	marked = strconv.AppendInt(marked, int64(count), 10)
	return append(marked, lead...)
}

func markSource(source []byte, table *compactRuns, valued []bool, lead rune) markedSource {
	marked := markedSource{lead: utf8.AppendRune(nil, lead)}
	size := len(source)
	for index := range table.runs {
		if valued[index] {
			size += 2*len(marked.lead) + 20
		}
	}
	marked.bytes = make([]byte, 0, size)
	at := 0
	for index, run := range table.runs {
		if !valued[index] {
			continue
		}
		marked.bytes = append(marked.bytes, source[at:run.at]...)
		marked.ats = append(marked.ats, run.at)
		marked.bytes = append(marked.bytes, '`')
		marked.firsts = append(marked.firsts, len(marked.bytes))
		marked.bytes = appendSentinel(marked.bytes, marked.lead, run.length-1)
		marked.ends = append(marked.ends, len(marked.bytes))
		at = run.at + 3
	}
	marked.bytes = append(marked.bytes, source[at:]...)
	return marked
}

// offset is where compact offset at lands in the marked source; a run's third byte stands for every
// backtick past its second and lands nowhere.
func (m markedSource) offset(at int) (int, bool) {
	index := sort.SearchInts(m.ats, at) - 1
	if index < 0 {
		return at, true
	}
	switch at - m.ats[index] {
	case 1:
		return m.firsts[index], true
	case 2:
		return 0, false
	}
	return m.ends[index] + at - (m.ats[index] + 3), true
}

// valueSegments is every segment of root whose bytes the conversion copies into a value: texts, raw
// HTML, autolink labels, and the link and image destinations and titles the parse materialized.
func valueSegments(root ast.Node, source []byte, sources map[ast.Node]linkValueSources) []gmtext.Segment {
	var segments []gmtext.Segment
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch current := node.(type) {
		case *ast.Text:
			segments = append(segments, current.Segment)
		case *ast.RawHTML:
			for index := range current.Segments.Len() {
				segments = append(segments, current.Segments.At(index))
			}
		case *ast.AutoLink:
			segments = append(segments, autoLinkSegment(current, source))
		case *ast.Link, *ast.Image:
			observed, ok := sources[node]
			if !ok || observed.Reference {
				break
			}
			if observed.HasDestination {
				segments = append(segments, observed.Destination)
			}
			if observed.Title != nil {
				for index := range observed.Title.Len() {
					segments = append(segments, observed.Title.At(index))
				}
			}
		}
		return ast.WalkContinue, nil
	})
	return segments
}

// valuedRuns marks each run whose bytes past its first a value segment holds. A run whose first
// byte alone is a value's, a backslash's escaped backtick before a code span's opener, keeps its
// compact bytes: the opener is no value, and the conversion reads the byte before a code span's
// text as the fence's backtick it is. ok is false where a segment is bounded at a run's third
// byte.
func valuedRuns(table *compactRuns, segments []gmtext.Segment) (valued []bool, ok bool) {
	valued = make([]bool, len(table.runs))
	for _, segment := range segments {
		index := sort.Search(len(table.runs), func(index int) bool { return table.runs[index].at+3 > segment.Start })
		for ; index < len(table.runs) && table.runs[index].at < segment.Stop; index++ {
			run := table.runs[index]
			if segment.Start == run.at+2 || segment.Stop == run.at+2 {
				return nil, false
			}
			if segment.Stop > run.at+1 {
				valued[index] = true
			}
		}
	}
	return valued, true
}

func TestValuedRunsLeaveConsumedOpenersAsBackticks(t *testing.T) {
	table := &compactRuns{runs: []compactRun{{at: 1, length: 6}}}
	valued, ok := valuedRuns(table, []gmtext.Segment{gmtext.NewSegment(0, 2)})
	if !ok || valued[0] {
		t.Fatalf("escaped first backtick values the consumed opener: %v, %t", valued, ok)
	}
	valued, ok = valuedRuns(table, []gmtext.Segment{gmtext.NewSegment(2, 4)})
	if !ok || !valued[0] {
		t.Fatalf("literal run tail is not valued: %v, %t", valued, ok)
	}
}

type compactRead struct {
	nodes    []*Node
	err      error
	diverged bool
	lead     []byte
	// marked is the size of the marked source the conversion read, and source the compact source's.
	marked, source int
	// valued is how many runs were written with a sentinel, and labels how many transformed autolink
	// labels holding one were decoded again.
	valued, labels int
}

var errThirdByte = errors.New("a value is bounded at a compact run's third byte")

// readCompact is parseInlineWithDefinitions' read of the writing compact and table stand for: the
// compact bytes are parsed with the run table, every value is moved onto the marked source, where
// each run it holds is written with a sentinel standing for its true length, and the tree is
// converted there as the full read converts it. Its values hold sentinels in place of runs, which
// matchesSignature compares without writing them out.
func readCompact(compact []byte, table *compactRuns, labels, signature []string, reader inlineReader) (read compactRead) {
	source := compact
	parse := reader.run
	if len(labels) > 0 {
		source = []byte(WithStandInDefinitions(string(compact), labels))
		parse = reader.withDefinitions
	}
	read.source = len(source)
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
	valued, ok := valuedRuns(table, valueSegments(root, source, sources))
	if !ok {
		read.err = errThirdByte
		return read
	}
	lead, ok := sentinelRune(source, signature)
	if !ok {
		read.err = errors.New("the source and the signature hold every sentinel candidate")
		return read
	}
	marked := markSource(source, table, valued, lead)
	read.lead, read.marked, read.valued = marked.lead, len(marked.bytes), len(marked.ats)
	if read.labels, err = moveOnto(root, sources, source, marked); err != nil {
		read.err = err
		return read
	}
	read.nodes, read.err = convertCompactRead(root, marked.bytes, len(labels) > 0)
	return read
}

// moveOnto moves every source offset root holds from the compact source onto the marked one: node
// positions, text and raw HTML segments, autolinks' labels, every block's lines, the lines the
// parse recorded on the root, and each link's and image's values, read again from their segments.
// A transformed autolink's decoded label is decoded again from its moved bytes, as the transform
// decoded it from the source's; it reports how many of those held a sentinel.
func moveOnto(root ast.Node, sources map[ast.Node]linkValueSources, compact []byte, marked markedSource) (labels int, err error) {
	moved := func(segment gmtext.Segment) gmtext.Segment {
		start, startOK := marked.offset(segment.Start)
		stop, stopOK := marked.offset(segment.Stop)
		if (!startOK || !stopOK) && err == nil {
			err = errThirdByte
		}
		segment.Start, segment.Stop = start, stop
		return segment
	}
	var autolinks []*ast.AutoLink
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if position := node.Pos(); position >= 0 {
			node.SetPos(moved(gmtext.NewSegment(position, position)).Start)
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
				current.Destination, current.Title = movedValues(observed, marked.bytes, moved, current.Destination, current.Title)
			}
		case *ast.Image:
			if observed, ok := sources[current]; ok {
				current.Destination, current.Title = movedValues(observed, marked.bytes, moved, current.Destination, current.Title)
			}
		}
		return ast.WalkContinue, nil
	})
	for _, link := range autolinks {
		segment := moved(autoLinkSegment(link, compact))
		replaced := ast.NewAutoLink(link.AutoLinkType, ast.NewTextSegment(segment))
		replaced.Protocol = link.Protocol
		replaced.SetPos(link.Pos())
		for _, attribute := range link.Attributes() {
			replaced.SetAttribute(attribute.Name, attribute.Value)
		}
		if _, decoded := link.AttributeString(decodedLabelAttr); decoded {
			label := segment.Value(marked.bytes)
			replaced.SetAttributeString(decodedLabelAttr, decodeMarkdownText(label))
			if bytes.Contains(label, marked.lead) {
				labels++
			}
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
	return labels, err
}

func movedValues(sources linkValueSources, marked []byte, moved func(gmtext.Segment) gmtext.Segment, destination, title []byte) ([]byte, []byte) {
	if sources.Reference {
		return destination, title
	}
	destination, title = nil, nil
	if sources.HasDestination {
		segment := moved(sources.Destination)
		destination = segment.Value(marked)
	}
	if sources.Title != nil {
		for index := range sources.Title.Len() {
			segment := moved(sources.Title.At(index))
			title = append(title, segment.Value(marked)...)
		}
	}
	return destination, title
}

// convertCompactRead is the end of readInline, or of parseInlineWithDefinitions where definitions
// were read, on the moved tree and its marked source.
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

// matchesValue reports whether got, a value holding sentinels, is want: each sentinel matches as
// many backticks as it counts, and every other byte itself. It reads each byte of both once and
// writes nothing out.
func matchesValue(got, want string, lead string) bool {
	at := 0
	for index := 0; index < len(got); {
		if strings.HasPrefix(got[index:], lead) {
			digits := got[index+len(lead):]
			end := strings.Index(digits, lead)
			count, err := strconv.Atoi(digits[:max(end, 0)])
			if end < 0 || err != nil || at+count > len(want) {
				return false
			}
			for offset := range count {
				if want[at+offset] != '`' {
					return false
				}
			}
			index += 2*len(lead) + end
			at += count
			continue
		}
		if at == len(want) || got[index] != want[at] {
			return false
		}
		index++
		at++
	}
	return at == len(want)
}

// matchesSignature is slices.Equal(inlineSignature(nodes), signature) for nodes holding sentinels.
func matchesSignature(nodes []*Node, signature []string, lead []byte) bool {
	got := inlineSignature(nodes)
	if len(got) != len(signature) {
		return false
	}
	for index := range got {
		if !matchesValue(got[index], signature[index], string(lead)) {
			return false
		}
	}
	return true
}

// expandSentinels writes out every sentinel in data as its backticks. Only the test does this, to
// compare a compact read's whole nodes with the full read's.
func expandSentinels(data, lead []byte) []byte {
	if len(lead) == 0 {
		return data
	}
	var expanded []byte
	for {
		start := bytes.Index(data, lead)
		if start < 0 {
			return append(expanded, data...)
		}
		end := bytes.Index(data[start+len(lead):], lead)
		count, _ := strconv.Atoi(string(data[start+len(lead) : start+len(lead)+end]))
		expanded = append(expanded, data[:start]...)
		expanded = append(expanded, bytes.Repeat([]byte("`"), count)...)
		data = data[start+2*len(lead)+end:]
	}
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

// compactReadRows are writings, each with the runs its fences touch compressed, that hold a run in
// every kind of value: stray in text after a backslash and without one, in a link's destination,
// title and angle destination, in raw HTML, in an angle autolink, in a bare www address, in one a
// character reference spells, which the transform links with its label decoded, and beside the
// sentinel's first candidate written as itself and as a reference.
func compactReadRows() []struct {
	name, written string
	fences        []oracleFence
} {
	five, six := strings.Repeat("`", 5), strings.Repeat("`", 6)
	at := func(written string) []oracleFence {
		var fences []oracleFence
		for index := 0; index < len(written); {
			if written[index] != '`' {
				index++
				continue
			}
			start := index
			for index < len(written) && written[index] == '`' {
				index++
			}
			if index-start >= 4 {
				fences = append(fences, oracleFence{start, start, index - start})
			}
		}
		return fences
	}
	rows := []struct {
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
	for _, row := range []struct{ name, written string }{
		{"escaped-stray-run", "x \\" + six + " y"},
		{"stray-run", "x " + six + " y"},
		{"run-in-destination", "[a](/" + five + ")"},
		{"run-in-title", "[a](/u \"t " + five + " u\")"},
		{"run-in-angle-destination", "[a](<" + five + " x>)"},
		{"run-in-raw-html", "<i title=\"" + five + "\">x</i>"},
		{"run-in-angle-autolink", "<https://e.x/" + five + ">"},
		{"run-in-www-address", "www.example.com/" + five + "x y"},
		{"run-in-transformed-address", "www&#46;example.com/" + five + "x y"},
		{"lead-written", "\ue0003\ue000 x " + six + " y"},
		{"lead-referenced", "&#xE000;3&#xE000; x " + six + " y"},
		{"run-in-image-alt-source-title", "![a " + five + " b](/" + six + " \"t " + six + "`\") x"},
		{"run-beside-footnote-reference", "x [^a] " + six + " y [^a]"},
		{"nested-label-985", "[" + strings.Repeat("x", 985) + five + "z" + five + "[[a](/u)]]"},
		{"nested-label-986", "[" + strings.Repeat("x", 986) + five + "z" + five + "[[a](/u)]]"},
		{"nested-label-987", "[" + strings.Repeat("x", 987) + five + "z" + five + "[[a](/u)]]"},
	} {
		rows = append(rows, struct {
			name, written string
			fences        []oracleFence
		}{row.name, row.written, at(row.written)})
	}
	return rows
}

// The compact read of every recorded writing and every row, its runs compressed, reads back under
// each reader variant exactly where the full writing's read does, with the same divergence and the
// same depth, and its nodes, their sentinels written out, are the full read's nodes. Nothing in it
// is capped or refused: each value is compared whole, its runs at their true length, without writing
// them out.
func TestCompactReadBackMatchesTheFullRead(t *testing.T) {
	counts := map[string]int{}
	full := map[delimiterRules]inlineReader{editorRules: inlineMarkdown, storedRules: storedMarkdown, flankingRules: flankingMarkdown}
	compacts := map[delimiterRules]inlineReader{}
	for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
		compacts[rules] = compactInlineReader(rules)
	}
	maxRatio := 0.0
	check := func(name string, nodes []*Node, written []byte, fences []oracleFence) {
		compact, table := compactWriting(written, fences)
		labels, signature := referencedLabels(nodes), inlineSignature(nodes)
		if len(table.runs) > 0 {
			counts["compressed_writings"]++
		}
		root, err := parseSource(inlineMarkdown.run, written, parser.NewContext())
		if err == nil {
			_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
				link, ok := node.(*ast.AutoLink)
				if !entering || !ok {
					return ast.WalkContinue, nil
				}
				if decoded, ok := link.AttributeString(decodedLabelAttr); ok {
					counts["transformed_autolinks"]++
					if decodeMarkdownText(link.Label(written)) != decoded.(string) {
						counts["label_formula_differences"]++
						t.Errorf("%s: the transform's label %q is not its bytes decoded, %q", name, decoded, decodeMarkdownText(link.Label(written)))
					}
				}
				return ast.WalkContinue, nil
			})
		}
		reads := map[delimiterRules]compactRead{}
		for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
			fullNodes, fullDiverged, fullErr := parseInlineWithDefinitions(string(written), labels, full[rules])
			fullReads := fullErr == nil && slices.Equal(inlineSignature(fullNodes), signature)
			read := readCompact(compact, table, labels, signature, compacts[rules])
			reads[rules] = read
			compactReads := read.err == nil && matchesSignature(read.nodes, signature, read.lead)
			counts["reads"]++
			counts["valued_runs"] += read.valued
			counts["decoded_labels_with_sentinels"] += read.labels
			if errors.Is(read.err, errThirdByte) {
				counts["third_byte_values"]++
			}
			if compactReads != fullReads || read.diverged != fullDiverged {
				counts["verdict_differences"]++
				t.Errorf("%s rules %d: compact reads %t diverged %t (error %v), full reads %t diverged %t (error %v); writing %.500q; compact %.500q; runs %v",
					name, rules, compactReads, read.diverged, read.err, fullReads, fullDiverged, fullErr, written, compact, table.runs)
				continue
			}
			if (read.err == nil) != (fullErr == nil) {
				counts["error_differences"]++
				t.Errorf("%s rules %d: compact error %v, full error %v; writing %.500q", name, rules, read.err, fullErr, written)
				continue
			}
			if read.err == nil {
				compactJSON, _ := json.Marshal(read.nodes)
				fullJSON, _ := json.Marshal(fullNodes)
				if expanded := expandSentinels(compactJSON, read.lead); !bytes.Equal(expanded, fullJSON) {
					counts["read_differences"]++
					t.Errorf("%s rules %d: compact read %s, full read %s; writing %.500q", name, rules, expanded, fullJSON, written)
				}
				counts["marked_bytes"] += read.marked
				if read.source > 0 {
					maxRatio = max(maxRatio, float64(read.marked)/float64(read.source))
				}
			}
			counts["full_bytes"] += len(written)
			counts["compact_bytes"] += len(compact)
		}
		fullDepth := readBackDepth(string(written), func(rules delimiterRules) (bool, bool) {
			parsed, diverged, err := parseInlineWithDefinitions(string(written), labels, full[rules])
			return err == nil && slices.Equal(inlineSignature(parsed), signature), diverged
		})
		compactDepth := readBackDepth(string(written), func(rules delimiterRules) (bool, bool) {
			read := reads[rules]
			return read.err == nil && matchesSignature(read.nodes, signature, read.lead), read.diverged
		})
		if fullDepth != compactDepth {
			counts["depth_differences"]++
			t.Errorf("%s: compact depth %d, full depth %d; writing %.500q", name, compactDepth, fullDepth, written)
		}
		counts["writings"]++
	}
	for _, row := range compactReadRows() {
		nodes, err := ParseInline(row.written, nil)
		if strings.Contains(row.written, "[^a]") {
			var doc *Node
			if doc, err = Parse(row.written + "\n\n[^a]: note\n"); err == nil {
				nodes = doc.Children[0].Children
			}
		}
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		before := counts["valued_runs"]
		check(row.name, nodes, []byte(row.written), row.fences)
		if counts["valued_runs"] == before && !strings.HasPrefix(row.name, "alt-") && !strings.HasPrefix(row.name, "escaped-backtick") && !strings.HasPrefix(row.name, "nested-label") {
			t.Errorf("%s: no run was written with a sentinel", row.name)
		}
	}
	if counts["decoded_labels_with_sentinels"] == 0 {
		t.Errorf("no transformed autolink's label held a sentinel")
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
	fmt.Printf("COMPACT_READ_MAX_MARKED_RATIO=%.3f\n", maxRatio)
}

// A value is matched against the signature's backticks by each sentinel's count, never written out:
// one fewer or one more backtick, a sentinel without its closing lead, or a sentinel's digits that
// are not a number all fail to match.
func TestMatchesValueReadsSentinelsByTheirCount(t *testing.T) {
	lead := string(rune(0xE000))
	sentinel := func(count string) string { return lead + count + lead }
	for _, test := range []struct {
		got, want string
		matches   bool
	}{
		{"a`" + sentinel("4") + "b", "a`````b", true},
		{"a`" + sentinel("4") + "b", "a````b", false},
		{"a`" + sentinel("4") + "b", "a``````b", false},
		{"a`" + sentinel("4"), "a`````", true},
		{"a`" + lead + "4b", "a`````b", false},
		{"a`" + sentinel("x") + "b", "a`b", false},
		{sentinel("0"), "", true},
		{"ab", "a", false},
		{"a", "ab", false},
	} {
		if matches := matchesValue(test.got, test.want, lead); matches != test.matches {
			t.Errorf("matchesValue(%q, %q) = %t, want %t", test.got, test.want, matches, test.matches)
		}
	}
}

func TestConsumedOpenerTailMatchesTheFullReading(t *testing.T) {
	written := []byte("\\````x\ny```")
	compact, table := compactWriting(written, []oracleFence{{1, 1, 4}})
	for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
		full := newInlineReader(rules)
		nodes, _, err := parseInlineWithDefinitions(string(written), nil, full)
		if err != nil {
			t.Fatal(err)
		}
		read := readCompact(compact, table, nil, inlineSignature(nodes), compactInlineReader(rules))
		got, _ := json.Marshal(read.nodes)
		want, _ := json.Marshal(nodes)
		if read.err != nil || !bytes.Equal(expandSentinels(got, read.lead), want) {
			t.Errorf("rules %d: compact %s (%v), full %s", rules, expandSentinels(got, read.lead), read.err, want)
		}
	}
}
