package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

var itemsTestHour = time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)

func itemOf(requests, bytes int64, values ...string) mixItem {
	item := mixItem{values: values, requests: requests}
	if bytes > 0 {
		item.bytes = &bytes
	}
	return item
}

func itemReadPlain(item mixItem, plain int64) mixItem {
	item.plain = &plain
	return item
}

func itemsRoute(mount string, items ...mixItem) mixItemsRoute {
	method, route, _ := strings.Cut(mount, " ")
	out := mixItemsRoute{Method: method, Route: route, Holes: mixItemHoles(route), Items: items}
	for _, item := range items {
		out.Requests += item.requests
	}
	return out
}

func itemsFile(t *testing.T, doc mixItemsDocument) []byte {
	t.Helper()
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func itemsOf(t *testing.T, routes ...mixItemsRoute) *mixItemsInput {
	t.Helper()
	b := itemsFile(t, mixItemsDocument{Schema: mixItemsSchema, Hour: itemsTestHour, Complete: true, Routes: routes})
	in, err := readMixItems(writeSecretFile(t, t.TempDir(), "items.json", b))
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func itemsMix(mounts ...string) mixDocument {
	doc := mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Source: mixSource{From: itemsTestHour, To: itemsTestHour.Add(mixDay)}}
	for _, mount := range mounts {
		method, route, _ := strings.Cut(mount, " ")
		r := readRoute(method, route, 24*3600)
		r.RequestsPerHour[0] = 3600
		doc.Routes = append(doc.Routes, r)
	}
	return doc
}

func itemsOptions(items *mixItemsInput) mixReplayOptions {
	return mixReplayOptions{rate: 1, sessions: 1, hour: "00", rngSeed: 7, items: items}
}

func itemsDrawer(t *testing.T, items *mixItemsInput, multiple int, mounts ...string) *mixDrawer {
	t.Helper()
	rec := copyRecord{Multiple: multiple, ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: 3}}}
	s, err := planMixSetup(itemsOptions(items), itemsMix(mounts...), "", rec, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.entries) != len(mounts) {
		t.Fatalf("the mix of %d routes plans %d entries (left out: %+v)", len(mounts), len(s.entries), s.leftOut)
	}
	return newMixDrawer(s, []string{"ses-1"}, 1, func() int64 { return 1 })
}

func drawnPaths(t *testing.T, d *mixDrawer, n int) (paths []string) {
	t.Helper()
	r := rand.New(rand.NewPCG(3, 17))
	for range n {
		req, drawn := d.draw(r)
		if !drawn {
			t.Fatalf("%s drew no address", req.entry.Name)
		}
		paths = append(paths, req.path)
	}
	return paths
}

func wantPathShares(t *testing.T, paths []string, want map[string]float64) {
	t.Helper()
	sent := map[string]float64{}
	for _, path := range paths {
		sent[path] += 1 / float64(len(paths))
	}
	for _, path := range sortedKeys(sent) {
		if want[path] == 0 {
			t.Errorf("%.3f of the requests went to %s, which no item names", sent[path], path)
		}
	}
	for _, path := range sortedKeys(want) {
		if math.Abs(sent[path]-want[path]) > 0.02 {
			t.Errorf("%.3f of the requests went to %s, want its items' share %.3f", sent[path], path, want[path])
		}
	}
}

func itemDrawOf(t *testing.T, s *mixSetup, mount string) routeItemDraw {
	t.Helper()
	at := slices.IndexFunc(s.itemDraws, func(row routeItemDraw) bool { return row.Method+" "+row.Route == mount })
	if at < 0 {
		t.Fatalf("no row tells how %s is drawn: %+v", mount, s.itemDraws)
	}
	return s.itemDraws[at]
}

