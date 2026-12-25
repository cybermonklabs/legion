// Package discovery is package oidc of the shared tree moved under internal/dispatch: the same
// function, byte for byte in its body, in a package whose path the go rule reads.
package discovery

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Discover starts a go statement whose literal commits under the context it is handed, the
// request's own, which holds the request-write step.
// corpus: shared/go-in-a-dispatch-package
func Discover(ctx context.Context) {
	go func() {
		_ = store.Commit(ctx)
	}()
}
