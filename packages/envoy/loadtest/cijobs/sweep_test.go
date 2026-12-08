package cijobs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func sweepTestWindow() ReadingWindow {
	from := time.Date(2026, 12, 7, 21, 0, 0, 0, time.UTC)
	return ReadingWindow{From: from, To: from.Add(time.Hour)}
}

// sweepTestTokens is a token source whose access token is the test's name: the fake Google APIs of
// these tests take any token.
func sweepTestTokens(t *testing.T) oauth2.TokenSource {
	return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: t.Name()})
}
func sweepTestLine(at time.Time, message string, lower, ambiguous int) SweepLogEntry {
	since := at.Add(-66 * time.Minute)
	return SweepLogEntry{Timestamp: at, TextPayload: fmt.Sprintf("time=%s level=INFO msg=%q since=%s redelivered=%d request_refused=0 rate_limited=%d expired=0 deliveries=9999", at.Format(time.RFC3339), message, since.Format(time.RFC3339), lower, ambiguous)}
}
func sweepTestInputs() SweepInputs {
	w := sweepTestWindow()
	return SweepInputs{Window: w, Logs: []SweepLogEntry{sweepTestLine(w.From.Add(time.Minute), "webhook redelivery sweep", 2, 3), sweepTestLine(w.From.Add(6*time.Minute), "webhook redelivery sweep", 4, 1)}, StartSequences: map[string]float64{"server-0": 10, "server-1": 10, "server-2": 10}, EndSequences: map[string]float64{"server-0": 110, "server-1": 110, "server-2": 110}, RelayDeliveries: 100, RelayPoints: 1, Sources: []string{"raw-1.json"}, Command: "ci-jobs sweep-readings -from <from> -to <to> -project <project> -relay-service <service>"}
}
func TestTheSweepModelFollowsTheSweepsCode(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		failed           int
		summaries        bool
		want, failedWant *float64
		busiest, share   *float64
		complete         bool
	}{
		{"summaries alone", 0, true, new(float64(10)), new(float64(0)), new(float64(5)), new(float64(0)), true},
		{"each failed sweep counts the sweep's cap though the busiest summary sent 5", 2, true, new(float64(610)), new(float64(600)), new(float64(5)), new(100 * 600.0 / 610), true},
		{"a window of failed sweeps alone is modelled from the cap", 2, false, new(float64(600)), new(float64(600)), nil, new(float64(100)), false},
		{"empty source is not zero", 0, false, nil, nil, nil, nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			in := sweepTestInputs()
			if !row.summaries {
				in.Logs = nil
			}
			for i := range row.failed {
				in.Logs = append(in.Logs, sweepTestLine(in.Window.From.Add(time.Duration(i+2)*time.Minute), "webhook redelivery sweep failed", 500, 500))
			}
			in.Logs = append(in.Logs, sweepTestLine(in.Window.From.Add(3*time.Minute), "webhook redelivery sweep resuming after a gap", 900, 900))
			r, err := SummarizeSweep(in)
			if err != nil {
				t.Fatal(err)
			}
			if r.FailedSweeps != row.failed || r.SweepRequestCap != 300 || !reflect.DeepEqual(r.RedeliveryRequests.Value, row.want) || !reflect.DeepEqual(r.FailedRequests.Value, row.failedWant) {
				t.Fatalf("sweep counts/model %+v", r)
			}
			if !reflect.DeepEqual(r.BusiestSummaryRequestUpper, row.busiest) || !reflect.DeepEqual(r.FailedModelSharePercent, row.share) || r.Complete != row.complete {
				t.Fatalf("busiest summary %v, model share %v, complete %t: %+v", r.BusiestSummaryRequestUpper, r.FailedModelSharePercent, r.Complete, r.Causes)
			}
			if row.want == nil {
				if r.ListRequests.Value != nil || !slices.ContainsFunc(r.Causes, func(c string) bool { return strings.Contains(c, "no sweep line") }) {
					t.Fatalf("empty source counted as zero: %+v", r)
				}
				return
			}
			if slices.ContainsFunc(r.Causes, func(c string) bool { return strings.Contains(c, "redelivery") }) {
				t.Fatalf("a modelled request axis is still named unknown: %v", r.Causes)
			}
			basis := r.FailedRequests.Basis
			for _, text := range []string{"Sweeper.MaxRequests", "defaultRequests = 300", "packages/envoy/internal/dispatch/redeliver/sweep.go", "only in sweep_test.go", fmt.Sprintf("Failed sweeps=%d", row.failed)} {
				if r.FailedRequests.Mark != "MODEL" || !strings.Contains(basis, text) {
					t.Fatalf("failed-sweep basis lacks %q: %s", text, basis)
				}
			}
			if row.summaries {
				if r.SummarySweeps != 2 || r.SummaryRequestLower != 6 || r.SummaryRequestUpper != 10 || !strings.Contains(basis, "busiest summary sweep's upper end was 5 requests") {
					t.Fatalf("wrong range or busiest-sweep observation %+v", r)
				}
				if r.ListRequests.Mark != "MODEL" || r.ListRequests.Value == nil || *r.ListRequests.Value == 0 {
					t.Fatalf("missing list model %+v", r.ListRequests)
				}
			} else if r.SummarySweeps != 0 || r.ListRequests.Value != nil || !slices.ContainsFunc(r.Causes, func(c string) bool { return strings.Contains(c, "listing horizon") }) {
				t.Fatalf("a list model without an observed summary horizon: %+v", r)
			}
		})
	}
	t.Run("a zero summary bound still counts each failed sweep at the cap, never zero by omission", func(t *testing.T) {
		in := sweepTestInputs()
		for i := range in.Logs {
			in.Logs[i] = sweepTestLine(in.Logs[i].Timestamp, "webhook redelivery sweep", 0, 0)
		}
		in.Logs = append(in.Logs, sweepTestLine(in.Window.From.Add(2*time.Minute), "webhook redelivery sweep failed", 0, 0))
		r, err := SummarizeSweep(in)
		if err != nil || !r.Complete || r.FailedRequests.Value == nil || *r.FailedRequests.Value != 300 || *r.RedeliveryRequests.Value != 300 || r.FailedRequests.Mark != "MODEL" || *r.BusiestSummaryRequestUpper != 0 || *r.FailedModelSharePercent != 100 || !strings.Contains(r.FailedRequests.Basis, "Failed sweeps=1") {
			t.Fatalf("zero-bound failure model lost its evidence: %+v %v", r, err)
		}
	})
	t.Run("missing source timestamp is refused", func(t *testing.T) {
		in := sweepTestInputs()
		in.Logs[0].Timestamp = time.Time{}
		if _, err := SummarizeSweep(in); err == nil {
			t.Fatal("missing source timestamp was silently dropped")
		}
	})
	t.Run("one GUID can be requested in later sweeps", func(t *testing.T) {
		in := sweepTestInputs()
		in.Logs[0].TextPayload += " guid=same attempt_id=1"
		in.Logs[1].TextPayload += " guid=same attempt_id=1"
		r, e := SummarizeSweep(in)
		if e != nil || *r.RedeliveryRequests.Value != 10 {
			t.Fatalf("deduplicated legitimate later request %+v %v", r, e)
		}
	})
	t.Run("first and gap lookbacks remain visible", func(t *testing.T) {
		in := sweepTestInputs()
		in.Logs[0].TextPayload = strings.Replace(in.Logs[0].TextPayload, in.Logs[0].Timestamp.Add(-66*time.Minute).Format(time.RFC3339), in.Logs[0].Timestamp.Add(-72*time.Hour).Format(time.RFC3339), 1)
		r, e := SummarizeSweep(in)
		if e != nil || r.Observations[0].LookbackSeconds != 72*3600 || !strings.Contains(r.ListRequests.Basis, "100") {
			t.Fatalf("lost first lookback %+v %v", r, e)
		}
	})
	t.Run("strict logfmt rejects malformed summary", func(t *testing.T) {
		in := sweepTestInputs()
		in.Logs[0].TextPayload += " broken"
		if _, e := SummarizeSweep(in); e == nil {
			t.Fatal("malformed summary accepted")
		}
	})
	t.Run("list requests use the measured gap rather than window count density", func(t *testing.T) {
		r, err := SummarizeSweep(sweepTestInputs())
		// 66 minutes / 5 minutes = 13.2 listing passes per delivery, plus two first pages.
		if err != nil || r.ListRequests.Value == nil || *r.ListRequests.Value != 15.2 {
			t.Fatalf("cadence-based list model: %+v %v", r.ListRequests, err)
		}
	})
	t.Run("refused rate-limited and expired outcomes retain both bounds", func(t *testing.T) {
		in := sweepTestInputs()
		in.Logs[0].TextPayload = strings.Replace(in.Logs[0].TextPayload, "request_refused=0", "request_refused=3", 1)
		in.Logs[0].TextPayload = strings.Replace(in.Logs[0].TextPayload, "expired=0", "expired=5", 1)
		r, err := SummarizeSweep(in)
		if err != nil || r.SummaryRequestLower != 9 || r.SummaryRequestUpper != 18 {
			t.Fatalf("request outcome range: %+v %v", r, err)
		}
	})
}
func TestTheFailureShareIsTheSweepsRequestsOverTheRelaysDeliveries(t *testing.T) {
	t.Parallel()
	in := sweepTestInputs()
	in.RelayDeliveries = 1000
	in.Logs = append(in.Logs, sweepTestLine(in.Window.From.Add(2*time.Minute), "webhook redelivery sweep failed", 0, 0))
	r, e := SummarizeSweep(in)
	// The two summaries' upper ends (10) plus one failed sweep at the 300-request cap, over 1,000 deliveries.
	if e != nil || r.FailureShare.Value == nil || *r.FailureShare.Value != 0.31 {
		t.Fatalf("failure share %+v %v", r, e)
	}
	for _, points := range []int{0, 1} {
		in.RelayDeliveries = 0
		in.RelayPoints = points
		r, e = SummarizeSweep(in)
		if e != nil || r.Complete || r.FailureShare.Value != nil {
			t.Fatalf("zero denominator/empty source became zero %+v %v", r, e)
		}
	}
}
func TestTheSummaryMarksTheUpperEndOfTheRedeliveryRequestsAsTheProfilesAxis(t *testing.T) {
	t.Parallel()
	r, e := SummarizeSweep(sweepTestInputs())
	if e != nil {
		t.Fatal(e)
	}
	if r.ProfileRedeliveryBasis != ProfileRedeliveryBasis || !strings.Contains(ProfileRedeliveryBasis, "cap") || *r.RedeliveryRequests.Value != r.SummaryRequestUpper {
		t.Fatalf("wrong profile basis %+v", r)
	}
	for _, v := range []ReadingValue{r.RedeliveryRequests, r.ListRequests, r.Writes, r.FailureShare, r.RelayDeliveries, r.FailedRequests} {
		if v.Mark == "" || v.Source == "" || v.Command == "" || !v.Window.From.Equal(r.Window.From) || v.Basis == "" {
			t.Fatalf("missing provenance %+v", v)
		}
	}
}
func TestTheSweepWritesAreReadFromThePrometheusAnswer(t *testing.T) {
	t.Parallel()
	end, err := prometheusSequences(fixture(t, "prometheus-sweep-writes.json"))
	if err != nil {
		t.Fatal(err)
	}
	in := sweepTestInputs()
	in.EndSequences = end
	in.StartSequences = map[string]float64{"server-0": 190127, "server-1": 190127, "server-2": 190127}
	r, err := SummarizeSweep(in)
	if err != nil || *r.Writes.Value != 42747 || len(r.Sequences) != 3 {
		t.Fatalf("summed stream replicas %+v %v", r, err)
	}
	for _, body := range []string{
		`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"pod":"server-0","leader":"old"},"value":[1,"110"]},{"metric":{"pod":"server-0","leader":"new"},"value":[1,"120"]}]}}`,
		`{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"pod":"server-0"},"values":[[1,"110"],[2,"120"]]},{"metric":{"pod":"server-0"},"values":[[1,"100"]]}]}}`,
	} {
		got, err := prometheusSequences([]byte(body))
		if err != nil || got["server-0"] != 120 {
			t.Fatalf("max by pod: %v %v", got, err)
		}
	}
	for _, body := range []string{`{"status":"error","error":"refused"}`, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"pod":"server-0"},"value":[1,"NaN"]}]}}`} {
		if _, err := prometheusSequences([]byte(body)); err == nil {
			t.Fatalf("invalid answer accepted %s", body)
		}
	}
	for _, kind := range []string{"empty", "reset", "missing replica"} {
		in := sweepTestInputs()
		switch kind {
		case "empty":
			in.EndSequences = nil
		case "reset":
			in.EndSequences["server-0"] = 1
		case "missing replica":
			delete(in.EndSequences, "server-0")
		}
		r, e := SummarizeSweep(in)
		if e != nil || r.Complete || r.Writes.Value != nil {
			t.Fatalf("%s: %+v %v", kind, r, e)
		}
	}
}
func TestSweepReadingsPagesEverySourceAndSavesRawEvidence(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	calls := map[string]int{}
	token := "secret-only-in-headers"
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "Bearer "+token {
			t.Fatal("missing authorized header")
		}
		key := req.URL.Path
		calls[key]++
		body := ""
		switch {
		case strings.HasSuffix(key, "/entries:list"):
			var request struct {
				PageToken string `json:"pageToken"`
				Filter    string `json:"filter"`
			}
			if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(request.Filter, "textPayload:") {
				t.Fatalf("not reading slog text: %s", request.Filter)
			}
			entry := sweepTestLine(sweepTestWindow().From.Add(time.Minute), "webhook redelivery sweep", 2, 3)
			entry.Resource.Labels = map[string]string{"pod_name": "server-0"}
			if calls[key] == 1 {
				body = `{"entries":[],"nextPageToken":"page-2"}`
			} else if calls[key] == 2 {
				if request.PageToken != "page-2" {
					t.Fatal("lost Logging token")
				}
				b, _ := json.Marshal(entry)
				body = `{"entries":[` + string(b) + `],"nextPageToken":"page-3"}`
			} else {
				b, _ := json.Marshal(entry)
				next := sweepTestLine(sweepTestWindow().From.Add(6*time.Minute), "webhook redelivery sweep", 4, 1)
				b2, _ := json.Marshal(next)
				body = `{"entries":[` + string(b) + `,` + string(b2) + `]}`
			}
		case strings.HasSuffix(key, "/timeSeries"):
			if req.URL.Query().Get("filter") != `metric.type="run.googleapis.com/request_count" AND (resource.labels.service_name="relay-example")` {
				t.Fatalf("wrong relay filter %s", req.URL.Query().Get("filter"))
			}
			if calls[key] == 1 {
				body = `{"timeSeries":[{"points":[{"interval":{"startTime":"2026-12-07T21:00:00Z","endTime":"2026-12-07T21:01:00Z"},"value":{"int64Value":"60"}}]}],"nextPageToken":"page-2"}`
			} else {
				if req.URL.Query().Get("pageToken") != "page-2" {
					t.Fatal("lost Monitoring token")
				}
				body = `{"timeSeries":[{"points":[{"interval":{"startTime":"2026-12-07T21:01:00Z","endTime":"2026-12-07T21:02:00Z"},"value":{"doubleValue":40}}]}]}`
			}
		case strings.HasSuffix(key, "/query"):
			if !strings.HasPrefix(req.URL.Query().Get("query"), "max by (pod)") {
				t.Fatal("replica sequence not grouped")
			}
			value := 10
			if calls[key] == 2 {
				value = 110
			}
			body = fmt.Sprintf(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"pod":"server-0"},"value":[1,%q]}]}}`, fmt.Sprint(value))
		default:
			t.Fatalf("unexpected read %s", req.URL)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	r, err := (&SweepReader{Client: client, TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token})}).Read(t.Context(), SweepOptions{Dir: dir, Project: "project-example", RelayServices: []string{"relay-example"}, Window: sweepTestWindow()})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Complete || r.SummarySweeps != 2 || r.DuplicateLines != 1 || len(r.Evidence) != 7 || *r.RelayDeliveries.Value != 100 {
		t.Fatalf("paged reading %+v", r)
	}
	for _, e := range r.Evidence {
		b, err := os.ReadFile(filepath.Join(dir, e.Name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), token) {
			t.Fatal("credential saved in raw record")
		}
		if size, hash, err := partDigest(filepath.Join(dir, e.Name)); err != nil || hash != e.SHA256 || size != e.Size {
			t.Fatalf("wrong raw hash %+v %v", e, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "sweep-readings.json")); err != nil {
		t.Fatal(err)
	}
}
func TestSweepReaderRetriesAndPreservesRefusalsWithoutCredentials(t *testing.T) {
	t.Parallel()
	for _, status := range []int{403, 429, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			calls := 0
			dir := t.TempDir()
			token := "never-save-this-token"
			reader := SweepReader{TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token}), Sleep: func(context.Context, time.Duration) error { return nil }, Client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":"` + token + `"}`))}, nil
			})}}
			r, err := reader.Read(t.Context(), SweepOptions{Dir: dir, Project: "project-example", RelayServices: []string{"relay-example"}, Window: sweepTestWindow()})
			want := 1
			if status != 403 {
				want = 4
			}
			if err == nil || calls != want || len(r.Evidence) != want {
				t.Fatalf("status=%d calls=%d evidence=%d err=%v", status, calls, len(r.Evidence), err)
			}
			if strings.Contains(err.Error(), token) {
				t.Fatal("credential in refusal")
			}
			for _, e := range r.Evidence {
				b, err := os.ReadFile(filepath.Join(dir, e.Name))
				if err != nil || strings.Contains(string(b), token) {
					t.Fatalf("credential/raw failure %v", err)
				}
			}
		})
	}
}
func TestEveryCIPercentileUsesNearestRank(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		values []int64
		p      int
		want   int64
	}{
		{nil, 50, 0}, {[]int64{7}, 99, 7}, {[]int64{1, 2, 3, 4}, 50, 2}, {[]int64{1, 2, 3, 4}, 99, 4}, {[]int64{1, 2, 3}, 50, 2},
	} {
		if got := NearestRank(row.values, row.p); got != row.want {
			t.Fatalf("NearestRank(%v,%d)=%d want %d", row.values, row.p, got, row.want)
		}
	}
}

