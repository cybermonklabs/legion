package docs

import (
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type uploadAnchors struct {
	live, target         *pmdoc.Node
	liveQuotes, uploaded *pmdoc.QuoteFinder
	stands               map[*pmdoc.Node]*pmdoc.Node
	aligned              *pmdoc.StandIns
}

func (u uploadAnchors) choose(rows []anchoredMark, found map[pmdoc.MarkRef][]pmdoc.MarkFound) (map[pmdoc.MarkRef]pmdoc.MarkFound, error) {
	named := sync.OnceValue(func() map[string][]pmdoc.Range {
		ids := make(map[string]struct{}, len(rows))
		for _, row := range rows {
			if row.anchor.BlockID != nil {
				ids[*row.anchor.BlockID] = struct{}{}
			}
		}
		return pmdoc.BlockIDSpans(u.live, ids)
	})
	chosen := make(map[pmdoc.MarkRef]pmdoc.MarkFound, len(found))
	for _, row := range rows {
		ref := row.markRef()
		if runs := found[ref]; len(runs) > 0 && chosen[ref].Quote == "" {
			places, err := u.placesOf(row.anchor.Quote, runs)
			if err != nil {
				return nil, reanchorError(row, err)
			}
			chosen[ref] = commentPlace(row.anchor, places, named)
		}
	}
	return chosen, nil
}

func (u uploadAnchors) placesOf(quote string, runs []pmdoc.MarkFound) ([]pmdoc.MarkFound, error) {
	places := make([]pmdoc.MarkFound, 0, len(runs))
	var pieces []pmdoc.Range
	for _, run := range runs {
		if groups := run.BlocksContaining(quote); len(groups) > 0 {
			places = append(places, groups...)
		} else {
			places = append(places, run)
		}
		for _, piece := range run.EachBlock() {
			if !holdsQuote(piece, quote) {
				pieces = append(pieces, piece.Range)
			}
		}
	}
	if len(pieces) == 0 {
		return places, nil
	}
	stretches, err := u.liveQuotes.FindPlainOver(quote, pieces)
	if err != nil {
		return nil, err
	}
	for _, stretch := range stretches {
		if slices.ContainsFunc(runs, func(run pmdoc.MarkFound) bool { return liesIn(stretch, run.Range) }) {
			continue
		}
		places = slices.DeleteFunc(places, func(place pmdoc.MarkFound) bool { return liesIn(place.Range, stretch) })
		places = append(places, pmdoc.MarkFound{Range: stretch, Quote: quote, Attrs: runs[0].Attrs})
	}
	slices.SortStableFunc(places, func(a, b pmdoc.MarkFound) int { return a.Range.From - b.Range.From })
	return places, nil
}

func holdsQuote(place pmdoc.MarkFound, quote string) bool {
	return strings.Contains(anchorQuote(place.Quote), quote)
}

func liesIn(inner, outer pmdoc.Range) bool { return outer.From <= inner.From && inner.To <= outer.To }

func commentPlace(anchor model.Anchor, places []pmdoc.MarkFound, named func() map[string][]pmdoc.Range) pmdoc.MarkFound {
	quoted := func(place pmdoc.MarkFound) bool { return holdsQuote(place, anchor.Quote) }
	if len(places) == 1 && quoted(places[0]) {
		return places[0]
	}
	var blocks []pmdoc.Range
	if !anchor.NamesNoBlock() {
		blocks = named()[*anchor.BlockID]
	}
	var inBlock []pmdoc.MarkFound
	for _, place := range places {
		if slices.ContainsFunc(blocks, func(block pmdoc.Range) bool {
			return block.From < place.Range.To && place.Range.From < block.To
		}) {
			inBlock = append(inBlock, place)
		}
	}
	if at := slices.IndexFunc(inBlock, quoted); at >= 0 {
		return inBlock[at]
	}
	if len(inBlock) == 1 && anchorQuote(places[0].Quote) == anchor.Quote {
		return inBlock[0]
	}
	if at := slices.IndexFunc(places, quoted); at >= 0 {
		return places[at]
	}
	if len(places) > 1 {
		return pmdoc.MarkFound{}
	}
	if anchor.NamesNoBlock() {
		return places[0]
	}
	for _, block := range blocks {
		if own, lies := places[0].BlocksFrom(block); lies {
			return own
		}
	}
	return pmdoc.MarkFound{}
}

func (u uploadAnchors) decide(rows []anchoredMark, marks map[pmdoc.MarkRef]pmdoc.MarkFound) (
	places map[pmdoc.MarkRef]pmdoc.Range, decided map[anchorRowKey]markRecord, orphans int, err error,
) {
	stands := u.stands
	ranges, at := markRanges(rows, marks)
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
	places = make(map[pmdoc.MarkRef]pmdoc.Range, len(rows))
	for _, row := range rows {
		ref := row.markRef()
		found, ok := marks[ref]
		if !ok {
			continue
		}
		if _, placed := places[ref]; placed {
			continue
		}
		for _, quote := range slices.Compact([]string{found.Quote, row.anchor.Quote}) {
			place, placed, err := u.placeOf(blocks[at[ref]], spans, order, found, quote, func(block *pmdoc.Node) (pmdoc.BlockSpan, bool) {
				if alike == nil {
					alike = newAlikeBlocks(u)
				}
				if stand := stands[block]; stand != nil && alike.keepsItsPlace(block, stand, ref.Type, quote) {
					return spans[stand], true
				}
				return alike.standInFor(block, ref.Type, quote)
			})
			if err != nil {
				return nil, nil, 0, reanchorError(row, err)
			}
			if placed {
				places[ref] = place
				break
			}
		}
	}
	decided = make(map[anchorRowKey]markRecord, len(rows))
	held := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		if _, placed := places[row.markRef()]; placed || row.anchor.BlockID == nil {
			continue
		}
		held[*row.anchor.BlockID] = struct{}{}
	}
	holders := blocksHoldingIDs(u.live, held)
	for _, row := range rows {
		ref := row.markRef()
		if _, placed := places[ref]; placed {
			continue
		}
		if index, found := at[ref]; found {
			if slices.ContainsFunc(blocks[index], func(block pmdoc.BlockSpan) bool {
				return u.aligned.Unread(block.Node) || (alike != nil && alike.undecided[block.Node])
			}) {
				orphans++
			}
		} else if row.anchor.BlockID != nil {
			if blocks := holders[*row.anchor.BlockID]; len(blocks) == 1 && u.aligned.Unread(blocks[0]) {
				orphans++
			}
		}
		decided[row.rowKey()] = u.keptBlock(row, at, stands, holders)
	}
	return places, decided, orphans, nil
}

