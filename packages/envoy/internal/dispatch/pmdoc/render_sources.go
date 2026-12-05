package pmdoc

import (
	"cmp"
	"math"
	"slices"
	"unicode/utf16"
	"unicode/utf8"
)

// RenderSourceSegment is a half-open UTF-16 range in a live textblock's TextContent.
// Textblock is the zero-based index of the textblock in document order.
type RenderSourceSegment struct {
	Textblock int
	From, To  int
}

// RenderSourceRange is a half-open byte range in the rendered Markdown. OK is false
// when no character in the requested segment has written bytes.
type RenderSourceRange struct {
	From, To int
	OK       bool
}

// RenderWithSources returns the Markdown and the offsets of RenderWithBlockOffsets,
// followed by the live top-level blocks and one byte range per requested segment.
// The top-level list is in document order and includes blocks without IDs, but not
// the sole empty paragraph of an empty document. Its Attributes are not populated.
func RenderWithSources(doc *Node, wants []RenderSourceSegment) (string, []BlockOffset, []BlockOffset, []RenderSourceRange, error) {
	sources := newRenderSources(wants)
	r, err := renderDocumentWithSources(doc, maxSpanCells, true, false, sources)
	if err != nil {
		return "", nil, nil, nil, err
	}
	return r.b.String(), r.blockOffsets, sources.topLevel, sources.results, nil
}

// RenderWithSources is RenderWithSources without validating d's tree again. When recordLayout
// is true, it records the same layout as RenderWithLayout in that render too.
func (d ValidDocument) RenderWithSources(wants []RenderSourceSegment, recordLayout bool) (string, []BlockOffset, *Layout, []BlockOffset, []RenderSourceRange, error) {
	sources := newRenderSources(wants)
	r, err := renderDocumentWithSources(d.doc, maxSpanCells, false, recordLayout, sources)
	if err != nil {
		return "", nil, nil, nil, nil, err
	}
	return r.b.String(), r.blockOffsets, r.layout, sources.topLevel, sources.results, nil
}

type sourceBlock struct {
	ordinal      int
	written      *Node
	starts, ends []int // request indexes, sorted by From and To respectively
}

type sourceEdge struct {
	request int
	byteAt  int
	end     bool
}

// sourceRun is the state of one textblock's writing. Edges stay ordered by byte
// offset, so an edit need only visit the edges at or after it.
type sourceRun struct {
	edges              []sourceEdge
	unit, start, end   int
	lastUnit, lastByte int
}

type renderSources struct {
	wants         []RenderSourceSegment
	results       []RenderSourceRange
	liveTop       []*Node
	topLevel      []BlockOffset
	blocks        []sourceBlock
	written, next int
	active        *sourceBlock
	run           sourceRun
}

func newRenderSources(wants []RenderSourceSegment) *renderSources {
	s := &renderSources{wants: wants}
	if len(wants) == 0 {
		return s
	}
	s.results = make([]RenderSourceRange, len(wants))
	starts := make([]int, 0, len(wants))
	for i, want := range wants {
		if want.Textblock >= 0 && want.From >= 0 && want.From < want.To {
			starts = append(starts, i)
		}
	}
	slices.SortFunc(starts, func(i, j int) int {
		a, b := wants[i], wants[j]
		return cmp.Or(cmp.Compare(a.Textblock, b.Textblock), cmp.Compare(a.From, b.From))
	})
	ends := slices.Clone(starts)
	for from := 0; from < len(starts); {
		ordinal := wants[starts[from]].Textblock
		to := from + 1
		for to < len(starts) && wants[starts[to]].Textblock == ordinal {
			to++
		}
		slices.SortFunc(ends[from:to], func(i, j int) int {
			return cmp.Compare(wants[i].To, wants[j].To)
		})
		s.blocks = append(s.blocks, sourceBlock{ordinal: ordinal, starts: starts[from:to], ends: ends[from:to]})
		from = to
	}
	return s
}

// bindOrigins pairs requested live textblocks with asWritten's textblocks.
// asWritten preserves their document order and the UTF-16 position of each
// character: merged runs still have the same text, and a hard break, LF or
// replacement for NUL occupies one unit before and after rewriting. Empty
// textblocks have no sources; they may be elided or added as table padding,
// so only nonempty textblocks participate in the renderer's ordinal.
func (s *renderSources) bindOrigins(written *Node) {
	ordinal, drawn, next := 0, 0, 0
	bound := s.blocks[:0]
	Walk(written, func(n *Node) bool {
		if next == len(s.blocks) {
			return false
		}
		if !IsTextblock(n.Type) {
			return true
		}
		nonempty := len(n.Children) != 0
		if block := s.blocks[next]; block.ordinal == ordinal {
			if nonempty {
				block.ordinal, block.written = drawn, n
				bound = append(bound, block)
			}
			next++
		}
		ordinal++
		if nonempty {
			drawn++
		}
		return true
	})
	s.blocks = bound
}

