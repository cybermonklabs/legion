package docs

import (
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type uploadAnchors struct {
	live, target         *pmdoc.Node
	liveQuotes, uploaded *pmdoc.QuoteFinder
	stands               map[*pmdoc.Node]*pmdoc.Node
	aligned              *pmdoc.StandIns
	compared             map[[2]*pmdoc.Node]standInText
	unchanged            func(stand, live *pmdoc.Node) (bool, error)
}

type standInText struct{ unchanged, begins bool }

func (u uploadAnchors) compare(stand, live *pmdoc.Node) (standInText, error) {
	pair := [2]*pmdoc.Node{stand, live}
	text, known := u.compared[pair]
	if !known {
		var err error
		if text.unchanged, err = u.unchanged(stand, live); err != nil {
			return standInText{}, err
		}
		text.begins = text.unchanged && strings.HasPrefix(pmdoc.QuotableText(live), pmdoc.QuotableText(stand))
		u.compared[pair] = text
	}
	return text, nil
}

type uploadPlace struct {
	attrs           pmdoc.MarkAttrs
	parts           []uploadPart
	undecided, torn bool
}

type uploadPart struct {
	pmdoc.PlacePart
	kind     uploadPartKind
	stored   string
	whole    int
	several  bool
	suggests bool
	needed   bool
}

type uploadPartKind uint8

const (
	insertedPart uploadPartKind = iota
	placePart
	placePiece
	partBeside
)

func uploadPartsOf(place pmdoc.OwnPlace, quote string) []uploadPart {
	_, suggests := place.Attrs.Core.(pmdoc.SuggestionMarkAttrs)
	wholes := place.Parts
	if wholes == nil {
		wholes = []pmdoc.PlacePart{{Range: place.Range, Quote: place.Quote}}
	}
	var parts []uploadPart
	next := 0
	stored := storedPartsOf(wholes, quote)
	for index, whole := range wholes {
		at := len(parts)
		parts = append(parts, uploadPart{
			PlacePart: whole, kind: placePart, stored: stored[index], several: len(wholes) > 1,
			suggests: suggests, needed: suggests && whole.Range.From < place.First.To,
		})
		for ; next < len(place.Pieces) && place.Pieces[next].Range.From < whole.Range.To; next++ {
			if piece := place.Pieces[next]; piece.Range != whole.Range && liesIn(piece.Range, whole.Range) && (!suggests || len(place.Pieces) > 1) {
				parts = append(parts, uploadPart{PlacePart: piece, kind: placePiece, whole: at, suggests: suggests, needed: suggests && liesIn(piece.Range, place.First)})
				parts[at].needed = false
				parts[at].Marked = append(parts[at].Marked, piece.Range)
			}
		}
		if strings.Contains(stored[index], whole.Quote) ||
			stored[index] == "" && strings.Contains(quote, whole.Quote) && (quote != place.Quote || !leavesOutWords(whole.Quote, parts[at+1:])) {
			parts[at].Marked = nil
		}
	}
	for _, part := range place.Beside {
		parts = append(parts, uploadPart{PlacePart: part, kind: partBeside, suggests: suggests})
	}
	return parts
}

func storedPartsOf(wholes []pmdoc.PlacePart, quote string) []string {
	ends := make([]int, len(wholes))
	end := len(quote)
	for index := len(wholes) - 1; index >= 0; index-- {
		ends[index] = end
		if text := " " + wholes[index].Quote; end >= 0 && strings.HasSuffix(quote[:end], text) {
			end -= len(text)
		} else {
			end = -1
		}
	}
	stored := make([]string, len(wholes))
	from := 0
	for index, whole := range wholes {
		if from < ends[index] {
			stored[index] = quote[from:ends[index]]
		}
		text := whole.Quote + " "
		if !strings.HasPrefix(quote[from:], text) {
			break
		}
		from += len(text)
	}
	return stored
}

func leavesOutWords(whole string, pieces []uploadPart) bool {
	var marked strings.Builder
	for _, piece := range pieces {
		marked.WriteString(piece.Quote)
	}
	return strings.Join(strings.Fields(whole), "") != strings.Join(strings.Fields(marked.String()), "")
}

func (u uploadAnchors) choose(rows []anchoredMark) (map[pmdoc.PlaceRow]uploadPlace, error) {
	named := make([]pmdoc.PlaceRow, len(rows))
	for index, row := range rows {
		named[index] = placeRowOf(row, row.anchor.BlockID)
	}
	finder := pmdoc.NewPlaceFinder(u.liveQuotes, named)
	chosen := make(map[pmdoc.PlaceRow]uploadPlace, len(rows))
	for index, row := range rows {
		place := named[index]
		attrs, marked := finder.Marked(place.Mark)
		if _, known := chosen[place]; !marked || known {
			continue
		}
		if insertsText(attrs) {
			pieces, err := finder.Pieces(place.Mark)
			if err != nil {
				return nil, reanchorError(row, err)
			}
			inserted := uploadPlace{attrs: attrs}
			for _, piece := range pieces {
				inserted.parts = append(inserted.parts, uploadPart{PlacePart: piece, suggests: true})
			}
			chosen[place] = inserted
			continue
		}
		live, found, err := finder.Find(place)
		if err != nil {
			return nil, reanchorError(row, err)
		}
		own := uploadPlace{attrs: attrs}
		if found {
			own = uploadPlace{attrs: live.Attrs, undecided: live.Undecided, torn: live.TornParts != "", parts: uploadPartsOf(live, place.Quote)}
		}
		chosen[place] = own
	}
	return chosen, nil
}

func liesIn(inner, outer pmdoc.Range) bool { return outer.From <= inner.From && inner.To <= outer.To }

func (u uploadAnchors) decide(rows []anchoredMark, chosen map[pmdoc.PlaceRow]uploadPlace) (
	places map[pmdoc.MarkRef][]pmdoc.Range, decided map[anchorRowKey]markRecord, orphans int, err error,
) {
	stands := u.stands
	u.compared = map[[2]*pmdoc.Node]standInText{}
	var ranges []pmdoc.Range
	at := make(map[pmdoc.PlaceRow]int, len(chosen))
	for named, own := range chosen {
		at[named] = len(ranges)
		for _, part := range own.parts {
			ranges = append(ranges, part.Range)
		}
	}
	blocks := pmdoc.TextblocksForRanges(u.live, ranges)
	wanted := make(map[*pmdoc.Node]struct{}, len(ranges))
	for _, lies := range blocks {
		for _, block := range lies {
			if stand, standing := stands[block.Node]; standing {
				wanted[stand] = struct{}{}
			}
		}
	}
	spans := pmdoc.BlockSpansOf(u.target, wanted)
	order := textblockOrder(u.target, blocks)
	var alike *alikeBlocks
	var clipped []pmdoc.PlaceRow
	standing := make(map[pmdoc.PlaceRow][]standingPart, len(rows))
	for _, row := range rows {
		named := placeRowOf(row, row.anchor.BlockID)
		if len(standing[named]) > 0 {
			continue
		}
		own := chosen[named]
		clips := len(own.parts) > 1
		several, grew := clips && own.parts[0].several, false
		var parts []standingPart
		stood := make([]bool, len(own.parts))
		for index, part := range own.parts {
			if part.kind == placePiece && stood[part.whole] {
				continue
			}
			quotes := []string{part.Quote}
			if part.kind == placePart && !own.undecided {
				quotes = append(quotes, part.stored, row.anchor.Quote)
			}
			refused := false
			for _, quote := range slices.Compact(quotes) {
				if quote != part.Quote {
					part.Marked = nil
				}
				places, changed, err := u.placesOf(blocks[at[named]+index], spans, order, part, quote, func(block *pmdoc.Node) (pmdoc.BlockSpan, bool) {
					if alike == nil {
						alike = newAlikeBlocks(u)
					}
					if stand := stands[block]; stand != nil && alike.keepsItsPlace(block, stand, row.markType, quote) {
						return spans[stand], true
					}
					return alike.standInFor(block, row.markType, quote)
				})
				if err != nil {
					return nil, nil, 0, reanchorError(row, err)
				}
				refused = refused || changed
				if len(places) > 0 {
					stood[index] = true
					for _, place := range places {
						own := part.kind != partBeside || part.Quote == row.anchor.Quote
						parts = append(parts, standingPart{Range: place, own: own, alone: own && !several && len(blocks[at[named]+index]) == 1 && quote == part.Quote})
					}
					clips = clips || len(blocks[at[named]+index]) > 1 || quote != part.Quote
					break
				}
			}
			grew = grew || refused && !stood[index] && part.kind != insertedPart && (part.kind != partBeside || own.torn)
		}
		lacksFirst := false
		for index, part := range own.parts {
			lacksFirst = lacksFirst || part.needed && !stood[index] && (part.kind != placePiece || !stood[part.whole])
		}
		if grew || lacksFirst || !holdOwn(parts) {
			continue
		}
		standing[named] = parts
		if clips {
			clipped = append(clipped, named)
		}
	}
	u.clipToMarkedTextblocks(standing, clipped)
	places = make(map[pmdoc.MarkRef][]pmdoc.Range, len(standing))
	for named, parts := range standing {
		if holdOwn(parts) {
			ranges := places[named.Mark]
			for _, part := range parts {
				ranges = append(ranges, part.Range)
			}
			places[named.Mark] = pmdoc.JoinRanges(ranges)
		}
	}
	decided = make(map[anchorRowKey]markRecord, len(rows))
	held := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		if len(places[row.markRef()]) > 0 || row.anchor.BlockID == nil {
			continue
		}
		held[*row.anchor.BlockID] = struct{}{}
	}
	holders := pmdoc.BlockIDSpans(u.live, held)
	for _, row := range rows {
		if len(places[row.markRef()]) > 0 {
			continue
		}
		named := placeRowOf(row, row.anchor.BlockID)
		own, marked := chosen[named]
		if marked {
			if slices.ContainsFunc(slices.Concat(blocks[at[named]:at[named]+len(own.parts)]...), func(block pmdoc.BlockSpan) bool {
				return u.aligned.Unread(block.Node) || (alike != nil && alike.undecided[block.Node])
			}) {
				orphans++
			}
		} else if row.anchor.BlockID != nil {
			if blocks := holders[*row.anchor.BlockID]; len(blocks) == 1 && u.aligned.Unread(blocks[0].Node) {
				orphans++
			}
		}
		decided[row.rowKey()] = u.keptBlock(row, marked, stands, holders)
	}
	return places, decided, orphans, nil
}

