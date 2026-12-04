// Package refs reads the graph, for a viewer or for the server's own work.
package refs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Queryer is what a read issues its statements on.
type Queryer interface {
	Query(ctx context.Context, sql string) error
}

// Edges reads the edges of a node for a viewer.
func Edges(ctx context.Context, q Queryer, who model.Actor, id string) error { // allowed: a viewer read the census records
	return nil
}

// ResolvePrefixes resolves short ids, where a nil actor is no person.
func ResolvePrefixes(ctx context.Context, q Queryer, who *model.Actor) error { // allowed: a viewer read through a *model.Actor the census records
	return nil
}

// QueueBacklinkCounts queues the backlink counts for a viewer.
func QueueBacklinkCounts(ctx context.Context, batch *pgx.Batch, who model.Actor) error { // allowed: a viewer read through a batch the census records
	return nil
}

// Closure reads the closure of an issue for a viewer, and the census never calls it.
func Closure(ctx context.Context, q Queryer, who model.Actor, key string) error { // want `^storereads: Closure reads the graph for a viewer and the census records no call of it \(a record call of graphReads\), so no statement it issues is checked$`
	return nil
}

// ListOwed lists what the index owes, the server's own work.
func ListOwed(ctx context.Context, q Queryer) error { // allowed: a read that takes no acting person, which the census names
	return nil
}

// BlockIndexing plans a version write's block index.
type BlockIndexing struct{}

// Cited reads the blocks that cite the blocks an index changes.
func (BlockIndexing) Cited(ctx context.Context, q Queryer) error { // allowed: a method the census names by its receiver's type and its own name
	return nil
}

// PendingDocument is a document whose row is only queued.
type PendingDocument struct{}

// Scope reads the document's scope.
func (*PendingDocument) Scope(ctx context.Context, q Queryer) error { // allowed: a pointer receiver, named without its star
	return nil
}

// DriftedExcerptsAt lists the excerpts that drifted, at a moment.
func DriftedExcerptsAt(ctx context.Context, q Queryer) error { // allowed: a read an init of a test file names
	return nil
}

// PlantedRead takes no acting person and the census does not name it.
func PlantedRead(ctx context.Context, q Queryer) error { // want `^storereads: PlantedRead reads the store and takes no acting person, so it can bind no visibility predicate: give it the acting person and bind the registry's predicate of each kind it answers, or name it in readsWithoutAViewer with the reason it answers no reader$`
	return nil
}

// QueueOwed queues a statement in a batch and takes no acting person.
func QueueOwed(batch *pgx.Batch) error { // want `^storereads: QueueOwed reads the store and takes no acting person`
	return nil
}

// readOwn is the package's own read, which no caller outside it makes.
func readOwn(ctx context.Context, q Queryer) error { // allowed: an unexported function is no read of the census
	return nil
}

// Render reads nothing.
func Render(text string) string { // allowed: a function that takes no Queryer or batch reads no store
	return text
}
