package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

var pageCaptureDir = filepath.Join("testdata", "page-scenario")

func readPageCapture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(pageCaptureDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type pageMapRead struct{ target, source, document string }

func TestPageScenarioKeepsCapturedRequestGraph(t *testing.T) {
	t.Parallel()

	mainTrace, candidateTrace := readPageCapture(t, "main/trace.json"), readPageCapture(t, "candidate/trace.json")
	committed := readPageCapture(t, "scenario.json")

	// The fixture is the capture's output unchanged: every digest SHA256SUMS lists is its file's
	// here, map-page-seed.json's the graph this loadgen seeds.
	sums := strings.Split(strings.TrimSpace(string(readPageCapture(t, "SHA256SUMS"))), "\n")
	if len(sums) != 5 {
		t.Fatalf("SHA256SUMS lists %d files, want the two traces, scenario.json, map-page-seed.json and manifest.json", len(sums))
	}
	for _, line := range sums {
		sum, name, ok := strings.Cut(line, "  ")
		if !ok {
			t.Fatalf("SHA256SUMS line %q is not <sha256>  <file>", line)
		}
		b := pageGraphJSON
		if name != "map-page-seed.json" {
			b = readPageCapture(t, name)
		}
		if got := sha256Hex(b); got != sum {
			t.Fatalf("%s has sha256 %s; the capture's SHA256SUMS says %s", name, got, sum)
		}
	}
	if got, want := sha256Hex(committed), "4a5df254519d659362658119993de1f7c1fe0873593409753350f6dc490be88a"; got != want {
		t.Fatalf("scenario.json has sha256 %s, want the frozen scenario's %s", got, want)
	}

	built, err := buildPageScenario(pageGraphJSON, mainTrace, candidateTrace, 1)
	if err != nil {
		t.Fatalf("build the scenario from the committed traces: %v", err)
	}
	b, err := marshalPageScenario(built)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, committed) {
		t.Fatalf("the builder wrote a scenario.json other than the committed one (sha256 %s, want %s)", sha256Hex(b), sha256Hex(committed))
	}

	graph, err := parsePageGraph(pageGraphJSON)
	if err != nil {
		t.Fatal(err)
	}
	trace := func(b []byte, arm string) pageTrace {
		t.Helper()
		tr, err := parsePageTrace(b, arm)
		if err != nil {
			t.Fatalf("%s trace: %v", arm, err)
		}
		if err := tr.checkIDs(graph); err != nil {
			t.Fatalf("%s trace: %v", arm, err)
		}
		return tr
	}
	mainArm, candidate := trace(mainTrace, "main"), trace(candidateTrace, "candidate")
	mapReads := func(tr pageTrace) []pageMapRead {
		t.Helper()
		var out []pageMapRead
		for _, r := range tr.Requests {
			path, query, _ := strings.Cut(r.URL, "?")
			if r.Method != http.MethodGet || path != pageQuestionMapPath {
				continue
			}
			q, err := url.ParseQuery(query)
			if err != nil {
				t.Fatalf("%s trace seq %d: %v", tr.Arm, r.Seq, err)
			}
			read := pageMapRead{target: tr.IDs[q.Get("id")], source: q.Get("kind")}
			var doc *string
			if err := json.Unmarshal(r.Document, &doc); err != nil {
				t.Fatalf("%s trace seq %d: document: %v", tr.Arm, r.Seq, err)
			}
			if doc != nil {
				read.document = tr.IDs[*doc]
			}
			out = append(out, read)
		}
		return out
	}
	if len(mainArm.Requests) != 78 || len(candidate.Requests) != 68 {
		t.Fatalf("the traces hold %d and %d requests, want the capture's 78 (main) and 68 (candidate)", len(mainArm.Requests), len(candidate.Requests))
	}
	wantMain := []pageMapRead{
		{"s_ask_q2", "ask", "A_spec"}, {"A_spec", "artifact", "A_spec"}, {"s_anchored_n1", "comment", "A_second"},
		{"s_message_q3", "message", "A_spec"}, {"s_comment_q1", "comment", "A_spec"},
		{"c23", "comment", "A_spec"}, {"c21", "comment", "A_spec"}, {"c19", "comment", "A_spec"},
		{"c17", "comment", "A_spec"}, {"c15", "comment", "A_spec"}, {"c13", "comment", "A_spec"},
		{"A_second", "artifact", "A_second"},
	}
	if got := mapReads(mainArm); !slices.Equal(got, wantMain) {
		t.Fatalf("main's map reads are\n%v\nwant the capture's 12\n%v", got, wantMain)
	}
	for _, w := range graph.Writes {
		if w.Binds != nil && !slices.Contains(wantMain, pageMapRead{w.ID, w.Kind, w.Binds.Document}) {
			t.Fatalf("main read no map of %s naming %s, the document the graph binds it to", w.ID, w.Binds.Document)
		}
	}
	wantCandidate := []pageMapRead{{"A_spec", "artifact", "A_spec"}, {"A_second", "artifact", "A_second"}}
	if got := mapReads(candidate); !slices.Equal(got, wantCandidate) {
		t.Fatalf("the candidate's map reads are %v, want the capture's two %v", got, wantCandidate)
	}

	s, err := parsePageScenario(committed, pageScenarioInputs{graph: pageGraphJSON, main: mainTrace, candidate: candidateTrace})
	if err != nil {
		t.Fatalf("the committed scenario: %v", err)
	}
	var scenarioReads []pageMapRead
	puts := 0
	for _, r := range s.Requests {
		if r.Method == http.MethodPut {
			puts++
			if r.Path != "/api/v1/me/issues/{A}/state" {
				t.Fatalf("request %d is PUT %s, want the capture's one PUT /api/v1/me/issues/{A}/state", r.Order, r.Path)
			}
		}
		if r.Target != nil {
			read := pageMapRead{target: *r.Target, source: *r.Source}
			if r.Document != nil {
				read.document = *r.Document
			}
			scenarioReads = append(scenarioReads, read)
		}
	}
	if len(s.Requests) != 40 || puts != 1 {
		t.Fatalf("the scenario replays %d requests, %d of them PUT, want the capture's 40 with one PUT", len(s.Requests), puts)
	}
	if !slices.Equal(scenarioReads, wantCandidate) {
		t.Fatalf("the scenario's map reads are %v, want the candidate's %v", scenarioReads, wantCandidate)
	}

	// Every request of the candidate that reached the server under /api/ is replayed, in send
	// order; every other is listed as not replayed, by its seq, and so is every socket.
	realIDs := map[string]string{}
	for id, syn := range candidate.IDs {
		if _, twice := realIDs[syn]; twice {
			t.Fatalf("the candidate's ids name %s twice, so a placeholder cannot be put back", syn)
		}
		realIDs[syn] = id
	}
	var replayed []pageTraceRequest
	skipped := map[int]bool{}
	for _, k := range s.NotReplayed {
		if k.Seq != nil {
			skipped[*k.Seq] = true
		}
	}
	for _, r := range candidate.Requests {
		if !*r.FromCache && strings.HasPrefix(r.URL, "/api/") {
			replayed = append(replayed, r)
		} else if !skipped[r.Seq] {
			t.Fatalf("candidate request seq %d (%s) is neither replayed nor listed as not replayed", r.Seq, r.URL)
		}
	}
	if len(replayed) != len(s.Requests) || len(skipped)+len(replayed) != len(candidate.Requests) || len(s.NotReplayed)-len(skipped) != len(candidate.Sockets) {
		t.Fatalf("the scenario replays %d and lists %d (%d with a seq) as not replayed; the candidate sent %d requests under /api/ that reached the server, %d in all, and opened %d sockets",
			len(s.Requests), len(s.NotReplayed), len(skipped), len(replayed), len(candidate.Requests), len(candidate.Sockets))
	}
	paths := map[string]int{}
	for i, r := range s.Requests {
		tr := replayed[i]
		address, err := renderPagePath(r.Path, realIDs)
		switch {
		case err != nil:
			t.Fatalf("request %d: %v", i, err)
		case r.Method != tr.Method || address != tr.URL:
			t.Fatalf("request %d is %s %s, %s with the trace's ids; the candidate's request %d is %s %s", i, r.Method, r.Path, address, tr.Seq, tr.Method, tr.URL)
		case r.OffsetMs != roundPageMs(tr.StartMs-candidate.NavigationStartMs):
			t.Fatalf("request %d has offset_ms %v; the candidate started it %v ms after the navigation", i, r.OffsetMs, tr.StartMs-candidate.NavigationStartMs)
		case tr.Status == nil && r.Status != 0, tr.Status != nil && r.Status != *tr.Status:
			t.Fatalf("request %d has status %d; the candidate's was %v", i, r.Status, tr.Status)
		}
		paths[r.Method+" "+r.Path]++
		from := candidate.NavigationStartMs
		if r.After >= 0 {
			from = *replayed[r.After].EndMs
		}
		if from > tr.StartMs || r.DelayMs != roundPageMs(tr.StartMs-from) {
			t.Fatalf("request %d is after %d with delay_ms %v; the candidate started it at %v ms, %v ms after that", i, r.After, r.DelayMs, tr.StartMs, tr.StartMs-from)
		}
		for j, prior := range replayed[:i] {
			if prior.EndMs != nil && *prior.EndMs > from && *prior.EndMs <= tr.StartMs {
				t.Fatalf("request %d is after %d, and request %d was answered later, at %v ms, still before it started at %v ms", i, r.After, j, *prior.EndMs, tr.StartMs)
			}
		}
	}
	for _, repeated := range []string{"GET /api/v1/asks/{q1}", "GET /api/v1/asks/{q2}", "GET /api/v1/asks/{q3}", "GET /api/v1/asks/{n1}", "GET /api/v1/me/state"} {
		if paths[repeated] != 2 {
			t.Fatalf("the scenario reads %s %d times, want the capture's two", repeated, paths[repeated])
		}
	}

	// The fixed schedule: ten clients, each with its own User-Agent and person, at thirty openings
	// a minute apart from 30 s into the window.
	if len(s.Clients) != 10 || len(s.Openings) != 30 {
		t.Fatalf("the scenario has %d clients and %d openings, want 10 and 30", len(s.Clients), len(s.Openings))
	}
	for i, c := range s.Clients {
		want := pageScenarioClient{ID: fmt.Sprintf("client-%02d", i), UserAgent: fmt.Sprintf("dispatch-map-scenario/client-%02d", i), Name: fmt.Sprintf("map-client-%02d", i)}
		if c != want {
			t.Fatalf("client %d is %+v, want %+v", i, c, want)
		}
	}
	for k, o := range s.Openings {
		if o.K != k || o.OffsetS != 30+60*k {
			t.Fatalf("opening %d is %+v, want k=%d at %d s", k, o, k, 30+60*k)
		}
	}

	// The reader takes the committed scenario against the traces and a seed's page key, and
	// refuses a copy with one field broken.
	page := readPollFixture(t).Page
	in := pageScenarioInputs{graph: pageGraphJSON, page: page, main: mainTrace, candidate: candidateTrace}
	if _, err := parsePageScenario(committed, in); err != nil {
		t.Fatalf("the committed scenario against the traces and a seed's page key: %v", err)
	}
	lacking := *page
	lacking.IDs = maps.Clone(page.IDs)
	delete(lacking.IDs, "q2")
	for _, c := range []struct {
		name  string
		edit  func(s map[string]any)
		page  *pollsPageSeed
		error string
	}{
		{"another schema", func(s map[string]any) { s["schema"] = 2 }, page, "schema 2, want 1"},
		{"a wrong trace digest", func(s map[string]any) {
			s["captures"].(map[string]any)["candidate"].(map[string]any)["trace_sha256"] = sha256Hex(mainTrace)
		}, page, "captures.candidate.trace_sha256 " + sha256Hex(mainTrace) + " is not the sha256 of the candidate trace given"},
		{"a placeholder the seed's page.ids lacks", func(map[string]any) {}, &lacking, "names {q2}, which the polls seed's page.ids lacks"},
		{"an empty requests", func(s map[string]any) { s["requests"] = []any{} }, page, "requests is empty"},
		{"an id outside a placeholder", func(s map[string]any) {
			s["requests"].([]any)[5].(map[string]any)["path"] = "/api/v1/issues/CORE-1"
		}, page, "request 5 holds CORE-1 outside a {synthetic id}"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dec := json.NewDecoder(bytes.NewReader(committed))
			dec.UseNumber()
			var s map[string]any
			if err := dec.Decode(&s); err != nil {
				t.Fatal(err)
			}
			c.edit(s)
			broken, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			in := in
			in.page = c.page
			_, err = parsePageScenario(broken, in)
			if err == nil || !strings.Contains(err.Error(), c.error) {
				t.Fatalf("the reader answered %v for %s, want a refusal naming %q", err, c.name, c.error)
			}
		})
	}
}

