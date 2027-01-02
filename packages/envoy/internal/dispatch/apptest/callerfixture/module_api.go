//go:build testhooks

package callerfixture

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = callerRequestRows.Add("callerRequestRows", map[string]CallerRequest{
	http.MethodGet + " " + core.LiveSocketPatternForTest: func(_ *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
		return w.ReadsBuild(m, func(*testing.T) CallerSend {
			return CallerSend{Method: http.MethodGet, Target: core.LiveSocketPatternForTest + "?" + contracts.LiveSocketWebBuildParam + "=dev"}
		})
	},
})

var _ = callerRequestChanges.Add("callerRequestChanges", map[string]func(CallerRequest) CallerRequest{
	"GET /api/v2/events/{id}": func(CallerRequest) CallerRequest { return callerApprovalEvent },
})

func callerApprovalEvent(_ *testing.T, w *CallerWorld, mount CallerMount) func(t *testing.T) CallerBuilt {
	return w.ReadsBuild(mount, func(t *testing.T) CallerSend {
		t.Helper()
		issue := apitest.DecodeBody[model.Issue](t, w.Drive.As(t, "alice", http.MethodPost, "/api/v2/issues", map[string]any{
			"project": apitest.DriveProject, "title": "Approval for the event caller", "spec": "# Spec\n\nA passage to approve.\n",
			"assignee": "alice", "force": true,
		}, http.StatusCreated))
		requested := w.Drive.As(t, "alice", http.MethodPost, apitest.ApprovalRequestsAt("v2", issue.PrimaryArtifactID), nil, http.StatusCreated)
		approval := apitest.DecodeBody[apitest.OutsideApprovalAnswer](t, requested)
		if approval.Ask == nil || approval.Ask.OpenedEventID <= 0 {
			t.Fatalf("approval of %s has no opening event ID", issue.Key)
		}
		testserver.SettleServed(t, w.Served)
		return CallerSend{Method: http.MethodGet, Target: "/api/v2/events/" + strconv.FormatInt(approval.Ask.OpenedEventID, 10) +
			"?assignee=me&kind=approval&project=" + apitest.DriveProject}
	})
}
