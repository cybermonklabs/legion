package messagedrop

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	FreeSQL     = freeSQL
	DropSQL     = dropSQL
	ValidateSQL = validateSQL
)

// Drop is one try. With no error, the tables are gone.
func Drop(ctx context.Context, database *store.Store, commit string) (Comparison, error) {
	done, err := served.drop(ctx, database, commit)
	return done.compared, err
}

func DropWithin(ctx context.Context, database *store.Store, commit string, try, locks, rest time.Duration) (Comparison, error) {
	done, err := limits{try: try, locks: locks, rest: rest}.drop(ctx, database, commit)
	return done.compared, err
}

// Named lists each object of the catalog that is a message table, or that names one or a column which names a message. What
// belongs to a message table goes with it, so only the table is listed. The list is empty once the tables are gone.
func Named(ctx context.Context, q store.Queryer) ([]string, error) {
	objects, err := named(ctx, q)
	return sorted(objects), err
}
