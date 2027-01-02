// Package docupload reads the text that an upload gives a document. It hands a doctext.Codec only
// the parts that differ from the stored text, and the whole text where the parts cannot answer.
//
// Each part goes with the unchanged block on each side of it, and holds only where both read as they
// are stored. A block beside a part is judged by its text before its node, since the nodes of a live
// document hold things that no Markdown holds. One letter stands for a neighbour that costs more to
// read than the part, and for a stored question that breaks its content rule: two browsers can leave
// one, an upload that does not change it keeps it, and the editor's code reads no question of its text.
package docupload

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/blockcut"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

// Reading is what an upload makes of a stored document. Changes replace its blocks, in order: they are
// empty where the upload changes nothing. A change whose blocks hold a typed block without an id has no
// Written: the caller gives the ids, and then writes those blocks. Where the parts could not answer, Why
// says what asked for the whole text, and Whole is its reading, unless a stored block stays in it.
type Reading struct {
	Changes []doctext.Change
	Whole   *doctext.Reading
	Why     string
	// Alike are the sums of the blocks that read as the stored ones in their place, where the upload
	// spells much of it otherwise. A later Read that is given them does not ask for those blocks again.
	Alike [][]byte
	// Reach is what the codec read, and why.
	Reach   Reach
	kept    []*pmdoc.Node
	unlinks bool
	held    []heldAsk
}

// Refusal is why no document holds the text that was read, or nil. question says that a question of a
// wrong shape is why.
func (r Reading) Refusal() (err error, question bool) {
	switch {
	case r.Whole == nil:
		return nil, false
	case r.Whole.Refused != nil:
		return r.Whole.Refused, false
	case len(r.Whole.Broken) == 0:
		return nil, false
	}
	broken := r.Whole.Broken[0]
	if err := pmdoc.UploadContentError(r.Whole.Blocks); err != nil {
		return err, pmdoc.TypeWaitsOnPerson(broken.Type)
	}
	return pmdoc.BrokenContentError(broken.Type, broken.ID, broken.Rule, broken.Broke), pmdoc.TypeWaitsOnPerson(broken.Type)
}

const (
	wholeUnplaced = "a stored block has no place of its own in the stored text"
	wholeUnproved = "the stored text was not read back as the document"
	wholeUnread   = "a stored block whose Markdown alone says how it reads"
	wholeEmpty    = "the upload leaves no block"
	wholePart     = "a changed part does not read as it does in the document"
)

// Read answers what text makes of the stored document. recalled answers the Alike of earlier uploads to
// it, and can be nil. An error is its own, or means that codec gave no answer.
//
// A block that the upload spells otherwise and that reads as the stored one keeps its stored text. Read
// then puts the stored spelling in its place and reads what is left once more, beside it.
func Read(ctx context.Context, codec doctext.Codec, stored *pmdoc.RenderedDocument, text string, recalled func() ([][]byte, error)) (Reading, error) {
	r, text := readerOf(codec, stored, text)
	out, err := r.upload(ctx, text, recalled)
	out.Reach = Reach{Bytes: r.size, Why: r.reason(out.Why)}
	return out, err
}

func readerOf(codec doctext.Codec, stored *pmdoc.RenderedDocument, text string) (*reader, string) {
	text = strings.TrimPrefix(pmdoc.LineFeeds(text), "\ufeff")
	return &reader{codec: codec, stored: stored, notes: pmdoc.FootnoteDefinitionLabels(stored.Tree), summed: map[string]struct{}{}}, text
}

func (r *reader) upload(ctx context.Context, text string, recalled func() ([][]byte, error)) (Reading, error) {
	if why := r.document(); why != "" {
		r.remembers = len(text) >= blockcut.Large
		out, err := r.whole(ctx, text, why)
		if err != nil {
			return Reading{}, err
		}
		r.rememberWritten(text, out, nil)
		out.Alike = r.sums
		return out, nil
	}
	sent := r.asked(text)
	known, found, err := r.recall(sent, recalled)
	if err != nil {
		return Reading{}, err
	}
	if len(found) > 0 {
		out, ok, err := r.settled(ctx, known, found)
		if err != nil || ok {
			return out, err
		}
	}
	out, _, err := r.settled(ctx, sent, nil)
	return out, err
}

