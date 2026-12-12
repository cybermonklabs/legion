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

// indexedSource keeps the source of an indexing for the next indexing of this document in the
// same transaction, whose previous version may not have been written yet.
type indexedSource struct {
	version  int
	markdown string
	syntax   *pmdoc.SyntaxNode
}

type movedBlock struct {
	position int
	previous storedBlock
}

type blockReading uint8

const (
	readingUnknown blockReading = iota
	readingSame
	readingDifferent
)

type readingKey struct {
	sum blockSumHex
	typ string
	top bool
}

type earlierReading struct {
	node     *pmdoc.SyntaxNode
	disagree bool
}

// movedReadings compares each candidate in place, not as a fragment without its containers or
// definitions. Candidates include changed bytes and unchanged bytes whose container changed:
// `* b\n  * c` holds c beside b in a list item two columns in, and c under b at the top level.
// Every matching earlier slice must read the same way; disagreeing repeated slices name no
// guessed block and answer readingDifferent. The earlier block's stored parent narrows matches
// to top-level or nested nodes. Positions and syntax facts are not part of a node's reading.
//
// readingUnknown preserves the byte rule where source or placement is unavailable: no indexed
// version, no markdown, a parser refusal, or no matching syntax node. Engine failures propagate.
// Each version is parsed once in this operation, and Held keeps this version's source for the
// next indexing in the transaction.
func (b *BlockIndexing) movedReadings(ctx context.Context, q store.Queryer, index BlockIndex, markdown string, nodes []model.ArtifactBlock, moved []movedBlock) ([]blockReading, *indexedSource, error) {
	answers := make([]blockReading, len(moved))
	source := &indexedSource{version: b.version, markdown: markdown}
	earlier, err := indexedSyntax(ctx, q, b.artifactID, index)
	if err != nil || earlier == nil {
		return answers, source, err
	}
	if source.syntax, err = readSyntax(markdown); err != nil || source.syntax == nil {
		return answers, source, err
	}
	spans := make(map[[2]int]*pmdoc.SyntaxNode)
	pmdoc.WalkSyntax(source.syntax, func(node *pmdoc.SyntaxNode) bool {
		span := [2]int{node.From, node.To}
		if _, held := spans[span]; !held && node != source.syntax {
			spans[span] = node
		}
		return true
	})
	wanted := make(map[string]bool)
	for _, block := range moved {
		node := &nodes[block.position]
		if reading := spans[[2]int{node.From, node.To}]; reading != nil {
			wanted[reading.Type] = true
		}
	}
	readings := make(map[readingKey]earlierReading)
	for at := range earlier.syntax.Children {
		top := &earlier.syntax.Children[at]
		pmdoc.WalkSyntax(top, func(node *pmdoc.SyntaxNode) bool {
			if !wanted[node.Type] || node.From < 0 || node.To < node.From || node.To > len(earlier.markdown) {
				return true
			}
			key := readingKey{typ: node.Type, top: node == top}
			blockTextSum(&key.sum, earlier.markdown[node.From:node.To])
			if held, found := readings[key]; found {
				if !held.disagree && !sameReading(held.node, node) {
					held.disagree = true
					readings[key] = held
				}
			} else {
				readings[key] = earlierReading{node: node}
			}
			return true
		})
	}
	for at, block := range moved {
		node := &nodes[block.position]
		reading := spans[[2]int{node.From, node.To}]
		if reading == nil {
			continue
		}
		key := readingKey{typ: reading.Type, top: block.previous.parent == ""}
		copy(key.sum[:], block.previous.sum)
		if held, found := readings[key]; found {
			answers[at] = readingDifferent
			if !held.disagree && sameReading(held.node, reading) {
				answers[at] = readingSame
			}
		}
	}
	return answers, source, nil
}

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

func indexedSyntax(ctx context.Context, q store.Queryer, artifactID string, index BlockIndex) (*indexedSource, error) {
	// Inserting a version marks the index owed and clears stand.version. Its rows still
	// describe the latest indexed version, not the version about to be indexed.
	if index.stand.latestIndexed == nil {
		return nil, nil
	}
	number := *index.stand.latestIndexed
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

func sameReading(a, b *pmdoc.SyntaxNode) bool {
	x, y := *a, *b
	x.From, x.To, x.Data, x.Children = 0, 0, nil, nil
	y.From, y.To, y.Data, y.Children = 0, 0, nil, nil
	return reflect.DeepEqual(x, y) && slices.EqualFunc(a.Children, b.Children, func(c, d pmdoc.SyntaxNode) bool {
		return sameReading(&c, &d)
	})
}
