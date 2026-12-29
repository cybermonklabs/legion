package issuetree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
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
	// Reserve the page cursor and the growth of the root row's count and cursor.
	used := len(frame) + 2*cursorSize(cursor, branch) + 64
	row := -1
	if root != nil {
		encoded, err := json.Marshal(root)
		if err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
		used += len(encoded) + 1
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
				if p.row >= 0 {
					answer.Nodes[p.row].ChildCount = set.Total
				}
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
					// Reserve the widest continuation this parent would hold after this row.
					checkpoint := p.position
					checkpoint.After = item.Order
					extra := cursorSize(cursor, checkpoint)
					if used+len(encoded)+extra+1 > MaxBytes || len(answer.Nodes) == MaxNodes {
						exhausted = true
						break
					}
					used += len(encoded) + extra + 1
					seen[key] = true
					if node.ChildCount > 0 {
						queue = append(queue, pending{position: child, row: len(answer.Nodes)})
					}
					answer.Nodes = append(answer.Nodes, node)
					p.position.After = item.Order
					remaining--
				}
				var next *string
				if remaining > 0 {
					if first && p.position.After == start {
						return displaymodel.IssueTreeRead{}, ErrNodeTooLarge
					}
					next = cursor(p.position)
				}
				if p.row >= 0 {
					answer.Nodes[p.row].ChildrenCursor = next
				}
				if first && remaining > 0 {
					answer.Cursor = next
					answer.Remaining = &remaining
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

func cursorSize(cursor Cursor, position Position) int {
	if value := cursor(position); value != nil {
		return len(*value)
	}
	return 0
}
