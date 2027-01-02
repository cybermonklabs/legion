package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMixTopUpEmptyFlagPreservesPlan(t *testing.T) {
	t.Parallel()
	args := []string{"-source", "mix", "-mix", mixFixtureFile, "-copy", copyFixtureFile, "-duration", "2m", "-rate-multiple", "11.7", "-session-multiple", "0.01"}
	before, err := mixReplayPlanOf(args)
	if err != nil {
		t.Fatal(err)
	}
	after, err := mixReplayPlanOf(append(args, "-mix-top-up", ""))
	if err != nil {
		t.Fatal(err)
	}
	a, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatalf("an empty top-up changed the plan:\nbefore %s\nafter %s", a, b)
	}
}

func topUpTestFile(t *testing.T, routes ...map[string]any) string {
	t.Helper()
	doc := map[string]any{"schema": 1, "source": map[string]any{"day": "2026-12-26", "hour": "2026-12-26T20:00:00Z",
		"mix_sha256": strings.Repeat("a", 64), "counts_sha256": strings.Repeat("b", 64), "count_source": "request-counter", "multiple": 10}, "routes": routes}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "top-up.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func topUpTestRoute(t *testing.T, method, route string, rate any) map[string]any {
	t.Helper()
	doc, _, err := readMixFile(mixFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	var source mixRoute
	for _, r := range doc.Routes {
		if r.Method == method && r.Route == route {
			source = r
			break
		}
	}
	if source.Method == "" {
		class := classifyRoute(method, route)
		source = mixRoute{Method: method, Route: route, Family: class.Family, Kind: class.Kind, RequestsPerDay: 200,
			Basis: mixBasisExact, CallerKinds: map[string]float64{"token": 200}}
	}
	return map[string]any{"method": method, "route": route, "per_second": rate, "basis": source.Basis, "entry": source}
}

func topUpTestPlan(t *testing.T, path string) mixPlanCounts {
	t.Helper()
	p, err := mixReplayPlanOf([]string{"-source", "mix", "-mix", mixFixtureFile, "-copy", copyFixtureFile,
		"-duration", "1m", "-mix-hour", "14", "-rate-multiple", "2", "-session-multiple", "0.01", "-mix-top-up", path})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestMixTopUpUsesHigherRateWithoutChangingOtherEntries(t *testing.T) {
	t.Parallel()
	base := topUpTestPlan(t, "")
	top := topUpTestPlan(t, topUpTestFile(t, topUpTestRoute(t, "GET", "/api/v1/search", 8.6),
		topUpTestRoute(t, "GET", "/api/v1/issues/{key}", 0.1), topUpTestRoute(t, "GET", "/api/v1/search/results", 0.4),
		topUpTestRoute(t, "POST", "/api/v1/issues/{key}/comments", 0.7)))
	if top.Tenfold != base.Tenfold || top.RateMultiple != 2 || top.MixHour != base.MixHour {
		t.Errorf("top-up changed the mix's multiple or hour: before %+v, after %+v", base.Tenfold, top.Tenfold)
	}
	want := map[string]float64{"GET /api/v1/search": 8.6, "GET /api/v1/search/results": 0.4,
		"POST /api/v1/issues/{key}/comments": 0.7}
	for _, e := range base.Entries {
		if _, changed := want[e.Name]; !changed {
			want[e.Name] = e.PerSecond
		}
	}
	for name, rate := range want {
		if got := planEntry(t, top, name).PerSecond; math.Abs(got-rate) > 1e-10 {
			t.Errorf("%s: %g/s, want %g/s", name, got, rate)
		}
	}
	if top.Offered <= base.Offered {
		t.Errorf("top-up offered %d requests, before %d", top.Offered, base.Offered)
	}
	b, _ := json.Marshal(top)
	var decoded map[string]json.RawMessage
	_ = json.Unmarshal(b, &decoded)
	var record struct {
		Routes []struct {
			Method, Route  string
			MixPerSecond   float64 `json:"mix_per_second"`
			GivenPerSecond float64 `json:"given_per_second"`
			PerSecond      float64 `json:"per_second"`
			Offered        int64
		}
	}
	_ = json.Unmarshal(decoded["top_up"], &record)
	if len(record.Routes) != 4 {
		t.Fatalf("the plan names %d top-up routes, want four: %s", len(record.Routes), b)
	}
	for _, r := range record.Routes {
		if r.Route == "/api/v1/issues/{key}" && (r.GivenPerSecond != 0.1 || r.MixPerSecond != r.PerSecond || r.PerSecond < 10) {
			t.Errorf("the lower requested rate replaced the mix: %+v", r)
		}
	}
}

func TestMixTopUpKeepsFormsSearchShapesAndRequestBuilder(t *testing.T) {
	t.Parallel()
	path := topUpTestFile(t, topUpTestRoute(t, "GET", "/api/v1/priorities", 10), topUpTestRoute(t, "GET", "/api/v1/search", 8.6))
	p := topUpTestPlan(t, path)
	for name, want := range map[string]float64{"GET /api/v1/priorities?summary=true": 7.5, "GET /api/v1/priorities": 2.5} {
		if got := planEntry(t, p, name).PerSecond; math.Abs(got-want) > 1e-10 {
			t.Errorf("%s: %g/s, want %g/s", name, got, want)
		}
	}
	fs := newCommandFlagSet("run", "", "")
	flags := registerMixFlags(fs)
	if err := fs.Parse([]string{"-mix", mixFixtureFile, "-copy", copyFixtureFile, "-mix-top-up", path}); err != nil {
		t.Fatal(err)
	}
	o, err := flags.options(1)
	if err != nil {
		t.Fatal(err)
	}
	top, err := newMixSetup(o, dryMixPools(4096))
	if err != nil {
		t.Fatal(err)
	}
	before := mixTestSetup(t, mixReplayOptions{hour: mixHourPeak})
	for _, name := range []string{"GET /api/v1/search", "GET /api/v1/priorities?summary=true", "GET /api/v1/priorities"} {
		a, b := before.entry(name), top.entry(name)
		if a == nil || b == nil || !reflect.DeepEqual(a.source, b.source) {
			t.Fatalf("%s changed its parameters, statuses or search shapes", name)
		}
		as, bs := *before, *top
		as.entries, bs.entries = []*mixEntry{a}, []*mixEntry{b}
		da, db := newMixDrawer(&as, as.sessionIDs(), 42, func() int64 { return 1 }), newMixDrawer(&bs, bs.sessionIDs(), 42, func() int64 { return 1 })
		for i := range 20 {
			ra, rb := rand.New(rand.NewPCG(uint64(i), 7)), rand.New(rand.NewPCG(uint64(i), 7))
			x, xok := da.draw(ra)
			y, yok := db.draw(rb)
			if xok != yok || x.path != y.path || x.caller != y.caller || x.credential != y.credential || !reflect.DeepEqual(x.body, y.body) {
				t.Fatalf("%s changed request %d: before %+v, after %+v", name, i, x, y)
			}
		}
	}
}

func TestMixTopUpRefusesInvalidRatesAndDuplicateRoutes(t *testing.T) {
	t.Parallel()
	for _, value := range []any{0, -1, "NaN", "Infinity", "bad"} {
		t.Run(fmt.Sprint(value), func(t *testing.T) {
			path := topUpTestFile(t, topUpTestRoute(t, "GET", "/api/v1/search", value))
			_, err := mixReplayPlanOf([]string{"-mix", mixFixtureFile, "-copy", copyFixtureFile, "-mix-top-up", path})
			if err == nil || !strings.Contains(err.Error(), "per_second") {
				t.Errorf("invalid rate %v: %v", value, err)
			}
		})
	}
	r := topUpTestRoute(t, "GET", "/api/v1/search", 1)
	path := topUpTestFile(t, r, r)
	_, err := mixReplayPlanOf([]string{"-mix", mixFixtureFile, "-copy", copyFixtureFile, "-mix-top-up", path})
	if err == nil || !strings.Contains(err.Error(), "twice") {
		t.Fatalf("a duplicate route was not refused: %v", err)
	}
	topUpTestPlan(t, topUpTestFile(t, r))
}

func TestMixTopUpNamesEveryUnsupportedRouteAndSmallOmission(t *testing.T) {
	t.Parallel()
	first := topUpTestRoute(t, "GET", "/api/v1/lenses", 0.4)
	second := topUpTestRoute(t, "DELETE", "/api/v1/comments/{id}", 0.7)
	path := topUpTestFile(t, first, second)
	_, err := mixReplayPlanOf([]string{"-mix", mixFixtureFile, "-copy", copyFixtureFile, "-mix-top-up", path})
	for _, want := range []string{"GET /api/v1/lenses", "0.4", "DELETE /api/v1/comments/{id}", "0.7"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("refusal does not name %q: %v", want, err)
		}
	}
	r := first["entry"].(mixRoute)
	r.RequestsPerDay = 100
	first["entry"] = r
	first["per_second"] = 0.01
	p := topUpTestPlan(t, topUpTestFile(t, first))
	found := false
	for _, out := range p.LeftOut {
		found = found || out.Name == "GET /api/v1/lenses"
	}
	if !found {
		t.Fatal("the plan does not name its unsupported small top-up")
	}
}

func TestMixTopUpHidesNoUnsentBase(t *testing.T) {
	t.Parallel()
	var rec mixRecord
	if err := json.Unmarshal([]byte(`{"rate_multiple":1,"top_up":{"routes":[{"method":"GET","route":"/api/v1/search"}]},"entries":[{"offered":4000,"sent":3900,"top_up_offered":1000,"top_up_sent":1000}]}`), &rec); err != nil {
		t.Fatal(err)
	}
	start := time.Unix(1, 0)
	f := loadFactsOf(metaFile{}, summary{Mix: &rec}, start, start.Add(time.Second))
	if f.Offered != 3000 || f.Sent != 2900 || f.RateMultiple != 1 {
		t.Fatalf("load facts include added requests: %+v", f)
	}
	rec.Entries[0].Sent = 3800
	f = loadFactsOf(metaFile{}, summary{Mix: &rec}, start, start.Add(time.Second))
	for _, m := range loadMeasures(judgeInput{Load: f, Floors: floorsTenfold}) {
		if m.ID == measureLoadSentOverOffered && m.State != measureFail {
			t.Fatalf("added sends hid 200 missing base sends: %+v", m)
		}
	}
}

func TestMixTopUpFileUsesCounterRatesAndKeepsBasis(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	counts := filepath.Join(dir, "counts.json")
	if err := os.WriteFile(counts, []byte(`{"calls":[[{"method":"GET","route":"/api/v1/search"},{"20":36}],[{"method":"POST","route":"/api/v1/issues/{key}/comments"},{"20":18}]]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "rates.json.gz")
	if err := runMixTopUpFile([]string{"-mix", mixFixtureFile, "-counts", counts, "-hour", "2026-11-30T20:00:00Z", "-out", out}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(raw, []byte{0x1f, 0x8b}) {
		t.Fatal("the .gz output is not gzip")
	}
	in, err := readMixTopUp(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.doc.Routes) != 2 || in.doc.Source.Day != "2026-11-30" || in.doc.Source.CountSource != "request-counter" || in.doc.Source.MixSHA256 == "" || in.doc.Source.CountsSHA256 == "" {
		t.Fatalf("rate file lost its source or routes: %+v", in.doc)
	}
	for _, r := range in.doc.Routes {
		want := 0.1
		if r.Method == "POST" {
			want = 0.05
		}
		if r.PerSecond != want || r.Basis != r.Entry.Basis {
			t.Errorf("%s %s: rate %g, basis %s, want %g and %s", r.Method, r.Route, r.PerSecond, r.Basis, want, r.Entry.Basis)
		}
	}
	before := append([]byte(nil), raw...)
	if err := runMixTopUpFile([]string{"-mix", mixFixtureFile, "-counts", counts, "-hour", "2026-11-30T20:00:00Z", "-out", out}); err == nil {
		t.Fatal("the command overwrote an existing input")
	}
	after, err := os.ReadFile(out)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("refused overwrite changed the file")
	}
	if err := runMixTopUpFile([]string{"-mix", mixFixtureFile, "-counts", counts, "-hour", "2026-11-30T20:00:01Z", "-out", filepath.Join(dir, "wrong.json")}); err == nil {
		t.Fatal("the command accepted a partial hour")
	}
}

func TestMixTopUpReportsWritePoolShortfallBeforeLoad(t *testing.T) {
	t.Parallel()
	path := topUpTestFile(t, topUpTestRoute(t, "POST", "/api/v1/asks/{id}/answer", 2))
	in, err := readMixTopUp(path)
	if err != nil {
		t.Fatal(err)
	}
	s := mixTestSetup(t, mixReplayOptions{topUp: in})
	pool := newMixTargetPool(false, nil)
	pool.add(mixTarget{id: "one", source: "one"})
	s.pools.targets = map[string]*mixTargetPool{"POST /api/v1/asks/{id}/answer": pool}
	p := planMix(s, time.Minute, requestStream)
	row := p.TopUp.Routes[0]
	if row.TargetCapacity == nil || *row.TargetCapacity != 1 || row.TargetShortfall == nil || math.Abs(*row.TargetShortfall-119) > 1e-9 {
		t.Fatalf("the plan does not name the 119-request shortfall: %+v", row)
	}
	var text strings.Builder
	renderTopUpMarkdown(&text, p.TopUp)
	if !strings.Contains(text.String(), "POST /api/v1/asks/{id}/answer") || !strings.Contains(text.String(), "short by 119") {
		t.Fatal(text.String())
	}
}

func TestMixTopUpAddsSourceCallersButKeepsMixSearchKinds(t *testing.T) {
	t.Parallel()
	r := topUpTestRoute(t, "GET", "/api/v1/search", 8.6)
	source := r["entry"].(mixRoute)
	source.CallerKinds = map[string]float64{"token": 100}
	source.Peers = mixPeers{}
	source.Statuses = map[string]float64{"2xx": 90, "4xx": 10}
	source.SearchShapes = map[string]float64{"keyword": 100}
	r["entry"] = source
	path := topUpTestFile(t, r)
	in, err := readMixTopUp(path)
	if err != nil {
		t.Fatal(err)
	}
	s := mixTestSetup(t, mixReplayOptions{topUp: in})
	d := newMixDrawer(s, s.sessionIDs(), 0, func() int64 { return 1 })
	rng := rand.New(rand.NewPCG(7, 11))
	var base, added int
	for range 5000 {
		req, _ := d.draw(rng)
		if req.entry.Route != "/api/v1/search" {
			continue
		}
		if req.topUp {
			added++
			if req.caller != "token" || !reflect.DeepEqual(req.entry.source.SearchShapes, map[string]float64{"meaning-every": 9000, "keyword": 2500, "meaning-scoped": 1000}) || req.entry.source.Statuses["4xx"] != 10 {
				t.Fatalf("added search lost its source caller/status or changed mix search kinds: %+v, source %+v", req, req.entry.source)
			}
		} else {
			base++
			if req.caller != "session" || req.entry.source.Statuses["4xx"] != 0 {
				t.Fatalf("base search changed: %+v", req)
			}
		}
	}
	if base == 0 || added == 0 {
		t.Fatalf("base %d, added %d", base, added)
	}
}

func TestMixTopUpReportsSourceRatesCountsAndRouteLimits(t *testing.T) {
	t.Parallel()
	path := topUpTestFile(t, topUpTestRoute(t, "GET", "/api/v1/search", 8.6))
	in, err := readMixTopUp(path)
	if err != nil {
		t.Fatal(err)
	}
	s := mixTestSetup(t, mixReplayOptions{topUp: in})
	mr := newMixRun(s, newLogger("test", io.Discard))
	for name, c := range mr.counts {
		if strings.HasPrefix(name, "GET /api/v1/search") {
			c.offered.Store(100)
			c.sent.Store(96)
		}
		if strings.HasSuffix(name, " (top-up)") {
			c.topUpOffered.Store(100)
			c.topUpSent.Store(96)
		}
	}
	rec := mr.record(nil, nil, nil, mixSocketCounts{})
	row := rec.TopUp.Routes[0]
	if row.Offered != 200 || row.Sent != 192 || row.PerSecond != 8.6 {
		t.Fatalf("route counts %+v", row)
	}
	run := reportRun{TopUp: rec.TopUp}
	md := renderReportMarkdown(report{Run: run})
	for _, want := range []string{"## Route top-up", "GET /api/v1/search", "8.6", "200", "192"} {
		if !strings.Contains(md, want) {
			t.Fatalf("report lacks %q: %s", want, md)
		}
	}
	families, daily := plannedFamiliesAndRouteDaily(rec, mixDocument{})
	if !slices.Contains(families, routeClass{Family: familySearch, Kind: kindRead}) || daily["GET /api/v1/search"] <= 1000 {
		t.Fatalf("top-up lost its own route/family limits: %v %v", families, daily)
	}
}

func TestMixTopUpReadsTheCredentialOwnersAnswers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler := newAgentTestServer(t, database)
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"FIXT","name":"Answers"}`)
	copyTestPost(t, handler, "/api/v1/issues", `{"project":"FIXT","title":"Answers","spec":"A question."}`)
	for _, person := range []string{"alice", "bob"} {
		var ask struct{ ID string }
		body := editTestOK(t, handler, http.MethodPost, "/api/v1/issues/FIXT-1/asks", "alice", map[string]any{"question": person + "'s question"})
		if err := json.Unmarshal(body, &ask); err != nil {
			t.Fatal(err)
		}
		editTestOK(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", person, map[string]any{"expected_edited_at": nil, "text": person + "'s answer"})
	}
	dir := filepath.Join(t.TempDir(), "credentials")
	rec := copyRecord{ProjectSpans: []copyProjectSpan{{Project: "FIXT", Issues: 1}}}
	if err := mintMixCredentials(t.Context(), newStoreTestCopyTarget(t, database), rec, dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	creds, err := readMixCredentials(mixReplayOptions{credentialFiles: map[string]string{accesslog.KindToken: filepath.Join(dir, "personal-token")}})
	if err != nil {
		t.Fatal(err)
	}
	in, err := readMixTopUp(topUpTestFile(t, topUpTestRoute(t, http.MethodGet, "/api/v1/me/answers", 0.7)))
	if err != nil {
		t.Fatal(err)
	}
	s := mixTestSetup(t, mixReplayOptions{topUp: in})
	s.credentials = creds
	s.entries = slices.DeleteFunc(s.entries, func(e *mixEntry) bool { return e.Route != "/api/v1/me/answers" })
	drawer := newMixDrawer(s, s.sessionIDs(), 1, func() int64 { return 1 })
	req, ok := drawer.draw(rand.New(rand.NewPCG(1, 2)))
	if !ok || req.path != "/api/v1/me/answers" || req.credential != accesslog.KindToken || !req.topUp {
		t.Fatalf("own-answer request %+v, held %t", req, ok)
	}
	answers := make(chan []byte, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, r)
		answers <- append([]byte(nil), response.Body.Bytes()...)
		w.WriteHeader(response.Code)
		_, _ = w.Write(response.Body.Bytes())
	}))
	defer srv.Close()
	mr := newMixRun(s, newLogger("test", io.Discard))
	rows := newCollector[reqRec](1)
	mr.send(t.Context(), newAPI(srv.URL, mixAgentToken, 1), req, true, &requestLoad{recs: rows})
	if sent := rows.snapshot(); len(sent) != 1 || sent[0].status != http.StatusOK {
		t.Fatalf("own-answer request was answered %+v", sent)
	}
	var page struct {
		Limit, Offset, Total int
		Rows                 []struct {
			Answer struct{ User, Text string }
		}
	}
	if err := json.Unmarshal(<-answers, &page); err != nil {
		t.Fatal(err)
	}
	if page.Limit != 50 || page.Offset != 0 || page.Total != 1 || len(page.Rows) != 1 || page.Rows[0].Answer.User != "alice" || page.Rows[0].Answer.Text != "alice's answer" {
		t.Fatalf("the minted personal token read %+v, want only its owner's answer at limit 50, offset 0", page)
	}
}

// A top-up gives a route the rate of a later count. It counts the requests that a line moved away by
// their query, and what it adds goes to the new route too.
func TestMixTopUpOfAMovedRouteAddsNoRequestInTheOldForm(t *testing.T) {
	t.Parallel()
	const old, successor = "/api/v1/issues/{key}/references", "/api/v2/issues/{key}/references"
	p, err := mixReplayPlanOf([]string{"-source", "mix", "-mix", mixFixtureFile, "-copy", copyFixtureFile, "-duration", "1m", "-mix-hour", mixHourDay,
		"-mix-change", "move 1.0 GET " + old + " -> GET " + successor + " without=counts,direction",
		"-mix-top-up", topUpTestFile(t, topUpTestRoute(t, "GET", old, 2))})
	if err != nil {
		t.Fatal(err)
	}
	var left, moved float64
	for _, e := range p.Entries {
		if strings.HasPrefix(e.Name, "GET "+old) {
			left += e.PerSecond
		}
		if strings.HasPrefix(e.Name, "GET "+successor) {
			moved += e.PerSecond
		}
	}
	if left != 0 || math.Abs(moved-2) > 1e-9 {
		t.Errorf("the plan leaves %g requests/s in the old form and moves %g, want all 2 of the top-up moved", left, moved)
	}
}
