//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// TestARepeatedReportTellsNothingOnceTheSessionLostSightOfTheComment repeats a report under its key after the comment's project
// became private to somebody else. The server still keeps the first answer, and the session gets what an id of no comment gets.
func TestARepeatedReportTellsNothingOnceTheSessionLostSightOfTheComment(t *testing.T) {
	t.Parallel()
	const reason = "the tool is missing"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Paint the quay", nil)
	target := "session:" + apitest.BrokerTestSession
	post := testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments",
		map[string]any{"body": "Is it dry?", "mentions": []map[string]any{{"target": target, "delivery": "btw"}}}))
	testserver.AwaitIntentsSettled(t, rig.Database, post)
	key := uuid.NewString()
	report := func() *httptest.ResponseRecorder {
		request := rig.Caller.Presenting(t, http.MethodPatch, "/api/v2/deliveries/"+displaymodel.DeliveryID(post, target), apitest.ScopedToken,
			map[string]any{"state": "failed", "attempt": 1, "error": reason})
		request.Header.Set("Idempotency-Key", key)
		return rig.Serve(request)
	}
	apitest.WantStatus(t, "the report", report(), http.StatusOK)
	if repeat := apitest.WantStatus(t, "the repeat in sight", report(), http.StatusOK); !apitest.Replayed(repeat) || !strings.Contains(repeat.Body.String(), reason) {
		t.Errorf("the repeat in sight answers %s (replayed: %t), want the kept answer", repeat.Body, apitest.Replayed(repeat))
	}

	testserver.MakeProjectPrivateFor(t, rig.Database, rig.Deps, apitest.BrokerTestProject, apitest.SnapshotReader)
	hidden := report()
	if hidden.Code != http.StatusNotFound || apitest.RefusalCode(hidden.Body.Bytes()) != "DELIVERY_NOT_FOUND" || strings.Contains(hidden.Body.String(), reason) {
		t.Errorf("the repeat out of sight: %d %s, want 404 DELIVERY_NOT_FOUND without the reason", hidden.Code, hidden.Body)
	}
}
