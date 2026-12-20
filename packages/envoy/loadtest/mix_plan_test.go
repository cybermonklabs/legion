package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
)

// A mix of the given routes at requestsPerDay each, every one a session's, with sessions that poll.
func serverRoutesMix(routes []dispatchapi.MountedRoute, requestsPerDay float64) mixDocument {
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion}
	doc.Sessions.Day = mixSessionStat{Peak: 4, AnswersPollsPerSecond: 1}
	for _, route := range routes {
		class := classifyRoute(route.Method, route.Pattern)
		doc.Routes = append(doc.Routes, mixRoute{Method: route.Method, Route: route.Pattern, Family: class.Family, Kind: class.Kind,
			RequestsPerDay: requestsPerDay, Basis: mixBasisExact, CallerKinds: map[string]float64{"session": requestsPerDay},
			AnswerBytes: mixBytes{P50: 200, P95: 2000}})
	}
	return doc
}

// planServerMix plans the replay of doc on the fixture's copy record over dry pools.
func planServerMix(t *testing.T, doc mixDocument) *mixSetup {
	t.Helper()
	rec, _, err := readCopyRecordPath(copyFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7}, doc, "", rec, "", dryMixPools(64))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// leftOutWhy is why the plan left the route named out, "" where it did not.
func leftOutWhy(s *mixSetup, name string) string {
	for _, out := range s.leftOut {
		if out.Name == name {
			return out.Why
		}
	}
	return ""
}

// The reads of the named day whose subject is in their query (the reference targets, a
// repository's deploys, an issue's resolve, the bodies of named handoffs, a document's changes,
// the references of /api/v2) each go out naming that subject, and none is refused.
func TestAReadWhoseSubjectIsInItsQuerySendsIt(t *testing.T) {
	subjects := map[string]string{
		"GET /api/v1/reference-targets":            "ref",
		"GET /api/v1/deploys":                      "repo",
		"GET /api/v1/issues/resolve":               "ref",
		"GET /api/v1/issues/{key}/handoffs/bodies": "ids",
		"GET /api/v1/artifacts/{id}/changes":       "from",
		"GET /api/v2/references":                   "to",
	}
	var routes []dispatchapi.MountedRoute
	for _, mount := range sortedKeys(subjects) {
		method, pattern, _ := strings.Cut(mount, " ")
		routes = append(routes, dispatchapi.MountedRoute{Method: method, Pattern: pattern})
	}
	s := planServerMix(t, serverRoutesMix(routes, 2*mixRefuseAbove))
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(3, 5))
	sent := map[string]int{}
	for range 600 {
		req := d.draw(r)
		mount := req.entry.Method + " " + req.entry.Route
		_, rawQuery, _ := strings.Cut(req.path, "?")
		query, err := url.ParseQuery(rawQuery)
		if err != nil {
			t.Fatalf("%s: %v", req.path, err)
		}
		if query.Get(subjects[mount]) == "" {
			t.Errorf("%s went out with no %s: %s", mount, subjects[mount], req.path)
		}
		sent[mount]++
	}
	for mount := range subjects {
		if sent[mount] == 0 {
			t.Errorf("the replay sent no %s", mount)
		}
	}
}

