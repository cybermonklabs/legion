package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// endCutStep ends a read at a cut: store.endRead rolls back a transaction other than the check's,
// which the walk passes as Census.AtCut names it, though this tree's capability row declares an
// as-of read, which faults that entry.
func endCutStep() {
	store.EndRead(context.Background(), nil)
}
