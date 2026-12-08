package pmdoc

import (
	"cmp"
	"slices"
	"sort"
	"unicode/utf8"
)

// AnchorMarkSegment is a live anchor mark and the Markdown bytes its characters draw.
type AnchorMarkSegment struct {
	Mark  Mark
	Range RenderSourceRange
}

// WithAttr is m with its attribute name set to value. A field m's type declares takes value as
// that type's codec decodes it, and any other name is carried as written, so the served mark
// writes it beside the fields it holds.
func (m Mark) WithAttr(name string, value any) Mark {
	attrs := m.Attrs.asMap(m.Type, false)
	if attrs == nil {
		attrs = make(map[string]any, 1)
	}
	attrs[name] = value
	m.Attrs = decodeMarkAttrs(m.Type, attrs, false)
	return m
}

// StampTopLevelBlockIDs pairs served blocks with the live top-level offsets of
// the same Markdown. Warn, when non-nil, is the caller's artifact-scoped logger.
func StampTopLevelBlockIDs(served *Node, sources DisplaySources, blocks []BlockOffset, warn func(string, ...any)) {
	if served == nil {
		return
	}
	children := make([]servedBlock, len(served.Children))
	for i, node := range served.Children {
		if node == nil {
			children[i] = servedBlock{null: true}
			continue
		}
		id, _ := node.Attrs.BlockID.Get()
		_, malformed := node.Attrs.carried[BlockIDAttr]
		children[i] = servedBlock{typ: node.Type, blockID: id, hasID: node.Attrs.BlockID.Present() || malformed}
	}
	for i, stamp := range stampTopLevelBlockIDs(children, sources, blocks, warn) {
		if !stamp.change {
			continue
		}
		node := served.Children[i]
		if stamp.id == "" {
			node.Attrs = node.Attrs.withoutID()
		} else {
			node.Attrs = node.Attrs.withID(stamp.id)
		}
	}
}

// servedBlock is what deciding a served top-level child's ID reads of it.
type servedBlock struct {
	typ     string
	blockID string // the child's blockId attribute where it is a string, else ""
	hasID   bool   // whether the child has a blockId attribute of any value
	null    bool   // the child is a JSON null, which UnmarshalServedTree reads as a nil node
}

// blockIDStamp is what stamping does to one served top-level child's blockId attribute.
type blockIDStamp struct {
	change bool   // false leaves the attribute as it stands
	id     string // the ID to write where change is true, or "" to remove the attribute
}

// stampTopLevelBlockIDs decides each served child's ID, warning in child order.
func stampTopLevelBlockIDs(children []servedBlock, sources DisplaySources, blocks []BlockOffset, warn func(string, ...any)) []blockIDStamp {
	// Count all contained nodes before checking their types: a block drawn as
	// more than one node proves none of their IDs, even if one type matches.
	// A null child draws nothing, so it is no such node.
	pairs := make([]int, len(children))
	draws := make([]int, len(blocks))
	for i := range children {
		pairs[i] = -1
		if children[i].null || i >= len(sources.Blocks) {
			continue
		}
		span := sources.Blocks[i]
		if span.From >= span.To {
			continue
		}
		at := sort.Search(len(blocks), func(j int) bool { return blocks[j].To >= span.To })
		if at < len(blocks) && blocks[at].From <= span.From {
			pairs[i] = at
			draws[at]++
		}
	}
	ids := make(map[string]int, len(blocks))
	for _, block := range blocks {
		if block.ID != "" {
			ids[block.ID]++
		}
	}
	stamps := make([]blockIDStamp, len(children))
	for i, child := range children {
		var id string
		switch at := pairs[i]; {
		case child.null:
			// A null child holds no attribute, so it proves and takes no ID.
			if warn != nil {
				warn("served block is null", "index", i)
			}
			continue
		case at < 0:
			// An explicit empty range draws nothing. A literal fallback has
			// no block ranges at all and cannot prove its nodes' positions.
			if warn != nil && (i >= len(sources.Blocks) || sources.Blocks[i].From < sources.Blocks[i].To) {
				warn("served block has no matching live range", "index", i)
			}
		case draws[at] != 1 || child.typ != blocks[at].Type:
			if warn != nil {
				warn("served block does not draw one live block of its type", "index", i)
			}
		case ids[blocks[at].ID] == 1:
			if child.blockID == "" || child.blockID == blocks[at].ID {
				id = blocks[at].ID
			}
		}
		// A held ID that is no string never equals the ID to write, so it is replaced.
		if id == "" && !child.hasID || id != "" && child.blockID == id {
			continue
		}
		stamps[i] = blockIDStamp{change: true, id: id}
	}
	return stamps
}

