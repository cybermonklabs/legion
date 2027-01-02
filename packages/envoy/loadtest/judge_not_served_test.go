package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAnAddressThatTheServerDoesNotServeFailsTheRun(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := func(status int, body string) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/lost/"):
			answer(http.StatusNotFound, `{"code":"NOT_FOUND","error":"no route for GET `+r.URL.Path+`"}`)
		case strings.HasPrefix(r.URL.Path, "/api/v2/lost/"):
			answer(http.StatusNotFound, `{"code":"NO_ROUTE","error":"no route for GET `+r.URL.Path+`"}`)
		case strings.HasPrefix(r.URL.Path, "/api/v1/ended/"):
			answer(http.StatusGone, `{"code":"API_V1_ENDED","error":"/api/v1 ended"}`)
		case r.URL.Query().Has("extra"):
			answer(http.StatusBadRequest, `{"code":"QUERY_KEY_UNKNOWN","error":"unknown query key extra"}`)
		case strings.HasSuffix(r.URL.Path, "/missing"):
			answer(http.StatusNotFound, `{"code":"NOT_FOUND","error":"the item was not found"}`)
		case strings.HasSuffix(r.URL.Path, "/deleted"):
			answer(http.StatusGone, `{"code":"ARTIFACT_DELETED","error":"this document was deleted"}`)
		default:
			answer(http.StatusOK, `{}`)
		}
	}))
	t.Cleanup(server.Close)
	const warmup, window = false, true
	type send struct {
		route, path string
		in          bool
		times       int
	}
	items := "/api/v2/items/{id}"
	for _, c := range []struct {
		name           string
		sends          []send
		failed         float64
		line, warning  string
		rows           []string
		warningsLogged int
	}{
		{"an unknown v1 route", []send{{"/api/v1/lost/{id}", "/api/v1/lost/secret-id", window, 3}}, 3,
			"GET /api/v1/lost/{id}: 3 of 3 sent (no route)", "", []string{"| GET /api/v1/lost/{id} | no route | 3 | 3 | 100.0% | 0 | 0 | - |"}, 1},
		{"an unknown v2 route", []send{{"/api/v2/lost/{id}", "/api/v2/lost/secret-id", window, 1}}, 1,
			"GET /api/v2/lost/{id}: 1 of 1 sent (no route)", "", nil, 1},
		{"an ended route", []send{{"/api/v1/ended/{id}", "/api/v1/ended/secret-id", window, 2}}, 2,
			"GET /api/v1/ended/{id}: 2 of 2 sent (route ended)", "", nil, 1},
		{"an unknown query field", []send{{items, "/api/v2/items/a?limit=5", window, 6}, {items, "/api/v2/items/a?limit=5&extra=secret-value", window, 2}}, 2,
			"GET " + items + "?extra&limit: 2 of 2 sent (QUERY_KEY_UNKNOWN)", "", nil, 1},
		{"one address, refused in the warm-up and the window", []send{{"/api/v1/lost/{id}", "/api/v1/lost/secret-id", warmup, 4}, {"/api/v1/lost/{id}", "/api/v1/lost/secret-other", window, 1}}, 1,
			"GET /api/v1/lost/{id}: 1 of 1 sent (no route)", "GET /api/v1/lost/{id}: 4 of 4 sent (no route)",
			[]string{"| GET /api/v1/lost/{id} | no route | 1 | 1 | 100.0% | 4 | 4 | 100.0% |"}, 1},
		{"a route that some answers of hold", []send{{items, "/api/v2/items/a", window, 3}, {items, "/api/v2/items/missing", window, 2}, {items, "/api/v2/items/deleted", window, 2}}, 0, "", "", nil, 0},
		{"the warm-up alone", []send{{"/api/v1/ended/{id}", "/api/v1/ended/secret-id", warmup, 5}, {items, "/api/v2/items/a", window, 3}}, 0,
			"", "GET /api/v1/ended/{id}: 5 of 5 sent (route ended)", []string{"| GET /api/v1/ended/{id} | route ended | 0 | 0 | - | 5 | 5 | 100.0% |"}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var log bytes.Buffer
			setup := &mixSetup{}
			for _, s := range c.sends {
				if setup.entry("GET "+s.route) == nil {
					setup.entries = append(setup.entries, &mixEntry{Name: "GET " + s.route, Method: http.MethodGet, Route: s.route, source: &mixRoute{}})
				}
			}
			mr := newMixRun(setup, newLogger("test", &log))
			a := newAPI(server.URL, "", 1)
			load := &requestLoad{recs: newCollector[reqRec](16)}
			for _, s := range c.sends {
				for range s.times {
					mr.send(t.Context(), a, mixRequest{entry: setup.entry("GET " + s.route), method: http.MethodGet, path: s.path}, s.in, load)
				}
			}
			written, err := json.Marshal(summary{Mix: mr.record(nil, nil, nil, mixSocketCounts{})})
			if err != nil {
				t.Fatal(err)
			}
			var sum summary
			if err := json.Unmarshal(written, &sum); err != nil {
				t.Fatal(err)
			}
			in := tenfoldLoad()
			in.Load.NotServed = loadFactsOf(metaFile{}, sum, winStart, winStart.Add(time.Hour)).NotServed
			for _, floors := range []string{"", floorsTenfold} {
				in.Floors = floors
				m := measureByID(t, runJudgeMeasures(in), measureLoadNotServed)
				state := measurePass
				if c.failed > 0 {
					state = measureFail
				}
				if m.State != state || !m.Gated || m.Value == nil || *m.Value != c.failed || m.Reason != c.line {
					t.Errorf("with the floors %q the line is %+v, want a gated %s at %g with the reason %q", floors, m, state, c.failed, c.line)
				}
			}
			var wantFailed []string
			if c.failed > 0 {
				wantFailed = []string{measureLoadNotServed}
			}
			if failed := failedLoadLines(in); !slices.Equal(failed, wantFailed) {
				t.Errorf("the load fails at %q, want %q", failed, wantFailed)
			}
			ms := runJudgeMeasures(in)
			if at := slices.IndexFunc(ms, func(m measure) bool { return m.ID == measureLoadNotServedInWarmup }); (at >= 0) != (c.warning != "") ||
				at >= 0 && (ms[at].Gated || ms[at].State != measurePass || ms[at].Reason != "warning: "+c.warning) {
				t.Errorf("the warm-up's line is at %d of the measures %+v, want the ungated warning %q, or no line without one", at, ms, c.warning)
			}
			md := renderReportMarkdown(judgeReport(in, reportRun{}, ms))
			for _, row := range c.rows {
				if !strings.Contains(md, row) {
					t.Errorf("the report does not hold the row %s:\n%s", row, md)
				}
			}
			if strings.Contains(md, "does not serve") != (c.warningsLogged > 0) {
				t.Errorf("the report names an address that the server does not serve: %t, want %t", c.warningsLogged == 0, c.warningsLogged > 0)
			}
			if strings.Contains(string(written)+md+log.String(), "secret") {
				t.Error("the record, the report or the log holds a value of an address")
			}
			if n := strings.Count(log.String(), "WARNING: the server does not serve "); n != c.warningsLogged {
				t.Errorf("the log warns %d times, want %d:\n%s", n, c.warningsLogged, log.String())
			}
		})
	}
}

