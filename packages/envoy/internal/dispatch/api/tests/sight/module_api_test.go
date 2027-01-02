//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/internal/openapi":       "the description of the server's internal calls, no project's row",
	"GET /api/v2":                     "the list of the server's routes, no project's row",
	"GET /api/v2/me/invocations/{id}": "whether the caller's own earlier call ran and with what status, no project's row",
	"GET /api/v2/openapi":             "the description of the server's routes, no project's row",
})

var _ = apitest.AddRows(sendsARow, "sendsARow", map[string]bool{
	"GET /api/v2/me/marks/{kind}/{id}: ask":                                     true,
	"GET /api/v2/me/marks/{kind}/{id}: document":                                true,
	"GET /api/v2/me/marks/{kind}/{id}: issue":                                   true,
	"GET /api/v2/me/marks/{kind}/{id}: thread":                                  true,
	"GET /api/v2/me/marks: one kind on the targets named":                       true,
	"PATCH /api/v2/me/marks/{kind}/{id}: ask":                                   true,
	"PATCH /api/v2/me/marks/{kind}/{id}: ask un-snoozed":                        true,
	"PATCH /api/v2/me/marks/{kind}/{id}: document":                              true,
	"PATCH /api/v2/me/marks/{kind}/{id}: issue":                                 true,
	"PATCH /api/v2/me/marks/{kind}/{id}: thread":                                true,
	"PATCH /api/v2/me/marks/{kind}/{id}: thread dismissed under its version":    true,
	"PATCH /api/v2/me/marks/{kind}/{id}: thread put back":                       true,
	"PATCH /api/v2/me/marks: named marks of several kinds":                      true,
	"GET /api/v2/me/inbox":                                                      false,
	"GET /api/v2/me/inbox: the counts alone":                                    false,
	"GET /api/v2/me/invocations/{id}":                                           false,
	"GET /api/v2/me/marks":                                                      false,
	"GET /api/v2/me/marks/{kind}/{id}: agent":                                   false,
	"GET /api/v2/me/marks/{kind}/{id}: message":                                 false,
	"GET /api/v2/me/threads":                                                    false,
	"GET /api/v2/me/threads: the dismissed threads below a position":            false,
	"PATCH /api/v2/me/marks/{kind}/{id}: agent":                                 false,
	"PATCH /api/v2/me/marks/{kind}/{id}: message":                               false,
	"PATCH /api/v2/me/marks/{kind}/{id}: message dismissed as the page drew it": false,
	"PATCH /api/v2/me/marks: the narrowing dismissed":                           false,
	"PATCH /api/v2/me/marks: the narrowing put back":                            false,
	"PATCH /api/v2/me/marks: the narrowing read":                                false,
})
