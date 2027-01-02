package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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

func setupEntry(t *testing.T, s *mixSetup, name string) *mixEntry {
	t.Helper()
	e := s.entry(name)
	if e == nil {
		t.Fatalf("the replay has no entry %q", name)
	}
	return e
}

// TestEveryRouteOfTheMixHasAResolverAndAGenerator reads the saved mix and fails naming each route
// of more than 100 requests a day whose placeholder has no resolver, each write with no body
// generator, and each write whose body names its target without a write_targets entry.
func TestEveryRouteOfTheMixHasAResolverAndAGenerator(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
				want := n / mixDay.Seconds() * r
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
	t.Parallel()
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
	if sd := math.Sqrt(0.3 * 0.7 / n); hole.TopKey != "FIXT-1" || !within(hole.TopShare, 0.30, 4*sd) {
		t.Errorf("top key %s at %.3f of %d draws, want FIXT-1 at 0.30 ± %.3f", hole.TopKey, hole.TopShare, hole.Draws, 4*sd)
	}
	rest := 300.0 - 3
	want := 3 + rest*(1-math.Pow(1-0.55/rest, n))
	if !within(float64(hole.Distinct), want, 0.05*want) {
		t.Errorf("%d distinct keys of %d draws, want %.0f within 5%%", hole.Distinct, hole.Draws, want)
	}
	if sd := math.Sqrt(0.05 * 0.95 * n); float64(p.Remapped) < 0.05*n-4*sd {
		t.Errorf("remapped %d of %d issue reads, want about %.0f", p.Remapped, hole.Draws, 0.05*n)
	}
	r := rand.New(rand.NewPCG(1, 2))
	seen := map[string]bool{}
	for range 200 {
		key, remapped := s.replicaKey("FIXT-1", r)
		if remapped {
			t.Fatalf("FIXT-1 is held by the copy and was remapped")
		}
		seen[key] = true
	}
	if len(seen) != 2 || !seen["FIXT-1"] || !seen["FIXT-401"] {
		t.Errorf("FIXT-1's replicas drawn: %v, want FIXT-1 and FIXT-401", seen)
	}
}

// TestAHoleWithNoRestDrawsAnItemUnlessItsPoolTakesOne: the rest share of a hole whose rest the
// copy holds no item of goes to the hole's last top key, since an empty value would put an empty
// segment in the path; only a hole whose rest is a pool's tail draws none, pooled, for its caller
// to take an item of the pool.
func TestAHoleWithNoRestDrawsAnItemUnlessItsPoolTakesOne(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(3, 4))
	route := &mixHoleDraw{hole: "id", top: []string{"a", "b"}, cum: []float64{0.2, 0.4}}
	pool := &mixHoleDraw{hole: "id", top: []string{"a", "b"}, cum: []float64{0.2, 0.4}, poolRest: true}
	var routeEmpty, poolEmpty int
	for range 1000 {
		if v, _ := route.draw(r); v == "" {
			routeEmpty++
		}
		if v, pooled := pool.draw(r); v == "" && pooled {
			poolEmpty++
		}
	}
	if routeEmpty != 0 {
		t.Errorf("a route's hole with no rest drew an empty value %d times of 1000; want its last top key", routeEmpty)
	}
	if poolEmpty < 500 {
		t.Errorf("a pool's hole with no rest drew none, pooled, %d times of 1000; want about 600", poolEmpty)
	}
}

// TestTheThreeMultiplesAreIndependent: doubling r doubles the offered requests, the polls among
// them, and not the sessions or sockets; doubling s doubles the sessions and sockets and no route's
// rate; the corpus multiple is the copy's under both.
func TestTheThreeMultiplesAreIndependent(t *testing.T) {
	t.Parallel()
	const duration = time.Hour
	plan := func(r, s float64) (*mixSetup, mixPlanCounts) {
		setup := mixTestSetup(t, mixReplayOptions{rate: r, sessions: s, hour: mixHourPeak})
		return setup, planMix(setup, duration, requestStream)
	}
	base, bp := plan(1, 0.05)
	rateX2, rp := plan(2, 0.05)
	sessX2, sp := plan(1, 0.1)
	for _, c := range []struct {
		name                    string
		setup                   *mixSetup
		sessions, live, docs    int
		polls, readRate, corpus float64
	}{
		{"base", base, 114, 2, 1, 38.4, 20000.0 / 3600, 2},
		{"r doubled", rateX2, 114, 2, 1, 2 * 38.4, 2 * 20000.0 / 3600, 2},
		{"s doubled", sessX2, 229, 4, 1, 38.4, 20000.0 / 3600, 2},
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
	if got := ratio(rp.Polls, bp.Polls); !within(got, 2, 0.06) {
		t.Errorf("doubling r took the polls from %d to %d (×%.3f), want ×2", bp.Polls, rp.Polls, got)
	}
	if got := ratio(sp.Polls, bp.Polls); !within(got, 1, 0.06) {
		t.Errorf("doubling s took the polls from %d to %d, want them kept", bp.Polls, sp.Polls)
	}
	if got := ratio(sp.Offered, bp.Offered); !within(got, 1, 0.04) {
		t.Errorf("doubling s took the other requests from %d to %d, want them kept", bp.Offered, sp.Offered)
	}
}

// TestTheAnswersPollOffersTheHoursRateOverItsRegisteredSessions: a saved mix whose peak hour holds
// 1,650 sessions at its peak and the day 2,289: the replay registers 2,289 × s sessions and offers
// the peak hour's polls a second × r in all, each session in turn.
func TestTheAnswersPollOffersTheHoursRateOverItsRegisteredSessions(t *testing.T) {
	t.Parallel()
	const duration = 10 * time.Minute
	for _, c := range []struct {
		hour     string
		r, s     float64
		sessions int
		polls    float64
	}{
		{mixHourPeak, 1, 1, 2289, 38.4},
		{mixHourPeak, 1, 0.5, 1145, 38.4},
		{mixHourPeak, 0.5, 1, 2289, 19.2},
		{"14", 1, 1, 1650, 38.4},
		{mixHourDay, 1, 1, 2289, 20},
	} {
		t.Run(fmt.Sprintf("%s/r%g/s%g", c.hour, c.r, c.s), func(t *testing.T) {
			s := mixTestSetup(t, mixReplayOptions{hour: c.hour, sessions: c.s, rate: c.r})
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
	t.Parallel()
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
				req, _ := d.draw(r)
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
	t.Parallel()
	const change = "add GET /api/v2/issues/{key}?exclude=artifacts like GET /api/v1/issues/{key} callers=session share=1.0"
	s := mixTestSetup(t, mixReplayOptions{changes: []string{change}})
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
		req, _ := d.draw(r)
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
	t.Parallel()
	base := mixTestSetup(t, mixReplayOptions{})
	s := mixTestSetup(t, mixReplayOptions{changes: []string{"move 0.5 GET /api/v1/issues/{key} -> GET /api/v2/issues/{key}?exclude=artifacts callers=session"}})
	v1 := setupEntry(t, s, "GET /api/v1/issues/{key}")
	v2 := setupEntry(t, s, "GET /api/v2/issues/{key}?exclude=artifacts")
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

func redrawTestSetup(t *testing.T, changes []string, pools mixPools) (*mixSetup, error) {
	t.Helper()
	doc, _, err := readMixFile(mixFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	const method, route = "GET", "/api/v1/issues"
	class := classifyRoute(method, route)
	list := mixRoute{Method: method, Route: route, Family: class.Family, Kind: class.Kind, RequestsPerDay: 20 * 86400, Basis: mixBasisExact,
		CallerKinds: map[string]float64{accesslog.KindToken: 20 * 86400}, AnswerBytes: mixBytes{P50: 100, P95: 1000}}
	for h := range list.RequestsPerHour {
		list.RequestsPerHour[h] = 20 * 3600
	}
	doc.Routes = append(doc.Routes, list)
	rec, _, err := readCopyRecordPath(copyFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	rec.ProjectSpans = []copyProjectSpan{{Project: "ALPHA", Issues: 100}, {Project: "BRAVO", Issues: 300}, {Project: "CHARLIE", Issues: 700}, {Project: "DELTA", Issues: 1500}}
	return planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7, changes: changes}, doc, "", rec, "", pools)
}

// TestARedrawChangeIsParsedOrRefused: a redraw names a route whose modeled query draws {project},
// by its pattern, and one bound, max-bytes or max-issues, a whole number above 0; any other is
// refused.
func TestARedrawChangeIsParsedOrRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		text, target  string
		bytes, issues int
	}{
		{"redraw GET /api/v1/issues max-bytes=5000000", "GET /api/v1/issues", 5000000, 0},
		{"redraw GET /api/v2/issues max-issues=2000", "GET /api/v2/issues", 0, 2000},
	} {
		got, err := parseMixChange(c.text)
		if err != nil || got.Op != mixRedrawOp || got.Target != c.target || got.MaxBytes != c.bytes || got.MaxIssues != c.issues {
			t.Errorf("%q parsed as %+v (%v), want a redraw of %s with max-bytes %d and max-issues %d", c.text, got, err, c.target, c.bytes, c.issues)
		}
	}
	for _, refused := range []string{
		"redraw GET /api/v1/issues max-bytes=0",
		"redraw GET /api/v1/issues max-issues=-3",
		"redraw GET /api/v1/issues max-issues=1.5",
		"redraw GET /api/v1/issues max-bytes=many",
		"redraw GET /api/v1/issues max-rows=10",
		"redraw GET /api/v1/issues",
		"redraw GET /api/v1/issues max-bytes=10 max-issues=10",
		"redraw GET /api/v1/issues?project=ALPHA max-issues=10",
		"redraw GET /api/v1/issues/{key} max-issues=10",
		"redraw GET /api/v1/priorities max-issues=10",
	} {
		if got, err := parseMixChange(refused); err == nil {
			t.Errorf("%q parsed as %+v, want a refusal", refused, got)
		}
	}
}

func TestAMoveTakesTheShortFormOfAnIssuesReferences(t *testing.T) {
	t.Parallel()
	got, err := parseMixChange("move 0.88 GET /api/v1/issues/{key}/references -> GET /api/v2/issues/{key}/reference-summary")
	if err != nil || got.Op != "move" || got.Share != 0.88 || got.Target != "GET /api/v2/issues/{key}/reference-summary" {
		t.Errorf("the move parsed as %+v (%v), want 0.88 of the old list moved to the short form", got, err)
	}
}

// TestARedrawDrawsEachListProjectAtMostItsBound: under max-issues=N, a list whose project's span
// times the multiple is above N draws again among the projects at most N, by span. So no list
// names a larger project, the smaller ones keep their weights to each other, and the route keeps
// its rate and its draws. A bound no project meets, or a route the mix does not read, is refused at
// setup.
func TestARedrawDrawsEachListProjectAtMostItsBound(t *testing.T) {
	t.Parallel()
	listDraws := func(s *mixSetup) (int, map[string]int) {
		d := newMixDrawer(s, s.sessionIDs(), 0, nil)
		r := rand.New(rand.NewPCG(3, 9))
		projects := map[string]int{}
		n := 0
		for range 60000 {
			req, held := d.draw(r)
			if req.entry.Name != "GET /api/v1/issues" {
				continue
			}
			n++
			u, err := url.Parse(req.path)
			if !held || err != nil || u.Path != "/api/v1/issues" {
				t.Fatalf("a list draw sent %q (held %v)", req.path, held)
			}
			projects[u.Query().Get("project")]++
		}
		return n, projects
	}
	base, err := redrawTestSetup(t, nil, dryMixPools(64))
	if err != nil {
		t.Fatal(err)
	}
	s, err := redrawTestSetup(t, []string{"redraw GET /api/v1/issues max-issues=1000"}, dryMixPools(64))
	if err != nil {
		t.Fatal(err)
	}
	if b, got := setupEntry(t, base, "GET /api/v1/issues").total, setupEntry(t, s, "GET /api/v1/issues").total; got != b {
		t.Errorf("the redraw moved the list's rate from %g/s to %g/s", b, got)
	}
	baseN, baseProjects := listDraws(base)
	n, projects := listDraws(s)
	if baseProjects["CHARLIE"] == 0 || baseProjects["DELTA"] == 0 {
		t.Fatalf("UNKNOWN: with no redraw the lists drew %v, none of a project above the bound", baseProjects)
	}
	if math.Abs(float64(n-baseN)) > 0.04*float64(baseN) {
		t.Errorf("the lists drew %d times under the redraw against %d without it", n, baseN)
	}
	if projects["ALPHA"]+projects["BRAVO"] != n {
		t.Errorf("the redrawn lists drew %v of %d, want ALPHA (200 issues) and BRAVO (600) alone under 1,000", projects, n)
	}
	if share := float64(projects["ALPHA"]) / float64(n); share < 0.23 || share > 0.27 {
		t.Errorf("ALPHA took %.3f of the lists, want 0.25: its 100 of the 400 issues of ALPHA and BRAVO", share)
	}
	if b := s.changes[0].Redraw; b == nil || b.N != 1000 || b.Source != mixRedrawGiven {
		t.Errorf("the change's record holds %+v, want N 1000, given", b)
	}
	_, err = redrawTestSetup(t, []string{"redraw GET /api/v1/issues max-issues=199"}, dryMixPools(64))
	if err == nil || !strings.Contains(err.Error(), "ALPHA") || !strings.Contains(err.Error(), "200") {
		t.Errorf("a bound below the smallest project gave %v, want a refusal naming ALPHA and its 200 issues", err)
	}
	if _, err := redrawTestSetup(t, []string{"redraw GET /api/v2/issues max-issues=1000"}, dryMixPools(64)); err == nil {
		t.Error("a redraw of a route the mix does not read was taken")
	}
}

func TestARedrawMeasuresItsBoundFromAPageAtTheNewAddress(t *testing.T) {
	t.Parallel()
	var path, project string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, project = r.URL.Path, r.URL.Query().Get("project")
		_, _ = io.WriteString(w, `{"items":[{"key":"CHARLIE-1"},{"key":"CHARLIE-2"}]}`)
	}))
	defer srv.Close()
	s, err := redrawTestSetup(t, []string{"redraw GET /api/v1/issues max-bytes=25000"}, mixPools{})
	if err != nil {
		t.Fatal(err)
	}
	s.moveAddresses(newRouteSet(newMounts()...))
	s.credentials = mixCredentials{accesslog.KindToken: &callerCredential{token: "personal-secret"}}
	if err := s.measureRedraws(t.Context(), newAPI(srv.URL, "shared", 4), newLogger("test", io.Discard)); err != nil {
		t.Fatal(err)
	}
	if path != "/api/v2/issues" || project != "CHARLIE" {
		t.Errorf("the bound was measured at %s for the project %q, want /api/v2/issues for CHARLIE", path, project)
	}
	if b := s.changes[0].Redraw; b == nil || b.Issues != 2 {
		t.Errorf("the change's record holds %+v, want the page's 2 issues", b)
	}
}

