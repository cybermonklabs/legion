package refs

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// indexedSource is the markdown of the version an indexing indexed, with the syntax tree one parse
// of it gave where the indexing read one (movedReadings). The next indexing of the same document
// in the transaction compares its moved blocks against that version (BlockIndex.source), so it
// neither reads the markdown back nor parses it twice.
type indexedSource struct {
	version  int
	markdown string
	syntax   *pmdoc.SyntaxNode
}

// movedBlock is a block whose text holds the bytes its row holds while the version places it in
// another block than its row names (planBlockTexts): its place among the version's blocks and
// its row.
type movedBlock struct {
	position int
	previous storedBlock
}

// movedReadings reports, for each of moved, whether the block reads otherwise in its place now
// than it read in its place at the version the index stands at. A block's bytes hold the prefix
// its containers write on its later lines, so the same bytes in another container can split that
// prefix otherwise: `* b\n  * c` holds c beside b in a list item two columns in, and c under b at
// the document's top level. The readings are the parser's: the syntax node spanning the block's
// bytes in one parse of this version's markdown, and in one parse of the indexed version's stored
// markdown each node of the same type that spans the same bytes and stands at the document's top
// level exactly where the block's row names no parent. The block reads otherwise where those
// nodes read otherwise than its node now, and where they read otherwise among themselves, since
// the earlier version cannot tell which of them was the block.
//
// A block keeps the byte rule, its version unchanged, where a reading is not to be had: the index
// stands at no version, that version holds no markdown or the parser refuses either markdown, no
// node spans the block's bytes now, or no node of the earlier version holds them. An engine
// failure is the error. It answers this version's source for Held.
func (b *BlockIndexing) movedReadings(ctx context.Context, q store.Queryer, index BlockIndex, markdown string, nodes []model.ArtifactBlock, moved []movedBlock) ([]bool, *indexedSource, error) {
	changed := make([]bool, len(moved))
	source := &indexedSource{version: b.version, markdown: markdown}
	earlier, err := indexedSyntax(ctx, q, b.artifactID, index)
	if err != nil || earlier == nil {
		return changed, source, err
	}
	if source.syntax, err = readSyntax(markdown); err != nil || source.syntax == nil {
		return changed, source, err
	}
	for at, block := range moved {
		node := &nodes[block.position]
		reading := spanningNode(source.syntax, node.From, node.To)
		if reading == nil {
			continue
		}
		body := markdown[node.From:node.To]
		var held []*pmdoc.SyntaxNode
		for index := range earlier.syntax.Children {
			top := &earlier.syntax.Children[index]
			pmdoc.WalkSyntax(top, func(candidate *pmdoc.SyntaxNode) bool {
				if candidate.Type == reading.Type && (candidate == top) == (block.previous.parent == "") &&
					candidate.From >= 0 && candidate.To <= len(earlier.markdown) && earlier.markdown[candidate.From:candidate.To] == body {
					held = append(held, candidate)
				}
				return true
			})
		}
		for _, candidate := range held {
			if !sameReading(candidate, reading) {
				changed[at] = true
				break
			}
		}
	}
	return changed, source, nil
}

// readSyntax is markdown's syntax tree, nil where the parser refuses it, and the engine's failure
// as the error.
func readSyntax(markdown string) (*pmdoc.SyntaxNode, error) {
	tree, err := pmdoc.ReadSyntax(markdown)
	if err != nil {
		if pmdoc.EngineFailed(err) {
			return nil, err
		}
		return nil, nil
	}
	return tree, nil
}

// indexedSyntax is the version the index stands at, with its stored markdown and the syntax tree
// that reads as - the source an indexing before this one in the transaction indexed, where it
// indexed that version - and nil where it is not to be had.
func indexedSyntax(ctx context.Context, q store.Queryer, artifactID string, index BlockIndex) (*indexedSource, error) {
	if index.stand.version == nil {
		return nil, nil
	}
	number := *index.stand.version
	source := index.source
	if source == nil || source.version != number {
		var markdown *string
		err := q.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1::uuid and number = $2`,
			artifactID, number).Scan(&markdown)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && markdown == nil {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read version %d of %s: %w", number, artifactID, err)
		}
		source = &indexedSource{version: number, markdown: *markdown}
	}
	if source.syntax != nil {
		return source, nil
	}
	tree, err := readSyntax(source.markdown)
	if err != nil || tree == nil {
		return nil, err
	}
	return &indexedSource{version: number, markdown: source.markdown, syntax: tree}, nil
}

// spanningNode is the outermost node below tree's root that spans from to to exactly, nil for
// none: a list of one item spans the bytes its item does, and the list is the block.
func spanningNode(tree *pmdoc.SyntaxNode, from, to int) *pmdoc.SyntaxNode {
	var found *pmdoc.SyntaxNode
	pmdoc.WalkSyntax(tree, func(node *pmdoc.SyntaxNode) bool {
		if found != nil || node.From > to || node.To >= 0 && node.To < from {
			return false
		}
		if node != tree && node.From == from && node.To == to {
			found = node
			return false
		}
		return true
	})
	return found
}

// sameReading reports whether two syntax nodes read as one tree: the same node with the same
// fields and the same children, all the way down, wherever each stands.
func sameReading(a, b *pmdoc.SyntaxNode) bool {
	x, y := *a, *b
	x.From, x.To, x.Data, x.Children = 0, 0, nil, nil
	y.From, y.To, y.Data, y.Children = 0, 0, nil, nil
	return reflect.DeepEqual(x, y) && slices.EqualFunc(a.Children, b.Children, func(c, d pmdoc.SyntaxNode) bool {
		return sameReading(&c, &d)
	})
}
