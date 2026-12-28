package pmdoc

import (
	"crypto/sha256"
	"encoding/binary"
	"hash/maphash"
	"slices"

	"github.com/yuin/goldmark/util"
)

const segmentGroupBytes = 4096

type runCut struct {
	node, offset int
}

func runCutsOf(nodes []*Node) []runCut {
	var cuts []runCut
	for index, node := range nodes {
		if node.Type != "text" || len(visibleMarks(node.Marks)) > 0 {
			continue
		}
		for offset := range len(node.Text) {
			if node.Text[offset] != ' ' {
				continue
			}
			before, beside := runeBefore(nodes, index, offset)
			after, follows := runeAfter(nodes, index, offset+1)
			if beside && follows && !util.IsSpaceRune(before) && !util.IsSpaceRune(after) {
				cuts = append(cuts, runCut{node: index, offset: offset})
			}
		}
	}
	return cuts
}

func runeBefore(nodes []*Node, index, offset int) (rune, bool) {
	if offset > 0 {
		return lastRune(nodes[index].Text[:offset]), true
	}
	if index > 0 && nodes[index-1].Type == "text" && nodes[index-1].Text != "" {
		return lastRune(nodes[index-1].Text), true
	}
	return 0, false
}

func runeAfter(nodes []*Node, index, offset int) (rune, bool) {
	if offset < len(nodes[index].Text) {
		return firstRune(nodes[index].Text[offset:]), true
	}
	if index+1 < len(nodes) && nodes[index+1].Type == "text" && nodes[index+1].Text != "" {
		return firstRune(nodes[index+1].Text), true
	}
	return 0, false
}

type runSegments struct {
	nodes                        []*Node
	prefix                       string
	cuts                         []runCut
	spellings                    []runSpelling
	from                         int
	at                           []int
	fused                        []bool
	broken                       bool
	baseEmails, moved            bool
	groups                       []int
	groupLabels, groupSignatures [][]string
	readings                     []segmentReading
	readingOf                    map[segmentKey]int
	segmentReads                 map[segmentKey]int
	segmentNodes                 map[int][]*Node
	rows                         []segmentRow
}

type segmentKey struct {
	index int
	sum   [2]uint64
}

var segmentSeeds = [2]maphash.Seed{maphash.MakeSeed(), maphash.MakeSeed()}

type segmentReading struct {
	depth   int
	moved   bool
	written []byte
	cuts    []int
}

type segmentRow struct {
	spelling runSpelling
	readings []int
	fused    []int
}

func newRunSegments(nodes []*Node, prefix string, baseEmails bool) *runSegments {
	cuts := runCutsOf(nodes)
	if len(cuts) == 0 {
		return nil
	}
	s := &runSegments{
		nodes:        nodes,
		prefix:       prefix,
		cuts:         cuts,
		baseEmails:   baseEmails,
		fused:        make([]bool, len(cuts)+1),
		groups:       []int{0},
		readingOf:    map[segmentKey]int{},
		segmentReads: map[segmentKey]int{},
		segmentNodes: map[int][]*Node{},
	}
	textBefore := make([]int, len(nodes))
	for index := 1; index < len(nodes); index++ {
		textBefore[index] = textBefore[index-1] + len(nodes[index-1].Text)
	}
	groupFrom := 0
	for index, cut := range cuts {
		if at := textBefore[cut.node] + cut.offset; at-groupFrom >= segmentGroupBytes {
			s.groups = append(s.groups, index+1)
			groupFrom = at + 1
		}
	}
	for group := range s.groups {
		first, last := s.groupSegments(group)
		nodes := s.nodesOf(first, last)
		s.groupLabels = append(s.groupLabels, referencedLabels(nodes))
		s.groupSignatures = append(s.groupSignatures, inlineSignature(nodes))
	}
	return s
}

func (s *runSegments) readWhole() bool {
	return s != nil && !s.broken && len(s.groups) == 1
}

func (s *runSegments) groupSegments(group int) (first, last int) {
	if group+1 < len(s.groups) {
		return s.groups[group], s.groups[group+1]
	}
	return s.groups[group], len(s.cuts) + 1
}

