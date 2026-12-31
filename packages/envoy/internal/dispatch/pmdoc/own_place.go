package pmdoc

import (
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// PlaceRow is what the row of a comment, a suggestion or an ask says of the text it stands on:
// its mark, the quote it holds and the id of the block it names, or "" where it names none.
type PlaceRow struct {
	Mark    MarkRef
	Quote   string
	BlockID string
}

// OwnPlace is the one text of a document on which a comment, a suggestion or an ask stands.
// Range runs from its first character to its last, and Quote is the text a quote of it reads.
// Torn says that words without the mark stand between the marked ones, where all the text from the first to the last is not
// the row's quote, or that something does which no quote shows: a picture, a footnote reference, HTML, a divider or a typed
// block without text.
// Parts holds the text of each textblock where the marked text stands in several table cells, or where that of several
// textblocks is one place only because nothing tells one part from another; it is nil for every other place.
type OwnPlace struct {
	Range Range
	Quote string
	Attrs MarkAttrs
	Torn  bool
	Parts []PlacePart
}

// PlacePart is the text that an OwnPlace has in one textblock.
// Marked is nil but in a part that PlaceFinder.Pieces returns.
type PlacePart struct {
	Range  Range
	Quote  string
	Marked []Range
}

// PlaceFinder finds the own place of each comment, suggestion and ask of one document.
//
// A place is a run of marked text. A run over several textblocks holds a place for each shortest group of neighbouring
// textblocks whose marked text contains the quote, and one for what is left on each side of such a group. Marked text
// that does not contain the quote stands for the stretch of the document that is the quote, where the stretch holds it,
// some of the stretch has no mark and no other such stretch holds all the marked text of this one.
// No stretch holds anything of the front matter.
// A stretch over several textblocks begins and ends in one that holds marked text of it. It takes no words of a textblock
// without the mark between them while other marked words, which are no copy of the ones it holds, are left outside it, in
// the named block where that holds the stretch. An end of a stretch that has no mark is white space, or nothing but closing
// punctuation stands between it and the next white space, before a first word nothing but opening punctuation: sky-high, C++
// and 10% are one word each. No hard line break stands between such an end and the marked text.
type PlaceFinder struct {
	text   *QuoteFinder
	marks  map[MarkRef][]MarkFound
	named  map[string]struct{}
	spans  map[string][]BlockSpan
	unread []Range
	cells  []Range
	worded []Range
	breaks []int
}

// NewPlaceFinder reads the marks of rows in the document of text.
func NewPlaceFinder(text *QuoteFinder, rows []PlaceRow) *PlaceFinder {
	refs := make([]MarkRef, len(rows))
	named := make(map[string]struct{}, len(rows))
	for index, row := range rows {
		refs[index] = row.Mark
		if row.BlockID != "" {
			named[row.BlockID] = struct{}{}
		}
	}
	return &PlaceFinder{text: text, marks: FindMarkPlaces(text.doc, refs), named: named}
}

// Marked returns the attributes of the first text that carries the mark, or false where none does.
func (f *PlaceFinder) Marked(mark MarkRef) (MarkAttrs, bool) {
	runs := f.marks[mark]
	if len(runs) == 0 {
		return MarkAttrs{}, false
	}
	return runs[0].Attrs, true
}

// Pieces returns, in document order, the text of each textblock from its first marked character to its last.
// Marked holds the stretches of it that carry the mark.
func (f *PlaceFinder) Pieces(mark MarkRef) ([]PlacePart, error) {
	runs := f.marks[mark]
	parts := markedParts(runs)
	var pieces []PlacePart
	for from := 0; from < len(parts); {
		piece, to := PlacePart{Marked: []Range{parts[from].Range}}, from+1
		for ; to < len(parts) && parts[to].block == parts[from].block; to++ {
			piece.Marked = append(piece.Marked, parts[to].Range)
		}
		place, err := f.together(runs, parts[from:to])
		if err != nil {
			return nil, err
		}
		piece.Range, piece.Quote = place.Range, place.Quote
		pieces = append(pieces, piece)
		from = to
	}
	return pieces, nil
}

// SameWords returns the ranges that own, stretches of the text of f in from, have in the text of other in to, which holds
// the same words. It leaves out a stretch without text, and returns nil where the two texts are not of one length.
func (f *QuoteFinder) SameWords(from Range, own []Range, other *QuoteFinder, to Range) ([]Range, error) {
	words, err := f.textIn(from)
	if err != nil {
		return nil, err
	}
	same, err := other.textIn(to)
	if err != nil || len(words.positions) != len(same.positions) {
		return nil, err
	}
	ranges := make([]Range, 0, len(own))
	for _, stretch := range own {
		first, _ := slices.BinarySearch(words.positions, stretch.From)
		after, _ := slices.BinarySearch(words.positions, stretch.To)
		if first < after {
			ranges = append(ranges, Range{From: same.positions[first], To: same.positions[after-1] + 1})
		}
	}
	return ranges, nil
}

// MarkedOutside says whether text outside ranges carries the mark.
func (f *PlaceFinder) MarkedOutside(mark MarkRef, ranges []Range) bool {
	return slices.ContainsFunc(f.marks[mark], func(run MarkFound) bool {
		return !slices.ContainsFunc(ranges, func(r Range) bool { return r.From <= run.Range.From && run.Range.To <= r.To })
	})
}

// NamesSeveral says whether several blocks carry the id that row names.
func (f *PlaceFinder) NamesSeveral(row PlaceRow) bool { return len(f.blocksNamed(row.BlockID)) > 1 }

// Find returns the own place of row, which is one of the finder's rows, or false where it has none.
// Where a row has no quote and no block, as at a create, and one text is marked several times, but not in several table cells,
// the place is the first of them.
// All the marked text of the named block, or of the document where no such block stands, is the place where it stands in
// several table cells and joined it is the quote. Words of one cell are never completed with those of another.
// Else the place is the first of these: the only place, with all its cells where it stands in several; of several, the one in the named block that contains the quote, where
// no second one there does; where no place contains the quote, all the marked text of the named block together, or of the
// document where the row names no block that stands, or of the one textblock that holds it all.
// Where only places outside the named block contain the quote, all the marked text of that block together is the place, if it
// and the quote share more than half of the words of each.
// Where marked text stands in two blocks of the named id, only the first of the three counts.
// A place outside the named block that does not contain the quote is not the row's own while the named block holds the quote.
func (f *PlaceFinder) Find(row PlaceRow) (OwnPlace, bool, error) {
	place, found, err := f.find(row)
	if err != nil || !found {
		return OwnPlace{}, false, err
	}
	if !place.quoted {
		if left, err := f.quoteLeftBehind(row, place.Range); err != nil || left {
			return OwnPlace{}, false, err
		}
	}
	place.Torn = place.Torn || f.holdsUnread(place.Range)
	return place.OwnPlace, true, nil
}

func (f *PlaceFinder) holdsUnread(place Range) bool {
	if f.unread == nil {
		f.unread = []Range{}
		walk(f.text.doc, func(node *Node, _ []int, pos, end int) bool {
			if noQuoteShows(node) {
				f.unread = append(f.unread, Range{From: pos, To: end})
			}
			return true
		})
	}
	return slices.ContainsFunc(f.unread, func(node Range) bool { return overlap(node, place) })
}

func (f *PlaceFinder) quoteLeftBehind(row PlaceRow, place Range) (bool, error) {
	blocks := f.blocksNamed(row.BlockID)
	if slices.ContainsFunc(blocks, func(block BlockSpan) bool { return overlap(place, block.Content) }) {
		return false, nil
	}
	for _, block := range blocks {
		if matches, err := f.text.EachPlainIn(row.Quote, block.Content); err != nil || len(matches) > 0 {
			return true, err
		}
	}
	return false, nil
}

func (f *PlaceFinder) find(row PlaceRow) (candidatePlace, bool, error) {
	runs := f.marks[row.Mark]
	if len(runs) == 0 {
		return candidatePlace{}, false, nil
	}
	parts := markedParts(runs)
	if place, whole, err := f.quotedWhole(row, runs, parts); err != nil || whole {
		return place, whole, err
	}
	if row.Quote == "" && row.BlockID == "" && !f.inSeveralCells(parts) &&
		!slices.ContainsFunc(runs[1:], func(run MarkFound) bool { return run.Quote != runs[0].Quote }) {
		first := OwnPlace{Range: runs[0].Range, Quote: lineending.ToLF(runs[0].Quote), Attrs: runs[0].Attrs}
		return candidatePlace{OwnPlace: first}, true, nil
	}
	places, err := f.places(row, runs, parts)
	if err != nil {
		return candidatePlace{}, false, err
	}
	if len(places) == 1 {
		if !f.inSeveralCells(parts) {
			return places[0], true, nil
		}
		place, err := f.together(runs, parts)
		return candidatePlace{OwnPlace: place, quoted: places[0].quoted}, err == nil, err
	}
	blocks := f.blocksNamed(row.BlockID)
	holding := slices.DeleteFunc(slices.Clone(blocks), func(block BlockSpan) bool {
		return !slices.ContainsFunc(parts, func(part markedPart) bool { return overlap(part.Range, block.Content) })
	})
	if len(holding) > 1 {
		return candidatePlace{}, false, nil
	}
	if slices.ContainsFunc(places, func(place candidatePlace) bool { return place.quoted }) {
		var own []candidatePlace
		for _, place := range places {
			if place.quoted && len(holding) == 1 && overlap(place.Range, holding[0].Content) {
				own = append(own, place)
			}
		}
		if len(own) == 0 && len(holding) == 1 {
			inside := slices.DeleteFunc(slices.Clone(parts), func(part markedPart) bool { return !overlap(part.Range, holding[0].Content) })
			known := map[string]int32{}
			if alike, _ := ShareMoreThanHalf(WordsOf(joinedText(inside), known), WordsOf(row.Quote, known)); alike {
				place, err := f.together(runs, inside)
				return candidatePlace{OwnPlace: place}, err == nil, err
			}
		}
		if len(own) != 1 {
			return candidatePlace{}, false, nil
		}
		return own[0], true, nil
	}
	switch {
	case len(holding) == 1:
		parts = slices.DeleteFunc(parts, func(part markedPart) bool { return !overlap(part.Range, holding[0].Content) })
	case len(blocks) > 0 && parts[0].block != parts[len(parts)-1].block:
		return candidatePlace{}, false, nil
	}
	place, err := f.together(runs, parts)
	return candidatePlace{OwnPlace: place}, err == nil, err
}

func (f *PlaceFinder) quotedWhole(row PlaceRow, runs []MarkFound, parts []markedPart) (candidatePlace, bool, error) {
	blocks := f.blocksNamed(row.BlockID)
	if len(blocks) > 1 {
		return candidatePlace{}, false, nil
	}
	if len(blocks) == 1 {
		parts = slices.DeleteFunc(slices.Clone(parts), func(part markedPart) bool { return !overlap(part.Range, blocks[0].Content) })
	}
	if joinedText(parts) != row.Quote || !f.inSeveralCells(parts) {
		return candidatePlace{}, false, nil
	}
	place, err := f.together(runs, parts)
	return candidatePlace{OwnPlace: place, quoted: true}, err == nil, err
}

func (f *PlaceFinder) inSeveralCells(parts []markedPart) bool {
	if len(parts) < 2 {
		return false
	}
	held := false
	for _, cell := range f.tableCells() {
		if slices.ContainsFunc(parts, func(part markedPart) bool { return overlap(part.Range, cell) }) {
			if held {
				return true
			}
			held = true
		}
	}
	return false
}

func (f *PlaceFinder) crossesCells(place Range) bool {
	return slices.ContainsFunc(f.tableCells(), func(cell Range) bool {
		return overlap(cell, place) && (place.From < cell.From || cell.To < place.To)
	})
}

func (f *PlaceFinder) tableCells() []Range {
	if f.cells == nil {
		f.cells = []Range{}
		walk(f.text.doc, func(node *Node, _ []int, pos, end int) bool {
			if node.Type == "table_cell" || node.Type == "table_header" {
				f.cells = append(f.cells, Range{From: pos, To: end})
			}
			return true
		})
	}
	return f.cells
}

func (f *PlaceFinder) wordedTextblocks() []Range {
	if f.worded == nil {
		f.worded = []Range{}
		walk(f.text.doc, func(node *Node, _ []int, pos, end int) bool {
			if (isTextblock(node.Type) || node.Type == "frontmatter") && holdsWords(node) {
				f.worded = append(f.worded, Range{From: pos, To: end})
			}
			return true
		})
	}
	return f.worded
}

func holdsWords(node *Node) bool { return strings.TrimSpace(QuotableText(node)) != "" }

func noQuoteShows(node *Node) bool {
	switch {
	case isInlineNodeType(node.Type):
		return node.Type != "text" && node.Type != "hardbreak"
	case IsTypedBlock(node.Type):
		return !holdsWords(node)
	}
	return node.Type == "hr"
}

func (f *PlaceFinder) takesAnotherBlock(row PlaceRow, stretch clearStretch, parts, pieces []markedPart, texts pieceTexts) bool {
	worded := f.wordedTextblocks()
	from := sort.Search(len(worded), func(index int) bool { return worded[index].To > stretch.From })
	to := sort.Search(len(worded), func(index int) bool { return worded[index].From >= stretch.To })
	blocks := worded[from:to]
	if len(blocks) < 2 {
		return false
	}
	last := len(blocks) - 1
	if !overlap(blocks[0], pieces[stretch.first].Range) || !overlap(blocks[last], pieces[stretch.last].Range) {
		return true
	}
	if named := f.blocksNamed(row.BlockID); len(named) > 0 && (stretch.From < named[0].Content.From || named[0].Content.To < stretch.To) {
		return false
	}
	return slices.ContainsFunc(blocks[1:last], func(block Range) bool {
		at := sort.Search(len(parts), func(index int) bool { return parts[index].To > block.From })
		return at == len(parts) || parts[at].From >= block.To
	}) && texts.holdOthersThan(pieces[stretch.first:stretch.last+1])
}

type pieceTexts struct {
	times  map[string]int
	pieces int
}

func (f *PlaceFinder) textsOf(row PlaceRow, pieces []markedPart) pieceTexts {
	texts := pieceTexts{times: map[string]int{}}
	named := f.blocksNamed(row.BlockID)
	for _, piece := range pieces {
		if len(named) == 0 || overlap(piece.Range, named[0].Content) {
			texts.times[piece.text]++
			texts.pieces++
		}
	}
	return texts
}

func (t pieceTexts) holdOthersThan(held []markedPart) bool {
	others, seen := t.pieces, map[string]bool{}
	for _, piece := range held {
		if !seen[piece.text] {
			seen[piece.text] = true
			others -= t.times[piece.text]
		}
	}
	return others > 0
}

type markedPart struct {
	Range
	text       string
	block, run int
}

func markedParts(runs []MarkFound) []markedPart {
	parts := make([]markedPart, 0, len(runs))
	for index, run := range runs {
		for at := range len(run.later) + 1 {
			part, block := run.blocks(at, at), run.block
			if at > 0 {
				block = run.later[at-1].block
			}
			parts = append(parts, markedPart{Range: part.Range, text: lineending.ToLF(part.Quote), block: block, run: index})
		}
	}
	return parts
}

type candidatePlace struct {
	OwnPlace
	quoted bool
}

func (f *PlaceFinder) places(row PlaceRow, runs []MarkFound, parts []markedPart) ([]candidatePlace, error) {
	var places []candidatePlace
	add := func(parts []markedPart, quote string, quoted bool) {
		places = append(places, candidatePlace{quoted: quoted, OwnPlace: OwnPlace{
			Range: Range{From: parts[0].From, To: parts[len(parts)-1].To}, Quote: quote, Attrs: runs[parts[0].run].Attrs,
		}})
	}
	taken := make([]bool, len(parts))
	for from := 0; from < len(parts); {
		to := from + 1
		for to < len(parts) && parts[to].run == parts[from].run {
			to++
		}
		for _, group := range groupsContaining(parts[from:to], row.Quote) {
			add(parts[from+group.from:from+group.to], group.text, true)
			for index := group.from; index < group.to; index++ {
				taken[from+index] = true
			}
		}
		from = to
	}
	var pieces []markedPart
	var at []int
	for index, part := range parts {
		if !taken[index] {
			pieces, at = append(pieces, part), append(at, index)
		}
	}
	stretches, err := f.text.clearStretches(row.Quote, pieces)
	if err != nil {
		return nil, err
	}
	texts := f.textsOf(row, pieces)
	for _, stretch := range stretches {
		if f.crossesCells(stretch.Range) || f.takesAnotherBlock(row, stretch, parts, pieces, texts) || !f.endsBetweenWords(stretch, pieces) {
			continue
		}
		run := runs[pieces[stretch.first].run]
		if run.Range.From <= stretch.From && stretch.To <= run.Range.To {
			continue
		}
		places = append(places, candidatePlace{quoted: true, OwnPlace: OwnPlace{Range: stretch.Range, Quote: row.Quote, Attrs: run.Attrs}})
		for index := stretch.first; index <= stretch.last; index++ {
			taken[at[index]] = true
		}
	}
	for from := 0; from < len(parts); from++ {
		if taken[from] {
			continue
		}
		to := from + 1
		for to < len(parts) && !taken[to] && parts[to].run == parts[from].run {
			to++
		}
		add(parts[from:to], joinedText(parts[from:to]), false)
		from = to - 1
	}
	return places, nil
}

type partGroup struct {
	from, to int
	text     string
}

func groupsContaining(parts []markedPart, quote string) []partGroup {
	if quote == "" {
		return nil
	}
	starts := make([]int, len(parts))
	next := 0
	for index, part := range parts {
		starts[index] = next
		next += len(part.text) + 1
	}
	joined := joinedText(parts)
	partAt := func(offset int) int {
		index, exact := slices.BinarySearch(starts, offset)
		if exact {
			return index
		}
		return index - 1
	}
	var groups []partGroup
	for from := 0; from < len(parts); {
		at := strings.Index(joined[starts[from]:], quote)
		if at < 0 {
			break
		}
		at += starts[from]
		group := partGroup{from: partAt(at), to: partAt(at+len(quote)-1) + 1}
		group.text = joined[starts[group.from] : starts[group.to-1]+len(parts[group.to-1].text)]
		if last := len(groups) - 1; last >= 0 && groups[last].to == group.to {
			groups = groups[:last]
		}
		groups = append(groups, group)
		from = group.from + 1
	}
	return groups
}

func (f *PlaceFinder) together(runs []MarkFound, parts []markedPart) (OwnPlace, error) {
	place := OwnPlace{Range: Range{From: parts[0].From, To: parts[len(parts)-1].To}, Quote: joinedText(parts), Attrs: runs[parts[0].run].Attrs}
	if len(parts) == 1 {
		return place, nil
	}
	words, err := f.text.textIn(place.Range)
	if err != nil {
		return OwnPlace{}, err
	}
	place.Torn = words.holdWordOutside(parts)
	if parts[0].block == parts[len(parts)-1].block {
		place.Quote = words.String()
		return place, nil
	}
	for from := 0; from < len(parts); {
		to := from + 1
		for to < len(parts) && parts[to].block == parts[from].block {
			to++
		}
		part := PlacePart{Range: Range{From: parts[from].From, To: parts[to-1].To}, Quote: parts[from].text}
		if to > from+1 {
			part.Quote = words.within(part.Range).String()
		}
		place.Parts = append(place.Parts, part)
		from = to
	}
	return place, nil
}

func (f *PlaceFinder) blocksNamed(id string) []BlockSpan {
	if id == "" {
		return nil
	}
	if f.spans == nil {
		f.spans = BlockIDSpans(f.text.doc, f.named)
	}
	return f.spans[id]
}

// KeepMarksWithin returns doc with each mark that kept names off all text outside its ranges, or false where no such text
// carries one. The document it returns shares each unchanged node with doc.
func KeepMarksWithin(doc *Node, kept map[MarkRef][]Range) (*Node, bool) {
	pieces := map[*Node][]*Node{}
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if node.Type == "text" {
			if left := keptPieces(node, pos, end, kept); left != nil {
				pieces[node] = left
			}
		}
		return true
	})
	if len(pieces) == 0 {
		return doc, false
	}
	return withPieces(doc, pieces), true
}

