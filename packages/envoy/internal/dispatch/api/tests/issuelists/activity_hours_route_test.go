//go:build testhooks

package issuelists_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTheChartAnswersItsHoursToAReaderOfTheProject(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	apitest.CreateListedIssues(t, handler, "SEEN", 2)
	apitest.CreateListedIssues(t, handler, "VAULT", 1)
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	to := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	from := to.Add(-activity.MaxWindow)

	path := activityQuery("SEEN", from, to, "state", "", "view", "hours")
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s, want 200", path, response.Code, response.Body.String())
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil {
		t.Fatalf("%s: decode the answer: %v", path, err)
	}
	if _, held := members["hours"]; !held {
		t.Errorf("%s answers no hours: %s", path, response.Body.String())
	}
	if _, held := members["open"]; held {
		t.Errorf("%s answers the open part with view=hours: %s", path, response.Body.String())
	}
	page := apitest.DecodeBody[activity.Page[activity.IssueRow]](t, response)
	if page.Telemetry.State != activity.TelemetryNotConfigured || page.Hours == nil || page.Hours.HourMs != time.Hour.Milliseconds() ||
		!page.Hours.FirstHour.Equal(from.Truncate(time.Hour)) || page.Hours.Count < 8*24 || page.Hours.Scope.Unknown == nil ||
		page.Hours.Scope.Unknown.Reason != activity.ReasonNotConfigured || page.Hours.Scope.Agents != nil {
		t.Errorf("%s answers telemetry %+v and hours %s, want not_configured, the chart's hours from %s and the scope's figures "+
			"null beside not_configured", path, page.Telemetry, response.Body.String(), from.Truncate(time.Hour))
	}
	if page.Total != nil || page.TotalUnknown == nil || page.TotalUnknown.Reason != activity.ReasonNotConfigured || len(page.Items) != 2 {
		t.Fatalf("%s answers %d rows of total %v beside %+v, want both open issues of SEEN and the total null beside "+
			"not_configured: a done issue with agent data may be missing", path, len(page.Items), page.Total, page.TotalUnknown)
	}
	for _, row := range page.Items {
		if !strings.HasPrefix(row.Key, "SEEN-") || row.Hours == nil || row.Open != nil || row.Hours.Marks == nil ||
			row.Hours.Unknown == nil || row.Hours.Unknown.Reason != activity.ReasonNotConfigured || row.Hours.Peak != nil {
			t.Errorf("%s answers the row %+v, want an issue of SEEN with its hours part alone, null beside not_configured", path, row)
		}
	}

	hidden := apitest.DispatchRequest(t, handler, http.MethodGet, activityQuery("VAULT", from, to, "state", "", "view", "hours"), nil, "bob")
	if hidden.Code != http.StatusNotFound || !strings.Contains(hidden.Body.String(), "PROJECT_NOT_FOUND") {
		t.Errorf("view=hours of a project bob does not read: status=%d body=%s, want 404 PROJECT_NOT_FOUND", hidden.Code, hidden.Body.String())
	}
	both := apitest.DispatchRequest(t, handler, http.MethodGet, activityQuery("SEEN", from, to, "view", "hours"), nil, "bob")
	if both.Code != http.StatusBadRequest {
		t.Errorf("state=open with view=hours: status=%d body=%s, want 400", both.Code, both.Body.String())
	}
	long := apitest.DispatchRequest(t, handler, http.MethodGet,
		activityQuery("SEEN", to.Add(-activity.MaxWindow-time.Second), to, "state", "", "view", "hours"), nil, "bob")
	if long.Code != http.StatusBadRequest {
		t.Errorf("a window longer than %s: status=%d body=%s, want 400", activity.MaxWindowText, long.Code, long.Body.String())
	}
}
