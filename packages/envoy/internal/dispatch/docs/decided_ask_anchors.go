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

type anchorPutBack struct {
	anchored anchoredMark
	attrs    pmdoc.MarkAttrs
}

// putAnchorsBack marks the words of each open comment, ask and suggestion that stood in a block which
// whole puts back, since neither a version nor the ask's row holds a mark. A mark never goes to the same
// words of another block, and one whose words do not stand in its block exactly once stays away.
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
	standing := pmdoc.FindMarks(tree, keys)
	inPlaceOf := textblocksReplacedInPlace(replaced, whole)
	marks := map[*pmdoc.Node][]anchorPutBack{}
	gone := map[string]*pmdoc.Node{}
	for index, anchored := range anchors {
		if anchored.anchor.MarkID == "" {
			continue
		}
		var block *pmdoc.Node
		found, stands := standing[keys[index]]
		if stands {
			at, ok := pmdoc.ContainingTextblock(tree, found.Range.From)
			if !ok || left[at.Node.ID()] != at.Node {
				continue
			}
			if block = restored[at.Node.ID()]; block == nil {
				block = inPlaceOf[at.Node]
			}
		}
		if block == nil && anchored.anchor.BlockID != nil {
			block = restored[*anchored.anchor.BlockID]
		}
		switch {
		case block == nil:
		case stands:
			marks[block] = append(marks[block], anchorPutBack{anchored: anchored, attrs: found.Attrs})
		// Only a mark that the server made has its row's id, and only of that one is the kind known.
		case anchored.markType != string(MarkSuggestion) || anchored.anchor.MarkID == anchored.id:
			gone[anchored.id] = block
		}
	}
	if len(gone) > 0 {
		authors, err := anchorAuthors(ctx, tx, gone)
		if err != nil {
			return err
		}
		for _, anchored := range anchors {
			if block := gone[anchored.id]; block != nil {
				spec := MarkSpec{Kind: MarkKind(anchored.markType), ID: anchored.anchor.MarkID, By: authors[anchored.id]}
				marks[block] = append(marks[block], anchorPutBack{anchored: anchored, attrs: spec.pmMark().Attrs})
			}
		}
	}
	for block, back := range marks {
		marked, err := markedOnScratch(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{block}}, func(txn *crdt.Transaction, finder *pmdoc.QuoteFinder, writer *pmdoc.MarkWriter) error {
			for _, mark := range back {
				places, err := finder.NearestFirst(mark.anchored.anchor.Quote, 0)
				if err != nil && !errors.Is(err, pmdoc.ErrTargetNotFound) {
					return err
				}
				if len(places) != 1 {
					continue
				}
				err = writer.Mark(txn, places[0], pmdoc.Mark{Type: mark.anchored.markType, Attrs: mark.attrs})
				if err != nil && !errors.Is(err, pmdoc.ErrTargetNotFound) && !errors.Is(err, pmdoc.ErrMarkNotAllowed) {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("put the marks of block %s of %s back: %w", block.ID(), artifactID, err)
		}
		block.Children = marked.Children[0].Children
	}
	return nil
}

func textblocksWithout(node, other *pmdoc.Node) map[string]*pmdoc.Node {
	textblocks := func(root *pmdoc.Node) map[*pmdoc.Node]bool {
		blocks := map[*pmdoc.Node]bool{}
		pmdoc.Walk(root, func(block *pmdoc.Node) bool {
			switch block.Type {
			case "paragraph", "heading", "code_block":
				blocks[block] = true
			}
			return true
		})
		return blocks
	}
	others := textblocks(other)
	without := map[string]*pmdoc.Node{}
	for block := range textblocks(node) {
		if !others[block] {
			without[block.ID()] = block
		}
	}
	return without
}

func textblocksReplacedInPlace(replaced, whole *pmdoc.Node) map[*pmdoc.Node]*pmdoc.Node {
	inPlaceOf := map[*pmdoc.Node]*pmdoc.Node{}
	content, _ := pmdoc.TypedContent(replaced)
	wholeContent, _ := pmdoc.TypedContent(whole)
	if was, now := replacedInPlace(askBlockParagraphs(content), askBlockParagraphs(wholeContent)); was != nil {
		inPlaceOf[was] = now
	}
	if was, now := replacedInPlace(listItems(askBlockLists(replaced)), listItems(askBlockLists(whole))); was != nil && len(was.Children) > 0 && len(now.Children) > 0 {
		inPlaceOf[was.Children[0]] = now.Children[0]
	}
	return inPlaceOf
}

func anchorAuthors(ctx context.Context, tx pgx.Tx, gone map[string]*pmdoc.Node) (map[string]model.Actor, error) {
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
		return nil, fmt.Errorf("read who wrote the marks to put back: %w", err)
	}
	authors := make(map[string]model.Actor, len(gone))
	var id string
	var author model.Actor
	if _, err := pgx.ForEachRow(rows, []any{&id, &author}, func() error {
		authors[id], author = author, model.Actor{}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read who wrote the marks to put back: %w", err)
	}
	return authors, nil
}