func TestARunThatDidNotCountTheAddressesNotServedHasNoVerdictOfThem(t *testing.T) {
	t.Parallel()
	var sum summary
	if err := json.Unmarshal([]byte(`{"mix":{"rate_multiple":10}}`), &sum); err != nil {
		t.Fatal(err)
	}
	in := tenfoldLoad()
	in.Load.NotServed = loadFactsOf(metaFile{}, sum, winStart, winStart.Add(time.Hour)).NotServed
	if m := measureByID(t, runJudgeMeasures(in), measureLoadNotServed); m.State != measureUnmeasured || m.Gated || m.Value != nil || m.Reason == "" {
		t.Errorf("a record without the count gives %+v, want an ungated line with no value and the reason", m)
	}
}

func TestTheLineNamesTheAddressesWithTheMostRequestsAndCountsTheRest(t *testing.T) {
	t.Parallel()
	var ledger addressLedger
	for i := range notServedNamedInLine + 2 {
		for range i + 1 {
			ledger.add("GET /api/v1/"+string(rune('a'+i)), notServedNoRoute, true)
		}
	}
	in := tenfoldLoad()
	in.Load.NotServed = ledger.notServed()
	m := measureByID(t, runJudgeMeasures(in), measureLoadNotServed)
	if m.Value == nil || *m.Value != 78 || !strings.HasPrefix(m.Reason, "GET /api/v1/l: 12 of 12 sent (no route); ") ||
		strings.Contains(m.Reason, "/api/v1/b:") || !strings.HasSuffix(m.Reason, "; and 2 more in the report's table of them") {
		t.Errorf("12 addresses with 78 requests give %+v, want the 10 largest and the number of the others", m)
	}
}

