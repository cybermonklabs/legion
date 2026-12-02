package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The saved mix and copy record the replay's tests read. LOADTEST_MIX names the real mix of the
// named day (mix-2026-11-30.json) and LOADTEST_COPY a real copy.json; without them the tests read
// testdata/mix/, a mix written by hand in the shapes of testdata/requestlines/ and a copy record
// beside it. The expected values below are those files' own fields, read by hand.
const (
	mixFixtureFile  = "testdata/mix/mix-fixture.json"
	copyFixtureFile = "testdata/mix/copy.json"
)

func mixTestPath() string {
	if p := os.Getenv("LOADTEST_MIX"); p != "" {
		return p
	}
	return mixFixtureFile
}

func copyTestPath() string {
	if p := os.Getenv("LOADTEST_COPY"); p != "" {
		return p
	}
	return copyFixtureFile
}

// mixTestSetup plans the fixture's replay under o's multiples, hour, changes and entry, on dry pools.
func mixTestSetup(t *testing.T, o mixReplayOptions) *mixSetup {
	t.Helper()
	o.mixPath, o.copyPath = mixFixtureFile, copyFixtureFile
	if o.rate == 0 {
		o.rate = 1
	}
	if o.sessions == 0 {
		o.sessions = 1
	}
	if o.hour == "" {
		o.hour = mixHourDay
	}
	if o.rngSeed == 0 {
		o.rngSeed = 1
	}
	s, err := newMixSetup(o, dryMixPools(4096))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func planEntry(t *testing.T, p mixPlanCounts, name string) mixPlanEntry {
	t.Helper()
	for _, e := range p.Entries {
		if e.Name == name {
			return e
		}
	}
	t.Fatalf("the plan has no entry %q", name)
	return mixPlanEntry{}
}

func setupEntry(t *testing.T, s *mixSetup, name string) *mixEntry {
	t.Helper()
	e := s.entry(name)
	if e == nil {
		t.Fatalf("the replay has no entry %q", name)
	}
	return e
}

func within(got, want, tol float64) bool { return math.Abs(got-want) <= tol }

// TestEveryRouteOfTheMixHasAResolverAndAGenerator reads the saved mix and fails naming each route
// of more than 100 requests a day whose placeholder has no resolver, each write with no body
// generator, and each write whose body names its target without a write_targets entry.
func TestEveryRouteOfTheMixHasAResolverAndAGenerator(t *testing.T) {
	doc, _, err := readMixFile(mixTestPath())
	if err != nil {
		t.Fatal(err)
	}
	rec, _, err := readCopyRecordPath(copyTestPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, gap := range mixRouteGaps(doc, rec) {
		t.Errorf("%s", gap)
	}
	// The check fails a write whose body names its target once copy.json splits none of it.
	for _, r := range doc.Routes {
		if r.Method+" "+r.Route != "POST /api/v1/issues" || r.RequestsPerDay <= mixRefuseAbove {
			continue
		}
		bare := rec
		bare.WriteTargets.Targets = nil
		if gaps := mixRouteGaps(doc, bare); !slices.ContainsFunc(gaps, func(g string) bool { return strings.HasPrefix(g, "POST /api/v1/issues:") }) {
			t.Errorf("with no write_targets the inventory names no gap of POST /api/v1/issues: %v", gaps)
		}
	}
}

// TestTheReplayOffersEachRouteAtItsRateTimesTheMultiple: each entry's rate is its route's mean
// rate of the day times r, and a long dry plan offers each within 2% of that rate times its length.
func TestTheReplayOffersEachRouteAtItsRateTimesTheMultiple(t *testing.T) {
	// The fixture's requests a day, by hand.
	perDay := map[string]float64{
		"GET /api/v1/issues/{key}":            250000,
		"GET /api/v1/issues/{key}/events":     125000,
		"GET /api/v1/references/questions":    50000,
		"GET /api/v1/issues/{key}/references": 25000,
		"POST /api/v1/issues/{key}/comments":  2500,
		"GET /api/v1/search":                  12500,
		"GET /api/v1/priorities?summary=true": 37500,
		"GET /api/v1/priorities":              12500,
		"POST /api/v1/issues":                 250,
	}
	const duration = 8 * time.Hour
	for _, r := range []float64{0.5, 1, 10} {
		t.Run(fmt.Sprint(r), func(t *testing.T) {
			s := mixTestSetup(t, mixReplayOptions{rate: r, sessions: 0.001})
			p := planMix(s, duration, requestStream)
			for name, n := range perDay {
				want := n / mixDaySeconds * r
				e := planEntry(t, p, name)
				if !within(e.PerSecond, want, 1e-9*want) {
					t.Errorf("%s at r %g: %g/s, want %g/s", name, r, e.PerSecond, want)
				}
				expected := want * duration.Seconds()
				if expected < 40000 {
					continue
				}
				if !within(float64(e.Offered), expected, 0.02*expected) {
					t.Errorf("%s at r %g: offered %d over %s, want %.0f within 2%%", name, r, e.Offered, duration, expected)
				}
			}
		})
	}
}

// TestKeysFollowTheMixsSpread: the issue read's top key takes its share of the draws and the
// distinct keys drawn are the spread's expected count, within the plan's sampling error; a key the
// copy does not hold is drawn again and counted remapped.
func TestKeysFollowTheMixsSpread(t *testing.T) {
	s := mixTestSetup(t, mixReplayOptions{sessions: 0.001})
	p := planMix(s, 20*time.Minute, requestStream)
	var hole mixPlanHole
	for _, h := range p.Holes {
		if h.Entry == "GET /api/v1/issues/{key}" && h.Hole == "key" {
			hole = h
		}
	}
	n := float64(hole.Draws)
	if n < 1000 {
		t.Fatalf("the issue read drew %d keys", hole.Draws)
	}
	// The fixture's spread: FIXT-1 0.30, FIXT-2 0.10, FIXT-999 0.05, 300 distinct, the rest 0.55.
	if sd := math.Sqrt(0.3 * 0.7 / n); hole.TopKey != "FIXT-1" || !within(hole.TopShare, 0.30, 4*sd) {
		t.Errorf("top key %s at %.3f of %d draws, want FIXT-1 at 0.30 ± %.3f", hole.TopKey, hole.TopShare, hole.Draws, 4*sd)
	}
	rest := 300.0 - 3
	want := 3 + rest*(1-math.Pow(1-0.55/rest, n))
	if !within(float64(hole.Distinct), want, 0.05*want) {
		t.Errorf("%d distinct keys of %d draws, want %.0f within 5%%", hole.Distinct, hole.Draws, want)
	}
	// FIXT-999 is past FIXT's 400 issues: its 5% of the issue read's draws are remapped.
	if sd := math.Sqrt(0.05 * 0.95 * n); float64(p.Remapped) < 0.05*n-4*sd {
		t.Errorf("remapped %d of %d issue reads, want about %.0f", p.Remapped, hole.Draws, 0.05*n)
	}
	// Each key is one of its m = 2 replicas: FIXT-1 or FIXT-401.
	r := rand.New(rand.NewPCG(1, 2))
	seen := map[string]bool{}
	for range 200 {
		key, _, remapped := s.replicaKey("FIXT-1", r)
		if remapped {
			t.Fatalf("FIXT-1 is held by the copy and was remapped")
		}
		seen[key] = true
	}
	if len(seen) != 2 || !seen["FIXT-1"] || !seen["FIXT-401"] {
		t.Errorf("FIXT-1's replicas drawn: %v, want FIXT-1 and FIXT-401", seen)
	}
}

// TestTheThreeMultiplesAreIndependent: doubling r doubles the offered requests and not the
// sessions, polls or sockets; doubling s doubles the sessions, polls and sockets and not the other
// routes; the corpus multiple is the copy's under both.
func TestTheThreeMultiplesAreIndependent(t *testing.T) {
	const duration = time.Hour
	plan := func(r, s float64) (*mixSetup, mixPlanCounts) {
		setup := mixTestSetup(t, mixReplayOptions{rate: r, sessions: s, hour: mixHourPeak})
		return setup, planMix(setup, duration, requestStream)
	}
	base, bp := plan(1, 0.05)
	rateX2, rp := plan(2, 0.05)
	sessX2, sp := plan(1, 0.1)
	// The fixture: the day's peak 2,289 sessions, hour 14's 38.4 polls a second, 40 and 12 sockets.
	for _, c := range []struct {
		name                    string
		setup                   *mixSetup
		sessions, live, docs    int
		polls, readRate, corpus float64
	}{
		{"base", base, 114, 2, 1, 38.4 * 0.05, 20000.0 / 3600, 2},
		{"r doubled", rateX2, 114, 2, 1, 38.4 * 0.05, 2 * 20000.0 / 3600, 2},
		{"s doubled", sessX2, 229, 4, 1, 38.4 * 0.1, 20000.0 / 3600, 2},
	} {
		s := c.setup
		if s.sessions != c.sessions || s.liveSockets != c.live || !within(s.pollsPerSecond, c.polls, 1e-9) || float64(s.copy.Multiple) != c.corpus {
			t.Errorf("%s: sessions %d, live %d, polls %g/s, corpus %d; want %d, %d, %g/s, %g", c.name, s.sessions, s.liveSockets, s.pollsPerSecond, s.copy.Multiple, c.sessions, c.live, c.polls, c.corpus)
		}
		if got := setupEntry(t, s, "GET /api/v1/issues/{key}").total; !within(got, c.readRate, 1e-9) {
			t.Errorf("%s: the issue read at %g/s, want %g/s", c.name, got, c.readRate)
		}
	}
	if sessX2.docSockets != int(math.Round(12*0.1)) || base.docSockets != int(math.Round(12*0.05)) {
		t.Errorf("document sockets %d and %d, want 12 × s", base.docSockets, sessX2.docSockets)
	}
	ratio := func(a, b int) float64 { return float64(a) / float64(b) }
	if got := ratio(rp.Offered, bp.Offered); !within(got, 2, 0.04) {
		t.Errorf("doubling r took the offered requests from %d to %d (×%.3f), want ×2", bp.Offered, rp.Offered, got)
	}
	if got := ratio(rp.Polls, bp.Polls); !within(got, 1, 0.06) {
		t.Errorf("doubling r took the polls from %d to %d, want them kept", bp.Polls, rp.Polls)
	}
	if got := ratio(sp.Polls, bp.Polls); !within(got, 2, 0.06) {
		t.Errorf("doubling s took the polls from %d to %d (×%.3f), want ×2", bp.Polls, sp.Polls, got)
	}
	if got := ratio(sp.Offered, bp.Offered); !within(got, 1, 0.04) {
		t.Errorf("doubling s took the other requests from %d to %d, want them kept", bp.Offered, sp.Offered)
	}
}

// TestTheAnswersPollOffersTheHoursRateOverItsRegisteredSessions: a saved mix whose peak hour holds
// 1,650 sessions at its peak and the day 2,289: the replay registers 2,289 × s sessions and offers
// the peak hour's polls a second × s in all, each session in turn.
func TestTheAnswersPollOffersTheHoursRateOverItsRegisteredSessions(t *testing.T) {
	const duration = 10 * time.Minute
	for _, c := range []struct {
		hour     string
		s        float64
		sessions int
		polls    float64
	}{
		{mixHourPeak, 1, 2289, 38.4},
		{mixHourPeak, 0.5, 1145, 19.2},
		{"14", 1, 1650, 38.4},
		{mixHourDay, 1, 2289, 20},
	} {
		t.Run(c.hour+"/"+fmt.Sprint(c.s), func(t *testing.T) {
			s := mixTestSetup(t, mixReplayOptions{hour: c.hour, sessions: c.s, rate: 0.001})
			if s.sessions != c.sessions || !within(s.pollsPerSecond, c.polls, 1e-9) {
				t.Fatalf("sessions %d polling %g/s, want %d polling %g/s", s.sessions, s.pollsPerSecond, c.sessions, c.polls)
			}
			p := planMix(s, duration, requestStream)
			want := c.polls * duration.Seconds()
			if !within(float64(p.Polls), want, 4*math.Sqrt(want)) {
				t.Errorf("%d polls over %s, want %.0f", p.Polls, duration, want)
			}
			if p.PollsPerSessionMax-p.PollsPerSessionMin > 1 {
				t.Errorf("a session polled %d to %d times: the polls are not spread evenly", p.PollsPerSessionMin, p.PollsPerSessionMax)
			}
		})
	}
}

// TestTheReplayDrivesEachFormAtItsSavedRate reads the saved mix's forms of GET /api/v1/priorities
// and sends the full read and ?summary=true apart, each at its own rate, for the day and for hour 14.
func TestTheReplayDrivesEachFormAtItsSavedRate(t *testing.T) {
	for _, c := range []struct {
		hour          string
		summary, full float64
	}{
		{mixHourDay, 37500.0 / 86400, 12500.0 / 86400},
		{"14", 3000.0 / 3600, 1000.0 / 3600},
	} {
		t.Run(c.hour, func(t *testing.T) {
			s := mixTestSetup(t, mixReplayOptions{hour: c.hour, rate: 2})
			summary := setupEntry(t, s, "GET /api/v1/priorities?summary=true")
			full := setupEntry(t, s, "GET /api/v1/priorities")
			if !within(summary.total, 2*c.summary, 1e-9) || !within(full.total, 2*c.full, 1e-9) {
				t.Errorf("summary %g/s and full %g/s, want %g/s and %g/s", summary.total, full.total, 2*c.summary, 2*c.full)
			}
			d := newMixDrawer(s, s.sessionIDs(), 0, nil)
			r := rand.New(rand.NewPCG(1, 1))
			for range 5000 {
				req := d.draw(r)
				switch req.entry {
				case summary:
					if req.path != "/api/v1/priorities?summary=true" {
						t.Fatalf("the summary form sent %s", req.path)
					}
				case full:
					if req.path != "/api/v1/priorities" {
						t.Fatalf("the full read sent %s", req.path)
					}
				}
			}
		})
	}
}

// TestAChangeAddsARouteAtAShareOfAnother: an add sends the target at its share of the source's
// caller cohort, beside the source, with the template's query kept.
func TestAChangeAddsARouteAtAShareOfAnother(t *testing.T) {
	const change = "add GET /api/v2/issues/{key}?exclude=artifacts like GET /api/v1/issues/{key} callers=session share=1.0"
	s := mixTestSetup(t, mixReplayOptions{changes: []string{change}})
	// The fixture's issue read: 250,000 a day, 200,000 of them a session's.
	v1 := setupEntry(t, s, "GET /api/v1/issues/{key}")
	v2 := setupEntry(t, s, "GET /api/v2/issues/{key}?exclude=artifacts")
	if !within(v1.total, 250000.0/86400, 1e-9) || !within(v2.total, 200000.0/86400, 1e-9) || v2.rates[mixPersonKind] != 0 {
		t.Errorf("v1 %g/s and v2 %g/s (person %g/s), want %g/s and %g/s, none a person's", v1.total, v2.total, v2.rates[mixPersonKind], 250000.0/86400, 200000.0/86400)
	}
	half := mixTestSetup(t, mixReplayOptions{changes: []string{strings.Replace(change, "share=1.0", "share=0.5", 1)}})
	if got := setupEntry(t, half, "GET /api/v2/issues/{key}?exclude=artifacts").total; !within(got, 100000.0/86400, 1e-9) {
		t.Errorf("at share 0.5 the added route is %g/s, want %g/s", got, 100000.0/86400)
	}
	d := newMixDrawer(s, s.sessionIDs(), 0, nil)
	r := rand.New(rand.NewPCG(1, 1))
	for range 20000 {
		req := d.draw(r)
		if req.entry != v2 {
			continue
		}
		if !strings.HasPrefix(req.path, "/api/v2/issues/FIXT") || !strings.HasSuffix(req.path, "?exclude=artifacts") || req.who.person != "" {
			t.Fatalf("the added route sent %s as %+v", req.path, req.who)
		}
		return
	}
	t.Fatal("the added route drew no request")
}

// TestAChangeMovesAShareAndKeepsTheTotal: a move takes its share of the source's cohort to the
// target, so the two together send what the source sent.
func TestAChangeMovesAShareAndKeepsTheTotal(t *testing.T) {
	base := mixTestSetup(t, mixReplayOptions{})
	s := mixTestSetup(t, mixReplayOptions{changes: []string{"move 0.5 GET /api/v1/issues/{key} -> GET /api/v2/issues/{key}?exclude=artifacts callers=session"}})
	v1 := setupEntry(t, s, "GET /api/v1/issues/{key}")
	v2 := setupEntry(t, s, "GET /api/v2/issues/{key}?exclude=artifacts")
	// 50,000 a person's stay; half of the sessions' 200,000 move.
	if !within(v1.total, 150000.0/86400, 1e-9) || !within(v2.total, 100000.0/86400, 1e-9) {
		t.Errorf("v1 %g/s and v2 %g/s, want %g/s and %g/s", v1.total, v2.total, 150000.0/86400, 100000.0/86400)
	}
	if !within(v1.total+v2.total, 250000.0/86400, 1e-9) || !within(s.totalPerSecond(), base.totalPerSecond(), 1e-9) {
		t.Errorf("the move changed the total: %g/s against %g/s", s.totalPerSecond(), base.totalPerSecond())
	}
	if len(s.changes) != 1 || s.changes[0].Source != "GET /api/v1/issues/{key}" || s.changes[0].Target != "GET /api/v2/issues/{key}?exclude=artifacts" {
		t.Errorf("the record names the change as %+v", s.changes)
	}
}

// TestMixOnlyRunsOneEntry: -mix-only sends one entry alone, with no poll and no socket, and a
// name that is no entry is refused naming the entries.
func TestMixOnlyRunsOneEntry(t *testing.T) {
	const only = "GET /api/v1/priorities?summary=true"
	s := mixTestSetup(t, mixReplayOptions{only: only})
	if len(s.entries) != 1 || s.entries[0].Name != only || s.pollsPerSecond != 0 || s.liveSockets != 0 || s.docSockets != 0 {
		t.Fatalf("-mix-only planned %d entries, %g polls/s, %d and %d sockets", len(s.entries), s.pollsPerSecond, s.liveSockets, s.docSockets)
	}
	p := planMix(s, 4*time.Hour, requestStream)
	if len(p.Entries) != 1 || p.Entries[0].Offered != p.Offered || p.Polls != 0 || p.Offered == 0 {
		t.Errorf("the plan offered %d of %d to the one entry, %d polls", p.Entries[0].Offered, p.Offered, p.Polls)
	}
	_, err := newMixSetup(mixReplayOptions{mixPath: mixFixtureFile, copyPath: copyFixtureFile, rate: 1, sessions: 1, hour: mixHourDay, only: "GET /nowhere"}, dryMixPools(16))
	if err == nil || !strings.Contains(err.Error(), "GET /api/v1/issues/{key}") {
		t.Errorf("an unknown -mix-only gave %v, want a refusal naming the entries", err)
	}
}

// answerFixture reads testdata/answers/<name> as the answer it is.
func answerFixture(t *testing.T, name string) (int, http.Header, []byte) {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "answers", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	resp, err := http.ReadResponse(bufio.NewReader(f), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, body
}

// TestAPollSendsItsReadersLastTag is the validators' state table on testdata/answers/: no tag is
// unconditional; a 200 with tag T stores it for that reader and path; a 304 keeps T and succeeds; a
// 200 with tag U replaces T; a second reader and a second path do not share T; a route with no tag
// stays unconditional; the answers poll takes no validator.
func TestAPollSendsItsReadersLastTag(t *testing.T) {
	// references-200.http's and references-304.http's ETag, read by hand.
	const tagT = `"591b3884cec650b0fa8b02b8b1a05996254f7ea14cc335b75a1e240a27c6ea5b"`
	const tagU = `"u-tag"`
	okStatus, okHeader, okBody := answerFixture(t, "references-200.http")
	nmStatus, nmHeader, nmBody := answerFixture(t, "references-304.http")
	qmStatus, qmHeader, qmBody := answerFixture(t, "question-map-200.http")
	if okHeader.Get("ETag") != tagT || nmHeader.Get("ETag") != tagT || qmHeader.Get("ETag") != "" {
		t.Fatalf("the fixtures' tags are %q, %q and %q", okHeader.Get("ETag"), nmHeader.Get("ETag"), qmHeader.Get("ETag"))
	}
	var mu sync.Mutex
	var asked string
	serveU := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = r.Header.Get("If-None-Match")
		useU := serveU
		mu.Unlock()
		serve := func(status int, h http.Header, body []byte) {
			for k, v := range h {
				if k != "Content-Length" {
					w.Header()[k] = v
				}
			}
			w.WriteHeader(status)
			_, _ = w.Write(body)
		}
		switch {
		case r.URL.Path == "/api/v1/references/questions":
			serve(qmStatus, qmHeader, qmBody)
		case strings.HasSuffix(r.URL.Path, "/answers"):
			w.Header().Set("ETag", `"poll"`)
			_, _ = io.WriteString(w, `{"answers":[]}`)
		case useU:
			h := okHeader.Clone()
			h.Set("ETag", tagU)
			serve(okStatus, h, okBody)
		case asked == tagT:
			serve(nmStatus, nmHeader, nmBody)
		default:
			serve(okStatus, okHeader, okBody)
		}
	}))
	defer srv.Close()
	a := newAPI(srv.URL, "", 4)
	mr := newMixRun(&mixSetup{}, newLogger("test", io.Discard))
	recs := newCollector[reqRec](64)
	refs := &mixEntry{Name: "GET /api/v1/issues/{key}/references"}
	poll := &mixEntry{Name: "GET /api/v1/agents/{session_id}/answers", poll: true}
	const path, path2 = "/api/v1/issues/FIXT-1/references", "/api/v1/issues/FIXT-1/references?limit=1"
	step := func(entry *mixEntry, reader, p string, conditional bool, wantAsked string, wantStatus int) {
		t.Helper()
		before := len(recs.snapshot())
		mr.send(context.Background(), a, mixRequest{entry: entry, method: "GET", path: p, reader: reader, conditional: conditional}, true, recs)
		mu.Lock()
		got := asked
		mu.Unlock()
		rec := recs.snapshot()[before]
		if got != wantAsked || rec.status != wantStatus || !mixSuccess(rec.status) {
			t.Fatalf("%s %s: sent If-None-Match %q and got %d, want %q and %d, a success", reader, p, got, rec.status, wantAsked, wantStatus)
		}
	}
	step(refs, "a", path, true, "", 200)   // no tag: unconditional, T stored
	step(refs, "a", path, true, tagT, 304) // T sent, 304 a success, T kept
	step(refs, "a", path, true, tagT, 304) // still T
	step(refs, "b", path, true, "", 200)   // a second reader has no tag
	step(refs, "a", path2, true, "", 200)  // a second path has no tag
	step(&mixEntry{Name: "qm"}, "a", "/api/v1/references/questions?kind=comment&id=x", true, "", 200)
	step(&mixEntry{Name: "qm"}, "a", "/api/v1/references/questions?kind=comment&id=x", true, "", 200) // no tag stays unconditional
	mu.Lock()
	serveU = true
	mu.Unlock()
	step(refs, "a", path, true, tagT, 200) // a 200 with U replaces T
	mu.Lock()
	serveU = false
	mu.Unlock()
	step(refs, "a", path, true, tagU, 200)
	step(poll, "s1", "/api/v1/agents/s1/answers", false, "", 200)
	step(poll, "s1", "/api/v1/agents/s1/answers", false, "", 200) // the poll takes no validator
	if !mixSuccess(http.StatusNotModified) || mixSuccess(http.StatusFound) {
		t.Error("a 304 is a success and any other 3xx is not")
	}
}