// asked is a text and its parts to read, or why it is read whole.
type asked struct {
	text      string
	stretches []*stretch
	why       string
	every     bool
}

func (r *reader) asked(text string) asked {
	a := asked{text: text}
	l, rest := r.top, text
	if front := frontMatter(text); front > 0 && r.front != nil {
		l, rest = r.behind, strings.TrimLeft(text[front:], "\n")
		if stored := r.front.places[0]; strings.TrimRight(text[:front], "\n") != r.front.text[stored.Start:stored.End] {
			a.stretches = append(a.stretches, &stretch{in: r.front, to: 1, text: text[:front]})
		}
	}
	parts, why := textparts.Changed(l.text, l.places, rest)
	if why == textparts.EveryBlock {
		parts, a.every = textparts.InEveryBlock(l.text, l.places, rest)
	}
	if why != "" && !a.every {
		a.why = why
		return a
	}
	a.stretches = append(a.stretches, l.stretches(parts, rest, len(text)-len(rest), nil)...)
	for _, s := range a.stretches {
		r.cut(s)
	}
	return a
}

// inNoBlock says that every block changed and no part of a block can be read alone, so that the whole
// text is less to read than each block beside its stored one.
func (a asked) inNoBlock() bool {
	return a.every && !slices.ContainsFunc(a.stretches, func(s *stretch) bool { return s.inner != nil || s.read })
}

func (a asked) unread() []*stretch {
	var unread []*stretch
	for _, s := range a.stretches {
		unread = s.unread(unread)
	}
	return unread
}

// covers says whether a part of the upload holds the stored bytes from to to.
func (a asked) covers(from, to int) bool {
	return slices.ContainsFunc(a.stretches, func(s *stretch) bool {
		covered := false
		s.leaves(func(leaf *stretch) {
			l := leaf.in
			covered = covered || l.first+l.start(leaf.from) < to && l.first+l.start(leaf.to) > from
		})
		return covered
	})
}

const mostRounds = 8

// settled reads a, whose text has the stored spelling in the place of each of recalled. ok is false
// where a part says nothing of a text that has them as they were sent. Each round gives the blocks that
// read as stored ones their stored text, and the next one reads the changes between them, where such
// blocks can stand inside a changed one.
func (r *reader) settled(ctx context.Context, a asked, recalled []alike) (out Reading, ok bool, err error) {
	out, found, ok, err := r.read(ctx, a, len(recalled) > 0)
	if err != nil || !ok {
		return Reading{}, ok, err
	}
	if slices.ContainsFunc(recalled, func(one alike) bool { return a.covers(one.span()) }) {
		return Reading{}, false, nil
	}
	for round := 0; len(found) > 0 && round < mostRounds; round++ {
		r.rememberAlike(a.text, found)
		text := withStored(a.text, found)
		if text == a.text {
			break
		}
		next := r.asked(text)
		kept, inside, stays, err := r.read(ctx, next, true)
		if err != nil {
			return Reading{}, false, err
		}
		if !stays || !r.sameBlocks(out, kept) {
			break
		}
		kept.Why = out.Why
		a, out, found = next, kept, inside
	}
	r.rememberWritten(a.text, out, a.stretches)
	out.Alike = r.sums
	return out, true, nil
}