// TestARedrawMeasuresItsBoundFromOneListOfTheCopy: under max-bytes=n, loadgen lists the largest
// project whose span times the multiple is at most 2,000 through the copy's Dispatch, with the
// replay's query and credential, and bounds the lists at floor(n / (bytes / issues)). An answer
// it is refused stops the run; a dry plan lists nothing and says so.
func TestARedrawMeasuresItsBoundFromOneListOfTheCopy(t *testing.T) {
	t.Parallel()
	body := `[{"key":"CHARLIE-1","pad":""},{"key":"CHARLIE-2"},{"key":"CHARLIE-3"},{"key":"CHARLIE-4"}]`
	body = strings.Replace(body, `"pad":""`, `"pad":"`+strings.Repeat("x", 1000-len(body))+`"`, 1)
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer personal-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	const change = "redraw GET /api/v1/issues max-bytes=250999"
	s, err := redrawTestSetup(t, []string{change}, mixPools{})
	if err != nil {
		t.Fatal(err)
	}
	s.credentials = mixCredentials{accesslog.KindToken: &callerCredential{token: "personal-secret"}}
	before := time.Now()
	if err := s.measureRedraws(context.Background(), newAPI(srv.URL, "shared", 4), newLogger("test", io.Discard)); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(seen, []string{"GET /api/v1/issues?project=CHARLIE Bearer personal-secret"}) {
		t.Errorf("the copy's Dispatch saw %q, want one list of CHARLIE (1,400 issues) under the personal token", seen)
	}
	b := s.changes[0].Redraw
	if b == nil || b.Source != mixRedrawMeasured || b.Project != "CHARLIE" || b.Bytes != 1000 || b.Issues != 4 || b.BytesPerIssue != 250 || b.N != 1003 || b.ReadAt.Before(before) {
		t.Fatalf("the change's record holds %+v, want CHARLIE's 4 issues in 1,000 bytes read now: 250 bytes an issue, N 1003", b)
	}
	line := s.changes[0].reportText()
	for _, want := range []string{change, "1003", "250", "CHARLIE"} {
		if !strings.Contains(line, want) {
			t.Errorf("the report's line %q does not give %s", line, want)
		}
	}
	d := newMixDrawer(s, s.sessionIDs(), 0, nil)
	r := rand.New(rand.NewPCG(3, 9))
	for range 20000 {
		if req, _ := d.draw(r); req.entry.Name == "GET /api/v1/issues" && !strings.HasSuffix(req.path, "=ALPHA") && !strings.HasSuffix(req.path, "=BRAVO") {
			t.Fatalf("a list under N 1003 sent %s", req.path)
		}
	}
	refused, err := redrawTestSetup(t, []string{change}, mixPools{})
	if err != nil {
		t.Fatal(err)
	}
	refused.credentials = mixCredentials{accesslog.KindToken: &callerCredential{token: "another"}}
	if err := refused.measureRedraws(context.Background(), newAPI(srv.URL, "shared", 4), newLogger("test", io.Discard)); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("a list the copy refused gave %v, want a refusal giving its 401", err)
	}
	dry, err := redrawTestSetup(t, []string{change}, dryMixPools(64))
	if err != nil {
		t.Fatal(err)
	}
	if b := dry.changes[0].Redraw; b == nil || b.Source != mixRedrawUnmeasured || b.N != 0 || b.Reason == "" {
		t.Errorf("a dry plan's record holds %+v, want the measurement not made, with its reason", b)
	}
}

// TestMixOnlyRunsOneEntry: -mix-only sends one entry alone, with no poll and no socket, and a
// name that is no entry is refused naming the entries.
func TestMixOnlyRunsOneEntry(t *testing.T) {
	t.Parallel()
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

// TestMixOnlyOnAPollRouteUsesThatRoutesRate: with two answer-poll routes, -mix-only on one sets the
// poll rate to that route's own rate, not the aggregate the answers poll shares across both, so the
// open-loop rate (totalPerSecond - pollsPerSecond) is not negative. Seen failing first: pollsPerSecond
// kept the aggregate, so it exceeded the one entry's total and the open-loop rate went negative.
func TestMixOnlyOnAPollRouteUsesThatRoutesRate(t *testing.T) {
	t.Parallel()
	doc, mixSHA, err := readMixFile(mixFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	var poll mixRoute
	for _, r := range doc.Routes {
		if r.Family == familyAnswersPoll {
			poll = r
		}
	}
	if poll.Route == "" {
		t.Fatal("the fixture has no answers-poll route")
	}
	v2 := poll
	v2.Route = "/api/v2/agents/{session_id}/answers"
	doc.Routes = append(doc.Routes, v2)
	rec, copySHA, err := readCopyRecordPath(copyFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	only := mixEntryName(poll.Method, poll.Route, "")
	s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 10, hour: mixHourDay, only: only, rngSeed: 1}, doc, mixSHA, rec, copySHA, dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.entries) != 1 || !s.entries[0].poll {
		t.Fatalf("-mix-only kept %d entries; want the one poll route", len(s.entries))
	}
	if s.pollsPerSecond != s.entries[0].total {
		t.Errorf("pollsPerSecond = %g, want the one route's rate %g, not the aggregate across both poll routes", s.pollsPerSecond, s.entries[0].total)
	}
	if diff := s.totalPerSecond() - s.pollsPerSecond; diff < 0 {
		t.Errorf("totalPerSecond - pollsPerSecond = %g, want >= 0", diff)
	}
}

// TestMixOnlyRunsAtItsOwnEntrysPeak: under -mix-hour peak, -mix-only runs its one entry at that
// entry's busiest hour, and the run's tenfold is of that entry, not of the whole mix's lines,
// whose busiest hour is another.
func TestMixOnlyRunsAtItsOwnEntrysPeak(t *testing.T) {
	t.Parallel()
	peakAt := func(hour int, n float64) mixHours {
		var h mixHours
		for i := range h {
			h[i] = n
		}
		h[hour] = 2 * n
		return h
	}
	busy := readRoute(http.MethodGet, "/api/v1/issues/{key}", 25*3600, spreadOf("key", []string{"FIXT-1"}))
	busy.RequestsPerHour = peakAt(14, 3600)
	quiet := readRoute(http.MethodGet, "/api/v1/priorities", 25*360)
	quiet.RequestsPerHour = peakAt(3, 360)
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{busy, quiet}}
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "FIXT", Issues: 10}}}
	o := mixReplayOptions{rate: 1, sessions: 1, hour: mixHourPeak, rngSeed: 1}
	whole, err := planMixSetup(o, doc, "", rec, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	if whole.hour != 14 {
		t.Fatalf("UNKNOWN: the whole mix runs at hour %d, want its busiest, 14", whole.hour)
	}
	o.only = "GET /api/v1/priorities"
	s, err := planMixSetup(o, doc, "", rec, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.entries) != 1 || s.hour != 3 || !within(s.entries[0].total, 720.0/3600, 1e-9) {
		t.Errorf("-mix-only %s runs at hour %d at %g/s, want its own busiest hour 3 at %g/s", o.only, s.hour, s.entries[0].total, 720.0/3600)
	}
	if s.tenfold.Hour != 3 || !within(s.tenfold.PerSecond, 720.0/3600, 1e-9) {
		t.Errorf("-mix-only %s records the tenfold %+v, want hour 3 at %g/s, its own lines' busiest", o.only, s.tenfold, 720.0/3600)
	}
	o.only = "GET /api/v2/issues/{key}?exclude=artifacts"
	o.changes = []string{"add GET /api/v2/issues/{key}?exclude=artifacts like GET /api/v1/issues/{key} callers=session share=1.0"}
	added, err := planMixSetup(o, doc, "", rec, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	if len(added.entries) != 1 || added.hour != 14 || !within(added.entries[0].total, 2, 1e-9) ||
		added.tenfold.Hour != 14 || !within(added.tenfold.PerSecond, 2, 1e-9) {
		t.Errorf("the added entry's peak: hour %d, entries %+v, tenfold %+v; want hour 14 at 2/s", added.hour, added.entries, added.tenfold)
	}
	busy.CallerKinds = map[string]float64{mixPersonKind: busy.RequestsPerDay}
	quiet = readRoute(http.MethodGet, "/api/v2/issues/{key}", 25*3600, spreadOf("key", []string{"FIXT-1"}))
	quiet.RequestsPerHour = peakAt(3, 3600)
	doc.Routes = []mixRoute{busy, quiet}
	o.changes = []string{
		"add GET /api/v2/issues/{key} like GET /api/v1/issues/{key} callers=user share=1.0",
		"add GET /api/v2/issues/{key}?exclude=artifacts like GET /api/v2/issues/{key} callers=user share=1.0",
	}
	chained, err := planMixSetup(o, doc, "", rec, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	if chained.hour != 14 || !within(chained.entries[0].total, 2, 1e-9) || chained.entries[0].rates[mixPersonKind] != 2 {
		t.Fatalf("chained user-only entry selected hour %d at %g/s: %+v, want hour 14 at 2 user requests/s",
			chained.hour, chained.entries[0].total, chained.entries[0].rates)
	}
	o.changes = []string{
		"move 0.5 GET /api/v1/issues/{key} -> GET /api/v2/issues/{key} callers=user",
		"move 1.0 GET /api/v2/issues/{key} -> GET /api/v2/issues/{key}?exclude=artifacts callers=user",
	}
	chained, err = planMixSetup(o, doc, "", rec, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	if chained.hour != 14 || chained.entries[0].rates[mixPersonKind] != 1 || chained.entries[0].perDay != 25*1800 {
		t.Fatalf("chained moved user cohort selected hour %d at %+v, per day %g; want hour 14, 1/s and 45000/day",
			chained.hour, chained.entries[0].rates, chained.entries[0].perDay)
	}
}

func TestTheTenfoldNamesTheBusiestHourAtAnySessionMultiple(t *testing.T) {
	t.Parallel()
	hourly := func(perSecond, atPeak float64) mixHours {
		var h mixHours
		for i := range h {
			h[i] = perSecond * 3600
		}
		h[22] = atPeak * 3600
		return h
	}
	reads := readRoute(http.MethodGet, "/api/v1/issues/{key}", 86400*100, spreadOf("key", []string{"FIXT-1"}))
	reads.RequestsPerHour = hourly(100, 240.7)
	polls := readRoute(http.MethodGet, "/api/v1/agents/{session_id}/answers", 86400*40)
	polls.RequestsPerHour = hourly(40, 46)
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{reads, polls}}
	doc.Sessions.Day = mixSessionStat{Peak: 2289, AnswersPollsPerSecond: 40}
	for h := range doc.Sessions.Hours {
		doc.Sessions.Hours[h] = mixSessionStat{Peak: 2289, AnswersPollsPerSecond: polls.RequestsPerHour[h] / 3600}
	}
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "FIXT", Issues: 10}}}
	for _, sessions := range []float64{1, 10, 11.7} {
		s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: sessions, hour: mixHourPeak, rngSeed: 1}, doc, "", rec, "", dryMixPools(16))
		if err != nil {
			t.Fatal(err)
		}
		if named := s.tenfold; named.Hour != 22 || !within(named.PerSecond, 240.7+46, 1e-9) {
			t.Errorf("at %g times the sessions the plan names %+v, want its busiest hour, 22, at 286.7 requests a second", sessions, named)
		}
	}
}

