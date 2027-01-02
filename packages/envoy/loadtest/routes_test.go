package main

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

func TestRouteMixRendersEachPlaceholder(t *testing.T) {
	mix, err := parseRouteMix("seed", `# comment

5 browser person GET /api/v2/issues/{key}
1 browser person GET /api/v1/issues?project={project}
2 pod agent GET /api/v2/artifacts/{artifact_id}?include=text
3 cli agent GET /api/v2/references?to={key_ref}`)
	if err != nil {
		t.Fatal(err)
	}
	issue := seedIssue{Key: "LGA-7", ArtifactID: "artifact-1"}
	want := map[string]struct {
		path   string
		person bool
	}{
		"browser GET /api/v2/issues/{key}":                     {"/api/v2/issues/LGA-7", true},
		"browser GET /api/v1/issues?project={project}":         {"/api/v1/issues?project=LGB", true},
		"pod GET /api/v2/artifacts/{artifact_id}?include=text": {"/api/v2/artifacts/artifact-1?include=text", false},
		"cli GET /api/v2/references?to={key_ref}":              {"/api/v2/references?to=dispatch%3A%2F%2FLGA-7", false},
	}
	for _, route := range mix.Routes {
		path := route.render(issue, "LGB", rand.New(rand.NewPCG(1, 2)), "")
		expected, found := want[route.Name]
		if !found || path != expected.path || (route.Identity == identityPerson) != expected.person {
			t.Errorf("%s: observed request %q with person=%t, want %+v", route.Name, path, route.Identity == identityPerson, expected)
		}
		delete(want, route.Name)
	}
	if len(want) != 0 {
		t.Errorf("routes never rendered %v", want)
	}
}

func TestRouteMixRefusalsNameTheirLine(t *testing.T) {
	for name, line := range map[string]string{
		"write":               "1 cli agent POST /api/v2/issues/{key}/comments",
		"unknown option":      "1 cli agent GET-IF /api/v2/projects tree",
		"extra option":        "1 cli agent GET-IF /api/v2/projects trees trees",
		"unknown placeholder": "1 cli agent GET /api/v2/issues/{issue}",
		"missing field":       "1 cli agent GET",
		"zero weight":         "0 cli agent GET /api/v2/projects",
		"negative weight":     "-2 cli agent GET /api/v2/projects",
		"unknown identity":    "1 cli robot GET /api/v2/projects",
		"later page of what":  "1 cli agent GET /api/v2/projects?limit=200&offset={later_page}",
		"later page's limit":  "1 cli agent GET /api/v2/issues/{key}/comments?offset={later_page}",
	} {
		t.Run(name, func(t *testing.T) {
			const source = "custom-routes.txt"
			_, err := parseRouteMix(source, "# header\n1 other agent GET /api/v2/projects\n"+line+"\n2 cli agent GET /api/v2/agents\n")
			var lineErr *routeMixError
			if !errors.As(err, &lineErr) || lineErr.Source != source || lineErr.Line != 3 {
				t.Fatalf("refused %q with %v, want %s line 3", line, err, source)
			}
		})
	}
}

