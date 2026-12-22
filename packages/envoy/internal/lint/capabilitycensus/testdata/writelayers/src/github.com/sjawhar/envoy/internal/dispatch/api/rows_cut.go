package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// endCut ends a read at a cut, which no route of this tree makes: the program holds store.endRead,
// which the census table names.
func endCut(ctx context.Context) {
	store.EndRead(ctx, nil)
}
