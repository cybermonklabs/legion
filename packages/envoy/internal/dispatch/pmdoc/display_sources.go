package pmdoc

import (
	"bytes"
	"encoding/binary"
	"math"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"
	gmtext "github.com/yuin/goldmark/text"
)

// DisplaySourceRange is a half-open byte range in the original Markdown.
// An empty range means that the node has no source.
type DisplaySourceRange struct {
	From, To int
}

// DisplaySourceRun starts at a UTF-16 offset in the served textblock and a byte
// offset in the original Markdown. A regular run maps each byte to one character.
// In a Single run all ByteLen bytes belong to one character, as with an escape,
// a character reference, or a multi-byte character.
type DisplaySourceRun struct {
	Offset   int
	ByteFrom int
	ByteLen  int
	Single   bool
}

// DisplaySources records the source ranges of the served tree. Blocks follows
// the order of the document's top-level children. Textblocks follows the order
// of the tree's paragraphs, headings, and code blocks, including empty ones.
// An entirely literal fallback has no sources.
type DisplaySources struct {
	Blocks     []DisplaySourceRange
	Textblocks [][]DisplaySourceRun
}

// ReadForDisplayWithSources reads the display tree and its source ranges.
func ReadForDisplayWithSources(markdown string, mode DisplayMode) (*Node, DisplaySources) {
	var recorder displaySourceReader
	doc := displayModeSteps(readForDisplay(markdown, mode, unvisitedDisplay{}, &recorder), mode)
	return doc, recorder.finish(doc)
}

// displaySourceReader records the offsets of one conversion. base is the
// position of the slice being converted within the normalized document.
// Every method the conversion calls is a no-op on a nil reader, which is
// how a read that wants no sources converts.
type displaySourceReader struct {
	base       int
	changes    []displayOffsetChange
	change     int
	blocks     []DisplaySourceRange
	textblocks []recordedDisplayTextblock
	literal    bool
}

type displayOffsetChange struct {
	end, delta int // End in the normalized document, then original minus normalized.
}

type recordedDisplayTextblock struct {
	node *Node
	runs []DisplaySourceRun
}

// normalize records only the edits that move a byte boundary, starting with
// the removed leading mark. The reader makes the parsed bytes with
// text.WithoutLeadingMark, LineFeeds and nulAsReplacement.
func (r *displaySourceReader) normalize(markdown string, mark int) {
	if r == nil {
		return
	}
	delta := mark
	if mark != 0 {
		r.changes = append(r.changes, displayOffsetChange{0, mark})
	}
	for i := mark; i < len(markdown); i++ {
		switch markdown[i] {
		case '\r':
			if i+1 < len(markdown) && markdown[i+1] == '\n' {
				end := i + 1 - delta
				delta++
				r.changes = append(r.changes, displayOffsetChange{end, delta})
				i++
			}
		case 0:
			delta -= 2
			r.changes = append(r.changes, displayOffsetChange{i + 1 - delta, delta})
		}
	}
}

func (r *displaySourceReader) original(at int) int {
	at += r.base
	for r.change > 0 && r.changes[r.change-1].end > at {
		r.change--
	}
	for r.change < len(r.changes) && r.changes[r.change].end <= at {
		r.change++
	}
	if r.change != 0 {
		at += r.changes[r.change-1].delta
	}
	return at
}

func (r *displaySourceReader) keepBlock(from, to int) {
	if r == nil {
		return
	}
	var span DisplaySourceRange
	if from >= 0 && to > from {
		span = DisplaySourceRange{r.original(from), r.original(to)}
	}
	r.blocks = append(r.blocks, span)
}