type datedUpload struct {
	at    time.Time
	size  int
	force bool
}

// writeDatedUploads gives the issue one file with a version, and the project one near-copy check of
// a create, at each time, and leaves the copy no other near-copy check.
func writeDatedUploads(t *testing.T, database *store.Store, key string, rows []datedUpload) {
	t.Helper()
	ctx := context.Background()
	var file string
	if err := database.Pool.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'ACME', 'diagram', 'diagram.bin', 'file', '{"kind":"user","id":"alice"}'::jsonb) returning id::text`, key).Scan(&file); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from near_copy_checks`); err != nil {
		t.Fatal(err)
	}
	for i, row := range rows {
		if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, mime, size, sha256, created_at)
			values ($1::uuid, $2, 'application/octet-stream', $3, $4, $5)`, file, i+1, row.size, fmt.Sprintf("day-sum-%d", i), row.at); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into near_copy_checks (project_key, actor_kind, actor_id, outcome, force, title, spec_sha256,
			issue_key, refuse_score, nudge_score, created_at) values ('ACME', 'session', 'ses-writer', 'passed', $1, 'A create', '', $2, 0.8, 0.6, $3)`,
			row.force, key, row.at); err != nil {
			t.Fatal(err)
		}
	}
}

func uploadsAndCreatesOf(day mixSource, keys []string) mixDocument {
	upload := readRoute(http.MethodPost, "/api/v1/issues/{key}/artifacts", 2*mixRefuseAbove, spreadOf("key", keys))
	upload.Kind = kindWrite
	create := readRoute(http.MethodPost, "/api/v1/issues", 2*mixRefuseAbove)
	create.Kind = kindWrite
	return mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Source: day, Routes: []mixRoute{upload, create}}
}

func dumpCopyRecord(recovery time.Time, shift time.Duration, issues int) copyRecord {
	return copyRecord{Multiple: 1, TimeShiftSeconds: shift.Seconds(), Source: copySource{Kind: copySourceDump}, Clone: copyClone{RecoveryPoint: recovery},
		ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: issues}},
		WriteTargets: copyWriteTargets{Targets: []copyWriteTarget{{EventType: evIssueCreated, Project: "ACME", Count: 1}}}}
}

// TestADumpsUploadsAndForcedCreatesAreReadOverItsShiftedDay: a copy of a dump moves every
// timestamp forward by its time shift, so the uploads and the creates of the mix's day sit in that
// day moved by the shift. The upload sizes and the share of forced creates are read over the moved
// day: a file version and a near-copy check at its first instant, in its middle and just before its
// end are read, and one just before its start and one at its end, the controls at each end, are not.
// The day ends at the copy's recovery point, so the copy holds the whole of it.
func TestADumpsUploadsAndForcedCreatesAreReadOverItsShiftedDay(t *testing.T) {
	t.Parallel()
	database, _, keys := copyWithIssues(t, 1)
	day := mixSource{From: time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)}
	const shift = 2 * time.Hour
	from, to := day.From.Add(shift), day.To.Add(shift)
	writeDatedUploads(t, database, keys[0], []datedUpload{
		{from.Add(-time.Second), 1001, false},
		{from, 1002, true},
		{from.Add(12 * time.Hour), 1003, false},
		{to.Add(-time.Second), 1004, true},
		{to, 1005, true},
	})
	s := planAsTheRunDoes(t, database, uploadsAndCreatesOf(day, keys), dumpCopyRecord(day.To, shift, len(keys)))
	if sizes, want := slices.Sorted(slices.Values(s.pools.uploadSizes)), []int{1002, 1003, 1004}; !slices.Equal(sizes, want) {
		t.Errorf("the dump's copy read the upload sizes %v, want %v, those of its day moved by the copy's shift of %s", sizes, want, shift)
	}
	if want := 2.0 / 3; !within(s.pools.forcedCreates, want, 1e-9) {
		t.Errorf("the dump's copy read a forced-create share of %.3f, want %.3f, two of the three creates of its day moved by %s", s.pools.forcedCreates, want, shift)
	}
	uploads := newMixRun(s, newLogger("test", io.Discard)).record(nil, nil, nil, mixSocketCounts{}).Uploads
	if uploads.Of != mixUploadsOfDay || !uploads.DayFrom.Equal(from) || !uploads.DayTo.Equal(to) {
		t.Errorf("the run's record says its upload sizes are of %q from %s to %s, want %q from %s to %s", uploads.Of, uploads.DayFrom, uploads.DayTo, mixUploadsOfDay, from, to)
	}
}

// TestAMixTheCopyDoesNotHoldWholeTakesTheCopysLastFullDay: a mix whose day lies after the copy's
// recovery point, or starts before it and ends after it, takes the upload sizes and the share of
// forced creates of the last full UTC day before the recovery point. The day is found in the
// source's time and then moved by the copy's shift with the rows: the shift here carries the
// recovery point into another UTC day, so a day found after the shift reads the file made just
// before the window and leaves out the last one in it. The straddling mix's own day holds a file on
// the copy, which it must not draw. The run's record names the day, the mix's day and the recovery
// point. A copy whose last full day holds no file is refused, naming the route and that day.
func TestAMixTheCopyDoesNotHoldWholeTakesTheCopysLastFullDay(t *testing.T) {
	t.Parallel()
	const shift = 30 * time.Hour
	const route, wantDay = "POST /api/v1/issues/{key}/artifacts", "2026-11-30"
	recovery := time.Date(2026, 12, 1, 10, 30, 0, 0, time.UTC)
	from := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC).Add(shift)
	to := from.Add(24 * time.Hour)
	later := mixSource{From: time.Date(2026, 12, 5, 4, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 6, 4, 0, 0, 0, time.UTC)}
	straddling := mixSource{From: time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 2, 4, 0, 0, 0, time.UTC)}
	outside := []datedUpload{
		{from.Add(-time.Second), 2001, false},
		{to, 2005, false},
		{straddling.From.Add(shift + 2*time.Hour), 2006, false},
	}
	database, _, keys := copyWithIssues(t, 1)
	writeDatedUploads(t, database, keys[0], append(slices.Clone(outside),
		datedUpload{from, 2002, true}, datedUpload{from.Add(12 * time.Hour), 2003, false}, datedUpload{to.Add(-time.Second), 2004, true}))
	want := []int{2002, 2003, 2004}
	for name, day := range map[string]mixSource{"after the recovery point": later, "across the recovery point": straddling} {
		s := planAsTheRunDoes(t, database, uploadsAndCreatesOf(day, keys), dumpCopyRecord(recovery, shift, len(keys)))
		if made := planMix(s, time.Minute, requestStream).MadeUp; len(made) != 0 {
			t.Errorf("a mix %s, planned over the copy's own pools, reports the values %+v made up", name, made)
		}
		var marker int64
		d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { marker++; return marker })
		r := rand.New(rand.NewPCG(7159, 266))
		drawn := map[int]bool{}
		for range 400 {
			if req, held := d.draw(r); held && req.entry.Name == route {
				drawn[req.body.(mixUpload).Size] = true
			}
		}
		if sizes := slices.Sorted(maps.Keys(drawn)); !slices.Equal(sizes, want) {
			t.Errorf("a mix %s drew files of %v bytes, want %v, those of the copy's last full day", name, sizes, want)
		}
		if share := 2.0 / 3; !within(s.pools.forcedCreates, share, 1e-9) {
			t.Errorf("a mix %s read a forced-create share of %.3f, want %.3f, that of the copy's last full day", name, s.pools.forcedCreates, share)
		}
		uploads := newMixRun(s, newLogger("test", io.Discard)).record(nil, nil, nil, mixSocketCounts{}).Uploads
		if uploads.Of != mixUploadsOfLastFullDay || !uploads.DayFrom.Equal(from) || !uploads.DayTo.Equal(to) || uploads.DayFiles != len(want) {
			t.Errorf("the record of a mix %s says its %d uploads are of %q from %s to %s, want %d of %q from %s to %s", name,
				uploads.DayFiles, uploads.Of, uploads.DayFrom, uploads.DayTo, len(want), mixUploadsOfLastFullDay, from, to)
		}
		for _, fact := range []string{wantDay, day.From.Format(time.RFC3339), day.To.Format(time.RFC3339), recovery.Format(time.RFC3339)} {
			if !strings.Contains(uploads.Why, fact) {
				t.Errorf("the record of a mix %s gives the reason %q, want it to name %s", name, uploads.Why, fact)
			}
		}
	}

	empty, _, keys := copyWithIssues(t, 1)
	writeDatedUploads(t, empty, keys[0], outside)
	_, err := prepareAsTheRunDoes(t, empty, uploadsAndCreatesOf(later, keys), dumpCopyRecord(recovery, shift, len(keys)))
	if err == nil || !strings.Contains(err.Error(), route) || !strings.Contains(err.Error(), wantDay) {
		t.Errorf("a copy with no file of its last full day planned its uploads with %v, want a refusal naming %s and %s", err, route, wantDay)
	}
}

