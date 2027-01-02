//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sendsARow, "sendsARow", map[string]bool{
	"GET /api/v2/issues": true,
	"GET /api/v2/issues: a first page that keeps a continuation":     true,
	"GET /api/v2/issues: a later page by its page_token":             true,
	"GET /api/v2/issues: across projects, every filter":              true,
	"GET /api/v2/issues: by an issue reference":                      true,
	"GET /api/v2/issues: include=steps,plan_facts":                   true,
	"POST /api/v2/delivery-rank":                                     true,
	"POST /api/v2/issues":                                            true,
	"POST /api/v2/issues: an import of a reference already imported": true,
	"DELETE /api/v2/settings/new-issue":                              false,
	"GET /api/v2/issues: cut after the route_status filter":          false,
	"GET /api/v2/issues: the caller's pins":                          false,
	"GET /api/v2/settings/new-issue":                                 false,
	"PUT /api/v2/settings/new-issue":                                 false,
})
