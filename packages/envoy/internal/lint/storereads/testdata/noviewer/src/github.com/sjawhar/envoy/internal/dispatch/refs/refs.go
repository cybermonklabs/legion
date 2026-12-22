package refs // want `^storereads: the package's source holds no read of the graph that takes a viewer, so the census could check none$`

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ListOwed lists what the index owes, the server's own work.
func ListOwed(ctx context.Context, q store.Queryer) error { // allowed: a read that takes no acting person, which the census names
	return nil
}

// PreventionRetractions takes the writer that signs what it answers, which writerSigned names, so it
// is no read for a viewer.
func PreventionRetractions(ctx context.Context, q store.Queryer, writer model.Actor) error { // allowed: a read writerSigned names, which the census names
	return nil
}

// Node reads one node and takes no acting person.
func Node(ctx context.Context, q store.Queryer, kind, id string) error { // want `^storereads: Node is no read of the graph that takes the acting person as an argument, so a read of a node could learn its reader from elsewhere: the reads that do are \[\]$`
	return nil
}
