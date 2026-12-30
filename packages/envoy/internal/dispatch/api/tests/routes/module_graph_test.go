//go:build testhooks

package routes_test

import (
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(routesWithTheirOwnValidator, "routesWithTheirOwnValidator", map[string]bool{
	"GET /api/v2/issues/{key}/references": true,
	"GET /api/v2/reference-targets":       true,
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]tourRefusal{
	"GET /api/v2/nodes": {
		{Name: "a project that is no project key", Change: refusalQuery("project", "lower"), Code: apicode.InvalidProject},
	},
	"GET /api/v2/reference-targets": {
		{Name: "a ref that is no reference", Change: refusalQuery("ref", "not a ref"), Code: apicode.InvalidReference},
	},
})

var _ = routeProbeQueriesByModule.Add("routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
	"graph": func(owned crossProject) map[string]string {
		referenceReads := url.Values{"read": {
			"/api/v1/issues/" + owned.issue + "/summary",
			"/api/v1/asks/" + owned.ask,
			"/api/v1/comments/" + owned.comment,
			"/api/v1/references/questions?" + url.Values{"kind": {"comment"}, "id": {owned.comment}}.Encode(),
		}}.Encode()
		return map[string]string{
			"GET /api/v1/reference-reads":   referenceReads,
			"GET /api/v2/references":        url.Values{"to": {"dispatch://" + owned.issue}}.Encode(),
			"GET /api/v2/reference-reads":   referenceReads,
			"GET /api/v2/reference-targets": url.Values{"ref": {"dispatch://" + owned.issue}}.Encode(),
			"GET /api/v2/block-links":       url.Values{"from": {routeProbeSpec(owned)}, "to": {routeProbeSpec(owned)}}.Encode(),
			"GET /api/v2/lenses":            url.Values{"on": {routeProbeSpec(owned)}}.Encode(),
			"GET /api/v2/nodes":             url.Values{"person": {"alice"}}.Encode(),
		}
	},
})