func (s *runSegments) nodesOf(first, last int) []*Node {
	startNode, startOffset := 0, 0
	if first > 0 {
		startNode, startOffset = s.cuts[first-1].node, s.cuts[first-1].offset+1
	}
	endNode, endOffset := len(s.nodes)-1, -1
	if last <= len(s.cuts) {
		endNode, endOffset = s.cuts[last-1].node, s.cuts[last-1].offset
	}
	nodes := make([]*Node, 0, endNode-startNode+1)
	for index := startNode; index <= endNode; index++ {
		node := s.nodes[index]
		from, to := 0, len(node.Text)
		if index == startNode {
			from = startOffset
		}
		if index == endNode && endOffset >= 0 {
			to = endOffset
		}
		if from == 0 && to == len(node.Text) {
			nodes = append(nodes, node)
			continue
		}
		if from == to {
			continue
		}
		part := *node
		part.Text = node.Text[from:to]
		nodes = append(nodes, &part)
	}
	return nodes
}

func (s *runSegments) span(first, last, length int) (start, end int) {
	end = length
	if first > 0 {
		start = s.at[first-1] - s.from + 1
	}
	if last <= len(s.cuts) {
		end = s.at[last-1] - s.from
	}
	return start, end
}

func (s *runSegments) reset(from int) {
	if s == nil {
		return
	}
	s.from = from
	s.at = s.at[:0]
	clear(s.fused)
}

func (s *runSegments) cutsIn(node, index int) []runCut {
	if s == nil {
		return nil
	}
	end := index
	for end < len(s.cuts) && s.cuts[end].node == node {
		end++
	}
	return s.cuts[index:end]
}

func (s *runSegments) spellingOf(segment int, spelling runSpelling) runSpelling {
	if s == nil || s.spellings == nil {
		return spelling
	}
	return s.spellings[segment]
}

func (s *runSegments) fuse(segment int) {
	if s != nil {
		s.fused[segment] = true
	}
}

func (s *runSegments) cutAt(at, segment int, context *escapeContext) {
	s.at = append(s.at, at)
	if s.spellings != nil {
		context.spell(s.spellings[segment], false, false)
	}
}

func (s *runSegments) shift(at, by int) {
	if s == nil {
		return
	}
	for index := len(s.at) - 1; index >= 0 && s.at[index] > at; index-- {
		s.at[index] += by
	}
}

func digest(index int, at []int, base int, written []byte) segmentKey {
	key := segmentKey{index: index}
	var number [8]byte
	for which, seed := range segmentSeeds {
		var sum maphash.Hash
		sum.SetSeed(seed)
		for _, cut := range at {
			binary.LittleEndian.PutUint64(number[:], uint64(cut-base))
			sum.Write(number[:])
		}
		sum.Write(written)
		key.sum[which] = sum.Sum64()
	}
	return key
}

func (s *runSegments) groupKey(group int, written []byte) (key segmentKey, start, end int, inner []int) {
	first, last := s.groupSegments(group)
	start, end = s.span(first, last, len(written))
	inner = s.at[first : last-1]
	return digest(group, inner, s.from+start, written[start:end]), start, end, inner
}

func (s *runSegments) read(written []byte, spelling runSpelling, whole map[[sha256.Size]byte]runReads) runReads {
	if s.broken || len(s.at) != len(s.cuts) {
		s.broken = true
		return runReads{count: readBackReaderCount}
	}
	for _, at := range s.at {
		if written[at-s.from] != ' ' {
			s.broken = true
			return runReads{count: readBackReaderCount}
		}
	}
	row := segmentRow{spelling: spelling, readings: make([]int, len(s.groups))}
	if spelling.discardsFused() {
		for segment, fused := range s.fused {
			if fused {
				row.fused = append(row.fused, segment)
			}
		}
	}
	least := runReads{count: readBackReaderCount}
	for group := range s.groups {
		key, start, end, inner := s.groupKey(group, written)
		index, seen := s.readingOf[key]
		if !seen {
			var reads runReads
			read := false
			if s.readWhole() {
				reads, read = whole[sha256.Sum256(written)]
			}
			if !read {
				reads = readsBackUnder(written[start:end], s.prefix, s.groupLabels[group], s.groupSignatures[group], s.baseEmails)
			}
			s.moved = s.moved || reads.moved
			reading := segmentReading{depth: reads.count, moved: reads.moved}
			if reads.count < readBackReaderCount {
				reading.written = append([]byte(nil), written[start:end]...)
				reading.cuts = make([]int, len(inner))
				for cut, at := range inner {
					reading.cuts[cut] = at - s.from - start
				}
			}
			index = len(s.readings)
			s.readings = append(s.readings, reading)
			s.readingOf[key] = index
		}
		row.readings[group] = index
		least.count = min(least.count, s.readings[index].depth)
		least.moved = least.moved || s.readings[index].moved
	}
	s.rows = append(s.rows, row)
	return least
}

