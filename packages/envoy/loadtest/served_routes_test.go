package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	dispatchroutes "github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestOnlyAnUnknownRouteAnEndedRouteAndAnUnknownQueryFieldAreNotServed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	server := httptest.NewServer(newWholeTestServer(t, database, func(*dispatchroutes.AppContextOptions) {}))
	t.Cleanup(server.Close)
	current := newAPI(server.URL, "", 1)
	for _, c := range []struct {
		name   string
		path   string
		status int
		want   string
	}{
		{"a v1 route that no build serves", "/api/v1/issues/ED-1/no-such-read", http.StatusGone, notServedEnded},
		{"an unknown v2 route", "/api/v2/issues/ED-1/no-such-read", http.StatusNotFound, notServedNoRoute},
		{"a missing item of v1", "/api/v1/issues/ED-999", http.StatusNotFound, ""},
		{"a missing item of v2", "/api/v2/issues/ED-999", http.StatusNotFound, ""},
		{"an unknown query field", "/api/v2/me/inbox?no_such_field=1", http.StatusBadRequest, notServedQueryKey},
	} {
		res := current.send(t.Context(), http.MethodGet, c.path, who{person: "alice"}, "", nil, "", sendOptions{})
		if res.err != nil || res.status != c.status {
			t.Errorf("%s: GET %s answered %d %s (%v), want %d", c.name, c.path, res.status, res.body, res.err, c.status)
			continue
		}
		if got := notServedBy(res.status, res.body); got != c.want {
			t.Errorf("%s: %d %s reads as %q, want %q", c.name, res.status, res.body, got, c.want)
		}
	}
	if got := notServedBy(http.StatusGone, []byte(`{"code":"API_ROUTE_ENDED","error":"GET /api/v2/old ended"}`)); got != notServedEnded {
		t.Errorf("the 410 of a v2 route that ended reads as %q, want %q", got, notServedEnded)
	}
	for _, body := range []string{`{"code":"ARTIFACT_DELETED","error":"this document was deleted"}`, `{"code":"PAGE_TOKEN_EXPIRED","error":"the page token expired"}`, `gone`} {
		if got := notServedBy(http.StatusGone, []byte(body)); got != "" {
			t.Errorf("410 %s reads as %q, want an answer about an item", body, got)
		}
	}
}