func TestTheReplayDrawsTheFilesItemsByTheirRequests(t *testing.T) {
	t.Parallel()
	const first, second = "10000000-0000-4000-8000-000000000001", "10000000-0000-4000-8000-000000000002"
	for mount, tc := range map[string]struct {
		items []mixItem
		want  map[string]float64
	}{
		"GET /api/v1/issues/{key}": {[]mixItem{itemOf(700, 5000, "ACME-1"), itemOf(250, 900, "ACME-2"), itemOf(50, 0, "ACME-3")},
			map[string]float64{"/api/v1/issues/ACME-1": 0.7, "/api/v1/issues/ACME-2": 0.25, "/api/v1/issues/ACME-3": 0.05}},
		"GET /api/v1/issues/{key}/artifacts/{slug}/text": {[]mixItem{itemOf(9, 5000, "ACME-1", "plan-md"), itemOf(1, 900, "ACME-2", "notes-md")},
			map[string]float64{"/api/v1/issues/ACME-1/artifacts/plan-md/text": 0.9, "/api/v1/issues/ACME-2/artifacts/notes-md/text": 0.1}},
		"GET /api/v1/artifacts/{id}/versions/{number}": {[]mixItem{itemOf(4, 5000, first, "7"), itemOf(1, 900, second, "2")},
			map[string]float64{"/api/v1/artifacts/" + first + "/versions/7": 0.8, "/api/v1/artifacts/" + second + "/versions/2": 0.2}},
	} {
		t.Run(mount, func(t *testing.T) {
			t.Parallel()
			wantPathShares(t, drawnPaths(t, itemsDrawer(t, itemsOf(t, itemsRoute(mount, tc.items...)), 1, mount), 10000), tc.want)
		})
	}
}

func TestAnItemTheCopyLacksGoesToTheHeldItemOfTheNearestSize(t *testing.T) {
	t.Parallel()
	const mount = "GET /api/v1/issues/{key}"
	d := itemsDrawer(t, itemsOf(t, itemsRoute(mount, itemOf(50, 1000, "ACME-1"), itemOf(30, 40000, "ACME-2"), itemOf(20, 0, "ACME-3"),
		itemOf(60, 1200, "GONE-1"), itemOf(40, 38000, "ACME-9"))), 1, mount)
	wantPathShares(t, drawnPaths(t, d, 10000), map[string]float64{"/api/v1/issues/ACME-1": 0.55, "/api/v1/issues/ACME-2": 0.35, "/api/v1/issues/ACME-3": 0.1})
	if got, want := itemDrawOf(t, d.s, mount), (routeItemDraw{Method: http.MethodGet, Route: "/api/v1/issues/{key}", Items: 5, StandInItems: 2, Requests: 200, StandInRequests: 100}); got != want {
		t.Errorf("the run records the draw as %+v, want %+v", got, want)
	}

	items := []mixItem{itemOf(90, 500, "ACME-1"), itemOf(10, 700, "ACME-2")}
	for range 1000 {
		items = append(items, itemOf(1, 0, "GONE-1"))
	}
	sent := make([]int, 2)
	for _, at := range newMixItemDraw(items, func(item mixItem) (string, bool) { return "", item.values[0] != "GONE-1" }, rand.New(rand.NewPCG(3, 17))).sent[2:] {
		sent[at]++
	}
	if sent[0] < 850 || sent[0] > 950 {
		t.Errorf("of 1,000 items with no size %d stand on the item with 90%% of the held requests and %d on the other", sent[0], sent[1])
	}
}

func TestAnItemIsReadOnEachReplicaOfTheCopyAlike(t *testing.T) {
	t.Parallel()
	const document, multiple = "10000000-0000-4000-8000-000000000001", 6
	issues, documents := map[string]float64{}, map[string]float64{}
	for k := range multiple {
		issues["/api/v1/issues/"+replicaKeyAt("ACME-2", k, 3)] = 1.0 / multiple
		documents["/api/v1/artifacts/"+copyReplicaID(document, k)+"/text"] = 1.0 / multiple
	}
	if len(issues) != multiple || len(documents) != multiple {
		t.Fatalf("UNKNOWN: the %d replicas have %d keys and %d ids", multiple, len(issues), len(documents))
	}
	for mount, tc := range map[string]struct {
		value string
		want  map[string]float64
	}{"GET /api/v1/issues/{key}": {"ACME-2", issues}, "GET /api/v1/artifacts/{id}/text": {document, documents}} {
		wantPathShares(t, drawnPaths(t, itemsDrawer(t, itemsOf(t, itemsRoute(mount, itemOf(1, 100, tc.value))), multiple, mount), 10000), tc.want)
	}
}