// TestDryMixPoolsGivesEachTableDistinctIDs: a dry plan's made-up ids name their table by its index,
// so no two tables share an id. Seen failing first: the id named the table by len(table), and
// len("comments") == len("messages"), so those two pools held identical ids.
func TestDryMixPoolsGivesEachTableDistinctIDs(t *testing.T) {
	t.Parallel()
	p := dryMixPools(4)
	seen := map[string]string{}
	for _, table := range mixIDPools() {
		for _, id := range p.ids[table.pool()] {
			if other, dup := seen[id]; dup {
				t.Errorf("dry id %s is in both %s and %s", id, other, table.pool())
			}
			seen[id] = table.pool()
		}
	}
}

func answerFixture(t *testing.T, name string) (int, http.Header, []byte) {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "answers", name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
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
	t.Parallel()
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
		mr.send(context.Background(), a, mixRequest{entry: entry, method: "GET", path: p, reader: reader, conditional: conditional}, true, &requestLoad{recs: recs})
		mu.Lock()
		got := asked
		mu.Unlock()
		rec := recs.snapshot()[before]
		if got != wantAsked || rec.status != wantStatus || !mixSuccess(rec.status) {
			t.Fatalf("%s %s: sent If-None-Match %q and got %d, want %q and %d, a success", reader, p, got, rec.status, wantAsked, wantStatus)
		}
	}
	step(refs, "a", path, true, "", 200)
	step(refs, "a", path, true, tagT, 304)
	step(refs, "a", path, true, tagT, 304)
	step(refs, "b", path, true, "", 200)
	step(refs, "a", path2, true, "", 200)
	step(&mixEntry{Name: "qm"}, "a", "/api/v1/references/questions?kind=comment&id=x", true, "", 200)
	step(&mixEntry{Name: "qm"}, "a", "/api/v1/references/questions?kind=comment&id=x", true, "", 200)
	mu.Lock()
	serveU = true
	mu.Unlock()
	step(refs, "a", path, true, tagT, 200)
	mu.Lock()
	serveU = false
	mu.Unlock()
	step(refs, "a", path, true, tagU, 200)
	step(poll, "s1", "/api/v1/agents/s1/answers", false, "", 200)
	step(poll, "s1", "/api/v1/agents/s1/answers", false, "", 200)
	if !mixSuccess(http.StatusNotModified) || mixSuccess(http.StatusFound) {
		t.Error("a 304 is a success and any other 3xx is not")
	}
}

// TestAnOverloadedGeneratorIsUnmeasured: a generator whose in-flight cap drops more than 5% of an
// entry's offered requests marks that entry and the run unmeasured; one that sends them all does not.
func TestAnOverloadedGeneratorIsUnmeasured(t *testing.T) {
	t.Parallel()
	run := func(held bool, inflight int64) *mixRecord {
		var rec *mixRecord
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			if !held {
				close(release)
			}
			a := &api{base: "http://dispatch.example", client: &http.Client{Transport: apiTestTransport(func(r *http.Request) (*http.Response, error) {
				httptrace.ContextClientTrace(r.Context()).WroteRequest(httptrace.WroteRequestInfo{})
				select {
				case <-release:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`[]`))}, nil
			})}}
			s := mixTestSetup(t, mixReplayOptions{only: "GET /api/v1/issues/{key}/events", rate: 100})
			st := &step{cfg: runConfig{rngSeed: 1}, lg: newLogger("test", io.Discard), ids: s.sessionIDs()}
			st.mix = newMixRun(s, st.lg)
			st.mix.ids = st.ids
			st.mix.inflightCap = inflight
			st.start = time.Now()
			st.winStart, st.winEnd = st.start, st.start.Add(time.Second)
			load, done := st.runMix(context.Background(), a, &population{requestStream: requestStream})
			if held {
				synctest.Sleep(time.Until(st.winEnd))
				close(release)
			}
			<-done
			rec = st.mix.record(load.recs.snapshot(), nil, nil, mixSocketCounts{})
		})
		return rec
	}
	over := run(true, 2)
	e := over.Entries[0]
	if !over.Unmeasured || !e.Unmeasured || e.Dropped == 0 || e.Sent != e.Offered-e.Dropped || len(over.UnmeasuredEntries) != 1 {
		t.Errorf("an overloaded generator: offered %d, sent %d, dropped %d, unmeasured %t (%v)", e.Offered, e.Sent, e.Dropped, over.Unmeasured, over.UnmeasuredEntries)
	}
	fine := run(false, maxRequestsInFlight)
	if f := fine.Entries[0]; fine.Unmeasured || f.Dropped != 0 || f.Offered == 0 || f.Answered != f.Sent {
		t.Errorf("a generator that kept up: offered %d, sent %d, answered %d, dropped %d, unmeasured %t", f.Offered, f.Sent, f.Answered, f.Dropped, fine.Unmeasured)
	}
}

// TestReadCommitsWithTrackingOffCountsRowsWithNoTime: on a server with track_commit_timestamp off,
// readCommits reads the run's marked commit rows with no time, where reading the time fails.
func TestReadCommitsWithTrackingOffCountsRowsWithNoTime(t *testing.T) {
	t.Parallel()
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

// TestReadMissedEventRowsReadsTheCopysEventsTable: after the window the run reads each missed
// event's row of the copy's events table: that it is there, its project and the outbox's record of
// its publish. An id the table holds no row of is not there, and a read that fails names its error
// and leaves in_events_table null, not false.
func TestReadMissedEventRowsReadsTheCopysEventsTable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice')`); err != nil {
		t.Fatal(err)
	}
	var published, failed int64
	if err := database.Pool.QueryRow(ctx, `
		with written as (
			insert into events (project_key, seq, type, actor, payload, notify)
			values ('ACME', 1, 'project.created', '{"kind":"user","id":"alice"}', '{"key":"ACME","name":"Acme"}', false)
			returning id)
		insert into event_delivery_state (id, published_at, published_destinations)
		select id, '2026-12-01T12:29:00Z', '{notifications.dispatch.project.ACME}' from written
		returning id`).Scan(&published); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `
		with written as (
			insert into events (project_key, seq, type, actor, payload, notify)
			values ('ACME', 2, 'comment.created', '{"kind":"user","id":"alice"}', '{"body":"a comment"}', true)
			returning id)
		insert into event_delivery_state (id, publish_error) select id, 'nats: timeout' from written
		returning id`).Scan(&failed); err != nil {
		t.Fatal(err)
	}
	in := effectsInput{MissedEvents: []effectsMissedEvent{{EventID: published}, {EventID: failed}, {EventID: failed + 1000}}}
	in.readMissedEventRows(ctx, isolatedTestDatabaseURL(t, ctx, database))
	publishedAt := "2026-12-01T12:29:00.000000000Z"
	want := effectsInput{MissedEvents: []effectsMissedEvent{
		{EventID: published, InEventsTable: new(true), EventsRow: &effectsEventRow{Project: "ACME", OutboxPublishedAt: &publishedAt,
			OutboxDestinations: []string{"notifications.dispatch.project.ACME"}}},
		{EventID: failed, InEventsTable: new(true), EventsRow: &effectsEventRow{Project: "ACME", OutboxDestinations: []string{}, OutboxPublishError: "nats: timeout"}},
		{EventID: failed + 1000, InEventsTable: new(false)},
	}}
	if !reflect.DeepEqual(in, want) {
		got, _ := json.Marshal(in)
		t.Errorf("read %s, want %+v", got, want)
	}

	unread := effectsInput{MissedEvents: []effectsMissedEvent{{EventID: published}}}
	unread.readMissedEventRows(ctx, "postgres://loadtest@127.0.0.1:1/none?connect_timeout=5")
	if unread.MissedEventsReadError == "" || unread.MissedEvents[0].InEventsTable != nil || unread.MissedEvents[0].EventsRow != nil {
		t.Errorf("a read of a server that is not there gave %+v, want its error named and in_events_table null", unread)
	}
}

// TestAMixRunWithTrackingOffReachesTheJudge: a mix run's marked writes on a server with tracking
// off are read back committed with no time, its summary carries the mix's record, and the step
// does not fail on the missing time, so summary.json reaches the judge.
func TestAMixRunWithTrackingOffReachesTheJudge(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, commitTriggerSQL); err != nil {
		t.Fatal(err)
	}
	const nonce = 99
	s := mixTestSetup(t, mixReplayOptions{})
	mr := newMixRun(s, newLogger("test", io.Discard))
	mr.winEnd = time.Now().UnixNano()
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
	frame := func(fs *liveFrames, id int64) liveFrame {
		return fs.frame(time.Now().UnixNano(), id, []byte(fmt.Sprintf(`{"id":%d,"issue_key":"ACME-1","type":"comment.created"}`, id)), false)
	}
	first, second := &liveFrames{nonce: nonce}, &liveFrames{nonce: nonce}
	frames := []liveFrame{frame(first, 202), frame(first, 201), frame(second, 201)}
	frames[2].socket = 1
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
	if want := (mixFrames{Events: 3, Expected: 6, Got: 3, Missed: 3, OutOfOrder: 1}); !reflect.DeepEqual(read.Mix.Frames, want) {
		t.Errorf("summary.json's mix frames %+v, want %+v", read.Mix.Frames, want)
	}
}

