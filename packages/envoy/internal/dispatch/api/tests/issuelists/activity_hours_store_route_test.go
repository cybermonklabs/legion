//go:build testhooks

package issuelists_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

const issueHoursView = "events.activity_issue_hours_public"

// TestTheChartSaysNoAgentFigureIsKnownWhileTheStoreLacksItsViewAndTheListReadsNoView serves the
// Activity routes from an event store that refuses each statement as the store refuses the chart's
// read while it has not made events.activity_issue_hours_public (404, exception 46,
// UNKNOWN_FUNCTION) and while it holds the older view, which takes no claims and gives no cover
// columns (404, exception 47, UNKNOWN_IDENTIFIER): the refusals that the telemetry package's
// TestTheActivityIssueHoursReadIsRefusedWhileTheStoreHasNoViewOrAnOlderOne gets from a real store.
// view=hours answers 200 with both open issues, every agent figure of the scope and of each row
// null beside store_refused and the telemetry member failed: never a 0 and never a 500. The list of
// open issues (state=open) answers 200 with both issues and sends the store no statement that names
// the view. The control is the chart's own read on the same store: view=hours sends it at least one
// statement that names the view, so the store sees each statement a route sends.
func TestTheChartSaysNoAgentFigureIsKnownWhileTheStoreLacksItsViewAndTheListReadsNoView(t *testing.T) {
	t.Parallel()
	for _, refusal := range []struct {
		name   string
		code   int
		detail string
	}{
		{"no view", 46, "Code: 46. DB::Exception: Unknown table function " + issueHoursView + ". (UNKNOWN_FUNCTION)"},
		{"the older view", 47, "Code: 47. DB::Exception: Unknown expression identifier `cover_from_ms`. (UNKNOWN_IDENTIFIER)"},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			viewReads := 0
			eventStore := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				statement, _ := io.ReadAll(r.Body)
				mu.Lock()
				if strings.Contains(string(statement), issueHoursView) {
					viewReads++
				}
				mu.Unlock()
				w.Header().Set("X-ClickHouse-Exception-Code", strconv.Itoa(refusal.code))
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, refusal.detail)
			}))
			t.Cleanup(eventStore.Close)
			reads := func() int {
				mu.Lock()
				defer mu.Unlock()
				return viewReads
			}
			reader := telemetry.NewReader(telemetry.Config{URL: eventStore.URL, Read: eventstoreaccess.Login{User: "legion_dispatch"}})
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Telemetry: reader})
			testserver.SeedMember(t, database, deps, "bob", "full", "")
			apitest.CreateListedIssues(t, handler, "SEEN", 2)
			to := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
			from := to.Add(-activity.MaxWindow)

			list := activityQuery("SEEN", from, to, "state", activity.StateOpen)
			listed := apitest.DispatchRequest(t, handler, http.MethodGet, list, nil, "bob")
			if listed.Code != http.StatusOK {
				t.Errorf("%s: status=%d body=%s, want 200", list, listed.Code, listed.Body.String())
			} else if rows := apitest.DecodeBody[activity.Page[activity.IssueRow]](t, listed); rows.Total == nil || *rows.Total != 2 {
				t.Errorf("%s answers total %v, want both open issues of SEEN", list, rows.Total)
			}
			if got := reads(); got != 0 {
				t.Errorf("%s sent the store %d statements that name %s, want none", list, got, issueHoursView)
			}

			path := activityQuery("SEEN", from, to, "state", "", "view", "hours")
			response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s, want 200", path, response.Code, response.Body.String())
			}
			if reads() == 0 {
				t.Fatalf("control: %s sent the store no statement that names %s, want its read", path, issueHoursView)
			}
			page := apitest.DecodeBody[activity.Page[activity.IssueRow]](t, response)
			if page.Telemetry.State != activity.TelemetryFailed || page.Hours == nil || page.Hours.Scope.Unknown == nil ||
				page.Hours.Scope.Unknown.Reason != activity.ReasonStoreRefused || page.Hours.Scope.Agents != nil ||
				page.Hours.Scope.Peak != nil || page.Hours.Scope.AgentHours != nil {
				t.Errorf("%s answers telemetry %+v and %s, want failed and every figure of the scope null beside store_refused",
					path, page.Telemetry, response.Body.String())
			}
			if page.Total != nil || page.TotalUnknown == nil || page.TotalUnknown.Reason != activity.ReasonStoreRefused ||
				len(page.Items) != 2 {
				t.Fatalf("%s answers %d rows of total %v beside %+v, want both open issues of SEEN and the total null beside "+
					"store_refused", path, len(page.Items), page.Total, page.TotalUnknown)
			}
			if len(page.Hours.MissingHours) != page.Hours.Count || !page.Hours.MissingHours[0].Equal(page.Hours.FirstHour) {
				t.Errorf("%s names %d of the chart's %d hours in missing_hours, want every hour from %s", path,
					len(page.Hours.MissingHours), page.Hours.Count, page.Hours.FirstHour)
			}
			for _, row := range page.Items {
				if row.Hours == nil || row.Hours.Unknown == nil || row.Hours.Unknown.Reason != activity.ReasonStoreRefused ||
					row.Hours.Agents != nil || row.Hours.Peak != nil || row.Hours.AgentHours != nil {
					t.Errorf("%s answers the row %+v, want each agent figure null beside store_refused", path, row)
				}
			}
		})
	}
}