func (s *renderSources) restartDocument() {
	clear(s.results)
	s.written, s.next, s.active = 0, 0, nil
	s.topLevel = s.topLevel[:0]
	s.restartRun()
}

func (s *renderSources) begin(n *Node) {
	if len(n.Children) == 0 {
		return
	}
	if s.next < len(s.blocks) && s.blocks[s.next].ordinal == s.written {
		// The ordinal also distinguishes repeated uses of the same node.
		if block := &s.blocks[s.next]; block.written == n {
			s.active = block
		}
		s.next++
	}
	s.written++
}

func (s *renderSources) finish() {
	if s.active == nil {
		return
	}
	s.closeThrough(math.MaxInt)
	for _, edge := range s.run.edges {
		rangeOf := &s.results[edge.request]
		if edge.end {
			rangeOf.To, rangeOf.OK = edge.byteAt, true
		} else {
			rangeOf.From = edge.byteAt
		}
	}
	s.active = nil
	s.restartRun()
}

func (s *renderSources) restartRun() {
	s.run = sourceRun{edges: s.run.edges[:0]}
}

func (s *renderSources) saveRun() sourceRun {
	run := s.run
	run.edges = slices.Clone(run.edges)
	return run
}

// replace shifts past a byte range replaced by a new spelling of the same
// character. Its first byte stays put; its end and subsequent edges move.
func (s *renderSources) replace(oldEnd, delta int) {
	edges := s.run.edges
	for i := len(edges) - 1; i >= 0 && edges[i].byteAt >= oldEnd; i-- {
		edges[i].byteAt += delta
	}
	if s.run.lastByte >= oldEnd {
		s.run.lastByte += delta
	}
}

func (s *renderSources) character(units, from, to int) {
	run := &s.run
	next := run.unit + units
	if from < to {
		run.lastUnit, run.lastByte = next, to
		for run.start < len(s.active.starts) {
			i := s.active.starts[run.start]
			want := s.wants[i]
			if want.From >= next {
				break
			}
			if want.To > run.unit {
				run.edges = append(run.edges, sourceEdge{request: i, byteAt: from})
			}
			run.start++
		}
	}
	run.unit = next
	s.closeThrough(next)
}

func (s *renderSources) closeThrough(unit int) {
	run := &s.run
	for run.end < len(s.active.ends) {
		i := s.active.ends[run.end]
		want := s.wants[i]
		if want.To > unit {
			break
		}
		if want.From < run.lastUnit {
			run.edges = append(run.edges, sourceEdge{request: i, byteAt: run.lastByte, end: true})
		}
		run.end++
	}
}

func runeUnits(char rune) int {
	return utf16.RuneLen(char)
}

type sourceTextKind uint8

const (
	sourceVerbatim sourceTextKind = iota
	sourceInline
	sourceTableCode
)

// literal advances over a chunk of text. A paragraph's surviving literal LFs
// are trailing line endings, not drawn characters. Code LFs are part of its
// text, and an inline code pipe in a table includes its added backslash.
func (s *renderSources) literal(value string, from int, kind sourceTextKind) {
	for at := 0; at < len(value) && s.run.end < len(s.active.ends); {
		char, width := utf8.DecodeRuneInString(value[at:])
		if kind == sourceTableCode && char == '\\' && at+1 < len(value) && value[at+1] == '|' {
			width = 2
		}
		to := from + at + width
		if kind == sourceInline && char == '\n' {
			s.character(1, to, to)
		} else {
			s.character(runeUnits(char), from+at, to)
		}
		at += width
	}
}

func (r *renderer) activeSources() *renderSources {
	if r.sources != nil && r.sources.active != nil {
		return r.sources
	}
	return nil
}

func (r *renderer) writeSourceText(value string, kind sourceTextKind) {
	if s := r.activeSources(); s != nil {
		s.literal(value, r.b.Len(), kind)
	}
	r.writeText(value)
}

func (r *renderer) writeSourceSpelling(value string, char rune) {
	if s := r.activeSources(); s != nil {
		from := r.b.Len()
		s.character(runeUnits(char), from, from+len(value))
	}
	r.writeSyntax(value)
}

func (r *renderer) truncateInline(from int) {
	r.b.Truncate(from)
	if s := r.activeSources(); s != nil {
		s.restartRun()
	}
}