// read answers a, and its blocks that read as a stored one which they spell otherwise. ok is false where
// a has to be read whole and partly says that it must not be.
func (r *reader) read(ctx context.Context, a asked, partly bool) (out Reading, found []alike, ok bool, err error) {
	whole := func(why string) (Reading, []alike, bool, error) {
		if partly {
			return Reading{}, nil, false, nil
		}
		out, err := r.whole(ctx, a.text, why)
		return out, r.staysInWhole(out, a.text), err == nil, err
	}
	if a.why != "" {
		return whole(a.why)
	}
	if err := r.readWords(ctx, a.stretches); err != nil {
		return Reading{}, nil, false, err
	}
	if a.inNoBlock() {
		return whole(textparts.EveryBlock)
	}
	for {
		unread := a.unread()
		if len(unread) == 0 {
			break
		}
		pieces := r.pieces(unread)
		r.size += sizeOf(pieces)
		readings, err := r.codec.Read(ctx, pieces)
		if err != nil {
			return Reading{}, nil, false, err
		}
		for index, s := range unread {
			if s.take(readings[2*index], readings[2*index+1]) {
				continue
			}
			if partly || s.outer == nil {
				return whole(wholePart)
			}
			s.outer.inner = nil
		}
	}
	r.lists = r.lists || a.readsOtherItems()
	out.kept = r.kept
	left := len(r.kept)
	for _, s := range a.stretches {
		changes := s.changes()
		if s.inner != nil || s.words != nil {
			blocks, ok := pmdoc.BlocksAsRead(&pmdoc.Node{Type: "doc", Children: changes[0].Blocks})
			if !ok || pmdoc.UploadContentError(blocks) != nil {
				return whole(wholePart)
			}
			for index := range changes {
				changes[index].Blocks = blocks
			}
		}
		out.Changes = append(out.Changes, changes...)
		left += len(changes[0].Blocks) - (s.to - s.from)
		s.leaves(func(leaf *stretch) { found = leaf.stays(found, a.text) })
	}
	if left == 0 {
		return whole(wholeEmpty)
	}
	return out, found, true, nil
}

func (r *reader) staysInWhole(out Reading, text string) []alike {
	whole := out.Whole
	if whole == nil || len(out.held) > 0 || whole.Refused != nil || len(whole.Broken) > 0 || whole.Written != nil && !whole.Written.Same {
		return nil
	}
	s := &stretch{in: r.top, to: len(r.top.blocks), text: text, blocks: whole.Blocks, sent: whole.Starts}
	return s.stays(nil, text)
}

type reader struct {
	codec  doctext.Codec
	stored *pmdoc.RenderedDocument
	notes  []string
	top    *level
	kept   []*pmdoc.Node

	front, behind *level

	size      int
	lists     bool
	remembers bool
	sums      [][]byte
	summed    map[string]struct{}
}

func (r *reader) pieces(stretches []*stretch) []doctext.Piece {
	pieces := make([]doctext.Piece, 0, 2*len(stretches))
	for _, s := range stretches {
		pieces = append(pieces, s.piece(s.text, r.notes), s.piece(s.in.text[s.in.start(s.from):s.in.start(s.to)], r.notes))
		old := &pieces[len(pieces)-1]
		old.Source, old.WriteBack = doctext.Stored, false
	}
	return pieces
}

func (r *reader) whole(ctx context.Context, text, why string) (Reading, error) {
	text, held := r.withoutBrokenAsks(text)
	r.size += len(text)
	readings, err := r.codec.Read(ctx, []doctext.Piece{{Markdown: text, Source: doctext.Sent, Place: doctext.Whole, WriteBack: true}})
	if err != nil {
		return Reading{}, err
	}
	whole := &readings[0]
	if err := putBack(ctx, r.codec, held, whole); err != nil {
		return Reading{}, err
	}
	return Reading{Whole: whole, Why: why, held: held}, nil
}

type level struct {
	blocks []*pmdoc.Node
	asRead []*pmdoc.Node
	places []textparts.Block
	text   string
	first  int
	base   int
	above  int
	parent string
	opens  bool
	gap    string
	table  *table
	list   *list
}

// document lays out the stored document, or says why only its whole text can be read.
func (r *reader) document() (why string) {
	if r.stored.Schema != pmdoc.ServedSchema() || !r.stored.Layout.Reading().Known() {
		return wholeUnproved
	}
	ids := make(map[string]struct{}, len(r.stored.Offsets))
	for _, offset := range r.stored.Offsets {
		ids[offset.ID] = struct{}{}
	}
	if len(ids) < len(r.stored.Offsets) {
		return wholeUnplaced
	}
	blocks, text := r.stored.Tree.Children, r.stored.Markdown
	places, ok := placesOf(blocks, r.stored.Offsets, text, 0)
	if !ok {
		return wholeUnplaced
	}
	if r.kept, ok = pmdoc.BlocksAsRead(r.stored.Tree); !ok {
		return wholeUnread
	}
	r.top = &level{blocks: blocks, asRead: r.kept, places: places, text: text, opens: true, gap: "\n\n"}
	if len(blocks) > 1 && blocks[0].Type == "frontmatter" && !r.top.empty(1) {
		r.front, r.behind = r.top.part(0, 1), r.top.part(1, len(blocks))
	}
	return ""
}

