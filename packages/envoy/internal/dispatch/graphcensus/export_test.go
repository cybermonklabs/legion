package graphcensus

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var BlockPlacements = `select n.id, ` + placedLinks(kindIn("t.kind", blockPlacementKinds)) + `
	from graph_nodes n where n.kind = '` + refs.BlockNodeKind + `' and n.id = any($1)`

func ProjectComplete(ctx context.Context, q store.Queryer) ([]string, error) {
	return ProjectIncomplete(ctx, q, nil)
}