func replicaKeyAt(source string, replica, span int) string {
	s := &mixSetup{spans: map[string]int{"ACME": span}}
	return s.replicaIssue(source, replica)
}

// A read whose query names an issue has no item of its own in the file: its path has no parameter.
func TestAReadThatNamesAnIssueInItsQueryDrawsItFromTheIssuesItems(t *testing.T) {
	t.Parallel()
	const mount, issues = "GET /api/v1/issues/resolve", "GET /api/v1/issues/{key}"
	resolve := itemsRoute(mount)
	resolve.Requests = 40
	d := itemsDrawer(t, itemsOf(t, resolve, itemsRoute(issues, itemOf(45, 5000, "ACME-1"), itemOf(5, 900, "ACME-2"), itemOf(50, 800, "GONE-1"))), 1, mount)
	wantPathShares(t, drawnPaths(t, d, 10000), map[string]float64{mountPath(mount) + "?ref=ACME-1": 0.45, mountPath(mount) + "?ref=ACME-2": 0.55})
	if got, want := itemDrawOf(t, d.s, mount), (routeItemDraw{Method: http.MethodGet, Route: mountPath(mount), ItemsOf: issues, Items: 3, StandInItems: 1, Requests: 40, StandInRequests: 20}); got != want {
		t.Errorf("the run records the draw as %+v, want %+v", got, want)
	}
}

func mountPath(mount string) string {
	_, path, _ := strings.Cut(mount, " ")
	return path
}

func TestARouteWithNoItemToDrawKeepsTheMixsOwnDraw(t *testing.T) {
	t.Parallel()
	const mount = "GET /api/v1/issues/{key}/comments"
	own := drawnPaths(t, itemsDrawer(t, nil, 2, mount), 200)
	absent := itemsDrawer(t, itemsOf(t, itemsRoute("GET /api/v1/issues/{key}", itemOf(1, 100, "ACME-1"))), 2, mount)
	if got := drawnPaths(t, absent, 200); !slices.Equal(got, own) {
		t.Errorf("a route that the file does not name sends %q and more, want the mix's own %q", got[:3], own[:3])
	}
	lacking := itemsDrawer(t, itemsOf(t, itemsRoute(mount, itemOf(1, 100, "GONE-1"))), 2, mount)
	if got := drawnPaths(t, lacking, 200); !slices.Equal(got, own) {
		t.Errorf("a route of whose items the copy holds none sends %q and more, want the mix's own %q", got[:3], own[:3])
	}
	if row := itemDrawOf(t, lacking.s, mount); row.FellBack == "" || row.StandInItems != 0 {
		t.Errorf("the run records the draw of a route of whose items the copy holds none as %+v, want why it fell back", row)
	}
}

func entryWithBrowsers(t *testing.T, s *mixSetup, mount string) *mixEntry {
	t.Helper()
	at := slices.IndexFunc(s.entries, func(e *mixEntry) bool { return e.Name == mount })
	if at < 0 {
		t.Fatalf("UNKNOWN: the mix plans no entry for %s", mount)
	}
	e := s.entries[at]
	e.rates[mixPersonKind] = e.total
	e.finish()
	e.browserDraw = 0.6
	if share := e.browserShare(); math.Abs(share-0.3) > 0.001 {
		t.Fatalf("UNKNOWN: %g of the requests of %s come from a browser, want 0.3", share, mount)
	}
	return e
}

