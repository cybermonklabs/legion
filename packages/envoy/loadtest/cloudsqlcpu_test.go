package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

const (
	cloudsqlTestProject  = "example-project"
	cloudsqlTestInstance = "dispatch-example"
	cloudsqlTestToken    = "ya29.test-token"
)

var (
	cgWinStart = time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	cgWinEnd   = cgWinStart.Add(10 * time.Minute)
)

func cloudsqlTestTokens(context.Context) (oauth2.TokenSource, error) {
	return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: cloudsqlTestToken, TokenType: "Bearer"}), nil
}

func cloudsqlSeriesAnswer(metric string, int64Value bool, nextPageToken string, points ...cloudsqlPoint) string {
	var b strings.Builder
	fmt.Fprintf(&b, `{"timeSeries":[{"metric":{"type":%q,"labels":{}},`, metric)
	fmt.Fprintf(&b, `"resource":{"type":"cloudsql_database","labels":{"database_id":%q,"project_id":%q,"region":"us-central1"}},`,
		cloudsqlDatabaseID(cloudsqlTestProject, cloudsqlTestInstance), cloudsqlTestProject)
	kind := `"metricKind":"GAUGE","valueType":"DOUBLE","points":[`
	if int64Value {
		kind = `"metricKind":"GAUGE","valueType":"INT64","points":[`
	}
	b.WriteString(kind)
	for i, p := range points {
		if i > 0 {
			b.WriteString(",")
		}
		value := fmt.Sprintf(`{"doubleValue":%g}`, p.Value)
		if int64Value {
			value = fmt.Sprintf(`{"int64Value":"%d"}`, int64(p.Value))
		}
		fmt.Fprintf(&b, `{"interval":{"startTime":%q,"endTime":%q},"value":%s}`,
			p.At.Add(-cloudsqlAlignment).Format(time.RFC3339), p.At.Format(time.RFC3339), value)
	}
	b.WriteString(`]}],"unit":"10^2.%"`)
	if nextPageToken != "" {
		fmt.Fprintf(&b, `,"nextPageToken":%q`, nextPageToken)
	}
	b.WriteString("}")
	return b.String()
}

var (
	cloudsqlTestMemory = []cloudsqlPoint{
		{At: cgWinStart.Add(time.Minute), Value: 20 << 30},
		{At: cgWinStart.Add(2 * time.Minute), Value: 24 << 30},
	}
	cloudsqlTestQuota = []cloudsqlPoint{{At: cgWinStart.Add(time.Minute), Value: 60 << 30}}
)

func cloudsqlMetricOf(r *http.Request) string {
	_, rest, ok := strings.Cut(r.URL.Query().Get("filter"), `metric.type="`)
	if !ok {
		return ""
	}
	metric, _, _ := strings.Cut(rest, `"`)
	return metric
}

func cloudsqlMemoryAnswer(r *http.Request) (string, bool) {
	switch cloudsqlMetricOf(r) {
	case cloudsqlMemoryMetric:
		return cloudsqlSeriesAnswer(cloudsqlMemoryMetric, true, "", cloudsqlTestMemory...), true
	case cloudsqlMemoryQuotaMetric:
		return cloudsqlSeriesAnswer(cloudsqlMemoryQuotaMetric, true, "", cloudsqlTestQuota...), true
	}
	return "", false
}

func cloudsqlStepDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	meta, err := json.Marshal(metaFile{Step: "cloudsql", WindowStart: cgWinStart, WindowEnd: cgWinEnd})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runCloudSQLCPUAgainst(t *testing.T, api string, extra ...string) (string, cloudsqlCPUFile, error) {
	t.Helper()
	dir := cloudsqlStepDir(t)
	args := append([]string{
		"-step", dir, "-project", cloudsqlTestProject, "-instance", cloudsqlTestInstance, "-api", api, "-vcpus", "16",
	}, extra...)
	err := cloudSQLCPUCommand(args, cloudsqlTestTokens)
	out := filepath.Join(dir, "cloudsql-cpu.json")
	var f cloudsqlCPUFile
	if b, readErr := os.ReadFile(out); readErr == nil {
		if err := json.Unmarshal(b, &f); err != nil {
			t.Fatalf("cloudsql-cpu.json is not JSON: %v: %s", err, b)
		}
	}
	return out, f, err
}

func TestCloudSQLCPURefusesAnIdentityWithNoToken(t *testing.T) {
	t.Parallel()
	var read atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { read.Store(true) }))
	t.Cleanup(srv.Close)
	for name, tokens := range map[string]oauth2.TokenSource{
		"a source that fails": failingTokenSource{errors.New("no service account")},
		"an empty token":      oauth2.StaticTokenSource(&oauth2.Token{}),
	} {
		err := cloudSQLCPUCommand([]string{
			"-step", cloudsqlStepDir(t), "-project", cloudsqlTestProject, "-instance", cloudsqlTestInstance, "-api", srv.URL,
		}, func(context.Context) (oauth2.TokenSource, error) { return tokens, nil })
		if err == nil || !strings.Contains(err.Error(), "no access token") {
			t.Errorf("%s: want a refusal naming the missing access token, got %v", name, err)
		}
	}
	if read.Load() {
		t.Error("the command read Cloud Monitoring with no access token")
	}
}

type failingTokenSource struct{ err error }

func (s failingTokenSource) Token() (*oauth2.Token, error) { return nil, s.err }

//nolint:paralleltest // it sends on http.DefaultTransport (shortClient in sample.go), whose idle connections another test's httptest.Server.Close closes.
func TestCloudSQLCPUGivesTheP95OfMinuteMeansAndTheHighestMinute(t *testing.T) {
	raw, err := os.ReadFile("testdata/cloudsql-cpu-60s.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		TimeSeries []struct {
			Points []struct {
				Value struct {
					DoubleValue float64 `json:"doubleValue"`
				} `json:"value"`
			} `json:"points"`
		} `json:"timeSeries"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.TimeSeries) != 1 {
		t.Fatalf("the fixture holds %d series, want one instance's", len(fixture.TimeSeries))
	}
	var values []float64
	for _, p := range fixture.TimeSeries[0].Points {
		values = append(values, p.Value.DoubleValue)
	}
	if len(values) != 60 {
		t.Fatalf("the fixture holds %d points, want 60 minute means", len(values))
	}
	slices.Sort(values)
	wantMax := values[len(values)-1]
	wantP95 := values[57-1]

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, ok := cloudsqlMemoryAnswer(r); ok {
			_, _ = fmt.Fprint(w, body)
			return
		}
		_, _ = w.Write(raw)
	}))
	t.Cleanup(srv.Close)
	_, f, err := runCloudSQLCPUAgainst(t, srv.URL)
	if err != nil {
		t.Fatalf("cloudsql-cpu: %v", err)
	}
	if f.Samples != 60 {
		t.Fatalf("the file holds %d samples, want 60", f.Samples)
	}
	if math.Abs(f.UtilizationP95-wantP95) > 1e-12 {
		t.Errorf("utilization_p95_1m is %g, want %g (the 57th of the 60 sorted minute means)", f.UtilizationP95, wantP95)
	}
	if math.Abs(f.UtilizationMax-wantMax) > 1e-12 {
		t.Errorf("utilization_max is %g, want %g (the highest minute)", f.UtilizationMax, wantMax)
	}
}
