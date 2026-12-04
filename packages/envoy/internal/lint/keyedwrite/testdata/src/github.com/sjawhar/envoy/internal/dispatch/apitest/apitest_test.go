package apitest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A test file that stores a bare write in the server's notice writer adds nothing to the program.
func TestNotice(t *testing.T) {
	api.Notify = func(ctx context.Context, pool *store.Pool) {
		_ = pool.Exec(ctx, "update notices set sent = true") // allowed: a test file adds nothing to the program
	}
}

// A test that dials a connection of its own imports horizontest, so its root resolves
// specresults.Insert's row write to the dialed connection's QueryRow, which keyedwrite.Stops names.
func TestDialed(t *testing.T) {
	_ = horizontest.Dialed("postgres://")
}
