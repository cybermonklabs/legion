//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/internal/openapi":       "the description of the server's internal calls, no project's row",
	"GET /api/v2":                     "the list of the server's routes, no project's row",
	"GET /api/v2/me/invocations/{id}": "whether the caller's own earlier call ran and with what status, no project's row",
	"GET /api/v2/openapi":             "the description of the server's routes, no project's row",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/internal/openapi",
	"GET /api/v2",
	"GET /api/v2/me/inbox",
	"GET /api/v2/me/inbox: the counts alone",
	"GET /api/v2/me/invocations/{id}",
	"GET /api/v2/me/marks",
	"GET /api/v2/me/marks/{kind}/{id}: agent",
	"GET /api/v2/me/marks/{kind}/{id}: message",
	"GET /api/v2/me/marks: what is pinned or unread",
	"GET /api/v2/me/threads",
	"GET /api/v2/me/threads: the dismissed threads below a position",
	"GET /api/v2/openapi",
	"GET /api/v2: a page of it",
	"PATCH /api/v2/me/marks/{kind}/{id}: agent",
	"PATCH /api/v2/me/marks/{kind}/{id}: message",
	"PATCH /api/v2/me/marks/{kind}/{id}: message dismissed as the page drew it",
	"PATCH /api/v2/me/marks: one type of thread read",
	"PATCH /api/v2/me/marks: the narrowing dismissed",
	"PATCH /api/v2/me/marks: the narrowing put back",
	"PATCH /api/v2/me/marks: the narrowing read",
})
