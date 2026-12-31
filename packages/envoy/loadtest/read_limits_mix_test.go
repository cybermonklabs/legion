package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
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
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

func TestTheReadLimitsMixDrivesEveryReadLimitsRoute(t *testing.T) {
	t.Parallel()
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
			if route.Identity != identityPerson {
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

func TestThePreflightRefusesALineItCannotSendAsWritten(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ line, want string }{
		"a person's own token": {"1 cli token GET /api/v1/projects", "own token"},
		"the event head":       {"1 pod agent GET /api/v1/events/log?after={event_head}", "{event_head}"},
		"an issue-list value":  {"1 web person GET /api/v1/issues?project={il_big_project}", "{il_big_project}"},
	} {
		t.Run(name, func(t *testing.T) {
			mix, err := parseRouteMix("preflight", "1 cli agent GET /api/v1/issues/{key}\n"+tc.line)
			if err != nil {
				t.Fatal(err)
			}
			err = preflightRouteMix(endpoints{}, mix, filepath.Join(t.TempDir(), "seed.json"), "", "judged", 1)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), mix.Routes[1].Name) {
				t.Fatalf("%q was refused with %v, want a refusal that names the line and %s", tc.line, err, tc.want)
			}
		})
	}
	mix, err := loadRouteMix("routes-read-limits.txt")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkPreflightMix(mix); err != nil {
		t.Fatalf("the judged mix was refused: %v", err)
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

	const topic = "notifications.dispatch.issue.LGA.LGA-1.>"
	issue := seedIssue{Key: "LGA-1", Project: "LGA"}
	lg := log.New(io.Discard, "", 0)
	t.Run("a live session follows the stored project key", func(t *testing.T) {
		st := newStep(runConfig{sessions: 1, listenerPopulation: &listenerPopulation{live: 1, extraTopics: 1}},
			seedFile{Projects: []string{"LGA"}, Issues: []seedIssue{issue}}, lg, 1)
		if got := st.registrationFields(0).Topics; !slices.Equal(got, []string{topic}) {
			t.Errorf("topics %q, want %q", got, topic)
		}
	})
	t.Run("a stopped session follows the stored project key", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var got []string
			client := &http.Client{Transport: subscriberTestTransport(func(r *http.Request) (*http.Response, error) {
				var body listenerwire.SubscribeRequest
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				got = append(got, body.Topics...)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"delivery":{"mode":"consumer"}}`))}, nil
			})}
			census := &censusRegistrar{plan: &listenerPopulation{live: 1, stopped: 1}, log: lg,
				listener: newListenerClient("http://listener.example", "", client)}
			if err := census.start(t.Context(), issue); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, []string{topic}) {
				t.Errorf("topics %q, want %q", got, topic)
			}
		})
	})
	t.Run("each issue and document the mix reads has a follower", func(t *testing.T) {
		sf, ids := seedFile{Projects: []string{"LGA"}}, &routeSeedIDs{}
		want := make(map[string]bool)
		for i := range askSeedDocs {
			key, slug := fmt.Sprintf("LGA-%d", i+1), fmt.Sprintf("ask-seed-document-%04d-md", i)
			sf.Issues = append(sf.Issues, seedIssue{Key: key, Project: "LGA"})
			ids.DocIDs = append(ids.DocIDs, fmt.Sprintf("document-%d", i))
			ids.DocTopics = append(ids.DocTopics, documentTopicOf("LGA", slug))
			want["notifications.dispatch.issue.LGA."+key+".>"] = true
			want["notifications.dispatch.document.LGA."+slug+".>"] = true
		}
		mix, err := parseRouteMix("test", documentSubscriberReads)
		if err != nil {
			t.Fatal(err)
		}
		mix.Routes[0].seedIDs = ids
		st := newStep(runConfig{sessions: 2300, routes: mix, listenerPopulation: p}, sf, lg, 1)
		var registered int
		got := make(map[string]bool)
		for i := range st.ids {
			for _, topic := range st.registrationFields(i).Topics {
				registered++
				got[topic] = true
			}
		}
		if registered != p.extraTopics {
			t.Errorf("sessions registered %d topics, want the census's %d", registered, p.extraTopics)
		}
		if !maps.Equal(got, want) {
			t.Errorf("sessions follow %d topics, want each of the %d issues' and documents'", len(got), len(want))
		}
	})
}

type subscriberTestTransport func(*http.Request) (*http.Response, error)

func (f subscriberTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const (
	issueSubscriberReads    = "1 cli person GET /api/v1/issues/{key}/subscribers"
	documentSubscriberReads = "1 cli person GET /api/v1/artifacts/{doc_id}/subscribers"
)

func TestASubscriberLoadStartsOnlyWhereDispatchFindsASubscriber(t *testing.T) {
	t.Parallel()
	const (
		session     = "ses-lg-0000"
		firstIssue  = "/api/v2/issues/LGA-1/subscribers"
		secondIssue = "/api/v2/issues/LGA-2/subscribers"
		document    = "/api/v2/artifacts/document-1/subscribers"
	)
	topics := map[string][]string{
		firstIssue:  {"notifications.dispatch.issue.LGA-1.>", "notifications.dispatch.issue.LGA.LGA-1.>"},
		secondIssue: {"notifications.dispatch.issue.LGA-2.>", "notifications.dispatch.issue.LGA.LGA-2.>"},
		document:    {"notifications.dispatch.document.LGA.notes-md.>"},
	}
	sf := seedFile{Projects: []string{"LGA"}, Issues: []seedIssue{{Key: "LGA-1", Project: "LGA"}, {Key: "LGA-2", Project: "LGA"}}}
	ids := routeSeedIDs{DocIDs: []string{"document-1"}, DocTopics: []string{documentTopicOf("LGA", "notes-md")}}
	seedPath := filepath.Join(t.TempDir(), "seed.json")
	writeFixtureJSON(t, filepath.Join(filepath.Dir(seedPath), routeSeedIDsFile), ids)
	lg := log.New(io.Discard, "", 0)
	for _, tc := range []struct {
		name, mix    string
		population   *listenerPopulation
		unregistered string
		blind        string
		asked        []string
		refused      bool
	}{
		{name: "census issue found", mix: issueSubscriberReads, population: &listenerPopulation{live: 2, extraTopics: 2}, asked: []string{firstIssue}},
		{name: "census issue not found", mix: issueSubscriberReads, population: &listenerPopulation{live: 2, extraTopics: 2}, blind: firstIssue, asked: []string{firstIssue}, refused: true},
		{name: "watched issue found", mix: issueSubscriberReads, asked: []string{firstIssue}},
		{name: "only the v2 issue route read", mix: "1 cli person GET /api/v2/issues/{key}/subscribers", blind: firstIssue, asked: []string{firstIssue}, refused: true},
		{name: "refused registration passed over", mix: issueSubscriberReads, population: &listenerPopulation{live: 2, extraTopics: 2}, unregistered: session, asked: []string{secondIssue}},
		{name: "no issue topic registered", mix: issueSubscriberReads, population: &listenerPopulation{live: 2}},
		{name: "no subscriber read", mix: "1 cli person GET /api/v1/inbox"},
		{name: "census document found", mix: documentSubscriberReads, population: &listenerPopulation{live: 2, extraTopics: 3}, asked: []string{document}},
		{name: "census document not found", mix: documentSubscriberReads, population: &listenerPopulation{live: 2, extraTopics: 3}, blind: document, asked: []string{document}, refused: true},
		{name: "only the v2 document route read", mix: "1 cli person GET /api/v2/artifacts/{doc_id}/subscribers", population: &listenerPopulation{live: 2, extraTopics: 3}, blind: document, asked: []string{document}, refused: true},
		{name: "no document topic registered", mix: documentSubscriberReads},
		{name: "both kinds found", mix: issueSubscriberReads + "\n" + documentSubscriberReads, population: &listenerPopulation{live: 2, extraTopics: 3}, asked: []string{firstIssue, document}},
		{name: "issue found, document not found", mix: issueSubscriberReads + "\n" + documentSubscriberReads, population: &listenerPopulation{live: 2, extraTopics: 3}, blind: document, asked: []string{firstIssue, document}, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mix, err := parseRouteMix("test", tc.mix)
			if err != nil {
				t.Fatal(err)
			}
			if err := bindRouteSeedIDs(mix, seedPath); err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var asked []string
			followers := map[string][]string{}
			mux := http.NewServeMux()
			mux.HandleFunc("POST /v1/interests/subscribe", func(w http.ResponseWriter, r *http.Request) {
				var body listenerwire.SubscribeRequest
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if body.SessionID == tc.unregistered {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				for _, topic := range body.Topics {
					followers[topic] = append(followers[topic], body.SessionID)
				}
				_, _ = io.WriteString(w, `{}`)
			})
			mux.HandleFunc("GET /api/v2/", func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				asked = append(asked, r.URL.Path)
				var found []string
				if r.URL.Path != tc.blind {
					for _, topic := range topics[r.URL.Path] {
						for _, id := range followers[topic] {
							if !slices.Contains(found, id) {
								found = append(found, id)
							}
						}
					}
				}
				answerSubscriberPage(t, w, r, found)
			})
			server := httptest.NewServer(mux)
			defer server.Close()
			st := newStep(runConfig{sessions: 2, routes: mix, listenerPopulation: tc.population, ep: endpoints{listener: server.URL}}, sf, lg, 1)
			reg := st.registerSessions(t.Context(), &natsSessions{relay: newRelaySessions(len(st.ids), 1, false)})
			a := newAPI(server.URL, "agent-token", 1)
			defer a.client.CloseIdleConnections()
			err = st.checkSubscribers(t.Context(), a, reg)
			if !tc.refused && err != nil {
				t.Errorf("the check refused the run: %v", err)
			}
			if tc.refused && (err == nil || !strings.Contains(err.Error(), "ses-lg-") || !strings.Contains(err.Error(), tc.blind)) {
				t.Errorf("got error %v; want a refusal naming the session and %s", err, tc.blind)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(asked, tc.asked) {
				t.Errorf("Dispatch was asked %q, want %q", asked, tc.asked)
			}
		})
	}

	for reads, topic := range map[string]string{issueSubscriberReads: issueTopicOf("LGA-1"), documentSubscriberReads: ids.DocTopics[0]} {
		mix, err := parseRouteMix("test", reads)
		if err != nil {
			t.Fatal(err)
		}
		if err := bindRouteSeedIDs(mix, seedPath); err != nil {
			t.Fatal(err)
		}
		for code, refused := range map[string]bool{"ENVOY_UNAVAILABLE": false, "ENVOY_REFILLING": false, "DATABASE_BUSY": true} {
			t.Run("503 "+code+" to "+mix.Routes[0].Name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					a := &api{base: "http://dispatch.example", client: &http.Client{Transport: subscriberTestTransport(func(*http.Request) (*http.Response, error) {
						return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader(`{"code":"` + code + `"}`))}, nil
					})}}
					st := &step{lg: lg, pops: []*population{{routes: mix}}}
					reg := &registrar{bodies: []listenerwire.SubscribeRequest{registrationFieldsOf(session, []string{topic}, false)}, registered: []bool{true}}
					if err := st.checkSubscribers(t.Context(), a, reg); (err != nil) != refused {
						t.Errorf("got error %v; want a refusal: %t", err, refused)
					}
				})
			})
		}
	}
}

func answerSubscriberPage(t *testing.T, w http.ResponseWriter, r *http.Request, sessions []string) {
	t.Helper()
	limit, limitErr := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, offsetErr := strconv.Atoi(r.URL.Query().Get("offset"))
	if limitErr != nil || offsetErr != nil {
		t.Errorf("GET %s names no page", r.URL)
	}
	items := []map[string]string{}
	for _, id := range sessions[min(offset, len(sessions)):min(offset+limit, len(sessions))] {
		items = append(items, map[string]string{"session_id": id})
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"items": items, "total": len(sessions), "limit": limit, "offset": offset}); err != nil {
		t.Error(err)
	}
}

func TestTheSubscriberCheckReadsEveryPageOfAListThatMoves(t *testing.T) {
	t.Parallel()
	const session = "ses-lg-0249"
	mix, err := parseRouteMix("test", issueSubscriberReads)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		moves   int
		asked   int
		refused string
	}{
		{name: "a list at rest", asked: 2},
		{name: "a heartbeat between the two pages of the first walk", moves: 1, asked: 4},
		{name: "a heartbeat between the two pages of each walk", moves: subscriberWalks, asked: 2 * subscriberWalks, refused: "the list moved between two pages"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listed := make([]string, 250)
			for i := range listed {
				listed[i] = sessionID(i)
			}
			var mu sync.Mutex
			var asked int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				answerSubscriberPage(t, w, r, listed)
				if asked%2 == 0 && asked/2 < tc.moves {
					last := len(listed) - 1
					listed = append([]string{listed[last]}, listed[:last]...)
				}
				asked++
			}))
			defer server.Close()
			a := newAPI(server.URL, "agent-token", 1)
			defer a.client.CloseIdleConnections()
			st := &step{lg: log.New(io.Discard, "", 0), pops: []*population{{routes: mix}}}
			reg := &registrar{bodies: []listenerwire.SubscribeRequest{registrationFieldsOf(session, []string{issueTopicOf("LGA-1")}, false)}, registered: []bool{true}}
			err := st.checkSubscribers(t.Context(), a, reg)
			if tc.refused == "" && err != nil || tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)) {
				t.Errorf("got error %v; want a refusal with %q", err, tc.refused)
			}
			mu.Lock()
			defer mu.Unlock()
			if asked != tc.asked {
				t.Errorf("Dispatch was asked for %d pages, want %d", asked, tc.asked)
			}
		})
	}
}

func TestADocumentSubscriberMixNeedsASeedWithDocumentTopics(t *testing.T) {
	t.Parallel()
	seedPath := filepath.Join(t.TempDir(), "seed.json")
	writeFixtureJSON(t, filepath.Join(filepath.Dir(seedPath), routeSeedIDsFile), routeSeedIDs{DocIDs: []string{"document-1"}})
	for _, tc := range []struct {
		template string
		refused  bool
	}{
		{"/api/v1/artifacts/{doc_id}/subscribers", true},
		{"/api/v2/artifacts/{doc_id}/subscribers", true},
		{"/api/v1/artifacts/{doc_id}/asks", false},
	} {
		t.Run(tc.template, func(t *testing.T) {
			mix, err := parseRouteMix("test", "1 cli person GET "+tc.template)
			if err != nil {
				t.Fatal(err)
			}
			err = bindRouteSeedIDs(mix, seedPath)
			if tc.refused != (err != nil) || tc.refused && (!strings.Contains(err.Error(), tc.template) || !strings.Contains(err.Error(), "seed again")) {
				t.Errorf("got error %v; want a refusal naming the route and the new seed: %t", err, tc.refused)
			}
		})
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