// An id the copy keeps once (a broadcast, a delivery run) goes out as production named it, an id
// it multiplies (an ask) as one of its replicas, and an id of a table the copy leaves out (a
// definition) is left out by name, not sent.
func TestAnIDTheCopyKeepsOnceIsSentAsItself(t *testing.T) {
	const broadcast, run, ask, definition = "6b0c1a1e-1f2a-4c55-9b6d-1a2b3c4d5e6f", "123456789", "2f6d4a90-77aa-4c1b-8c3e-0a1b2c3d4e5f", "0d1e2f3a-4b5c-4d6e-8f70-1a2b3c4d5e6f"
	spread := func(key string) []mixKeySpread {
		return []mixKeySpread{{Hole: "id", Top: []mixKeyWeight{{Key: key, Weight: 1}}, Distinct: 1}}
	}
	doc := serverRoutesMix([]dispatchapi.MountedRoute{
		{Method: http.MethodGet, Pattern: "/api/v1/broadcasts/{id}"},
		{Method: http.MethodGet, Pattern: "/api/v1/delivery/runs/{id}"},
		{Method: http.MethodGet, Pattern: "/api/v1/asks/{id}"},
		{Method: http.MethodGet, Pattern: "/api/v1/definitions/{id}"},
	}, mixRefuseAbove)
	for i, key := range []string{broadcast, run, ask, definition} {
		doc.Routes[i].Keys = spread(key)
	}
	s := planServerMix(t, doc)
	if s.copy.Multiple < 2 {
		t.Fatalf("the fixture's copy has multiple %d, which makes no replica", s.copy.Multiple)
	}
	if why := leftOutWhy(s, "GET /api/v1/definitions/{id}"); why == "" {
		t.Errorf("the replay does not leave out GET /api/v1/definitions/{id}, whose rows the copy omits")
	}
	d := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(5, 7))
	replicas := 0
	for range 2000 {
		req := d.draw(r)
		id := req.path[strings.LastIndex(req.path, "/")+1:]
		switch req.entry.Route {
		case "/api/v1/broadcasts/{id}":
			if id != broadcast {
				t.Fatalf("GET /api/v1/broadcasts/{id} named %s, and the copy keeps broadcast %s once, under its own id", id, broadcast)
			}
		case "/api/v1/delivery/runs/{id}":
			if id != run {
				t.Fatalf("GET /api/v1/delivery/runs/{id} named %s, and the copy keeps run %s once, under its own id", id, run)
			}
		case "/api/v1/asks/{id}":
			if id != ask {
				replicas++
			}
		case "/api/v1/definitions/{id}":
			t.Fatalf("the replay sent %s, a definition the copy omits", req.path)
		}
	}
	if replicas == 0 {
		t.Errorf("GET /api/v1/asks/{id} named ask %s itself every time, and the copy holds it under each replica's id", ask)
	}
}

// A run that adds a route through -mix-change is judged on that route, and a run that moves all of
// a route's requests to another is not judged on the route it emptied: judge-input reads the
// families and the routes over 1,000 a day from the run's planned entries, not from the saved mix.
func TestTheJudgeJudgesTheRoutesTheRunPlanned(t *testing.T) {
	s := mixTestSetup(t, mixReplayOptions{changes: []string{
		"add GET /api/v2/issues/{key}?exclude=artifacts like GET /api/v1/issues/{key} share=0.1",
		"move 1.0 GET /api/v1/issues/{key}/references -> GET /api/v1/issues/{key}",
	}})
	plan := newMixRun(s, log.New(io.Discard, "", 0)).record(nil, nil, nil, mixSocketCounts{})
	dir := judgeInputFixture(t)
	b, err := json.Marshal(summary{Mix: plan})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, summaryFileName), b)
	saved, _, err := readMixFile(mixFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	if b, err = json.Marshal(saved); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, "mix-2026-11-30.json"), b)

	j := readAssembledInput(t, dir)
	if got := j.RouteDaily["GET /api/v2/issues/{key}"]; got != 25000 {
		t.Errorf("route_daily holds GET /api/v2/issues/{key} at %d, want the 25,000 a day the change adds (a tenth of the issue read's 250,000)", got)
	}
	if got, ok := j.RouteDaily["GET /api/v1/issues/{key}/references"]; ok {
		t.Errorf("route_daily holds GET /api/v1/issues/{key}/references at %d, a route the run moved all of", got)
	}
	if slices.Contains(j.Families, routeClass{familyReferences, kindRead}) {
		t.Errorf("families = %+v, and the run sent no read of the references family", j.Families)
	}
	in, _, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	measures := runJudgeMeasures(in)
	if !hasMeasure(measures, fmt.Sprintf(measureRouteIDFormat, "GET", "/api/v2/issues/{key}", "p95")) {
		t.Errorf("the judge has no p95 line for GET /api/v2/issues/{key}, a route of 25,000 a day the run sent")
	}
	// The replay's own per-entry counts (replay.<entry>.*) still name the emptied entry, at 0; the
	// route and family lines are the judged ones.
	for _, m := range measures {
		if strings.HasPrefix(m.ID, "route.GET /api/v1/issues/{key}/references.") || strings.HasPrefix(m.ID, "family."+string(familyReferences)+".") {
			t.Errorf("the judge judges %s (%s), which the run sent nothing of", m.ID, m.State)
		}
	}
}

func writeTestFile(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := writeFileAtomic(path, b); err != nil {
		t.Fatal(err)
	}
}