// TestAnOverloadedGeneratorIsUnmeasured: a generator whose in-flight cap drops more than 5% of an
// entry's offered requests marks that entry and the run unmeasured; one that sends them all does not.
func TestAnOverloadedGeneratorIsUnmeasured(t *testing.T) {
	run := func(delay time.Duration, inflight int64) *mixRecord {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(delay)
			_, _ = io.WriteString(w, `[]`)
		}))
		defer srv.Close()
		s := mixTestSetup(t, mixReplayOptions{only: "GET /api/v1/issues/{key}/events", rate: 100})
		st := &step{cfg: runConfig{rngSeed: 1}, lg: newLogger("test", io.Discard), ids: s.sessionIDs()}
		st.mix = newMixRun(s, st.lg)
		st.mix.inflightCap = inflight
		st.start = time.Now()
		st.winStart, st.winEnd = st.start, st.start.Add(time.Second)
		load, done := st.runMix(context.Background(), newAPI(srv.URL, "", 64), &population{requestStream: requestStream})
		<-done
		return st.mix.record(load.recs.snapshot(), nil, nil, mixSocketCounts{})
	}
	over := run(200*time.Millisecond, 2)
	e := over.Entries[0]
	if !over.Unmeasured || !e.Unmeasured || e.Dropped == 0 || e.Sent != e.Offered-e.Dropped || len(over.UnmeasuredEntries) != 1 {
		t.Errorf("an overloaded generator: offered %d, sent %d, dropped %d, unmeasured %t (%v)", e.Offered, e.Sent, e.Dropped, over.Unmeasured, over.UnmeasuredEntries)
	}
	fine := run(0, maxRequestsInFlight)
	if f := fine.Entries[0]; fine.Unmeasured || f.Dropped != 0 || f.Offered == 0 || f.Answered != f.Sent {
		t.Errorf("a generator that kept up: offered %d, sent %d, answered %d, dropped %d, unmeasured %t", f.Offered, f.Sent, f.Answered, f.Dropped, fine.Unmeasured)
	}
}

