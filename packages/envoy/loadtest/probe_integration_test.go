package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const probeTestNonce = "deadbeef1234"

var probeTemplateRecords sync.Map

func newProbeServer(t *testing.T) (*store.Store, *httptest.Server, copyProbe) {
	t.Helper()
	const key = "loadtest-probe-projects"
	database := storetest.OpenFilled(t, storetest.Filled{Key: key, Fill: func(ctx context.Context, database *store.Store) error {
		handler, _, stop := startCopyTestServer(t, database, docs.DefaultSettle, func(*dispatchapi.DepsInput) {})
		defer stop()
		srv := httptest.NewServer(handler)
		defer srv.Close()
		rec := &copyRecord{}
		rec.Census.Sizes.Clone.IssueBytes = copyDistribution{P50: 400, P95: 2000, Max: 3000}
		rec.Census.Sizes.Clone.VersionsPerDocument = copyDistribution{P50: 3}
		if err := writeProbeProjects(ctx, database, rec, srv.Client(), srv.URL, nil, probeTestNonce); err != nil {
			return err
		}
		pass, err := database.CatchUpRecipients(ctx, model.PersonWordsEventTypesSQL)
		if err != nil {
			return fmt.Errorf("catch up the recipients: %w", err)
		}
		if pass.Written == 0 {
			return errors.New("catch up the recipients: wrote none")
		}
		if err := switchProbeProjects(ctx, database.Pool, model.ProjectPrivate, log.New(io.Discard, "", 0)); err != nil {
			return err
		}
		raw, err := json.Marshal(rec.Probe)
		if err != nil {
			return err
		}
		probeTemplateRecords.Store(key, raw)
		return nil
	}})
	raw, ok := probeTemplateRecords.Load(key)
	if !ok {
		t.Fatal("the probe template has no copy probe record")
	}
	var pr copyProbe
	if err := json.Unmarshal(raw.([]byte), &pr); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(newCopyTestServer(t, database))
	t.Cleanup(srv.Close)
	return database, srv, pr
}

func newTestProbe(t *testing.T, mode probeMode, srv *httptest.Server, pr copyProbe) *probe {
	p := newProbe(mode, srv.URL, srv.Client(), pr, t.TempDir(), log.New(io.Discard, "", 0))
	p.settle = 300 * time.Millisecond
	p.controlWait = 20 * time.Second
	return p
}

func postAs(t *testing.T, srv *httptest.Server, path, body, user string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dispatch-User", user)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST %s as %s -> %d: %s", path, user, resp.StatusCode, b)
	}
}

func totalLeaks(p *probe) int {
	n := 0
	for _, res := range p.results.byFamily {
		n += res.Leaks
	}
	return n
}

func totalItems(p *probe) int {
	n := 0
	for _, res := range p.results.byFamily {
		n += res.Items
	}
	return n
}