func TestARouteLeftOutOnPurposeIsHeldToNoPlannedCount(t *testing.T) {
	t.Parallel()
	in := withoutEntry(tenfoldLoad(), busyRoute)
	if failed := failedLoadLines(in); !slices.Contains(failed, busyLine) {
		t.Fatalf("a run that never sent %s fails at %q, want %s among them", busyRoute, failed, busyLine)
	}
	load := *in.Load
	load.MixChanges = []string{"leave-out GET " + busyRoute}
	load.LeftOut = []mixLeftOut{{Name: "GET " + busyRoute, RequestsPerDay: 864_000, Why: mixLeftOutOnPurpose}}
	in.Load = &load
	if failed := failedLoadLines(in); len(failed) != 0 {
		t.Errorf("a run that leaves %s out on purpose fails at %q", busyRoute, failed)
	}
	ms := runJudgeMeasures(in)
	if slices.ContainsFunc(ms, func(m measure) bool { return m.ID == busyLine }) {
		t.Errorf("a route left out on purpose has the line %s", busyLine)
	}
	if md, row := renderReportMarkdown(judgeReport(in, reportRun{}, ms)), "| GET "+busyRoute+" | 864000.0 | "+mixLeftOutOnPurpose+" |"; !strings.Contains(md, row) {
		t.Errorf("the report does not hold the row %s:\n%s", row, md)
	}
}

func TestAMovedRouteIsJudgedByItsOldLineOfTheMixAtItsNewAddress(t *testing.T) {
	t.Parallel()
	const newRoute = "/api/v2/issues/{key}"
	in := tenfoldLoad()
	routes := slices.Clone(in.Plan.Doc.Routes)
	at := slices.IndexFunc(routes, func(r mixRoute) bool { return r.Route == busyRoute })
	routes[at].Statuses = map[string]float64{"2xx": 40, "4xx": 60}
	in.Plan.Doc.Routes = routes
	sum := summary{
		Mix: &mixRecord{
			Entries: []mixEntryRecord{
				{Name: "GET " + busyRoute, Method: http.MethodGet, Route: newRoute, MovedFrom: "GET " + busyRoute, Family: routes[at].Family, Kind: routes[at].Kind,
					PerSecond: 100, RequestsPerDay: 10, Offered: 360_000, Sent: 360_000, Answered: 1000},
				{Name: mountPattern(rumForward), Method: http.MethodPost, Route: "/api/internal/rum/forward", MovedFrom: mountPattern(rumForward), Answered: 1000, FiveXX: 3},
			},
			Differences: &mixDifferences{Addresses: []mixAddressMoved{{From: "GET " + busyRoute, To: "GET " + newRoute, Offered: 360_000, Sent: 360_000}}},
			Changes:     []mixChange{{Op: "move", Target: "GET " + busyRoute}},
		},
		Requests: requestsSummary{Routes: map[string]routeSummary{
			"GET " + busyRoute:       {Codes: map[string]int{"404 NOT_FOUND": 900}},
			mountPattern(rumForward): {Codes: map[string]int{rumDisabled: 3}},
		}},
	}
	in.Entries = append(withoutEntry(in, busyRoute).Entries, replayEntries(sum)...)
	in.EntryCodes = entryCodes(sum)
	in.RouteCalls = slices.Clone(in.RouteCalls)
	for i := range in.RouteCalls {
		if in.RouteCalls[i].Route == busyRoute {
			in.RouteCalls[i].Route = newRoute
		}
	}
	if failed := failedLoadLines(in); !slices.Contains(failed, busyLine) {
		t.Fatalf("with no record of the move the load fails at %q, want %s among them", failed, busyLine)
	}
	load := *in.Load
	load.Addresses = loadFactsOf(metaFile{}, sum, winStart, winStart.Add(time.Hour)).Addresses
	in.Load = &load
	if failed := failedLoadLines(in); len(failed) != 0 {
		t.Errorf("a run that sent %s as %s fails at %q", busyRoute, newRoute, failed)
	}
	if m := measureByID(t, runJudgeMeasures(in), "load.route.GET "+newRoute); m.State != measurePass || m.Value == nil || *m.Value != 360_000 {
		t.Errorf("the line of the new address is %+v, want a pass at the 360000 requests sent", m)
	}
	if compared := in.comparedRoutes().Routes; !slices.ContainsFunc(compared, func(r comparedRoute) bool { return r.Route == "GET "+newRoute && r.Requests > 0 }) {
		t.Errorf("the calls of %s are compared as %+v, want the requests of the new address", busyRoute, compared)
	}
	if refused := in.refusals().Entries; len(refused) != 0 {
		t.Errorf("the run was refused as often as production at the old address, and the report names %+v", refused)
	}
	if _, daily := plannedFamiliesAndRouteDaily(sum.Mix, in.Plan.Doc); daily["GET "+newRoute] != int64(routes[at].RequestsPerDay) {
		t.Errorf("the daily requests are %v, want those of the old address in the mix file, %g", daily, routes[at].RequestsPerDay)
	}
	if changed := changedRoutes(sum.Mix); !slices.Equal(changed, []string{"GET " + newRoute}) {
		t.Errorf("the changed routes are %q, want the new address", changed)
	}
	rum := in.Entries[len(in.Entries)-1]
	if rum.RUMDisabled != 3 || rum.FiveXX != 0 {
		t.Errorf("the moved RUM entry is %+v, want its 3 answers that RUM is off apart from the failures", rum)
	}
}

