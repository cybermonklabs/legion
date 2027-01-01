//go:build testhooks

package graphcensus

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

// BlockPlacementsForTest reads where the census places each block of $1.
var BlockPlacementsForTest = `select n.id, ` + placedLinks(kindIn("t.kind", blockPlacementKinds)) + `
	from graph_nodes n where n.kind = '` + refs.BlockNodeKind + `' and n.id = any($1)`

type afterKindKey struct{}

func storeCensus(ctx context.Context, databaseURL string, afterKind func(ctx context.Context, kind string) error) (*StoreReport, error) {
	return StoreCensus(context.WithValue(ctx, afterKindKey{}, afterKind), databaseURL)
}

func runAfterKind(ctx context.Context, kind string) error {
	if afterKind, ok := ctx.Value(afterKindKey{}).(func(context.Context, string) error); ok {
		return afterKind(ctx, kind)
	}
	return nil
}