type stampSourceRun struct {
	DisplaySourceRun
	textblock   int
	furthestEnd int // maximum source end up to and including this run
}

// A byte can occur in more than one run when a character reference expands
// into several characters. Keep the runs as intervals instead of indexing bytes.
func stampSourceRuns(sources DisplaySources) []stampSourceRun {
	n := 0
	for _, runs := range sources.Textblocks {
		n += len(runs)
	}
	out := make([]stampSourceRun, 0, n)
	for textblock, runs := range sources.Textblocks {
		for _, run := range runs {
			out = append(out, stampSourceRun{DisplaySourceRun: run, textblock: textblock})
		}
	}
	byByte := func(a, b stampSourceRun) int { return cmp.Compare(a.ByteFrom, b.ByteFrom) }
	if !slices.IsSortedFunc(out, byByte) {
		slices.SortStableFunc(out, byByte)
	}
	end := 0
	for i := range out {
		end = max(end, out[i].ByteFrom+out[i].ByteLen)
		out[i].furthestEnd = end
	}
	return out
}

// firstStampRun returns the first interval that could hold at, including when
// some earlier intervals share bytes with later ones.
func firstStampRun(runs []stampSourceRun, at int) int {
	return sort.Search(len(runs), func(i int) bool { return runs[i].furthestEnd > at })
}

func stampRunHolds(runs []stampSourceRun, first, at int) bool {
	return first < len(runs) && runs[first].ByteFrom <= at
}

type stampMarkEdge struct {
	unit, segment int
	start         bool
}

// StampAnchorMarks maps both endpoints before adding a segment. A refused
// segment emits one warning with its mark's ID and the failed byte offset.
// Block identity is independent of whether its characters can be mapped.
func StampAnchorMarks(served *Node, sources DisplaySources, blocks []BlockOffset, segments []AnchorMarkSegment, warn func(string, ...any)) {
	if served == nil || len(segments) == 0 {
		return
	}
	runs := stampSourceRuns(sources)
	edges := make([][]stampMarkEdge, len(sources.Textblocks))
	// Non-negative entries name the first unmapped byte unless the sweep
	// finds text for the segment, in which case it sets the entry to -1.
	var refusedAt []int
	if warn != nil {
		refusedAt = make([]int, len(segments))
	}
	for i, segment := range segments {
		span := segment.Range
		if refusedAt != nil {
			refusedAt[i] = span.From
		}
		if !span.OK || span.From >= span.To {
			continue
		}
		first := firstStampRun(runs, span.From)
		if !stampRunHolds(runs, first, span.From) {
			continue
		}
		last := firstStampRun(runs, span.To-1)
		if !stampRunHolds(runs, last, span.To-1) {
			if refusedAt != nil {
				refusedAt[i] = span.To - 1
			}
			continue
		}
		for _, run := range runs[first:] {
			if run.ByteFrom >= span.To {
				break
			}
			end := run.ByteFrom + run.ByteLen
			if end <= span.From {
				continue
			}
			from, to := run.Offset, run.Offset+1
			if !run.Single {
				from += max(span.From-run.ByteFrom, 0)
				to = run.Offset + min(span.To, end) - run.ByteFrom
			}
			blockEdges := edges[run.textblock]
			// A segment's next run can start immediately after its last one,
			// even where Markdown syntax stood between the runs.
			if n := len(blockEdges); n > 0 && blockEdges[n-1].segment == i && blockEdges[n-1].unit == from {
				blockEdges[n-1].unit = to
			} else {
				blockEdges = append(blockEdges, stampMarkEdge{from, i, true}, stampMarkEdge{to, i, false})
			}
			edges[run.textblock] = blockEdges
		}
	}
	textblock := 0
	Walk(served, func(node *Node) bool {
		// A null node draws nothing, and the textblocks from it on may not be those the sources
		// count, so the walk stops there and their segments are refused like any unmapped one.
		if node == nil || textblock >= len(edges) {
			return false
		}
		if IsTextblock(node.Type) {
			if slices.Contains(node.Children, nil) {
				return false
			}
			if edits := edges[textblock]; len(edits) != 0 {
				stampTextblock(node, edits, segments, refusedAt)
			}
			textblock++
		}
		return true
	})
	for i, offset := range refusedAt {
		if offset >= 0 {
			args := []any{"mark_id", segments[i].Mark.Attrs.ID().Value(), "offset", offset}
			at := sort.Search(len(blocks), func(i int) bool { return blocks[i].To > offset })
			if at < len(blocks) && blocks[at].From <= offset && blocks[at].ID != "" {
				args = append(args, "block_id", blocks[at].ID)
			}
			warn("anchor mark does not map to served text", args...)
		}
	}
}

