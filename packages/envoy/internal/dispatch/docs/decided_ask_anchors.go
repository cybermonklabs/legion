package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type markPutBack struct {
	block *pmdoc.Node
	place pmdoc.Range
	mark  pmdoc.Mark
	made  MarkSpec
}

// putAnchorsBack marks the words of each open comment, ask and suggestion whose mark the return of a
// decided ask's blocks takes away, since neither a version nor the ask's row holds a mark. Its quote
// must stand once in the block that comes back and once in the block it stood in: an edit moves the
// stored quote with the words, and the new words can stand elsewhere in the decided ones.
func (s *Service) putAnchorsBack(ctx context.Context, tx pgx.Tx, artifactID string, tree, replaced, whole *pmdoc.Node) error {
	left, restored := textblocksWithout(replaced, whole), textblocksWithout(whole, replaced)
	if len(restored) == 0 {
		return nil
	}
	anchors, err := s.openAnchoredMarks(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	keys := make([]pmdoc.MarkRef, len(anchors))
	for index, anchored := range anchors {
		keys[index] = anchored.markRef()
	}
	standing := pmdoc.FindMarkPlaces(tree, keys)
	inPlaceOf := textblocksReplacedInPlace(replaced, whole)
	var back []*markPutBack
	gone := map[string]*markPutBack{}
	for index, anchored := range anchors {
		anchor, places := anchored.anchor, standing[keys[index]]
		if anchor.MarkID == "" || anchor.Orphaned {
			continue
		}
		named := ""
		if anchor.BlockID != nil {
			named = *anchor.BlockID
		}
		stood := left[named]
		if len(places) > 0 {
			block := onlyTextblockOf(tree, places)
			if block == nil || left[block.ID()] != block {
				continue
			}
			stood = block
		}
		var block *pmdoc.Node
		if stood != nil {
			if block = restored[stood.ID()]; block == nil {
				block = inPlaceOf[stood]
			}
		}
		if block == nil {
			block = restored[named]
		}
		if block == nil {
			continue
		}
		if stood != nil {
			if _, once, err := onlyPlaceIn(stood, anchor.Quote); err != nil {
				return err
			} else if !once {
				continue
			}
		}
		place, once, err := onlyPlaceIn(block, anchor.Quote)
		if err != nil {
			return err
		}
		if !once {
			continue
		}
		put := &markPutBack{block: block, place: place}
		if len(places) > 0 {
			put.mark = pmdoc.Mark{Type: anchored.markType, Attrs: places[0].Attrs}
		} else if anchored.markType == string(MarkSuggestion) && anchor.MarkID != anchored.id {
			// The server gives a mark that it makes its row's id. A page makes the others, and only the mark
			// that is gone said which kind of suggestion it was.
			continue
		} else {
			gone[anchored.id] = put
			put.made = MarkSpec{Kind: MarkKind(anchored.markType), ID: anchor.MarkID}
		}
		back = append(back, put)
	}
	if err := attributeMarks(ctx, tx, gone); err != nil {
		return err
	}
	return writeMarksBack(back)
}

func writeMarksBack(back []*markPutBack) error {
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
			return fmt.Errorf("put the marks of block %s back: %w", block.ID(), err)
		}
		block.Children = marked.Children[0].Children
	}
	return nil
}

func aloneInDocument(block *pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{block}}
}

func onlyPlaceIn(block *pmdoc.Node, quote string) (pmdoc.Range, bool, error) {
	document := aloneInDocument(block)
	content := pmdoc.BlockSpansOf(document, map[*pmdoc.Node]struct{}{block: {}})[block].Content
	return pmdoc.NewQuoteFinder(document).FindPlainIn(quote, content)
}

func onlyTextblockOf(tree *pmdoc.Node, places []pmdoc.MarkFound) *pmdoc.Node {
	ranges := make([]pmdoc.Range, len(places))
	for index, place := range places {
		ranges[index] = place.Range
	}
	var only *pmdoc.Node
	for _, blocks := range pmdoc.TextblocksForRanges(tree, ranges) {
		for _, block := range blocks {
			if only != nil && only != block.Node {
				return nil
			}
			only = block.Node
		}
	}
	return only
}

func textblocksWithout(node, other *pmdoc.Node) map[string]*pmdoc.Node {
	without := map[string]*pmdoc.Node{}
	for _, block := range everyTextblock(aloneInDocument(node)) {
		without[block.Node.ID()] = block.Node
	}
	for _, block := range everyTextblock(aloneInDocument(other)) {
		if id := block.Node.ID(); without[id] == block.Node {
			delete(without, id)
		}
	}
	return without
}

func textblocksReplacedInPlace(replaced, whole *pmdoc.Node) map[*pmdoc.Node]*pmdoc.Node {
	content, _ := pmdoc.TypedContent(replaced)
	wholeContent, _ := pmdoc.TypedContent(whole)
	inPlaceOf := replacedInPlace(askBlockParagraphs(content), askBlockParagraphs(wholeContent))
	for was, now := range replacedInPlace(listItems(askBlockLists(replaced)), listItems(askBlockLists(whole))) {
		if len(was.Children) > 0 && len(now.Children) > 0 {
			inPlaceOf[was.Children[0]] = now.Children[0]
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
