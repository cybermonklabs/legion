//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/dashboard-builds":            "the builds of the page that the server hands out, no project's row",
	"GET /api/v2/limit-set":                   "the server's own setup, the same for every caller: no project's row",
	"GET /api/v2/me/push":                     "whether the caller's own browser takes pushes, no project's row",
	"GET /api/v2/request-keys/{key}/received": "how many bytes of the caller's own upload have arrived, no project's row",
	"GET /api/v2/server-processes":            "the processes that serve Dispatch, no project's row",
})

var _ = apitest.AppendRows(&sendsARow, "sendsARow", apitest.Itself, []string{
	"GET /api/v2/events: the events of an issue after a seq",
	"GET /api/v2/events: the newest events of a document",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"DELETE /api/v2/me/push-subscriptions/{id}",
	"GET /api/v2/events",
	"GET /api/v2/events: a page above an id, newest first",
	"GET /api/v2/events: the events that ids names",
	"GET /api/v2/request-keys/{key}/received",
	"POST /api/v2/me/push-subscriptions",
})
