package main

import (
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type stretch struct {
	first, end int
	from, to   int
	table      []int
}

func lineStarts(text string) []int {
	starts := []int{0}
	for at := 0; ; {
		next := strings.IndexByte(text[at:], '\n')
		if next < 0 {
			return starts
		}
		at += next + 1
		starts = append(starts, at)
	}
}

func lineOf(text string, starts []int, index int) string {
	end := len(text)
	if index+1 < len(starts) {
		end = starts[index+1] - 1
	}
	return text[starts[index]:end]
}

func matchLines(old, next []string) []int {
	matched := make([]int, len(old))
	for index := range matched {
		matched[index] = -1
	}
	head := 0
	for head < len(old) && head < len(next) && old[head] == next[head] {
		matched[head] = head
		head++
	}
	tail := 0
	for tail < len(old)-head && tail < len(next)-head && old[len(old)-1-tail] == next[len(next)-1-tail] {
		matched[len(old)-1-tail] = len(next) - 1 - tail
		tail++
	}
	matchUnique(old, next, head, len(old)-tail, head, len(next)-tail, matched)
	return matched
}

func matchUnique(old, next []string, a, b, c, d int, matched []int) {
	if a >= b || c >= d {
		return
	}
	type seen struct{ old, next, olds, nexts int }
	lines := map[string]*seen{}
	for index := a; index < b; index++ {
		at := lines[old[index]]
		if at == nil {
			at = &seen{}
			lines[old[index]] = at
		}
		at.old, at.olds = index, at.olds+1
	}
	for index := c; index < d; index++ {
		if at := lines[next[index]]; at != nil {
			at.next, at.nexts = index, at.nexts+1
		}
	}
	var pairs [][2]int
	for index := a; index < b; index++ {
		if at := lines[old[index]]; at.olds == 1 && at.nexts == 1 {
			pairs = append(pairs, [2]int{at.old, at.next})
		}
	}
	chain := longestRising(pairs)
	if len(chain) == 0 {
		return
	}
	lastOld, lastNext := a, c
	for _, pair := range append(chain, [2]int{b, d}) {
		from, to := lastOld, lastNext
		for from < pair[0] && to < pair[1] && old[from] == next[to] {
			matched[from] = to
			from++
			to++
		}
		endOld, endNext := pair[0], pair[1]
		for endOld > from && endNext > to && old[endOld-1] == next[endNext-1] {
			endOld--
			endNext--
			matched[endOld] = endNext
		}
		if from < endOld && to < endNext {
			matchUnique(old, next, from, endOld, to, endNext, matched)
		}
		if pair[0] < b {
			matched[pair[0]] = pair[1]
		}
		lastOld, lastNext = pair[0]+1, pair[1]+1
	}
}

func longestRising(pairs [][2]int) [][2]int {
	var ends []int
	before := make([]int, len(pairs))
	for index, pair := range pairs {
		at, _ := slices.BinarySearchFunc(ends, pair[1], func(end, next int) int { return pairs[end][1] - next })
		before[index] = -1
		if at > 0 {
			before[index] = ends[at-1]
		}
		if at == len(ends) {
			ends = append(ends, index)
		} else {
			ends[at] = index
		}
	}
	if len(ends) == 0 {
		return nil
	}
	chain := make([][2]int, len(ends))
	for at, index := len(ends)-1, ends[len(ends)-1]; at >= 0; at, index = at-1, before[index] {
		chain[at] = pairs[index]
	}
	return chain
}

var (
	definition = regexp.MustCompile(`^[\s>\-+*\d.)]*\[[^\]]*\]:`)
	colons     = regexp.MustCompile(`^[\s>]*(:{3,})(.*)$`)
	reference  = regexp.MustCompile(`\[\^([^\[\]\s]+)\]`)
)

func colonLines(lines []string) []string {
	var out []string
	for _, line := range lines {
		if found := colons.FindStringSubmatch(line); found != nil {
			kind := found[1] + "/"
			if strings.TrimSpace(found[2]) != "" {
				name, _, _ := strings.Cut(strings.TrimSpace(found[2]), "{")
				kind += name
			}
			out = append(out, kind)
		}
	}
	return out
}

func isList(block *pmdoc.Node) bool {
	return block.Type == "bullet_list" || block.Type == "ordered_list"
}

// findStretches answers the places where text differs from the stored text, each from the end of
// the last block before it that stands to the start of the next one that does, or why the whole
// text must be read.
func (s *subject) findStretches(text string, skip string) ([]stretch, string) {
	stored := s.rendered.Markdown
	oldStarts, nextStarts := s.lines, lineStarts(text)
	head := commonPrefix(stored, text)
	old := make([]string, len(oldStarts))
	for index := range oldStarts {
		old[index] = lineOf(stored, oldStarts, index)
	}
	next := make([]string, len(nextStarts))
	for index := range nextStarts {
		next[index] = lineOf(text, nextStarts, index)
	}
	if head == len(stored) && head == len(text) {
		return nil, ""
	}
	if skip != "opening" && (opensWithDashes(stored) || opensWithDashes(text)) {
		return nil, "the text opens with ---"
	}
	matched := matchLines(old, next)
	back := make([]bool, len(next))
	for index, at := range matched {
		if at >= 0 {
			back[at] = true
		} else if skip != "definitions" && definition.MatchString(old[index]) {
			return nil, "a definition changes"
		}
	}
	for index, kept := range back {
		if !kept && skip != "definitions" && definition.MatchString(next[index]) {
			return nil, "a definition changes"
		}
	}
	kept := make([]bool, len(s.tops))
	for block := range s.tops {
		first, last := s.topLines[block].from, s.topLines[block].to
		kept[block] = true
		for line := max(first-1, 0); line <= min(last, len(old)-1) && kept[block]; line++ {
			if matched[line] < 0 || (line > max(first-1, 0) && matched[line] != matched[line-1]+1) {
				kept[block] = false
			}
		}
		if kept[block] && first == 0 && matched[0] != 0 {
			kept[block] = false
		}
		if kept[block] && last >= len(old)-1 && matched[len(old)-1] != len(next)-1 {
			kept[block] = false
		}
	}
	var out []stretch
	for block := 0; block <= len(s.tops); {
		start := block
		for block < len(s.tops) && !kept[block] {
			block++
		}
		from, to := 0, len(text)
		if start > 0 {
			from = nextStarts[matched[s.topLines[start-1].to-1]+1] - 1
		}
		if block < len(s.tops) {
			to = nextStarts[matched[s.topLines[block].from]]
		}
		gap := ""
		switch {
		case start == 0 && block == 0:
		case start == len(s.tops):
			gap = stored[s.tops[start-1].to:]
		case start > 0:
			gap = "\n\n"
		}
		if start < block || from > to || text[from:to] != gap {
			if from > to {
				return nil, "the places overlap"
			}
			place := stretch{first: start, end: block, from: from, to: to}
			before := ""
			if start < block {
				before = stored[s.tops[start].from:s.tops[block-1].to]
			}
			if skip != "definitions" && (holdsDefinition(before) || holdsDefinition(text[from:to])) {
				return nil, "a definition changes"
			}
			if skip != "colons" {
				if !slices.Equal(colonLines(strings.Split(before, "\n")), colonLines(strings.Split(text[from:to], "\n"))) {
					return nil, "a ::: line changes"
				}
			}
			out = append(out, place)
		}
		block++
	}
	return out, ""
}

func holdsDefinition(text string) bool {
	for line := range strings.Lines(text) {
		if definition.MatchString(line) {
			return true
		}
	}
	return false
}

// defines says whether a line of the text defines the footnote.
func defines(text, label string) bool {
	for line := range strings.Lines(text) {
		if strings.HasPrefix(strings.TrimLeft(line, " \t>"), "[^"+label+"]:") {
			return true
		}
	}
	return false
}

func opensWithDashes(text string) bool {
	return strings.HasPrefix(strings.TrimPrefix(text, "\ufeff"), "---")
}

func commonPrefix(a, b string) int {
	size := min(len(a), len(b))
	at := 0
	for at+4096 <= size && a[at:at+4096] == b[at:at+4096] {
		at += 4096
	}
	for at < size && a[at] == b[at] {
		at++
	}
	return at
}

type given struct {
	text       string
	first, end int
	lead, tail int
	standLead  []bool
	standTail  []bool
	notes      int
	opening    bool
}

// standsFrom is the size in bytes from which a letter stands for an unchanged block beside a part. None is
// read: it would cost as much as the part, and where another writer spelled it, the engine reads the whole
// part a second time.
const standsFrom = 0

// standFor gives a short text that can stand for the block, or nothing: a letter for a block that ends
// and begins by itself, a quotation of one letter for a quotation, and for a list one of a single letter
// with the marker that its text begins with. A quotation and a list end an open code block in an item
// otherwise than a paragraph does: the blank lines before them stay in the code.
func (s *subject) standFor(block, from int) string {
	text := s.text(block)
	if len(text) < from {
		return ""
	}
	switch s.tree.Children[block].Type {
	case "paragraph", "table", "code_block":
		return "z"
	case "blockquote":
		return "> z"
	case "bullet_list", "ordered_list":
		if marker, _, ok := strings.Cut(text, " "); ok {
			return marker + " z"
		}
	default:
		if strings.HasPrefix(text, ":::") {
			return "z"
		}
	}
	return ""
}

// chainOf is the text of some stored blocks, with what stands for each that is large.
func (s *subject) chainOf(first, end, from int) (string, []bool) {
	texts, stands := make([]string, 0, end-first), make([]bool, 0, end-first)
	for block := first; block < end; block++ {
		stand := s.standFor(block, from)
		if stands = append(stands, stand != ""); stand == "" {
			stand = s.text(block)
		}
		texts = append(texts, stand)
	}
	return strings.Join(texts, "\n\n"), stands
}

// otherMarker says whether the block is a list that does not have the marker which a writer gives the
// first list of a text, so that the list before it must come with it.
func (s *subject) otherMarker(block int) bool {
	marker := strings.TrimLeft(s.text(block), "0123456789")
	return isList(s.tree.Children[block]) && !strings.HasPrefix(marker, "-") && !strings.HasPrefix(marker, ".")
}

// partOf is a stretch with its neighbours: whole blocks as the stored text has them, or a paragraph
// of one letter that stands for a neighbour which ends and begins by itself.
func (s *subject) partOf(text string, place stretch, before, after, letterFrom int, skip string) given {
	p := given{first: place.first, end: place.end}
	middle := text[place.from:place.to]
	var out strings.Builder
	p.lead = min(before, place.first)
	if skip != "lists" {
		for p.lead > 0 && p.lead < place.first && s.otherMarker(place.first-p.lead) && isList(s.tree.Children[place.first-p.lead-1]) {
			p.lead++
		}
	}
	standFrom := func(reach int) int {
		if reach > 1 {
			return 1 << 30
		}
		return letterFrom
	}
	if p.lead > 0 {
		var chain string
		chain, p.standLead = s.chainOf(place.first-p.lead, place.first, standFrom(before))
		out.WriteString(chain)
	}
	out.WriteString(middle)
	last := len(s.tops)
	p.tail = min(after, last-place.end)
	if p.tail > 0 {
		var chain string
		chain, p.standTail = s.chainOf(place.end, place.end+p.tail, standFrom(after))
		out.WriteString(chain)
	}
	p.text = out.String()
	if skip != "opening" && p.lead > 0 && opensWithDashes(p.text) {
		p.text = "z\n\n" + p.text
		p.opening = true
	}
	if strings.Contains(p.text, "[^") && len(s.notes) > 0 {
		var named []string
		for _, found := range reference.FindAllStringSubmatch(p.text, -1) {
			if slices.Contains(s.notes, found[1]) && !slices.Contains(named, found[1]) && !defines(p.text, found[1]) {
				named = append(named, found[1])
			}
		}
		for _, label := range named {
			p.text += "\n\n[^" + label + "]: z"
		}
		p.notes = len(named)
	}
	return p
}

type readPart struct {
	blocks []*pmdoc.Node
	texts  []string
	err    error
}

// holds says whether the neighbours of the part came out as they are stored, and the blocks between.
func (s *subject) holds(r reader, p given, got readPart) (lead, tail bool, blocks []*pmdoc.Node) {
	if p.opening && got.err == nil {
		if len(got.blocks) == 0 || !isStand(got.blocks[0]) {
			return false, false, nil
		}
		got.blocks, got.texts = got.blocks[1:], got.texts[1:]
	}
	count := len(got.blocks)
	if got.err != nil || count < p.lead+p.tail+p.notes {
		return false, false, nil
	}
	lead, tail = true, true
	for index, stand := range p.standLead {
		lead = lead && s.stands(r, p.first-p.lead+index, stand, got.blocks[index], got.texts[index])
	}
	for index := range p.notes {
		if got.blocks[count-p.notes+index].Type != "footnote_definition" {
			tail = false
		}
	}
	own := count - p.notes - p.tail
	for index, stand := range p.standTail {
		tail = tail && s.stands(r, p.end+index, stand, got.blocks[own+index], got.texts[own+index])
	}
	return lead, tail, got.blocks[p.lead:own]
}

// stands says whether an unchanged block came out of a part as it is stored. Its text need not be the
// stored one, which another writer may have spelled, unless it is a list whose marker keeps it apart
// from the list beside it. Where its blocks are not the stored ones either, they must be what the
// reader makes of the stored text alone.
func (s *subject) stands(r reader, block int, stand bool, got *pmdoc.Node, text string) bool {
	stored, was := s.tree.Children[block], s.text(block)
	if isList(stored) {
		marker, _, _ := strings.Cut(strings.TrimLeft(was, "0123456789"), " ")
		if !strings.HasPrefix(strings.TrimLeft(text, "0123456789"), marker+" ") {
			return false
		}
	}
	if stand {
		if stored.Type == "blockquote" {
			return got.Type == stored.Type && len(got.Children) == 1 && isStand(got.Children[0])
		}
		if !isList(stored) {
			return isStand(got)
		}
		return got.Type == stored.Type && len(got.Children) == 1 && len(got.Children[0].Children) == 1 && isStand(got.Children[0].Children[0])
	}
	if got.Equal(stored) {
		return true
	}
	if _, whole := r.(goReader); whole || got.Type != stored.Type {
		return false
	}
	alone := r.read(s.withNotes(was), newClock())
	return alone.err == nil && len(alone.blocks) > 0 && got.Equal(alone.blocks[0])
}

// withNotes is the text with a definition of each footnote that it calls.
func (s *subject) withNotes(text string) string {
	for _, label := range s.notesOf(text) {
		text += "\n\n[^" + label + "]: z"
	}
	return text
}

func isStand(block *pmdoc.Node) bool {
	return block.Type == "paragraph" && len(block.Children) == 1 && block.Children[0].Text == "z" && len(block.Children[0].Marks) == 0
}
