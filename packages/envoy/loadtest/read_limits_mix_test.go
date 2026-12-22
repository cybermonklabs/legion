package main

import (
	"bytes"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestTheReadLimitsMixDrivesEveryReadLimitsRoute(t *testing.T) {
	t.Parallel()
	// The GET rows of the baseline day's mix (2026-11-30), with
	// the census's three absent rows. Count trees from caller_kind=user, not from
	// whether the route needs a person credential in order to answer.
	inventory := map[string]struct {
		daily, user float64
		queries     []string
	}{
		"GET /api/v1/artifacts/{id}/asks":        {3630, 60, []string{""}},
		"GET /api/v1/artifacts/{id}/subscribers": {14, 14, []string{""}},
		"GET /api/v1/asks/open":                  {21165, 0, []string{"project={project}", "author_session=ses-ask-seed"}},
		"GET /api/v1/asks/{id}":                  {178380, 169215, []string{""}},
		"GET /api/v1/comments/{id}":              {135420, 82140, []string{""}},
		"GET /api/v1/inbox":                      {35925, 34890, []string{"", "assignee=me", "project={project}"}},
		"GET /api/v1/issues/{key}/asks":          {49350, 21375, []string{"", "thread=1", "thread=1&order=activity"}},
		"GET /api/v1/issues/{key}/subscribers":   {11595, 11550, []string{""}},
		"GET /api/v1/me/replies":                 {41460, 40515, []string{"", "limit=50", "kind=reply,agent&limit=50"}},
		"GET /api/v1/references":                 {412485, 70695, []string{"to={ref_target}"}},
		"GET /api/v2/artifacts/{id}/asks":        {7, 0, []string{"", "include=thread"}},
		"GET /api/v2/artifacts/{id}/subscribers": {0, 0, []string{""}},
		"GET /api/v2/asks":                       {33, 0, []string{"state=open&include=thread", "state=open&include=thread&waiting_on=me"}},
		"GET /api/v2/asks/{id}":                  {27, 0, []string{"", "include=thread"}},
		"GET /api/v2/comments/{id}":              {12, 0, []string{"", "include=blocks"}},
		"GET /api/v2/issues/{key}/asks":          {14, 0, []string{"", "include=thread"}},
		"GET /api/v2/issues/{key}/subscribers":   {0, 0, []string{""}},
		"GET /api/v2/me/threads":                 {0, 0, []string{"kind=reply,agent"}},
		"GET /api/v2/references":                 {175, 0, []string{"to={ref_target}"}},
	}
	heaviest := map[string]float64{
		"{largest_ask_id}": 153, "{largest_comment_id}": 5, "{largest_asks_key}": 392,
	}
	for i := 1; i <= 20; i++ {
		heaviest[fmt.Sprintf("{largest_ref_%d}", i)] = 412485. / 1000
	}
	// The verdict itself is tested against captured route indexes. This test has the
	// independent read-limits route inventory that the cut captures do not have.
	mux := http.NewServeMux()
	for pattern := range inventory {
		if err := registerVerdictPattern(mux, pattern); err != nil {
			t.Fatal(err)
		}
	}
	const judgedFile = "routes-read-limits.txt"
	judged, err := readVerdictMix(judgedFile, mux)
	if err != nil {
		t.Fatal(err)
	}
	// Eleven routes have fewer than 4,800 baseline requests a day, so fewer than 1,000 in 30
	// minutes at ten times; the other eight total 885,780 a day.
	if judged.Floor != 11 || math.Abs(judged.Baseline-885780./8640) > 1e-10 {
		t.Errorf("baseline %g plus %d routes at the floor, want 885780/8640 plus 11", judged.Baseline, judged.Floor)
	}
	judgedRows, err := loadRouteMix(judgedFile)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(judgedFile)
	if err != nil {
		t.Fatal(err)
	}
	var dailyRows []float64
	for _, line := range strings.Split(string(raw), "\n") {
		if value, ok := strings.CutPrefix(line, dailyRatePrefix); ok {
			n, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatal(err)
			}
			dailyRows = append(dailyRows, n)
		}
	}
	if len(dailyRows) != len(judgedRows.Routes) {
		t.Fatalf("got %d daily shares for %d mix rows", len(dailyRows), len(judgedRows.Routes))
	}
	type form struct{ pattern, query string }
	formDaily, formTrees := map[form]float64{}, map[form]float64{}
	seenHeavy := make(map[string]int)
	for i, route := range judgedRows.Routes {
		pattern := judged.Lines[route.Name]
		want, ok := inventory[pattern]
		if !ok {
			t.Errorf("extra judged route %s", pattern)
			continue
		}
		_, query, _ := strings.Cut(route.Template, "?")
		for target, daily := range heaviest {
			if !strings.Contains(route.Template, target) {
				continue
			}
			if dailyRows[i] != daily {
				t.Errorf("%s has %.4f requests per day, want %.4f", route.Name, dailyRows[i], daily)
			}
			seenHeavy[target]++
			if strings.HasPrefix(target, "{largest_ref_") {
				query = strings.ReplaceAll(query, target, "{ref_target}")
			}
		}
		if !slices.Contains(want.queries, query) {
			t.Errorf("%s has an unexpected form %q", pattern, query)
		}
		weight := dailyRows[i]
		if want.daily == 0 && weight != 0 {
			t.Errorf("%s had no baseline row but declares a positive daily rate", route.Name)
		}
		if want.daily < 4800 {
			// A route at the floor splits 8640 over its lines by their baseline; each route with no
			// baseline request has one line.
			weight = 8640
			if want.daily > 0 {
				weight = 8640 * dailyRows[i] / want.daily
			}
		}
		if math.Abs(route.Weight-weight) > 1e-6 {
			t.Errorf("%s has driver weight %g, want %g", route.Name, route.Weight, weight)
		}
		f := form{pattern, query}
		formDaily[f] += dailyRows[i]
		if route.Trees {
			if !route.Person {
				t.Errorf("%s sends trees without a person caller", route.Name)
			}
			formTrees[f] += dailyRows[i]
		}
	}
	for target := range heaviest {
		if seenHeavy[target] != 1 {
			t.Errorf("largest target %s has %d lines, want exactly one", target, seenHeavy[target])
		}
	}

	for pattern, want := range inventory {
		got, included := judged.Patterns[pattern]
		if !included {
			t.Errorf("judged mix omits %s", pattern)
			continue
		}
		rate, floor := want.daily/8640, want.daily < 4800
		if floor {
			rate = 1
		}
		if got.Floor != floor || math.Abs(got.Rate-rate) > 1e-10 || math.Abs(got.TenTimes-want.daily/8640) > 1e-10 {
			t.Errorf("%s: %g/s, %g/s at ten times, floor %t; want %g/s, %g/s, %t", pattern, got.Rate, got.TenTimes, got.Floor, rate, want.daily/8640, floor)
		}
		for _, query := range want.queries {
			f := form{pattern, query}
			if got, ok := formDaily[f]; !ok || math.Abs(got-want.daily/float64(len(want.queries))) > 1e-8 {
				t.Errorf("%s?%s: got %g daily requests, want equal share of %g", pattern, query, got, want.daily)
			}
			if got := formTrees[f]; math.Abs(got-want.user/float64(len(want.queries))) > 1e-8 {
				t.Errorf("%s?%s: got %g daily trees requests, want equal share of %g", pattern, query, got, want.user)
			}
		}
	}

	out, err := exec.Command("bash", "read-limits.sh", "--list-routes", judgedFile).CombinedOutput()
	if err != nil {
		t.Fatalf("--list-routes %s: %v: %s", judgedFile, err, out)
	}
	got := strings.Split(strings.TrimSpace(string(out)), "\n")
	slices.Sort(got)
	if want := slices.Sorted(maps.Keys(inventory)); !slices.Equal(got, want) {
		t.Errorf("%s --routes:\n got %q\nwant %q", judgedFile, got, want)
	}
	out, err = exec.Command("bash", "read-limits.sh", "--rate", judgedFile).CombinedOutput()
	if got := strings.TrimSpace(string(out)); err != nil || got != "113.5208" {
		t.Errorf("read-limits.sh --rate %s: %q, %v; want 113.5208 (885780/8640 + 11)", judgedFile, got, err)
	}
}

