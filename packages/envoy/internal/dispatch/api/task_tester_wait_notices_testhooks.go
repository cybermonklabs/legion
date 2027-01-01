//go:build testhooks

package api

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// NoticeTesterWaitsForTest runs one pass of noticeTesterWaits at now on a server of its own over
// deps, as a pass of another process or of a restarted one runs, giving each issue issueBound.
func NoticeTesterWaitsForTest(ctx context.Context, deps core.Deps, now time.Time, issueBound time.Duration) (int, error) {
	return (&server{Server: &core.Server{Deps: deps}}).noticeTesterWaits(ctx, now, issueBound)
}
