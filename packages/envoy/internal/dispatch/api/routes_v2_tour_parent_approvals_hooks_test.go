//go:build testhooks

package api

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("parent-approvals", parentApprovalsTourSteps) }

func parentApprovalsTourSteps() []tourStep {
	return []tourStep{
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/parent-approvals", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				parent := tour.issue(t)
				request, spec := parentApprovalCreateRequest(t, tour.handler, parent.Key, tour.brokerSays)
				awaitSettled(t, tour.database, spec)
				return request
			},
			Missing: []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
		},
	}
}