// TestTheReplayOpensLiveSocketsInTheWindow: the replay opens GET /ws/live in the window at its
// entry's rate, each open a viewer reopening the dashboard whose new socket closes the viewer's
// older one once its subscription has started. A window that schedules N opens performs N opens
// and N closes, ends with the standing sockets open, and records the opens as the entry's offered
// and answered requests. Each socket is owed the frames of its own life: a socket opened in the
// window none of an event written before its subscription, whose frame counts for nothing, and a
// socket closed none of an event answered after, or within the receipt deadline before, its close.
//
//nolint:paralleltest // its counts need the standing sockets to start within the 300 ms warm-up and each socket to start before the one that replaces it, which the load of tests running beside it could delay.
func TestTheReplayOpensLiveSocketsInTheWindow(t *testing.T) {
	var served atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		served.Add(1)
		defer served.Add(-1)
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"events_start","sub":"events","since":"","replay_complete":true}`)); err != nil {
			return
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	url, err := liveSocketURL(srv.URL, liveSocketDevBuild)
	if err != nil {
		t.Fatal(err)
	}
	s := mixTestSetup(t, mixReplayOptions{rate: 360, sessions: 0.1})
	const standing = 4
	if s.liveSockets != standing || s.liveOpens == nil || !within(s.liveOpens.total, 2500.0/86400*360, 1e-9) {
		t.Fatalf("the plan holds %d live sockets and opens %+v, want %d and GET /ws/live at 2,500 a day times 360", s.liveSockets, s.liveOpens, standing)
	}
	st := &step{cfg: runConfig{rngSeed: 1, live: standing, warmup: 300 * time.Millisecond, duration: time.Second},
		lg: newLogger("test", io.Discard), ids: s.sessionIDs()}
	st.mix = newMixRun(s, st.lg)
	st.openWindow(time.Now())
	scheduled := 0
	openLoopPlan(st.cfg.rngSeed, mixLiveOpenStream, st.ratePlan(s.liveOpens.total), st.winStart, st.winEnd, func(_ *rand.Rand, _ time.Time, in bool) bool {
		if in {
			scheduled++
		}
		return true
	})
	if scheduled < 5 {
		t.Fatalf("the window schedules %d opens; the test needs some", scheduled)
	}
	ctx, cancel := context.WithCancel(context.Background())
	d := st.startDashboard(ctx, url, nil)
	defer func() {
		cancel()
		d.wait()
	}()
	recs := newCollector[reqRec](64)
	st.mix.docOpen.Store(6)
	testwait.Receive(t, "the opens' schedule to end with the window", st.startLiveOpens(ctx, d, &requestLoad{recs: recs}))
	testwait.Until(t, "every socket started or closed, the standing count open at both ends", func() (string, bool) {
		lives := d.sockets.lives()
		settled := !slices.ContainsFunc(lives, func(l liveLife) bool { return l.subscribed == 0 && l.closed == 0 })
		open, held := d.sockets.open.Load(), served.Load()
		return fmt.Sprintf("%d sockets, settled %t, %d open, %d served", len(lives), settled, open, held), settled && open == standing && held == standing && st.mix.heldReads.Load() == 10
	})
	st.mix.docs.Open = 2
	rec := st.mix.record(recs.snapshot(), nil, nil, mixSocketCounts{Registered: standing, Open: d.sockets.open.Load()})
	cancel()

	if l := rec.LiveSockets; l.WindowOpened != int64(scheduled) || l.WindowClosed != int64(scheduled) || l.Open != standing {
		t.Errorf("live_sockets %+v, want the %d scheduled opens opened and closed and the %d standing open at the end", l, scheduled, standing)
	}
	if l, docs := rec.LiveSockets, rec.DocSockets; l.MeanOpen < standing || l.MeanOpen > standing+1 || docs.MeanOpen != 6 || docs.Open != 2 {
		t.Errorf("live_sockets %+v and doc_sockets %+v, want the window's mean open of about %d and of 6, and the 2 open at the end", l, docs, standing)
	}
	i := slices.IndexFunc(rec.Entries, func(e mixEntryRecord) bool { return e.Route == accesslog.LiveSocketRoute })
	if i < 0 {
		t.Fatalf("the record has no entry of GET /ws/live: %+v", rec.Entries)
	}
	if e := rec.Entries[i]; e.Offered != int64(scheduled) || e.Sent != e.Offered || e.Answered != e.Offered || e.OK != e.Offered || e.PerSecond != s.liveOpens.total {
		t.Errorf("GET /ws/live's entry %+v, want its %d scheduled opens offered, sent, answered and 101 at %g/s", e, scheduled, s.liveOpens.total)
	}
	if slices.ContainsFunc(rec.Sockets, func(p mixSocketPlan) bool { return p.Route == accesslog.LiveSocketRoute }) {
		t.Errorf("the record's sockets %+v hold GET /ws/live, a scheduled entry", rec.Sockets)
	}

	at := func(seconds float64) int64 {
		return st.winStart.Add(time.Duration(seconds * float64(time.Second))).UnixNano()
	}
	mr := newMixRun(s, st.lg)
	mr.deadline = time.Second
	mr.winEnd = at(30)
	mr.live = &liveSockets{standing: 2, socks: []*liveSocket{
		{life: liveLife{subscribed: at(-5), closed: at(10)}}, {life: liveLife{subscribed: at(-5), closed: at(20)}},
		{life: liveLife{subscribed: at(10)}}, {life: liveLife{subscribed: at(20)}}}}
	sent := map[int64]float64{1: 5, 2: 15, 3: 25, 4: 19.5}
	var commits []commitRow
	for m := int64(1); m <= 4; m++ {
		mr.writes.add(mixWrite{marker: m, entry: "POST /api/v1/issues/{key}/comments", status: 201, inWindow: true, sent: at(sent[m]), acked: at(sent[m] + 0.1)})
		commits = append(commits, commitRow{EventID: 100 + m, Type: "comment.created", Marker: m})
	}
	frame := func(socket int, event int64) liveFrame {
		return liveFrame{socket: socket, id: event, at: at(sent[event-100] + 0.15)}
	}
	frames := []liveFrame{frame(0, 101), frame(1, 101), frame(1, 102), frame(1, 104), frame(2, 101), frame(2, 102), frame(2, 103), frame(2, 104), frame(3, 103)}
	last := time.Unix(0, frame(3, 103).at).UTC()
	if got, want := mr.record(nil, commits, frames, mixSocketCounts{Registered: 2}).Frames, (mixFrames{Events: 4, Expected: 7, Got: 7, ReadAfterWindowS: 1, LastAt: last}); !reflect.DeepEqual(got, want) {
		t.Errorf("frames %+v, want %+v", got, want)
	}
	missing := slices.DeleteFunc(slices.Clone(frames), func(f liveFrame) bool { return f.socket == 2 && f.id == 102 })
	if got, want := mr.record(nil, commits, missing, mixSocketCounts{Registered: 2}).Frames, (mixFrames{Events: 4, Expected: 7, Got: 6, Missed: 1, ReadAfterWindowS: 1, LastAt: last,
		MissedEvents: []effectsMissedEvent{{EventID: 102, Type: "comment.created", Write: "POST /api/v1/issues/{key}/comments", SocketsOwed: 2, SocketsGot: 1}}}); !reflect.DeepEqual(got, want) {
		t.Errorf("with socket 2's frame of 102 missing, frames %+v, want %+v: a frame from before its subscription stands for none it missed", got, want)
	}
}

// TestTheReplayKeepsAnUnevenCreateSplit: issues created through the server's API on the named day,
// 90% in one project and 10% in another, give write_targets of exactly those counts, and the
// replay's POST /api/v1/issues bodies name the two projects in that split within its sampling error.
func TestTheReplayKeepsAnUnevenCreateSplit(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	handler, stop := newStoppableCopyTestServer(t, database)
	t.Cleanup(stop)
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"ACME","name":"Acme"}`)
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"BETA","name":"Beta"}`)
	for i := range 20 {
		project := "ACME"
		if i%10 == 9 {
			project = "BETA"
		}
		copyTestPost(t, handler, "/api/v1/issues", fmt.Sprintf(`{"project":%q,"title":"Uneven split %d","spec":"Spec %d."}`, project, i, i))
	}
	stopBeforePlanting(t, ctx, database, stop)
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
	t.Parallel()
	s := mixTestSetup(t, mixReplayOptions{})
	ids := s.sessionIDs()
	var counter int64
	const nonce = 20261130
	d := newMixDrawer(s, ids, nonce, func() int64 { counter++; return counter })
	bodied := map[string]bool{}
	r := rand.New(rand.NewPCG(7, 0x6669))
	for range 300000 {
		req, _ := d.draw(r)
		reqPath := strings.SplitN(req.path, "?", 2)[0]
		for i, seg := range strings.Split(strings.TrimPrefix(reqPath, "/"), "/") {
			if strings.ContainsAny(seg, "{}") {
				t.Fatalf("%s left a hole unresolved: %s", req.entry.Name, req.path)
			}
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
		if _, err := json.Marshal(req.body); err != nil {
			t.Fatalf("%s drew a body that does not marshal: %v", req.entry.Name, err)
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
	t.Parallel()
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
	t.Parallel()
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

func TestCorrelatedHolesNameItemsTheCopyHolds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	handler, stop := newStoppableCopyTestServer(t, database)
	t.Cleanup(stop)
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
	stopBeforePlanting(t, ctx, database, stop)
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
	for _, key := range issueKeys[:3] {
		if _, err := database.Pool.Exec(ctx, `insert into messages (issue_key, author, body) select $1, '{"kind":"user","id":"alice"}', 'note ' || n from generate_series(1, 4) n`, key); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `insert into messages (target, author, body) select 'session:ses-1', '{"kind":"user","id":"alice"}', 'direct ' || n from generate_series(1, 40) n`); err != nil {
		t.Fatal(err)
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
		route("GET", "/api/v1/issues/{key}/artifacts/{slug}", append(keySpread(issueKeys), spreadOf("slug", []string{"spec"}))),
		route("GET", "/api/v1/issues/{key}/artifacts/{slug}/versions/{number}", append(keySpread(issueKeys), spreadOf("slug", []string{"spec"}))),
		route("GET", "/api/v1/projects/{key}/artifacts/{slug}", append(keySpread([]string{"ACME"}), spreadOf("slug", []string{"charter-md"}))),
		route("GET", "/api/v1/issues/{key}/handoffs/{phase}/latest", keySpread(issueKeys[:3])),
		route("GET", "/api/v1/issues/{key}/messages/{id}", append(keySpread(issueKeys), spreadOf("id", []string{"5b1f6c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b"}))),
		route("GET", "/api/v1/messages/{id}", []mixKeySpread{{Hole: "id", Top: []mixKeyWeight{{Key: "5b1f6c1e-2a3d-4e5f-8a9b-0c1d2e3f4a5b", Weight: 0.5}}, Distinct: 60, RestWeight: 0.5}}),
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
	pools, err := loadMixPools(ctx, isolatedTestDatabaseURL(t, ctx, database), s)
	if err != nil {
		t.Fatal(err)
	}
	s, err = planMixSetup(o, doc, "", rec, "", pools)
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]bool{}
	loadKeys := func(route, q string, cols int) {
		rows, err := database.Pool.Query(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			vals := make([]string, cols)
			ptrs := make([]any, cols)
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			held[route+"\x1f"+strings.Join(vals, "\x1f")] = true
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	loadKeys("doc", `select issue_key, slug from artifacts where issue_key is not null and kind = 'doc'`, 2)
	loadKeys("ver", `select a.issue_key, a.slug, av.number::text from artifact_versions av join artifacts a on a.id = av.artifact_id where a.issue_key is not null`, 3)
	loadKeys("pdoc", `select project_key, slug from artifacts where issue_key is null and kind = 'doc'`, 2)
	loadKeys("handoff", `select issue_key, phase from handoffs`, 2)
	loadKeys("message", `select issue_key, id::text from messages where issue_key is not null`, 2)
	loadKeys("block", `select artifact_id::text, block_id from document_block_texts`, 2)
	loadKeys("repo", `select repo from spec_sources`, 1)
	loadKeys("aver", `select artifact_id::text, number::text from artifact_versions`, 2)
	holds := func(route string, parts ...string) bool {
		return held[route+"\x1f"+strings.Join(parts, "\x1f")]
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
		req, _ := d.draw(r)
		p, name := req.path, req.entry.Route
		seen[name]++
		switch name {
		case "/api/v1/issues/{key}/artifacts/{slug}":
			if !holds("doc", seg(p, 4), seg(p, 6)) {
				t.Fatalf("issue document path %s names no held document", p)
			}
		case "/api/v1/issues/{key}/artifacts/{slug}/versions/{number}":
			if !holds("ver", seg(p, 4), seg(p, 6), seg(p, 8)) {
				t.Fatalf("issue version path %s names no held version", p)
			}
		case "/api/v1/projects/{key}/artifacts/{slug}":
			if !holds("pdoc", seg(p, 4), seg(p, 6)) {
				t.Fatalf("project document path %s names no held document", p)
			}
		case "/api/v1/issues/{key}/handoffs/{phase}/latest":
			if !holds("handoff", seg(p, 4), seg(p, 6)) {
				t.Fatalf("handoff path %s names no held handoff", p)
			}
		case "/api/v1/issues/{key}/messages/{id}":
			if !holds("message", seg(p, 4), seg(p, 6)) {
				t.Fatalf("message path %s names no message of its issue", p)
			}
		case "/api/v1/artifacts/{id}/blocks/{block_id}":
			if !holds("block", seg(p, 4), seg(p, 6)) {
				t.Fatalf("block path %s names no held block", p)
			}
		case "/api/v1/github/app-installation/{owner}/{repo}":
			if !holds("repo", seg(p, 5)+"/"+seg(p, 6)) {
				t.Fatalf("github path %s names no held repository", p)
			}
		case "/api/v2/artifacts/{id}/versions/{number}":
			if !holds("aver", seg(p, 4), seg(p, 6)) {
				t.Fatalf("version path %s names no held version", p)
			}
		}
	}
	for _, rt := range doc.Routes {
		if seen[rt.Route] == 0 {
			t.Errorf("the draw never sent %s", rt.Route)
		}
	}

	seed := rec
	seed.Source.Kind = copySourceSeed
	const latest = "/api/v1/issues/{key}/handoffs/{phase}/latest"
	s = planAsTheRunDoes(t, database, mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: []mixRoute{
		route("GET", latest, append(keySpread([]string{"INFRA-101", "INFRA-202"}), spreadOf("phase", []string{"phase-1", "phase-4"}))),
	}}, seed)
	d = newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	for range 200 {
		req, ok := d.draw(r)
		if !ok {
			t.Fatal("the replay of a copy of the seed drew no handoff read")
		}
		if p := req.path; !holds("handoff", seg(p, 4), seg(p, 6)) {
			t.Fatalf("on a copy of the seed, which holds no issue the mix names, handoff path %s names no held handoff", p)
		}
	}
}

func effectsMeasuresByID(t *testing.T, eff effectsInput) map[string]measure {
	t.Helper()
	dir := t.TempDir()
	writeJSONFile(filepath.Join(dir, effectsInputFile), eff, 0o644, newLogger("test", io.Discard))
	measures, err := readStepEffects(dir)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]measure{}
	for _, m := range measures {
		by[m.ID] = m
	}
	return by
}

func wantEffect(t *testing.T, by map[string]measure, id string, state measureState, value float64) {
	t.Helper()
	m, ok := by[id]
	if !ok || !m.Gated || m.State != state || m.Value == nil || *m.Value != value {
		t.Errorf("%s = %+v, want a gated %s at %g", id, m, state, value)
	}
}

// TestAMixRunsLostAndDoubledWritesReachTheJudge: a mix run records its acknowledged in-window
// writes, reads back how many commit rows the database holds of each marker, and writes effects.json
// (effects), which the judge reads (readStepEffects) into Part D's gated measures. A write the
// database lost is effects.lost; one it committed twice is effects.doubled; a write committed once
// is neither. Beside effects.json the run writes effects-faults.json, which names the lost and the
// doubled write with when the run read each answer and that time's offset from the window's end,
// and the event a live socket missed with when the last frame arrived; past effectsFaultsListed
// faults of a kind it lists the first and counts them all. Seen failing first: before this change
// the run wrote no effects.json, effects() and readStepEffects did not exist, and the run's effects
// reached no report.
func TestAMixRunsLostAndDoubledWritesReachTheJudge(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, commitTriggerSQL); err != nil {
		t.Fatal(err)
	}
	const nonce = 7159
	url := isolatedTestDatabaseURL(t, ctx, database)
	winEnd := winStart.Add(30 * time.Minute)
	acked := map[int64]time.Time{1: winEnd.Add(-100 * time.Second), 2: winEnd.Add(-90250 * time.Millisecond), 3: winEnd.Add(500 * time.Millisecond)}
	mr := newMixRun(&mixSetup{}, newLogger("test", io.Discard))
	for _, m := range []int64{1, 2, 3} {
		mr.writes.add(mixWrite{marker: m, entry: "POST /api/v1/issues/{key}/comments", status: 201, inWindow: true, project: "ACME", eventType: evCommentCreated,
			acked: acked[m].UnixNano()})
	}
	if _, err := database.Pool.Exec(ctx, `insert into public.loadtest_event_commits (event_id, type, marker) values
		(201, 'comment.created', $1), (203, 'comment.created', $2), (204, 'comment.created', $2)`,
		markerTag(nonce, 1), markerTag(nonce, 3)); err != nil {
		t.Fatal(err)
	}
	commits, err := readCommits(ctx, url, nonce, mr.markers())
	if err != nil {
		t.Fatal(err)
	}
	by := effectsMeasuresByID(t, mr.effects(nonce, commits, mixFrames{}))
	wantEffect(t, by, measureEffectsLost, measureFail, 1)
	wantEffect(t, by, measureEffectsDoubled, measureFail, 1)
	wantEffectState(t, by, measureEffectsGaps, measureUnmeasured)
	if m := by[measureEffectsCycles]; m.Gated || m.State != measureUnmeasured || !strings.Contains(m.Reason, "blocked_by") {
		t.Errorf("%s = %+v, want an ungated unmeasured line naming blocked_by", measureEffectsCycles, m)
	}
	wantEffectState(t, by, measureEffectsOrder, measureUnmeasured)
	wantEffectState(t, by, measureEffectsMissed, measureUnmeasured)

	dir := t.TempDir()
	const kind = "POST /api/v1/issues/{key}/comments"
	frames := mixFrames{Events: 2, Expected: 4, Got: 3, Missed: 1, LastAt: winEnd.Add(-2*time.Second - 125*time.Microsecond),
		MissedEvents: []effectsMissedEvent{{EventID: 201, Type: "comment.created", Write: kind, SocketsOwed: 2, SocketsGot: 1}}}
	writeEffectsFiles(dir, mr.effects(nonce, commits, frames), winEnd, newLogger("test", io.Discard))
	if _, err := os.Stat(filepath.Join(dir, effectsInputFile)); err != nil {
		t.Errorf("the run wrote no %s beside %s: %v", effectsInputFile, effectsFaultsFile, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, effectsFaultsFile))
	if err != nil {
		t.Fatal(err)
	}
	var faults effectsFaults
	if err := json.Unmarshal(b, &faults); err != nil {
		t.Fatal(err)
	}
	want := effectsFaults{WindowEnd: "2026-12-01T12:30:00.000000000Z",
		Lost: effectsWriteFaults{Count: 1, Writes: []effectsWriteFault{
			{Kind: kind, Ref: markerTag(nonce, 2), Project: "ACME", AckedAt: "2026-12-01T12:28:29.750000000Z", OffsetSeconds: -90.25}}},
		Doubled: effectsWriteFaults{Count: 1, Writes: []effectsWriteFault{
			{Kind: kind, Ref: markerTag(nonce, 3), Project: "ACME", DBCount: 2, AckedAt: "2026-12-01T12:30:00.500000000Z", OffsetSeconds: 0.5}}},
		MissedFrames: effectsFrameFaults{Count: 1, LastFrameAt: "2026-12-01T12:29:57.999875000Z", EventCount: 1,
			Events: []effectsMissedEvent{{EventID: 201, Type: "comment.created", Write: kind, SocketsOwed: 2, SocketsGot: 1}}}}
	if !reflect.DeepEqual(faults, want) {
		t.Errorf("%s holds\n%s\nwant\n%+v", effectsFaultsFile, b, want)
	}

	many := effectsInput{Subscribers: []effectsSubscriber{{Name: "live", Owed: map[string][]int64{"frames": make([]int64, effectsFaultsListed+50)}, Got: map[string][]int64{}}}}
	for i := range many.Subscribers[0].Owed["frames"] {
		many.Subscribers[0].Owed["frames"][i] = int64(i + 1)
		many.MissedEvents = append(many.MissedEvents, effectsMissedEvent{EventID: int64(i + 1), SocketsOwed: 1})
	}
	for i := range effectsFaultsListed + 1 {
		many.Writes = append(many.Writes, effectsWrite{Ref: strconv.Itoa(i), AckedAt: winEnd.Add(-time.Duration(i) * time.Second)})
	}
	capped := effectsFaultsOf(many, winEnd)
	if l := capped.Lost; l.Count != effectsFaultsListed+1 || len(l.Writes) != effectsFaultsListed || l.Writes[0].Ref != strconv.Itoa(effectsFaultsListed) {
		t.Errorf("%d lost writes list %d, counted %d, the first %+v; want %d listed, the earliest acknowledged first, and all counted",
			effectsFaultsListed+1, len(l.Writes), l.Count, l.Writes[0], effectsFaultsListed)
	}
	if m := capped.MissedFrames; m.Count != effectsFaultsListed+50 || m.EventCount != effectsFaultsListed+50 || len(m.Events) != effectsFaultsListed || m.Events[0].EventID != 1 {
		t.Errorf("%d missed events give %d frames and %d events, %d listed from %+v; want all counted and %d listed from event 1",
			effectsFaultsListed+50, m.Count, m.EventCount, len(m.Events), m.Events[:min(1, len(m.Events))], effectsFaultsListed)
	}
}

// TestAMixRunsFramesReachTheEffectsMeasures: a run re-expresses its live-frame tally (mixFrames) as
// effects.json's subscribers, which the judge reads back into effects.missed_frames and
// effects.out_of_order. A run owed frames that missed and reordered none passes them. Seen failing
// first: before this change the run wrote no effects.json and effects() did not exist.
func TestAMixRunsFramesReachTheEffectsMeasures(t *testing.T) {
	t.Parallel()
	mr := newMixRun(&mixSetup{}, newLogger("test", io.Discard))
	mr.writes.add(mixWrite{marker: 1, entry: "POST /api/v1/issues/{key}/comments", status: 201, inWindow: true, eventType: evCommentCreated})
	commits := []commitRow{{EventID: 10, Type: "comment.created", Marker: 1}}

	missed := effectsMeasuresByID(t, mr.effects(42, commits, mixFrames{Events: 1, Expected: 2, Got: 1, Missed: 1}))
	wantEffect(t, missed, measureEffectsMissed, measureFail, 1)
	wantEffect(t, missed, measureEffectsOrder, measurePass, 0)
	wantEffect(t, missed, measureEffectsLost, measurePass, 0)

	reordered := effectsMeasuresByID(t, mr.effects(42, commits, mixFrames{Events: 1, Expected: 2, Got: 2, OutOfOrder: 1}))
	wantEffect(t, reordered, measureEffectsOrder, measureFail, 1)
	wantEffect(t, reordered, measureEffectsMissed, measurePass, 0)

	clean := effectsMeasuresByID(t, mr.effects(42, commits, mixFrames{Events: 1, Expected: 2, Got: 2}))
	for _, id := range []string{measureEffectsLost, measureEffectsDoubled, measureEffectsOrder, measureEffectsMissed} {
		wantEffect(t, clean, id, measurePass, 0)
	}
}

// TestCreatedIssueReadsTheProjectAndNumber reads the project and issue number of a created key.
func TestCreatedIssueReadsTheProjectAndNumber(t *testing.T) {
	t.Parallel()
	if p, n, ok := createdIssue([]byte(`{"key":"ACME-11","title":"x"}`)); !ok || p != "ACME" || n != 11 {
		t.Errorf("createdIssue = %q, %d, %t; want ACME, 11, true", p, n, ok)
	}
	for _, body := range []string{`{"key":""}`, `{"key":"ACME-"}`, `{"key":"ACME"}`, `{"key":"ACME-x"}`, `not json`} {
		if p, n, ok := createdIssue([]byte(body)); ok {
			t.Errorf("createdIssue(%s) = %q, %d, true; want no key", body, p, n)
		}
	}
}

func wantEffectState(t *testing.T, by map[string]measure, id string, state measureState) {
	t.Helper()
	m, ok := by[id]
	if !ok || !m.Gated || m.State != state {
		t.Errorf("%s = %+v, want a gated %s", id, m, state)
	}
}

// TestEffectsCountsOnlyTheWritesOwnPrimaryEvent: one write can append several events that all carry
// its marker (an issue create's issue.created and its spec artifact event), so effects() counts only
// the commit rows of the write's own primary event type. An issue create with an issue.created row
// and an artifact.created row of one marker is neither lost nor doubled; two issue.created rows of
// one marker are doubled. A write whose route appends no marker-carrying event (a claim) is left
// out of lost and doubled. Seen failing first: effects() counted every row of the marker, so the
// ordinary issue create read as doubled.
func TestEffectsCountsOnlyTheWritesOwnPrimaryEvent(t *testing.T) {
	t.Parallel()
	const nonce = 7159
	mr := newMixRun(&mixSetup{}, newLogger("test", io.Discard))
	mr.writes.add(mixWrite{marker: 1, entry: "POST /api/v1/issues", status: 201, inWindow: true, eventType: evIssueCreated})
	mr.writes.add(mixWrite{marker: 2, entry: "POST /api/v1/issues", status: 201, inWindow: true, eventType: evIssueCreated})
	mr.writes.add(mixWrite{marker: 3, entry: "POST /api/v1/issues/{key}/claim", status: 200, inWindow: true})
	commits := []commitRow{
		{EventID: 10, Type: evIssueCreated, Marker: 1},
		{EventID: 11, Type: evArtifactCreated, Marker: 1},
		{EventID: 20, Type: evIssueCreated, Marker: 2},
		{EventID: 21, Type: evIssueCreated, Marker: 2},
	}
	eff := mr.effects(nonce, commits, mixFrames{})
	if len(eff.Writes) != 2 {
		t.Errorf("effects.writes holds %d writes, want 2 (the claim is left out: it appends no marker-carrying event)", len(eff.Writes))
	}
	db := map[string]int{}
	for _, w := range eff.Writes {
		db[w.Ref] = w.DBCount
	}
	if db[markerTag(nonce, 1)] != 1 {
		t.Errorf("the ordinary create holds %d rows, want 1 (only its issue.created)", db[markerTag(nonce, 1)])
	}
	if db[markerTag(nonce, 2)] != 2 {
		t.Errorf("the doubled create holds %d rows, want 2 issue.created rows", db[markerTag(nonce, 2)])
	}
	m := effectsMeasuresByID(t, eff)
	wantEffect(t, m, measureEffectsLost, measurePass, 0)
	wantEffect(t, m, measureEffectsDoubled, measureFail, 1)
}

// TestAReplayedHandoffIsCommittedOnce: a handoff the replay writes through the head's server is
// counted committed once (db_count 1), not lost. Its handoff.recorded carries the handoff's id, not
// the body the marker is in, so this holds only while the commit trigger reads the marker from the
// handoff the event names.
func TestAReplayedHandoffIsCommittedOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, commitTriggerSQL); err != nil {
		t.Fatal(err)
	}
	handler := newAgentTestServer(t, database)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	copyTestPost(t, handler, "/api/v1/projects", fmt.Sprintf(`{"key":%q,"name":"Handoffs"}`, traceProject))
	copyTestPost(t, handler, "/api/v1/issues", fmt.Sprintf(`{"project":%q,"title":"Hand off","spec":"# Spec\n\nText.\n"}`, traceProject))

	const nonce, route = 314, "POST /api/v1/issues/{key}/handoffs/{phase}"
	mr := newMixRun(&mixSetup{}, newLogger("test", io.Discard))
	entry := &mixEntry{Name: route, Method: http.MethodPost, Route: "/api/v1/issues/{key}/handoffs/{phase}", Kind: kindWrite,
		source: &mixRoute{AnswerBytes: mixBytes{P50: 100, P95: 200}}}
	body, _ := mixBodyGens[route](mr.setup, entry, rand.New(rand.NewPCG(1, 1)), mixBodyIn{marker: markerTag(nonce, 1), session: traceSession})
	recs := newCollector[reqRec](1)
	mr.send(ctx, newAPI(server.URL, mixAgentToken, 1), mixRequest{entry: entry, method: http.MethodPost, path: "/api/v1/issues/" + traceIssue + "/handoffs/implement",
		caller: accesslog.KindSession, credential: accesslog.KindSharedToken, marker: 1, body: body}, true, &requestLoad{recs: recs})
	if sent := recs.snapshot(); len(sent) != 1 || sent[0].status != http.StatusCreated {
		t.Fatalf("the replayed handoff was answered %+v, want 201", sent)
	}
	commits, err := readCommits(ctx, isolatedTestDatabaseURL(t, ctx, database), nonce, mr.markers())
	if err != nil {
		t.Fatal(err)
	}
	eff := mr.effects(nonce, commits, mixFrames{})
	if len(eff.Writes) != 1 || eff.Writes[0].DBCount != 1 {
		t.Errorf("the replayed handoff's effects writes are %+v (commit rows %+v), want one %s committed once (db_count 1)", eff.Writes, commits, route)
	}
	wantEffect(t, effectsMeasuresByID(t, eff), measureEffectsLost, measurePass, 0)
}

// TestEveryMixWriteRouteHasAnEventTypeEntry: every write route the replay's body generators serve
// (mixBodyGens) has an entry in mixWriteEventType (an event type, or "" for a route that appends no
// marker-carrying event), so a route added to mixBodyGens later without one fails here rather than
// being silently left out of effects.lost and effects.doubled. Seen failing first against the partial
// map, which named only eight of the thirty routes.
func TestEveryMixWriteRouteHasAnEventTypeEntry(t *testing.T) {
	t.Parallel()
	for route := range mixBodyGens {
		if _, ok := mixWriteEventType[route]; !ok {
			t.Errorf("mix write route %q has no mixWriteEventType entry; map it to its primary event, or to %q with the reason it appends none", route, "")
		}
	}
}

func TestFinalTargetReplanValidatesItsNewPeakCredentials(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	token := readRoute(http.MethodGet, "/api/v1/issues/{key}", 90, spreadOf("key", []string{"ED-1"}))
	token.CallerKinds = map[string]float64{accesslog.KindToken: 90}
	token.RequestsPerHour[14] = 90
	deploy := targetRoute("POST /api/v1/deploys", accesslog.KindSharedToken, landing)
	deploy.RequestsPerDay = 100
	deploy.RequestsPerHour[3] = 100
	doc := mixDocument{Schema: mixSchema, Routes: []mixRoute{token, deploy}}
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}}}
	o := mixReplayOptions{rate: 1, sessions: 1, hour: mixHourPeak}
	s, err := planMixSetup(o, doc, "", rec, "", dryMixPools(16))
	if err != nil || s.hour != 3 {
		t.Fatalf("initial peak = %+v, %v; want hour 3", s, err)
	}
	s.credentials = mixCredentials{accesslog.KindSharedToken: nil}
	if err := s.credentialGaps(s.credentials); err != nil {
		t.Fatalf("dormant personal-token cohort failed initial preflight: %v", err)
	}
	st := &step{cfg: runConfig{mixReplay: s, ep: endpoints{pg: c.url}}, lg: newLogger("test", io.Discard)}
	if err := st.prepareMix(context.Background()); err == nil || !strings.Contains(err.Error(), "-personal-token-file") {
		t.Fatalf("final real-target peak accepted missing personal credentials: %v", err)
	}
}

// TestTheReplaysDocumentSocketCarriesTheBrowsersDeleteFence: on a server built at the head, the
// replay opens a document socket with the query a page of today's web app sends, in its order:
// schema_creatable, schema_version, delete_count and web_capabilities=document-delete, delete_count
// being the document's count of deletes, which the replay read with its document pools before the
// window: 2 for a document deleted twice and restored. The control is the socket as the replay
// opened it before, with neither delete_count nor web_capabilities, which the server takes for an
// earlier page's.
func TestTheReplaysDocumentSocketCarriesTheBrowsersDeleteFence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	handler := newAgentTestServer(t, database)
	editTestOK(t, handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": "TD", "name": "Document sockets"})
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "TD", "title": "Open the document", "spec": "# Spec\n\nThe page opens the document.\n"})
	var spec string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'TD-1' and is_primary`).Scan(&spec); err != nil {
		t.Fatalf("read TD-1's spec: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into artifact_deletions (artifact_id, delete_count) values ($1::uuid, 2)`, spec); err != nil {
		t.Fatalf("record two deletes of TD-1's spec: %v", err)
	}
	wire := &treesWire{handler: handler, path: "/ws/doc/"}
	server := httptest.NewServer(wire)
	t.Cleanup(server.Close)
	doc := mixDocument{Schema: mixSchema, Routes: []mixRoute{readRoute(http.MethodGet, "/api/v1/artifacts/{id}/text", 2*mixRefuseAbove)},
		Sockets: []mixSocket{{Route: mixDocSocketRoute, MeanConcurrent: 1}}}
	mr, _ := changedDrawer(t, isolatedTestDatabaseURL(t, ctx, database), doc, copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "TD", Issues: 1}}})
	st := &step{lg: newLogger("test", io.Discard), mix: mr}
	st.cfg.ep.dispatch = server.URL
	running, cancel := context.WithCancel(ctx)
	sockets := st.startDocSockets(running)
	read := wire.first(t, "the replay's document socket to reach the server")
	cancel()
	sockets.Wait()
	want := "schema_creatable=" + strconv.Itoa(pmdoc.SchemaCreatable()) + "&schema_version=" + strconv.Itoa(pmdoc.SchemaVersion()) +
		"&delete_count=2&web_capabilities=document-delete"
	if read.path != "/ws/doc/"+spec || read.query != want {
		t.Errorf("the replay opened %s?%s at the server, want /ws/doc/%s?%s", read.path, read.query, spec, want)
	}
}