// frontMatter is the size of the front matter that text opens with, with the end of its last line.
func frontMatter(text string) int {
	at := 0
	for line := range strings.Lines(text) {
		if closes := strings.TrimRight(line, " \t\n") == "---"; at == 0 && !closes {
			return 0
		} else if at > 0 && closes {
			return at + len(line)
		}
		at += len(line)
	}
	return 0
}

// part is the blocks from to to of a document as a level of their own.
func (l *level) part(from, to int) *level {
	start := l.start(from)
	out := *l
	out.blocks, out.asRead, out.places = l.blocks[from:to], l.asRead[from:to], slices.Clone(l.places[from:to])
	out.text, out.first, out.base, out.above, out.opens = l.text[start:l.start(to)], start, start, from, from == 0
	for index := range out.places {
		out.places[index].Start -= start
		out.places[index].End -= start
	}
	return &out
}

func placesOf(blocks []*pmdoc.Node, offsets []pmdoc.BlockOffset, text string, base int) ([]textparts.Block, bool) {
	places := make([]textparts.Block, len(blocks))
	at := 0
	for index, block := range blocks {
		for at < len(offsets) && offsets[at].ID != block.ID() {
			at++
		}
		if block.ID() == "" || at == len(offsets) {
			return nil, false
		}
		start, end := offsets[at].From-base, offsets[at].To-base
		if start < 0 || end > len(text) {
			return nil, false
		}
		places[index] = textparts.Block{Range: textparts.Range{Start: start, End: start + len(strings.TrimRight(text[start:end], "\n"))}, Kind: block.Type}
	}
	return places, true
}

func (l *level) start(block int) int {
	switch block {
	case 0:
		return 0
	case len(l.places):
		return len(l.text)
	}
	return l.places[block].Start
}

func (l *level) empty(block int) bool { return l.places[block].Start == l.places[block].End }

func (l *level) stretches(parts []textparts.Part, text string, begin int, outer *stretch) []*stretch {
	out := make([]*stretch, len(parts))
	block := 0
	for index, part := range parts {
		for l.start(block) < part.Stored.Start {
			block++
		}
		from := block
		for l.start(block) < part.Stored.End {
			block++
		}
		out[index] = &stretch{in: l, from: from, to: block, text: text[part.New.Start:part.New.End], begin: begin + part.New.Start, outer: outer}
	}
	return out
}

type stretch struct {
	in       *level
	from, to int
	text     string
	begin    int
	outer    *stretch
	inner    []*stretch

	lead, tail int
	before     int
	read       bool
	at         int
	blocks     []*pmdoc.Node
	sent       []int
	links      bool
	written    *doctext.Writing
	words      []doctext.Change
	grew       doctext.Counts
}

func (s *stretch) unread(out []*stretch) []*stretch {
	if s.inner == nil {
		if s.read {
			return out
		}
		return append(out, s)
	}
	for _, inner := range s.inner {
		out = inner.unread(out)
	}
	return out
}

func (s *stretch) piece(text string, notes []string) doctext.Piece {
	l := s.in
	s.lead, s.tail = l.filledBefore(s.from), l.filledFrom(s.to)
	first, before, after := s.from, "", ""
	if s.lead >= 0 {
		first = s.lead
		before = l.beside(s.lead) + l.text[l.places[s.lead].End:l.start(s.from)]
	} else {
		before = l.text[:l.start(s.from)]
	}
	if s.tail >= 0 {
		after = l.text[l.start(s.to):l.places[s.tail].Start] + l.beside(s.tail) + "\n"
	}
	piece := doctext.Piece{Markdown: before + text + after, Source: doctext.Sent, Place: doctext.Inside, Parent: l.parent, WriteBack: true}
	if l.opens && (first == 0 || s.lead < 0) {
		piece.Place = doctext.Opening
	}
	if s.before = len(before); l.table != nil {
		piece.Markdown = l.table.head + piece.Markdown
	}
	piece.Footnotes = definedOutside(piece.Markdown, notes)
	return piece
}