// TestReplayPriorityMembersPreflight checks an intact projection, discrepancies in each direction,
// and an older copy that has no projection.
func TestReplayPriorityMembersPreflight(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	t.Run("write a member issue", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"ACME","name":"Acme"}`)
		copyTestPost(t, handler, "/api/v1/priorities", `{"id":"ship","title":"Ship"}`)
		copyTestPost(t, handler, "/api/v1/issues", `{"project":"ACME","title":"Member issue","spec":"A member issue.","advances":["ship"]}`)
	})
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if err := checkMixPriorityMembers(ctx, conn.Conn()); err != nil {
		t.Fatalf("intact priority_members: %v", err)
	}
	for _, row := range []struct {
		name, change, discrepancy string
	}{
		{"different-status", `update public.priority_members set status = 'backlog'`, "1 unexpected rows and 1 missing rows"},
		{"missing-member", `delete from public.priority_members`, "0 unexpected rows and 1 missing rows"},
		{"older-copy", `drop table public.priority_members cascade`, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := conn.Exec(ctx, row.change); err != nil {
				t.Fatal(err)
			}
			err := checkMixPriorityMembers(ctx, conn.Conn())
			if row.discrepancy == "" {
				if err != nil {
					t.Fatalf("copy without priority_members: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "priority_members has "+row.discrepancy) ||
				!strings.Contains(err.Error(), "select public.priority_members_rebuild();") ||
				!strings.Contains(err.Error(), "with no writers") {
				t.Fatalf("preflight error = %v, want priority_members discrepancy counts and rebuild instructions", err)
			}
		})
	}
}

// TestReadCommitsWithTrackingOffCountsRowsWithNoTime: on a server with track_commit_timestamp off,
// readCommits reads the run's marked commit rows with no time, where reading the time fails.
func TestReadCommitsWithTrackingOffCountsRowsWithNoTime(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	var setting string
	if err := database.Pool.QueryRow(ctx, `select current_setting('track_commit_timestamp')`).Scan(&setting); err != nil || setting != "off" {
		t.Fatalf("the test server's track_commit_timestamp is %q (%v); this test stands for a server with it off", setting, err)
	}
	if _, err := database.Pool.Exec(ctx, commitTriggerSQL); err != nil {
		t.Fatal(err)
	}
	const nonce, other = 4242, 7
	if _, err := database.Pool.Exec(ctx, `insert into public.loadtest_event_commits (event_id, type, marker) values
		(101, 'comment.created', $1), (102, 'issue.created', $2), (103, 'comment.created', $3)`,
		markerTag(nonce, 1), markerTag(nonce, 2), markerTag(other, 1)); err != nil {
		t.Fatal(err)
	}
	// The commit time itself cannot be read with tracking off.
	var at *time.Time
	if err := database.Pool.QueryRow(ctx, `select pg_xact_commit_timestamp(xmin) from public.loadtest_event_commits limit 1`).Scan(&at); err == nil {
		t.Fatalf("pg_xact_commit_timestamp read %v with tracking off", at)
	}
	rows, err := readCommits(ctx, isolatedTestDatabaseURL(t, ctx, database), nonce, []int64{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(rows, func(a, b commitRow) int { return int(a.EventID - b.EventID) })
	want := []commitRow{{EventID: 101, Type: "comment.created", Marker: 1}, {EventID: 102, Type: "issue.created", Marker: 2}}
	if !slices.Equal(rows, want) {
		t.Errorf("readCommits read %+v, want %+v", rows, want)
	}
}

// TestAMixRunWithTrackingOffReachesTheJudge: a mix run's marked writes on a server with tracking
// off are read back committed with no time, its summary carries the mix's record, and the step
// does not fail on the missing time, so summary.json reaches the judge.
func TestAMixRunWithTrackingOffReachesTheJudge(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, commitTriggerSQL); err != nil {
		t.Fatal(err)
	}
	const nonce = 99
	s := mixTestSetup(t, mixReplayOptions{})
	mr := newMixRun(s, newLogger("test", io.Discard))
	for m := int64(1); m <= 3; m++ {
		mr.writes.add(mixWrite{marker: m, entry: "POST /api/v1/issues/{key}/comments", status: 201, inWindow: true})
		if _, err := database.Pool.Exec(ctx, `insert into public.loadtest_event_commits (event_id, type, marker) values ($1, 'comment.created', $2)`,
			200+m, markerTag(nonce, m)); err != nil {
			t.Fatal(err)
		}
	}
	commits, err := readCommits(ctx, isolatedTestDatabaseURL(t, ctx, database), nonce, mr.markers())
	if err != nil {
		t.Fatal(err)
	}
	events, _ := deliveryJoin{commits: commits, watchers: map[string]int{}, durationS: 60}.join()
	// Two live sockets: the first got the frames of events 201 and 202 of one issue, 202 first;
	// the second got 201's. Each socket's frames are built as readLive builds them.
	frame := func(fs *liveFrames, id int64) liveFrame {
		return fs.frame(time.Now().UnixNano(), id, []byte(fmt.Sprintf(`{"id":%d,"issue_key":"ACME-1","type":"comment.created"}`, id)), false)
	}
	first, second := &liveFrames{nonce: nonce}, &liveFrames{nonce: nonce}
	frames := []liveFrame{frame(first, 202), frame(first, 201), frame(second, 201)}
	sum := summary{Events: events, Mix: mr.record(nil, commits, frames, mixSocketCounts{Registered: 2})}
	if err := stepFailure(sum); err != nil {
		t.Fatalf("the step failed: %v", err)
	}
	dir := t.TempDir()
	writeJSONFile(filepath.Join(dir, "summary.json"), sum, 0o644, newLogger("test", io.Discard))
	b, err := os.ReadFile(filepath.Join(dir, "summary.json"))
	if err != nil {
		t.Fatal(err)
	}
	var read struct {
		Events struct {
			CommitsError string `json:"commits_error"`
		} `json:"events"`
		Mix *mixRecord `json:"mix"`
	}
	if err := json.Unmarshal(b, &read); err != nil {
		t.Fatal(err)
	}
	if read.Mix == nil || read.Mix.Writes != 3 || read.Mix.Committed != 3 || read.Mix.CommitTimes != 0 || read.Events.CommitsError != "" || read.Mix.MixSHA256 == "" {
		t.Fatalf("summary.json's mix %+v, commits error %q; want 3 writes committed with no time", read.Mix, read.Events.CommitsError)
	}
	if want := (mixFrames{Events: 3, Expected: 6, Got: 3, Missed: 3, OutOfOrder: 1}); read.Mix.Frames != want {
		t.Errorf("summary.json's mix frames %+v, want %+v", read.Mix.Frames, want)
	}
}

// TestTheReplayKeepsAnUnevenCreateSplit: issues created through the server's API on the named day,
// 90% in one project and 10% in another, give write_targets of exactly those counts, and the
// replay's POST /api/v1/issues bodies name the two projects in that split within its sampling error.
func TestTheReplayKeepsAnUnevenCreateSplit(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	handler := newCopyTestServer(t, database)
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"ACME","name":"Acme"}`)
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"BETA","name":"Beta"}`)
	for i := range 20 {
		project := "ACME"
		if i%10 == 9 {
			project = "BETA"
		}
		copyTestPost(t, handler, "/api/v1/issues", fmt.Sprintf(`{"project":%q,"title":"Uneven split %d","spec":"Spec %d."}`, project, i, i))
	}
	dayFrom := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
	dayTo := dayFrom.Add(24 * time.Hour)
	if _, err := database.Pool.Exec(ctx, `update events set created_at = $1`, dayFrom.Add(8*time.Hour)); err != nil {
		t.Fatal(err)
	}
	targets, err := countWriteTargets(ctx, database.Pool, dayFrom, dayTo)
	if err != nil {
		t.Fatal(err)
	}
	var created []copyWriteTarget
	for _, tg := range targets.Targets {
		if tg.EventType == "issue.created" {
			created = append(created, tg)
		}
	}
	want := []copyWriteTarget{{EventType: "issue.created", Project: "ACME", Count: 18}, {EventType: "issue.created", Project: "BETA", Count: 2}}
	if !slices.Equal(created, want) {
		t.Fatalf("write_targets of issue.created %+v, want exactly %+v", created, want)
	}
	doc, mixSHA, err := readMixFile(mixFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	rec, copySHA, err := readCopyRecordPath(copyFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	rec.WriteTargets = targets
	rec.ProjectSpans = []copyProjectSpan{{Project: "ACME", Issues: 18}, {Project: "BETA", Issues: 2}}
	s, err := planMixSetup(mixReplayOptions{rate: 100, sessions: 1, hour: mixHourDay, only: "POST /api/v1/issues", rngSeed: 3},
		doc, mixSHA, rec, copySHA, dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	p := planMix(s, 7000*time.Second, requestStream)
	bodies := p.Targets["POST /api/v1/issues"]
	n := float64(bodies["ACME"] + bodies["BETA"])
	if n < 1500 || len(bodies) != 2 {
		t.Fatalf("the replay's creates named %v", bodies)
	}
	share := float64(bodies["BETA"]) / n
	if sd := math.Sqrt(0.1 * 0.9 / n); !within(share, 0.1, 4*sd) {
		t.Errorf("BETA took %.3f of %d creates, want 0.10 ± %.3f", share, int(n), 4*sd)
	}
}

// TestEveryFixtureWriteDrawsABodyAndResolvesItsHoles draws the fixture's whole mix and checks that
// every write entry drew a body the replay can send and that no path has an unresolved or empty
// hole, so CI exercises every body generator and every resolver (the fixture holds one route of
// each shape the real mix holds above 100 a day).
func TestEveryFixtureWriteDrawsABodyAndResolvesItsHoles(t *testing.T) {
	s := mixTestSetup(t, mixReplayOptions{})
	ids := s.sessionIDs()
	var counter int64
	const nonce = 20261130
	d := newMixDrawer(s, ids, nonce, func() int64 { counter++; return counter })
	bodied := map[string]bool{}
	r := rand.New(rand.NewPCG(7, 0x6669))
	for range 300000 {
		req := d.draw(r)
		for _, seg := range strings.Split(strings.SplitN(req.path, "?", 2)[0], "/") {
			if strings.ContainsAny(seg, "{}") {
				t.Fatalf("%s left a hole unresolved: %s", req.entry.Name, req.path)
			}
		}
		for i, seg := range strings.Split(strings.TrimPrefix(strings.SplitN(req.path, "?", 2)[0], "/"), "/") {
			if seg == "" {
				t.Fatalf("%s resolved a hole to an empty segment (%d): %s", req.entry.Name, i, req.path)
			}
		}
		if req.entry.Kind != kindWrite {
			continue
		}
		if req.body == nil {
			t.Fatalf("%s is a write but drew no body", req.entry.Name)
		}
		b, err := json.Marshal(req.body)
		if err != nil {
			t.Fatalf("%s drew a body that does not marshal: %v", req.entry.Name, err)
		}
		if !json.Valid(b) {
			t.Fatalf("%s drew invalid JSON: %s", req.entry.Name, b)
		}
		bodied[req.entry.Name] = true
	}
	for _, e := range s.entries {
		if e.Kind == kindWrite && !bodied[e.Name] {
			t.Errorf("no body was ever drawn for the write %s", e.Name)
		}
	}
}

// TestADocumentSocketOfTheReplayStaysOpen opens a document socket on a server built at the head on
// storetest.Open with the handshake the editor sends (schema_version, schema_creatable and the
// first sync message, mixDocHandshake and connection.ts): the socket receives the room's sync and
// stays open for 10 s, since the server keeps a socket that sends the editor's opening frames.
func TestADocumentSocketOfTheReplayStaysOpen(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	handler := newCopyTestServer(t, database)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"DOC","name":"Doc room"}`)
	created := copyTestPost(t, handler, "/api/v1/issues", `{"project":"DOC","title":"A document to observe","spec":"# Spec\n\nText the room holds.\n"}`)
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(created, &issue); err != nil {
		t.Fatal(err)
	}
	var artID string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, issue.Key).Scan(&artID); err != nil {
		t.Fatalf("find the issue's primary document: %v", err)
	}
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + artID +
		"?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion()) + "&schema_creatable=" + strconv.Itoa(pmdoc.SchemaCreatable())
	peer := docstest.Dial(t, url, http.Header{"X-Dispatch-User": {"alice"}}, artID, crdt.New())
	select {
	case <-peer.Answers:
	case <-peer.Ended:
		t.Fatal("the document socket ended before it received the room's sync")
	case <-time.After(10 * time.Second):
		t.Fatal("the document socket received no sync within 10 s")
	}
	select {
	case <-peer.Ended:
		t.Fatal("the document socket closed before it had stayed open for 10 s")
	case <-time.After(10 * time.Second):
	}
}