// TestTheRunReadsTheOffsetOfPostgresClock: against the test Postgres, whose clock agrees with the
// runner's, the offset is near 0 and its bound, half the round trip of the read it came from, is
// positive. A Postgres that does not answer leaves both absent and says why.
func TestTheRunReadsTheOffsetOfPostgresClock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	got := readPGClockOffset(ctx, isolatedTestDatabaseURL(t, ctx, storetest.Open(t)))
	if got.Error != "" || got.AheadS == nil || got.BoundS == nil || math.Abs(*got.AheadS) > 0.5 || *got.BoundS <= 0 {
		read, _ := json.Marshal(got)
		t.Errorf("the offset read is %s, want one within 0.5 s of 0 and a positive bound", read)
	}
	failed := readPGClockOffset(ctx, missingPostgresForProbe(t))
	if failed.Error == "" || failed.AheadS != nil || failed.BoundS != nil {
		t.Errorf("a Postgres that does not answer gives the offset %+v, want no offset or bound and the error", failed)
	}
}

type callersEvent struct {
	kind, id string
	at       time.Time
}

func callersCopy(t *testing.T, events []callersEvent, logins []string) string {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	for i, e := range events {
		if _, err := database.Pool.Exec(ctx, `insert into events (seq, type, actor, payload, notify, created_at)
			values ($1, 'loadtest.fixture', jsonb_build_object('kind', $2::text, 'id', $3::text), '{}'::jsonb, false, $4)`, i+1, e.kind, e.id, e.at); err != nil {
			t.Fatalf("write the event of %s: %v", e.id, err)
		}
	}
	for _, login := range logins {
		if _, err := database.Pool.Exec(ctx, `insert into user_threads (login, thread_id, kind, project_key, read_through)
			values ($1, gen_random_uuid(), 'comment', 'ACME', now())`, login); err != nil {
			t.Fatalf("write a thread of %s: %v", login, err)
		}
	}
	return isolatedTestDatabaseURL(t, ctx, database)
}