func TestAStartIsRefusedForEachPlannedRouteThatTheServerLacks(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	server := httptest.NewServer(newWholeTestServer(t, database, func(*dispatchroutes.AppContextOptions) {}))
	t.Cleanup(server.Close)
	current, err := servedRoutes(t.Context(), newAPI(server.URL, "", 1))
	if err != nil {
		t.Fatal(err)
	}
	older := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"items":[{"method":"GET","path":"/api/v2/issues"}],"total":1}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"NO_ROUTE","error":"no route for POST"}`))
	}))
	t.Cleanup(older.Close)
	withoutForward, err := servedRoutes(t.Context(), newAPI(older.URL, "", 1))
	if err != nil {
		t.Fatal(err)
	}
	ended := newRouteSet("GET /api/v2/issues/{key}")
	for _, c := range []struct {
		served        routeSet
		method, route string
		lists, has    bool
	}{
		{current, http.MethodGet, "/api/v1/issues/{another_name}", true, true},
		{current, http.MethodGet, "/api/v2/issues/{key}", true, true},
		{current, http.MethodDelete, "/api/v2/issues/{key}/no-such-write", true, false},
		{current, http.MethodPost, "/api/v2/rum/forward", true, true},
		{current, http.MethodPost, "/api/internal/rum/forward", true, true},
		{withoutForward, http.MethodPost, "/api/internal/rum/forward", true, false},
		{current, http.MethodGet, "/ws/live", false, false},
		{ended, http.MethodGet, "/api/v1/issues/{key}", true, false},
		{ended, http.MethodGet, "/api/v2/issues/{key}", true, true},
	} {
		if lists, has := c.served.lists(c.route), c.served.has(c.method, c.route); lists != c.lists || has != c.has {
			t.Errorf("%s %s: the server lists it: %t, serves it: %t; want %t and %t", c.method, c.route, lists, has, c.lists, c.has)
		}
	}
	entry := func(route string, perDay float64) *mixEntry {
		return &mixEntry{Name: "GET " + route, Method: http.MethodGet, Route: route, perDay: perDay, total: 1}
	}
	s := &mixSetup{entries: []*mixEntry{entry("/api/v1/issues/{key}", 900), entry("/api/v1/gone/{id}", 40), entry("/api/v2/gone-too", 70), entry("/ws/live", 5)}}
	s.entries = append(s.entries, &mixEntry{Name: "GET /api/v1/never", Method: http.MethodGet, Route: "/api/v1/never", perDay: 9})
	err = s.missingRoutes(current)
	if err == nil || !strings.Contains(err.Error(), "does not serve 2 routes") ||
		!strings.Contains(err.Error(), "\n  GET /api/v2/gone-too (70 requests a day)\n  GET /api/v1/gone/{id} (40 requests a day)\n") {
		t.Errorf("a server without two planned routes gave %v, want a refusal that names both, the larger first, and no route that the plan sends nothing to", err)
	}
	if err := s.missingRoutes(ended); err == nil || !strings.Contains(err.Error(), "GET /api/v1/issues/{key} (900 requests a day)") {
		t.Errorf("a server whose v1 ended gave %v, want a refusal that names the v1 route", err)
	}
	s.entries = []*mixEntry{entry("/api/v1/issues/{key}/legion", 30)}
	lacking := newRouteSet("GET /api/v2/issues")
	s.moveAddresses(lacking)
	if err := s.missingRoutes(lacking); err == nil || !strings.Contains(err.Error(), "\n  GET /api/v2/issues/{key}, the new address of the mix's GET /api/v1/issues/{key}/legion (30 requests a day)\n") {
		t.Errorf("a server without the new address of a planned route gave %v, want a refusal that names both addresses", err)
	}
	s.entries = []*mixEntry{entry("/api/v1/issues/{key}", 900)}
	if err := s.missingRoutes(current); err != nil {
		t.Errorf("a server that serves the whole plan was refused: %v", err)
	}
}

func TestAnUnreadableListOfRoutesRefusesTheStart(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]string{
		"a page of the list": `{"items":[{"method":"GET","path":"/api/v2/issues"}],"total":2,"limit":1,"offset":0}`,
		"an empty list":      `{"items":[],"total":0}`,
		"no JSON":            `<html>`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(answer)) }))
		t.Cleanup(server.Close)
		if served, err := servedRoutes(t.Context(), newAPI(server.URL, "", 1)); err == nil || !strings.Contains(err.Error(), "GET /api/v2") {
			t.Errorf("%s gave %v and the error %v, want a refusal that names GET /api/v2", name, served, err)
		}
	}
}

func TestARouteLeftOutOnPurposeIsNotSentAndDoesNotStopTheStart(t *testing.T) {
	t.Parallel()
	const route = "/api/v1/issues/{key}/references"
	planned := mixTestSetup(t, mixReplayOptions{})
	all := make([]string, 0, len(planned.entries))
	for _, e := range planned.entries {
		if e.Route != route {
			all = append(all, e.Method+" "+e.Route)
		}
	}
	if len(all) == len(planned.entries) {
		t.Fatalf("the mix of the fixture sends no GET %s", route)
	}
	lacking := newRouteSet(all...)
	if err := planned.missingRoutes(lacking); err == nil || !strings.Contains(err.Error(), "GET "+route+" (") {
		t.Errorf("a server without GET %s gave %v, want a refusal that names it", route, err)
	}
	left := mixTestSetup(t, mixReplayOptions{changes: []string{"leave-out GET " + route}})
	if err := left.missingRoutes(lacking); err != nil {
		t.Errorf("a run that leaves GET %s out was refused: %v", route, err)
	}
	if why := leftOutWhy(left, "GET "+route); why != mixLeftOutOnPurpose {
		t.Errorf("the plan gives %q as the reason for no GET %s, want %q", why, route, mixLeftOutOnPurpose)
	}
	for _, e := range left.entries {
		if e.Route == route {
			t.Errorf("the plan still sends %s", e.Name)
		}
	}
	doc := left.doc
	for _, c := range []struct {
		change []string
		want   string
	}{
		{[]string{"leave-out GET /api/v2/no-such-route"}, "no workload route"},
		{[]string{"leave-out GET " + route + "?view=all"}, "names a query"},
		{[]string{"leave-out GET " + route, "leave-out GET " + route}, "is no entry of the mix"},
		{[]string{"move 0.5 GET /api/v1/issues/{key} -> GET " + route, "leave-out GET " + route}, "sends or splits the requests"},
	} {
		o := left.opt
		o.changes = c.change
		if _, err := planMixSetup(o, doc, "", left.copy, "", dryMixPools(4096)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q gave %v, want a refusal with %q", c.change, err, c.want)
		}
	}
}
