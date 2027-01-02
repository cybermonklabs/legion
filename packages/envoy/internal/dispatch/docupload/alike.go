package docupload

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/blockcut"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

const alikeWithin = 64

// alike is the bytes from to to of an upload that read as the stored block of a level, though they
// spell it otherwise. stored is what the upload has with the spelling of that block in their place.
type alike struct {
	in       *level
	block    int
	from, to int
	stored   string
	links    bool
}

func (a alike) sent(text string) string { return strings.TrimRight(text[a.from:a.to], " \t\n") }

func (a alike) span() (from, to int) {
	place := a.in.places[a.block]
	return a.in.first + place.Start, a.in.first + place.End
}

func withStored(text string, found []alike) string {
	var out strings.Builder
	at := 0
	for _, one := range found {
		out.WriteString(text[at:one.from])
		out.WriteString(one.stored)
		at = one.to
	}
	out.WriteString(text[at:])
	return out.String()
}

func (l *level) read() []*pmdoc.Node {
	if l.asRead != nil {
		return l.asRead
	}
	return l.blocks
}

// stays adds the blocks of s that read as a stored block in its place, and that text spells otherwise.
func (s *stretch) stays(out []alike, text string) []alike {
	l := s.in
	if s.words != nil || len(s.sent) != len(s.blocks) {
		return out
	}
	for index, block := range staying(l.read()[s.from:s.to], s.blocks) {
		if block < 0 {
			continue
		}
		one := alike{in: l, links: s.links, block: s.from + block, from: s.begin + s.sent[index], to: s.begin + len(s.text), stored: l.text[l.places[s.from+block].Start:l.places[s.from+block].End]}
		if index+1 < len(s.sent) {
			one.to = s.begin + s.sent[index+1]
		}
		one.to = min(one.to, len(text))
		if one.sent(text) == one.stored {
			continue
		}
		if index+1 < len(s.sent) || s.to < len(l.places) {
			one.stored += l.gap
		} else {
			one.stored += "\n"
		}
		out = append(out, one)
	}
	return out
}

// staying answers for each of read the one of stored that it reads as, in order, or -1.
func staying(stored, read []*pmdoc.Node) []int {
	plain := make([]*pmdoc.Node, len(stored))
	for index, block := range stored {
		if block != nil {
			plain[index] = bare(block)
		}
	}
	out := make([]int, len(read))
	from := 0
	for index, block := range read {
		out[index] = -1
		for at := from; at < min(len(plain), from+alikeWithin); at++ {
			if plain[at] != nil && readsAs(plain[at], block) {
				out[index], from = at, at+1
				break
			}
		}
	}
	return out
}

func readsAs(block, read *pmdoc.Node) bool {
	return block.Equal(read) && slices.Equal(typedIDs(block), typedIDs(read))
}

func typedIDs(block *pmdoc.Node) []string {
	var ids []string
	pmdoc.Walk(block, func(node *pmdoc.Node) bool {
		if pmdoc.IsTypedBlock(node.Type) {
			ids = append(ids, node.ID())
		}
		return true
	})
	return ids
}

func (r *reader) sameBlocks(one, other Reading) bool {
	return slices.EqualFunc(r.blocksOf(one), r.blocksOf(other), func(one, other *pmdoc.Node) bool {
		return one == other || readsAs(bare(one), bare(other))
	})
}

func (r *reader) blocksOf(reading Reading) []*pmdoc.Node {
	if reading.Whole != nil {
		return reading.Whole.Blocks
	}
	var out []*pmdoc.Node
	at := 0
	keep := func(to int) {
		for ; at < to; at++ {
			if r.kept[at] != nil {
				out = append(out, r.kept[at])
			}
		}
	}
	for _, change := range reading.Changes {
		if change.From < at {
			continue
		}
		keep(change.From)
		out = append(out, change.Blocks...)
		at = change.To
	}
	keep(len(r.kept))
	return out
}

const (
	storedSum = 8
	sentSize  = 4
)

// sumOf stands for the question whether sent reads as the stored text in its place, where it stands
// alone in a document that defines footnotes, and for the code that answers it. It starts with what
// finds it: the sum of stored, and the size of sent.
func sumOf(parent string, footnotes []string, sent, stored string) []byte {
	sum := binary.BigEndian.AppendUint32(sumOfStored(stored), uint32(len(sent)))
	question := sha256.New()
	fmt.Fprintf(question, "%d %q %q %d %s%s", doctext.EditorWriter, parent, footnotes, len(sent), sent, stored)
	return append(sum, question.Sum(nil)[:sha256.Size-len(sum)]...)
}

func sumOfStored(stored string) []byte {
	sum := sha256.Sum256([]byte(stored))
	return sum[:storedSum:storedSum]
}

// remember keeps the sum of the bytes from to to of text, a block that the document now has as stored.
// It keeps none where the block could read otherwise in another text that has those bytes: a link
// definition that it uses can go, and what it leaves open can take in other lines.
func (r *reader) remember(text string, from, to int, parent, stored string, notes []string) {
	sent := strings.TrimRight(text[from:to], " \t\n")
	switch {
	case !r.remembers || sent == "" || stored == "" || sent == stored:
	case strings.ContainsRune(" \t", rune(sent[0])) || from > 0 && text[from-1] != '\n':
	case strings.Trim(text[to:], " \t\n") == "" && strings.Contains("\n"+sent, "\n<"):
	case textparts.SameReach(sent, stored):
		sum := sumOf(parent, definedOutside(sent, notes), sent, stored)
		if _, has := r.summed[string(sum)]; !has {
			r.summed[string(sum)] = struct{}{}
			r.sums = append(r.sums, sum)
		}
	}
}

