package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

type markPutBack struct {
	block *pmdoc.Node
	place pmdoc.Range
	mark  pmdoc.Mark
	made  MarkSpec
}

type anchorToPutBack struct {
	row    anchoredMark
	marked []pmdoc.MarkFound
	stood  pmdoc.BlockSpan
}

func (s *Service) putAnchorsBack(ctx context.Context, tx pgx.Tx, artifactID string, tree, replaced *pmdoc.Node, whole *decidedContent) error {
	left, restored := textblocksWithout(replaced, whole.blocks()...), textblocksWithout(whole.written, replaced)
	if len(restored) == 0 {
		return nil
	}
	rows, err := s.openAnchoredMarks(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	keys := make([]pmdoc.MarkRef, len(rows))
	for index, row := range rows {
		keys[index] = row.markRef()
	}
	standing := pmdoc.FindMarkPlaces(tree, keys)
	stoodIn := onlyTextblocksOf(tree, standing)
	var anchors []anchorToPutBack
	var ids []string
	for index, row := range rows {
		at := anchorToPutBack{row: row, marked: standing[keys[index]]}
		if row.anchor.MarkID == "" {
			continue
		}
		if len(at.marked) > 0 {
			at.stood = stoodIn[keys[index]]
			if at.stood.Node == nil || left[at.stood.Node.ID()] != at.stood.Node {
				continue
			}
		}
		anchors, ids = append(anchors, at), append(ids, row.id)
	}
	if len(anchors) == 0 {
		return nil
	}
	decidedOn, err := anchorsAtVersion(ctx, tx, artifactID, whole.version, ids)
	if err != nil {
		return err
	}
	inPlaceOf := textblocksReplacedInPlace(replaced, whole)
	quotes := pmdoc.NewQuoteFinder(tree)
	var back []*markPutBack
	gone := map[string]*markPutBack{}
	for _, at := range anchors {
		row, anchor := at.row, at.row.anchor
		was, known := decidedOn[row.id]
		if known && was.Quote != anchor.Quote || anchor.Orphaned && (!known || was.Orphaned) {
			continue
		}
		named, home := blockNamedBy(anchor), blockNamedBy(was)
		if anchor.Orphaned {
			named = home
		}
		stood := left[named]
		if len(at.marked) > 0 {
			stood = at.stood.Node
			if found, once, err := quotes.FindPlainIn(anchor.Quote, at.stood.Content); err != nil {
				return err
			} else if !once || found != at.marked[0].Range {
				continue
			}
		} else if stood != nil {
			if _, once, err := onlyPlaceIn(stood, anchor.Quote); err != nil {
				return err
			} else if !once {
				continue
			}
		}
		block := restored[home]
		if home == "" {
			if stood != nil {
				if block = restored[stood.ID()]; block == nil {
					block = inPlaceOf[stood]
				}
			}
			if block == nil {
				block = restored[named]
			}
		}
		if block == nil {
			continue
		}
		place, once, err := onlyPlaceIn(block, anchor.Quote)
		if err != nil {
			return err
		}
		if !once {
			continue
		}
		put := &markPutBack{block: block, place: place}
		if len(at.marked) > 0 {
			put.mark = pmdoc.Mark{Type: row.markType, Attrs: at.marked[0].Attrs}
		} else if row.markType == string(MarkSuggestion) && anchor.MarkID != row.id {
			continue
		} else {
			gone[row.id] = put
			put.made = MarkSpec{Kind: MarkKind(row.markType), ID: anchor.MarkID}
		}
		back = append(back, put)
	}
	if err := attributeMarks(ctx, tx, gone); err != nil {
		return err
	}
	s.writeMarksBack(artifactID, back)
	return nil
}

func blockNamedBy(anchor model.Anchor) string {
	if anchor.BlockID == nil {
		return ""
	}
	return *anchor.BlockID
}

func anchorsAtVersion(ctx context.Context, tx pgx.Tx, artifactID string, version int, ids []string) (map[string]model.Anchor, error) {
	if version == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, asof.AnchorsAtCut("$1::text[]", "(select v.created_at from public.artifact_versions v where v.artifact_id = $2 and v.number = $3)"),
		ids, artifactID, version)
	if err != nil {
		return nil, fmt.Errorf("read the anchors at version %d of %s: %w", version, artifactID, err)
	}
	anchors := make(map[string]model.Anchor, len(ids))
	var id string
	var stored []byte
	var orphaned bool
	if _, err := pgx.ForEachRow(rows, []any{&id, &stored, &orphaned}, func() error {
		var anchor model.Anchor
		if err := model.DecodeAnchor(stored, &anchor); err != nil {
			return err
		}
		anchor.Orphaned = orphaned
		anchors[id] = anchor
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the anchors at version %d of %s: %w", version, artifactID, err)
	}
	return anchors, nil
}

func (s *Service) writeMarksBack(artifactID string, back []*markPutBack) {
	byBlock := map[*pmdoc.Node][]*markPutBack{}
	for _, put := range back {
		byBlock[put.block] = append(byBlock[put.block], put)
	}
	for block, puts := range byBlock {
		marked, err := markedOnScratch(aloneInDocument(block), func(txn *crdt.Transaction, writer *pmdoc.MarkWriter) error {
			for _, put := range puts {
				err := writer.Mark(txn, put.place, put.mark)
				if err != nil && !errors.Is(err, pmdoc.ErrTargetNotFound) && !errors.Is(err, pmdoc.ErrMarkNotAllowed) {
					return err
				}
			}
			return nil
		})
		if err != nil {
			s.log().Error("dispatch: cannot put the marks of a decided ask's block back",
				"artifact", artifactID, "block", block.ID(), "error", LoggedError(err))
			continue
		}
		block.Children = marked.Children[0].Children
	}
}

func aloneInDocument(block *pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{block}}
}

