//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AppendRows(&sendsARow, "sendsARow", apitest.Itself, []string{
	"POST /api/v2/comments",
	"POST /api/v2/comments: on a document",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"POST /api/v2/comments: to an agent",
})
