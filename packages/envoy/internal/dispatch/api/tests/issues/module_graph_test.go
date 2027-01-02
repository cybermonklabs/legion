//go:build testhooks

package issues_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchops/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

var _ = apitest.AddRows(storedTextReads, "storedTextReads", map[string]storedTextRead{
	"GET /api/v2/artifacts/{id}/references": {also: []string{"/api/v2/artifacts/$spec/references"},
		why: "the drive reads direction=out, whose rows are cited items and carry no excerpt"},
	"GET /api/v2/lenses": {also: []string{"/api/v2/lenses?on=$specRef", "/api/v2/lenses?on=$lensRef", "/api/v2/lenses?on=$premortemRef", "/api/v2/lenses?chain=$lensRef"},
		why: "the drive reads the lenses on the issue, and the seed's stand on the spec"},
	"GET /api/v2/reference-targets": {also: []string{"/api/v2/reference-targets?ref=$lensRef&ref=$riskRef&ref=$constraintRef&ref=$specRef%23b-r1%40v1",
		"/api/v2/reference-targets?ref=$issueRef%2Fask%2F$ask&ref=$issueRef%2Fcomment%2F$comment&ref=$issueRef%2Fmessage%2F$message&ref=$resultRef&ref=$runRef",
		"/api/v2/reference-targets?ref=$issueRef&ref=$specRef&ref=$specRef%23b-r1&ref=$componentRef"},
		why: "the drive names an issue and a document, whose names carry no tree"},
	"GET /api/v2/references": {
		also: []string{"/api/v2/references?to=$runRef"},
		why:  "a run target answers the run's whole words at node.text",
	},
})

var _ = issueKeyBodyRowsByModule.Add("issueKeyBodyRowsByModule", map[string][]issueKeyRow{
	"graph": {
		issueKeyAnswered("POST /api/v2/issues/{key}/lenses", "on", http.StatusNotFound, "NOT_FOUND", fromStep("", pathIssueProject), setting(map[string]any{"on": "dispatch://$/spec"})),
		issueKeyAnswered("POST /api/v2/issues/{key}/lenses", "triggered_by", http.StatusNotFound, "NOT_FOUND", fromStep("", pathIssueProject), setting(map[string]any{"triggered_by": "dispatch://$"})),
		issueKeyAnswered("POST /api/v2/issues/{key}/risks", "lens", http.StatusNotFound, "NOT_FOUND", issueBase, setting(map[string]any{
			"lens": "dispatch://$", "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.",
		})),
		issueKeyRefused("POST /api/v2/issues/{key}/risks", "prevented_by", http.StatusNotFound, "NOT_FOUND", lensBase(func(lens string) map[string]any {
			return map[string]any{"lens": lens}
		}), setting(map[string]any{
			"heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.", "prevented_by": "dispatch://$/verification-md#b-k1",
		})),
		issueKeyAnswered("POST /api/v2/nodes", "issue", http.StatusNotFound, "ISSUE_NOT_FOUND", nodeBase(nodes.KindConstraint, func(string) map[string]any {
			return map[string]any{"standard": "A standard.", "reference": "Its notes."}
		}), setting(map[string]any{"issue": "$"})),
		issueKeyAnswered("POST /api/v2/nodes", "on", http.StatusNotFound, "NODE_NOT_FOUND", nodeBase(nodes.KindLens, func(string) map[string]any {
			return map[string]any{"lens_kind": "trade-off"}
		}), setting(map[string]any{"on": "dispatch://$/spec"})),
		issueKeyAnswered("POST /api/v2/nodes", "triggered_by", http.StatusNotFound, "NODE_NOT_FOUND", nodeBase(nodes.KindLens, func(lens string) map[string]any {
			return map[string]any{"on": lens, "lens_kind": "trade-off"}
		}), setting(map[string]any{"triggered_by": "dispatch://$"})),
		issueKeyAnswered("POST /api/v2/nodes", "lens", http.StatusNotFound, "NODE_NOT_FOUND", nodeBase(nodes.KindRisk, func(string) map[string]any {
			return map[string]any{"heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard."}
		}), setting(map[string]any{"lens": "dispatch://$"})),
		issueKeyVariant(nodes.KindFinding, issueKeyAnswered("POST /api/v2/nodes", "lens", http.StatusNotFound, "NODE_NOT_FOUND", nodeBase(nodes.KindFinding, func(string) map[string]any {
			return map[string]any{"text": "A finding."}
		}), setting(map[string]any{"lens": "dispatch://$"}))),
		issueKeyRefused("POST /api/v2/nodes", "prevented_by", http.StatusNotFound, "NODE_NOT_FOUND", nodeBase(nodes.KindRisk, func(lens string) map[string]any {
			return map[string]any{"lens": lens, "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard."}
		}), setting(map[string]any{"prevented_by": "dispatch://$/verification-md#b-k1"})),
		issueKeyRefused("POST /api/v2/issues/{key}/nodes/{id}/pointers", "to", http.StatusNotFound, "NOT_FOUND", lensBase(func(string) map[string]any {
			return map[string]any{}
		}), setting(map[string]any{
			"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": "dispatch://$/verification-md#b-k1",
		})),
		issueKeyRefused("POST /api/v2/issues/{key}/nodes/{id}/pointers", "from", http.StatusNotFound, "NOT_FOUND", lensBase(func(lens string) map[string]any {
			return map[string]any{"to": lens}
		}), setting(map[string]any{
			"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerRetargetForTest, "from": "dispatch://$/verification-md#b-k1",
		})),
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

var _ = issueKeyPathRowsByModule.Add("issueKeyPathRowsByModule", map[string][]issueKeyRow{
	"graph": {
		issueKeyNodeRow("POST /api/v2/issues/{key}/nodes/{id}/findings", map[string]any{"text": "A finding under a node not yet created."}),
		issueKeyNodeRow("POST /api/v2/issues/{key}/nodes/{id}/pointers", map[string]any{
			"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": "dispatch://lens/" + uuid.NewString(),
		}),
		issueKeyNodeRow("PUT /api/v2/issues/{key}/nodes/{id}/state", map[string]any{"state": graphstore.StateOvertaken}),
		issueKeyVariant(graphstore.StateSettled, issueKeyNodeRow("PUT /api/v2/issues/{key}/nodes/{id}/state", map[string]any{"state": graphstore.StateSettled})),
	},
})

func nodeBase(kind string, members func(lens string) map[string]any) func(*testing.T, *testserver.RouteTour, core.ApiRouteForTest) (string, testserver.TourRequest) {
	onLens := lensBase(members)
	return func(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) (string, testserver.TourRequest) {
		t.Helper()
		project, request := onLens(t, tour, route)
		body := request.Body.(map[string]any)
		body["issue"], body["kind"] = request.Path["key"], kind
		request.Path = nil
		return project, request
	}
}

func issueKeyVariant(variant string, row issueKeyRow) issueKeyRow {
	row.variant = variant
	return row
}
