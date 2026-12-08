package cijobs

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The reader asks for the indexed container query, newest first, and follows each token to
// older pages. The fake answers that query alone and refuses any other with HTTP 500.
func TestSweepLoggingUsesTheIndexedContainerQueryAndReadsEveryOlderPage(t *testing.T) {
	t.Parallel()
	window := ReadingWindow{From: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)}
	lines := []SweepLogEntry{
		sweepTestLine(window.From.Add(7*time.Minute), "webhook redelivery sweep", 1, 0),
		sweepTestLine(window.From.Add(13*time.Minute), "webhook redelivery sweep failed", 0, 0),
		sweepTestLine(window.From.Add(19*time.Minute), "webhook redelivery sweep resuming after a gap", 0, 0),
		sweepTestLine(window.From.Add(25*time.Minute), "webhook redelivery sweep", 2, 1),
		sweepTestLine(window.To.Add(-time.Minute), "webhook redelivery sweep", 3, 2),
	}
	// Pages hold newest first; the second token returns older entries.
	pages := [][]SweepLogEntry{{lines[4], lines[3]}, {lines[2], lines[1]}, {lines[0]}}
	wantFilter := `resource.type="k8s_container" AND resource.labels.container_name="envoy-dispatch" AND textPayload:"webhook redelivery sweep" AND timestamp>="2026-12-01T00:00:00Z" AND timestamp<"2026-12-08T00:00:00Z"`
	reader := &SweepReader{Sleep: func(context.Context, time.Duration) error { return nil }}
	session := sweepReadSession{reader: reader, tokens: sweepTestTokens(t), result: &SweepReadings{}, options: SweepOptions{Dir: t.TempDir(), Project: "project-example", RelayServices: []string{"relay-example"}, Window: window}}
	calls := 0
	session.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var request struct {
			Resources []string `json:"resourceNames"`
			Filter    string   `json:"filter"`
			Order     string   `json:"orderBy"`
			PageSize  int      `json:"pageSize"`
			Token     string   `json:"pageToken"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatal(err)
		}
		if request.Filter != wantFilter || request.Order != "timestamp desc" || request.PageSize != 1000 || !reflect.DeepEqual(request.Resources, []string{"projects/project-example"}) {
			return &http.Response{StatusCode: 500, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":500,"message":"Internal error encountered.","status":"INTERNAL"}}`))}, nil
		}
		page := map[string]int{"": 0, "older-1": 1, "older-2": 2}[request.Token]
		calls++
		body := map[string]any{"entries": pages[page]}
		if page < 2 {
			body["nextPageToken"] = []string{"older-1", "older-2"}[page]
		}
		b, _ := json.Marshal(body)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(b)))}, nil
	})}
	entries, err := session.logging(t.Context())
	if err != nil || calls != 3 || len(entries) != len(lines) {
		t.Fatalf("read %d entries in %d pages: %v", len(entries), calls, err)
	}
	in := sweepTestInputs()
	in.Window = window
	in.Logs = entries
	got, err := SummarizeSweep(in)
	if err != nil {
		t.Fatal(err)
	}
	in.Logs = lines
	want, err := SummarizeSweep(in)
	if err != nil {
		t.Fatal(err)
	}
	if got.SummarySweeps != 3 || got.FailedSweeps != 1 || got.IgnoredLines != 1 || !reflect.DeepEqual(got.Observations, want.Observations) || *got.ListRequests.Value != *want.ListRequests.Value || *got.MeanGapSeconds != *want.MeanGapSeconds || got.SummaryRequestUpper != want.SummaryRequestUpper {
		t.Fatalf("descending pages changed counts or cadence: got %+v want %+v", got, want)
	}
}