func callersStep(t *testing.T, url string, routes []mixRoute, peak float64, rec copyRecord) (*step, error) {
	t.Helper()
	ctx := context.Background()
	for i := range routes {
		if routes[i].CallerKinds[accesslog.KindSession] > 0 {
			routes[i].Peers.Credentials = map[string]mixCount{accesslog.KindSharedToken: {Requests: routes[i].CallerKinds[accesslog.KindSession]}}
		}
	}
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: routes}
	doc.Sessions.Day = mixSessionStat{Peak: peak, AnswersPollsPerSecond: 1}
	first, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7}, doc, "", rec, "", mixPools{})
	if err != nil {
		t.Fatalf("the run's first plan refuses: %v", err)
	}
	first.credentials = mixCredentials{accesslog.KindSharedToken: nil}
	st := newMixStep(runConfig{mixReplay: first}, newLogger("test", io.Discard), 7159)
	st.cfg.ep.pg = url
	if err := st.prepareMix(ctx); err != nil {
		t.Fatalf("the step's prepare refuses: %v", err)
	}
	t.Cleanup(st.mix.setup.edits.close)
	return st, st.prepareMixCallers(ctx)
}

func callersRecord(multiple int, from, to time.Time) copyRecord {
	return copyRecord{Multiple: multiple, ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: 1}},
		Census: copyCensus{LiveSessions: &copyLiveSessions{Copy: copyLiveSessionCount{From: from, To: to}}}}
}