func onlyPlaceIn(block *pmdoc.Node, quote string) (pmdoc.Range, bool, error) {
	document := aloneInDocument(block)
	content := pmdoc.BlockSpansOf(document, map[*pmdoc.Node]struct{}{block: {}})[block].Content
	return pmdoc.NewQuoteFinder(document).FindPlainIn(quote, content)
}

func onlyTextblocksOf(tree *pmdoc.Node, standing map[pmdoc.MarkRef][]pmdoc.MarkFound) map[pmdoc.MarkRef]pmdoc.BlockSpan {
	var refs []pmdoc.MarkRef
	var ranges []pmdoc.Range
	for ref, places := range standing {
		for _, place := range places {
			refs, ranges = append(refs, ref), append(ranges, place.Range)
		}
	}
	only := make(map[pmdoc.MarkRef]pmdoc.BlockSpan, len(standing))
	for index, blocks := range pmdoc.TextblocksForRanges(tree, ranges) {
		for _, block := range blocks {
			if first, found := only[refs[index]]; found && first.Node != block.Node {
				block = pmdoc.BlockSpan{}
			}
			only[refs[index]] = block
		}
	}
	return only
}

func textblocksWithout(node *pmdoc.Node, others ...*pmdoc.Node) map[string]*pmdoc.Node {
	without := map[string]*pmdoc.Node{}
	for _, block := range everyTextblock(aloneInDocument(node)) {
		without[block.Node.ID()] = block.Node
	}
	for _, block := range everyTextblock(&pmdoc.Node{Type: "doc", Children: others}) {
		if id := block.Node.ID(); without[id] == block.Node {
			delete(without, id)
		}
	}
	return without
}

func textblocksReplacedInPlace(replaced *pmdoc.Node, whole *decidedContent) map[*pmdoc.Node]*pmdoc.Node {
	content, _ := pmdoc.TypedContent(replaced)
	wholeContent, _ := pmdoc.TypedContent(whole.written)
	inPlaceOf := replacedInPlace(askBlockParagraphs(content), askBlockParagraphs(wholeContent))
	written := listItems(askBlockLists(whole.written))
	for at, option := range whole.standing {
		if option.certainLine && option.item.Children[0] != written[at].Children[0] {
			inPlaceOf[option.item.Children[0]] = written[at].Children[0]
		}
	}
	return inPlaceOf
}

func attributeMarks(ctx context.Context, tx pgx.Tx, gone map[string]*markPutBack) error {
	if len(gone) == 0 {
		return nil
	}
	ids := make([]string, 0, len(gone))
	for id := range gone {
		ids = append(ids, id)
	}
	rows, err := tx.Query(ctx, `
		select id::text, author from comments where id = any($1::uuid[])
		union all
		select a.id::text, a.author from `+askrows.Unchecked(askrows.ID, askrows.Author)+` a where a.id = any($1::uuid[])
	`, ids)
	if err != nil {
		return fmt.Errorf("read who wrote the marks to put back: %w", err)
	}
	var id string
	var author model.Actor
	if _, err := pgx.ForEachRow(rows, []any{&id, &author}, func() error {
		put := gone[id]
		put.made.By = author
		put.mark = put.made.pmMark()
		author = model.Actor{}
		return nil
	}); err != nil {
		return fmt.Errorf("read who wrote the marks to put back: %w", err)
	}
	return nil
}
