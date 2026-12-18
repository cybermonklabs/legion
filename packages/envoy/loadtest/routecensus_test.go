package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// runRouteCensusAgainst runs route-census over the 30 days before to against logging, with a mix
// that gives GET /api/v1/issues/{key}/events 1,001 requests a day, and reads back its markdown.
func runRouteCensusAgainst(t *testing.T, logging *fakeLogging, to time.Time) (string, error) {
	t.Helper()
	srv := httptest.NewServer(logging)
	defer srv.Close()
	dir := t.TempDir()
	mix := mixDocument{
		Schema: mixSchema,
		Source: mixSource{From: mixTestFrom, To: mixTestFrom.Add(24 * time.Hour), SHA256: "example-sha256"},
		Routes: []mixRoute{{Method: "GET", Route: "/api/v1/issues/{key}/events", RequestsPerDay: 1001, Basis: mixBasisExact}},
	}
	b, err := json.Marshal(mix)
	if err != nil {
		t.Fatal(err)
	}
	mixPath := filepath.Join(dir, "mix-2026-11-30.json")
	if err := os.WriteFile(mixPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-days", "30", "-out", dir, "-view", mixTestView, "-mix", mixPath, "-to", to.Format(time.RFC3339), "-logging-api", srv.URL}
	runErr := routeCensusCommand(context.Background(), args, cloudsqlTestTokens, loggingPacing{}, time.Now)
	md, err := os.ReadFile(filepath.Join(dir, "ROUTE-CENSUS-"+to.Format(time.DateOnly)+".md"))
	if err != nil {
		t.Fatalf("route-census wrote no ROUTE-CENSUS-%s.md (its error: %v): %v", to.Format(time.DateOnly), runErr, err)
	}
	return string(md), runErr
}

// atDay is the fixture's entry stamped at noon of day.
func atDay(t *testing.T, name string, day time.Time) loggingEntry {
	e := mixFixture(t, name)
	e.Timestamp = day.Add(12 * time.Hour)
	return e
}

// TestRouteCensusReadsBothForms: the census finds a route called by a request line of either form,
// and the days it held by either form; the server's JSON line of another message is no call and
// holds no day.
func TestRouteCensusReadsBothForms(t *testing.T) {
	to := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	day := func(d int) time.Time { return time.Date(2026, 11, d, 0, 0, 0, 0, time.UTC) }
	logging := &fakeLogging{entries: []loggingEntry{
		atDay(t, "json/envelope-dispatch-rate-reading", day(27)),
		atDay(t, "json/key-hole", day(28)),
		atDay(t, "json/question-map", day(29)),
		atDay(t, "issue-read", day(30)),
	}}
	md, err := runRouteCensusAgainst(t, logging, to)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"The request log held request lines on 3 of the 30 days: 2026-11-28 to 2026-11-30.",
		"| GET | `/api/v1/issues/{key}/events` | events | read | yes | 1001 | exact |",
		"| GET | `/api/v1/references/questions` | question-map | read | yes |",
		"| GET | `/api/v1/issues/{key}` | issue-read | read | yes |",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("the census does not say %q:\n%s", want, md[:min(len(md), 2000)])
		}
	}
}

func TestRouteCensusNamesARouteWithNoCall(t *testing.T) {
	to := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	// key-hole.json is a GET /api/v1/issues/{key}/events and question-map.json a GET
	// /api/v1/references/questions; no line of GET /api/v1/issues/{key}/references is held.
	logging := &fakeLogging{entries: []loggingEntry{
		atDay(t, "key-hole", time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)),
		atDay(t, "question-map", time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)),
	}}
	md, err := runRouteCensusAgainst(t, logging, to)
	if err != nil {
		t.Fatal(err)
	}
	head, table, ok := strings.Cut(md, "## Every workload route")
	_, noCall, ok2 := strings.Cut(head, "## Routes with no call")
	if !ok || !ok2 {
		t.Fatalf("the census has no list of routes with no call or no table:\n%s", md)
	}
	for _, route := range []string{"GET /api/v1/issues/{key}/references", "GET /api/v2/issues/{key}/events", "POST /api/v1/issues/{key}/comments"} {
		if !strings.Contains(noCall, "- `"+route+"` (") {
			t.Errorf("the census does not list %s, which had no call, among the routes with no call", route)
		}
	}
	for _, route := range []string{"GET /api/v1/issues/{key}/events", "GET /api/v1/references/questions"} {
		if strings.Contains(noCall, "- `"+route+"` (") {
			t.Errorf("the census lists %s, which had a call, among the routes with no call", route)
		}
	}
	if !strings.Contains(table, "| GET | `/api/v1/issues/{key}/events` | events | read | yes | 1001 | exact |") {
		t.Errorf("the census's row of GET /api/v1/issues/{key}/events does not say it was called with the mix's 1,001 a day:\n%s", table)
	}
	if !strings.Contains(table, "| GET | `/api/v1/issues/{key}/references` | references | read | no | 0 |  |") {
		t.Errorf("the census's row of GET /api/v1/issues/{key}/references does not say it had no call")
	}
}

func TestRouteCensusNamesTheDaysItCovered(t *testing.T) {
	to := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	day := func(d int) time.Time { return time.Date(2026, 11, d, 0, 0, 0, 0, time.UTC) }
	// Lines on 2026-11-26, -27, -28 and -30; none on -29 or before -26.
	logging := &fakeLogging{entries: []loggingEntry{
		atDay(t, "key-hole", day(26)), atDay(t, "issue-read", day(27)),
		atDay(t, "search", day(28)), atDay(t, "write-post", day(30)),
	}}
	md, err := runRouteCensusAgainst(t, logging, to)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"# Route census of 2026-11-01 to 2026-11-30",
		"The request log held request lines on 4 of the 30 days: 2026-11-26 to 2026-11-28, 2026-11-30.",
		"It held no line of 26 days: 2026-11-01 to 2026-11-25, 2026-11-29.",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("the census does not say %q:\n%s", want, md[:min(len(md), 1500)])
		}
	}
}