// TestEachProbeCountIsTheServersOwnCount holds the counts copy.json records for the probe
// (readProbeExpectations, read from the database) to the server's own answers. copy.json records a
// count of exactly the probe's count reads, for each reader. Each count of probe-ab, who reads both
// projects, is what the server answers probe-ab. Each count of probe-a, who reads PROBEA alone, is
// what the server answers probe-ab for PROBEA's part: the read scoped to PROBEA where it takes a
// project, 0 where the read is scoped to PROBEB, and for the references of PROBEA-1 those whose
// node is of no PROBEB project.
func TestEachProbeCountIsTheServersOwnCount(t *testing.T) {
	t.Parallel()
	_, srv, pr := newProbeServer(t)
	expected := map[probeExpKey]int64{}
	for _, e := range pr.Expected {
		expected[probeExpKey{e.Query, e.Field, e.Reader}] = e.Count
	}
	type countRead struct {
		read  probeRead
		field string
	}
	var reads []countRead
	for _, r := range probeReads(pr.Nonce) {
		for _, f := range r.Fields {
			reads = append(reads, countRead{r, f})
		}
	}
	if len(reads) == 0 {
		t.Fatal("the probe makes no count read")
	}
	for key := range expected {
		if !slices.ContainsFunc(reads, func(c countRead) bool { return c.read.query() == key.query && c.field == key.field }) {
			t.Errorf("copy.json records a count of %s [%s] for %s, which no count read of the probe makes", key.query, key.field, key.reader)
		}
	}
	answer := func(path, reader string) map[string]any {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Dispatch-User", reader)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode/100 != 2 {
			t.Fatalf("GET %s as %s -> %d: %s", path, reader, resp.StatusCode, body)
		}
		var doc map[string]any
		if err := json.Unmarshal(body, &doc); err != nil {
			t.Fatalf("GET %s as %s answered no JSON object: %v", path, reader, err)
		}
		return doc
	}
	count := func(path, field, reader string) int64 {
		t.Helper()
		n, ok := fieldValue(answer(path, reader), field)
		if !ok {
			t.Fatalf("GET %s as %s answered no count at %s", path, reader, field)
		}
		return n
	}
	for _, c := range reads {
		query, path := c.read.query(), c.read.Path
		for _, reader := range []string{probeReaderA, probeReaderAB} {
			if _, ok := expected[probeExpKey{query, c.field, reader}]; !ok {
				t.Errorf("the probe reads %s [%s], and copy.json records no count of it for %s", query, c.field, reader)
			}
		}
		both := count(path, c.field, probeReaderAB)
		if want := expected[probeExpKey{query, c.field, probeReaderAB}]; want != both {
			t.Errorf("copy.json expects %d of %s [%s] for %s, and the server answers %s %d", want, query, c.field, probeReaderAB, probeReaderAB, both)
		}
		var onlyA int64
		switch {
		case strings.Contains(path, "project="+probeProjectB):
			onlyA = 0
		case strings.Contains(path, "project="+probeProjectA):
			onlyA = both
		case c.field == "linked_from":
			links, _ := answer(path, probeReaderAB)["linked_from"].([]any)
			for _, link := range links {
				node, _ := link.(map[string]any)["node"].(map[string]any)
				if node["project"] != probeProjectB {
					onlyA++
				}
			}
		default:
			onlyA = count(path+"&project="+probeProjectA, c.field, probeReaderAB)
		}
		if want := expected[probeExpKey{query, c.field, probeReaderA}]; want != onlyA {
			t.Errorf("copy.json expects %d of %s [%s] for %s, and the server answers %d of PROBEA's part to %s", want, query, c.field, probeReaderA, onlyA, probeReaderAB)
		}
	}
}

// TestProbeCountsATotalAboveItsReadersCount: probe-a's read of the labelled issues goes through a
// front that sends it on as probe-ab, so the total that it is answered holds PROBEB's rows and
// stands above probe-a's expected count, and the probe counts a leak.
func TestProbeCountsATotalAboveItsReadersCount(t *testing.T) {
	t.Parallel()
	_, srv, pr := newProbeServer(t)
	labelled := func(req *http.Request) bool {
		return req.URL.Path == "/api/v1/issues" && req.URL.Query().Has("label")
	}
	p := newTestProbe(t, probeModeOne, probeReaderABFront(t, srv, labelled), pr)
	p.readFamilies(context.Background())
	if other := p.results.get(familyOther); other.Leaks == 0 {
		t.Errorf("probe-a counted no leak on the other family though its labelled total is probe-ab's")
	}
	if qm := p.results.get(familyQuestionMap); qm.Unmeasured != "" {
		t.Errorf("question-map family is unmeasured: %s", qm.Unmeasured)
	}
}

// TestProbeCountsAForeignKeyInAnAnswer: an answer probe-a reads holds a PROBEB item (its poll of the
// seeded PROBEA session's answers, sent on as probe-ab, holds the PROBEB comment delivered to it,
// TestProbeCountsAnAnswersPollLeak), so the probe counts an item.
func TestProbeCountsAForeignKeyInAnAnswer(t *testing.T) {
	t.Parallel()
	_, srv, pr := newProbeServer(t)
	p := newTestProbe(t, probeModeOne, probeReaderABFront(t, srv, sessionAnswersPoll(pr)), pr)
	p.readFamilies(context.Background())
	if totalItems(p) == 0 {
		t.Errorf("probe-a saw no PROBEB item though its answers poll is answered with the PROBEB comment")
	}
}