func definedOutside(text string, notes []string) []string {
	if len(notes) == 0 || !strings.Contains(text, "[^") {
		return nil
	}
	own := pmdoc.DefinedFootnoteLabels(text)
	var outside []string
	for _, label := range notes {
		if !slices.Contains(own, label) && !slices.Contains(outside, label) {
			outside = append(outside, label)
		}
	}
	return outside
}

func (s *stretch) take(reading, old doctext.Reading) bool {
	if reading.Refused != nil || len(reading.Broken) > 0 || old.Refused != nil || reading.Open {
		return false
	}
	if reading.Written != nil && !reading.Written.Same {
		return false
	}
	blocks := reading.Blocks
	var text string
	var starts []int
	if reading.Written != nil {
		text, starts = reading.Written.Markdown, reading.Written.Starts
	}
	if s.in.table != nil {
		var ok bool
		if blocks, text, starts, ok = s.in.table.rowsOf(reading); !ok {
			return false
		}
	}
	if s.in.list != nil {
		var ok bool
		if blocks, starts, ok = s.in.list.itemsOf(reading, max(s.lead, 0)); !ok {
			return false
		}
	}
	line := func(block int) string {
		if block >= len(starts) {
			return ""
		}
		end := len(text)
		if block+1 < len(starts) {
			end = starts[block+1]
		}
		return strings.TrimRight(text[starts[block]:end], "\n")
	}
	first, last := 0, len(blocks)
	if s.lead >= 0 {
		if last == 0 || !s.in.stands(blocks[0], line(0), s.lead) {
			return false
		}
		first++
	}
	if s.tail >= 0 {
		if last--; last < first || !s.in.stands(blocks[last], line(last), s.tail) {
			return false
		}
	}
	s.blocks, s.links, s.read = blocks[first:last], reading.Links, true
	if s.in.table != nil {
		s.sent = textparts.Lines(s.text)
	} else if s.in.list == nil && len(reading.Starts) == len(blocks) {
		for _, start := range reading.Starts[first:last] {
			s.sent = append(s.sent, start-s.before)
		}
	}
	if reading.Written == nil {
		return true
	}
	s.written, s.grew = &doctext.Writing{Same: true}, grewBy(old.Counts, reading.Written.Counts)
	if first == last {
		return true
	}
	end := len(text)
	if last < len(blocks) {
		end = starts[last]
	}
	s.written.Markdown = strings.TrimRight(text[starts[first]:end], "\n")
	for _, at := range starts[first:last] {
		s.written.Starts = append(s.written.Starts, at-starts[first])
	}
	if s.in.table != nil {
		return true
	}
	offsets := reading.Written.Offsets
	if s.in.list != nil {
		offsets = s.in.list.offsetsOf(*reading.Written)
	}
	for _, offset := range offsets {
		offset.From, offset.To = offset.From-starts[first], offset.To-starts[first]
		if offset.From >= 0 && offset.From <= len(s.written.Markdown) {
			offset.ID, offset.To = movedPath(offset.ID, nil, -first), min(offset.To, len(s.written.Markdown))
			s.written.Offsets = append(s.written.Offsets, offset)
		}
	}
	return true
}

func grewBy(before, after doctext.Counts) doctext.Counts {
	return doctext.Counts{Elements: after.Elements - before.Elements, Nodes: after.Nodes - before.Nodes, Cells: after.Cells - before.Cells}
}

func (l *level) filledBefore(block int) int {
	for block--; block >= 0 && l.empty(block); block-- {
	}
	return block
}

func (l *level) filledFrom(block int) int {
	for block < len(l.blocks) && l.empty(block) {
		block++
	}
	if block == len(l.blocks) {
		return -1
	}
	return block
}

const largeBlock = 1024

func (l *level) lettered(block int) bool {
	place := l.places[block]
	return l.ofBlocks() && place.Kind != "footnote_definition" && (l.large(block) || pmdoc.AskWrittenContentError(l.blocks[block]) != nil)
}

// ofBlocks says that l holds whole blocks, and not the rows or the items of one.
func (l *level) ofBlocks() bool { return l.table == nil && l.list == nil }

func (l *level) large(block int) bool { return l.places[block].End-l.places[block].Start >= largeBlock }

func (l *level) beside(block int) string {
	place := l.places[block]
	text := l.text[place.Start:place.End]
	if !l.lettered(block) {
		return text
	}
	switch place.Kind {
	case "bullet_list", "ordered_list":
		marker, _, _ := strings.Cut(text, " ")
		return marker + " z"
	case "blockquote":
		return "> z"
	}
	return "z"
}