func withPieces(node *Node, pieces map[*Node][]*Node) *Node {
	children := make([]*Node, 0, len(node.Children)+1)
	changed := false
	for _, child := range node.Children {
		if left := pieces[child]; left != nil {
			children, changed = append(children, left...), true
			continue
		}
		next := withPieces(child, pieces)
		children, changed = append(children, next), changed || next != child
	}
	if !changed {
		return node
	}
	copied := *node
	copied.Children = joinTexts(children)
	return &copied
}

func keptPieces(node *Node, pos, end int, kept map[MarkRef][]Range) []*Node {
	keeps := func(mark Mark, piece Range) bool {
		ranges, named := kept[MarkRef{Type: mark.Type, ID: mark.Attrs.ID().Value()}]
		return !named || slices.ContainsFunc(ranges, func(r Range) bool { return r.From <= piece.From && piece.To <= r.To })
	}
	if !slices.ContainsFunc(node.Marks, func(mark Mark) bool { return !keeps(mark, Range{From: pos, To: end}) }) {
		return nil
	}
	cuts := []int{pos, end}
	for _, mark := range node.Marks {
		for _, r := range kept[MarkRef{Type: mark.Type, ID: mark.Attrs.ID().Value()}] {
			for _, cut := range [2]int{r.From, r.To} {
				if pos < cut && cut < end {
					cuts = append(cuts, cut)
				}
			}
		}
	}
	slices.Sort(cuts)
	cuts = slices.Compact(cuts)
	pieces := make([]*Node, 0, len(cuts)-1)
	rest := node.Text
	for index, from := range cuts[:len(cuts)-1] {
		to := cuts[index+1]
		width, _ := text.DisplayByte16(rest, to-from)
		pieces = appendTextPiece(pieces, rest[:width], slices.DeleteFunc(slices.Clone(node.Marks), func(mark Mark) bool {
			return !keeps(mark, Range{From: from, To: to})
		}))
		rest = rest[width:]
	}
	return pieces
}