// keepBlocks uses the drawn tree for the starts of the served blocks, but
// also stops at the original block boundaries: DisplayBody may drop a block
// and drawing a refused directive may replace one block with several.
func (r *displaySourceReader) keepBlocks(body []byte, root ast.Node, spans []textRange) {
	if r == nil {
		return
	}
	at := 0
	for block := root.FirstChild(); block != nil; block = block.NextSibling() {
		start := sourceStart(block)
		if start < 0 || start >= len(body) {
			r.keepBlock(-1, -1)
			continue
		}
		for at+1 < len(spans) && spans[at].stop <= start {
			at++
		}
		end := len(body)
		if at < len(spans) && start < spans[at].stop {
			end = spans[at].stop
		}
		for next := block.NextSibling(); next != nil; next = next.NextSibling() {
			if stop := sourceStart(next); stop >= start {
				end = min(end, stop)
				break
			}
		}
		end = start + len(bytes.TrimRight(body[start:end], " \t\n"))
		r.keepBlock(start, end)
	}
}

// keepLiteral records that the read fell back to the document's literal
// text, which has no sources.
func (r *displaySourceReader) keepLiteral() {
	if r != nil {
		r.literal = true
	}
}

// moveBase moves the start of the slice being converted by delta bytes.
func (r *displaySourceReader) moveBase(delta int) {
	if r != nil {
		r.base += delta
	}
}

// spansFor is spans, or where root's blocks stand in body when the caller
// read none: keepBlocks needs them, read before the drawing replaces nodes.
func (r *displaySourceReader) spansFor(body []byte, root ast.Node, spans []textRange) []textRange {
	if r == nil || spans != nil {
		return spans
	}
	return displaySpans(body, root)
}

// keptTextblocks is how many textblocks r holds, for dropTextblocks to go
// back to when the conversion that follows fails.
func (r *displaySourceReader) keptTextblocks() int {
	if r == nil {
		return 0
	}
	return len(r.textblocks)
}

func (r *displaySourceReader) dropTextblocks(kept int) {
	if r != nil {
		clear(r.textblocks[kept:])
		r.textblocks = r.textblocks[:kept]
	}
}

// textRecorder is a recorder of one textblock's pieces, or nil when r is.
func (r *displaySourceReader) textRecorder() *displayTextRecorder {
	if r == nil {
		return nil
	}
	return &displayTextRecorder{source: r}
}

func (r *displaySourceReader) finish(doc *Node) DisplaySources {
	if r.literal {
		return DisplaySources{}
	}
	if len(r.blocks) == 0 {
		// displayDocument supplies a paragraph when the Markdown drew no block.
		r.blocks = append(r.blocks, DisplaySourceRange{})
	}
	out := DisplaySources{Blocks: r.blocks}
	pending := r.textblocks
	if len(pending) != 0 {
		out.Textblocks = make([][]DisplaySourceRun, 0, len(pending))
	}
	var collect func(*Node, *DisplaySourceRange)
	collect = func(node *Node, span *DisplaySourceRange) {
		if IsTextblock(node.Type) {
			var runs []DisplaySourceRun
			if len(pending) != 0 && pending[0].node == node {
				runs = pending[0].runs
				pending = pending[1:]
				if span.From < span.To {
					// Indented code may draw characters on trailing blank lines.
					last := runs[len(runs)-1]
					span.To = max(span.To, last.ByteFrom+last.ByteLen)
				}
			}
			out.Textblocks = append(out.Textblocks, runs)
			return
		}
		for _, child := range node.Children {
			collect(child, span)
		}
	}
	for i, block := range doc.Children {
		collect(block, &out.Blocks[i])
	}
	return out
}

// displayTextRecorder sees one textblock's pieces in the order conversion
// writes them. It keeps UTF-16 offsets across inline marks and joined text.
// Each of its methods is a no-op on a nil recorder.
type displayTextRecorder struct {
	source *displaySourceReader
	offset int
	runs   []DisplaySourceRun
}

func (r *displayTextRecorder) character(char rune, from, to int) {
	if r == nil {
		return
	}
	units := utf16.RuneLen(char)
	offset := r.offset
	r.offset += units
	if from >= to {
		return
	}
	from, to = r.source.original(from), r.source.original(to)
	if from >= to {
		return
	}
	single := units != 1 || to-from != 1
	if !single && len(r.runs) != 0 {
		last := &r.runs[len(r.runs)-1]
		if !last.Single && last.Offset+last.ByteLen == offset && last.ByteFrom+last.ByteLen == from {
			last.ByteLen++
			return
		}
	}
	r.runs = append(r.runs, DisplaySourceRun{offset, from, to - from, single})
}

