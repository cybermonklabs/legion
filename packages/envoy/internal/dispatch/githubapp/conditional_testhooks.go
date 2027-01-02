//go:build testhooks

package githubapp

import (
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
)

// NewConditionalReadsBoundedForTest is the cache of NewResultsConditionalReads (keepRepositories)
// or of NewConditionalReads, built by that constructor, with its least-recently-used cache
// replaced by an empty one of at most limit bytes, for a test that fills it.
func NewConditionalReadsBoundedForTest(limit int64, keepRepositories bool) *ConditionalReads {
	reads := NewConditionalReads()
	if keepRepositories {
		reads = NewResultsConditionalReads()
	}
	reads.kept = bytelru.New[string, []byte](limit)
	return reads
}

// WithClockForTest sets the clock the client reads its tokens' and cached lookups' ages against
// (Client.now), for a test that moves time itself.
func WithClockForTest(now func() time.Time) Option {
	return func(c *Client) { c.now = now }
}

// ReadWithAcceptForTest is Client.Read with accept as the request's Accept, for a test that reads
// one URL in two media types: the conditional cache keys each apart.
func ReadWithAcceptForTest(ctx context.Context, c *Client, token, path, accept string) ([]byte, int, http.Header, error) {
	return c.readREST(ctx, http.MethodGet, c.base+path, token, restOptions{scope: c.TokenScope(token), limit: responseLimit, raw: true, accept: accept})
}