func joinedText(parts []markedPart) string {
	if len(parts) == 1 {
		return parts[0].text
	}
	texts := make([]string, len(parts))
	for index, part := range parts {
		texts[index] = part.text
	}
	return strings.Join(texts, " ")
}

func overlap(one, other Range) bool { return one.From < other.To && other.From < one.To }

type clearStretch struct {
	Range
	first, last int
}

func (f *QuoteFinder) clearStretches(quote string, pieces []markedPart) ([]clearStretch, error) {
	if quote == "" || len(pieces) == 0 {
		return nil, nil
	}
	if err := f.prepare(); err != nil {
		return nil, err
	}
	positions, units := f.text.positions, text.Units16(quote)
	unitAt := func(position int) int {
		index, _ := slices.BinarySearch(positions, position)
		return index
	}
	var found []Range
	from, to := 0, 0
	for _, piece := range pieces {
		start := max(unitAt(piece.To)-units, 0)
		if start >= to {
			found = append(found, f.plainMatches(quote, from, to)...)
			from = start
		}
		to = max(to, min(unitAt(piece.From)+units, len(positions)))
	}
	found = append(found, f.plainMatches(quote, from, to)...)
	var clear []clearStretch
	for index, match := range found {
		first, _ := slices.BinarySearchFunc(pieces, match.From, func(piece markedPart, from int) int { return piece.From - from })
		after, _ := slices.BinarySearchFunc(pieces, match.To+1, func(piece markedPart, to int) int { return piece.To - to })
		last := after - 1
		if first > last ||
			(index > 0 && found[index-1].To >= pieces[last].To) ||
			(index+1 < len(found) && found[index+1].From <= pieces[first].From) {
			continue
		}
		clear = append(clear, clearStretch{Range: match, first: first, last: last})
	}
	return clear, nil
}