type stampMarkSweep struct {
	edges  []stampMarkEdge
	active []int
}

func (s *stampMarkSweep) advance(unit int) {
	for len(s.edges) > 0 && s.edges[0].unit <= unit {
		edge := s.edges[0]
		if edge.start {
			s.active = append(s.active, edge.segment)
		} else if at := slices.Index(s.active, edge.segment); at >= 0 {
			s.active = slices.Delete(s.active, at, at+1)
		}
		s.edges = s.edges[1:]
	}
}

func stampTextblock(node *Node, edges []stampMarkEdge, segments []AnchorMarkSegment, refusedAt []int) {
	slices.SortStableFunc(edges, func(a, b stampMarkEdge) int { return cmp.Compare(a.unit, b.unit) })
	sweep := stampMarkSweep{edges: edges}
	var out []*Node
	unit := 0
	for i, child := range node.Children {
		sweep.advance(unit)
		if len(sweep.active) == 0 && len(sweep.edges) == 0 {
			if out != nil {
				out = append(out, node.Children[i:]...)
			}
			break
		}
		if child.Type == "hardbreak" {
			unit++
		}
		if child.Type != "text" || child.Text == "" {
			if out != nil {
				out = append(out, child)
			}
			continue
		}
		end := unit + len16(child.Text)
		if len(sweep.active) == 0 && (len(sweep.edges) == 0 || sweep.edges[0].unit >= end) {
			unit = end
			if out != nil {
				out = append(out, child)
			}
			continue
		}
		if out == nil {
			out = make([]*Node, i, len(node.Children)+1)
			copy(out, node.Children[:i])
		}
		out = sweep.apply(out, child, unit, end, segments, refusedAt)
		unit = end
	}
	if out != nil {
		node.Children = out
	}
}

func (s *stampMarkSweep) apply(out []*Node, child *Node, unit, end int, segments []AnchorMarkSegment, refusedAt []int) []*Node {
	var previous []Mark
	from := 0
	for at := 0; unit < end; {
		s.advance(unit)
		marks := child.Marks
		for _, index := range s.active {
			if refusedAt != nil {
				refusedAt[index] = -1
			}
			mark := segments[index].Mark
			if !containsSameMark(marks, mark) {
				if len(marks) == len(child.Marks) {
					marks = make([]Mark, len(child.Marks), len(child.Marks)+len(s.active))
					copy(marks, child.Marks)
				}
				marks = append(marks, mark)
			}
		}
		if len(marks) > len(child.Marks) {
			sortMarks(marks)
		}
		if at == 0 || !marksEqual(previous, marks) {
			if at != 0 {
				out = appendStampedText(out, child, from, at, previous)
			}
			from, previous = at, marks
		}
		if len(s.edges) == 0 || s.edges[0].unit >= end {
			break
		}
		next := s.edges[0].unit
		width, splits := byteAt16(child.Text[at:], next-unit)
		if splits {
			// A single source run names the start of its character. Its
			// end edge can be inside an astral character's UTF-16 pair.
			_, extra := utf8.DecodeRuneInString(child.Text[at+width:])
			width += extra
			next++
		}
		at, unit = at+width, next
	}
	return appendStampedText(out, child, from, len(child.Text), previous)
}

func appendStampedText(out []*Node, child *Node, from, to int, marks []Mark) []*Node {
	if from == 0 && to == len(child.Text) && marksEqual(child.Marks, marks) {
		return append(out, child)
	}
	part := *child
	part.Text, part.Marks = child.Text[from:to], marks
	return append(out, &part)
}
