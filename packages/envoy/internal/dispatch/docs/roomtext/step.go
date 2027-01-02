package roomtext

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Text is a finished text of a document and what it was made from. Position is the change of the
// document that it holds last. Blocks stand for the document's blocks at that change. Document has no
// Tree, and a Layout only where each block of the text stands for the document's block with the same
// number. Whole says that Make wrote all of it, and not only what an earlier text lacked. Nothing may
// change a Text.
type Text struct {
	Position uint64
	Document *pmdoc.RenderedDocument
	Blocks   []Block
	Whole    bool

	saved, same bool
	layout      *pmdoc.Layout
	apart       []stretch
	unnamed     bool
	entries     []entry
}

// At is t as the text of position. reading is what the text holds for a reader, where the caller knows it.
func (t *Text) At(position uint64, reading pmdoc.TextReading) *Text {
	at, document := *t, *t.Document
	document.Tree, document.Layout = nil, document.Layout.WithReading(reading)
	at.Position, at.Document = position, &document
	return &at
}

func (t *Text) laidOut() *pmdoc.Layout {
	if t.layout != nil {
		return t.layout
	}
	return t.Document.Layout
}

// Step leads from a finished text to the text of the blocks that a document has now.
type Step struct {
	from    *Text
	now     []Block
	edits   []edit
	renamed []stretch
}

type edit struct {
	stretch
	inside []stretch
}

// Behind says what text lacks of a document whose blocks are now. The whole text has to be written
// where text is nil, where it was written for another block schema than the one that Dispatch serves,
// and where it changes and does not say where its blocks stand.
func Behind(text *Text, now []Block) Step {
	whole := Step{now: now}
	if text != nil && text.saved && len(now) > 0 {
		return Step{from: text, now: now}
	}
	if text == nil || !isServed(text) {
		return whole
	}
	step := Step{from: text, now: now}
	was := 0
	for _, found := range widened(differing(sumsOf(text.Blocks, -1), sumsOf(now, 1)), text.apart) {
		step.rename(was, found.from, found.now)
		if holdsApart(text.apart, found) {
			step.edits = append(step.edits, edit{stretch: found})
		} else {
			step.edits = appendEdits(step.edits, text.Blocks, now, found)
		}
		was = found.to
	}
	step.rename(was, len(text.Blocks), len(now))
	if !step.Current() && (len(now) == 0 || len(text.laidOut().Blocks()) != laidAt(text.apart, len(text.Blocks))) {
		return whole
	}
	return step
}

type blockKey struct {
	sum        digest
	unreadable int
}

func sumsOf(blocks []Block, side int) []blockKey {
	keys := make([]blockKey, len(blocks))
	for index, block := range blocks {
		if keys[index].sum = block.sum; !block.readable() {
			keys[index].unreadable = side * (index + 1)
		}
	}
	return keys
}

func (s *Step) rename(from, to, now int) {
	moved := now - to
	for was := from; was < to; {
		until := was + 1
		for _, held := range s.from.apart {
			if held.now == was {
				until = held.until
			}
		}
		other := s.from.unnamed
		for block := was; block < until; block++ {
			other = other || s.from.Blocks[block].ids != s.now[block+moved].ids
		}
		if other {
			s.renamed = append(s.renamed, stretch{from: was, to: until, now: was + moved, until: until + moved})
		}
		was = until
	}
}

func (s *Step) apart() []stretch {
	var apart []stretch
	for _, held := range s.from.apart {
		moved, laid, gone := 0, 0, false
		for _, edit := range s.edits {
			if edit.from >= held.until {
				break
			}
			gone = gone || edit.to > held.now
			written := edit.until - edit.now
			moved += written - (edit.to - edit.from)
			laid += written - (laidAt(s.from.apart, edit.to) - laidAt(s.from.apart, edit.from))
		}
		if !gone {
			apart = append(apart, stretch{from: held.from + laid, to: held.to + laid, now: held.now + moved, until: held.until + moved})
		}
	}
	return apart
}