func TestSweepReaderDoesNotReplaceExistingEvidence(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "sweep-readings.json")
	if err := os.WriteFile(path, []byte(`{"existing":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	reader := SweepReader{TokenSource: sweepTestTokens(t), Client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("a read was attempted before refusing the existing evidence directory")
		return nil, context.Canceled
	})}}
	_, err := reader.Read(t.Context(), SweepOptions{Dir: dir, Project: "project-example", RelayServices: []string{"relay-example"}, Window: sweepTestWindow()})
	if err == nil {
		t.Fatal("existing evidence was replaced")
	}
	got, readErr := os.ReadFile(path)
	if readErr != nil || string(got) != `{"existing":true}` {
		t.Fatalf("existing manifest changed: %s %v", got, readErr)
	}
}

func TestSweepReadersConsumeCapturedAnswerShapes(t *testing.T) {
	t.Parallel()
	var entries []SweepLogEntry
	for _, name := range []string{"sweep-summary.log", "sweep-failed.log", "sweep-resuming.log"} {
		var page []SweepLogEntry
		if err := json.Unmarshal(fixture(t, name), &page); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, page...)
	}
	in := sweepTestInputs()
	in.Window = ReadingWindow{From: time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)}
	in.Logs = entries
	result, err := SummarizeSweep(in)
	if err != nil || result.SummarySweeps != 5 || result.FailedSweeps != 1 || result.IgnoredLines != 1 {
		t.Fatalf("captured slog messages: %+v %v", result, err)
	}
	sequences, err := prometheusSequences(fixture(t, "prometheus-sweep-writes-series.json"))
	if err != nil || len(sequences) != 3 {
		t.Fatalf("captured leadership-split matrix: %+v %v", sequences, err)
	}
	raw := fixture(t, "relay-request-count.json")
	dir := t.TempDir()
	reader := SweepReader{Client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
	})}}
	session := sweepReadSession{reader: &reader, client: reader.Client, tokens: sweepTestTokens(t), result: &SweepReadings{}, options: SweepOptions{Dir: dir, Project: "project-example", RelayServices: []string{"relay-example"}, Window: sweepTestWindow()}}
	total, points, err := session.monitoring(t.Context())
	if err != nil || total != 83732 || points == 0 {
		t.Fatalf("captured relay points=%d total=%g: %v", points, total, err)
	}
}
