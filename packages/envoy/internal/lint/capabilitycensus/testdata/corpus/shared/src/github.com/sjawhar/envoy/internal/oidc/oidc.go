// Package oidc stands in for a module package outside internal/dispatch that the walk of a route
// installing the request-write step reaches, as the server's actor resolution reaches
// internal/oidc's discovery and key reads.
package oidc

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Discover starts a go statement whose literal commits under the context it is handed, the
// request's own, which holds the request-write step: the work it starts outlives the request and
// can commit under that step after the request has answered.
// corpus: shared/go-in-a-module-package-outside-dispatch
func Discover(ctx context.Context) {
	go func() {
		_ = store.Commit(ctx)
	}()
}