type standingPart struct {
	pmdoc.Range
	own, alone bool
}

func holdOwn(parts []standingPart) bool {
	return slices.ContainsFunc(parts, func(part standingPart) bool { return part.own })
}

func (u uploadAnchors) clipToMarkedTextblocks(standing map[pmdoc.PlaceRow][]standingPart, rows []pmdoc.PlaceRow) {
	var ranges []pmdoc.Range
	for _, row := range rows {
		for _, part := range standing[row] {
			ranges = append(ranges, part.Range)
		}
	}
	blocks := pmdoc.TextblocksForRanges(u.target, ranges)
	at := 0
	for _, row := range rows {
		var kept []standingPart
		for _, part := range standing[row] {
			for _, block := range blocks[at] {
				within := pmdoc.Range{From: max(part.From, block.Content.From), To: min(part.To, block.Content.To)}
				if within.From < within.To && pmdoc.MarkAllowedInTextblock(row.Mark.Type, block.Node.Type) {
					kept = append(kept, standingPart{Range: within, own: part.own})
				}
			}
			at++
		}
		if !holdOwn(kept) && slices.ContainsFunc(standing[row], func(part standingPart) bool { return part.alone }) {
			continue
		}
		standing[row] = kept
	}
}

func (u uploadAnchors) placesOf(lies []pmdoc.BlockSpan, spans map[*pmdoc.Node]pmdoc.BlockSpan, order map[*pmdoc.Node]int,
	found uploadPart, quote string, changedOrNone func(*pmdoc.Node) (pmdoc.BlockSpan, bool),
) (places []pmdoc.Range, changed bool, err error) {
	if len(lies) == 0 || quote == "" {
		return nil, false, nil
	}
	standing := make([]pmdoc.BlockSpan, 0, len(lies))
	unchanged := true
	for index, block := range lies {
		stand := u.stands[block.Node]
		span, placed := spans[stand]
		var text standInText
		if placed {
			if text, err = u.compare(stand, block.Node); err != nil {
				return nil, false, err
			}
		}
		if !text.unchanged && len(lies) == 1 {
			if span, placed = changedOrNone(block.Node); placed {
				if text, err = u.compare(span.Node, block.Node); err != nil {
					return nil, false, err
				}
			}
		}
		if !placed || index > 0 && !followsIn(order, standing[index-1].Node, stand) {
			return nil, false, nil
		}
		unchanged = unchanged && text.begins
		standing = append(standing, span)
	}
	last := len(lies) - 1
	if unchanged {
		marked := found.Marked
		if marked == nil {
			marked = []pmdoc.Range{found.Range}
		}
		for _, own := range marked {
			first := sort.Search(last, func(index int) bool { return own.From < lies[index+1].Content.From })
			end := sort.Search(last, func(index int) bool { return own.To <= lies[index+1].Content.From })
			place := pmdoc.Range{
				From: own.From - lies[first].Content.From + standing[first].Content.From,
				To:   min(own.To-lies[end].Content.From+standing[end].Content.From, standing[end].Content.To),
			}
			if place.From < place.To {
				places = append(places, place)
			}
		}
		return places, false, nil
	}
	lay := pmdoc.Range{From: lies[0].Content.From, To: lies[last].Content.To}
	stand := pmdoc.Range{From: standing[0].Content.From, To: standing[last].Content.To}
	certain, err := u.quoteStandsForTheMark(found.PlacePart, quote, lay, stand)
	if err != nil || !certain {
		return nil, false, err
	}
	uploaded, unique, err := u.uploaded.FindPlainIn(quote, stand)
	if err == nil && !unique && found.several {
		uploaded, unique, err = u.atTheSameEnd(found.Range, quote, lay, stand)
	}
	if err != nil || !unique {
		return nil, false, err
	}
	if last > 0 && (uploaded.From >= standing[0].Content.To || uploaded.To <= standing[last].Content.From) {
		return nil, false, nil
	}
	if found.suggests && (!u.uploaded.EndsBetweenWordsAs(uploaded, u.liveQuotes, found.Range) ||
		quote != found.Quote && addedWordsMoved(found.Quote, quote, lies, standing)) {
		return nil, true, nil
	}
	if found.Marked != nil {
		places, err = u.liveQuotes.SameWords(found.Range, found.Marked, u.uploaded, uploaded)
		return places, false, err
	}
	return []pmdoc.Range{uploaded}, false, nil
}