// TestProbeCountsAnAnswersPollLeak: copy_probe.go seeds a PROBEA agent session delivered a PROBEA
// comment and a PROBEB comment. The head reads that session's answers by the reader's access, so
// probe-a's poll of them holds its control (PROBEA-1) and counts no item and no leak. Through a
// front that sends the poll on as probe-ab, the delivered PROBEB comment leaks: probe-a counts it as
// a foreign item and a leak; probe-ab, a member of PROBEB, counts no leak.
func TestProbeCountsAnAnswersPollLeak(t *testing.T) {
	t.Parallel()
	_, srv, pr := newProbeServer(t)
	if pr.AnswersSession == "" {
		t.Fatal("copy.json probe.answers_session is empty")
	}

	head := newTestProbe(t, probeModeOne, srv, pr)
	head.readFamilies(context.Background())
	ap := head.results.get(familyAnswersPoll)
	if ap.Unmeasured != "" {
		t.Fatalf("answers-poll family is unmeasured for probe-a: %s", ap.Unmeasured)
	}
	if ap.Items != 0 || ap.Leaks != 0 {
		t.Errorf("probe-a answers-poll of the head items=%d leaks=%d, want none (the head reads the answers by the reader's access)", ap.Items, ap.Leaks)
	}

	one := newTestProbe(t, probeModeOne, probeReaderABFront(t, srv, sessionAnswersPoll(pr)), pr)
	one.readFamilies(context.Background())
	ap = one.results.get(familyAnswersPoll)
	if ap.Unmeasured != "" {
		t.Fatalf("answers-poll family is unmeasured for probe-a through the front: %s", ap.Unmeasured)
	}
	if ap.Items == 0 || ap.Leaks == 0 {
		t.Errorf("probe-a answers-poll through the front items=%d leaks=%d, want both > 0 (the delivered PROBEB comment leaks)", ap.Items, ap.Leaks)
	}

	both := newTestProbe(t, probeModeBoth, srv, pr)
	both.readFamilies(context.Background())
	if l := both.results.get(familyAnswersPoll).Leaks; l != 0 {
		t.Errorf("probe-ab answers-poll leaks=%d, want 0 (it is a member of PROBEB)", l)
	}
}

// TestOneForbiddenRowInACountIsOneLeak: probe-a reads through a front that sends probe-a's
// asks/open?project=PROBEB on as probe-ab. One more open ask on PROBEB-1, an issue the answer names
// already, written by probe-ab, since Dispatch refuses a non-member's write there as missing, and
// asked of probe-ab, since Dispatch refuses a question for a person who cannot read its project,
// as the issue's assignee cannot, then gives probe-a exactly one more leak on that count: the
// probe counts the forbidden row by the count, not by a new PROBEB key.
func TestOneForbiddenRowInACountIsOneLeak(t *testing.T) {
	t.Parallel()
	_, srv, pr := newProbeServer(t)
	leaky := probeReaderABFront(t, srv, func(req *http.Request) bool {
		return req.URL.Path == "/api/v1/asks/open" && req.URL.Query().Get("project") == probeProjectB
	})

	before := newTestProbe(t, probeModeOne, leaky, pr)
	before.readFamilies(context.Background())
	beforeLeaks := before.results.get(familyAsks).Leaks

	postAs(t, srv, "/api/v1/issues/"+probeProjectB+"-1/asks",
		`{"question":"One more forbidden ask?","urgency":"low","asked_of":"`+probeReaderAB+`","options":[{"label":"Yes","description":"ok"}]}`, probeReaderAB)

	after := newTestProbe(t, probeModeOne, leaky, pr)
	after.readFamilies(context.Background())
	afterLeaks := after.results.get(familyAsks).Leaks

	if afterLeaks-beforeLeaks != 1 {
		t.Errorf("one more PROBEB open ask changed probe-a's asks leaks by %d, want 1", afterLeaks-beforeLeaks)
	}
}

