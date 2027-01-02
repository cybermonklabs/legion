package docupload

import (
	"bytes"
	"context"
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
		one := alike{in: l, block: s.from + block, from: s.begin + s.sent[index], to: s.begin + len(s.text), stored: l.text[l.places[s.from+block].Start:l.places[s.from+block].End]}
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

// sumOf stands for the question whether sent, alone in a document, reads as the stored text in its
// place, and for the code that answers it. It starts with what finds it: the sum of stored, and the
// size of sent.
func sumOf(sent doctext.Piece, size int, stored string) []byte {
	sum := binary.BigEndian.AppendUint32(sumOfStored(stored), uint32(size))
	question := sha256.New()
	fmt.Fprintf(question, "%d %q %q %d %s%s", doctext.EditorWriter, sent.Parent, sent.Footnotes, len(sent.Markdown), sent.Markdown, stored)
	return append(sum, question.Sum(nil)[:sha256.Size-len(sum)]...)
}

func sumOfStored(stored string) []byte {
	sum := sha256.Sum256([]byte(stored))
	return sum[:storedSum:storedSum]
}

const besideAlone = "\n\nz\n"

func (r *reader) alone(l *level, sent string) doctext.Piece {
	return doctext.Piece{Markdown: sent + besideAlone, Source: doctext.Sent, Place: doctext.Inside, Parent: l.parent, Footnotes: definedOutside(sent, r.notes)}
}

// remember asks for each of found whether it reads as the stored block alone too. Only then does it say
// so of every upload that has it.
func (r *reader) remember(ctx context.Context, text string, found []alike) error {
	var asked []alike
	var pieces []doctext.Piece
	for _, one := range found {
		sent, place := one.sent(text), one.in.places[one.block]
		if one.in.table == nil && sent != "" && !strings.ContainsRune(" \t", rune(sent[0])) && textparts.SameReach(sent, one.in.text[place.Start:place.End]) {
			asked, pieces = append(asked, one), append(pieces, r.alone(one.in, sent))
		}
	}
	if len(asked) == 0 {
		return nil
	}
	readings, err := r.codec.Read(ctx, pieces)
	if err != nil {
		return err
	}
	for index, one := range asked {
		reading, place := readings[index], one.in.places[one.block]
		if reading.Refused != nil || len(reading.Broken) > 0 || reading.Open || len(reading.Blocks) != 2 || !readsAs(bare(one.in.read()[one.block]), reading.Blocks[0]) {
			continue
		}
		if last := reading.Blocks[1]; last.Type != "paragraph" || len(last.Children) != 1 || last.Children[0].Text != "z" {
			continue
		}
		r.sums = append(r.sums, sumOf(pieces[index], len(one.sent(text)), one.in.text[place.Start:place.End]))
	}
	return nil
}

// recall answers a with the stored text of each block that an earlier upload had too, and that then
// read as the stored block in its place. recalled answers their sums. It is not asked where little is
// left to read.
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
	for {
		var here []alike
		for _, s := range r.runs(a) {
			if s.in.table == nil {
				here = r.recallIn(here, s, a.text, held)
			}
		}
		if len(here) == 0 {
			return a, found, nil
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

func (r *reader) recallIn(found []alike, s *stretch, text string, held map[string][][]byte) []alike {
	l := s.in
	starts := textparts.Openings(s.text)
	next := 0
	for block := s.from; block < s.to && next < len(starts); block++ {
		place := l.places[block]
		stored := l.text[place.Start:place.End]
		sums := held[string(sumOfStored(stored))]
		if len(sums) == 0 || place.Start == place.End {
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
		if bytes.Equal(sum, sumOf(r.alone(s.in, sent), size, stored)) {
			return to
		}
	}
	return -1
}