func (u uploadAnchors) atTheSameEnd(live pmdoc.Range, quote string, lay, stand pmdoc.Range) (pmdoc.Range, bool, error) {
	each, err := u.uploaded.EachPlainIn(quote, stand)
	if err != nil || len(each) == 0 {
		return pmdoc.Range{}, false, err
	}
	first, last := each[0], each[len(each)-1]
	begins, ends := first.From == stand.From, last.To == stand.To
	switch {
	case begins == ends:
		return first, begins && first == last, nil
	case begins:
		return first, live.From == lay.From, nil
	}
	return last, live.To == lay.To, nil
}

func addedWordsMoved(marked, quote string, live, uploaded []pmdoc.BlockSpan) bool {
	known := map[string]int32{}
	times := func(texts ...string) map[int32]int {
		held := map[int32]int{}
		for _, text := range texts {
			for _, word := range pmdoc.WordsOf(text, known) {
				held[word]++
			}
		}
		return held
	}
	textsOf := func(blocks []pmdoc.BlockSpan) []string {
		texts := make([]string, len(blocks))
		for index, block := range blocks {
			texts[index] = pmdoc.QuotableText(block.Node)
		}
		return texts
	}
	now, was, before, after := times(marked), times(quote), times(textsOf(live)...), times(textsOf(uploaded)...)
	for word, held := range now {
		if held > was[word] && after[word]-was[word] > before[word]-held {
			return true
		}
	}
	return false
}