func (r *renderer) spellBySegment(s *runSegments, from int, context inlineContext, labels, signature []string, whole map[[sha256.Size]byte]runReads) bool {
	floor := crossingEscapes(s.nodes)
	rows := s.rows
	if floor == delimitersAsRuled && !s.broken {
		r.b.Truncate(from)
		r.segments = s
		r.writeInlineRun(s.nodes, s.prefix, context, runSpelling{})
		r.segments = nil
		if r.err != nil {
			return false
		}
		if s.read(r.b.Bytes()[from:], runSpelling{}, whole); !s.broken {
			rows = append([]segmentRow{s.rows[len(s.rows)-1]}, s.rows[:len(s.rows)-1]...)
		}
	}
	if s.broken {
		return false
	}
	spellings := make([]runSpelling, len(s.cuts)+1)
	for group := range s.groups {
		first, last := s.groupSegments(group)
		best, depth := earliestDeepest(rows, floor, first, last, func(row segmentRow) int {
			return s.readings[row.readings[group]].depth
		})
		if best < 0 {
			return false
		}
		if depth == readBackReaderCount {
			for segment := first; segment < last; segment++ {
				spellings[segment] = rows[best].spelling
			}
			continue
		}
		for segment := first; segment < last; segment++ {
			best, _ := earliestDeepest(rows, floor, segment, segment+1, func(row segmentRow) int {
				return s.segmentDepth(s.readings[row.readings[group]], first, last, segment)
			})
			if best < 0 {
				return false
			}
			spellings[segment] = rows[best].spelling
		}
	}
	r.b.Truncate(from)
	r.segments = s
	s.spellings = spellings
	r.writeInlineRun(s.nodes, s.prefix, context, spellings[0])
	s.spellings = nil
	r.segments = nil
	if r.err != nil {
		return false
	}
	written := r.b.Bytes()[from:]
	reads, read := whole[sha256.Sum256(written)]
	if !read && s.readWhole() && len(s.at) == len(s.cuts) {
		key, _, _, _ := s.groupKey(0, written)
		var index int
		if index, read = s.readingOf[key]; read {
			reads = runReads{count: s.readings[index].depth, moved: s.readings[index].moved}
		}
	}
	if !read {
		reads = readsBackUnder(written, s.prefix, labels, signature, s.baseEmails)
		s.moved = s.moved || reads.moved
	}
	return reads.count > 0
}

func earliestDeepest(rows []segmentRow, floor delimiterEscapes, first, last int, depth func(segmentRow) int) (best, deepest int) {
	best, deepest = -1, -1
	for index, row := range rows {
		if row.spelling.escapes < floor || fusedIn(row.fused, first, last) {
			continue
		}
		if reads := depth(row); reads > deepest {
			best, deepest = index, reads
		}
	}
	return best, deepest
}

func fusedIn(fused []int, first, last int) bool {
	index, _ := slices.BinarySearch(fused, first)
	return index < len(fused) && fused[index] < last
}

func (s *runSegments) segmentDepth(reading segmentReading, first, last, segment int) int {
	if reading.depth == readBackReaderCount || last-first == 1 {
		return reading.depth
	}
	start, end := 0, len(reading.written)
	if segment > first {
		start = reading.cuts[segment-first-1] + 1
	}
	if segment < last-1 {
		end = reading.cuts[segment-first]
	}
	written := reading.written[start:end]
	key := digest(segment, nil, 0, written)
	if depth, read := s.segmentReads[key]; read {
		return depth
	}
	nodes, made := s.segmentNodes[segment]
	if !made {
		nodes = s.nodesOf(segment, segment+1)
		s.segmentNodes[segment] = nodes
	}
	reads := readsBackUnder(written, s.prefix, referencedLabels(nodes), inlineSignature(nodes), s.baseEmails)
	s.moved = s.moved || reads.moved
	s.segmentReads[key] = reads.count
	return reads.count
}

func crossingEscapes(nodes []*Node) delimiterEscapes {
	stars, underscores, tildes := 0, 0, 0
	for _, node := range nodes {
		if node.Type != "text" || HasMark(node, "inlineCode") {
			continue
		}
		stars += freeDelimiterRuns(node.Text, '*')
		underscores += freeDelimiterRuns(node.Text, '_')
		for offset := range len(node.Text) {
			if node.Text[offset] == '~' && (offset == 0 || node.Text[offset-1] != '~') {
				tildes++
			}
		}
	}
	if escapes := delimitersPairing(stars, underscores); escapes != delimitersAsRuled || tildes < 2 {
		return escapes
	}
	return delimitersTildes
}
