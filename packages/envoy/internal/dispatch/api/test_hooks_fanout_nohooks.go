//go:build !testhooks

package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// quiesceRooms does nothing and answers nil: the production build's document service has no
// Quiesce.
func quiesceRooms(context.Context, docs.API) error { return nil }