func (u uploadAnchors) placeOf(lies []pmdoc.BlockSpan, spans map[*pmdoc.Node]pmdoc.BlockSpan, order map[*pmdoc.Node]int,
	found pmdoc.MarkFound, quote string, changedOrNone func(*pmdoc.Node) (pmdoc.BlockSpan, bool),
) (pmdoc.Range, bool, error) {
	if len(lies) == 0 || quote == "" {
		return pmdoc.Range{}, false, nil
	}
	standing := make([]pmdoc.BlockSpan, 0, len(lies))
	unchanged := true
	for index, block := range lies {
		stand := u.stands[block.Node]
		span, placed := spans[stand]
		same := placed && pmdoc.UnchangedUploadedBlock(stand, block.Node)
		if !same && len(lies) == 1 {
			span, placed = changedOrNone(block.Node)
			same = placed && pmdoc.UnchangedUploadedBlock(span.Node, block.Node)
		}
		if !placed {
			return pmdoc.Range{}, false, nil
		}
		if index > 0 && !followsIn(order, standing[index-1].Node, stand) {
			return pmdoc.Range{}, false, nil
		}
		unchanged = unchanged && same
		standing = append(standing, span)
	}
	last := len(lies) - 1
	if unchanged {
		return pmdoc.Range{
			From: found.Range.From - lies[0].Content.From + standing[0].Content.From,
			To:   found.Range.To - lies[last].Content.From + standing[last].Content.From,
		}, true, nil
	}
	lay := pmdoc.Range{From: lies[0].Content.From, To: lies[last].Content.To}
	stand := pmdoc.Range{From: standing[0].Content.From, To: standing[last].Content.To}
	certain, err := u.quoteStandsForTheMark(found, quote, lay, stand)
	if err != nil || !certain {
		return pmdoc.Range{}, false, err
	}
	uploaded, unique, err := u.uploaded.FindPlainIn(quote, stand)
	if err != nil || !unique {
		return pmdoc.Range{}, false, err
	}
	if last > 0 && (uploaded.From >= standing[0].Content.To || uploaded.To <= standing[last].Content.From) {
		return pmdoc.Range{}, false, nil
	}
	return uploaded, true, nil
}

func (u uploadAnchors) quoteStandsForTheMark(found pmdoc.MarkFound, quote string, lay, stand pmdoc.Range) (bool, error) {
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

func (u uploadAnchors) keptBlock(row anchoredMark, at map[pmdoc.MarkRef]int,
	stands map[*pmdoc.Node]*pmdoc.Node, holders map[string][]*pmdoc.Node,
) markRecord {
	kept, lost := markRecord{kind: markKeptByUpload}, markRecord{kind: markLostByUpload}
	id := ""
	if row.anchor.BlockID != nil {
		id = *row.anchor.BlockID
	}
	if id == "" {
		return kept
	}
	_, found := at[row.markRef()]
	var block *pmdoc.Node
	switch {
	case found:
		return lost
	case len(holders[id]) == 1:
		block = holders[id][0]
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

func blocksHoldingIDs(tree *pmdoc.Node, ids map[string]struct{}) map[string][]*pmdoc.Node {
	holders := make(map[string][]*pmdoc.Node, len(ids))
	if len(ids) == 0 {
		return holders
	}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		id, carried := node.Attrs.BlockID.Get()
		if !carried {
			return true
		}
		if _, wanted := ids[id]; wanted {
			holders[id] = append(holders[id], node)
		}
		return true
	})
	return holders
}
