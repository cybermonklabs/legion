package issuetree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

const MaxNodes = 12000
const MaxBytes = 1000000
const MaxChildren = 50

var ErrNodeTooLarge = errors.New("a tree node cannot fit on a page")
var ErrDocumentOrderOwed = errors.New("authored document order has not been indexed")

// Position names a parent and the last child already read there. The source
// owns the order key; the walker never sorts or advances an unseen child.
type Position struct {
	Kind  string
	ID    string
	After string
}

type Child struct {
	Node  displaymodel.IssueTreeNode
	Order string
}

type Children struct {
	Total     int
	Remaining int
	Rows      []Child
}

// Source reads one breadth layer at a time. Rows are bounded by limit per
// parent. ChildCount is the visible count over all pages, before any offset.
type Source interface {
	Children(context.Context, []Position, int) ([]Children, error)
}

type Cursor func(Position) *string

type pending struct {
	position Position
	row      int
}

// Page extends an envelope with one branch of the reader's visible tree. A
// root row is supplied only for the first, unqualified issue read.
func Page(ctx context.Context, source Source, branch Position, root *displaymodel.IssueTreeNode, answer displaymodel.IssueTreeRead, cursor Cursor, limit int) (displaymodel.IssueTreeRead, error) {
	if limit < 1 || limit > MaxChildren {
		return displaymodel.IssueTreeRead{}, fmt.Errorf("invalid tree page width %d", limit)
	}
	answer.Nodes = []displaymodel.IssueTreeNode{}
	frame, err := json.Marshal(answer)
	if err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	used := len(frame) + 1
	row := -1
	if root != nil {
		encoded, err := json.Marshal(root)
		if err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
		used += len(encoded)
		if used > MaxBytes {
			return displaymodel.IssueTreeRead{}, ErrNodeTooLarge
		}
		row = 0
		answer.Nodes = append(answer.Nodes, *root)
	}
	layer := []pending{{position: branch, row: row}}
	seen := map[[2]string]bool{{branch.Kind, branch.ID}: true}
	var queue []pending
	var positions []Position
	for first := true; len(layer) > 0; first = false {
		queue = queue[:0]
		exhausted := false
		for batch := range slices.Chunk(layer, 16) {
			positions = positions[:0]
			for _, p := range batch {
				positions = append(positions, p.position)
			}
			sets, err := source.Children(ctx, positions, limit)
			if err != nil {
				return displaymodel.IssueTreeRead{}, err
			}
			if len(sets) != len(batch) {
				return displaymodel.IssueTreeRead{}, fmt.Errorf("tree source returned %d lists for %d branches", len(sets), len(batch))
			}
			for i, set := range sets {
				p := batch[i]
				if len(set.Rows) > limit || len(set.Rows) > set.Remaining || set.Remaining > set.Total {
					return displaymodel.IssueTreeRead{}, errors.New("tree source returned an inconsistent child page")
				}
				start := p.position.After
				remaining := set.Remaining
				previousSize := 0
				if p.row >= 0 {
					node := &answer.Nodes[p.row]
					previousSize += continuationSize(node.ChildrenCursor, 0, true, false)
					used += integerSize(set.Total) - integerSize(node.ChildCount)
					node.ChildCount = set.Total
				}
				if first {
					previousSize += cursorSize(answer.Cursor) + len("null")
					if answer.Remaining != nil {
						previousSize += integerSize(*answer.Remaining) - len("null")
					}
				}
				var next *string
				if remaining > 0 {
					next = cursor(p.position)
				}
				currentSize := continuationSize(next, remaining, p.row >= 0, first)
				used += currentSize - previousSize
				for _, item := range set.Rows {
					node := item.Node
					key := [2]string{node.Kind, node.ID}
					if seen[key] {
						return displaymodel.IssueTreeRead{}, errors.New("tree source placed a node twice")
					}
					child := Position{Kind: node.Kind, ID: node.ID}
					if node.ChildCount > 0 {
						node.ChildrenCursor = cursor(child)
					}
					encoded, err := json.Marshal(node)
					if err != nil {
						return displaymodel.IssueTreeRead{}, err
					}
					checkpoint := p.position
					checkpoint.After = item.Order
					var after *string
					if remaining > 1 {
						after = cursor(checkpoint)
					}
					afterSize := continuationSize(after, remaining-1, p.row >= 0, first)
					candidate := used + len(encoded) + afterSize - currentSize
					if len(answer.Nodes) > 0 {
						candidate++
					}
					if candidate > MaxBytes || len(answer.Nodes) == MaxNodes {
						exhausted = true
						break
					}
					used, next, currentSize = candidate, after, afterSize
					seen[key] = true
					if node.ChildCount > 0 {
						queue = append(queue, pending{position: child, row: len(answer.Nodes)})
					}
					answer.Nodes = append(answer.Nodes, node)
					p.position.After = item.Order
					remaining--
				}
				if first && remaining > 0 && p.position.After == start {
					return displaymodel.IssueTreeRead{}, ErrNodeTooLarge
				}
				if p.row >= 0 {
					answer.Nodes[p.row].ChildrenCursor = next
				}
				if first {
					answer.Cursor, answer.Remaining = next, nil
					if remaining > 0 {
						answer.Remaining = &remaining
					}
				}
				if used > MaxBytes {
					return displaymodel.IssueTreeRead{}, ErrNodeTooLarge
				}
			}
			if exhausted {
				break
			}
		}
		if exhausted || len(answer.Nodes) == MaxNodes || used >= MaxBytes {
			break
		}
		layer, queue = queue, layer
	}
	return answer, nil
}

func cursorSize(value *string) int {
	if value == nil {
		return len("null")
	}
	encoded, _ := json.Marshal(value)
	return len(encoded)
}

func continuationSize(next *string, remaining int, node, page bool) int {
	size := 0
	encoded := cursorSize(next)
	if node && next != nil {
		size += len(`,"children_cursor":`) + encoded
	}
	if page {
		size += encoded + len("null")
		if remaining > 0 {
			size += integerSize(remaining) - len("null")
		}
	}
	return size
}

func integerSize(value int) int {
	var digits [20]byte
	return len(strconv.AppendInt(digits[:0], int64(value), 10))
}
