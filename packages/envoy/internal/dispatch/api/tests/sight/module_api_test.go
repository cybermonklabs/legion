//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/internal/openapi":       "the description of the server's internal calls, no project's row",
	"GET /api/v2":                     "the list of the server's routes, no project's row",
	"GET /api/v2/me/invocations/{id}": "whether the caller's own earlier call ran and with what status, no project's row",
	"GET /api/v2/openapi":             "the description of the server's routes, no project's row",
})

var _ = apitest.AppendRows(&sendsARow, "sendsARow", apitest.Itself, []string{
	"GET /api/v2/activity",
	"GET /api/v2/me/marks/{kind}/{id}: ask",
	"GET /api/v2/me/marks/{kind}/{id}: document",
	"GET /api/v2/me/marks/{kind}/{id}: issue",
	"GET /api/v2/me/marks/{kind}/{id}: thread",
	"GET /api/v2/me/marks: one kind on the targets named",
	"GET /api/v2/sessions/{id}/activity: a session no issue of the project reaches",
	"PATCH /api/v2/me/marks/{kind}/{id}: ask",
	"PATCH /api/v2/me/marks/{kind}/{id}: ask un-snoozed",
	"PATCH /api/v2/me/marks/{kind}/{id}: document",
	"PATCH /api/v2/me/marks/{kind}/{id}: issue",
	"PATCH /api/v2/me/marks/{kind}/{id}: thread",
	"PATCH /api/v2/me/marks/{kind}/{id}: thread dismissed under its version",
	"PATCH /api/v2/me/marks/{kind}/{id}: thread put back",
	"PATCH /api/v2/me/marks: named marks of several kinds",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/v2/me/inbox",
	"GET /api/v2/me/inbox: the counts alone",
	"GET /api/v2/me/invocations/{id}",
	"GET /api/v2/me/marks",
	"GET /api/v2/me/marks/{kind}/{id}: agent",
	"GET /api/v2/me/marks/{kind}/{id}: message",
	"GET /api/v2/me/threads",
	"GET /api/v2/me/threads: the dismissed threads below a position",
	"PATCH /api/v2/me/marks/{kind}/{id}: agent",
	"PATCH /api/v2/me/marks/{kind}/{id}: message",
	"PATCH /api/v2/me/marks/{kind}/{id}: message dismissed as the page drew it",
	"PATCH /api/v2/me/marks: the narrowing dismissed",
	"PATCH /api/v2/me/marks: the narrowing put back",
	"PATCH /api/v2/me/marks: the narrowing read",
})
