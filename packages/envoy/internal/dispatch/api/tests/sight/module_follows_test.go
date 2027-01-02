//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/v2/follows: a first page that keeps a continuation",
	"GET /api/v2/follows: an agent's",
})
