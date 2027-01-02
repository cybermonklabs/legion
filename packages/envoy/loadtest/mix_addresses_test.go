package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

const (
	addressTestIssueRead = "GET /api/v1/issues/{key}"
	addressTestLegion    = "GET /api/v1/issues/{key}/legion"
	addressTestRelated   = "GET /api/v1/projects/{key}/related"
)

func planOfOldAddresses(t *testing.T) *mixSetup {
	t.Helper()
	doc := readTestJSON[mixDocument](t, mixFixtureFile)
	doc.Routes = slices.DeleteFunc(doc.Routes, func(r mixRoute) bool { return r.Method+" "+r.Route != addressTestIssueRead })
	for _, mount := range sortedKeys(mixAddresses) {
		if mount == mountPattern(rumForward) {
			continue
		}
		method, route, _ := strings.Cut(mount, " ")
		kind := kindWrite
		if method == http.MethodGet {
			kind = kindRead
		}
		doc.Routes = append(doc.Routes, mixRoute{Method: method, Route: route, Family: familyOther, Kind: kind, RequestsPerDay: mixRefuseAbove,
			Basis: mixBasisExact, CallerKinds: map[string]float64{"session": 60, mixPersonKind: 40}, AnswerBytes: mixBytes{P50: 200, P95: 2000}})
	}
	for i := range doc.Routes {
		doc.Routes[i].RequestsPerDay = mixRefuseAbove
	}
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

func plannedMounts(s *mixSetup) []string {
	var out []string
	for _, e := range s.entries {
		out = append(out, e.Method+" "+e.Route)
	}
	return out
}

func newMounts() []string {
	var out []string
	for _, old := range sortedKeys(mixAddresses) {
		out = append(out, mixAddresses[old].To)
	}
	return out
}

type drawnRequest struct {
	mixRequest
	held bool
}

func drawnOf(s *mixSetup) []drawnRequest {
	marker := int64(0)
	d := newMixDrawer(s, s.sessionIDs(), 7, func() int64 { marker++; return marker })
	r := rand.New(rand.NewPCG(3, 9))
	var out []drawnRequest
	for range 100 * len(s.entries) {
		req, held := d.draw(r)
		out = append(out, drawnRequest{req, held})
	}
	return out
}

func wireText(t *testing.T, req mixRequest) string {
	t.Helper()
	contentType, payload, err := requestPayload(req.body)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(fmt.Sprintf("%s %s %s %s", req.method, req.path, contentType, payload))
}

func senderText(req drawnRequest) string {
	return fmt.Sprintf("%s held %t: %+v %s %s %s %+v %s %s %t %t %t %d %q", req.entry.Name, req.held, req.who, req.caller, req.credential, req.daemonProject,
		req.author, req.reader, req.sender, req.browser, req.trees, req.asks, req.marker, req.sources)
}

// A server that has the old addresses gets the requests that it got before the table was there, also
// where it has the new addresses too, and where a line of the run moves one form of a route.
func TestAServerWithTheOldAddressesGetsTheSameRequests(t *testing.T) {
	t.Parallel()
	mix := mixOfReferencesInForms(t)
	for name, c := range map[string]struct {
		plan      func() *mixSetup
		readsOnly bool
	}{
		"the old addresses":        {plan: func() *mixSetup { return planOfOldAddresses(t) }},
		"a line that moves a form": {plan: func() *mixSetup { return setupOfReferences(t, mix, formsTestMove) }, readsOnly: true},
	} {
		plain, asked := c.plan(), c.plan()
		asked.moveAddresses(newRouteSet(append(plannedMounts(asked), newMounts()...)...))
		before, after := drawnOf(plain), drawnOf(asked)
		for i, want := range before {
			got := after[i]
			if senderText(got) != senderText(want) || got.conditional != want.conditional ||
				(want.method == http.MethodGet || !c.readsOnly) && wireText(t, got.mixRequest) != wireText(t, want.mixRequest) {
				t.Fatalf("%s: request %d is %s by %s, want %s by %s", name, i,
					wireText(t, got.mixRequest), senderText(got), wireText(t, want.mixRequest), senderText(want))
			}
		}
		if moved := newMixRun(asked, newLogger("test", io.Discard)).movedAddresses(); len(moved) != 0 {
			t.Errorf("%s: the record names the moved addresses %v, want none", name, moved)
		}
	}
}

func planOnTheNewServer(t *testing.T) *mixSetup {
	t.Helper()
	first := planOfOldAddresses(t)
	first.moveAddresses(newRouteSet(append(newMounts(), addressTestIssueRead)...))
	s, err := planMixSetup(first.opt, first.doc, "", first.copy, "", first.pools)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func wireTextAtNewAddress(t *testing.T, old mixRequest) string {
	t.Helper()
	path, query, _ := strings.Cut(strings.Replace(old.path, "/api/v1/", "/api/v2/", 1), "?")
	switch old.entry.Name {
	case addressTestIssueRead:
		return wireText(t, old)
	case addressTestLegion:
		return "GET " + strings.TrimSuffix(path, "/legion") + "?include=legion"
	case addressTestRelated:
		title, err := url.QueryUnescape(strings.TrimPrefix(query, "title="))
		if err != nil || title == "" {
			t.Fatalf("UNKNOWN: the old request %s names no title (%v)", old.path, err)
		}
		body, err := json.Marshal(map[string]string{"title": title})
		if err != nil {
			t.Fatal(err)
		}
		return "POST " + path + "-searches application/json " + string(body)
	case "GET /api/v1/ci-reconcile/passes":
		return "GET /api/v2/ci-reconcile-passes"
	case "GET /api/v1/schema/blocks":
		return "GET /api/v2/block-schema"
	case "GET /api/v1/search/coverage":
		return "GET /api/v2/search-coverage"
	}
	return strings.Replace(wireText(t, old), "/api/v1/", "/api/v2/", 1)
}

// A server that lacks the old addresses gets each request at the new one, from the same sender and
// for the same item. The run plans twice, and the second plan moves the same addresses.
func TestAServerWithoutTheOldAddressesGetsTheNewOnes(t *testing.T) {
	t.Parallel()
	before, after := drawnOf(planOfOldAddresses(t)), drawnOf(planOnTheNewServer(t))
	seen := map[string]bool{}
	for i, old := range before {
		if !old.held {
			continue
		}
		got, want := after[i], wireTextAtNewAddress(t, old.mixRequest)
		seen[old.entry.Name] = true
		if senderText(got) != senderText(old) || wireText(t, got.mixRequest) != want {
			t.Fatalf("request %d is %s by %s, want %s by %s", i, wireText(t, got.mixRequest), senderText(got), want, senderText(old))
		}
		if conditional := old.conditional && got.method == http.MethodGet; got.conditional != conditional {
			t.Fatalf("request %d, %s, asks with an ETag: %t, want %t", i, want, got.conditional, conditional)
		}
	}
	for _, name := range []string{addressTestIssueRead, addressTestLegion, addressTestRelated, "GET /api/v1/me/asks/waiting-count", "GET /api/v1/search-records", "POST /api/v1/deploys"} {
		if !seen[name] {
			t.Errorf("UNKNOWN: the draws hold no request of %s", name)
		}
	}
}

// The run's record and its report name each moved address, and the rows by route take the new one, by
// which the server counts its requests.
func TestTheReportCountsTheRequestsOfAMovedAddress(t *testing.T) {
	t.Parallel()
	s := planOnTheNewServer(t)
	mr := newMixRun(s, newLogger("test", io.Discard))
	mr.counts[addressTestLegion].offered.Add(13)
	mr.counts[addressTestLegion].sent.Add(12)
	record := mr.record([]reqRec{{route: addressTestLegion, status: http.StatusOK, answerBytes: 50, decodedBytes: 90}}, nil, nil, mixSocketCounts{})
	i := slices.IndexFunc(record.Entries, func(e mixEntryRecord) bool { return e.Name == addressTestLegion })
	if i < 0 {
		t.Fatalf("the record has no entry %s", addressTestLegion)
	}
	if e := record.Entries[i]; e.Method+" "+e.Route != "GET /api/v2/issues/{key}" || mountPattern(e.inMix()) != addressTestLegion || e.Sent != 12 {
		t.Errorf("the entry is %s %s, from %s, with %d requests sent, want the new address, the old one and 12", e.Method, e.Route, mountPattern(e.inMix()), e.Sent)
	}
	if want := []routeAnswerSize{{Method: http.MethodGet, Route: "/api/v2/issues/{key}", Answers: 1, P50: 50, DecodedP50: 90, ProductionP50: 200}}; !slices.Equal(record.AnswerSizes, want) {
		t.Errorf("the answer sizes are %+v, want %+v", record.AnswerSizes, want)
	}
	dir := judgeInputFixture(t)
	writeJudgeStepJSON(t, dir, summaryFileName, summary{Mix: record})
	readAssembledInput(t, dir)
	want := "- `" + addressTestLegion + "` to `GET /api/v2/issues/{key}?include=legion`: 12 requests sent, of 13 offered. The mix has 100 a day."
	if report := reportOfStep(t, dir); !strings.Contains(report, want) {
		t.Errorf("REPORT.md does not say %q", want)
	}
}

func TestAFailedRequestIsListedByItsNewAddress(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	t.Cleanup(srv.Close)
	a := newAPI(srv.URL, "", 1)
	t.Cleanup(a.client.CloseIdleConnections)
	s := planOnTheNewServer(t)
	mr := newMixRun(s, newLogger("test", io.Discard))
	req := mixRequest{entry: s.entry(addressTestLegion), method: http.MethodGet, path: "/api/v2/issues/FIXT-1?include=legion"}
	mr.send(t.Context(), a, req, true, &requestLoad{recs: newCollector[reqRec](1)})
	if want := "\tGET\t/api/v2/issues/{key}\t/api/v2/issues/FIXT-1?include=legion\t500\t"; !strings.Contains(mr.failed.rows.String(), want) {
		t.Errorf("the failed requests are %q, want a row with %q", mr.failed.rows.String(), want)
	}
}

// The judge requires a moved request of the address that it goes to, beside that address's own.
func TestTheJudgeRequiresAMovedRequestOfItsNewAddress(t *testing.T) {
	t.Parallel()
	route := func(path string, perSecond float64) mixPlannedRoute {
		return mixPlannedRoute{Method: http.MethodGet, Route: path, PerSecond: perSecond, RequiredPerSecond: 2 * perSecond}
	}
	planned := []mixPlannedRoute{route("/api/v1/issues/{key}/legion", 1), route("/api/v1/search/coverage", 3), route("/api/v2/issues/{key}", 10)}
	got := movePlanned(planned, []mixAddressMoved{
		{From: addressTestLegion, To: "GET /api/v2/issues/{key}?include=legion"},
		{From: "GET /api/v1/search/coverage", To: "GET /api/v2/search-coverage"},
		{From: "GET /api/v1/members", To: "GET /api/v2/members"},
	})
	if want := []mixPlannedRoute{route("/api/v2/search-coverage", 3), route("/api/v2/issues/{key}", 11)}; !slices.Equal(got, want) {
		t.Errorf("the planned routes are %+v, want %+v", got, want)
	}
	if planned[0].Route != "/api/v1/issues/{key}/legion" {
		t.Errorf("the given plan changed to %+v", planned)
	}
}
