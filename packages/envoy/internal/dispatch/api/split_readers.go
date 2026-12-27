package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A graph holds every copy of its kind in a project, and the word counts count every item of it, so
// a row only some readers may read could change the other readers' results even when a read filters
// that row out.
func indexesSplittingReaders(graphs []store.MeaningGraphKind, counted, visibilities []string, admitted func(nodeKind, visibility string) bool) []string {
	var splitting []string
	name := func(index string, nodeKinds []string) {
		for _, nodeKind := range nodeKinds {
			for _, visibility := range visibilities {
				if visibility != graphstore.VisibilityProject && admitted(nodeKind, visibility) {
					splitting = append(splitting, index+": "+nodeKind+" at "+visibility)
				}
			}
		}
	}
	for _, graph := range graphs {
		name(graph.Key+" graph", graph.NodeKinds)
	}
	name("word counts", counted)
	return splitting
}

func rowVisibilityAdmitted(nodeKind, visibility string) bool {
	return graphstore.CheckVisibilityAdmitted(nodeKind, "indexed-node", visibility) == nil
}