type pageStandInRequest struct {
	method, path, query                          string
	agent, cookie, user, origin, validator, kind string
	body                                         string
}

type pageReplayTransport func(*http.Request) (*http.Response, error)

func (f pageReplayTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPageScenarioAccountsForEveryScheduledRequest(t *testing.T) {
	t.Parallel()

	ps := readPollFixture(t)
	ids := ps.Page.IDs
	requests := []pageScenarioRequest{
		{Method: "GET", Path: "/api/v1/issues/{A}", After: -1},
		{Method: "GET", Path: "/api/v1/references/questions?id={A_spec}&kind=artifact", After: 0, DelayMs: 5,
			Target: new("A_spec"), Source: new("artifact"), Document: new("A_spec")},
		{Method: "GET", Path: "/api/v1/asks/{q1}", After: 0, DelayMs: 5},
		{Method: "PUT", Path: "/api/v1/me/issues/{A}/state", After: 0, DelayMs: 10},
		{Method: "GET", Path: "/api/v1/asks/{q2}", After: 0, DelayMs: 5},
		{Method: "GET", Path: "/api/v1/issues/{A}/comments", After: 4},
		{Method: "GET", Path: "/api/v1/people/{me}", After: 0, DelayMs: 5},
		{Method: "GET", Path: "/api/v1/agents/{writer}/answers?viewer={me}", After: 6, DelayMs: 5},
	}
	for i := range requests {
		requests[i].Order = i
	}
	scenario := &pageScenario{
		Schema: pageScenarioSchema, GraphSHA256: sha256Hex(pageGraphJSON), Seed: 1,
		Captures: pageScenarioCaptures{
			Main:      pageScenarioCapture{Commit: strings.Repeat("a", 40), TraceSHA256: strings.Repeat("b", 64), Requests: 9},
			Candidate: pageScenarioCapture{Commit: strings.Repeat("c", 40), TraceSHA256: strings.Repeat("d", 64), Requests: 8},
		},
		Replayed: "candidate", Clients: pageScenarioClients(), Openings: pageScenarioOpenings(),
		Requests: requests, NotReplayed: []pageScenarioSkip{},
	}
	scenarioBytes := mustPageScenarioJSON(scenario)
	scenarioPath := filepath.Join(t.TempDir(), "scenario.json")
	if err := os.WriteFile(scenarioPath, scenarioBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	setup, err := readPageReplaySetup(scenarioPath, ps, "v13")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		late     bool
		openings []pageReplayOpening
	}{
		{"each transition of a request is accounted", false, []pageReplayOpening{{k: 0, at: 50 * time.Millisecond}, {k: 1, at: 600 * time.Millisecond}}},
		{"an opening that misses its schedule sets the step aside", true, []pageReplayOpening{{k: 0, at: 0}, {k: 1, at: 700 * time.Millisecond}, {k: 2, at: 1500 * time.Millisecond}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const origin = "http://dispatch.example"
				var mu sync.Mutex
				var seen []pageStandInRequest
				a := &api{base: origin, token: "token", people: standInPeople(origin, setup.clientNames()...),
					client: &http.Client{Transport: pageReplayTransport(func(req *http.Request) (*http.Response, error) {
						var body []byte
						if req.Body != nil {
							body, _ = io.ReadAll(req.Body)
							_ = req.Body.Close()
						}
						mu.Lock()
						seen = append(seen, pageStandInRequest{method: req.Method, path: req.URL.Path, query: req.URL.RawQuery,
							agent: req.Header.Get("User-Agent"), cookie: req.Header.Get("Cookie"), user: req.Header.Get("X-Dispatch-User"),
							origin: req.Header.Get("Origin"), validator: req.Header.Get("If-None-Match"), kind: req.Header.Get("Content-Type"), body: string(body)})
						mu.Unlock()
						switch req.URL.Path {
						case pageQuestionMapPath:
							return &http.Response{StatusCode: http.StatusNotModified, Body: http.NoBody}, nil
						case "/api/v1/asks/" + ids["q1"]:
							return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(strings.NewReader(`{"code":"INTERNAL"}`))}, nil
						case "/api/v1/asks/" + ids["q2"]:
							<-req.Context().Done()
							return nil, req.Context().Err()
						default:
							return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
						}
					})}}
				start := time.Now()
				winStart, winEnd := start, start.Add(1200*time.Millisecond)
				if tc.late {
					winStart, winEnd = start.Add(-500*time.Millisecond), start.Add(900*time.Millisecond)
				}
				replay := newPageReplay(setup, tc.openings, log.New(io.Discard, "", 0))
				var inflight atomic.Int64
				if !tc.late {
					inflight.Store(maxRequestsInFlight)
				}
				done := replay.run(t.Context(), a, &inflight, winStart, winEnd)
				if !tc.late {
					time.Sleep(100 * time.Millisecond)
					synctest.Wait()
					inflight.Add(-maxRequestsInFlight)
				}
				<-done
				dir := t.TempDir()
				replay.write(dir)
				raw, err := os.ReadFile(filepath.Join(dir, pageScenarioSummaryFile))
				if err != nil {
					t.Fatal(err)
				}
				var sum pageScenarioSummary
				if err := decodeStrictJSON(raw, &sum); err != nil {
					t.Fatal(err)
				}
				if sum.ScenarioSHA256 != sha256Hex(scenarioBytes) || sum.CheckVersion != "v13" || !sum.WindowStart.Equal(winStart) {
					t.Fatalf("replay identity = %+v", sum)
				}
				if len(sum.Clients) != 10 {
					t.Fatalf("recorded %d clients, want 10", len(sum.Clients))
				}
				for i, client := range sum.Clients {
					if client.ID != fmt.Sprintf("client-%02d", i) || client.UserAgent != "dispatch-map-scenario/"+client.ID ||
						client.Login != fmt.Sprintf("map-client-%02d@loadtest.test", i) || len(client.Openings) != len(tc.openings) {
						t.Fatalf("client %d = %+v", i, client)
					}
					want := []pageScenarioOpeningSummary{
						{K: 0, ScheduledOffsetS: 0.05, ActualOffsetS: 0.05, Scheduled: 8, Dropped: 8},
						{K: 1, ScheduledOffsetS: 0.6, ActualOffsetS: 0.6, Scheduled: 8, Sent: 7, Answered: 6, Failed: 4, NotModified: 1},
					}
					if tc.late {
						want = []pageScenarioOpeningSummary{
							{K: 0, ScheduledOffsetS: 0, ActualOffsetS: 0.5, Scheduled: 8, Sent: 7, Answered: 6, Failed: 4, NotModified: 1},
							{K: 1, ScheduledOffsetS: 0.7, ActualOffsetS: 0.7, Scheduled: 8, Sent: 7, Answered: 6, Failed: 4, NotModified: 1},
							{K: 2, ScheduledOffsetS: 1.5, ActualOffsetS: 1.4, Scheduled: 8, Failed: 8},
						}
					}
					if !slices.Equal(client.Openings, want) {
						t.Fatalf("%s openings = %+v, want %+v", client.ID, client.Openings, want)
					}
					scheduled, sent, dropped, answered := 16, 7, 8, 6
					if tc.late {
						scheduled, sent, dropped, answered = 24, 14, 0, 12
					}
					if client.Scheduled != scheduled || client.Sent != sent || client.Dropped != dropped || client.Answered != answered {
						t.Fatalf("%s totals = %+v", client.ID, client)
					}
				}
				if tc.late {
					if sum.SetAside == nil || !strings.Contains(sum.SetAside.Why, "20 of its 30 client openings missed their time") ||
						!strings.Contains(sum.SetAside.Why, "client-00's opening k=0") {
						t.Fatalf("late openings set aside = %+v", sum.SetAside)
					}
				} else if sum.SetAside != nil {
					t.Fatalf("on-time openings were set aside: %+v", sum.SetAside)
				}
				wantRoutes := map[string]pageScenarioRouteSummary{
					"GET /api/v1/issues/{A}":              {20, 10, 10},
					"GET /api/v1/references/questions":    {20, 10, 10},
					"GET /api/v1/asks/{q1}":               {20, 10, 10},
					"PUT /api/v1/me/issues/{A}/state":     {20, 10, 10},
					"GET /api/v1/asks/{q2}":               {20, 10, 0},
					"GET /api/v1/issues/{A}/comments":     {20, 0, 0},
					"GET /api/v1/people/{me}":             {20, 10, 10},
					"GET /api/v1/agents/{writer}/answers": {20, 10, 10},
				}
				if tc.late {
					for key, counts := range wantRoutes {
						counts.Scheduled = 30
						counts.Sent *= 2
						counts.Answered *= 2
						wantRoutes[key] = counts
					}
				}
				if !maps.Equal(sum.Routes, wantRoutes) {
					t.Fatalf("routes = %+v, want %+v", sum.Routes, wantRoutes)
				}
				mu.Lock()
				got := slices.Clone(seen)
				mu.Unlock()
				wantSent := 70
				if tc.late {
					wantSent = 140
				}
				if len(got) != wantSent {
					t.Fatalf("transport saw %d requests, want %d", len(got), wantSent)
				}
				perClient := map[string]int{}
				for _, req := range got {
					name := strings.TrimPrefix(req.cookie, sessionCookie+"=c-")
					login := name + "@loadtest.test"
					perClient[name]++
					if req.agent != "dispatch-map-scenario/client-"+strings.TrimPrefix(name, "map-client-") || req.user != "" || req.validator != "" {
						t.Fatalf("scenario identity or validator = %+v", req)
					}
					if req.method == http.MethodPut && (req.origin != origin || req.kind != "application/json" || req.body != "{}") {
						t.Fatalf("scenario write = %+v", req)
					}
					if req.method == http.MethodGet && (req.origin != "" || req.body != "") {
						t.Fatalf("scenario read = %+v", req)
					}
					switch req.path {
					case "/api/v1/issues/CORE-1", pageQuestionMapPath, "/api/v1/asks/" + ids["q1"], "/api/v1/me/issues/CORE-1/state", "/api/v1/asks/" + ids["q2"]:
					case "/api/v1/people/" + login:
					case "/api/v1/agents/" + ps.Page.Writer + "/answers":
						if req.query != "viewer="+strings.ReplaceAll(login, "@", "%40") {
							t.Fatalf("scenario viewer = %q", req.query)
						}
					default:
						t.Fatalf("unexpected scenario path: %+v", req)
					}
					if req.path == pageQuestionMapPath && req.query != "id="+ids["A_spec"]+"&kind=artifact" {
						t.Fatalf("scenario map query = %q", req.query)
					}
				}
				for _, name := range setup.clientNames() {
					if perClient[name] != wantSent/10 {
						t.Fatalf("%s sent %d requests, want %d", name, perClient[name], wantSent/10)
					}
				}
			})
		})
	}
}