func (u uploadAnchors) quoteStandsForTheMark(found pmdoc.PlacePart, quote string, lay, stand pmdoc.Range) (bool, error) {
	if quote == found.Quote {
		live, unique, err := u.liveQuotes.FindPlainIn(quote, lay)
		return unique && live == found.Range, err
	}
	held, err := u.uploaded.EachPlainIn(found.Quote, stand)
	if err != nil || len(held) > 0 {
		return false, err
	}
	live, err := u.liveQuotes.EachPlainIn(quote, lay)
	return !slices.ContainsFunc(live, func(at pmdoc.Range) bool { return !liesIn(at, found.Range) }), err
}

func textblockOrder(tree *pmdoc.Node, blocks [][]pmdoc.BlockSpan) map[*pmdoc.Node]int {
	if !slices.ContainsFunc(blocks, func(lies []pmdoc.BlockSpan) bool { return len(lies) > 1 }) {
		return nil
	}
	every := everyTextblock(tree)
	order := make(map[*pmdoc.Node]int, len(every))
	for index, block := range every {
		order[block.Node] = index
	}
	return order
}

func everyTextblock(tree *pmdoc.Node) []pmdoc.BlockSpan {
	return pmdoc.TextblocksForRanges(tree, []pmdoc.Range{{From: 0, To: math.MaxInt}})[0]
}

func followsIn(order map[*pmdoc.Node]int, previous, next *pmdoc.Node) bool {
	before, textblock := order[previous]
	at, after := order[next]
	return textblock && after && at == before+1
}

func (u uploadAnchors) keptBlock(row anchoredMark, marked bool,
	stands map[*pmdoc.Node]*pmdoc.Node, holders map[string][]pmdoc.BlockSpan,
) markRecord {
	kept, lost := markRecord{kind: markKeptByUpload}, markRecord{kind: markLostByUpload}
	id := ""
	if row.anchor.BlockID != nil {
		id = *row.anchor.BlockID
	}
	if id == "" {
		return kept
	}
	var block *pmdoc.Node
	switch {
	case marked:
		return lost
	case len(holders[id]) == 1:
		block = holders[id][0].Node
	default:
		return lost
	}
	stand, standing := stands[block]
	if !standing {
		return lost
	}
	if stand.ID() != id {
		return lost
	}
	return kept
}
