//go:build testhooks

package sight_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/block-schema":            "the kinds of block a document may hold, no project's row",
	"GET /api/v2/definitions/{id}/stream": "it says something only while a model looks up a word of the caller's own; its definitions stand in /me/definitions, which this walk reads",
	"GET /api/v2/schema":                  "the kinds of block and of lens, and the server's own limits: no project's row",
})

var _ = apitest.AppendRows(&sendsARow, "sendsARow", apitest.Itself, []string{
	"GET /api/v2/artifacts",
	"GET /api/v2/artifacts: a project's own",
	"GET /api/v2/artifacts: the documents of texts, with their questions",
	"GET /api/v2/artifacts: the named ones",
	"GET /api/v2/definitions/{id}",
	"GET /api/v2/definitions/{id}/stream",
	"GET /api/v2/near-copy-checks/{id}",
	"POST /api/v2/definitions",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"GET /api/v2/me/definitions",
	"GET /api/v2/me/reviews",
	"GET /api/v2/words",
})
