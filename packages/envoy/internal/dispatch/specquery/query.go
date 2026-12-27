// Package specquery stores the issue specification that an approval names.
package specquery

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Query = graphstore.SpecQuery
type Node = graphstore.SpecNode

func Read(ctx context.Context, q store.Queryer, issue string) (Query, error) {
	return graphstore.ReadSpec(ctx, q, issue)
}