func TestAReadIsSentWithoutGzipForTheShareOfItsRoute(t *testing.T) {
	t.Parallel()
	const some, none = "GET /api/v1/issues/{key}", "GET /api/v1/issues/{key}/comments"
	plain := itemsRoute(some, itemOf(1, 100, "ACME-1"))
	plain.Plain = 0.25
	d := itemsDrawer(t, itemsOf(t, plain, itemsRoute(none, itemOf(1, 100, "ACME-1"))), 1, some, none)
	entryWithBrowsers(t, d.s, some)
	r := rand.New(rand.NewPCG(3, 17))
	sent, without := map[string]float64{}, map[string]float64{}
	for range 10000 {
		req, drawn := d.draw(r)
		if !drawn {
			t.Fatalf("%s drew no address", req.entry.Name)
		}
		sent[req.entry.Name]++
		if req.plain {
			without[req.entry.Name]++
		}
		if req.plain && req.browser {
			t.Fatalf("a browser's request of %s goes without gzip", req.entry.Name)
		}
	}
	if share := without[some] / sent[some]; math.Abs(share-0.25) > 0.03 {
		t.Errorf("%.3f of the requests of %s go without gzip, want the file's 0.25", share, some)
	}
	if without[none] > 0 {
		t.Errorf("%g requests of %s go without gzip, and the file gives the route no such share", without[none], none)
	}
}

func TestAReadOfAnItemIsSentWithoutGzipForTheShareOfTheItem(t *testing.T) {
	t.Parallel()
	const issue, comments, resolve = "GET /api/v1/issues/{key}", "GET /api/v1/issues/{key}/comments", "GET /api/v1/issues/resolve"
	issues := itemsRoute(issue, itemReadPlain(itemOf(400, 50000, "ACME-1"), 0), itemReadPlain(itemOf(300, 2000, "ACME-2"), 90),
		itemReadPlain(itemOf(300, 900, "ACME-3"), 300), itemReadPlain(itemOf(200, 50100, "GONE-1"), 200))
	some := itemsRoute(comments, itemOf(1, 5000, "ACME-1"), itemReadPlain(itemOf(1, 900, "ACME-2"), 0))
	named := itemsRoute(resolve)
	issues.Plain, some.Plain, named.Plain = 0.5, 0.4, 0.6
	d := itemsDrawer(t, itemsOf(t, issues, some, named), 1, issue, comments, resolve)
	e := entryWithBrowsers(t, d.s, issue)
	if got := d.s.drawnPlainShare(e); math.Abs(got-0.325) > 1e-9 {
		t.Errorf("the draw of %s plans %g of its reads without gzip, want the items' 390 of 1,200", issue, got)
	}
	r, sent, without := rand.New(rand.NewPCG(3, 17)), map[string]float64{}, map[string]float64{}
	for range 40000 {
		req, drawn := d.draw(r)
		if !drawn {
			t.Fatalf("%s drew no address", req.entry.Name)
		}
		path, _, _ := strings.Cut(req.path, "?")
		sent[path]++
		if req.plain {
			without[path]++
		}
		if req.plain && req.browser {
			t.Fatalf("a browser's request of %s goes without gzip", path)
		}
	}
	for path, want := range map[string]float64{
		"/api/v1/issues/ACME-1": 0, "/api/v1/issues/ACME-2": 0.3, "/api/v1/issues/ACME-3": 0.7,
		"/api/v1/issues/ACME-1/comments": 0.4, "/api/v1/issues/ACME-2/comments": 0, mountPath(resolve): 0.6,
	} {
		if sent[path] < 1000 {
			t.Fatalf("UNKNOWN: %g requests went to %s, too few to tell their share", sent[path], path)
		}
		if got := without[path] / sent[path]; want == 0 && got > 0 || math.Abs(got-want) > 0.04 {
			t.Errorf("%.3f of the requests of %s go without gzip, want %g", got, path, want)
		}
	}
}

