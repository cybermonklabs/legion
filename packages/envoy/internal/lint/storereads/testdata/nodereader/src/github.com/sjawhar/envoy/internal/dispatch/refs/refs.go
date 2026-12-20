// Package refs declares no Node.
package refs // want `^storereads: Node is no read of the graph that takes the acting person as an argument, so a read of a node could learn its reader from elsewhere: the reads that do are \[Edges\]$`

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Edges reads the edges of a node for a viewer.
func Edges(ctx context.Context, q store.Queryer, who model.Actor, id string) error { // allowed: a viewer read the census records
	return nil
}
