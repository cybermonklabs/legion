//go:build testhooks

package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// quiesceRooms closes every live document room of this process's document service, flushing each
// through the store (docs.Service.Quiesce), for the quiesce hook.
func quiesceRooms(ctx context.Context, documents docs.API) error {
	return documents.Quiesce(ctx)
}