func TestEachNewAddressOfAnOldOneIsJudgedByItsShare(t *testing.T) {
	t.Parallel()
	const comments, threads, lookup = "GET /api/v2/issues/{key}/comments", "GET /api/v2/issues/{key}/comment-threads", "GET /api/v2/issues/{key}/artifacts"
	in := tenfoldLoad()
	share := func(route string) float64 {
		i := slices.IndexFunc(in.comparedRoutes().Routes, func(r comparedRoute) bool { return r.Route == route })
		if i < 0 {
			t.Fatalf("the calls of %s are not compared", route)
		}
		return in.comparedRoutes().Routes[i].Share
	}
	whole := share("GET " + busyRoute)
	record := &mixRecord{
		Entries: []mixEntryRecord{{Name: "GET " + busyRoute, Method: http.MethodGet, Route: "/api/v2/issues/{key}/comment-threads", MovedFrom: "GET " + busyRoute,
			Family: familyIssueRead, Kind: kindRead, PerSecond: 100, RequestsPerDay: 10, Offered: 360_000, Sent: 360_000, Answered: 360_000}},
		Differences: &mixDifferences{Addresses: []mixAddressMoved{
			{From: "GET " + busyRoute, To: comments + "?limit=1", Share: 0.5, Offered: 180_000, Sent: 180_000},
			{From: "GET " + busyRoute, To: comments + "?limit=200", Share: 0.25, Offered: 90_000, Sent: 90_000},
			{From: "GET " + busyRoute, To: threads, Share: 0.25, Offered: 90_000, Sent: 90_000},
			{From: "GET " + busyRoute, To: lookup + "?slug={slug}", Share: 0.25, Offered: 90_000, Sent: 90_000},
			{From: "GET " + smallRoute, Why: "no program calls it"},
		}},
	}
	in.Entries = append(withoutEntry(withoutEntry(in, busyRoute), smallRoute).Entries, replayEntries(summary{Mix: record})...)
	in.RouteCalls = slices.Clone(in.RouteCalls)
	busy := in.RouteCalls[slices.IndexFunc(in.RouteCalls, func(c runRouteCalls) bool { return c.Route == busyRoute })]
	for _, mount := range []string{comments, threads, lookup} {
		calls := busy
		calls.Method, calls.Route, _ = strings.Cut(mount, " ")
		in.RouteCalls = append(in.RouteCalls, calls)
	}
	load := *in.Load
	load.Addresses = loadFactsOf(metaFile{}, summary{Mix: record}, winStart, winStart.Add(time.Hour)).Addresses
	in.Load = &load
	if failed := failedLoadLines(in); len(failed) != 0 {
		t.Errorf("a run that sent each share at its new address fails at %q", failed)
	}
	ms := runJudgeMeasures(in)
	for mount, want := range map[string]float64{comments: 270_000, threads: 90_000, lookup: 90_000} {
		if m := measureByID(t, ms, "load.route."+mount); m.Value == nil || *m.Value != want {
			t.Errorf("the line of %s is %+v, want the %g requests sent there", mount, m, want)
		}
	}
	if slices.ContainsFunc(ms, func(m measure) bool { return m.ID == "load.route.GET "+smallRoute }) {
		t.Errorf("%s has no new address and still has a line", smallRoute)
	}
	if got := share(comments); got != whole*0.75 {
		t.Errorf("the calls of %s are compared at the share %g, want three quarters of %g", comments, got, whole)
	}
	if compared := in.comparedRoutes().Routes; slices.ContainsFunc(compared, func(r comparedRoute) bool { return r.Route == "" || r.Route == "GET "+smallRoute }) {
		t.Errorf("the calls are compared for %+v, want no row of an address that is not sent", compared)
	}
	_, daily := plannedFamiliesAndRouteDaily(record, in.Plan.Doc)
	if inFile := in.Plan.Doc.routesPerDay()["GET "+busyRoute]; daily[comments] != int64(inFile*0.75) || daily[threads] != int64(inFile*0.25) || daily[lookup] != int64(inFile*0.25) {
		t.Errorf("the daily requests are %v, want the shares of %g", daily, inFile)
	}
	if planned := plannedRoutes(record); !slices.Equal(planned, []string{lookup, threads, comments}) {
		t.Errorf("the planned routes are %q, want each new address", planned)
	}
	load.Addresses = slices.Clone(load.Addresses)
	load.Addresses[2].Sent = 80_000
	if failed := failedLoadLines(in); !slices.Equal(failed, []string{"load.route." + threads}) {
		t.Errorf("a run that sent too few requests to %s fails at %q, want that line alone", threads, failed)
	}
}
