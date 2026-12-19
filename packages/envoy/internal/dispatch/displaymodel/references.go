package displaymodel

import "github.com/sjawhar/envoy/internal/dispatch/model"

// ReferencedByWithTree is a post or artifact that mentions an artifact (model.ReferencedBy), with
// ExcerptTree, the ProseMirror tree Excerpt is shown as, present only for a caller that sent
// `Dispatch-Trees: 1`. The backlink itself is the refs package's, which reads it from the stored
// edges; the tree is this read's own, so it stands on this shape, which embeds the backlink and
// is published under its name, ReferencedBy.
type ReferencedByWithTree struct {
	model.ReferencedBy
	ExcerptTree DisplayTree `json:"excerpt_tree,omitempty"`
}

// ReferencedByWithTrees is each backlink of rows with no tree yet, in its order: the shape a
// backlinks read answers, which shapes the trees once it has the request's reader.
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
