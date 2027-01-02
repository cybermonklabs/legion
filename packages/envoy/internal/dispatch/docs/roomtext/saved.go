package roomtext

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Saved is the text of a document whose room opens: markdown, as writer saved it. blocks stand for
// those that the room opens with. same says that markdown was saved for these blocks under schema. It
// is false where the document changed after that, and where nobody knows.
//
// Saved asks no codec. Make reads markdown when somebody first wants the text, and its bytes stay for
// each block that reads as the document has it. A block that reads otherwise keeps its bytes too where
// same is true, until it changes. Where same is false, Make writes it again.
func Saved(markdown string, writer int, schema pmdoc.Schema, blocks []Block, same bool) *Text {
	return &Text{
		Document: &pmdoc.RenderedDocument{Markdown: markdown, Writer: writer, Schema: schema},
		Blocks:   blocks, saved: true, same: same,
	}
}

type entry struct {
	node       *pmdoc.Node
	shows      Block
	start, end int
	text       string
	source     []pmdoc.SourceBlock
	blank      bool
}

func (t *Text) read(ctx context.Context, codec doctext.Codec, now []Block) (*Text, error) {
	markdown, schema := t.Document.Markdown, pmdoc.ServedSchema()
	readings, err := codec.Read(ctx, []doctext.Piece{{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole}})
	if err != nil {
		return nil, err
	}
	entries, ok := entriesOf(markdown, readings[0])
	if !ok {
		return nil, doctext.ErrWriteWhole
	}
	same := t.same && t.Document.Schema == schema
	if same {
		now = t.Blocks
	}
	entries, otherwise := withoutStrayBlanks(entries, now)
	read := &Text{Position: t.Position, unnamed: true}
	if read.Blocks = now; !same {
		read.Blocks = showsOf(entries)
	} else if read.apart, ok = withNeighbours(otherwise, len(entries), len(now)); !ok {
		return nil, doctext.ErrWriteWhole
	}
	if read.Document, ok = laidOut(schema, markdown, entries, pmdoc.TextCounts(readings[0].Counts)); !ok {
		return nil, doctext.ErrWriteWhole
	}
	countedBy(read.Document, codec)
	if len(read.apart) > 0 {
		read.Document.Layout = read.Document.Layout.WithoutReading()
	}
	read.Document.Tree, read.Document.Writer = nil, t.Document.Writer
	read.entries = entries
	return read, nil
}

func entriesOf(markdown string, reading doctext.Reading) (entries []entry, ok bool) {
	if reading.Refused != nil || len(reading.Starts) != len(reading.Blocks) {
		return nil, false
	}
	blanks := func(from, count int) {
		for ; count > 0; count-- {
			node := &pmdoc.Node{Type: "paragraph"}
			entries = append(entries, entry{node: node, shows: Of(node), start: from, end: from, blank: true})
			from += len("\n\n")
		}
	}
	sources := eachSource(reading.Source)
	end := -1
	for index, block := range reading.Blocks {
		start := reading.Starts[index]
		if start < 0 {
			continue
		}
		next := len(markdown)
		for _, after := range reading.Starts[index+1:] {
			if after >= 0 {
				next = after
				break
			}
		}
		if start < end || next < start || sources[index] == nil {
			return nil, false
		}
		if feeds, only := lineFeeds(markdown[max(end, 0):start]); only && feeds%2 == 0 {
			if end < 0 {
				blanks(0, feeds/2)
			} else {
				blanks(end+len("\n\n"), feeds/2-1)
			}
		}
		end = start + len(strings.TrimRight(markdown[start:next], "\r\n"))
		entries = append(entries, entry{node: block, shows: Of(block), start: start, end: end, text: markdown[start:end], source: sources[index]})
	}
	feeds, only := lineFeeds(markdown[max(end, 0):])
	switch {
	case !only:
		return entries, len(entries) > 0
	case end >= 0:
		blanks(end+len("\n\n"), (feeds-1)/2)
	default:
		blanks(0, (feeds+1)/2+(feeds+1)%2)
	}
	return entries, true
}

func lineFeeds(gap string) (count int, only bool) {
	return len(gap), strings.Trim(gap, "\n") == ""
}

func eachSource(source []pmdoc.SourceBlock) map[int][]pmdoc.SourceBlock {
	each := map[int][]pmdoc.SourceBlock{}
	for _, block := range source {
		first, _, _ := strings.Cut(block.Path, ".")
		if index, err := strconv.Atoi(first); err == nil {
			each[index] = append(each[index], block)
		}
	}
	return each
}

func showsOf(entries []entry) []Block {
	blocks := make([]Block, len(entries))
	for index, entry := range entries {
		blocks[index] = entry.shows
	}
	return blocks
}

func withoutStrayBlanks(entries []entry, blocks []Block) ([]entry, []stretch) {
	for {
		found := differing(sumsOf(showsOf(entries), -1), sumsOf(blocks, 1))
		kept, done := make([]entry, 0, len(entries)), 0
		for _, at := range found {
			kept = append(kept, entries[done:at.from]...)
			for _, entry := range entries[at.from:at.to] {
				if !entry.blank {
					kept = append(kept, entry)
				}
			}
			done = at.to
		}
		if kept = append(kept, entries[done:]...); len(kept) == len(entries) {
			return entries, found
		}
		entries = kept
	}
}

