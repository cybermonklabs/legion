package main

import (
	"encoding/json"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

func TestTheCountOfLaterPagesIsReadAsTheRowsOwnReader(t *testing.T) {
	t.Parallel()
	var asked sync.Map
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Store(strings.Split(r.URL.Path, "/")[5]+" as "+r.Header.Get("X-Dispatch-User"), true)
		_, _ = io.WriteString(w, `{"items":[],"total":0}`)
	}))
	defer srv.Close()
	const paged = "?limit=200&offset={later_page}\n"
	mix, err := parseRouteMix("test", "1 cli agent GET /api/v2/issues/{key}/comments"+paged+"1 browser person GET /api/v2/issues/{key}/asks"+paged+
		"1 browser person:person-5 GET /api/v2/issues/{key}/artifacts"+paged)
	if err != nil {
		t.Fatal(err)
	}
	if err := mix.readLaterPages(t.Context(), newAPI(srv.URL, "token", 1), []seedIssue{{Key: "LGA-1", Project: "LGA"}}, []string{"reader-1"}, rand.New(rand.NewPCG(1, 1))); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"comments as ", "asks as reader-1", "artifacts as person-5"} {
		if _, sent := asked.LoadAndDelete(want); !sent {
			t.Errorf("the run did not count the pages of %q", want)
		}
	}
	asked.Range(func(other, _ any) bool { t.Errorf("the run counted the pages of %q too", other); return true })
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
	if err := mix.readLaterPages(t.Context(), a, issues, nil, nil); err != nil {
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
	if err := mix.readLaterPages(t.Context(), a, []seedIssue{issue("LGA-2"), issue("LGA-4")}, nil, nil); err != nil {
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
			"the step":       summarizeSent(st.pops, p.rs, 0, 1, 1),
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
		routesTable(&md, []stepData{{name: "one", sum: summary{Requests: summarizeSent(st.pops, p.rs, 0, 1, 1)}}})
		rows, want := md.String(), "(0/1; later pages "+num(float64(pages), 0)+")"
		if strings.Count(rows, want) != 2 || strings.Count(rows, "(0/1)") != len(p.routes.Routes)-2 {
			t.Errorf("TABLES.md holds\n%s\nwant %q at the two rows alone", rows, want)
		}
	}
}