// advance moves past value, text the conversion writes with no bytes of its own.
func (r *displayTextRecorder) advance(value string) {
	if r != nil {
		r.offset += len16(value)
	}
}

// keep keeps the runs recorded as node's, the textblock they were recorded for.
func (r *displayTextRecorder) keep(node *Node) {
	if r != nil && len(r.runs) != 0 {
		r.source.textblocks = append(r.source.textblocks, recordedDisplayTextblock{node, r.runs})
	}
}

// appendLine appends line to lines, for segments to read once the text the lines
// make is known.
func (r *displayTextRecorder) appendLine(lines *gmtext.Segments, line gmtext.Segment) {
	if r != nil {
		lines.Append(line)
	}
}

func (r *displayTextRecorder) literal(value string, from int) {
	if r == nil {
		return
	}
	for at := 0; at < len(value); {
		char, width := utf8.DecodeRuneInString(value[at:])
		r.character(char, from+at, from+at+width)
		at += width
	}
}

// segment maps decoded bytes to the text's segment. All characters in the
// expansion of one reference share its entire source range.
func (r *displayTextRecorder) segment(value string, seg gmtext.Segment, offsets []int32, source []byte, codePipe bool) {
	if r == nil {
		return
	}
	rawFrom, rawTo := 0, 0
	for at := 0; at < len(value); {
		char, width := utf8.DecodeRuneInString(value[at:])
		if offsets == nil {
			rawFrom, rawTo = at, at+width
		} else if int(offsets[at]) >= 0 {
			end := at + width
			for offsets[end] < 0 {
				end++
			}
			rawFrom, rawTo = int(offsets[at]), int(offsets[end])
		}
		if codePipe && at == 0 && char == '|' && seg.Padding == 0 && seg.Start > 0 && source[seg.Start-1] == '\\' {
			// The table reader split the code span at an escaped pipe and
			// dropped its backslash from the segment, not from the source.
			r.character(char, seg.Start-1, seg.Start+1)
			at += width
			continue
		}
		from := seg.Start + rawFrom - seg.Padding
		to := seg.Start + rawTo - seg.Padding
		switch {
		case rawFrom < seg.Padding:
			// Several columns of a partially consumed tab can survive as spaces.
			if seg.Start > 0 && source[seg.Start-1] == '\t' {
				r.character(char, seg.Start-1, seg.Start)
			} else {
				r.character(char, 0, 0)
			}
		case to <= seg.Stop:
			r.character(char, from, to)
		default:
			// A newline goldmark supplied at EOF has no byte of its own.
			r.character(char, 0, 0)
		}
		at += width
	}
}

func (r *displayTextRecorder) segments(lines *gmtext.Segments, source []byte, value string, skip int, codePipes bool) {
	if r == nil || len(value) == 0 {
		return
	}
	for i := range lines.Len() {
		if len(value) == 0 {
			break
		}
		line := lines.At(i)
		size := line.Len()
		if line.ForceNewline && (line.Start == line.Stop || source[line.Stop-1] != '\n') {
			size++
		}
		if skip >= size {
			skip -= size
			continue
		}
		size = min(len(value), size-skip)
		// A reader that trims a leading character only ever trims one ASCII
		// space or LF from the concatenation.
		pad := min(skip, line.Padding)
		line.Padding -= pad
		line.Start += skip - pad
		r.segment(value[:size], line, nil, source, codePipes)
		value = value[size:]
		skip = 0
	}
}