func (f *PlaceFinder) endsBetweenWords(stretch clearStretch, pieces []markedPart) bool {
	before := Range{From: stretch.From, To: pieces[stretch.first].From}
	after := Range{From: pieces[stretch.last].To, To: stretch.To}
	return (before.From >= before.To || f.text.wordEnds(before.From, -1) && !f.breaksLine(before)) &&
		(after.From >= after.To || f.text.wordEnds(after.To, 1) && !f.breaksLine(after))
}

func (f *PlaceFinder) breaksLine(within Range) bool {
	if f.breaks == nil {
		f.breaks = []int{}
		walk(f.text.doc, func(node *Node, _ []int, pos, _ int) bool {
			if node.Type == "hardbreak" && !attrsOf[HardbreakAttrs](node.Attrs.Core).IsInline.Value() {
				f.breaks = append(f.breaks, pos)
			}
			return true
		})
	}
	at, _ := slices.BinarySearch(f.breaks, within.From)
	return at < len(f.breaks) && f.breaks[at] < within.To
}

var (
	openingSigns = []*unicode.RangeTable{unicode.Ps, unicode.Quotation_Mark}
	closingSigns = []*unicode.RangeTable{unicode.Pe, unicode.Quotation_Mark, unicode.Terminal_Punctuation, {R16: []unicode.Range16{{Lo: '…', Hi: '…', Stride: 1}}}}
)

