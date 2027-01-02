package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type ReferencedByWithTree struct {
	model.ReferencedBy
	ExcerptTree DisplayTree `json:"excerpt_tree,omitempty"`
}

func ReferencedByWithTrees(rows []model.ReferencedBy) []ReferencedByWithTree {
	if rows == nil {
		return nil
	}
	shaped := make([]ReferencedByWithTree, len(rows))
	for index, row := range rows {
		shaped[index] = ReferencedByWithTree{ReferencedBy: row}
	}
	return shaped
}

type GraphExcerptRead struct {
	model.GraphExcerpt
	TextTree DisplayTree `json:"text_tree,omitempty"`
}

type BlockPinRead struct {
	model.BlockPin
	TextTree DisplayTree `json:"text_tree,omitempty"`
}

type GraphNodeRead struct {
	model.GraphNode
	TextTree DisplayTree   `json:"text_tree,omitempty"`
	Pin      *BlockPinRead `json:"pin,omitempty"`
}

// GraphEdgeRead is an edge of the reference graph. At is the node that the edge ends at, for the
// answer that names it.
type GraphEdgeRead struct {
	Kind           string            `json:"kind"`
	DependencyKind string            `json:"dependency_kind,omitempty" enum:"build,runtime"`
	Direction      string            `json:"direction"`
	Node           model.GraphNode   `json:"node"`
	Block          *model.GraphNode  `json:"block,omitempty"`
	Excerpt        *GraphExcerptRead `json:"excerpt,omitempty"`
	CreatedAt      time.Time         `json:"created_at"`
	SourceSeq      *int64            `json:"source_seq"`
	At             *model.GraphNode  `json:"-"`
}