func (r *displayTextRecorder) autolink(link *ast.AutoLink, label string, source []byte) {
	if r == nil {
		return
	}
	start := link.Pos()
	raw := link.Label(source)
	if !literalAutolink(link, source) {
		start++ // An angle link's position is at '<', not its label.
	}
	var offsets []int32
	if _, transformed := link.AttributeString(decodedLabelAttr); transformed {
		decoded, positions := decodeMarkdown(raw, true)
		if decoded != label {
			// A label that does not stand in one source segment has no safe
			// byte pairing. Its text still advances the following offset.
			r.offset += len16(label)
			return
		}
		offsets = positions
	}
	r.segment(label, gmtext.NewSegment(start, start+len(raw)), offsets, source, false)
}

const displaySourcesVersion = 1

// AppendDisplaySources appends a versioned encoding of the sources to dst.
// A block takes two varints and a run takes three, with the third's low bit
// distinguishing runs of consecutive single bytes from one character.
func AppendDisplaySources(dst []byte, s DisplaySources) []byte {
	dst = append(dst, displaySourcesVersion)
	dst = binary.AppendUvarint(dst, uint64(len(s.Blocks)))
	for _, block := range s.Blocks {
		dst = binary.AppendUvarint(dst, uint64(block.From))
		dst = binary.AppendUvarint(dst, uint64(block.To))
	}
	dst = binary.AppendUvarint(dst, uint64(len(s.Textblocks)))
	for _, runs := range s.Textblocks {
		dst = binary.AppendUvarint(dst, uint64(len(runs)))
		for _, run := range runs {
			dst = binary.AppendUvarint(dst, uint64(run.Offset))
			dst = binary.AppendUvarint(dst, uint64(run.ByteFrom))
			length := uint64(run.ByteLen) << 1
			if run.Single {
				length |= 1
			}
			dst = binary.AppendUvarint(dst, length)
		}
	}
	return dst
}

type displaySourcesDecoder struct {
	b  []byte
	ok bool
}

func (d *displaySourcesDecoder) number(maximum uint64) uint64 {
	if !d.ok {
		return 0
	}
	value, n := binary.Uvarint(d.b)
	if n <= 0 || n > 1 && d.b[n-1] == 0 || value > maximum {
		d.ok = false
		return 0
	}
	d.b = d.b[n:]
	return value
}

func (d *displaySourcesDecoder) count(minBytes int) int {
	count := int(d.number(math.MaxInt))
	if count > len(d.b)/minBytes {
		d.ok = false
		return 0
	}
	return count
}

// ReadDisplaySources decodes a source row, returning no sources and false if it is invalid.
func ReadDisplaySources(b []byte) (DisplaySources, bool) {
	if len(b) == 0 || b[0] != displaySourcesVersion {
		return DisplaySources{}, false
	}
	d := displaySourcesDecoder{b: b[1:], ok: true}
	var out DisplaySources
	if count := d.count(2); count != 0 {
		out.Blocks = make([]DisplaySourceRange, count)
		for i := range out.Blocks {
			from, to := int(d.number(math.MaxInt)), int(d.number(math.MaxInt))
			if !d.ok || from > to {
				return DisplaySources{}, false
			}
			out.Blocks[i] = DisplaySourceRange{from, to}
		}
	}
	if count := d.count(1); count != 0 {
		out.Textblocks = make([][]DisplaySourceRun, count)
		for i := range out.Textblocks {
			count := d.count(3)
			if !d.ok {
				return DisplaySources{}, false
			}
			if count == 0 {
				continue
			}
			runs := make([]DisplaySourceRun, count)
			nextOffset := 0
			for j := range runs {
				offset := int(d.number(math.MaxInt))
				from := int(d.number(math.MaxInt))
				packed := d.number(math.MaxUint64)
				length, single := int(packed>>1), packed&1 != 0
				units := length
				if single {
					units = 1
				}
				if !d.ok || packed>>1 > math.MaxInt || length <= 0 || length > math.MaxInt-from ||
					offset < nextOffset || units > math.MaxInt-offset {
					return DisplaySources{}, false
				}
				runs[j] = DisplaySourceRun{offset, from, length, single}
				nextOffset = offset + units
			}
			out.Textblocks[i] = runs
		}
	}
	if !d.ok || len(d.b) != 0 {
		return DisplaySources{}, false
	}
	return out, true
}
