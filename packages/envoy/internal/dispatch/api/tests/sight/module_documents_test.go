//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/block-schema":            "the kinds of block a document may hold, no project's row",
	"GET /api/v2/definitions/{id}/stream": "it says something only while a model looks up a word of the caller's own; its definitions stand in /me/definitions, which this walk reads",
	"GET /api/v2/schema":                  "the kinds of block and of lens, and the server's own limits: no project's row",
})

var _ = apitest.AddRows(sendsARow, "sendsARow", map[string]bool{
	"GET /api/v2/definitions/{id}":        true,
	"GET /api/v2/definitions/{id}/stream": true,
	"GET /api/v2/near-copy-checks/{id}":   true,
	"POST /api/v2/definitions":            true,
	"GET /api/v2/me/definitions":          false,
	"GET /api/v2/me/reviews":              false,
	"GET /api/v2/words":                   false,
})
