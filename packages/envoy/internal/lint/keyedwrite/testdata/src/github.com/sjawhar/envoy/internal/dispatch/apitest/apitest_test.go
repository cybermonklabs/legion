package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// A test file that stores a bare write in the server's notice writer adds nothing to the program.
func TestNotice(t *testing.T) {
	api.Notify = func(ctx context.Context, pool *store.Pool) {
		_ = pool.Exec(ctx, "update notices set sent = true") // allowed: a test file adds nothing to the program
	}
}
