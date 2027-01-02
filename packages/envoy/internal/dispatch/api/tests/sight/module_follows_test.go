//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AppendRows(&sendsARow, "sendsARow", apitest.Itself, []string{
	"GET /api/v2/follows: a question's",
	"GET /api/v2/follows: an issue's",
	"PUT /api/v2/follows/{follower}/{node}: ask following",
	"PUT /api/v2/follows/{follower}/{node}: ask stopped",
	"PUT /api/v2/follows/{follower}/{node}: comment following",
	"PUT /api/v2/follows/{follower}/{node}: comment stopped",
	"PUT /api/v2/follows/{follower}/{node}: issue stopped",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/v2/follows: a first page that keeps a continuation",
	"GET /api/v2/follows: an agent's",
})
