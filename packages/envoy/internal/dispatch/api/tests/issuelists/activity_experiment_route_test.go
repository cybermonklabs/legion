//go:build testhooks

package issuelists_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func experimentQuery(project string, from, to time.Time, more ...string) string {
	query := url.Values{"project": {project}, "by": {"experiment"},
		"from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}}
	for index := 0; index+1 < len(more); index += 2 {
		query.Add(more[index], more[index+1])
	}
	return "/api/v2/activity?" + query.Encode()
}

// TestTheExperimentReaderAnswersThroughTheRoute turns by=experiment on with no telemetry reader: the
// list names each experiment label of the project once, with its issues, and a row's numbers hold
// Dispatch's merges beside store figures that are null with the reason not_configured.
func TestTheExperimentReaderAnswersThroughTheRoute(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{ActivityExperiments: true})
	keys := apitest.CreateListedIssues(t, handler, "SEEN", 3)
	for _, tie := range []struct {
		key    string
		labels []string
	}{{keys[0], []string{"experiment:alpha-01", "other"}}, {keys[1], []string{"experiment:alpha-01"}}, {keys[2], []string{"experiment:beta-01", "experiment:Bad"}}} {
		if _, err := database.Pool.Exec(context.Background(), `update issues set labels = $2 where key = $1`, tie.key, tie.labels); err != nil {
			t.Fatal(err)
		}
	}
	to := time.Now().UTC().Truncate(time.Second)
	from := to.Add(-4 * time.Hour)

	path := experimentQuery("SEEN", from, to)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s, want 200", path, response.Code, response.Body.String())
	}
	list := apitest.DecodeBody[activity.Page[activity.IssueRow]](t, response)
	if len(list.Items) != 2 || list.Items[0].Experiment == nil || list.Items[0].Experiment.Issues != 2 ||
		list.Items[1].Key != "experiment:beta-01" || list.Experiment == nil || list.Experiment.Comparison != nil {
		t.Errorf("%s answers %s, want alpha-01 with 2 issues and beta-01, and no comparison", path, response.Body.String())
	}

	path = experimentQuery("SEEN", from, to, "label", "experiment:alpha-01", "include", "numbers")
	response = apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s, want 200", path, response.Code, response.Body.String())
	}
	one := apitest.DecodeBody[activity.Page[activity.IssueRow]](t, response)
	if len(one.Items) != 1 || one.Items[0].Experiment.Numbers == nil || one.Telemetry.State != activity.TelemetryNotConfigured {
		t.Fatalf("%s answers %s, want one row with numbers and telemetry not_configured", path, response.Body.String())
	}
	if n := one.Items[0].Experiment.Numbers; n.Sessions != nil || n.SessionsUnknown == nil || n.SessionsUnknown.Reason != activity.ReasonNotConfigured ||
		n.Delivered.MergedPulls != nil || n.Delivered.MergedPullsUnknown == nil || n.Delivered.MergedPullsUnknown.Reason != "not_read" {
		t.Errorf("%s answers the numbers %s, want sessions null beside not_configured and merges null beside not_read", path, response.Body.String())
	}

	middle := from.Add(2 * time.Hour).Format(time.RFC3339)
	for _, row := range []struct {
		name, path   string
		status       int
		code, member string
	}{
		{"a label no issue carries", experimentQuery("SEEN", from, to, "label", "experiment:gamma-01"), http.StatusNotFound, "NOT_FOUND", ""},
		{"a label that is no experiment label", experimentQuery("SEEN", from, to, "label", "alpha-01"), http.StatusBadRequest, "INVALID_INPUT", "label"},
		{"three labels", experimentQuery("SEEN", from, to, "label", "experiment:a1", "label", "experiment:a2", "label", "experiment:a3"),
			http.StatusBadRequest, "INVALID_INPUT", "label"},
		{"one label twice", experimentQuery("SEEN", from, to, "label", "experiment:alpha-01", "label", "experiment:alpha-01"),
			http.StatusBadRequest, "INVALID_INPUT", "label"},
		{"numbers with no label", experimentQuery("SEEN", from, to, "include", "numbers"), http.StatusBadRequest, "INVALID_INPUT", "include"},
		{"an include that is no part", experimentQuery("SEEN", from, to, "label", "experiment:alpha-01", "include", "hours"),
			http.StatusBadRequest, "INVALID_QUERY", "include"},
		{"the sessions, which no reader serves", experimentQuery("SEEN", from, to, "label", "experiment:alpha-01", "include", "sessions"),
			http.StatusNotFound, "NOT_FOUND", ""},
		{"change_at off the middle", experimentQuery("SEEN", from, to, "label", "experiment:alpha-01", "include", "numbers",
			"change_at", from.Add(time.Hour).Format(time.RFC3339)), http.StatusBadRequest, "INVALID_INPUT", "change_at"},
		{"change_at beside two labels", experimentQuery("SEEN", from, to, "label", "experiment:alpha-01", "label", "experiment:beta-01",
			"include", "numbers", "change_at", middle), http.StatusBadRequest, "INVALID_INPUT", "change_at"},
		{"a label with by=issue", strings.Replace(experimentQuery("SEEN", from, to, "label", "experiment:alpha-01"), "by=experiment", "by=issue", 1),
			http.StatusBadRequest, "INVALID_INPUT", "label"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, row.path, nil, "alice")
		if response.Code != row.status {
			t.Errorf("%s: status=%d body=%s, want %d %s", row.name, response.Code, response.Body.String(), row.status, row.code)
			continue
		}
		body := apitest.DecodeBody[activityRefusal](t, response)
		if body.Code != row.code || (row.member != "" && !strings.HasPrefix(body.Error, row.member+" ") && !strings.HasPrefix(body.Error, row.member+"=")) {
			t.Errorf("%s: refusal %+v, want %s naming %q", row.name, body, row.code, row.member)
		}
	}
	path = experimentQuery("SEEN", from, to, "label", "experiment:alpha-01", "include", "numbers", "change_at", middle)
	if response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"); response.Code != http.StatusOK {
		t.Errorf("%s: status=%d body=%s, want 200", path, response.Code, response.Body.String())
	} else if page := apitest.DecodeBody[activity.Page[activity.IssueRow]](t, response); page.Experiment.Comparison == nil ||
		page.Experiment.Comparison.Form != "before_after" {
		t.Errorf("%s answers %s, want a before_after comparison", path, response.Body.String())
	}
}
