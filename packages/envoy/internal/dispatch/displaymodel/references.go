package displaymodel

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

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