func withNeighbours(found []stretch, entries, blocks int) (apart []stretch, ok bool) {
	for _, at := range found {
		if at.from == at.to || at.now == at.until {
			switch {
			case at.from > 0 && at.now > 0:
				at.from, at.now = at.from-1, at.now-1
			case at.to < entries && at.until < blocks:
				at.to, at.until = at.to+1, at.until+1
			default:
				return nil, false
			}
		}
		if last := len(apart) - 1; last >= 0 && at.from < apart[last].to {
			apart[last].to, apart[last].until = at.to, at.until
			continue
		}
		apart = append(apart, at)
	}
	return apart, true
}

func laidOut(schema pmdoc.Schema, markdown string, entries []entry, counts pmdoc.TextCounts) (*pmdoc.RenderedDocument, bool) {
	if len(entries) == 0 {
		return nil, false
	}
	nodes := make([]*pmdoc.Node, len(entries))
	starts := make([]int, len(entries))
	each := make([]pmdoc.Stretch, len(entries))
	var offsets []pmdoc.BlockOffset
	for index, entry := range entries {
		nodes[index], starts[index] = entry.node, entry.start
		own := entry.offsets()
		each[index] = pmdoc.Stretch{Blocks: nodes[index : index+1], Markdown: entry.text, Starts: []int{0}, Offsets: own}
		for _, offset := range own {
			offset.From, offset.To = offset.From+entry.start, offset.To+entry.start
			offsets = append(offsets, offset)
		}
	}
	if document, ok := pmdoc.LayoutOf(schema, markdown, nodes, starts, offsets, counts); ok {
		return document, true
	}
	document, err := (&pmdoc.RenderedDocument{Schema: schema}).Assembled(each)
	return document, err == nil
}

func (e entry) offsets() []pmdoc.BlockOffset {
	if e.blank {
		return []pmdoc.BlockOffset{{Type: e.node.Type}}
	}
	offsets := placesIn(e.source, e.node, -e.start, true)
	for index := range offsets {
		offsets[index].To = min(offsets[index].To, e.end-e.start)
	}
	if len(offsets) == 0 || offsets[0].Type != e.node.Type {
		return offsets
	}
	offsets[0].From, offsets[0].To = 0, e.end-e.start
	return offsets
}

type placing struct {
	places  map[string]pmdoc.SourceBlock
	shift   int
	at      int
	unnamed bool
	offsets []pmdoc.BlockOffset
}

func placesIn(source []pmdoc.SourceBlock, block *pmdoc.Node, shift int, unnamed bool) []pmdoc.BlockOffset {
	if len(source) == 0 {
		return nil
	}
	top, _, _ := strings.Cut(source[0].Path, ".")
	p := placing{places: make(map[string]pmdoc.SourceBlock, len(source)), shift: shift, at: max(source[0].From, 0), unnamed: unnamed}
	for _, place := range source {
		p.places[place.Path] = place
	}
	p.place(block, top)
	return p.offsets
}

func (p *placing) place(node *pmdoc.Node, path string) {
	place, found := p.places[path]
	if !found || place.Type != node.Type || place.From < 0 && len(node.Children) > 0 {
		return
	}
	if place.From < 0 {
		place.From, place.To = p.at, p.at
	}
	p.add(node, place)
	p.at = max(p.at, place.From)
	switch node.Type {
	case "paragraph", "heading", "code_block", "table":
		p.at = max(p.at, place.To)
		return
	}
	next := 0
	for _, child := range node.Children {
		at := path + "." + strconv.Itoa(next)
		there, found := p.places[at]
		if pmdoc.ShapeOf(child).Unwritten && (!found || there.Type != child.Type || there.From < there.To) {
			p.add(child, pmdoc.SourceBlock{Type: child.Type, From: p.at, To: p.at})
			continue
		}
		p.place(child, at)
		next++
	}
	p.at = max(p.at, place.To)
}

func (p *placing) add(node *pmdoc.Node, place pmdoc.SourceBlock) {
	if node.Type == "list_item" || node.Type == "table_row" || node.ID() == "" && !p.unnamed {
		return
	}
	offset := pmdoc.BlockOffset{ID: node.ID(), Type: node.Type, From: p.shift + place.From, To: p.shift + place.To}
	if place.Typed != nil {
		offset.Attributes = place.Typed.Attributes
	}
	p.offsets = append(p.offsets, offset)
}

func laidAt(apart []stretch, block int) int {
	for _, at := range slices.Backward(apart) {
		if at.until <= block {
			return block - at.until + at.to
		}
	}
	return block
}

func widened(found, apart []stretch) []stretch {
	if len(apart) == 0 {
		return found
	}
	var wide []stretch
	for _, at := range found {
		for _, held := range apart {
			if at.from >= held.until || at.to <= held.now {
				continue
			}
			if more := at.from - held.now; more > 0 {
				at.from, at.now = at.from-more, at.now-more
			}
			if more := held.until - at.to; more > 0 {
				at.to, at.until = at.to+more, at.until+more
			}
		}
		if last := len(wide) - 1; last >= 0 && at.from < wide[last].to {
			wide[last].to, wide[last].until = at.to, at.until
			continue
		}
		wide = append(wide, at)
	}
	return wide
}

func holdsApart(apart []stretch, at stretch) bool {
	return slices.ContainsFunc(apart, func(held stretch) bool { return at.from < held.until && at.to > held.now })
}