func TestAnItemHasThreeNumbersOrFour(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]mixItem{
		`[["ACME-1"],7,500]`:    itemOf(7, 500, "ACME-1"),
		`[["ACME-1"],7,null]`:   itemOf(7, 0, "ACME-1"),
		`[["ACME-1"],7,500,0]`:  itemReadPlain(itemOf(7, 500, "ACME-1"), 0),
		`[["ACME-1"],7,null,3]`: itemReadPlain(itemOf(7, 0, "ACME-1"), 3),
	} {
		var got mixItem
		if err := json.Unmarshal([]byte(text), &got); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s reads as %+v (%v), want %+v", text, got, err, want)
		}
		if b, err := json.Marshal(want); err != nil || string(b) != text {
			t.Errorf("the item %+v is written as %s (%v), want %s", want, b, err, text)
		}
	}
	for text, want := range map[string]string{`[["ACME-1"],7]`: "2 parts", `[["ACME-1"],7,500,3,1]`: "5 parts", `[["ACME-1"],7,500,"3"]`: "string"} {
		var got mixItem
		if err := json.Unmarshal([]byte(text), &got); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s reads as %+v (%v), want a refusal that names %q", text, got, err, want)
		}
	}
}

func TestAPollEscapesTheSlashOfItsSession(t *testing.T) {
	t.Parallel()
	doc := itemsMix("GET /api/v1/agents/{session_id}/answers")
	doc.Sessions.Hours[0].AnswersPollsPerSecond = 1
	s, err := planMixSetup(itemsOptions(nil), doc, "", copyRecord{Multiple: 1}, "", dryMixPools(1))
	if err != nil {
		t.Fatal(err)
	}
	got := drawnPaths(t, newMixDrawer(s, []string{"store-fill/store-fill-1"}, 1, func() int64 { return 1 }), 1)
	if want := "/api/v1/agents/store-fill%2Fstore-fill-1/answers"; got[0] != want {
		t.Errorf("the poll asks %s, want %s", got[0], want)
	}
}

func TestTheReplayRefusesItemsThatAreNotItsWholeHours(t *testing.T) {
	t.Parallel()
	const mount = "GET /api/v1/issues/{key}/artifacts/{slug}/text"
	good := func() mixItemsDocument {
		return mixItemsDocument{Schema: mixItemsSchema, Hour: itemsTestHour, Complete: true, Routes: []mixItemsRoute{itemsRoute(mount, itemOf(2, 100, "ACME-1", "plan-md"))}}
	}
	for name, tc := range map[string]struct {
		change func(d *mixItemsDocument)
		want   string
	}{
		"another schema":          {func(d *mixItemsDocument) { d.Schema++ }, "schema 2"},
		"an unread page":          {func(d *mixItemsDocument) { d.Complete = false }, "not complete"},
		"a part of an hour":       {func(d *mixItemsDocument) { d.Hour = d.Hour.Add(time.Minute) }, "2026-12-29T00:01:00Z"},
		"one value for two holes": {func(d *mixItemsDocument) { d.Routes[0].Items[0].values = []string{"ACME-1"} }, "1 values for 2 parameters"},
		"the holes turned round":  {func(d *mixItemsDocument) { slices.Reverse(d.Routes[0].Holes) }, mount},
		"an item of no request":   {func(d *mixItemsDocument) { d.Routes[0].Items[0].requests = 0 }, "0 requests"},
		"polls beyond the whole":  {func(d *mixItemsDocument) { d.AnsweredPolls = &mixAnsweredPolls{Share: 54.2} }, "54.2"},
		"plain reads past all":    {func(d *mixItemsDocument) { d.Routes[0].Plain = 27.4 }, "27.4"},
		"an item's past its own":  {func(d *mixItemsDocument) { d.Routes[0].Items[0].plain = new(int64(3)) }, "3 of its 2 requests without gzip"},
		"an item's below none":    {func(d *mixItemsDocument) { d.Routes[0].Items[0].plain = new(int64(-1)) }, "-1 of its 2 requests without gzip"},
		"a route named twice":     {func(d *mixItemsDocument) { d.Routes = append(d.Routes, d.Routes[0]) }, "twice"},
	} {
		doc := good()
		tc.change(&doc)
		if _, err := readMixItems(writeSecretFile(t, t.TempDir(), "items.json", itemsFile(t, doc))); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want a refusal that names %q", name, err, tc.want)
		}
	}

	var packed bytes.Buffer
	zw := gzip.NewWriter(&packed)
	if _, err := zw.Write(itemsFile(t, good())); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	items, err := readMixItems(writeSecretFile(t, t.TempDir(), "items.json.gz", packed.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	for hour, want := range map[string]string{"00": "", "01": "2026-12-29T01:00:00Z", mixHourDay: "-mix-hour day"} {
		o := itemsOptions(items)
		o.hour = hour
		_, err := planMixSetup(o, itemsMix(mount), "", copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: 3}}}, "", dryMixPools(1))
		if (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("a replay of -mix-hour %s from items of 00Z: got %v, want %q named", hour, err, want)
		}
	}
}