func appendEdits(edits []edit, was, now []Block, at stretch) []edit {
	add := func(to, until int) {
		if at.from < to || at.now < until {
			edits = append(edits, edit{stretch: stretch{from: at.from, to: to, now: at.now, until: until}})
		}
	}
	for _, same := range sharingUnits(was, now, at) {
		add(same.was, same.now)
		edits = append(edits, edit{
			stretch: stretch{from: same.was, to: same.was + 1, now: same.now, until: same.now + 1},
			inside:  differing(was[same.was].parts.units, now[same.now].parts.units),
		})
		at.from, at.now = same.was+1, same.now+1
	}
	add(at.to, at.until)
	return edits
}

func sharingUnits(was, now []Block, at stretch) []pair {
	type framed struct {
		frame digest
		unit  unit
	}
	const several = -1
	holders := map[framed]int{}
	for index := at.from; index < at.to; index++ {
		if parts := was[index].parts; parts != nil {
			for _, held := range parts.units {
				key := framed{parts.frame, held}
				if other, found := holders[key]; found && other != index {
					holders[key] = several
				} else {
					holders[key] = index
				}
			}
		}
	}
	var pairs []pair
	next := at.from
	for index := at.now; index < at.until; index++ {
		parts := now[index].parts
		if parts == nil {
			continue
		}
		for _, held := range parts.units {
			if holder, found := holders[framed{parts.frame, held}]; found && holder >= next {
				pairs, next = append(pairs, pair{was: holder, now: index}), holder+1
				break
			}
		}
	}
	return pairs
}

// Current says whether the text shows the blocks as they are. Make then asks the codec for nothing.
func (s Step) Current() bool {
	return !s.Whole() && !s.Reads() && len(s.edits) == 0 && len(s.renamed) == 0
}

// Reads says whether the text is a Saved one, which nobody has read yet.
func (s Step) Reads() bool { return s.from != nil && s.from.saved }

// Whole says whether the whole text has to be written.
func (s Step) Whole() bool { return s.from == nil }

// Make is the text at position. blocks are the document's blocks, one for each that Behind had. codec
// writes what the finished text lacks, and every other block keeps its bytes, whoever wrote them. An
// error of codec comes back as it is, and the finished text then stays good.
//
// The Writer of its Document is codec's where it wrote anything, and that of the finished text
// otherwise. The Layout of that Document has a reading only where the text reads back as the document.
func (s Step) Make(ctx context.Context, codec doctext.Codec, position uint64, blocks []*pmdoc.Node) (*Text, error) {
	if len(blocks) != len(s.now) {
		return nil, fmt.Errorf("%w: a text of %d blocks is made of %d", doctext.ErrRequest, len(s.now), len(blocks))
	}
	made := &Text{Position: position, Blocks: s.now}
	err := doctext.ErrWriteWhole
	if s.Reads() {
		var read *Text
		switch read, err = s.from.read(ctx, codec, s.now); {
		case err == nil:
			s = Behind(read, s.now)
		case errors.Is(err, doctext.ErrWriteWhole):
			s = Step{now: s.now}
		default:
			return nil, err
		}
	}
	if !s.Whole() {
		made.Document, err = s.splice(ctx, codec, blocks)
	}
	if errors.Is(err, doctext.ErrWriteWhole) {
		made.Whole = true
		made.Document, err = written(ctx, codec, blocks)
	}
	if err != nil {
		return nil, err
	}
	if made.Whole || len(s.edits) > 0 {
		made.Document.Writer = codec.Writer()
	}
	if !made.Whole {
		if made.apart = s.apart(); len(made.apart) > 0 {
			made.layout, made.Document.Layout = made.Document.Layout, nil
		}
	}
	return made, nil
}

func written(ctx context.Context, codec doctext.Codec, blocks []*pmdoc.Node) (*pmdoc.RenderedDocument, error) {
	schema := pmdoc.ServedSchema()
	if codec == doctext.Go() {
		markdown, offsets, layout, err := pmdoc.RenderWithLayout(&pmdoc.Node{Type: "doc", Children: blocks})
		if err != nil {
			return nil, err
		}
		return &pmdoc.RenderedDocument{Markdown: markdown, Offsets: offsets, Layout: layout, Schema: schema}, nil
	}
	writings, err := codec.Write(ctx, []doctext.Run{{Blocks: blocks, Place: doctext.Whole}})
	if err != nil {
		return nil, err
	}
	writing := writings[0]
	if refused := writing.Refused; refused != nil && !errors.Is(refused, pmdoc.ErrMisreadRendering) && !errors.Is(refused, pmdoc.ErrRenderingRefused) {
		return nil, refused
	}
	document, ok := pmdoc.LayoutOf(schema, writing.Markdown, blocks, writing.Starts, writing.Offsets, pmdoc.TextCounts(writing.Counts))
	switch {
	case !ok:
		document = &pmdoc.RenderedDocument{Markdown: writing.Markdown, Offsets: writing.Offsets, Schema: schema}
	case !writing.Same:
		document.Layout = document.Layout.WithoutReading()
	}
	countedBy(document, codec)
	document.Tree = nil
	return document, nil
}

