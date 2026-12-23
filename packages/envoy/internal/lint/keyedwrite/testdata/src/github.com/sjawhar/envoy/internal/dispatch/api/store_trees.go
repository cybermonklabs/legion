package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// storeTrees stores the display trees of a text a committed write stored.
func (s *server) storeTrees(ctx context.Context) {
	texttrees.Table{Pool: s.pool}.StoreModeTrees(ctx)
}