func (r *reader) rememberAlike(text string, found []alike) {
	for _, one := range found {
		if place := one.in.places[one.block]; one.in.ofBlocks() && !one.links {
			r.remember(text, one.from, one.to, one.in.parent, one.in.text[place.Start:place.End], r.notes)
		}
	}
}

// rememberWritten keeps the sums of the blocks that the document has as they were written now.
func (r *reader) rememberWritten(text string, out Reading, stretches []*stretch) {
	if out.Whole == nil {
		for _, top := range stretches {
			top.leaves(func(s *stretch) {
				if s.in.ofBlocks() && !s.links {
					r.rememberEach(text, s.begin, s.sent, s.begin+len(s.text), s.written, s.in.parent, r.notes)
				}
			})
		}
		return
	}
	if whole := out.Whole; len(out.held) == 0 && !whole.Links {
		r.rememberEach(text, 0, whole.Starts, len(text), whole.Written, "", pmdoc.FootnoteDefinitionLabels(&pmdoc.Node{Type: "doc", Children: whole.Blocks}))
	}
}

func (r *reader) rememberEach(text string, begin int, sent []int, end int, written *doctext.Writing, parent string, notes []string) {
	if written == nil || !written.Same || len(sent) != len(written.Starts) {
		return
	}
	end = min(end, len(text))
	for index, start := range written.Starts {
		from, to, stored := begin+sent[index], end, written.Markdown[start:]
		if index+1 < len(sent) {
			to, stored = begin+sent[index+1], written.Markdown[start:written.Starts[index+1]]
		}
		if sent[index] >= 0 && from <= to {
			r.remember(text, from, to, parent, strings.TrimRight(stored, "\n"), notes)
		}
	}
}

// recall answers a with the stored text of each block that an earlier upload had too, and that then
// read as the stored block in its place. recalled answers their sums. It is not asked where little is
// left to read. Each stored block is found once, since the stored text of one can be what another
// upload had for the next.
func (r *reader) recall(a asked, recalled func() ([][]byte, error)) (known asked, found []alike, err error) {
	size := 0
	for _, s := range r.runs(a) {
		size += len(s.text)
	}
	if size < blockcut.Large || recalled == nil {
		return a, nil, nil
	}
	r.remembers = true
	sums, err := recalled()
	if err != nil || len(sums) == 0 {
		return a, nil, err
	}
	held := make(map[string][][]byte, len(sums))
	for _, sum := range sums {
		if len(sum) == sha256.Size {
			held[string(sum[:storedSum])] = append(held[string(sum[:storedSum])], sum)
		}
	}
	once := map[int]struct{}{}
	for {
		var here []alike
		for _, s := range r.runs(a) {
			if s.in.ofBlocks() {
				here = r.recallIn(here, s, a.text, held, once)
			}
		}
		if len(here) == 0 {
			return a, found, nil
		}
		for _, one := range here {
			from, _ := one.span()
			once[from] = struct{}{}
		}
		a, found = r.asked(withStored(a.text, here)), append(found, here...)
	}
}

func (r *reader) runs(a asked) []*stretch {
	if a.why != "" {
		return []*stretch{{in: r.top, to: len(r.top.blocks), text: a.text}}
	}
	return a.unread()
}

func (r *reader) recallIn(found []alike, s *stretch, text string, held map[string][][]byte, once map[int]struct{}) []alike {
	l := s.in
	starts := textparts.Openings(s.text)
	next := 0
	for block := s.from; block < s.to && next < len(starts); block++ {
		place := l.places[block]
		stored := l.text[place.Start:place.End]
		sums := held[string(sumOfStored(stored))]
		if _, before := once[l.first+place.Start]; before || len(sums) == 0 || place.Start == place.End {
			continue
		}
		for at := next; at < min(len(starts), next+alikeWithin); at++ {
			to := r.recalledAt(s, text, starts, at, block, sums)
			if to < 0 {
				continue
			}
			one := alike{in: l, block: block, from: s.begin + starts[at], to: min(s.begin+len(s.text), len(text)), stored: stored + "\n"}
			if to < len(starts) {
				one.to = s.begin + starts[to]
			}
			if to < len(starts) || s.to < len(l.places) {
				one.stored = stored + l.gap
			}
			found, next = append(found, one), to
			break
		}
	}
	return found
}

// recalledAt answers the opening after the block that starts at the opening at, or -1 where none of sums
// is that of the text there.
func (r *reader) recalledAt(s *stretch, text string, starts []int, at, block int, sums [][]byte) int {
	stored := s.in.text[s.in.places[block].Start:s.in.places[block].End]
	for _, sum := range sums {
		size := int(binary.BigEndian.Uint32(sum[storedSum:]))
		end := starts[at] + size
		if size == 0 || end > len(s.text) {
			continue
		}
		to, exact := slices.BinarySearch(starts, end)
		if exact {
			continue
		}
		last := len(s.text)
		if to < len(starts) {
			last = starts[to]
		}
		if strings.Trim(s.text[end:last], " \t\n") != "" {
			continue
		}
		sent := s.text[starts[at]:end]
		before, after := text[:s.begin+starts[at]], strings.TrimLeft(text[min(s.begin+end, len(text)):], "\n")
		if after != "" && strings.ContainsRune(" \t", rune(after[0])) && strings.Trim(after, " \t\n") != "" {
			continue
		}
		if kind := s.in.places[block].Kind; (kind == "bullet_list" || kind == "ordered_list") && textparts.BesideItem(before, after) {
			continue
		}
		if bytes.Equal(sum, sumOf(s.in.parent, definedOutside(sent, r.notes), sent, stored)) {
			return to
		}
	}
	return -1
}