func countedBy(document *pmdoc.RenderedDocument, codec doctext.Codec) {
	document.Layout = document.Layout.WithReading(document.Layout.Reading().CountedBy(codec.Writer()))
}

func (s Step) splice(ctx context.Context, codec doctext.Codec, blocks []*pmdoc.Node) (*pmdoc.RenderedDocument, error) {
	before := *s.from.Document
	before.Tree, before.Token, before.Layout = nil, "", s.from.laidOut()
	after := &before
	if len(s.edits) > 0 {
		read := func(index int) (*pmdoc.Node, error) { return blocks[index], nil }
		changes, parts := s.changes(&before, blocks, true)
		made, err := doctext.SpliceBlocks(ctx, codec, &before, changes, read, nil)
		if parts && errors.Is(err, doctext.ErrWriteWhole) {
			changes, _ = s.changes(&before, blocks, false)
			made, err = doctext.SpliceBlocks(ctx, codec, &before, changes, read, nil)
		}
		if err != nil {
			return nil, err
		}
		after = made
	}
	return after, s.nameAgain(ctx, codec, after, blocks)
}

func (s Step) changes(before *pmdoc.RenderedDocument, blocks []*pmdoc.Node, allowed bool) (changes []doctext.Change, parts bool) {
	for _, edit := range s.edits {
		units := 0
		if len(edit.inside) > 0 {
			units = len(s.from.Blocks[edit.from].parts.units)
		}
		edit.from, edit.to = laidAt(s.from.apart, edit.from), laidAt(s.from.apart, edit.to)
		if allowed && units > 0 {
			if inside, ok := partsOf(before, units, edit, blocks[edit.now]); ok {
				changes, parts = append(changes, inside...), true
				continue
			}
		}
		changes = append(changes, doctext.Change{From: edit.from, To: edit.to, Blocks: blocks[edit.now:edit.until]})
	}
	return changes, parts
}

func partsOf(before *pmdoc.RenderedDocument, units int, of edit, block *pmdoc.Node) ([]doctext.Change, bool) {
	place := func(unit int) (from, to int, ok bool) {
		return before.UnitRange(pmdoc.UnitPlace{Block: of.from, Inside: []int{unit}})
	}
	if _, _, more := place(units); more {
		return nil, false
	}
	var changes []doctext.Change
	for _, part := range of.inside {
		if block.Type == "table" && part.from == 0 && (part.to == 0 || part.until == 0) {
			return nil, false
		}
		first, last := min(part.from, units-1), max(part.to, part.from, 1)-1
		from, end, ok := place(first)
		_, to, both := place(last)
		if !ok || !both {
			return nil, false
		}
		within := doctext.Within{From: from, To: to}
		if part.from == part.to {
			if within.To = from; part.from == units {
				within = doctext.Within{From: end, To: end}
			}
		}
		numbers := make([]int, 0, part.until-part.now)
		for unit := part.now; unit < part.until; unit++ {
			numbers = append(numbers, unit)
		}
		changes = append(changes, doctext.Change{From: of.from, To: of.to, Blocks: []*pmdoc.Node{block}, Inside: &within, Units: numbers})
	}
	return changes, true
}

