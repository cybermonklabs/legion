package docupload

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/blockcut"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const alikeWithin = 64

// alike says whether s reads as the stored blocks in its place. They then keep their text, whatever
// backslashes the upload has.
func (r *reader) alike(s *stretch) bool {
	if s.inner != nil {
		s.inner = slices.DeleteFunc(s.inner, r.alike)
		return len(s.inner) == 0
	}
	stored := s.in.blocks[s.from:s.to]
	same := slices.EqualFunc(stored, s.blocks, func(block, read *pmdoc.Node) bool { return readsAs(bare(block), read) })
	if same && r.remembers {
		pieces := r.pieces([]*stretch{s})
		r.sums = append(r.sums, sumOf(pieces[0], pieces[1]))
	}
	return same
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

type replacement struct{ from, to, first, last int }

// beside are the stored blocks from and to that the blocks first to last of a whole text replace, where
// a stored block that reads the same stays. ok is false where no block stays.
func beside(kept, blocks []*pmdoc.Node) (replaced []replacement, ok bool) {
	stored := make([]*pmdoc.Node, len(kept))
	for index, block := range kept {
		if block != nil {
			stored[index] = bare(block)
		}
	}
	from, first := 0, 0
	replace := func(to, last int) {
		if to > from || last > first {
			replaced = append(replaced, replacement{from, to, first, last})
		}
	}
	for next := 0; next < len(blocks); next++ {
		for at := from; at < min(len(kept), from+alikeWithin); at++ {
			if stored[at] != nil && readsAs(stored[at], blocks[next]) {
				replace(at, next)
				from, first, ok = at+1, next+1, true
				break
			}
		}
	}
	replace(len(kept), len(blocks))
	return replaced, ok
}

// keeping reads the blocks of whole, the reading of text, that no stored block reads as, once more and
// beside the stored ones that stay. ok is false where they read otherwise there.
func (r reader) keeping(ctx context.Context, whole *doctext.Reading, text string) (changes []doctext.Change, ok bool, err error) {
	replaced, ok := beside(r.kept, whole.Blocks)
	if !ok || whole.Blocks[0].Type == "hr" || r.kept[0] != nil && r.kept[0].Type == "hr" || len(whole.Starts) != len(whole.Blocks) {
		return nil, false, nil
	}
	starts := append(slices.Clone(whole.Starts), len(text))
	stretches := make([]*stretch, len(replaced))
	for index, one := range replaced {
		sent := text[starts[one.first]:starts[one.last]]
		if one.from == len(r.kept) {
			sent = "\n" + sent
		}
		stretches[index] = &stretch{in: r.top, from: one.from, to: one.to, text: sent}
	}
	if len(stretches) == 0 {
		return nil, true, nil
	}
	readings, err := r.codec.Read(ctx, r.pieces(stretches))
	if err != nil {
		return nil, false, err
	}
	for index, s := range stretches {
		want := whole.Blocks[replaced[index].first:replaced[index].last]
		if !s.take(readings[2*index], readings[2*index+1]) || !slices.EqualFunc(want, s.blocks, readsAs) {
			return nil, false, nil
		}
		changes = append(changes, s.changes()...)
	}
	return changes, true, nil
}

// known leaves out each part that an earlier upload had too, and that then read as the stored text in
// its place. recalled answers their sums. It is not asked where little is left to read.
func (r *reader) known(stretches []*stretch, recalled func() ([][]byte, error)) ([]*stretch, error) {
	var unread []*stretch
	for _, s := range stretches {
		unread = s.unread(unread)
	}
	size := 0
	for _, s := range unread {
		size += len(s.text)
	}
	if size < blockcut.Large || recalled == nil {
		return stretches, nil
	}
	r.remembers = true
	sums, err := recalled()
	if err != nil || len(sums) == 0 {
		return stretches, err
	}
	held := make(map[string]bool, len(sums))
	for _, sum := range sums {
		held[string(sum)] = true
	}
	pieces := r.pieces(unread)
	for index, s := range unread {
		s.recalled = held[string(sumOf(pieces[2*index], pieces[2*index+1]))]
	}
	return slices.DeleteFunc(stretches, (*stretch).isRecalled), nil
}

func (s *stretch) isRecalled() bool {
	if s.inner != nil {
		s.inner = slices.DeleteFunc(s.inner, (*stretch).isRecalled)
		return len(s.inner) == 0
	}
	return s.recalled
}

// sumOf stands for the question whether sent reads as stored, and for the code that answers it.
func sumOf(sent, stored doctext.Piece) []byte {
	sum := sha256.New()
	fmt.Fprintf(sum, "%d %d %q %q %q %d %s%s", doctext.EditorWriter, sent.Place, sent.Parent, sent.Footnotes, stored.Footnotes, len(sent.Markdown), sent.Markdown, stored.Markdown)
	return sum.Sum(nil)
}