func TestALaterPageRowDrawsEachPageAfterTheFirst(t *testing.T) {
	t.Parallel()
	totals := map[string]int{"LGA-1": 201, "LGA-2": 200, "LGA-3": 601, "LGA-4": 0}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("limit") != "200" || r.URL.Query().Get("offset") != "0" {
			t.Errorf("the run counted by %s, want the first page of 200", r.URL)
		}
		key := strings.Split(r.URL.Path, "/")[4]
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []int{}, "total": totals[key]})
	}))
	defer srv.Close()
	const list = "/comments?artifact={artifact_id}&limit=200&offset="
	mix, err := parseRouteMix("test", "1 cli agent GET /api/v2/issues/{key}"+list+"{later_page}\n1 cli agent GET /api/v2/issues/{key}")
	if err != nil {
		t.Fatal(err)
	}
	issue := func(key string) seedIssue { return seedIssue{Key: key, Project: "LGA", ArtifactID: "spec-of-" + key} }
	issues := []seedIssue{issue("LGA-1"), issue("LGA-2"), issue("LGA-3"), issue("LGA-4")}
	a := newAPI(srv.URL, "token", 1)
	if err := mix.readLaterPages(t.Context(), a, issues); err != nil {
		t.Fatal(err)
	}
	const draws = 4000
	drawn := map[string]int{}
	rng := rand.New(rand.NewPCG(1, 2))
	for range draws {
		drawn[mix.Routes[0].render(issue("LGA-4"), "LGA", rng, "")]++
	}
	for _, page := range []string{"LGA-1 200", "LGA-3 200", "LGA-3 400", "LGA-3 600"} {
		key, offset, _ := strings.Cut(page, " ")
		path := "/api/v2/issues/" + key + strings.Replace(list, "{artifact_id}", "spec-of-"+key, 1) + offset
		if n := drawn[path]; n < draws/4*9/10 || n > draws/4*11/10 {
			t.Errorf("%s is drawn %d times in %d, want about a quarter of them: %v", path, n, draws, drawn)
		}
		delete(drawn, path)
	}
	if len(drawn) > 0 {
		t.Errorf("the row also reads %v", drawn)
	}
	if path := mix.Routes[1].render(issue("LGA-4"), "LGA", rng, ""); path != "/api/v2/issues/LGA-4" {
		t.Errorf("a row with no later page reads %s, want the issue that the step drew", path)
	}
	if err := mix.readLaterPages(t.Context(), a, []seedIssue{issue("LGA-2"), issue("LGA-4")}); err != nil {
		t.Errorf("issues whose lists all fit one page: %v, want the run to go on", err)
	}
	if path, want := mix.Routes[0].render(issue("LGA-4"), "LGA", rng, ""), "/api/v2/issues/LGA-4"+strings.Replace(list, "{artifact_id}", "spec-of-LGA-4", 1)+"0"; path != want {
		t.Errorf("the row with no page to draw from reads %s, want the first page of the issue that the step drew, %s", path, want)
	}
}

func laterPageStep(t *testing.T, loop *loopSeed, issues, sessions int, requests float64) (*step, *logtest.Buffer) {
	t.Helper()
	mix, err := loadRouteMix("")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRouteMixSeed(mix, loop); err != nil {
		t.Fatalf("the default mix over the step's seed: %v", err)
	}
	name, sf := populationBaseline, seedFile{Projects: []string{"LGA"}}
	for n := range issues {
		sf.Issues = append(sf.Issues, seedIssue{Key: "LGA-" + strconv.Itoa(n+1), Project: "LGA", ArtifactID: "spec"})
	}
	if loop != nil {
		name, sf = populationLoop, loop.seedFile()
	}
	logged := new(logtest.Buffer)
	return &step{lg: log.New(logged, "", 0), pops: []*population{
		newPopulation(name, "seed.json", sf, loop, eventMix{}, mix, 0, requests, eventStream, requestStream, sessions)}}, logged
}

func drawPagedReads(t *testing.T, st *step) map[string]int {
	t.Helper()
	drawn := map[string]int{}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 20_000 {
		rt, path := st.requestPath(st.pops[0], rng, 0)
		if strings.Contains(path, "{") {
			t.Fatalf("%s sends the placeholder itself: %s", rt.Name, path)
		}
		if !rt.readsLaterPages() {
			continue
		}
		u, err := url.Parse(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := strconv.Atoi(u.Query().Get("offset")); err != nil {
			t.Fatalf("%s sends %s, want a number as its offset", rt.Name, path)
		}
		drawn[strings.Split(u.Path, "/")[4]+" "+u.Query().Get("offset")]++
	}
	if len(drawn) == 0 {
		t.Fatal("no request of a row that reads later pages was drawn")
	}
	return drawn
}

func TestAStepDrawsTheLaterPagesOfTheIssuesItHolds(t *testing.T) {
	t.Parallel()
	const issues, sessions = 400, 100
	for _, tc := range []struct {
		name     string
		requests float64
		longList int
		pages    int
	}{
		{"no list of the seed has a later page, as without seed-refs", 1, 0, 0},
		{"only an issue that the step does not hold has one", 1, sessions + 1, 0},
		{"an issue of the step has one", 1, sessions, 1},
		{"a replay, or a step of writes, which sends no read", 0, sessions, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var reads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads.Add(1)
				n, _ := strconv.Atoi(strings.TrimPrefix(strings.Split(r.URL.Path, "/")[4], "LGA-"))
				if n > sessions {
					t.Errorf("the step counted the pages of LGA-%d, which it does not hold", n)
				}
				total := 200
				if n == tc.longList {
					total = 201
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []int{}, "total": total})
			}))
			defer srv.Close()
			st, logged := laterPageStep(t, nil, issues, sessions, tc.requests)
			if err := st.readLaterPages(t.Context(), newAPI(srv.URL, "token", 1)); err != nil {
				t.Fatalf("%v, want the run to go on", err)
			}
			if tc.requests == 0 {
				if reads.Load() > 0 || logged.String() != "" {
					t.Errorf("a population that does not send the mix read %d lists and said %q", reads.Load(), logged.String())
				}
				return
			}
			if said := " has " + strconv.Itoa(tc.pages) + " later pages "; strings.Count(logged.String(), said) != 2 {
				t.Errorf("the run said %q, want %q of each of the two rows", logged.String(), said)
			}
			drawn := drawPagedReads(t, st)
			if tc.pages == 1 && (len(drawn) != 1 || drawn["LGA-"+strconv.Itoa(tc.longList)+" 200"] == 0) {
				t.Errorf("the rows read %v, want the one later page alone", drawn)
			}
			for page := range drawn {
				key, offset, _ := strings.Cut(page, " ")
				if n, _ := strconv.Atoi(strings.TrimPrefix(key, "LGA-")); n > sessions || tc.pages == 0 && offset != "0" {
					t.Errorf("a row reads %s, want the first page of an issue that the step holds", page)
				}
			}
		})
	}
}