// TestRemappedKeysAreDrawnByIssueSize: a right-skewed issue-bytes distribution draws a higher rank
// more often than a uniform draw would, and remapIssueNumber stays within the project's span, so a
// key the copy does not hold remaps to a larger issue more often (the plan's "Items").
func TestRemappedKeysAreDrawnByIssueSize(t *testing.T) {
	d := copyDistribution{Count: 1000, P50: 3000, P90: 9000, P95: 15000, P99: 40000, Max: 120000}
	r := rand.New(rand.NewPCG(5, 5))
	const n = 200000
	var sum float64
	for range n {
		rank := sizeWeightedRank(d, r.Float64())
		if rank < 0 || rank >= 1 {
			t.Fatalf("rank %v is outside [0, 1)", rank)
		}
		sum += rank
	}
	if mean := sum / n; mean <= 0.55 {
		t.Errorf("the size-weighted mean rank is %.3f, want it clearly above a uniform draw's 0.5", mean)
	}
	s := mixTestSetup(t, mixReplayOptions{})
	for range 10000 {
		if num := s.remapIssueNumber(400, r); num < 1 || num > 400 {
			t.Fatalf("remap issue number %d is outside 1..400", num)
		}
	}
}

// TestCorrelatedHolesNameItemsTheCopyHolds builds a server at the head on storetest.Open with a
// few issues, documents, versions, handoffs, blocks and a repository, then draws the slug, phase,
// block, version and github routes against pools read from that copy (loadMixPools) and checks
// that every drawn path names an item the copy holds, rather than a redacted placeholder.
func TestCorrelatedHolesNameItemsTheCopyHolds(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	handler := newCopyTestServer(t, database)
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"ACME","name":"Acme"}`)
	titles := []string{"Harbor bridge telemetry", "Lunar vineyard cascade", "Quartz lantern ledger", "Velvet turbine almanac", "Cobalt meadow beacon"}
	var issueKeys []string
	for i, title := range titles {
		created := copyTestPost(t, handler, "/api/v1/issues", fmt.Sprintf(`{"project":"ACME","title":%q,"spec":"# Spec %d\n\nText.\n"}`, title, i))
		var issue struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(created, &issue); err != nil {
			t.Fatal(err)
		}
		issueKeys = append(issueKeys, issue.Key)
	}
	copyTestPost(t, handler, "/api/v1/projects/ACME/artifacts", `{"name":"charter.md","content":"# Charter\n\nProject text.\n"}`)
	// A primary artifact to hang a block on, and handoffs and a repository the copy holds.
	var primaryID string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, issueKeys[0]).Scan(&primaryID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into document_block_texts (artifact_id, block_id, version, text) values ($1, 'b1', 1, 'one'), ($1, 'b2', 1, 'two')`, primaryID); err != nil {
		t.Fatal(err)
	}
	for _, key := range issueKeys[:3] {
		if _, err := database.Pool.Exec(ctx, `insert into handoffs (issue_key, phase, version, body, author) values ($1, 'planner', 1, '{}', '{}'), ($1, 'implementer', 1, '{}', '{}')`, key); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `insert into spec_sources (project_key, repo, branch, created_by) values ('ACME', 'octo/dispatch', 'main', '{}')`); err != nil {
		t.Fatal(err)
	}

	keySpread := func(keys []string) []mixKeySpread {
		top := make([]mixKeyWeight, len(keys))
		for i, k := range keys {
			top[i] = mixKeyWeight{Key: k, Weight: 1 / float64(len(keys))}
		}
		return []mixKeySpread{{Hole: "key", Top: top, Distinct: len(keys), RestWeight: 0}}
	}
	route := func(method, r string, keys []mixKeySpread) mixRoute {
		return mixRoute{Method: method, Route: r, Family: familyOther, Kind: kindRead, RequestsPerDay: 1000, Basis: mixBasisExact,
			Statuses: map[string]float64{"2xx": 1000}, CallerKinds: map[string]float64{"session": 1000}, AnswerBytes: mixBytes{P50: 100, P95: 1000}, Keys: keys}
	}
	doc := mixDocument{Schema: mixSchema, Routes: []mixRoute{
		route("GET", "/api/v1/issues/{key}/artifacts/{slug}", keySpread(issueKeys)),
		route("GET", "/api/v1/issues/{key}/artifacts/{slug}/versions/{number}", keySpread(issueKeys)),
		route("GET", "/api/v1/projects/{key}/artifacts/{slug}", keySpread([]string{"ACME"})),
		route("GET", "/api/v1/issues/{key}/handoffs/{phase}/latest", keySpread(issueKeys[:3])),
		route("GET", "/api/v1/artifacts/{id}/blocks/{block_id}", nil),
		route("GET", "/api/v1/github/app-installation/{owner}/{repo}", nil),
		route("GET", "/api/v2/artifacts/{id}/versions/{number}", nil),
	}}
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: 1000}},
		Census: copyCensus{Sizes: copySizes{Copy: copySizeDistributions{IssueBytes: copyDistribution{P50: 100, Max: 1000}}}}}
	o := mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7}
	s, err := planMixSetup(o, doc, "", rec, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, isolatedTestDatabaseURL(t, ctx, database))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	pools, err := loadMixPools(ctx, conn, s)
	if err != nil {
		t.Fatal(err)
	}
	s, err = planMixSetup(o, doc, "", rec, "", pools)
	if err != nil {
		t.Fatal(err)
	}
	count := func(q string, args ...any) int {
		var n int
		if err := database.Pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	seg := func(path string, i int) string {
		parts := strings.Split(strings.SplitN(path, "?", 2)[0], "/")
		if i >= len(parts) {
			t.Fatalf("path %s has no segment %d", path, i)
		}
		return parts[i]
	}
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(3, 9))
	seen := map[string]int{}
	for range 4000 {
		req := d.draw(r)
		p, name := req.path, req.entry.Route
		seen[name]++
		switch name {
		case "/api/v1/issues/{key}/artifacts/{slug}":
			if count(`select count(*) from artifacts where issue_key = $1 and slug = $2 and kind = 'doc'`, seg(p, 4), seg(p, 6)) == 0 {
				t.Fatalf("issue document path %s names no held document", p)
			}
		case "/api/v1/issues/{key}/artifacts/{slug}/versions/{number}":
			if count(`select count(*) from artifact_versions av join artifacts a on a.id = av.artifact_id where a.issue_key = $1 and a.slug = $2 and av.number = $3`, seg(p, 4), seg(p, 6), seg(p, 8)) == 0 {
				t.Fatalf("issue version path %s names no held version", p)
			}
		case "/api/v1/projects/{key}/artifacts/{slug}":
			if count(`select count(*) from artifacts where project_key = $1 and issue_key is null and slug = $2 and kind = 'doc'`, seg(p, 4), seg(p, 6)) == 0 {
				t.Fatalf("project document path %s names no held document", p)
			}
		case "/api/v1/issues/{key}/handoffs/{phase}/latest":
			if count(`select count(*) from handoffs where issue_key = $1 and phase = $2`, seg(p, 4), seg(p, 6)) == 0 {
				t.Fatalf("handoff path %s names no held handoff", p)
			}
		case "/api/v1/artifacts/{id}/blocks/{block_id}":
			if count(`select count(*) from document_block_texts where artifact_id = $1 and block_id = $2`, seg(p, 4), seg(p, 6)) == 0 {
				t.Fatalf("block path %s names no held block", p)
			}
		case "/api/v1/github/app-installation/{owner}/{repo}":
			if count(`select count(*) from spec_sources where repo = $1`, seg(p, 5)+"/"+seg(p, 6)) == 0 {
				t.Fatalf("github path %s names no held repository", p)
			}
		case "/api/v2/artifacts/{id}/versions/{number}":
			if count(`select count(*) from artifact_versions where artifact_id = $1 and number = $2`, seg(p, 4), seg(p, 6)) == 0 {
				t.Fatalf("version path %s names no held version", p)
			}
		}
	}
	for _, rt := range doc.Routes {
		if seen[rt.Route] == 0 {
			t.Errorf("the draw never sent %s", rt.Route)
		}
	}
}
