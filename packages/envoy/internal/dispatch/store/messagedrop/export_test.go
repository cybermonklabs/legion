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

func DropWithin(ctx context.Context, database *store.Store, commit string, try, locks, rest time.Duration) (Comparison, error) {
	done, err := limits{try: try, locks: locks, rest: rest}.drop(ctx, database, commit)
	return done.compared, err
}
