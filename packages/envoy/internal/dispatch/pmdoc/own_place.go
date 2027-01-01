package pmdoc

import (
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// PlaceRow is what the row of a comment, a suggestion or an ask says of the text it stands on:
// its mark, the quote it holds and the id of the block it names, or "" where it names none.
// TornParts is the record of a row whose words were torn apart, as OwnPlace gave it, or "".
type PlaceRow struct {
	Mark      MarkRef
	Quote     string
	BlockID   string
	TornParts string
}

// OwnPlace is the one text of a document on which a comment, a suggestion or an ask stands.
// Range runs from its first character to its last, and Quote is the text a quote of it reads: the marked words alone, where words
// without the mark that are not in the row's quote stand between them.
// Torn says that words without the mark stand between the marked ones, where all the text from the first to the last is not
// the row's quote, or that something does which no quote shows: a picture, a footnote reference, HTML, a divider or a typed
// block without text. It also says that Beside holds text.
// Parts holds the text of each textblock, from its first marked character to its last, where the marked text stands in several
// table cells, where that of several textblocks is one place only because nothing tells one part from another, or where Quote
// leaves out words of its one textblock; it is nil for every other place.
// Beside holds the marked text outside Range that is no copy of the quote, and that keeps the mark.
// Pieces holds the marked text of Range, that of each textblock apart, where some of Range has no mark or Beside holds text; it
// is nil for every other place. First is the first run of marked text in Range.
// Undecided says that several marked texts contain the quote and the named block does not tell which is the place. Range is
// then one of them, and Beside holds all the others.
// Stays says that the row keeps its quote, because Beside holds text and either marked text contains the quote or Quote would
// make a copy of text in Beside.
// TornParts is the JSON of the TornParts of the row, where words of it stand apart from the place, or are deleted and can come
// back. It is the row's own record, unchanged, where the document says the same, and "" where the quote holds all the words.
type OwnPlace struct {
	Range     Range
	Quote     string
	Attrs     MarkAttrs
	Torn      bool
	Parts     []PlacePart
	Beside    []PlacePart
	Pieces    []PlacePart
	First     Range
	Undecided bool
	Stays     bool
	TornParts string
}

// Marked returns the ranges of the place and of the text beside it, which hold all the text that keeps the mark.
func (p OwnPlace) Marked() []Range {
	ranges := []Range{p.Range}
	for _, part := range p.Beside {
		ranges = append(ranges, part.Range)
	}
	return ranges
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
// A run of marked text over several textblocks contains the quote once for each shortest group of neighbouring textblocks
// whose marked text does. Marked text that does not contain the quote stands for the stretch of the document that is the
// quote, where the stretch holds it, some of the stretch has no mark and no other such stretch holds all the marked text of
// this one.
// No stretch holds anything of the front matter.
// A stretch over several textblocks begins and ends in one that holds marked text of it. It takes no words of a textblock
// without the mark between them while other marked words, which are no copy of the ones it holds, are left outside it, in
// the named block where that holds the stretch. An end of a stretch that has no mark is white space, or nothing but closing
// punctuation stands between it and the next white space, before a first word nothing but opening punctuation: sky-high, C++
// and 10% are one word each. No hard line break stands between such an end and the marked text.
type PlaceFinder struct {
	text   *QuoteFinder
	rows   map[MarkRef][]PlaceRow
	marks  map[MarkRef][]MarkFound
	named  map[string]struct{}
	spans  map[string][]BlockSpan
	unread []unreadNode
	tables []Range
	cells  []Range
	worded []Range
	breaks []int
	last   map[MarkRef]foundPlace

	textblocks []string
}

type foundPlace struct {
	row   PlaceRow
	place OwnPlace
	found bool
}

// NewPlaceFinder reads the marks of rows in the document of text.
func NewPlaceFinder(text *QuoteFinder, rows []PlaceRow) *PlaceFinder {
	refs := make([]MarkRef, len(rows))
	named := make(map[string]struct{}, len(rows))
	byMark := make(map[MarkRef][]PlaceRow, len(rows))
	for index, row := range rows {
		refs[index] = row.Mark
		byMark[row.Mark] = append(byMark[row.Mark], row)
		if row.BlockID != "" {
			named[row.BlockID] = struct{}{}
		}
	}
	f := &PlaceFinder{text: text, rows: byMark, named: named, spans: make(map[string][]BlockSpan, len(named)), last: map[MarkRef]foundPlace{}}
	f.marks = findMarkPlaces(text.doc, refs, false, f.note)
	return f
}

type unreadNode struct {
	Range
	typed  *Node
	worded bool
}

func (f *PlaceFinder) note(node *Node, pos, end int) {
	addSpanOf(node, pos, end, f.named, f.spans)
	if isTextblock(node.Type) {
		f.textblocks = append(f.textblocks, node.ID())
	}
	at := Range{From: pos, To: end}
	switch {
	case node.Type == "table":
		f.tables = append(f.tables, at)
	case node.Type == "table_cell" || node.Type == "table_header":
		f.cells = append(f.cells, at)
	case IsTypedBlock(node.Type):
		f.unread = append(f.unread, unreadNode{Range: at, typed: node})
	case noQuoteShows(node):
		f.unread = append(f.unread, unreadNode{Range: at})
	}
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
		if place.Parts != nil {
			piece.Quote = place.Parts[0].Quote
		}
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
	joined := JoinRanges(ranges)
	return slices.ContainsFunc(markedParts(f.marks[mark]), func(part markedPart) bool { return !withinOne(part.Range, joined) })
}

// NamesSeveral says whether several blocks carry the id that row names.
func (f *PlaceFinder) NamesSeveral(row PlaceRow) bool { return len(f.spans[row.BlockID]) > 1 }

// Find returns the own place of row, which is one of the finder's rows, or false where it has none.
// Where a row has no quote and no block, as at a create, and one text is marked several times, but not in several table cells,
// the place is the first of them.
// All the marked text of one table, where it stands in several cells and joined it is the quote, is one text. Words of one
// cell are never completed with those of another.
// The place is the marked text that contains the quote. Of several, it is the one in the named block, but a list, a quote, a
// callout or a table row does not decide where the marked text of one textblock outside it is the quote, letter by letter.
// Where no such text stands in the named block, all the marked text of that block together is the place, if it and the quote
// share more than half of the words of each. Where several still remain, the place is Undecided: the first that is the quote,
// letter by letter, or the first of all.
// Where no marked text contains the quote, the runs of marked text that the named block holds or shares are the place
// together, or all marked text of the document where that block holds none. The row has no place then where the named block
// holds the quote without the mark, or the words of a place in several textblocks, which the row keeps its block for.
// Where no block that the row names holds marked text, the words of another row of the mark are not its place: the only marked
// text in the block of that row that contains its quote, or its quote, letter by letter, where its block is gone. Text that is
// the quote of this row alone, letter by letter, can still be its place. The row has no place where no other text contains its
// quote and all marked text is such words or stands in blocks that other rows of the mark name.
// A replace or a delete whose row names no textblock, as one over several does not, has all its marked text as its place where
// that is one run, the quote is a part of it and no word of the quote stands in the rest.
// Marked text outside a place that is not Undecided is a copy where it is the quote, letter by letter. All the other is Beside
// the place, but for that of other rows of the mark.
// Where the row has a record of torn words, marked text belongs to it that stands in a recorded block, that is the words of a
// recorded block without marked text, or that is a piece of recorded words that no longer stand whole. An id that two blocks
// with marked text have is that of none. White space never belongs to it, and no text of another row of the mark. Where any
// text belongs to the row, the place is such text alone, with all of it that stands directly beside the place, and no such
// text is a copy. All other marked text stands beside the place, also where it touches it.
// Where two blocks have the named id and both hold marked text, the row names none.
func (f *PlaceFinder) Find(row PlaceRow) (OwnPlace, bool, error) {
	if last, known := f.last[row.Mark]; known && last.row == row {
		return last.place, last.found, nil
	}
	place, found, err := f.find(row)
	if err == nil {
		f.last[row.Mark] = foundPlace{row, place, found}
	}
	return place, found, err
}

func (f *PlaceFinder) find(row PlaceRow) (OwnPlace, bool, error) {
	runs := f.marks[row.Mark]
	if len(runs) == 0 {
		return OwnPlace{}, false, nil
	}
	parts := markedParts(runs)
	if row.Quote == "" && row.BlockID == "" && !f.inSeveralCells(parts) &&
		!slices.ContainsFunc(runs[1:], func(run MarkFound) bool { return run.Quote != runs[0].Quote }) {
		first := OwnPlace{Range: runs[0].Range, Quote: lineending.ToLF(runs[0].Quote), Attrs: runs[0].Attrs}
		first.Torn = f.HoldsUnread(first.Range)
		return first, true, nil
	}
	if err := f.joinWords(parts); err != nil {
		return OwnPlace{}, false, err
	}
	quoted, err := f.quotedPlaces(row, runs, parts)
	if err != nil {
		return OwnPlace{}, false, err
	}
	if row.TornParts == "" && f.replacesInPieces(row, runs, parts, quoted) {
		quoted = nil
	}
	others := f.othersOf(row)
	torn, err := f.tornWordsOf(row, parts, others)
	if err != nil {
		return OwnPlace{}, false, err
	}
	var own []markedPart
	for index, part := range parts {
		if torn.own != nil && torn.own[index] {
			own = append(own, part)
		}
	}
	candidates := quoted
	if len(own) > 0 {
		candidates = slices.DeleteFunc(slices.Clone(quoted), func(other quotedPlace) bool { return !torn.hold(parts, other.Range) })
	}
	place, rivals, found, err := f.choose(row, runs, parts, own, candidates)
	if err != nil || !found {
		return OwnPlace{}, false, err
	}
	if len(own) > 0 {
		whole, err := f.withNeighbours(place, runs, parts, torn.own)
		if err != nil {
			return OwnPlace{}, false, err
		}
		if !slices.ContainsFunc(rivals, func(rival quotedPlace) bool { return !withinOne(rival.Range, []Range{whole.Range}) }) {
			place, rivals = whole, nil
		}
	}
	place.Undecided = len(rivals) > 1
	placed := []Range{place.Range}
	for _, other := range quoted {
		if other.exact && !place.Undecided && !torn.unnamed() && !torn.hold(parts, other.Range) {
			placed = append(placed, other.Range)
		}
	}
	placed = JoinRanges(placed)
	first, inOneRun := -1, true
	for _, part := range parts {
		switch piece := (PlacePart{Range: part.Range, Quote: part.text}); {
		case withinOne(part.Range, []Range{place.Range}):
			if first < 0 {
				first, place.First = part.run, part.Range
			}
			if part.run == first {
				place.First.To = part.To
			} else {
				inOneRun = false
			}
			place.Pieces = append(place.Pieces, piece)
		case !withinOne(part.Range, placed) && !others.hold(part):
			place.Beside = append(place.Beside, piece)
		}
	}
	if inOneRun && len(place.Beside) == 0 && place.First == place.Range {
		place.Pieces = nil
	}
	if len(place.Beside) > 0 {
		place.Stays = len(quoted) > 0
		if !place.Stays {
			named := row
			named.Quote = place.Quote
			renamed, err := f.quotedPlaces(named, runs, parts)
			if err != nil {
				return OwnPlace{}, false, err
			}
			place.Stays = slices.ContainsFunc(renamed, func(other quotedPlace) bool { return other.exact && !withinOne(other.Range, placed) })
		}
	}
	if place.TornParts, err = f.recordOf(row, place, parts, torn); err != nil {
		return OwnPlace{}, false, err
	}
	place.Torn = place.Torn || len(place.Beside) > 0 || f.HoldsUnread(place.Range)
	return place, true, nil
}

func (f *PlaceFinder) joinWords(parts []markedPart) error {
	for index := 1; index < len(parts); index++ {
		before, part := parts[index-1], &parts[index]
		if part.block != before.block {
			continue
		}
		between, err := f.text.textIn(Range{From: before.To, To: part.From})
		if err != nil {
			return err
		}
		part.inWord = !slices.ContainsFunc(between.units, func(unit uint16) bool { return unicode.IsSpace(rune(unit)) })
	}
	return nil
}

func (f *PlaceFinder) replacesInPieces(row PlaceRow, runs []MarkFound, parts []markedPart, quoted []quotedPlace) bool {
	suggestion, suggests := runs[0].Attrs.Core.(SuggestionMarkAttrs)
	if !suggests || suggestion.Kind.Value() == "insert" || len(runs) > 1 || len(quoted) != 1 || !quoted[0].exact {
		return false
	}
	if row.BlockID != "" {
		if blocks := f.spans[row.BlockID]; len(blocks) != 1 || isTextblock(blocks[0].Node.Type) {
			return false
		}
	}
	known := map[string]int32{}
	words := WordsOf(row.Quote, known)
	apart := false
	for _, part := range parts {
		if withinOne(part.Range, []Range{quoted[0].Range}) {
			continue
		}
		if shared, _ := SharedWords(WordsOf(part.text, known), words, 1); shared > 0 {
			return false
		}
		apart = true
	}
	return apart
}

func (f *PlaceFinder) withNeighbours(place OwnPlace, runs []MarkFound, parts []markedPart, own []bool) (OwnPlace, error) {
	from := slices.IndexFunc(parts, func(part markedPart) bool { return overlap(part.Range, place.Range) })
	to := from
	for to+1 < len(parts) && overlap(parts[to+1].Range, place.Range) {
		to++
	}
	first, last := from, to
	joins := func(index, beside int) bool { return own[index] && parts[index].run == parts[beside].run }
	for first > 0 && joins(first-1, first) {
		first--
	}
	for last+1 < len(parts) && joins(last+1, last) {
		last++
	}
	if first == from && last == to {
		return place, nil
	}
	return f.together(runs, parts[first:last+1])
}

// JoinRanges returns the stretches that ranges cover, in document order, with a gap between each and the next.
func JoinRanges(ranges []Range) []Range {
	var joined []Range
	for _, r := range slices.SortedFunc(slices.Values(ranges), func(one, other Range) int { return one.From - other.From }) {
		if last := len(joined) - 1; last >= 0 && r.From <= joined[last].To {
			joined[last].To = max(joined[last].To, r.To)
		} else {
			joined = append(joined, r)
		}
	}
	return joined
}

func withinOne(inner Range, joined []Range) bool {
	at := sort.Search(len(joined), func(index int) bool { return inner.To <= joined[index].To })
	return at < len(joined) && joined[at].From <= inner.From
}

// HoldsUnread says whether something stands in place that no quote shows: a picture, a footnote reference, HTML, a divider or
// a typed block without text.
func (f *PlaceFinder) HoldsUnread(place Range) bool {
	for index := range f.unread {
		node := &f.unread[index]
		if !overlap(node.Range, place) {
			continue
		}
		if node.typed != nil {
			node.worded, node.typed = holdsWords(node.typed), nil
		}
		if !node.worded {
			return true
		}
	}
	return false
}

func (f *PlaceFinder) choose(row PlaceRow, runs []MarkFound, parts, torn []markedPart, quoted []quotedPlace) (place OwnPlace, rivals []quotedPlace, found bool, err error) {
	together := func(parts []markedPart) (OwnPlace, []quotedPlace, bool, error) {
		place, err := f.together(runs, parts)
		return place, nil, err == nil, err
	}
	blocks := f.spans[row.BlockID]
	marked := slices.DeleteFunc(slices.Clone(blocks), func(block BlockSpan) bool {
		return !slices.ContainsFunc(parts, func(part markedPart) bool { return overlap(part.Range, block.Content) })
	})
	if len(marked) == 1 {
		outside := func(part markedPart) bool { return !overlap(part.Range, marked[0].Content) }
		inside := slices.DeleteFunc(slices.Clone(parts), outside)
		if own := slices.DeleteFunc(slices.Clone(torn), outside); len(own) > 0 {
			inside = own
		}
		own := slices.DeleteFunc(slices.Clone(quoted), func(place quotedPlace) bool { return !overlap(place.Range, marked[0].Content) })
		if len(quoted) == 0 && len(torn) > 0 {
			return together(inside)
		}
		if len(quoted) == 0 {
			first, last := inside[0].run, inside[len(inside)-1].run
			return together(slices.DeleteFunc(slices.Clone(parts), func(part markedPart) bool { return part.run < first || last < part.run }))
		}
		holder := marked[0]
		moved := !isTextblock(holder.Node.Type) && holder.Node.Type != "table" &&
			slices.ContainsFunc(quoted, func(place quotedPlace) bool {
				return place.exact && place.parts[0].block == place.parts[len(place.parts)-1].block && !overlap(place.Range, holder.Content)
			})
		switch {
		case moved:
		case len(own) > 0:
			quoted = own
		default:
			known := map[string]int32{}
			if alike, _ := ShareMoreThanHalf(WordsOf(joinedParts(inside), known), WordsOf(row.Quote, known)); alike {
				return together(inside)
			}
		}
	}
	if len(marked) == 0 {
		own := slices.DeleteFunc(slices.Clone(quoted), func(place quotedPlace) bool { return f.isOfAnotherRow(row, place, parts) })
		if len(own) > 0 {
			quoted = own
		} else if others := f.othersOf(row); !slices.ContainsFunc(parts, func(part markedPart) bool { return !others.hold(part) }) {
			return OwnPlace{}, nil, false, nil
		}
	}
	if len(quoted) == 0 {
		if len(torn) > 0 {
			parts = torn
		}
		place, err := f.together(runs, parts)
		if err != nil {
			return OwnPlace{}, nil, false, err
		}
		if len(marked) == 0 {
			reads := []string{row.Quote}
			if parts[0].block != parts[len(parts)-1].block {
				reads = append(reads, place.Quote)
			}
			for _, block := range blocks {
				for _, quote := range reads {
					if left, err := f.text.EachPlainIn(quote, block.Content); err != nil || len(left) > 0 {
						return OwnPlace{}, nil, false, err
					}
				}
			}
		}
		return place, nil, true, nil
	}
	first := quoted[max(slices.IndexFunc(quoted, func(place quotedPlace) bool { return place.exact }), 0)]
	if first.parts != nil {
		place, _, found, err = together(first.parts)
		return place, quoted, found, err
	}
	return OwnPlace{Range: first.Range, Quote: row.Quote, Attrs: first.attrs}, quoted, true, nil
}

type otherRows struct {
	blocks []Range
	quotes map[string]struct{}
}

func (f *PlaceFinder) othersOf(row PlaceRow) otherRows {
	others := otherRows{quotes: map[string]struct{}{}}
	for _, other := range f.rows[row.Mark] {
		switch blocks := f.spans[other.BlockID]; {
		case other == row:
		case len(blocks) == 0:
			others.quotes[other.Quote] = struct{}{}
		case len(blocks) == 1 && other.BlockID != row.BlockID:
			others.blocks = append(others.blocks, blocks[0].Content)
		}
	}
	others.blocks = JoinRanges(others.blocks)
	return others
}

func (o otherRows) hold(part markedPart) bool {
	_, quoted := o.quotes[part.text]
	return quoted || withinOne(part.Range, o.blocks)
}

func (f *PlaceFinder) isOfAnotherRow(row PlaceRow, place quotedPlace, parts []markedPart) bool {
	return slices.ContainsFunc(f.rows[row.Mark], func(other PlaceRow) bool {
		blocks := f.spans[other.BlockID]
		if len(blocks) == 0 {
			return place.text == other.Quote && place.text != row.Quote
		}
		if other.BlockID == row.BlockID || len(blocks) != 1 || !withinOne(place.Range, []Range{blocks[0].Content}) ||
			!strings.Contains(place.text, other.Quote) || (place.text == row.Quote && other.Quote != row.Quote) {
			return false
		}
		return !slices.ContainsFunc(parts, func(part markedPart) bool {
			return !overlap(part.Range, place.Range) && overlap(part.Range, blocks[0].Content) && strings.Contains(part.text, other.Quote)
		})
	})
}

func (f *PlaceFinder) inSeveralCells(parts []markedPart) bool {
	if len(parts) < 2 {
		return false
	}
	held := false
	for _, cell := range f.cells {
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
	return slices.ContainsFunc(f.cells, func(cell Range) bool {
		return overlap(cell, place) && (place.From < cell.From || cell.To < place.To)
	})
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
	if named := f.spans[row.BlockID]; len(named) > 0 && (stretch.From < named[0].Content.From || named[0].Content.To < stretch.To) {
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
	named := f.spans[row.BlockID]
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
	inWord     bool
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

type quotedPlace struct {
	Range
	parts []markedPart
	text  string
	attrs MarkAttrs
	exact bool
}

func quotedParts(parts []markedPart, text, quote string) quotedPlace {
	return quotedPlace{Range: Range{From: parts[0].From, To: parts[len(parts)-1].To}, parts: parts, text: text, exact: text == quote}
}

func (f *PlaceFinder) quotedPlaces(row PlaceRow, runs []MarkFound, parts []markedPart) ([]quotedPlace, error) {
	var quoted []quotedPlace
	taken := make([]bool, len(parts))
	for _, table := range f.tables {
		from := sort.Search(len(parts), func(index int) bool { return parts[index].To > table.From })
		to := sort.Search(len(parts), func(index int) bool { return parts[index].From >= table.To })
		if joinedParts(parts[from:to]) != row.Quote || !f.inSeveralCells(parts[from:to]) {
			continue
		}
		quoted = append(quoted, quotedParts(parts[from:to], row.Quote, row.Quote))
		for index := from; index < to; index++ {
			taken[index] = true
		}
	}
	for from := 0; from < len(parts); from++ {
		if taken[from] {
			continue
		}
		start, to := from, from+1
		for to < len(parts) && !taken[to] && parts[to].run == parts[from].run {
			to++
		}
		for _, group := range groupsContaining(parts[from:to], row.Quote) {
			quoted = append(quoted, quotedParts(parts[start+group.from:start+group.to], group.text, row.Quote))
			for index := group.from; index < group.to; index++ {
				taken[start+index] = true
			}
		}
		from = to - 1
	}
	var pieces []markedPart
	for index, part := range parts {
		if !taken[index] {
			pieces = append(pieces, part)
		}
	}
	stretches, err := f.text.clearStretches(row.Quote, pieces)
	if err != nil {
		return nil, err
	}
	others := f.textsOf(row, pieces)
	for _, stretch := range stretches {
		if f.crossesCells(stretch.Range) || f.takesAnotherBlock(row, stretch, parts, pieces, others) || !f.endsBetweenWords(stretch, pieces) {
			continue
		}
		run := runs[pieces[stretch.first].run]
		if run.Range.From <= stretch.From && stretch.To <= run.Range.To {
			continue
		}
		quoted = append(quoted, quotedPlace{Range: stretch.Range, text: row.Quote, attrs: run.Attrs})
	}
	return quoted, nil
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
	joined := joinedParts(parts)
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
	place := OwnPlace{Range: Range{From: parts[0].From, To: parts[len(parts)-1].To}, Quote: joinedParts(parts), Attrs: runs[parts[0].run].Attrs}
	if len(parts) == 1 {
		return place, nil
	}
	words, err := f.text.textIn(place.Range)
	if err != nil {
		return OwnPlace{}, err
	}
	place.Torn = words.holdWordOutside(parts)
	if parts[0].block == parts[len(parts)-1].block && !place.Torn {
		place.Quote = words.String()
		return place, nil
	}
	if parts[0].run == parts[len(parts)-1].run && !f.inSeveralCells(parts) {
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

// KeepMarksWithin returns doc with each mark that kept names off all text outside its ranges, or false where no such text
// carries one. The document it returns shares each unchanged node with doc.
func KeepMarksWithin(doc *Node, kept map[MarkRef][]Range) (*Node, bool) {
	joined := make(map[MarkRef][]Range, len(kept))
	for mark, ranges := range kept {
		joined[mark] = JoinRanges(ranges)
	}
	pieces := map[*Node][]*Node{}
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if node.Type == "text" {
			if left := keptPieces(node, pos, end, joined); left != nil {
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

// PlacedMark is a mark and the stretch of a document whose text it goes on.
type PlacedMark struct {
	Range
	Mark Mark
}

// WithMarks returns doc with each of marks on the text of its range. A mark whose range reaches into text that cannot hold it goes
// nowhere, and refused says why, by its index in marks. A range without text gets no mark. The document it returns shares each
// unchanged node with doc.
func WithMarks(doc *Node, marks []PlacedMark) (marked *Node, refused map[int]*MarkNotAllowedError) {
	refused = map[int]*MarkNotAllowedError{}
	order := make([]int, len(marks))
	for index := range marks {
		order[index] = index
	}
	slices.SortStableFunc(order, func(one, other int) int { return marks[one].From - marks[other].From })
	type markedText struct {
		node     *Node
		pos, end int
		marks    []int
	}
	var texts []markedText
	var reaching []int
	textblock, next := "", 0
	walk(doc, func(node *Node, _ []int, pos, end int) bool {
		if isTextblock(node.Type) {
			textblock = node.Type
		} else if !isInlineNodeType(node.Type) {
			textblock = ""
		}
		if node.Type != "text" {
			return true
		}
		reaching = slices.DeleteFunc(reaching, func(index int) bool { return marks[index].To <= pos })
		for ; next < len(order) && marks[order[next]].From < end; next++ {
			if marks[order[next]].To > pos {
				reaching = append(reaching, order[next])
			}
		}
		for _, index := range reaching {
			if refused[index] == nil && !MarkAllowedInTextblock(marks[index].Mark.Type, textblock) {
				refused[index] = &MarkNotAllowedError{Mark: marks[index].Mark.Type, Textblock: textblock, At: pos}
			}
		}
		if len(reaching) > 0 {
			texts = append(texts, markedText{node, pos, end, slices.Clone(reaching)})
		}
		return true
	})
	pieces := make(map[*Node][]*Node, len(texts))
	for _, text := range texts {
		waiting := slices.DeleteFunc(text.marks, func(index int) bool { return refused[index] != nil })
		if len(waiting) == 0 {
			continue
		}
		cuts := make([]int, 0, 2*len(waiting))
		for _, index := range waiting {
			cuts = append(cuts, marks[index].From, marks[index].To)
		}
		var on []int
		pieces[text.node] = cutTextAt(text.node, text.pos, text.end, cuts, func(piece Range) []Mark {
			on = slices.DeleteFunc(on, func(index int) bool { return marks[index].To <= piece.From })
			for len(waiting) > 0 && marks[waiting[0]].From <= piece.From {
				on, waiting = append(on, waiting[0]), waiting[1:]
			}
			carried := slices.Clone(text.node.Marks)
			for _, index := range on {
				if own := marks[index].Mark; !containsSameMark(carried, own) {
					carried = append(carried, Mark{Type: own.Type, Attrs: cloneMarkAttrs(own.Attrs)})
				}
			}
			return carried
		})
	}
	return withPieces(doc, pieces), refused
}

func cutTextAt(node *Node, pos, end int, cuts []int, marks func(piece Range) []Mark) []*Node {
	cuts = append(slices.DeleteFunc(cuts, func(cut int) bool { return cut <= pos || end <= cut }), pos, end)
	slices.Sort(cuts)
	cuts = slices.Compact(cuts)
	pieces := make([]*Node, 0, len(cuts)-1)
	rest := node.Text
	for index, from := range cuts[:len(cuts)-1] {
		to := cuts[index+1]
		width, _ := text.DisplayByte16(rest, to-from)
		pieces = appendTextPiece(pieces, rest[:width], marks(Range{From: from, To: to}))
		rest = rest[width:]
	}
	return pieces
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

func keptPieces(node *Node, pos, end int, joined map[MarkRef][]Range) []*Node {
	keeps := func(mark Mark, piece Range) bool {
		ranges, named := joined[MarkRef{Type: mark.Type, ID: mark.Attrs.ID().Value()}]
		return !named || withinOne(piece, ranges)
	}
	if !slices.ContainsFunc(node.Marks, func(mark Mark) bool { return !keeps(mark, Range{From: pos, To: end}) }) {
		return nil
	}
	var cuts []int
	for _, mark := range node.Marks {
		ranges := joined[MarkRef{Type: mark.Type, ID: mark.Attrs.ID().Value()}]
		for at := sort.Search(len(ranges), func(index int) bool { return pos < ranges[index].To }); at < len(ranges) && ranges[at].From < end; at++ {
			cuts = append(cuts, ranges[at].From, ranges[at].To)
		}
	}
	return cutTextAt(node, pos, end, cuts, func(piece Range) []Mark {
		return slices.DeleteFunc(slices.Clone(node.Marks), func(mark Mark) bool { return !keeps(mark, piece) })
	})
}

func joinedParts(parts []markedPart) string {
	if len(parts) == 1 {
		return parts[0].text
	}
	var joined strings.Builder
	spaced := true
	for index, part := range parts {
		first, _ := utf8.DecodeRuneInString(part.text)
		if index > 0 && !(part.block == parts[index-1].block && (part.inWord || spaced || unicode.IsSpace(first))) {
			joined.WriteByte(' ')
		}
		joined.WriteString(part.text)
		last, _ := utf8.DecodeLastRuneInString(part.text)
		spaced = unicode.IsSpace(last)
	}
	return joined.String()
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
	positions, units := f.whole().positions, text.Units16(quote)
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

// EndsBetweenWordsAs reports whether at, in this document, begins and ends between two words wherever like does in the document
// of other. Both finders have searched their document.
func (f *QuoteFinder) EndsBetweenWordsAs(at Range, other *QuoteFinder, like Range) bool {
	return (f.wordEnds(at.From, -1) || !other.wordEnds(like.From, -1)) && (f.wordEnds(at.To, 1) || !other.wordEnds(like.To, 1))
}

func (f *QuoteFinder) wordEnds(position, step int) bool {
	units, signs := f.text.units16(), openingSigns
	last, _ := slices.BinarySearch(f.text.positions, position)
	if step > 0 {
		last, signs = last-1, closingSigns
	}
	for at := last; 0 <= at && at < len(units); at += step {
		sign := rune(units[at])
		if next := at + step; at != last && utf16.IsSurrogate(sign) && 0 <= next && next < len(units) {
			sign, at = utf16.Decode(units[min(at, next) : max(at, next)+1])[0], next
		}
		if unicode.IsSpace(sign) {
			return true
		}
		if at != last && !unicode.In(sign, signs...) {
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
	whole := f.whole()
	return placeText{units: whole.units16(), positions: whole.positions}.within(r), nil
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