// floorMix holds three routes about the floor: GET /api/v1/asks/open at 4,799 requests a day,
// 999.79 in 30 minutes at ten times, driven at 1 request/s with its two lines' weights split
// 4,000:799; GET /api/v1/comments/{id} at 4,800 a day, 1,000 in 30 minutes, at ten times its
// baseline; and GET /api/v2/asks/{id}, with no baseline request, at 1 request/s split equally.
const floorMix = `# route=GET /api/v1/asks/open
# requests_per_day=4000
7201.500313 agent agent GET /api/v1/asks/open?project={project}
# requests_per_day=799
1438.499687 agent agent GET /api/v1/asks/open?author_session=ses-ask-seed

# route=GET /api/v1/comments/{id}
# requests_per_day=4800
4800 agent agent GET /api/v1/comments/{comment_id}

# route=GET /api/v2/asks/{id}
# requests_per_day=0
4320 agent agent GET /api/v2/asks/{ask_id}
# requests_per_day=0
4320 agent agent GET /api/v2/asks/{ask_id}?include=thread
`

func TestTheReadLimitsMixDrivesARouteUnder1000WindowRequestsAt1PerSecond(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	for _, pattern := range []string{"GET /api/v1/asks/open", "GET /api/v1/comments/{id}", "GET /api/v2/asks/{id}"} {
		if err := registerVerdictPattern(mux, pattern); err != nil {
			t.Fatal(err)
		}
	}
	path := writeTemp(t, "routes.txt", floorMix)
	mix, err := readVerdictMix(path, mux)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]readLimitsPattern{
		"GET /api/v1/asks/open":     {Rate: 1, TenTimes: 4799. / 8640, Floor: true},
		"GET /api/v1/comments/{id}": {Rate: 4800. / 8640, TenTimes: 4800. / 8640},
		"GET /api/v2/asks/{id}":     {Rate: 1, Floor: true},
	}
	if mix.Floor != 2 || mix.Baseline != 4800./8640 || !maps.Equal(mix.Patterns, want) {
		t.Errorf("got %d routes at the floor, %g/s at ten times, %+v; want 2, %g/s, %+v", mix.Floor, mix.Baseline, mix.Patterns, 4800./8640, want)
	}
	out, err := exec.Command("bash", "read-limits.sh", "--rate", path).CombinedOutput()
	if got := strings.TrimSpace(string(out)); err != nil || got != "2.5556" {
		t.Errorf("read-limits.sh --rate: %q, %v; want 2.5556 (1 + 4800/8640 + 1)", got, err)
	}

	for _, tc := range []struct {
		name    string
		replace []string
		line    int
	}{
		{"a route at the floor split equally, not by its baseline", []string{"7201.500313 agent", "4320 agent", "1438.499687 agent", "4320 agent"}, 3},
		{"a route at the floor weighted by its baseline", []string{"7201.500313 agent", "4000 agent", "1438.499687 agent", "799 agent"}, 3},
		{"a route at 1,000 requests in the window driven at the floor", []string{"4800 agent", "8640 agent"}, 9},
		{"a route with no baseline request at 8640 a line", []string{"4320 agent", "8640 agent"}, 13},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeTemp(t, "routes.txt", strings.NewReplacer(tc.replace...).Replace(floorMix))
			if _, err := readVerdictMix(path, mux); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%s line %d:", path, tc.line)) {
				t.Errorf("got %v, want a refusal of line %d", err, tc.line)
			}
		})
	}
}