// A server answers an item that it does not hold or does not show with a short refusal, so a request
// for one would read less than production's did.
func TestTheServerServesEachItemThatTheReplayDraws(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	writer := map[string]any{"kind": "session", "id": "ses-writer"}
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": "PR", "name": "Private"})
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "PR", "title": "Private issue", "spec": "# Spec\n\nPrivate words.\n"})
	for path, name := range map[string]string{"/api/v1/issues/PR-1/artifacts": "plan.md", "/api/v1/issues/ED-1/artifacts": "old.md"} {
		editTestOK(t, c.handler, http.MethodPost, path, "", map[string]any{"name": name, "content": "# Steps\n\nOne.\n", "actor": writer})
	}
	plan, old, private := c.document(t, "ED-1", "plan.md"), c.document(t, "ED-1", "old.md"), c.document(t, "PR-1", "plan.md")
	slug := func(id string) string { return c.value(t, `select slug from artifacts where id = $1::uuid`, id) }
	c.exec(t, `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1::uuid, now(), '{"kind":"user","id":"alice"}', 1)`, old)
	c.exec(t, `update projects set visibility = 'private', owner = 'alice' where key = 'PR'`)
	handoff := c.value(t, `insert into handoffs (issue_key, phase, version, body, author) values ('ED-2', 'planner', 1, '{}', '{}') returning id::text`)
	const bodies = "GET /api/v1/issues/{key}/handoffs/bodies"
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}, {Project: "PR", Issues: 1}}}
	for _, tc := range []struct {
		mount, want string
		held        []string
		lacking     [][]string
	}{
		{"GET /api/v1/issues/{key}", "/api/v1/issues/ED-1", []string{"ED-1"}, [][]string{{"PR-1"}, {"ED-99"}, {"GONE-1"}}},
		{"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}", "/api/v1/issues/ED-1/artifacts/" + slug(plan) + "/versions/1", []string{"ED-1", slug(plan), "1"},
			[][]string{{"ED-1", slug(old), "1"}, {"ED-2", slug(plan), "1"}, {"ED-1", slug(plan), "99"}, {"PR-1", slug(private), "1"}}},
		{"GET /api/v1/artifacts/{id}/versions/{number}", "/api/v1/artifacts/" + plan + "/versions/1", []string{plan, "1"}, [][]string{{plan, "99"}, {old, "1"}, {private, "1"}, {"no-id", "1"}}},
		{"GET /api/v1/artifacts/{id}/text", "/api/v1/artifacts/" + plan + "/text", []string{plan}, [][]string{{old}, {private}, {"no-id"}, {"00000000-0000-4000-8000-000000000001"}}},
		{bodies, "/api/v1/issues/ED-2/handoffs/bodies?ids=" + handoff, []string{"ED-2"}, [][]string{{"ED-1"}, {"GONE-1"}}},
		{"POST /api/v1/issues/{key}/comments", "/api/v1/issues/ED-2/comments", []string{"ED-2"}, [][]string{{"PR-1"}, {"GONE-1"}}},
		{"PUT /api/v1/issues/{key}/role-holders", "/api/v1/issues/ED-2/role-holders", []string{"ED-2"}, [][]string{{"PR-1"}, {"GONE-1"}}},
	} {
		t.Run(tc.mount, func(t *testing.T) {
			items := []mixItem{itemOf(20, 100, tc.held...)}
			for _, values := range tc.lacking {
				items = append(items, itemOf(50, 100, values...))
			}
			doc := itemsMix(tc.mount)
			doc.Routes[0].Keys = []mixKeySpread{spreadOf("key", []string{"ED-1", "ED-2"}), spreadOf("slug", []string{slug(plan)})}
			doc.Routes[0].Statuses = landing
			doc.Routes[0].Peers.Credentials = map[string]mixCount{accesslog.KindSharedToken: {Requests: 1}}
			mr, d := c.drawerWith(t, itemsOptions(itemsOf(t, itemsRoute(tc.mount, items...))), doc, rec)
			if row := itemDrawOf(t, d.s, tc.mount); row.StandInItems != len(tc.lacking) || row.FellBack != "" {
				t.Errorf("the run records the draw as %+v, want %d items with a stand-in", row, len(tc.lacking))
			}
			r := rand.New(rand.NewPCG(5, 7))
			for i := range 20 {
				req, drawn := d.draw(r)
				if !drawn || req.path != tc.want {
					t.Fatalf("draw %d is %s (drawn %t), want %s", i, req.path, drawn, tc.want)
				}
				if i > 0 || tc.mount == bodies {
					continue
				}
				if status := c.send(t, mr, req); status/100 != 2 {
					t.Errorf("the server answers %s with %d", tc.mount, status)
				}
			}
		})
	}
}