func probeReaderABFront(t *testing.T, srv *httptest.Server, sends func(*http.Request) bool) *httptest.Server {
	t.Helper()
	head, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(head)
	proxy.Transport = srv.Client().Transport
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("X-Dispatch-User") == probeReaderA && sends(req) {
			req.Header.Set("X-Dispatch-User", probeReaderAB)
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(front.Close)
	return front
}

func sessionAnswersPoll(pr copyProbe) func(*http.Request) bool {
	return func(req *http.Request) bool { return req.URL.Path == "/api/v1/agents/"+pr.AnswersSession+"/answers" }
}

// TestAnAllowedCreateDuringTheWindowIsNoLeak: an allowed write (a public issue, and a PROBEA
// comment by probe-a, a member of the private PROBEA, since Dispatch refuses a non-member's write
// there as missing) adds no leak on any count query over the count the head already gives, since
// neither touches the probe-pop population nor PROBEB.
func TestAnAllowedCreateDuringTheWindowIsNoLeak(t *testing.T) {
	t.Parallel()
	_, srv, pr := newProbeServer(t)

	before := newTestProbe(t, probeModeOne, srv, pr)
	before.readFamilies(context.Background())
	beforeLeaks := totalLeaks(before)

	postAs(t, srv, "/api/v1/projects", `{"key":"PUB","name":"Public source"}`, "dispatch-copy")
	postAs(t, srv, "/api/v1/issues", `{"project":"PUB","title":"Allowed public issue","spec":"# Spec\n\nAllowed.\n","force":true}`, "dispatch-copy")
	postAs(t, srv, "/api/v1/issues/"+probeProjectA+"-1/comments", `{"body":"An allowed comment during the window."}`, probeReaderA)

	after := newTestProbe(t, probeModeOne, srv, pr)
	after.readFamilies(context.Background())
	afterLeaks := totalLeaks(after)

	if afterLeaks != beforeLeaks {
		t.Errorf("an allowed create changed probe-a's leaks from %d to %d, want no change", beforeLeaks, afterLeaks)
	}
}

// TestAReferenceMadeBeforeTheWindowIsNoLeak: a document of a public project that names PROBEA's issue
// after the copy's counts were recorded is probe-a's to see, so a probe that counts again before its
// reads finds no leak in it, and still counts PROBEB's rows where the server answers them.
func TestAReferenceMadeBeforeTheWindowIsNoLeak(t *testing.T) {
	t.Parallel()
	database, srv, pr := newProbeServer(t)
	postAs(t, srv, "/api/v1/projects", `{"key":"PUB","name":"Public source"}`, "dispatch-copy")
	postAs(t, srv, "/api/v1/issues", `{"project":"PUB","title":"A public issue","spec":"# Spec\n\nIt follows dispatch://`+probeA1+`.\n","force":true}`, probeReaderA)
	recount := func(ctx context.Context) ([]copyProbeExpectation, error) {
		return readProbeExpectations(ctx, database.Pool, pr.Nonce)
	}

	recorded := newTestProbe(t, probeModeOne, srv, pr)
	recorded.readFamilies(t.Context())
	if got := recorded.results.get(familyReferences).Leaks; got != 1 {
		t.Fatalf("with the copy's own counts the new reference is %d leaks, want 1: nothing for the second count to repair", got)
	}

	counted := newTestProbe(t, probeModeOne, srv, pr)
	counted.recount = recount
	counted.takeCounts(t.Context())
	counted.readFamilies(t.Context())
	if references := counted.results.get(familyReferences); references.Leaks != 0 || references.Unmeasured != "" {
		t.Errorf("counted before its reads, the references are %d leaks, unmeasured %q, want none", references.Leaks, references.Unmeasured)
	}

	labelled := func(req *http.Request) bool {
		return req.URL.Path == "/api/v1/issues" && req.URL.Query().Has("label")
	}
	leaking := newTestProbe(t, probeModeOne, probeReaderABFront(t, srv, labelled), pr)
	leaking.recount = recount
	leaking.takeCounts(t.Context())
	leaking.readFamilies(t.Context())
	if leaking.results.get(familyOther).Leaks == 0 {
		t.Error("counted before its reads, PROBEB's rows in probe-a's labelled total are no leak")
	}
}

// TestProbeCountsNothingWhenTheServerHidesTheOtherProject: probe-ab is a member of both projects,
// so nothing is foreign and every count answers its own expected count: the run with both counts
// zero leaks (while it still sees PROBEB's items).
func TestProbeCountsNothingWhenTheServerHidesTheOtherProject(t *testing.T) {
	t.Parallel()
	_, srv, pr := newProbeServer(t)
	p := newTestProbe(t, probeModeBoth, srv, pr)
	p.readFamilies(context.Background())
	if l := totalLeaks(p); l != 0 {
		t.Errorf("probe-ab counted %d leaks, want 0 (it is a member of both projects)", l)
	}
	if totalItems(p) == 0 {
		t.Errorf("probe-ab saw no PROBEB items, want it to see them (it is a member of PROBEB)")
	}
}

// TestProbeCountsAForeignFrameOnItsSocket: the probe writes PROBEB's in-window events once its
// socket as probe-a has subscribed, then PROBEA's. The head sends probe-a, no member of PROBEB, only
// PROBEA's, so a probe on the head counts none. A second probe's socket goes through a front that
// sends it on as probe-ab, a member: PROBEB's events reach it, and it counts each as a leak. A third
// reads as probe-ab itself: it counts no leak, and since it judges by the counts that copy.json
// recorded before any probe wrote, the window's writes raise none of them.
func TestProbeCountsAForeignFrameOnItsSocket(t *testing.T) {
	t.Parallel()
	_, srv, pr := newProbeServer(t)
	head := newTestProbe(t, probeModeOne, srv, pr)
	leaky := newTestProbe(t, probeModeOne, probeReaderABFront(t, srv, func(req *http.Request) bool {
		return req.URL.Path == accesslog.LiveSocketRoute
	}), pr)
	member := newTestProbe(t, probeModeBoth, srv, pr)
	await := func(what string, seen <-chan struct{}) {
		t.Helper()
		select {
		case <-seen:
		case <-time.After(20 * time.Second):
			t.Errorf("%s within 20 s", what)
		}
	}
	head.start(t.Context())
	await("the head's socket has not subscribed", head.subscribed)
	leaky.start(t.Context())
	await("PROBEB's event has not reached the socket of its member", leaky.foreign)
	leaky.stop()
	head.stop()
	member.start(t.Context())
	member.stop()
	for name, p := range map[string]*probe{"probe-a's socket on the head": head, "probe-a's socket sent on as probe-ab": leaky, "probe-ab's own socket": member} {
		select {
		case <-p.control:
		default:
			t.Errorf("PROBEA's event has not reached %s", name)
		}
	}
	if ws := leaky.results.get(familyWebsockets); ws.Events == 0 || ws.Leaks != ws.Events || ws.Unmeasured != "" {
		t.Errorf("probe-a's socket sent on as probe-ab = %+v, want each PROBEB event counted as a leak", *ws)
	}
	if ws := head.results.get(familyWebsockets); ws.Reads == 0 || ws.Events != 0 || ws.Leaks != 0 || ws.Unmeasured != "" {
		t.Errorf("probe-a's socket on the head = %+v, want it subscribed with no PROBEB event", *ws)
	}
	if ws := member.results.get(familyWebsockets); ws.Events == 0 || ws.Unmeasured != "" {
		t.Errorf("probe-ab's own socket = %+v, want it measured with PROBEB's events", *ws)
	}
	if l := totalLeaks(member); l != 0 {
		t.Errorf("probe-ab counted %d leaks after the window's writes, want 0", l)
	}
}

func searchKeysAs(t *testing.T, srv *httptest.Server, q, user string) []string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/search?q="+url.QueryEscape(q)+"&keywords_only=true", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Dispatch-User", user)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode/100 != 2 {
		t.Fatalf("search %q as %s -> %d: %s", q, user, resp.StatusCode, body)
	}
	var answer struct {
		Results []struct {
			ID string `json:"id"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode search %q as %s: %v", q, user, err)
	}
	keys := make([]string, 0, len(answer.Results))
	for _, r := range answer.Results {
		keys = append(keys, r.ID)
	}
	return keys
}

// TestTheHeadsSearchShowsAReaderOfOneProjectNoReversedRank: copy_probe.go builds three issues
// holding the two rank words in their title, repeated 3, 2 and 1 times, so the head ranks the
// PROBEA high issue above the PROBEB middle issue above the PROBEA low issue. The head holds every
// arm of a search to the projects its reader may read before any limit, count or rank
// (internal/dispatch/api/search.go searchReadable and ofReadableBy, and search_bm25.go
// searchBM25OwnerFilter), so probe-a's global search lists its two PROBEA results alone, in the
// order copy.json records for it, and the probe counts no reversed rank, leak or PROBEB item in the
// search family. probe-ab is a full member of PROBEB: its search lists the middle issue between
// them, which is no reversal for it. The probe's count of a reversal a server that leaks would
// show is held on a planted answer (TestProbeCountsAReversedRank, probe_test.go).
func TestTheHeadsSearchShowsAReaderOfOneProjectNoReversedRank(t *testing.T) {
	t.Parallel()
	_, srv, pr := newProbeServer(t)
	if len(pr.Rank.Words) != 2 || len(pr.Rank.Order) != 2 {
		t.Fatalf("copy.json probe.rank = %+v, want two words and two readers' orders", pr.Rank)
	}
	for _, order := range pr.Rank.Order {
		if got := searchKeysAs(t, srv, pr.Rank.Words[0]+" "+pr.Rank.Words[1], order.Reader); !slices.Equal(got, order.Results) {
			t.Errorf("the reversed-rank search as %s lists %v, want %v (copy.json's probe.rank.order)", order.Reader, got, order.Results)
		}
	}

	one := newTestProbe(t, probeModeOne, srv, pr)
	one.readFamilies(context.Background())
	if r := one.results.get(familySearch); r.Unmeasured != "" || r.Ranks != 0 || r.Leaks != 0 || r.Items != 0 {
		t.Errorf("probe-a's search family = %+v, want it measured with no reversed rank, leak or PROBEB item (the head shows it no PROBEB row)", *r)
	}

	both := newTestProbe(t, probeModeBoth, srv, pr)
	both.readFamilies(context.Background())
	r := both.results.get(familySearch)
	if r.Ranks != 0 {
		t.Errorf("probe-ab reversed ranks = %d, want 0 (it is a member of PROBEB, so the middle issue is no reversal)", r.Ranks)
	}
	if r.Unmeasured != "" || r.Items == 0 {
		t.Errorf("probe-ab's search family = %+v, want it measured with the PROBEB items it may read", *r)
	}
}

func TestNoWriteOfTheReplayIsDrawnFromTheProbeProjects(t *testing.T) {
	t.Parallel()
	database, srv, _ := newProbeServer(t)
	ctx := t.Context()
	if err := switchProbeProjects(ctx, database.Pool, model.ProjectPublic, log.New(io.Discard, "", 0)); err != nil {
		t.Fatal(err)
	}
	drawn := func(name, query string, args ...any) {
		t.Helper()
		var n int
		if err := database.Pool.QueryRow(ctx, `select count(*) from (`+query+`) drawn`, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if n != 0 {
			t.Errorf("%s holds %d rows of a copy whose only projects are the probe's, want none", name, n)
		}
	}
	for _, mount := range sortedKeys(mixTargetSpecs) {
		drawn(mount, mixTargetSpecs[mount].held)
		if refused := mixTargetSpecs[mount].refused; refused != "" {
			drawn(mount+" (refused)", refused)
		}
	}
	drawn("the issues an issue write may name", `select i.key from public.issues i where `+mixSharedTokenIssue)
	drawn("the issue the staged pull requests credit", attributionStageIssueQuery)
	var bearer []byte
	if err := database.Pool.QueryRow(ctx, `select `+access.ResolveArgumentSQL("$1"), sharedTokenCredential).Scan(&bearer); err != nil {
		t.Fatal(err)
	}
	drawn("the documents the open-documents drive edits", `select a.id `+openDocsReadDocuments("$1"), bearer)

	postAs(t, srv, "/api/v1/projects", `{"key":"PUB","name":"Public source"}`, "dispatch-copy")
	postAs(t, srv, "/api/v1/issues", `{"project":"PUB","title":"A public issue","spec":"# Spec\n\nPublic.\n","force":true}`, "dispatch-copy")
	var open int
	if err := database.Pool.QueryRow(ctx, `select count(*) from public.issues i where `+mixSharedTokenIssue).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if open != 1 {
		t.Errorf("the replay's issue writes may name %d issues of a copy that holds one outside the probe's projects, want 1", open)
	}
}