func TestReadLimitsPreflightNeeds200ExceptForReportedListenerRefusals(t *testing.T) {
	t.Parallel()
	const subscriber = "/api/v2/artifacts/{doc_id}/subscribers"
	for _, tc := range []struct {
		name, template, mode, code string
		status                     int
		ok                         bool
	}{
		{"subscriber read", subscriber, "judged", "", 200, true},
		{"reported listener unavailable", subscriber, "reported", "ENVOY_UNAVAILABLE", 503, true},
		{"reported listener refilling", subscriber, "reported", "ENVOY_REFILLING", 503, true},
		{"reported subscriber bad request", subscriber, "reported", "INVALID_QUERY", 400, false},
		{"reported subscriber other 503", subscriber, "reported", "DATABASE_BUSY", 503, false},
		{"judged subscriber unavailable", subscriber, "judged", "ENVOY_UNAVAILABLE", 503, false},
		{"non-subscriber unavailable", "/api/v1/inbox", "reported", "ENVOY_UNAVAILABLE", 503, false},
		{"subscriber read without body", subscriber, "reported", "", 204, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mix, err := parseRouteMix("preflight", "1 browser person GET "+tc.template+" trees")
			if err != nil {
				t.Fatal(err)
			}
			mix.Routes[0].seedIDs = &routeSeedIDs{DocIDs: []string{"document"}}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if want := strings.ReplaceAll(tc.template, "{doc_id}", "document"); r.Method != http.MethodGet || r.URL.Path != want {
					t.Errorf("request %s %s, want GET %s", r.Method, r.URL.Path, want)
				}
				if r.Header.Get("X-Dispatch-User") != "seed-reader" || r.Header.Get("Dispatch-Trees") != "1" || r.Header.Get("Authorization") != "" {
					t.Errorf("preflight sent the wrong caller or trees header: %v", r.Header)
				}
				w.WriteHeader(tc.status)
				if tc.code != "" {
					if _, err := fmt.Fprintf(w, `{"code":%q}`, tc.code); err != nil {
						t.Error(err)
					}
				}
			}))
			defer server.Close()
			var log bytes.Buffer
			sf := seedFile{Issues: []seedIssue{{Key: "TEST-1"}}, Projects: []string{"TEST"}}
			err = preflightRoutes(t.Context(), newAPI(server.URL, "agent-token", 1), mix, sf, []string{"seed-reader"}, tc.mode, 1, &log)
			wantStatus := fmt.Sprintf("HTTP %d %s", tc.status, tc.code)
			if tc.ok {
				if err != nil || !strings.Contains(log.String(), wantStatus) {
					t.Fatalf("got log %q, error %v; want %s and success", log.String(), err, wantStatus)
				}
			} else if err == nil || !strings.Contains(err.Error(), wantStatus) {
				t.Fatalf("got error %v; want refusal naming %s", err, wantStatus)
			}
		})
	}
}

func TestReadLimitsListenerPopulationFitsTheCensus(t *testing.T) {
	t.Parallel()
	p, err := readListenerPopulation("listener-census-2026-12-03.json", 2300, 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if p.churn != 19 || p.stopped != 0 || p.unresponsive != 0 || p.endEvery < 9640*time.Millisecond || p.endEvery > 9660*time.Millisecond {
		t.Errorf("unexpected population %+v", p)
	}
	got := listenerCounts{LiveSessions: 2300, ListedRows: 2300, EndedRows: 93, Topics: 2300 + 93 + p.extraTopics}
	if err := p.checkCounts(got); err != nil {
		t.Fatal(err)
	}
	got.EndedRows = 63
	if err := p.checkCounts(got); err == nil || !strings.Contains(err.Error(), "ended_rows") {
		t.Fatalf("expected short ended row refusal, got %v", err)
	}
}

func writeTemp(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}
