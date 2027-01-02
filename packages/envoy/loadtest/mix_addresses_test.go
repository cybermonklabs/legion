package main

import (
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

func planOfOldAddresses(t *testing.T) *mixSetup {
	t.Helper()
	doc := readTestJSON[mixDocument](t, mixFixtureFile)
	doc.Routes = slices.DeleteFunc(doc.Routes, func(r mixRoute) bool { return r.Method+" "+r.Route != addressTestIssueRead })
	for _, mount := range sortedKeys(mixAddresses) {
		if !strings.Contains(mount, " /api/v1") || mount == addressTestIssueRead {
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
	first.moveAddresses(newRouteSet(newMounts()...))
	s, err := planMixSetup(first.opt, first.doc, "", first.copy, "", first.pools)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAWriteWithoutATargetIsNotSent(t *testing.T) {
	t.Parallel()
	const commits = "PUT /api/v1/issues/{key}/steps/{id}/commit-set"
	for name, s := range map[string]*mixSetup{"old": planOfOldAddresses(t), "new": planOnTheNewServer(t)} {
		// A plan without a database finds no item for a write. A run leaves out each route whose items it does not find.
		run := *s
		run.pools.read = true
		drawn := 0
		for i, req := range drawnOf(s) {
			if req.entry.Name == commits {
				drawn++
			}
			if path, _, _ := strings.Cut(req.path, "?"); req.held && req.entry.Kind == kindWrite && strings.Contains(path+"/", "//") && run.gap(req.entry) == "" {
				t.Fatalf("at the %s addresses request %d is %s %s, which names no item, and a run does not leave the route out", name, i, req.method, path)
			}
		}
		if drawn == 0 {
			t.Fatalf("UNKNOWN: the draws at the %s addresses hold no %s", name, commits)
		}
		if why, what := run.gap(s.entry(commits)), mixTargetSpecs[commits].what; !strings.Contains(why, what) {
			t.Errorf("at the %s addresses a run with no step leaves out %s since %q, want it to say that the copy holds no %s", name, commits, why, what)
		}
	}
}

// A server that lacks the old addresses gets each request at the new one, from the same sender and
// for the same item. The run plans twice, and the second plan moves the same addresses.
func TestAServerWithoutTheOldAddressesGetsTheNewOnes(t *testing.T) {
	t.Parallel()
	moved := planOnTheNewServer(t)
	before, after := drawnOf(planOfOldAddresses(t)), drawnOf(moved)
	seen := map[string]bool{}
	for i, old := range before {
		got := after[i]
		if old.held != got.held {
			t.Fatalf("request %d, %s, is sent: %t, and at its new address: %t", i, wireText(t, old.mixRequest), old.held, got.held)
		}
		if !old.held {
			continue
		}
		seen[old.entry.Name] = true
		if senderText(got) != senderText(old) {
			t.Fatalf("request %d is sent by %s, want %s", i, senderText(got), senderText(old))
		}
		if text := wireText(t, got.mixRequest); strings.Contains(text, "/api/v1") || strings.Contains(text, "{") && got.find == nil && got.body == nil {
			t.Fatalf("request %d, %s, became %s", i, wireText(t, old.mixRequest), text)
		}
		if conditional := old.conditional && got.method == http.MethodGet; got.conditional != conditional {
			t.Fatalf("request %d, %s, asks with an ETag: %t, want %t", i, wireText(t, got.mixRequest), got.conditional, conditional)
		}
	}
	for _, name := range []string{addressTestIssueRead, addressTestLegion, addressTestRelated, "GET /api/v1/me/asks/waiting-count", "GET /api/v1/search-records", "POST /api/v1/deploys"} {
		if !seen[name] {
			t.Errorf("UNKNOWN: the draws hold no request of %s", name)
		}
	}
}

func movedOn(served routeSet, mount, path string, body any) mixRequest {
	at := mountOf(mount)
	req := mixRequest{entry: &mixEntry{Name: mount, Method: at.Method, Route: at.Pattern, source: &mixRoute{}, served: served}, method: at.Method, path: path, body: body}
	req.move()
	return req
}

func TestEachFormOfAnOldRequestHasItsNewForm(t *testing.T) {
	t.Parallel()
	const (
		id    = "00000000-0000-4000-8000-000000000001"
		parts = "include=blocks,comment_count,open_asks,children,progress,design_gates,reach,plan_needs"
	)
	actor := map[string]any{"kind": "session", "id": "ses-1"}
	served := newRouteSet(newMounts()...)
	for _, c := range []struct {
		mount, path string
		body        any
		want        string
		pages       bool
	}{
		{mount: "GET /api/v1/issues/{key}", path: "/api/v1/issues/FIXT-1", want: "GET /api/v2/issues/FIXT-1?" + parts + ",referenced_by_count"},
		{mount: "GET /api/v1/issues/{key}", path: "/api/v1/issues/FIXT-1?referenced_by_count=none", want: "GET /api/v2/issues/FIXT-1?" + parts},
		{mount: "GET /api/v1/issues/{key}", path: "/api/v1/issues/FIXT-1?artifacts=documents&versions=latest", want: "GET /api/v2/issues/FIXT-1?" + parts + ",referenced_by_count"},
		{mount: "GET /api/v1/issues/{key}/summary", path: "/api/v1/issues/FIXT-1/summary", want: "GET /api/v2/issues/FIXT-1?exclude=artifacts"},
		{mount: "GET /api/v1/issues/{key}/events", path: "/api/v1/issues/FIXT-1/events?after=0&limit=200", want: "GET /api/v2/issues/FIXT-1/events?after=0&limit=200"},
		{mount: "GET /api/v1/issues/{key}/comments", path: "/api/v1/issues/FIXT-1/comments", want: "GET /api/v2/issues/FIXT-1/comments?limit=200", pages: true},
		{mount: "GET /api/v1/issues/{key}/comments", path: "/api/v1/issues/FIXT-1/comments?limit=100&order=activity", want: "GET /api/v2/issues/FIXT-1/comment-threads?limit=100"},
		{mount: "GET /api/v1/issues/{key}/references", path: "/api/v1/issues/FIXT-1/references?versions=latest", want: "GET /api/v2/issues/FIXT-1/references?relation=members,links,linked_from&limit=200", pages: true},
		{mount: "GET /api/v1/issues/{key}/references", path: "/api/v1/issues/FIXT-1/references?counts=only&versions=latest", want: "GET /api/v2/issues/FIXT-1/references?relation=links,linked_from&limit=1"},
		{mount: "GET /api/v1/issues/{key}/references", path: "/api/v1/issues/FIXT-1/references?direction=in&limit=50&offset=50", want: "GET /api/v2/issues/FIXT-1/references?relation=linked_from&limit=50&offset=50"},
		{mount: "GET /api/v1/references", path: "/api/v1/references?to=dispatch%3A%2F%2FFIXT-1&view=node", want: "GET /api/v2/references?to=dispatch%3A%2F%2FFIXT-1&limit=1"},
		{mount: "GET /api/v1/references", path: "/api/v1/references?to=dispatch%3A%2F%2FFIXT-1", want: "GET /api/v2/references?to=dispatch%3A%2F%2FFIXT-1&limit=200", pages: true},
		{mount: "GET /api/v1/references/questions", path: "/api/v1/references/questions?kind=comment&id=" + id, want: "GET /api/v2/asks?source=comment:" + id + "&limit=200", pages: true},
		{mount: "GET /api/v1/projects/{key}/related", path: "/api/v1/projects/FIXT/related?title=two+words", want: `POST /api/v2/projects/FIXT/related-searches application/json {"title":"two words"}`},
		{mount: "GET /api/v1/near-copy-checks", path: "/api/v1/near-copy-checks?project=FIXT", want: "GET /api/v2/projects/FIXT/near-copy-checks"},
		{mount: "GET /api/v1/artifacts/{id}/text", path: "/api/v1/artifacts/" + id + "/text?blocks=true", want: "GET /api/v2/artifacts/" + id + "?include=text,blocks"},
		{mount: "GET /api/v1/artifacts/{id}/changes", path: "/api/v1/artifacts/" + id + "/changes?from=1&to=2", want: "GET /api/v2/artifacts/" + id + "/changes?version_from=1&version_to=2"},
		{mount: "GET /api/v1/projects/{key}/artifacts", path: "/api/v1/projects/FIXT/artifacts?unlinked=true", want: "GET /api/v2/projects/FIXT/artifacts?issue=none&limit=200", pages: true},
		{mount: "GET /api/v1/projects/{key}/artifacts/{slug}/blocks", path: "/api/v1/projects/FIXT/artifacts/a%20b-md/blocks", want: "GET /api/v2/projects/FIXT/artifacts?issue=none&slug=a+b-md&include=blocks"},
		{mount: "GET /api/v1/issues/{key}/handoffs/{phase}/latest", path: "/api/v1/issues/FIXT-1/handoffs/plan/latest", want: "GET /api/v2/issues/FIXT-1/handoffs?phase=plan&sort=-version&limit=1&include=body"},
		{mount: "GET /api/v1/people/{login}/nodes", path: "/api/v1/people/someone/nodes?limit=50&offset=0", want: "GET /api/v2/nodes?person=someone&limit=50&offset=0"},
		{mount: "GET /api/v1/priorities", path: "/api/v1/priorities?summary=true", want: "GET /api/v2/priorities?limit=0"},
		{mount: "GET /api/v1/priorities", path: "/api/v1/priorities", want: "GET /api/v2/priorities?limit=200", pages: true},
		{mount: "GET /api/v1/credential-requests", path: "/api/v1/credential-requests?approver=me", want: "GET /api/v2/credential-requests?limit=200", pages: true},
		{mount: "PUT /api/v1/issues/{key}/design-gates", path: "/api/v1/issues/FIXT-1/design-gates", body: map[string]any{"gates": []any{}, "open": true, "actor": actor},
			want: `PATCH /api/v2/issues/FIXT-1 application/json {"actor":{"id":"ses-1","kind":"session"},"design_gates":[],"design_gates_open":true}`},
		{mount: "POST /api/v1/issues/{key}/handoffs/{phase}", path: "/api/v1/issues/FIXT-1/handoffs/plan", body: map[string]any{"body": "{}"},
			want: `POST /api/v2/issues/FIXT-1/handoffs application/json {"body":"{}","phase":"plan"}`},
		{mount: "POST /api/v1/asks/{id}/answer", path: "/api/v1/asks/" + id + "/answer", body: map[string]any{"expected_edited_at": nil, "text": "yes"},
			want: "PUT /api/v2/asks/" + id + `/state application/json {"expected_edited_at":null,"state":"answered","text":"yes"}`},
		{mount: "POST /api/v1/asks/{id}/resolve", path: "/api/v1/asks/" + id + "/resolve", body: map[string]any{"kind": "resolved", "reason": "moot"},
			want: "PUT /api/v2/asks/" + id + `/state application/json {"reason":"moot","state":"resolved"}`},
		{mount: "POST /api/v1/results/{id}/retract", path: "/api/v1/results/" + id + "/retract", body: map[string]any{"reason": "wrong"},
			want: "PUT /api/v2/results/" + id + `/state application/json {"reason":"wrong","state":"retracted"}`},
		{mount: "PUT /api/v1/me/documents/{id}/read", path: "/api/v1/me/documents/" + id + "/read", body: map[string]any{"version": int64(3)},
			want: "PATCH /api/v2/me/marks/document/" + id + ` application/json {"read_version":3}`},
		{mount: "PUT /api/v1/me/issues/{key}/state", path: "/api/v1/me/issues/FIXT-1/state", body: map[string]any{"last_read_seq": 1},
			want: `PATCH /api/v2/me/marks/issue/FIXT-1 application/json {"last_read_seq":1}`},
		{mount: "POST /api/v1/me/inbox/dismiss", path: "/api/v1/me/inbox/dismiss",
			body: map[string]any{"threads": []string{"reply:" + id}, "seen_replies": map[string]any{"reply:" + id: map[string]any{"version": int64(4)}}},
			want: `PATCH /api/v2/me/marks application/json {"items":[{"dismissed":true,"id":"` + id + `","kind":"thread","version":4}]}`},
	} {
		got := movedOn(served, c.mount, c.path, c.body)
		if text := wireText(t, got); text != c.want || got.pages != c.pages {
			t.Errorf("%s became\n  %s, read to its end: %t, want\n  %s, read to its end: %t", c.path, text, got.pages, c.want, c.pages)
		}
	}
}

// A new address that ends in its turn leads on to the one that took its place, and a body that
// was written in the first new form is written in the second.
func TestANewAddressThatEndsLeadsOn(t *testing.T) {
	t.Parallel()
	served := newRouteSet("GET /api/v2/issues", "PATCH /api/v2/me/marks", "GET /api/v2/issues/{key}/runs")
	for _, c := range []struct {
		mount, path string
		body        any
		want        string
	}{
		{mount: "GET /api/v2/projects/{key}/issues", path: "/api/v2/projects/FIXT/issues?limit=50", want: "GET /api/v2/issues?project=FIXT&limit=50"},
		{mount: "GET /api/v1/issues/{key}/steps", path: "/api/v1/issues/FIXT-1/steps", want: "GET /api/v2/issues/FIXT-1/runs"},
		{mount: "PUT /api/v1/me/documents/{id}/read", path: "/api/v1/me/documents/D/read", body: map[string]any{"version": int64(3)},
			want: `PATCH /api/v2/me/marks application/json {"items":[{"id":"D","kind":"document","read_version":3}]}`},
	} {
		if got := wireText(t, movedOn(served, c.mount, c.path, c.body)); got != c.want {
			t.Errorf("%s became %s, want %s", c.path, got, c.want)
		}
	}
}

func TestAnAddressWithoutASuccessorIsLeftOutByName(t *testing.T) {
	t.Parallel()
	const board = "GET /api/v1/projects/{key}/legion/board"
	s := planOfOldAddresses(t)
	if s.entry(board) == nil {
		t.Fatalf("UNKNOWN: the plan holds no %s", board)
	}
	s.moveAddresses(newRouteSet(slices.DeleteFunc(newMounts(), func(mount string) bool { return strings.HasSuffix(mount, "/legion/board") })...))
	if s.entry(board) != nil {
		t.Errorf("the replay still sends %s, which has no successor", board)
	}
	why := "No page shows it."
	if got := leftOutWhy(s, board); got != why {
		t.Errorf("the plan leaves %s out since %q, want %q", board, got, why)
	}
	moved := newMixRun(s, newLogger("test", io.Discard)).movedAddresses()
	want := mixAddressMoved{From: board, RequestsPerDay: mixRefuseAbove, Why: why}
	if !slices.Contains(moved, want) {
		t.Errorf("the record does not name %+v", want)
	}
	if text := addressesText(moved); !strings.Contains(text, "`"+board+"`: no request sent. "+why) {
		t.Errorf("the report does not say why no request of %s is sent", board)
	}
	if got := movePlanned([]mixPlannedRoute{{Method: http.MethodGet, Route: "/api/v1/projects/{key}/legion/board", PerSecond: 1}}, moved); len(got) != 0 {
		t.Errorf("the judge still requires %+v", got)
	}
}

func sentThrough(t *testing.T, req mixRequest, answer func(address string) (int, string)) (*mixRun, []string) {
	t.Helper()
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Method+" "+r.URL.RequestURI())
		mu.Unlock()
		status, body := answer(r.URL.RequestURI())
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	a := newAPI(srv.URL, "", 1)
	t.Cleanup(a.client.CloseIdleConnections)
	s := planOnTheNewServer(t)
	s.entries = append(slices.DeleteFunc(s.entries, func(e *mixEntry) bool { return e.Name == req.entry.Name }), req.entry)
	mr := newMixRun(s, newLogger("test", io.Discard))
	mr.send(t.Context(), a, req, true, &requestLoad{recs: newCollector[reqRec](4)})
	mu.Lock()
	defer mu.Unlock()
	return mr, asked
}

func TestAListIsReadToItsEnd(t *testing.T) {
	t.Parallel()
	const first = "/api/v2/issues/FIXT-1/comments?limit=200"
	for name, c := range map[string]struct {
		answers map[string]string
		want    []string
	}{
		"by the total": {answers: map[string]string{
			first:               `{"items":[1,2],"total":5,"limit":200,"offset":0}`,
			first + "&offset=2": `{"items":[3,4],"total":5,"limit":200,"offset":2}`,
			first + "&offset=4": `{"items":[5],"total":5,"limit":200,"offset":4}`,
		}, want: []string{first, first + "&offset=2", first + "&offset=4"}},
		"by next": {answers: map[string]string{
			first:                  `{"items":[1,2],"total":5,"next":"/api/v2/next?place=b"}`,
			"/api/v2/next?place=b": `{"items":[3],"total":5,"next":null}`,
		}, want: []string{first, "/api/v2/next?place=b"}},
		"one page": {answers: map[string]string{first: `{"items":[1],"total":1,"limit":200,"offset":0}`}, want: []string{first}},
	} {
		req := movedOn(newRouteSet(newMounts()...), "GET /api/v1/issues/{key}/comments", "/api/v1/issues/FIXT-1/comments", nil)
		mr, asked := sentThrough(t, req, func(address string) (int, string) { return http.StatusOK, c.answers[address] })
		var want []string
		for _, address := range c.want {
			want = append(want, "GET "+address)
		}
		if !slices.Equal(asked, want) {
			t.Errorf("%s: the server was asked %q, want %q", name, asked, want)
		}
		row := movedRow(mr.movedAddresses(), "GET /api/v1/issues/{key}/comments", "GET /api/v2/issues/{key}/comments")
		if row.Sent != 1 || row.More != int64(len(c.want)-1) {
			t.Errorf("%s: the record counts %d requests and %d further pages, want 1 and %d", name, row.Sent, row.More, len(c.want)-1)
		}
	}
}

func movedRow(moved []mixAddressMoved, from, to string) mixAddressMoved {
	for _, m := range moved {
		if m.From == from && m.To == to {
			return m
		}
	}
	return mixAddressMoved{}
}

func TestALookupOrAFurtherPageThatIsNotServedIsNamed(t *testing.T) {
	t.Parallel()
	const unknown = `{"code":"QUERY_KEY_UNKNOWN","error":"unknown query key"}`
	for _, c := range []struct{ mount, path, refused, want string }{
		{mount: "GET /api/v1/issues/{key}/comments", path: "/api/v1/issues/FIXT-1/comments", refused: "offset=", want: "GET /api/v2/issues/{key}/comments?limit&offset"},
		{mount: "GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}", path: "/api/v1/issues/FIXT-1/artifacts/spec-md/versions/3", refused: "slug=", want: "GET /api/v2/issues/{key}/artifacts?slug"},
	} {
		mr, _ := sentThrough(t, movedOn(newRouteSet(newMounts()...), c.mount, c.path, nil), func(address string) (int, string) {
			if strings.Contains(address, c.refused) {
				return http.StatusBadRequest, unknown
			}
			return http.StatusOK, `{"items":[{"id":"D"}],"total":2}`
		})
		if got := mr.addresses.notServed(); len(got) != 1 || got[0].Address != c.want || got[0].NotServed != 1 {
			t.Errorf("the record names %+v as not served, want one request to %s", got, c.want)
		}
	}
}

// The new address of a document's version holds the document's id, which a caller that knows the
// slug alone asks for first. So one old request is two new ones, and the record counts both.
func TestAVersionNamedByItsSlugIsFoundFirst(t *testing.T) {
	t.Parallel()
	const old, found = "GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}", "GET /api/v2/issues/{key}/artifacts?slug={slug}"
	const list, version = "GET /api/v2/issues/FIXT-1/artifacts?slug=spec-md", "GET /api/v2/artifacts/D/versions/3?include=blocks"
	for _, c := range []struct {
		items string
		want  []string
		sent  int64
	}{{items: `[{"id":"D"}]`, want: []string{list, version}, sent: 1}, {items: `[]`, want: []string{list}}} {
		req := movedOn(newRouteSet(newMounts()...), old, "/api/v1/issues/FIXT-1/artifacts/spec-md/versions/3?blocks=true", nil)
		mr, asked := sentThrough(t, req, func(string) (int, string) { return http.StatusOK, `{"items":` + c.items + `,"total":1}` })
		if !slices.Equal(asked, c.want) {
			t.Errorf("with the items %s the server was asked %q, want %q", c.items, asked, c.want)
		}
		moved := mr.movedAddresses()
		if row := movedRow(moved, old, "GET /api/v2/artifacts/{id}/versions/{number}"); row.Sent != c.sent {
			t.Errorf("with the items %s the record counts %d reads of a version, want %d", c.items, row.Sent, c.sent)
		}
		if row := movedRow(moved, old, found); c.sent == 1 && (row.Sent != 1 || row.Share != 0) {
			t.Errorf("the record counts %d requests for the document, a share of %v, want 1 for each old request", row.Sent, row.Share)
		}
	}
}

// The judge holds each new address to the offered and the sent requests of its row. A lookup that finds
// no document was sent, and the read after it was not.
func TestAReadWhoseDocumentIsNotFoundIsOfferedAndNotSent(t *testing.T) {
	t.Parallel()
	const old = "GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("slug") == "missing-md" {
			_, _ = io.WriteString(w, `{"items":[],"total":0}`)
			return
		}
		_, _ = io.WriteString(w, `{"items":[{"id":"D"}],"total":1}`)
	}))
	t.Cleanup(srv.Close)
	a := newAPI(srv.URL, "", 1)
	t.Cleanup(a.client.CloseIdleConnections)
	s := planOnTheNewServer(t)
	served := newRouteSet(newMounts()...)
	entry := movedOn(served, old, "/api/v1/issues/FIXT-1/artifacts/spec-md/versions/3", nil).entry
	entry.perDay = 100
	s.entries = []*mixEntry{entry}
	mr := newMixRun(s, newLogger("test", io.Discard))
	for _, slug := range []string{"spec-md", "missing-md", "spec-md", "spec-md"} {
		req := movedOn(served, old, "/api/v1/issues/FIXT-1/artifacts/"+slug+"/versions/3", nil)
		req.entry = entry
		mr.counts[old].offered.Add(1)
		mr.send(t.Context(), a, req, true, &requestLoad{recs: newCollector[reqRec](4)})
	}
	want := []mixAddressMoved{
		{From: old, To: "GET /api/v2/artifacts/{id}/versions/{number}", RequestsPerDay: 100, Offered: 4, Sent: 3},
		{From: old, To: "GET /api/v2/issues/{key}/artifacts?slug={slug}", RequestsPerDay: 100, Offered: 4, Sent: 4},
	}
	if got := mr.movedAddresses(); !slices.Equal(got, want) {
		t.Errorf("the record counts %+v, want %+v", got, want)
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
	mr.countMoved(movedOn(s.opt.served, addressTestLegion, "/api/v1/issues/FIXT-1/legion", nil), 12, 0, 0)
	record := mr.record([]reqRec{{route: addressTestLegion, status: http.StatusOK, answerBytes: 50, decodedBytes: 90}}, nil, nil, mixSocketCounts{})
	i := slices.IndexFunc(record.Entries, func(e mixEntryRecord) bool { return e.Name == addressTestLegion })
	if i < 0 {
		t.Fatalf("the record has no entry %s", addressTestLegion)
	}
	if e := record.Entries[i]; e.Method+" "+e.Route != "GET /api/v2/issues/{key}" || mountPattern(e.inMix()) != addressTestLegion || e.Sent != 12 {
		t.Errorf("the entry is %s %s, from %s, with %d requests sent, want the new address, the old one and 12", e.Method, e.Route, mountPattern(e.inMix()), e.Sent)
	}
	if want := []routeAnswerSize{{Method: http.MethodGet, Route: "/api/v2/issues/{key}", MovedFrom: addressTestLegion, Answers: 1, P50: 50, DecodedP50: 90, ProductionP50: 200,
		Succeeded: succeededSizes{Answers: 1, P50: 50, P90: 50, P95: 50, DecodedP50: 90, DecodedP90: 90, DecodedP95: 90}}}; !slices.Equal(record.AnswerSizes, want) {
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
	req := movedOn(s.opt.served, addressTestLegion, "/api/v1/issues/FIXT-1/legion", nil)
	mr.send(t.Context(), a, req, true, &requestLoad{recs: newCollector[reqRec](1)})
	if want := "\tGET\t/api/v2/issues/{key}\t/api/v2/issues/FIXT-1?include=legion\t500\t"; !strings.Contains(mr.failed.rows.String(), want) {
		t.Errorf("the failed requests are %q, want a row with %q", mr.failed.rows.String(), want)
	}
}

// The judge requires a moved request of the address that it goes to, beside that address's own. Where
// an old address has two new ones, each takes the part of its rate that went there.
func TestTheJudgeRequiresAMovedRequestOfItsNewAddress(t *testing.T) {
	t.Parallel()
	route := func(path string, perSecond float64) mixPlannedRoute {
		return mixPlannedRoute{Method: http.MethodGet, Route: path, PerSecond: perSecond, RequiredPerSecond: 2 * perSecond}
	}
	planned := []mixPlannedRoute{route("/api/v1/issues/{key}/legion", 1), route("/api/v1/search/coverage", 3), route("/api/v1/issues/{key}/comments", 8), route("/api/v2/issues/{key}", 10)}
	given := slices.Clone(planned)
	got := movePlanned(planned, []mixAddressMoved{
		{From: addressTestLegion, To: "GET /api/v2/issues/{key}?include=legion"},
		{From: "GET /api/v1/search/coverage", To: "GET /api/v2/search-coverage"},
		{From: "GET /api/v1/issues/{key}/comments", To: "GET /api/v2/issues/{key}/comments", Share: 0.75},
		{From: "GET /api/v1/issues/{key}/comments", To: "GET /api/v2/issues/{key}/comment-threads", Share: 0.25},
		{From: "GET /api/v1/members", To: "GET /api/v2/members"},
	})
	want := []mixPlannedRoute{route("/api/v2/issues/{key}", 11), route("/api/v2/search-coverage", 3), route("/api/v2/issues/{key}/comments", 6), route("/api/v2/issues/{key}/comment-threads", 2)}
	if !slices.Equal(got, want) {
		t.Errorf("the planned routes are %+v, want %+v", got, want)
	}
	if !slices.Equal(planned, given) {
		t.Errorf("the given plan changed to %+v", planned)
	}
}