func TestACountOfLaterPagesThatIsNotAnsweredStopsTheRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"a refusal", http.StatusForbidden, `{"code":"FORBIDDEN"}`},
		{"no list", http.StatusOK, `{"total":201}`},
		{"no total", http.StatusOK, `{"items":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			st, _ := laterPageStep(t, nil, 1, 1, 1)
			if err := st.readLaterPages(t.Context(), newAPI(srv.URL, "token", 1)); err == nil || !strings.Contains(err.Error(), "count the pages of") {
				t.Errorf("the run went on with %v, want it stopped", err)
			}
		})
	}
}

func TestTheLoopSeedsReadsOfTheDefaultMixAskForTheFirstPage(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("the run counted %s, of which the loop's reads draw no page", r.URL)
	}))
	defer srv.Close()
	st, logged := laterPageStep(t, routeLoopSeed(), 0, 1, 1)
	if err := st.readLaterPages(t.Context(), newAPI(srv.URL, "token", 1)); err != nil {
		t.Fatal(err)
	}
	if strings.Count(logged.String(), " has 0 later pages ") != 2 {
		t.Errorf("the run said %q, want that neither of the two rows has a later page", logged.String())
	}
	if drawn := drawPagedReads(t, st); len(drawn) != 1 || drawn["LOOP-1 0"] == 0 {
		t.Errorf("the rows read %v, want the first page of the seed's one proposal", drawn)
	}
}

func TestARunOfTheLoopSeedAloneIsNotRefusedForTheMixItDoesNotSend(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LOADTEST_ROOT", dir)
	seed, err := json.Marshal(routeLoopSeed())
	if err != nil {
		t.Fatal(err)
	}
	loopSeedFile, token := filepath.Join(dir, "loopseed.seed.json"), filepath.Join(dir, "token")
	if err := errors.Join(os.WriteFile(loopSeedFile, seed, 0o600), os.WriteFile(token, []byte("fixture-token"), 0o600)); err != nil {
		t.Fatal(err)
	}
	const unreached = "http://127.0.0.1:1"
	err = runLoad([]string{"-allow-foreign", "-url", unreached, "-listener", unreached, "-nats", "nats://127.0.0.1:1", "-nats-mon", unreached,
		"-pprof", unreached, "-pg", "postgres://postgres@127.0.0.1:1/dispatch", "-token-file", token, "-listener-token-file", token,
		"-loop-seed", loopSeedFile, "-event-mix", "comment=1", "-events", "1", "-requests", "0", "-sessions", "1", "-live-stale", "-1",
		"-out", filepath.Join(dir, "step")})
	if err == nil || !strings.Contains(err.Error(), "-live-stale must be 0 to -live") {
		t.Errorf("the run ended with %v, want it past its seed and its mix, at the -live-stale that the test broke", err)
	}
}

func TestTheCountOfLaterPagesStandsBesideItsRow(t *testing.T) {
	t.Parallel()
	for _, pages := range []int{0, 1234} {
		st, _ := laterPageStep(t, nil, 1, 1, 1)
		p := st.pops[0]
		p.reqs = &requestLoad{routes: map[string]routeSchedule{}}
		for i := range p.routes.Routes {
			rt := &p.routes.Routes[i]
			if rt.readsLaterPages() {
				rt.laterPages = make([]laterPage, pages)
			}
			p.rs = append(p.rs, reqRec{route: rt.Name, status: http.StatusOK})
		}
		for name, sum := range map[string]requestsSummary{
			"the step":       st.summarizeSent(p.rs, 0, 1),
			"the population": st.populationSummaries(nil, nil, nil, nil, 1)[0].Requests,
		} {
			b, err := json.Marshal(sum)
			if err != nil {
				t.Fatal(err)
			}
			if want := `"later_pages":` + strconv.Itoa(pages); strings.Count(string(b), want) != 2 || strings.Count(string(b), "later_pages") != 2 {
				t.Errorf("%s: summary.json holds %s, want %s at the two rows alone", name, b, want)
			}
		}
		var md markdown
		routesTable(&md, []stepData{{name: "one", sum: summary{Requests: st.summarizeSent(p.rs, 0, 1)}}})
		rows, want := md.String(), "(0/1; later pages "+num(float64(pages), 0)+")"
		if strings.Count(rows, want) != 2 || strings.Count(rows, "(0/1)") != len(p.routes.Routes)-2 {
			t.Errorf("TABLES.md holds\n%s\nwant %q at the two rows alone", rows, want)
		}
	}
}

func TestCommittedDefaultRouteMixParses(t *testing.T) {
	mix, err := loadRouteMix("")
	if err != nil {
		t.Fatal(err)
	}
	if len(mix.Routes) == 0 {
		t.Fatal("the built-in route mix sends no requests")
	}
	if err := checkRouteMixSeed(mix, nil); err != nil {
		t.Fatalf("default mix needs more than an issue seed: %v", err)
	}
	for _, route := range mix.Routes {
		path := route.render(seedIssue{Key: "LGA-1", ArtifactID: "artifact-1"}, "LGA", rand.New(rand.NewPCG(1, 2)), "")
		if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "{}") {
			t.Errorf("%s sends an unresolved request path %q", route.Name, path)
		}
	}
}

func TestWithoutARoleServiceAMixReadsNoAgentsList(t *testing.T) {
	mix, err := parseRouteMix("test mix", "3 cli agent GET /api/v2/issues/{key}\n"+
		"1 cli agent GET /api/v2/agents?limit=200&offset=0\n"+
		"1 browser person GET /api/v1/agents\n"+
		"2 cli agent GET /api/v2/agents/states?id=ses-1\n"+
		"4 cli agent GET /api/v2/issues/{key}/events?after=0 group=1\n"+
		"5 cli agent GET /api/v2/agents?limit=200 group=1\n")
	if err != nil {
		t.Fatal(err)
	}
	kept, err := mix.withoutAgentLists()
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, r := range kept.Routes {
		paths = append(paths, r.Template)
	}
	want := []string{"/api/v2/issues/{key}", "/api/v2/agents/states?id=ses-1", "/api/v2/issues/{key}/events?after=0"}
	if !slices.Equal(paths, want) || kept.total != 9 || !slices.Equal(kept.groups, []float64{5, 4}) {
		t.Errorf("the mix reads %q of weight %g in groups %v, want %q of weight 9 in groups [5 4]", paths, kept.total, kept.groups, want)
	}
	for text, refusal := range map[string]string{
		"1 cli agent GET /api/v2/agents?limit=200\n":                                             "reads only the agents lists",
		"1 cli agent GET /api/v2/issues/{key} group=1\n1 cli agent GET /api/v1/agents group=2\n": "group 2 reads only the agents lists",
	} {
		mix, err := parseRouteMix("test mix", text)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mix.withoutAgentLists(); err == nil || !strings.Contains(err.Error(), refusal) {
			t.Errorf("the mix %q was taken (%v), want the refusal %q", text, err, refusal)
		}
	}
}

const specLoopRouteFixture = "routes-spec-loop-2026-11-03.txt"

func TestSpecLoopRouteMixParses(t *testing.T) {
	mix, err := loadRouteMix(specLoopRouteFixture)
	if err != nil {
		t.Fatal(err)
	}
	seed := routeLoopSeed()
	if err := checkRouteMixSeed(mix, seed); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{
		"GET /api/v2/issues/{key}/comments?limit=200":                             137,
		"GET /api/v2/search-results?q={search_term}&project={project}":            137,
		"GET /api/v2/search-results?q={status_term}&project={project}":            136,
		"GET /api/v2/artifacts/{review_page_artifact_id}?include=text":            240,
		"GET /api/v2/issues/{key}/comments?artifact={part_artifact_id}&limit=200": 210,
		"GET /api/v2/artifacts/{review_index_artifact_id}?include=text":           100,
		"GET /api/v2/issues/{key}/artifacts?slug={part_slug}&include=text":        30,
	}
	const draws = 990
	counts := make(map[string]int, len(want))
	for i := range draws {
		route := mix.pick((float64(i) + 0.5) / draws)
		if route.Caller != "loop" || route.Identity != identityAgent {
			t.Fatalf("route %s did not select the loop driver's agent identity", route.Name)
		}
		counts["GET "+route.Template]++
	}
	if !maps.Equal(counts, want) {
		t.Fatalf("observed route draws %v, want D1's shares %v", counts, want)
	}
}

func routeLoopSeed() *loopSeed {
	seed := &loopSeed{
		Project:     "LOOP",
		SearchTerms: []string{"alpha beta", "beta", "gamma"},
		StatusTerms: []string{"resolved", "needs review"},
		Proposals: []loopSeedProposal{{
			Key:         "LOOP-1",
			IDs:         3,
			Parts:       []loopSeedPart{{ArtifactID: "part-1", Slug: "intro.md"}, {ArtifactID: "part-2", Slug: "details.md"}},
			ReviewPages: []loopSeedPage{{ArtifactID: "review-page"}, {ArtifactID: "review-page-2"}},
			ReviewIndex: "review-index",
		}},
	}
	seed.prepare()
	return seed
}

func TestLoopRouteMixRendersEachPlaceholder(t *testing.T) {
	seed := routeLoopSeed()
	mix, err := loadRouteMix(specLoopRouteFixture)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRouteMixSeed(mix, seed); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"/api/v2/issues/{key}/comments?limit=200":                             {"/api/v2/issues/LOOP-1/comments?limit=200"},
		"/api/v2/search-results?q={search_term}&project={project}":            {"/api/v2/search-results?q=alpha+beta&project=LOOP", "/api/v2/search-results?q=beta&project=LOOP", "/api/v2/search-results?q=gamma&project=LOOP"},
		"/api/v2/search-results?q={status_term}&project={project}":            {"/api/v2/search-results?q=resolved&project=LOOP", "/api/v2/search-results?q=needs+review&project=LOOP"},
		"/api/v2/artifacts/{review_page_artifact_id}?include=text":            {"/api/v2/artifacts/review-page?include=text", "/api/v2/artifacts/review-page-2?include=text"},
		"/api/v2/issues/{key}/comments?artifact={part_artifact_id}&limit=200": {"/api/v2/issues/LOOP-1/comments?artifact=part-1&limit=200", "/api/v2/issues/LOOP-1/comments?artifact=part-2&limit=200"},
		"/api/v2/artifacts/{review_index_artifact_id}?include=text":           {"/api/v2/artifacts/review-index?include=text"},
		"/api/v2/issues/{key}/artifacts?slug={part_slug}&include=text":        {"/api/v2/issues/LOOP-1/artifacts?slug=intro.md&include=text", "/api/v2/issues/LOOP-1/artifacts?slug=details.md&include=text"},
	}
	for _, route := range mix.Routes {
		expected, found := want[route.Template]
		if !found {
			t.Fatalf("unexpected loop template %q", route.Template)
		}
		delete(want, route.Template)
		t.Run(route.Template, func(t *testing.T) {
			seen := make(map[string]bool, len(expected))
			for _, path := range expected {
				seen[path] = false
			}
			rng := rand.New(rand.NewPCG(3, 2))
			for range 64 {
				path := route.renderLoop(seed, 0, rng, "")
				if _, found := seen[path]; !found {
					t.Fatalf("request path %q, want one of %q", path, expected)
				}
				seen[path] = true
			}
			for path, reached := range seen {
				if !reached {
					t.Errorf("no draw reached %q", path)
				}
			}
		})
	}
	if len(want) != 0 {
		t.Errorf("missing loop templates: %v", want)
	}
}

func TestLoopRouteMixIsRefusedWithoutALoopSeed(t *testing.T) {
	for hole, path := range map[string]string{
		"part_artifact_id":         "/api/v2/issues/{key}/comments?artifact={part_artifact_id}&limit=200",
		"part_slug":                "/api/v2/issues/{key}/artifacts?slug={part_slug}&include=text",
		"review_page_artifact_id":  "/api/v2/artifacts/{review_page_artifact_id}?include=text",
		"review_index_artifact_id": "/api/v2/artifacts/{review_index_artifact_id}?include=text",
		"search_term":              "/api/v2/search-results?q={search_term}",
		"status_term":              "/api/v2/search-results?q={status_term}",
	} {
		t.Run(hole, func(t *testing.T) {
			mix, err := parseRouteMix("loop", "1 loop agent GET "+path)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkRouteMixSeed(mix, nil); err == nil || !strings.Contains(err.Error(), "{"+hole+"}") || !strings.Contains(err.Error(), "-loop-seed") {
				t.Fatalf("without a loop seed: %v, want refusal naming {%s} and -loop-seed", err, hole)
			}
			if err := checkRouteMixSeed(mix, routeLoopSeed()); err != nil {
				t.Fatal(err)
			}
		})
	}
	mix, err := loadRouteMix(specLoopRouteFixture)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRouteMixSeed(mix, nil); err == nil || !strings.Contains(err.Error(), "{search_term}") || !strings.Contains(err.Error(), "-loop-seed") {
		t.Fatalf("committed loop mix without a seed: %v, want refusal naming {search_term} and -loop-seed", err)
	}
	seed := routeLoopSeed()
	if err := checkRouteMixSeed(mix, seed); err != nil {
		t.Fatalf("committed loop profile with all required records: %v", err)
	}
	seed.Proposals[0].ReviewPages = nil
	seed.prepare()
	if err := checkRouteMixSeed(mix, seed); err == nil || !strings.Contains(err.Error(), "{review_page_artifact_id}") || !strings.Contains(err.Error(), "a review page") {
		t.Fatalf("without review pages: %v, want refusal naming the placeholder and missing record", err)
	}
}

func TestArtifactIDIsDrawnForAPartUnderALoopSeed(t *testing.T) {
	mix, err := parseRouteMix("loop", "1 pod agent GET /api/v2/artifacts/{artifact_id}?include=text")
	if err != nil {
		t.Fatal(err)
	}
	route := mix.pick(0.5)
	if err := checkRouteMixSeed(mix, nil); err != nil {
		t.Fatalf("issue seed should suffice for {artifact_id}: %v", err)
	}
	if got := route.render(seedIssue{ArtifactID: "issue-artifact"}, "LOOP", rand.New(rand.NewPCG(1, 2)), ""); got != "/api/v2/artifacts/issue-artifact?include=text" {
		t.Fatalf("issue request path = %q", got)
	}
	seed := routeLoopSeed()
	seed.Proposals[0].Parts = seed.Proposals[0].Parts[:1]
	seed.Proposals = append([]loopSeedProposal{{Key: "LOOP-2", IDs: 100}}, seed.Proposals...)
	seed.prepare()
	if err := checkRouteMixSeed(mix, seed); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(5, 11))
	for _, draw := range []float64{0, 0.5, 0.99} {
		if got := route.renderLoop(seed, seed.pick(route.need, draw), rng, ""); got != "/api/v2/artifacts/part-1?include=text" {
			t.Fatalf("draw %g picked request path %q, want the proposal with a part", draw, got)
		}
	}
	seed.Proposals = seed.Proposals[:1]
	seed.prepare()
	if err := checkRouteMixSeed(mix, seed); err == nil || !strings.Contains(err.Error(), "{artifact_id}") || !strings.Contains(err.Error(), "a part document") {
		t.Fatalf("without any part: %v, want refusal naming {artifact_id} and the missing part document", err)
	}
}

func TestRouteNeedsOneRecordOfItsProposal(t *testing.T) {
	_, err := parseRouteMix("loop", "1 loop agent GET /api/v2/artifacts/{review_page_artifact_id}?include=text&part={part_artifact_id}")
	var lineErr *routeMixError
	if !errors.As(err, &lineErr) || lineErr.Line != 1 || !strings.Contains(lineErr.Reason, "different records") {
		t.Fatalf("conflicting record types: %v, want a refusal on line 1 naming the conflict", err)
	}
}

func TestAMixLineNamesAPollsSource(t *testing.T) {
	const question = "/api/v2/asks?source="
	const answers = "/api/v2/agents/"
	seed := &pollsSeed{
		QmapDocBlocks:       []string{"doc-blocks-1"},
		QmapDocCopies:       []string{"doc-copy-1"},
		QmapDocPlain:        []string{"doc-plain-1"},
		QmapAsk:             []string{"ask-1"},
		QmapComment:         []string{"comment-1"},
		QmapMessage:         []string{"message-1"},
		AnswersSessionEmpty: []string{"ses-lg-0001"},
		AnswersSessionFull:  []string{"ses-lg-0000"},
	}
	for _, tc := range []struct {
		hole, template, want string
		person               bool
	}{
		{"qmap_doc_blocks", question + "artifact:{qmap_doc_blocks}", question + "artifact:doc-blocks-1", true},
		{"qmap_doc_copies", question + "artifact:{qmap_doc_copies}", question + "artifact:doc-copy-1", true},
		{"qmap_doc_plain", question + "artifact:{qmap_doc_plain}", question + "artifact:doc-plain-1", true},
		{"qmap_ask", question + "ask:{qmap_ask}", question + "ask:ask-1", true},
		{"qmap_comment", question + "comment:{qmap_comment}", question + "comment:comment-1", true},
		{"qmap_message", question + "message:{qmap_message}", question + "message:message-1", true},
		{"answers_session_empty", answers + "{answers_session_empty}/answers?max_chars=8000", answers + "ses-lg-0001/answers?max_chars=8000", false},
		{"answers_session_full", answers + "{answers_session_full}/answers?max_chars=8000", answers + "ses-lg-0000/answers?max_chars=8000", false},
	} {
		t.Run(tc.hole, func(t *testing.T) {
			caller := "host agent"
			if tc.person {
				caller = "browser person"
			}
			mix, err := parseRouteMix("polls", "1 "+caller+" GET "+tc.template)
			if err != nil {
				t.Fatal(err)
			}
			for _, missing := range []*pollsSeed{nil, {}} {
				if err := checkRouteMixPolls(mix, missing); err == nil || !strings.Contains(err.Error(), "{"+tc.hole+"}") {
					t.Errorf("missing poll class: %v, want refusal naming {%s}", err, tc.hole)
				}
			}
			if err := checkRouteMixPolls(mix, seed); err != nil {
				t.Fatal(err)
			}
			if err := checkRouteMixSeed(mix, routeLoopSeed()); err == nil || !strings.Contains(err.Error(), "{"+tc.hole+"}") {
				t.Errorf("wrong kind of seed: %v, want refusal naming {%s}", err, tc.hole)
			}
			route := mix.pick(0.5)
			got := route.renderPolls(seedIssue{}, "LGA", seed, rand.New(rand.NewPCG(1, 2)), "")
			if got != tc.want || (route.Identity == identityPerson) != tc.person || !mix.usesPolls() {
				t.Errorf("request path=%q, person=%t, needs poll seed=%t; want %q, %t, true", got, route.Identity == identityPerson, mix.usesPolls(), tc.want, tc.person)
			}
		})
	}
}

func TestRouteMixKeepsConditionalAndTreeModes(t *testing.T) {
	t.Parallel()
	mix, err := parseRouteMix("test", "1 browser person GET-IF /api/v2/issues/{key}/events trees\n1 browser person GET /api/v2/issues/{key}/events trees")
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"browser GET-IF /api/v2/issues/{key}/events", "browser GET /api/v2/issues/{key}/events"} {
		rt := mix.Routes[i]
		if rt.Name != want || !rt.Trees || rt.Conditional != (i == 0) {
			t.Errorf("route %+v, want %s with trees and conditional=%t", rt, want, i == 0)
		}
	}
	if _, err := parseRouteMix("test", "1 browser person GET-IF /api/v2/issues/{key}/events\n1 browser person GET-IF /api/v2/issues/{key}/events trees"); err == nil {
		t.Fatal("one route name with different tree headers is accepted twice")
	}
}
