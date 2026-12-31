package docs

import (
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type settledPlaces struct {
	blocks    map[anchorRowKey]*string
	doubtful  map[anchorRowKey]bool
	blockless []string
}

func (p *settledPlaces) blockNamedBy(mark anchoredMark) *string {
	if p != nil {
		if block, repaired := p.blocks[mark.rowKey()]; repaired {
			return block
		}
	}
	return mark.anchor.BlockID
}

func (p *settledPlaces) blockToFindBy(mark anchoredMark) *string {
	if p.leftInDoubt(mark) {
		return mark.anchor.BlockID
	}
	return p.blockNamedBy(mark)
}

func (p *settledPlaces) leftInDoubt(mark anchoredMark) bool {
	return p != nil && p.doubtful[mark.rowKey()]
}

func (p *settledPlaces) decides(mark anchoredMark) bool {
	_, named := p.blocks[mark.rowKey()]
	return named || mark.closed && p.leftInDoubt(mark)
}

func (p *settledPlaces) decideRows() bool { return len(p.blocks) > 0 || len(p.doubtful) > 0 }

type placeDecision struct {
	settledPlaces
	kept     map[pmdoc.MarkRef][]pmdoc.Range
	outside  bool
	repaired []anchorRowKey
	places   []pmdoc.Range
}

func placeRowOf(mark anchoredMark, block *string) pmdoc.PlaceRow {
	row := pmdoc.PlaceRow{Mark: mark.markRef(), Quote: mark.anchor.Quote, TornParts: mark.anchor.TornParts}
	if block != nil {
		row.BlockID = *block
	}
	return row
}

func marksOnSeveralTexts(tree *pmdoc.Node) (several []string, marked bool) {
	texts := map[string]int{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		for _, mark := range node.Marks {
			if _, anchors := anchorKinds[mark.Type]; anchors {
				texts[mark.Attrs.ID().Value()]++
			}
		}
		return true
	})
	for id, count := range texts {
		if count > 1 && storableID(id) {
			several = append(several, id)
		}
	}
	return several, len(texts) > 0
}

func (s *Service) marksToPlace(ctx context.Context, tx batchSender, artifactID string, tree *pmdoc.Node) ([]anchoredMark, error) {
	several, marked := marksOnSeveralTexts(tree)
	if !marked {
		return nil, nil
	}
	open, closed, err := s.anchoredMarks(ctx, tx, artifactID, several, several)
	if err != nil {
		return nil, fmt.Errorf("read the anchored marks to place in %s: %w", artifactID, err)
	}
	return slices.DeleteFunc(slices.Concat(open, closed), func(mark anchoredMark) bool { return mark.decided }), nil
}

func decidePlaces(tree *pmdoc.Node, marks []anchoredMark) (placeDecision, error) {
	decision := placeDecision{
		settledPlaces: settledPlaces{blocks: map[anchorRowKey]*string{}, doubtful: map[anchorRowKey]bool{}},
		kept:          map[pmdoc.MarkRef][]pmdoc.Range{},
	}
	rows := make([]pmdoc.PlaceRow, len(marks))
	for index, mark := range marks {
		rows[index] = placeRowOf(mark, mark.anchor.BlockID)
	}
	finder := pmdoc.NewPlaceFinder(pmdoc.NewQuoteFinder(tree), rows)
	joined := map[pmdoc.PlaceRow]bool{}
	for index, mark := range marks {
		row, key := rows[index], mark.rowKey()
		attrs, marked := finder.Marked(row.Mark)
		if !marked {
			continue
		}
		if mark.closed && mark.anchor.BlockID == nil {
			decision.blockless = append(decision.blockless, mark.anchor.MarkID)
		}
		place, found, err := finder.Find(row)
		if err != nil {
			return placeDecision{}, fmt.Errorf("find the place of %s %s: %w", mark.markType, mark.id, documentSchemaError(err))
		}
		inserted := insertsText(attrs)
		if finder.NamesSeveral(row) {
			decision.blocks[key] = nil
			if !found && inserted {
				if place, found, err = finder.Find(placeRowOf(mark, nil)); err != nil {
					return placeDecision{}, fmt.Errorf("find the place of %s %s: %w", mark.markType, mark.id, documentSchemaError(err))
				}
			}
			if found && !place.Undecided {
				decision.repaired, decision.places = append(decision.repaired, key), append(decision.places, place.Range)
			}
		}
		if !found && !inserted {
			decision.doubtful[key] = true
		}
		if joined[row] {
			continue
		}
		joined[row] = true
		kept := decision.kept[row.Mark]
		if inserted {
			kept = append(kept, pmdoc.Range{To: math.MaxInt})
		} else if found {
			kept = append(kept, place.Marked()...)
		}
		decision.kept[row.Mark] = pmdoc.JoinRanges(kept)
	}
	for index, row := range rows {
		if kept := decision.kept[row.Mark]; decision.doubtful[marks[index].rowKey()] && len(kept) > 0 {
			decision.kept[row.Mark] = append(kept, pmdoc.Range{To: math.MaxInt})
		}
	}
	for mark, ranges := range decision.kept {
		decision.outside = decision.outside || finder.MarkedOutside(mark, ranges)
	}
	return decision, nil
}

func (p *settledPlaces) takeMarksWithoutPlace(live *pmdoc.Node, marks []anchoredMark) (map[anchorRowKey]bool, error) {
	placing := make([]anchoredMark, len(marks))
	for index, mark := range marks {
		mark.anchor.BlockID = p.blockToFindBy(mark)
		placing[index] = mark
	}
	decision, err := decidePlaces(live, placing)
	if err != nil {
		return nil, err
	}
	kept, _ := pmdoc.KeepMarksWithin(live, decision.kept)
	*live = *kept
	return decision.doubtful, nil
}

func insertsText(attrs pmdoc.MarkAttrs) bool {
	suggestion, suggests := attrs.Core.(pmdoc.SuggestionMarkAttrs)
	return suggests && suggestion.Kind.Value() == "insert"
}

func (d *placeDecision) nameBlocks(tree *pmdoc.Node) error {
	if len(d.places) == 0 {
		return nil
	}
	blocks, _, err := pmdoc.BlockIDsForRanges(tree, d.places)
	if err != nil {
		return fmt.Errorf("read the blocks of the places in repeated blocks: %w", err)
	}
	for index, at := range blocks {
		if at.InsideBlock && at.FirstHolder && at.ID != "" {
			d.blocks[d.repaired[index]] = &at.ID
		}
	}
	return nil
}