func TestAPageScenarioRunLeavesTheMixSummaryShapeUnchanged(t *testing.T) {
	t.Parallel()

	routes, err := parseRouteMix("shape-test", strings.Join([]string{
		"1 browser person GET /api/v1/issues/{key}",
		"3 pod agent GET /api/v1/artifacts/{artifact_id}/text",
	}, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	var scenarioSent atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Header.Get("User-Agent"), "dispatch-map-scenario/") {
			scenarioSent.Add(1)
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	scenarioPath := filepath.Join(pageCaptureDir, "scenario.json")
	setup, err := readPageReplaySetup(scenarioPath, readPollFixture(t), pageScenarioUnapproved)
	if err != nil {
		t.Fatalf("readPageReplaySetup: %v", err)
	}
	var names []string
	for i := range personCount {
		names = append(names, personName(i))
	}
	people := standInPeople(srv.URL, slices.Concat(names, setup.clientNames())...)

	files := func(t *testing.T, scenario bool) (summaryJSON, arrivalsJSON, metaJSON []byte) {
		t.Helper()
		cfg := runConfig{sessions: 8, requests: 100, duration: time.Second, routes: routes, rngSeed: 7, signin: signInCookie,
			out: t.TempDir(), ep: endpoints{dispatch: srv.URL, pg: "postgres://127.0.0.1:1/loadtest?sslmode=disable", pids: map[string]int{}}, args: []string{"-requests=100"}}
		if scenario {
			cfg.pageScenario, cfg.signInExtra = setup, setup.clientNames()
			cfg.args = append([]string{"-page-scenario=" + scenarioPath}, cfg.args...)
		}
		lg := log.New(io.Discard, "", 0)
		ctx := context.Background()
		meta := collectMeta(ctx, cfg, lg)
		st := newStep(cfg, signInSeedFixture(), lg, 1)
		st.people = people
		a := newAPI(srv.URL, "token", 64)
		a.people = people
		if scenario {
			st.page = newPageReplay(setup, []pageReplayOpening{{k: 0, at: 0}}, lg)
		}
		st.openWindow(time.Now())
		meta.Start, meta.WindowStart, meta.WindowEnd = st.start, st.winStart, st.winEnd
		for _, done := range st.startGenerators(ctx, a) {
			testwait.Receive(t, "a generator's end", done)
		}
		ns := &natsSessions{receipts: newCollector[receipt](0)}
		live := &dashboard{sockets: &liveSockets{}, frames: newCollector[liveFrame](0)}
		pr := &probes{smp: newSampler(cfg.ep), lp: &lockProbe{}, ls: &lockSampler{}, acc: newAcceptSampler(srv.URL),
			xs: &xactSampler{tr: newXactTracker(0)}}
		sum := st.buildSummary(ns, nil, &registrar{}, live, nil, pr)
		if summaryJSON, err = json.Marshal(sum); err != nil {
			t.Fatal(err)
		}
		if arrivalsJSON, err = os.ReadFile(filepath.Join(cfg.out, "arrivals.json")); err != nil {
			t.Fatal(err)
		}
		if metaJSON, err = json.Marshal(meta); err != nil {
			t.Fatal(err)
		}
		if sum.Requests.Sent == 0 {
			t.Fatal("the mix sent no request")
		}
		return summaryJSON, arrivalsJSON, metaJSON
	}

	plainSummary, plainArrivals, plainMeta := files(t, false)
	if n := scenarioSent.Load(); n != 0 {
		t.Fatalf("the step without the scenario sent %d scenario requests", n)
	}
	scenarioSummary, scenarioArrivals, scenarioMeta := files(t, true)
	if n := scenarioSent.Load(); n == 0 {
		t.Fatal("the step with the scenario sent no scenario request, so the shapes compare nothing")
	}
	for _, c := range []struct {
		name               string
		without, withScene []byte
	}{
		{"summary.json", plainSummary, scenarioSummary},
		{"arrivals.json", plainArrivals, scenarioArrivals},
		{"meta.json", plainMeta, scenarioMeta},
	} {
		without, with := jsonKeyPaths(t, c.without), jsonKeyPaths(t, c.withScene)
		if added, removed := setMinus(with, without), setMinus(without, with); len(added)+len(removed) > 0 {
			t.Errorf("%s with the page scenario has the key paths %q that the step without it has not, and lacks %q", c.name, added, removed)
		}
	}
}

func jsonKeyPaths(t *testing.T, b []byte) map[string]bool {
	t.Helper()
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	paths := map[string]bool{}
	var walk func(path string, v any)
	walk = func(path string, v any) {
		paths[path] = true
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				walk(path+"."+k, e)
			}
		case []any:
			for _, e := range x {
				walk(path+"[]", e)
			}
		}
	}
	walk("$", v)
	return paths
}

func setMinus(a, b map[string]bool) []string {
	var out []string
	for p := range a {
		if !b[p] {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}