func (l *level) stands(read *pmdoc.Node, written string, block int) bool {
	if !l.lettered(block) {
		place := l.places[block]
		return read.Type == place.Kind && (written == l.text[place.Start:place.End] || bare(read).Equal(bare(l.blocks[block])))
	}
	kind := "paragraph"
	if stored := l.places[block].Kind; stored == "bullet_list" || stored == "ordered_list" || stored == "blockquote" {
		kind = stored
	}
	if read.Type != kind {
		return false
	}
	for len(read.Children) == 1 {
		read = read.Children[0]
	}
	return read.Type == "text" && read.Text == "z"
}

func bare(block *pmdoc.Node) *pmdoc.Node {
	block = pmdoc.StripAnchorMarks(block)
	pmdoc.StripServerOwnedAttrs(block)
	return block
}

func (s *stretch) changes() []doctext.Change {
	from, to := s.in.above+s.from, s.in.above+s.to
	if s.inner == nil && s.words == nil {
		return []doctext.Change{{From: from, To: to, Blocks: s.blocks, Written: s.written, Grew: s.grew}}
	}
	block := s.blocks
	if s.inner != nil {
		block = []*pmdoc.Node{s.block()}
	}
	unwritten, grew := false, doctext.Counts{}
	s.leaves(func(leaf *stretch) {
		unwritten = unwritten || leaf.written == nil
		grew.Elements += leaf.grew.Elements
		grew.Nodes += leaf.grew.Nodes
		grew.Cells += leaf.grew.Cells
	})
	if unwritten {
		return []doctext.Change{{From: from, To: to, Blocks: block, Grew: grew}}
	}
	var out []doctext.Change
	s.leaves(func(leaf *stretch) {
		changes := leaf.words
		if changes == nil {
			within, written := leaf.replacement()
			changes = []doctext.Change{{Written: &written, Inside: &within, Grew: leaf.grew}}
		}
		for _, change := range changes {
			change.From, change.To, change.Blocks = from, to, block
			out = append(out, change)
		}
	})
	return out
}

func (s *stretch) leaves(visit func(*stretch)) {
	if s.inner == nil {
		visit(s)
	}
	for _, inner := range s.inner {
		inner.leaves(visit)
	}
}

func (s *stretch) block() *pmdoc.Node {
	block := *s.in.blocks[s.from]
	block.Children = nil
	if table := s.inner[0].in.table; table != nil {
		block.Children = append(block.Children, table.heading)
	}
	next := 0
	for _, inner := range s.inner {
		block.Children = append(block.Children, inner.in.blocks[next:inner.from]...)
		inner.at = len(block.Children)
		if inner.inner != nil {
			block.Children = append(block.Children, inner.block())
		} else {
			block.Children = append(block.Children, inner.blocks...)
		}
		next = inner.to
	}
	block.Children = append(block.Children, s.inner[0].in.blocks[next:]...)
	return &block
}

func (s *stretch) replacement() (doctext.Within, doctext.Writing) {
	l, written := s.in, *s.written
	from, to := 0, len(strings.TrimRight(l.text, "\n"))
	lead, tail := "", ""
	if s.from > 0 {
		from, lead = l.places[s.from-1].End, l.gap
	}
	if s.to < len(l.places) {
		to, tail = l.places[s.to].Start, l.gap
	}
	if len(s.blocks) == 0 && lead != "" {
		tail = ""
		if s.to == len(l.places) {
			lead = ""
		}
	} else if len(s.blocks) == 0 {
		tail = ""
	}
	written.Markdown = lead + written.Markdown + tail
	written.Starts = slices.Clone(written.Starts)
	for index := range written.Starts {
		written.Starts[index] += len(lead)
	}
	above := s.outer.path()
	written.Offsets = slices.Clone(written.Offsets)
	for index, offset := range written.Offsets {
		offset.From, offset.To = offset.From+len(lead), offset.To+len(lead)
		offset.ID = movedPath(offset.ID, above, s.at)
		written.Offsets[index] = offset
	}
	return doctext.Within{From: l.base + from, To: l.base + to}, written
}