func TestAnIssueTakesNoMoreWritesThanInItsHour(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	for i := range 6 {
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "ED", "title": fmt.Sprintf("Lane %d", i), "spec": "# Spec\n\nThe lane drains.\n"})
	}
	const limit, writes = 4, 40
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 9}}}
	for _, mount := range []string{"POST /api/v1/issues/{key}/messages", "PUT /api/v1/issues/{key}/role-holders"} {
		t.Run(mount, func(t *testing.T) {
			doc := itemsMix(mount)
			doc.Routes[0].Keys = []mixKeySpread{spreadOf("key", []string{"ED-6", "ED-7"})}
			doc.Routes[0].Statuses = landing
			doc.Routes[0].Peers.Credentials = map[string]mixCount{accesslog.KindSharedToken: {Requests: 1}}
			mr, d := c.drawerWith(t, itemsOptions(itemsOf(t, itemsRoute(mount, itemOf(limit, 100, "ED-4"), itemOf(limit, 100, "ED-5")))), doc, rec)
			r, sent := rand.New(rand.NewPCG(5, 7)), map[string]int{}
			for i := range writes {
				req, drawn := d.draw(r)
				if !drawn {
					t.Fatalf("write %d drew no issue", i)
				}
				if status := c.send(t, mr, req); status/100 != 2 {
					t.Fatalf("the server answers %s with %d", req.path, status)
				}
				sent[pathID(mountPath(mount), req.path)]++
				if named := sent["ED-4"] + sent["ED-5"] + sent["ED-6"] + sent["ED-7"]; i < 3*limit && named != i+1 {
					t.Fatalf("the first %d writes go to %v, want the file's issues and then those that the mix names", i+1, sent)
				}
			}
			for n := 1; n <= 9; n++ {
				key := fmt.Sprintf("ED-%d", n)
				if n != 4 && n != 5 && sent[key] != limit {
					t.Errorf("%s takes %d writes, want %d as the issues of the file before any goes over the limit: %v", key, sent[key], limit, sent)
				}
			}
			if got, want := mr.record(nil, nil, nil, mixSocketCounts{}).IssueWrites, (mixIssueWrites{Writes: writes, OwnIssueShare: 0.3, OtherIssueShare: 0.7, OverLimit: 4}); got == nil || *got != want {
				t.Errorf("the run records its writes by issue as %+v, want %+v", got, want)
			}
		})
	}
}