func (f *QuoteFinder) wordEnds(position, step int) bool {
	units, signs := f.text.units16(), openingSigns
	last, _ := slices.BinarySearch(f.text.positions, position)
	if step > 0 {
		last, signs = last-1, closingSigns
	}
	for at := last; 0 <= at && at < len(units) && !unicode.IsSpace(rune(units[at])); at += step {
		if at != last && !unicode.In(rune(units[at]), signs...) {
			return false
		}
	}
	return true
}

type placeText struct {
	units     []uint16
	positions []int
}

func (f *QuoteFinder) textIn(r Range) (placeText, error) {
	if err := f.prepare(); err != nil {
		return placeText{}, err
	}
	return placeText{units: f.text.units16(), positions: f.text.positions}.within(r), nil
}

func (t placeText) within(r Range) placeText {
	from, _ := slices.BinarySearch(t.positions, r.From)
	to, _ := slices.BinarySearch(t.positions, r.To)
	return placeText{units: t.units[from:to], positions: t.positions[from:to]}
}

func (t placeText) String() string { return lineending.ToLF(string(utf16.Decode(t.units))) }

func (t placeText) holdWordOutside(parts []markedPart) bool {
	part := 0
	for index, unit := range t.units {
		for part < len(parts) && parts[part].To <= t.positions[index] {
			part++
		}
		if (part == len(parts) || t.positions[index] < parts[part].From) && !unicode.IsSpace(rune(unit)) {
			return true
		}
	}
	return false
}