func (s Step) nameAgain(ctx context.Context, codec doctext.Codec, document *pmdoc.RenderedDocument, blocks []*pmdoc.Node) error {
	if len(s.renamed) == 0 {
		return nil
	}
	laidOut, apart := document.Layout.Blocks(), s.apart()
	offsets := map[int][]pmdoc.BlockOffset{}
	var asked, named []int
	var pieces []doctext.Piece
	for _, renamed := range s.renamed {
		was, until := laidAt(s.from.apart, renamed.from), laidAt(s.from.apart, renamed.to)
		first := laidAt(apart, renamed.now)
		if until-was != renamed.to-renamed.from {
			last := laidOut[first+until-was-1]
			for index := first; index < first+until-was; index++ {
				offsets[index] = nil
			}
			offsets[first] = standIns(blocks[renamed.now:renamed.until], laidOut[first].From, last.To)
			continue
		}
		for index := range until - was {
			place, block := first+index, blocks[renamed.now+index]
			at := laidOut[place]
			if found, ok := namedInOrder(pmdoc.OffsetsIn(document.Offsets, at.From, at.To), block); ok {
				offsets[place] = found
				continue
			}
			if s.from.entries != nil {
				if entry := s.from.entries[was+index]; entry.text == strings.TrimRight(document.Markdown[at.From:at.To], "\r\n") {
					offsets[place] = withItsTop(placesIn(entry.source, block, at.From-entry.start, false), block, at)
					continue
				}
			}
			asked, named = append(asked, place), append(named, renamed.now+index)
			pieces = append(pieces, pieceOf(document, place, at))
		}
	}
	if len(pieces) > 0 {
		readings, err := codec.Read(ctx, pieces)
		if err != nil {
			return err
		}
		for index, reading := range readings {
			place, block := asked[index], blocks[named[index]]
			offsets[place] = withItsTop(placesIn(reading.Source, block, laidOut[place].From, false), block, laidOut[place])
		}
	}
	document.Offsets = replaced(document.Offsets, laidOut, offsets)
	return nil
}

func standIns(blocks []*pmdoc.Node, from, to int) []pmdoc.BlockOffset {
	var offsets []pmdoc.BlockOffset
	for _, block := range blocks {
		if id := block.ID(); id != "" {
			offsets = append(offsets, pmdoc.BlockOffset{ID: id, Type: block.Type, From: from, To: to})
			from = to
		}
	}
	return offsets
}

func withItsTop(offsets []pmdoc.BlockOffset, block *pmdoc.Node, at pmdoc.LaidOutBlock) []pmdoc.BlockOffset {
	if block.ID() == "" || len(offsets) > 0 && offsets[0].ID == block.ID() {
		return offsets
	}
	return append(standIns([]*pmdoc.Node{block}, at.From, at.To), offsets...)
}

func pieceOf(document *pmdoc.RenderedDocument, index int, at pmdoc.LaidOutBlock) doctext.Piece {
	piece := doctext.Piece{Markdown: document.Markdown[at.From:at.To], Source: doctext.Stored, Place: doctext.Inside}
	if index == 0 {
		piece.Place = doctext.Opening
	}
	piece.Footnotes = slices.DeleteFunc(slices.Clone(document.Layout.FootnoteLabels()), func(label string) bool {
		return slices.ContainsFunc(at.Labels, func(own string) bool { return pmdoc.FootnoteLabelKey(own) == pmdoc.FootnoteLabelKey(label) })
	})
	return piece
}

func namedInOrder(offsets []pmdoc.BlockOffset, block *pmdoc.Node) ([]pmdoc.BlockOffset, bool) {
	named := slices.Clone(offsets)
	at, fits := 0, true
	eachPlaced(block, func(node *pmdoc.Node) {
		if fits = fits && at < len(named) && named[at].Type == node.Type && node.ID() != ""; fits {
			named[at].ID = node.ID()
			at++
		}
	})
	return named, fits && at == len(named)
}

func replaced(offsets []pmdoc.BlockOffset, blocks []pmdoc.LaidOutBlock, by map[int][]pmdoc.BlockOffset) []pmdoc.BlockOffset {
	made := make([]pmdoc.BlockOffset, 0, len(offsets))
	for index, block := range blocks {
		if named, found := by[index]; found {
			made = append(made, named...)
			continue
		}
		made = append(made, pmdoc.OffsetsIn(offsets, block.From, block.To)...)
	}
	return made
}

func eachPlaced(node *pmdoc.Node, visit func(node *pmdoc.Node)) {
	switch node.Type {
	case "table_row":
		return
	case "list_item":
	default:
		visit(node)
	}
	switch node.Type {
	case "paragraph", "heading", "code_block", "table":
		return
	}
	for _, child := range node.Children {
		eachPlaced(child, visit)
	}
}