func inboxRoute(callers int) mixRoute {
	inbox := readRoute(http.MethodGet, "/api/v1/inbox", 86400)
	inbox.CallerKinds = map[string]float64{mixPersonKind: 86400}
	inbox.Peers.CallerKinds = map[string]mixCount{mixPersonKind: {Requests: 86400, Callers: callers}}
	return inbox
}

// TestTheReplayActsAsTheCopysSessionsAndPeople: on a copy of multiple 3 whose window (copy.json's
// census.live_sessions.copy) holds events of sessions ses-a and ses-b and whose ses-c wrote only
// before it, the run's 9 sessions are ses-a, ses-b and their replicas' ids, -r1 and -r2, each once
// in the run's seeded order and then again from the first: the answers poll, a {session_id} route,
// the listener's registrations and the messages to sessions name those six alone. That holds
// whether the copy's replica events name the original session or the replica's own id. A person's
// read acts as one of the copy's logins with an inbox, over as many of them as production's line
// counts distinct people on the route, and never as a made-up person-N; the mix's record names
// both sources with their counts.
func TestTheReplayActsAsTheCopysSessionsAndPeople(t *testing.T) {
	t.Parallel()
	want := []string{"ses-a", "ses-a-r1", "ses-a-r2", "ses-b", "ses-b-r1", "ses-b-r2"}
	logins := []string{"alice", "bob", "carol"}
	for _, c := range []struct {
		name    string
		renamed bool
	}{
		{"the replicas' events name the original session", false},
		{"the replicas' events name the replica's session", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			to := time.Now().UTC().Truncate(time.Second)
			from := to.Add(-24 * time.Hour)
			var events []callersEvent
			for replica := range 3 {
				for _, e := range []callersEvent{{"session", "ses-a", to.Add(-time.Hour)}, {"session", "ses-b", to.Add(-2 * time.Hour)},
					{"session", "ses-b", to.Add(-3 * time.Hour)}, {"session", "ses-c", from.Add(-time.Hour)}, {"user", "dave", to.Add(-time.Hour)},
					{"session", "legion-daemon:ACME", to.Add(-time.Hour)}} {
					if c.renamed && e.kind == "session" && replica > 0 {
						e.id += "-r" + strconv.Itoa(replica)
					}
					events = append(events, e)
				}
			}
			url := callersCopy(t, events, append(logins, "alice"))
			routes := []mixRoute{readRoute(http.MethodGet, "/api/v1/agents/{session_id}/answers", 86400),
				readRoute(http.MethodGet, "/api/v2/agents/{session_id}/messages", 86400), inboxRoute(2)}
			st, err := callersStep(t, url, routes, 9, callersRecord(3, from, to))
			if err != nil {
				t.Fatalf("the run does not act as the copy's sessions and people: %v", err)
			}
			if len(st.ids) != 9 || !slices.Equal(slices.Sorted(slices.Values(st.ids[:6])), want) || !slices.Equal(st.ids[6:], st.ids[:3]) {
				t.Fatalf("the run's sessions are %q, want %q in some order and then its first three again", st.ids, want)
			}
			d := newMixDrawer(st.mix.setup, st.ids, 1, func() int64 { return 1 })
			r := rand.New(rand.NewPCG(5, 11))
			polled, named, people := map[string]int{}, map[string]int{}, map[string]int{}
			for range 3000 {
				req, ok := d.draw(r)
				if !ok {
					t.Fatalf("%s was not drawn", req.entry.Name)
				}
				segments := strings.Split(req.path, "/")
				switch req.entry.Route {
				case "/api/v1/agents/{session_id}/answers":
					polled[segments[4]]++
				case "/api/v2/agents/{session_id}/messages":
					named[segments[4]]++
				case "/api/v1/inbox":
					people[req.who.person]++
				}
			}
			for what, drawn := range map[string]map[string]int{"the answers poll": polled, "GET /api/v2/agents/{session_id}/messages": named} {
				if got := slices.Sorted(maps.Keys(drawn)); !slices.Equal(got, want) {
					t.Errorf("%s named the sessions %q, want %q", what, got, want)
				}
			}
			got := slices.Sorted(maps.Keys(people))
			if len(got) != 2 || !slices.Contains(logins, got[0]) || !slices.Contains(logins, got[1]) {
				t.Errorf("GET /api/v1/inbox read as %q, want two of the copy's logins %q, as production's line counts two people", got, logins)
			}
			for _, login := range got {
				if strings.HasPrefix(login, "person-") {
					t.Errorf("GET /api/v1/inbox read as the made-up %s", login)
				}
			}
			for _, id := range mixMessageSessions(st.ids) {
				if !slices.Contains(want, id) {
					t.Errorf("the run messages session %s, which is none of %q", id, want)
				}
			}
			var mu sync.Mutex
			var registered []string
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					SessionID string `json:"session_id"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				mu.Lock()
				registered = append(registered, body.SessionID)
				mu.Unlock()
				_, _ = io.WriteString(w, `{}`)
			}))
			t.Cleanup(listener.Close)
			st.cfg.ep.listener = listener.URL
			st.registerSessions(ctx, &natsSessions{relay: newRelaySessions(len(st.ids), 1, false)})
			if slices.Sort(registered); !slices.Equal(registered, slices.Sorted(slices.Values(st.ids))) {
				t.Errorf("the listener registered %q, want the run's sessions %q", registered, st.ids)
			}
			wantCallers := &mixCallers{Sessions: mixSessionsDrawn{From: from, To: to, PerReplica: 2, Replicas: 3, RunSessions: 9}, People: mixPeopleDrawn{Logins: 3}}
			if rec := st.mix.record(nil, nil, nil, mixSocketCounts{}); !reflect.DeepEqual(rec.Callers, wantCallers) {
				t.Errorf("summary.json's mix names the callers %+v, want %+v", rec.Callers, wantCallers)
			}
		})
	}
}

// TestTheReplayRefusesACopyWithNoOneToActAs: a run refuses to start, naming why, on a copy whose
// copy.json counts no live sessions, on a copy that holds no session that wrote an event in the
// census's window, and, for a mix that sends a person's requests, on a copy that holds no login
// with an inbox.
func TestTheReplayRefusesACopyWithNoOneToActAs(t *testing.T) {
	t.Parallel()
	to := time.Now().UTC().Truncate(time.Second)
	from := to.Add(-24 * time.Hour)
	inWindow := []callersEvent{{"session", "ses-a", to.Add(-time.Hour)}}
	poll := readRoute(http.MethodGet, "/api/v1/agents/{session_id}/answers", 86400)
	noCensus := callersRecord(1, from, to)
	noCensus.Census.LiveSessions = nil
	for _, c := range []struct {
		name   string
		events []callersEvent
		logins []string
		routes []mixRoute
		rec    copyRecord
		want   []string
	}{
		{"no census", inWindow, []string{"alice"}, []mixRoute{poll}, noCensus, []string{"census.live_sessions"}},
		{"no session in the window", []callersEvent{{"session", "ses-c", from.Add(-time.Hour)}, {"user", "alice", to.Add(-time.Hour)}}, []string{"alice"},
			[]mixRoute{poll}, callersRecord(1, from, to), []string{"no session", from.Format(time.RFC3339), to.Format(time.RFC3339)}},
		{"no login with an inbox", inWindow, nil, []mixRoute{poll, inboxRoute(2)}, callersRecord(1, from, to), []string{"GET /api/v1/inbox", "no login"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			url := callersCopy(t, c.events, c.logins)
			_, err := callersStep(t, url, slices.Clone(c.routes), 4, c.rec)
			for _, want := range c.want {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("the run started with %v, want a refusal naming %q", err, want)
				}
			}
		})
	}
	url := callersCopy(t, inWindow, nil)
	if _, err := callersStep(t, url, []mixRoute{poll}, 4, callersRecord(1, from, to)); err != nil {
		t.Errorf("a mix that sends no person's request refused a copy with no login with an inbox: %v", err)
	}
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestBusDeliveriesAreReadFromTheEventsRows: the bus path's times are the window's events alone, each
// from its created_at to its published_at; one still unpublished past the limit counts as over it,
// with no p99 where the p99 is such an event; and an event the outbox never sends (one pending, one
// withdrawn) counts nowhere. A read that fails names its error.
func TestBusDeliveriesAreReadFromTheEventsRows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice')`); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	to := from.Add(15 * time.Minute)
	seq := 0
	add := func(n int, typ, payload string, created time.Time, took *time.Duration) {
		t.Helper()
		var published *time.Time
		if took != nil {
			published = new(created.Add(*took))
		}
		if _, err := database.Pool.Exec(ctx, `
			with written as (
				insert into events (project_key, seq, type, actor, payload, notify, created_at)
				select 'ACME', $1::int + n, $2, '{"kind":"user","id":"alice"}', $3::jsonb, false, $4 from generate_series(1, $6::int) n
				returning id)
			insert into event_delivery_state (id, published_at) select id, $5::timestamptz from written`,
			seq, typ, payload, created, published, n); err != nil {
			t.Fatal(err)
		}
		seq += n
	}
	pg := isolatedTestDatabaseURL(t, ctx, database)
	add(99, "comment.created", `{}`, from, new(200*time.Millisecond))
	add(1, "comment.created", `{}`, from.Add(time.Minute), new(3*time.Second))
	add(5, "comment.created", `{}`, from.Add(-time.Second), new(time.Minute))
	add(5, "comment.created", `{}`, to, new(time.Minute))
	add(5, "comment.created", `{"pending":true}`, from, nil)
	add(5, "message.withdrawn", `{}`, from, new(time.Duration(0)))
	if got, want := readBusDeliveries(ctx, pg, from, to), (&deliveryTimes{Count: 100, WithinLimit: 99, P99S: new(0.2)}); !reflect.DeepEqual(got, want) {
		t.Errorf("the window's bus deliveries are %s, want %s", asJSON(t, got), asJSON(t, want))
	}
	add(2, "comment.created", `{}`, to.Add(-time.Second), nil)
	if got, want := readBusDeliveries(ctx, pg, from, to), (&deliveryTimes{Count: 102, WithinLimit: 99, Unpublished: 2}); !reflect.DeepEqual(got, want) {
		t.Errorf("with 2 events unpublished they are %s, want %s", asJSON(t, got), asJSON(t, want))
	}
	if got := readBusDeliveries(ctx, "postgres://loadtest@127.0.0.1:1/none?connect_timeout=5", from, to); got.Unmeasured == "" || got.Count != 0 {
		t.Errorf("a read of a server that is not there gave %+v, want it unmeasured, naming the error", got)
	}
}
