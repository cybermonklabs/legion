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
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pageCaptureDir is the paired capture of the question page that capture-pages.sh made, its
// files copied unchanged: each arm's trace.json, the scenario.json loadgen page-scenario-build
// wrote of them, manifest.json and SHA256SUMS.
var pageCaptureDir = filepath.Join("testdata", "page-scenario")

func readPageCapture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(pageCaptureDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// pageMapRead is one question-map read as the graph names it: its target, its kind and the
// document its answer named ("" for none).
type pageMapRead struct{ target, source, document string }

// TestPageScenarioKeepsCapturedRequestGraph: from the real paired capture, the builder run on the
// committed traces and graph writes the committed scenario.json byte for byte. Each arm's
// question-map reads name, through the trace's ids, the documents the graph binds: on main
// each explicit source's map its own bound document, on the candidate the two documents' maps
// alone, which the scenario carries as its map reads' target, source and document. The scenario's
// requests are the candidate's requests that reached the server under /api/, in send order, each
// with the trace's address (its placeholders put back by the trace's ids), its offset from the
// opening, its delay from the answer the page last had before it started, and every repeated read
// kept; every other request and socket is listed as not replayed. The clients and openings are the
// fixed ten clients at thirty openings. A copy with one field broken is refused for each of:
// another schema, a wrong trace digest, a placeholder the seed's page.ids lacks, an empty
// requests and an id outside a placeholder.
func TestPageScenarioKeepsCapturedRequestGraph(t *testing.T) {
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
	page := pollsTestSeedFixture(t).Page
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

// pageStandInRequest is what the stand-in Dispatch saw of one scenario request.
type pageStandInRequest struct {
	method, path, query                          string
	agent, cookie, user, origin, validator, kind string
	body                                         string
}

// pageReplayRig is one replay of TestPageScenarioAccountsForEveryScheduledRequest on a fake clock:
// the test moves fake past each wait once the replay has armed it, holds the in-flight cap through
// inflight, and reads the replay's log in logged.
type pageReplayRig struct {
	t        *testing.T
	fake     *clocktest.Fake
	inflight atomic.Int64
	logged   logtest.Buffer
	// seen is how many requests the stand-in has seen in this replay.
	seen func() int
}

// at moves the fake to at once n timers are pending there: the waits of the openings, or of the
// requests, due then.
func (g *pageReplayRig) at(what string, at time.Time, n int) {
	g.t.Helper()
	g.fake.AwaitArmedCountAt(g.t, what, at, n)
	g.fake.Set(at)
}

// settled waits until the stand-in has seen sent requests and inFlight of them are still in
// flight, every other one answered.
func (g *pageReplayRig) settled(what string, sent, inFlight int) {
	g.t.Helper()
	testwait.Until(g.t, what, func() (int, bool) {
		n := g.seen()
		return n, n == sent && g.inflight.Load() == int64(inFlight)
	})
}

// TestPageScenarioAccountsForEveryScheduledRequest: the scenario-summary.json a replay writes
// accounts for every request it scheduled, for every client and opening, through each transition:
// a request the in-flight cap refuses at its turn is dropped and keeps its schedule; one sent and
// answered is answered, and failed where the answer is outside 2xx, a 304 counted as not modified
// too; one still in flight at the window's end is sent and failed, not answered; and one whose
// turn the window's end came before is failed, never left out. Each request reaches the server
// as its client's signed-in person, by cookie, with its fixed User-Agent and no validator, a write
// with the server's Origin and the empty JSON object; {me} is the client's login and {writer} the
// seed's writer. Each route sums its requests over the clients and openings. An opening opened
// late, or never opened because the window ended first, sets the step aside, naming it, and its
// requests are still accounted. The replay runs on a clocktest.Fake, which the test moves to each
// opening, each request's turn and the window's end once the replay has armed its waits, so each
// opening's actual offset is exact.
func TestPageScenarioAccountsForEveryScheduledRequest(t *testing.T) {
	ps := pollsTestSeedFixture(t)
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
	scenarioPath := filepath.Join(t.TempDir(), "scenario.json")
	if err := os.WriteFile(scenarioPath, mustPageScenarioJSON(&pageScenario{
		Schema: pageScenarioSchema, GraphSHA256: sha256Hex(pageGraphJSON), Seed: 1,
		Captures: pageScenarioCaptures{
			Main:      pageScenarioCapture{Commit: strings.Repeat("a", 40), TraceSHA256: strings.Repeat("b", 64), Requests: 9},
			Candidate: pageScenarioCapture{Commit: strings.Repeat("c", 40), TraceSHA256: strings.Repeat("d", 64), Requests: 8},
		},
		Replayed: "candidate", Clients: pageScenarioClients(), Openings: pageScenarioOpenings(),
		Requests: requests, NotReplayed: []pageScenarioSkip{},
	}), 0o644); err != nil {
		t.Fatal(err)
	}
	setup, err := readPageReplaySetup(scenarioPath, ps, "v13")
	if err != nil {
		t.Fatalf("readPageReplaySetup: %v", err)
	}
	scenarioBytes, err := os.ReadFile(scenarioPath)
	if err != nil {
		t.Fatal(err)
	}

	// The stand-in answers each request by its route: the map read 304, q1's ask 500, q2's ask
	// never, until its client gives up, and every other route 200.
	var mu sync.Mutex
	var seen []pageStandInRequest
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, pageStandInRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery,
			agent: r.Header.Get("User-Agent"), cookie: r.Header.Get("Cookie"), user: r.Header.Get("X-Dispatch-User"),
			origin: r.Header.Get("Origin"), validator: r.Header.Get("If-None-Match"), kind: r.Header.Get("Content-Type"), body: string(body)})
		mu.Unlock()
		switch r.URL.Path {
		case pageQuestionMapPath:
			w.WriteHeader(http.StatusNotModified)
		case "/api/v1/asks/" + ids["q1"]:
			http.Error(w, `{"code":"INTERNAL"}`, http.StatusInternalServerError)
		case "/api/v1/asks/" + ids["q2"]:
			select {
			case <-r.Context().Done():
			case <-release:
			}
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	a := newAPI(srv.URL, "token", 64)
	a.people = standInPeople(srv.URL, setup.clientNames()...)

	// replay runs the scenario at openings over the window from winStart to winEnd on a fake clock
	// that stands at start, which drive moves, and reads back the scenario-summary.json it writes.
	replay := func(t *testing.T, openings []pageReplayOpening, start, winStart, winEnd time.Time, drive func(g *pageReplayRig)) (pageScenarioSummary, map[string]any, *pageReplayRig) {
		t.Helper()
		mu.Lock()
		seen = nil
		mu.Unlock()
		g := &pageReplayRig{t: t, fake: clocktest.New(start), seen: func() int {
			mu.Lock()
			defer mu.Unlock()
			return len(seen)
		}}
		r := newPageReplay(setup, openings, g.fake, log.New(&g.logged, "", 0))
		done := r.run(context.Background(), a, &g.inflight, winStart, winEnd)
		drive(g)
		testwait.Receive(t, "the replay's end", done)
		dir := t.TempDir()
		r.write(dir)
		b, err := os.ReadFile(filepath.Join(dir, pageScenarioSummaryFile))
		if err != nil {
			t.Fatal(err)
		}
		var sum pageScenarioSummary
		if err := decodeStrictJSON(b, &sum); err != nil {
			t.Fatalf("%s: %v", pageScenarioSummaryFile, err)
		}
		var raw map[string]any
		if err := json.Unmarshal(b, &raw); err != nil {
			t.Fatal(err)
		}
		if sum.ScenarioSHA256 != sha256Hex(scenarioBytes) || sum.CheckVersion != "v13" || !sum.WindowStart.Equal(winStart) {
			t.Fatalf("%s names scenario %s, check %s and window start %s; want %s, v13 and %s",
				pageScenarioSummaryFile, sum.ScenarioSHA256, sum.CheckVersion, sum.WindowStart, sha256Hex(scenarioBytes), winStart)
		}
		if len(sum.Clients) != 10 {
			t.Fatalf("%s lists %d clients, want the scenario's ten", pageScenarioSummaryFile, len(sum.Clients))
		}
		for i, c := range sum.Clients {
			if c.ID != fmt.Sprintf("client-%02d", i) || c.UserAgent != "dispatch-map-scenario/"+c.ID || c.Login != fmt.Sprintf("map-client-%02d@loadtest.test", i) {
				t.Fatalf("client %d is %s, %s, %s", i, c.ID, c.UserAgent, c.Login)
			}
			if len(c.Openings) != len(openings) {
				t.Fatalf("%s lists %d openings, want %d", c.ID, len(c.Openings), len(openings))
			}
			var total pageScenarioOpeningSummary
			for o, op := range c.Openings {
				if op.K != openings[o].k || op.ScheduledOffsetS != openings[o].at.Seconds() || op.Scheduled != len(requests) {
					t.Fatalf("%s's opening %d is k=%d due at %v s with %d scheduled, want k=%d at %v s with every request, %d",
						c.ID, o, op.K, op.ScheduledOffsetS, op.Scheduled, openings[o].k, openings[o].at.Seconds(), len(requests))
				}
				total.Scheduled, total.Sent, total.Dropped, total.Answered = total.Scheduled+op.Scheduled, total.Sent+op.Sent, total.Dropped+op.Dropped, total.Answered+op.Answered
			}
			if c.Scheduled != total.Scheduled || c.Sent != total.Sent || c.Dropped != total.Dropped || c.Answered != total.Answered {
				t.Fatalf("%s's totals are %d scheduled, %d sent, %d dropped and %d answered; its openings sum to %+v", c.ID, c.Scheduled, c.Sent, c.Dropped, c.Answered, total)
			}
		}
		return sum, raw, g
	}

	// wantOpening checks every client's opening o against want, its actual offset among the rest.
	wantOpening := func(t *testing.T, sum pageScenarioSummary, o int, want pageScenarioOpeningSummary) {
		t.Helper()
		for _, c := range sum.Clients {
			if got := c.Openings[o]; got != want {
				t.Fatalf("%s's opening k=%d is\n%+v\nwant\n%+v", c.ID, got.K, got, want)
			}
		}
	}
	ms := time.Millisecond
	// Of each opening that ran with the cap open: requests 0, 3, 6 and 7 answered 200, 1 answered
	// 304 and 2 answered 500, both failed; 4 still in flight at the window's end, failed, and 5,
	// after it, never sent, failed.
	ran := func(k int, at time.Duration, actual float64) pageScenarioOpeningSummary {
		return pageScenarioOpeningSummary{K: k, ScheduledOffsetS: at.Seconds(), ActualOffsetS: actual, Scheduled: 8, Sent: 7, Answered: 6, Failed: 4, NotModified: 1}
	}
	// runOpening moves the fake through an opening at open whose ten clients send every request
	// with the cap open: request 0 at the opening; 1, 2, 4 and 6 5 ms after its answer; 3 10 ms
	// after it and 7 5 ms after 6's answer. It returns once the stand-in has seen sent requests and
	// inFlight of them, the requests 4, are still in flight.
	runOpening := func(g *pageReplayRig, k int, open time.Time, sent, inFlight int) {
		g.t.Helper()
		g.at(fmt.Sprintf("requests 1, 2, 4 and 6 of opening %d, after request 0's answer", k), open.Add(5*ms), 40)
		g.at(fmt.Sprintf("requests 3 and 7 of opening %d", k), open.Add(10*ms), 20)
		g.settled(fmt.Sprintf("opening %d's requests at the stand-in, request 4 alone still in flight", k), sent, inFlight)
	}

	t.Run("each transition of a request is accounted", func(t *testing.T) {
		start := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
		openings := []pageReplayOpening{{k: 0, at: 50 * ms}, {k: 1, at: 600 * ms}}
		winEnd := start.Add(1200 * ms)
		sum, raw, g := replay(t, openings, start, start, winEnd, func(g *pageReplayRig) {
			// Opening 0, while the cap is held: each request is dropped at its turn, request 0 at
			// the opening, 1, 2, 4 and 6 5 ms after it (5 at once after 4), 3 10 ms after it and 7
			// 5 ms after 6.
			g.inflight.Store(maxRequestsInFlight)
			g.at("the ten clients' waits for opening 0", start.Add(50*ms), 10)
			g.at("requests 1, 2, 4 and 6 of opening 0, after request 0's drop", start.Add(55*ms), 40)
			g.at("requests 3 and 7 of opening 0", start.Add(60*ms), 20)
			logtest.AwaitLogged(t, &g.logged, "opening 0's end", "opening k=0", "80 requests scheduled, 0 sent, 80 dropped at the in-flight cap")
			g.inflight.Add(-maxRequestsInFlight)
			// Opening 1, with the cap open.
			g.at("the ten clients' waits for opening 1", start.Add(600*ms), 10)
			runOpening(g, 1, start.Add(600*ms), 70, 10)
			// The window's end: request 4 is still in flight, and request 5, after it, never had
			// its turn.
			g.at("the window's end", winEnd, 1)
		})

		if raw["set_aside"] != nil {
			t.Fatalf("set_aside is %v, want null: every opening was on time", raw["set_aside"])
		}
		wantKeys := func(what string, m map[string]any, want ...string) {
			t.Helper()
			if got := slices.Sorted(maps.Keys(m)); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
				t.Fatalf("%s holds the keys %q, want %q", what, got, want)
			}
		}
		wantKeys(pageScenarioSummaryFile, raw, "scenario_sha256", "check_version", "window_start", "clients", "routes", "set_aside")
		client := raw["clients"].([]any)[0].(map[string]any)
		wantKeys("a client", client, "id", "user_agent", "login", "openings", "scheduled", "sent", "dropped", "answered")
		wantKeys("an opening", client["openings"].([]any)[0].(map[string]any),
			"k", "scheduled_offset_s", "actual_offset_s", "scheduled", "sent", "dropped", "answered", "failed", "not_modified")
		wantKeys("a route", raw["routes"].(map[string]any)["GET /api/v1/issues/{A}"].(map[string]any), "scheduled", "sent", "answered")

		// Opening 0 came while the cap was held: every request dropped at its turn, its schedule
		// kept. Opening 1 came with the cap open. Each opened at its time.
		wantOpening(t, sum, 0, pageScenarioOpeningSummary{K: 0, ScheduledOffsetS: 0.05, ActualOffsetS: 0.05, Scheduled: 8, Dropped: 8})
		wantOpening(t, sum, 1, ran(1, 600*ms, 0.6))
		for _, c := range sum.Clients {
			if c.Scheduled != 16 || c.Sent != 7 || c.Dropped != 8 || c.Answered != 6 {
				t.Fatalf("%s scheduled %d, sent %d, dropped %d and answered %d; want 16, 7, 8 and 6", c.ID, c.Scheduled, c.Sent, c.Dropped, c.Answered)
			}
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
		if !maps.Equal(sum.Routes, wantRoutes) {
			t.Fatalf("routes are\n%v\nwant\n%v", sum.Routes, wantRoutes)
		}
		if lines := g.logged.Lines("opening k=1"); !strings.Contains(lines, "80 requests scheduled, 70 sent, 0 dropped at the in-flight cap, 60 answered, 40 failed (10 of them 304)") {
			t.Fatalf("the replay logged opening 1 as %q, want its ten clients' counts", lines)
		}

		// What the server saw: each sent request once, as its client.
		mu.Lock()
		got := slices.Clone(seen)
		mu.Unlock()
		if len(got) != 70 {
			t.Fatalf("the server saw %d requests, want the 7 each client sent at opening 1", len(got))
		}
		perClient := map[string]int{}
		for _, r := range got {
			name := strings.TrimPrefix(r.cookie, sessionCookie+"=c-")
			login := name + "@loadtest.test"
			perClient[name]++
			switch {
			case r.agent != "dispatch-map-scenario/client-"+strings.TrimPrefix(name, "map-client-"):
				t.Fatalf("%s %s by %s carried User-Agent %q, want its client's own", r.method, r.path, name, r.agent)
			case r.user != "" || r.validator != "":
				t.Fatalf("%s %s by %s carried X-Dispatch-User %q and If-None-Match %q, want neither", r.method, r.path, name, r.user, r.validator)
			case r.method == http.MethodPut && (r.origin != srv.URL || r.kind != "application/json" || r.body != "{}"):
				t.Fatalf("PUT %s by %s carried Origin %q, Content-Type %q and body %q; want %s, application/json and {}", r.path, name, r.origin, r.kind, r.body, srv.URL)
			case r.method == http.MethodGet && (r.origin != "" || r.body != ""):
				t.Fatalf("GET %s by %s carried Origin %q and body %q, want neither", r.path, name, r.origin, r.body)
			}
			switch r.path {
			case "/api/v1/issues/CORE-1", pageQuestionMapPath, "/api/v1/asks/" + ids["q1"], "/api/v1/me/issues/CORE-1/state", "/api/v1/asks/" + ids["q2"]:
			case "/api/v1/people/" + login:
			case "/api/v1/agents/" + ps.Page.Writer + "/answers":
				if r.query != "viewer="+strings.ReplaceAll(login, "@", "%40") {
					t.Fatalf("%s's answers read has query %q, want its own login as viewer", name, r.query)
				}
			default:
				t.Fatalf("%s sent %s %s?%s, which no scenario request names with the seed's ids, its login and the seed's writer", name, r.method, r.path, r.query)
			}
			if r.path == pageQuestionMapPath && r.query != "id="+ids["A_spec"]+"&kind=artifact" {
				t.Fatalf("%s's map read has query %q", name, r.query)
			}
		}
		for _, name := range setup.clientNames() {
			if perClient[name] != 7 {
				t.Fatalf("the server saw %d requests of %s, want 7", perClient[name], name)
			}
		}
	})

	t.Run("an opening that misses its schedule sets the step aside", func(t *testing.T) {
		// The replay starts 500 ms into the window: opening 0 was due at its start, opening 1 is
		// due 200 ms after the replay starts, and opening 2 after the window's end, 900 ms after
		// it.
		start := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
		winStart, winEnd := start.Add(-500*ms), start.Add(900*ms)
		openings := []pageReplayOpening{{k: 0, at: 0}, {k: 1, at: 700 * ms}, {k: 2, at: 1500 * ms}}
		sum, _, _ := replay(t, openings, start, winStart, winEnd, func(g *pageReplayRig) {
			// Opening 0 opens at once, 500 ms late.
			runOpening(g, 0, start, 70, 10)
			g.at("the ten clients' waits for opening 1", start.Add(200*ms), 10)
			runOpening(g, 1, start.Add(200*ms), 140, 20)
			// The window's end, before opening 2's time: no client opened it.
			g.at("the window's end, before opening 2", winEnd, 1)
		})

		wantOpening(t, sum, 0, ran(0, 0, 0.5))
		wantOpening(t, sum, 1, ran(1, 700*ms, 0.7))
		wantOpening(t, sum, 2, pageScenarioOpeningSummary{K: 2, ScheduledOffsetS: 1.5, ActualOffsetS: 1.4, Scheduled: 8, Failed: 8})
		if sum.SetAside == nil {
			t.Fatal("set_aside is null; opening 0 was opened late and opening 2 never")
		}
		for _, part := range []string{"20 of its 30 client openings missed their time", "the first client-00's opening k=0, due 0s into the window, which it opened 0.500 s late"} {
			if !strings.Contains(sum.SetAside.Why, part) {
				t.Fatalf("set_aside.why %q does not say %q", sum.SetAside.Why, part)
			}
		}
	})
}

// TestAPageScenarioRunLeavesTheMixSummaryShapeUnchanged: one step driven twice in process against
// a server that answers every request alike, once with the page scenario's replay beside its mix
// and once without, writes summary.json, arrivals.json and meta.json of the same shape: each pair
// has the same key paths, array indices folded and data-keyed objects such as requests.routes
// compared by their keys. The scenario's requests reach the server and count in none of them.
func TestAPageScenarioRunLeavesTheMixSummaryShapeUnchanged(t *testing.T) {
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
	setup, err := readPageReplaySetup(scenarioPath, pollsTestSeedFixture(t), pageScenarioUnapproved)
	if err != nil {
		t.Fatalf("readPageReplaySetup: %v", err)
	}
	var names []string
	for i := range personCount {
		names = append(names, personName(i))
	}
	people := standInPeople(srv.URL, slices.Concat(names, setup.clientNames())...)

	// files runs the step and answers its summary.json, arrivals.json and meta.json, built by the
	// code execute writes them with.
	files := func(t *testing.T, scenario bool) (summaryJSON, arrivalsJSON, metaJSON []byte) {
		t.Helper()
		cfg := runConfig{sessions: 8, requests: 100, duration: time.Second, routes: routes, rngSeed: 7, signin: signInCookie,
			out: t.TempDir(), ep: endpoints{dispatch: srv.URL, pg: unreachablePG, pids: map[string]int{}}, args: []string{"-requests=100"}}
		if scenario {
			cfg.pageScenario, cfg.signInExtra = setup, setup.clientNames()
			cfg.args = append([]string{"-page-scenario=" + scenarioPath}, cfg.args...)
		}
		lg := log.New(io.Discard, "", 0)
		ctx := context.Background()
		meta := collectMeta(ctx, cfg, lg)
		st := newStep(cfg, planFixtureSeed(8), lg, 1)
		st.people = people
		a := newAPI(srv.URL, "token", 64)
		a.people = people
		if scenario {
			// The scenario's first opening at the window's start, which a second holds a part of.
			st.page = newPageReplay(setup, []pageReplayOpening{{k: 0, at: 0}}, clock.Real(), lg)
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

// jsonKeyPaths are the key paths of a JSON document: each object's key appended with a dot, each
// array's elements folded into one path with [].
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

// setMinus is the paths of a that b lacks, sorted.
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
