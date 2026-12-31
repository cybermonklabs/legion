//go:build testhooks

package issues_test

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(storedTextReads, "storedTextReads", map[string]storedTextRead{
	"GET /api/v2/artifacts/{id}/references": {also: []string{"/api/v2/artifacts/$spec/references"},
		why: "the drive reads direction=out, whose rows are cited items and carry no excerpt"},
	"GET /api/v2/lenses": {also: []string{"/api/v2/lenses?on=$specRef", "/api/v2/lenses?on=$lensRef", "/api/v2/lenses?on=$premortemRef", "/api/v2/lenses?chain=$lensRef"},
		why: "the drive reads the lenses on the issue, and the seed's stand on the spec"},
	"GET /api/v2/reference-targets": {also: []string{"/api/v2/reference-targets?ref=$lensRef&ref=$riskRef&ref=$constraintRef&ref=$specRef%23b-r1%40v1"},
		why: "the drive names an issue and a document, whose names carry no tree"},
})

var _ = issueKeyBodyRowsByModule.Add("issueKeyBodyRowsByModule", map[string][]issueKeyRow{
	"graph": {
		issueKeyAnswered("POST /api/v2/issues/{key}/lenses", "on", http.StatusNotFound, "NOT_FOUND", fromStep("", pathIssueProject), setting(map[string]any{"on": "dispatch://$/spec"})),
		issueKeyAnswered("POST /api/v2/issues/{key}/lenses", "triggered_by", http.StatusNotFound, "NOT_FOUND", fromStep("", pathIssueProject), setting(map[string]any{"triggered_by": "dispatch://$"})),
		issueKeyRefused("POST /api/v2/issues/{key}/node-operations", "ops[].under", http.StatusBadRequest, "NODE_NEEDS_SOURCE", fromStep("", pathIssueProject),
			issueKeyOnly(map[string]any{"ops": []any{map[string]any{
				"op": "create", "kind": "requirement", "text": "A rule.", "under": "dispatch://$/message/0b6f0b7e-3c1d-4a43-9d7e-4c56a8d1e2f3",
			}}})),
		issueKeyAnswered("POST /api/v2/issues/{key}/node-operations", "ops[].after", http.StatusBadRequest, "NODE_NEEDS_SOURCE", fromStep("", pathIssueProject),
			issueKeyOnly(map[string]any{"ops": []any{map[string]any{
				"op": "create", "kind": "requirement", "text": "A rule.", "under": "dispatch://$/message/0b6f0b7e-3c1d-4a43-9d7e-4c56a8d1e2f3",
				"after": "dispatch://$/message/5d0c8a3e-9b1f-4e7a-8c2d-6f3a1b9e7d40",
			}}})),
		issueKeyAnswered("POST /api/v2/issues/{key}/node-operations", "ops[].informed_by[]", http.StatusBadRequest, "NODE_NEEDS_SOURCE", fromStep("", pathIssueProject),
			issueKeyOnly(map[string]any{"ops": []any{map[string]any{
				"op": "create", "kind": "requirement", "text": "A rule.", "under": "dispatch://$/message/0b6f0b7e-3c1d-4a43-9d7e-4c56a8d1e2f3",
				"informed_by": []any{"dispatch://$/message/5d0c8a3e-9b1f-4e7a-8c2d-6f3a1b9e7d40"},
			}}})),
	},
})
