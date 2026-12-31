//go:build testhooks

package experiments_test

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/testwait"
)

// latchStore is a Store that answers the experiment reads from fixed rows: the page bounds it is
// given, one tie on each host for each issue a page names, and no hour, merge or grade. It can hold
// a read until the test lets it go, and it records every statement in the order it came.
type latchStore struct {
	bounds    []string
	hosts     []string
	midpoint  string
	refuse    func(params url.Values) bool
	tiedIssue func(issue string) bool

	mu       sync.Mutex
	sent     []experimentSent
	holds    []*latchHold
	releases []func()
}

// latchHold holds the first want reads of one kind that name host as their host filter.
type latchHold struct {
	kind, host string
	want, took int
	held       chan latchHeld
}

type latchHeld struct {
	page    string
	release func()
	// released closes when the test lets the read go, and dropped when Dispatch gives the read up
	// first.
	released, dropped <-chan struct{}
}

func (s *latchStore) hold(t *testing.T, kind, host string, want int) *latchHold {
	t.Helper()
	hold := &latchHold{kind: kind, host: host, want: want, held: make(chan latchHeld, want)}
	s.mu.Lock()
	s.holds = append(s.holds, hold)
	s.mu.Unlock()
	return hold
}

// awaitHeld waits for every read the hold wants.
func (hold *latchHold) awaitHeld(t *testing.T) []latchHeld {
	t.Helper()
	held := make([]latchHeld, 0, hold.want)
	for range hold.want {
		held = append(held, testwait.Receive(t, "a held "+hold.kind+" read", hold.held))
	}
	return held
}

func (s *latchStore) statements() []experimentSent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]experimentSent(nil), s.sent...)
}

func (s *latchStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read SQL body", http.StatusBadRequest)
		return
	}
	read := experimentSent{statement: string(body), params: r.URL.Query()}
	kind, params := experimentStatementKind(read), read.params
	s.mu.Lock()
	s.sent = append(s.sent, read)
	var resume, dropped chan struct{}
	for _, hold := range s.holds {
		if hold.kind == kind && hold.host == params.Get("param_host_filter") && hold.took < hold.want {
			hold.took++
			resume, dropped = make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			s.releases = append(s.releases, release)
			hold.held <- latchHeld{page: params.Get("param_first_id"), release: release, released: resume, dropped: dropped}
			break
		}
	}
	s.mu.Unlock()
	if resume != nil {
		select {
		case <-resume:
		case <-r.Context().Done():
			close(dropped)
			return
		}
	}
	switch kind {
	case "rank":
		if params.Get("param_host_filter") == "" {
			for _, bound := range s.bounds {
				fmt.Fprintf(w, `{"session_id":%q}`+"\n", bound)
			}
		}
	case "midpoint":
		fmt.Fprintf(w, `{"ids":2,"session_id":%q}`+"\n", s.midpoint)
	case "ties":
		if s.refuse != nil && s.refuse(params) {
			w.Header().Set("X-ClickHouse-Exception-Code", "307")
			http.Error(w, "Code: 307. DB::Exception: Limit for rows or bytes to read exceeded. (TOO_MANY_BYTES)", http.StatusInternalServerError)
			return
		}
		page := cmp.Or(params.Get("param_first_id"), "s0")
		hosts := s.hosts
		if host := params.Get("param_host_filter"); host != "" {
			hosts = []string{host}
		}
		for issue := range strings.SplitSeq(strings.Trim(params.Get("param_issues"), "[]'"), "','") {
			if issue == "" || s.tiedIssue != nil && !s.tiedIssue(issue) {
				continue
			}
			for _, host := range hosts {
				fmt.Fprintf(w, `{"issue_key":%q,"host":%q,"session_id":%q,"worker_role":"implementer","found_by":"cwd",`+
					`"started_at":"2026-12-26 01:00:00.000000000","ended_at":"2026-12-26 02:00:00.000000000","version":1,"periods":[]}`+"\n",
					issue, host, issue+"-"+page)
			}
		}
	}
}

type latchViewerRead struct{}

// latchGap restores Bob's grant as soon as one selection of his request has read it lost: every
// read after that selection sees the grant again, so only Dispatch's memory of the loss refuses
// the request.
type latchGap struct {
	store   *latchStore
	regrant func() error

	mu       sync.Mutex
	armed    bool
	err      error
	sentAt   int
	observed chan struct{}
}

func (g *latchGap) arm() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.armed, g.observed = true, make(chan struct{})
}

func (g *latchGap) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(core.RequestViewerKey{}) == nil || !strings.HasPrefix(data.SQL, experimentViewerRead) {
		return ctx
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.armed {
		return ctx
	}
	return context.WithValue(ctx, latchViewerRead{}, true)
}

func (g *latchGap) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if armed, _ := ctx.Value(latchViewerRead{}).(bool); !armed || data.Err != nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.armed {
		return
	}
	g.armed = false
	g.err = g.regrant()
	g.sentAt = len(g.store.statements())
	close(g.observed)
}

// awaitObserved waits until a selection read the lost grant and the grant came back, and gives the
// Store statements sent up to then.
func (g *latchGap) awaitObserved(t *testing.T) int {
	t.Helper()
	g.mu.Lock()
	observed := g.observed
	g.mu.Unlock()
	select {
	case <-observed:
	case <-time.After(time.Minute):
		t.Fatal("UNKNOWN: no selection of Bob's request read the lost grant, so the grant was never restored mid-read")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil {
		t.Fatalf("restore Bob's grant after a selection read it lost: %v", g.err)
	}
	return g.sentAt
}

type latchRig struct {
	m      cacheMount
	store  *latchStore
	gap    *latchGap
	denied map[string]*httptest.ResponseRecorder
}

const (
	latchGrant  = `insert into project_access (project_key, principal_kind, principal, added_by) values ('SBX', 'person', 'bob', '{"kind":"user","id":"alice"}')`
	latchRevoke = `delete from project_access where project_key = 'SBX' and principal_kind = 'person' and principal = 'bob'`
)

var latchCollection = "/api/v2/projects/SBX/activity/experiments?" +
	url.Values{"from": {cacheStart}, "to": {"2026-12-27T00:00:00.000000009Z"}}.Encode()

// mountLatchReads serves the experiment routes with no result cache over store, with Bob a
// restricted member granted SBX. It keeps Bob's refusals without the grant, for each route, to
// compare a refusal with.
func mountLatchReads(t *testing.T, store *latchStore) *latchRig {
	t.Helper()
	m := mountResultCache(t, api.ExperimentSettings{})
	m.stop()
	endpoint := httptest.NewServer(store)
	t.Cleanup(endpoint.Close)
	// A test that stops early lets every held read go, so the Store can close.
	t.Cleanup(func() {
		store.mu.Lock()
		defer store.mu.Unlock()
		for _, release := range store.releases {
			release()
		}
	})
	rig := &latchRig{m: m, store: store, denied: map[string]*httptest.ResponseRecorder{}}
	rig.gap = &latchGap{store: store, regrant: func() error { return rig.change(latchGrant) }}
	options := m.options
	options.Store, options.Lifetime, options.Tracer = m.database, t.Context(), rig.gap
	options.Telemetry = telemetry.NewReader(telemetry.Config{URL: endpoint.URL, Read: telemetry.Login{User: "fixture-reader"}})
	rig.m.handler, _, _, rig.m.served = testserver.NewRegisteredTestServer(t, options)
	rig.must(t, `update people set member_kind = 'restricted' where email = 'bob'`)
	for _, target := range []string{cacheExperimentTarget(cacheStart), latchCollection} {
		rig.denied[target] = apitest.DispatchRequest(t, rig.m.handler, http.MethodGet, target, nil, "bob")
		wantExperimentProjectHidden(t, "Bob's request without the grant", rig.denied[target], "SBX", cacheExperimentLabel, m.issue)
	}
	rig.must(t, latchGrant)
	return rig
}

func (rig *latchRig) change(statement string) error {
	changed, err := rig.m.database.Pool.Exec(context.Background(), statement)
	if err == nil && changed.RowsAffected() != 1 {
		err = fmt.Errorf("affected %d rows, want 1", changed.RowsAffected())
	}
	return err
}

func (rig *latchRig) must(t *testing.T, statement string) {
	t.Helper()
	if err := rig.change(statement); err != nil {
		t.Fatalf("change Bob's access: %v", err)
	}
}

// lostMidRead sends Bob's request, revokes his grant once hold has every read it wants, and arms
// the gap. start lets the request go on from the held reads; once a selection has read the lost
// grant, every held read is let go. It gives the answer and the Store statements sent after
// Dispatch learned of the loss.
func (rig *latchRig) lostMidRead(t *testing.T, target string, hold *latchHold, start func([]latchHeld)) (*httptest.ResponseRecorder, []experimentSent) {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "bob")
	result := pendingExperimentCacheRequest(rig.m.handler, request)
	held := hold.awaitHeld(t)
	rig.must(t, latchRevoke)
	rig.gap.arm()
	start(held)
	learned := rig.gap.awaitObserved(t)
	// Dispatch drops the reads it still holds once it learns of the loss. Each read it keeps is let
	// go after a grace period, so that what it reads next is seen.
	grace, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()
	for _, read := range held {
		select {
		case <-read.released:
		case <-read.dropped:
		case <-grace.Done():
		}
		read.release()
	}
	response := apitest.AwaitResponse(t, result)
	return response, rig.store.statements()[learned:]
}

// wantRefusedAfterRegrant checks the refusal of a request that learned of the loss and was answered
// after the grant came back: the ordinary 404 PROJECT_NOT_FOUND, byte for byte the refusal Bob gets
// with no grant, and no Store statement after Dispatch learned of the loss.
func (rig *latchRig) wantRefusedAfterRegrant(t *testing.T, target string, response *httptest.ResponseRecorder, after []experimentSent) {
	t.Helper()
	wantExperimentProjectHidden(t, "the read that lost the project", response,
		"SBX", cacheExperimentLabel, rig.m.issue, "fixture-host", "s0", "s2", "h1", "h2")
	refused := rig.denied[target]
	if response.Code != refused.Code || response.Body.String() != refused.Body.String() ||
		response.Header().Get("Content-Type") != refused.Header().Get("Content-Type") {
		t.Errorf("the read that lost the project answered %d %q as %q, want Bob's refusal without the grant %d %q as %q",
			response.Code, response.Body.String(), response.Header().Get("Content-Type"),
			refused.Code, refused.Body.String(), refused.Header().Get("Content-Type"))
	}
	if len(after) != 0 {
		var reads []string
		for _, read := range after {
			reads = append(reads, fmt.Sprintf("%s [%q, %q) on %q", cmp.Or(experimentStatementKind(read), "other"),
				read.params.Get("param_first_id"), read.params.Get("param_end_id"), read.params.Get("param_host_filter")))
		}
		t.Errorf("sent %d Store statements after Dispatch learned the project was lost: %v", len(after), reads)
	}
}

// wantServed checks that Bob, granted again, reads the route: the grant was current when the
// refused request was answered, so the refusal came from what Dispatch had learned.
func (rig *latchRig) wantServed(t *testing.T, target string, pages int) {
	t.Helper()
	response := apitest.DispatchRequest(t, rig.m.handler, http.MethodGet, target, nil, "bob")
	apitest.WantStatus(t, "Bob's read with the grant restored", response, http.StatusOK)
	read := apitest.DecodeBody[struct {
		Pages struct{ Read int }
	}](t, response)
	if read.Pages.Read != pages {
		t.Errorf("Bob's read with the grant restored read %d pages, want %d: %s", read.Pages.Read, pages, response.Body.String())
	}
}

// Bob loses SBX while a read of six pages has four pages at the Store, and the grant comes back as
// soon as the next page's selection reads it lost. Both routes still answer the ordinary 404 and
// send nothing more to the Store.
func TestExperimentPagesRefuseAProjectLostAndRegrantedMidRead(t *testing.T) {
	t.Parallel()
	for _, target := range []string{cacheExperimentTarget(cacheStart), latchCollection} {
		name := "item"
		if target == latchCollection {
			name = "collection"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := &latchStore{bounds: []string{"s2", "s3", "s4", "s5", "s6"}, hosts: []string{"h1"}}
			rig := mountLatchReads(t, store)
			pages := len(store.bounds) + 1
			rig.wantServed(t, target, pages)
			hold := store.hold(t, "ties", "", api.ExperimentPagesAtOnceForTest)
			response, after := rig.lostMidRead(t, target, hold, func(held []latchHeld) {
				// One page ends, so the next waiting page selects its keys after the revocation.
				held[0].release()
			})
			rig.wantRefusedAfterRegrant(t, target, response, after)
			rig.wantServed(t, target, pages)
		})
	}
}

// The Store refuses the only page past its read limit, and Bob loses SBX while Dispatch reads the
// page's midpoint. The lower half's selection reads the grant lost, and the grant comes back at
// once. The upper half is never read and the item answers the ordinary 404.
func TestExperimentSplitPageRefusesAProjectLostAndRegrantedMidRead(t *testing.T) {
	t.Parallel()
	store := &latchStore{hosts: []string{"h1"}, midpoint: "s5", refuse: func(params url.Values) bool {
		return params.Get("param_first_id") == "" && params.Get("param_end_id") == ""
	}}
	rig := mountLatchReads(t, store)
	target := cacheExperimentTarget(cacheStart)
	rig.wantServed(t, target, 2)
	hold := store.hold(t, "midpoint", "", 1)
	response, after := rig.lostMidRead(t, target, hold, func(held []latchHeld) { held[0].release() })
	rig.wantRefusedAfterRegrant(t, target, response, after)
	rig.wantServed(t, target, 2)
}

// The experiment's sessions run on two hosts, and Bob loses SBX while Dispatch reads the page bounds
// of the other issues on the first host. That page's selection reads the grant lost, and the grant
// comes back at once. The second host's other issues are never read and the item answers the
// ordinary 404.
func TestExperimentOtherIssuesRefuseAProjectLostAndRegrantedMidRead(t *testing.T) {
	t.Parallel()
	store := &latchStore{hosts: []string{"h1", "h2"}}
	rig := mountLatchReads(t, store)
	through := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	api.ServerDepsForTest(rig.m.served).ExperimentMembership = core.ExperimentMembershipCoverage{Memberships: through, Experiment: through}
	createCacheExperimentIssue(t, rig.m.handler, "Other issue on both experiment hosts")
	target := cacheExperimentTarget(cacheStart)
	control := apitest.DispatchRequest(t, rig.m.handler, http.MethodGet, target, nil, "bob")
	apitest.WantStatus(t, "Bob's read with the grant", control, http.StatusOK)
	if others := apitest.DecodeBody[cacheFigures](t, control).Others; strings.Join(others.Hosts, ",") != "h1,h2" ||
		others.Sessions == nil || *others.Sessions != 2 {
		t.Fatalf("Bob's other issues with the grant = %+v, want one session on each of h1 and h2", others)
	}
	hold := store.hold(t, "rank", "h1", 1)
	response, after := rig.lostMidRead(t, target, hold, func(held []latchHeld) { held[0].release() })
	rig.wantRefusedAfterRegrant(t, target, response, after)
	rig.wantServed(t, target, 1)
}

// The collection's total names how many linked experiment labels have no confirmed session in the
// window, in the singular for one and the plural for more.
func TestTheExperimentCollectionCountsItsUnverifiedCandidates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		tied   []string
		detail string
	}{
		{[]string{"experiment:alpha"}, "3 linked experiment candidates have no confirmed session in this window"},
		{[]string{"experiment:alpha", "experiment:beta"}, "2 linked experiment candidates have no confirmed session in this window"},
		{[]string{"experiment:alpha", "experiment:beta", "experiment:gamma"}, "1 linked experiment candidate has no confirmed session in this window"},
	} {
		t.Run(fmt.Sprint(len(tc.tied)), func(t *testing.T) {
			t.Parallel()
			var tied sync.Map
			store := &latchStore{hosts: []string{"h1"}, tiedIssue: func(issue string) bool {
				_, held := tied.Load(issue)
				return held
			}}
			m := mountLatchReads(t, store).m
			for _, label := range []string{"experiment:alpha", "experiment:beta", "experiment:gamma"} {
				issue := createCacheExperimentIssue(t, m.handler, "Issue of "+label, label)
				if slices.Contains(tc.tied, label) {
					tied.Store(issue, true)
				}
			}
			response := apitest.DispatchRequest(t, m.handler, http.MethodGet, latchCollection, nil, "alice")
			apitest.WantStatus(t, "list the experiments", response, http.StatusOK)
			wire := experimentWireAs[experimentWire](t, response.Body.Bytes())
			want := `{"reason":"unverified_candidate","detail":"` + tc.detail + `"}`
			if got := string(wire["total_unknown"]); got != want || string(wire["total"]) != "null" {
				t.Errorf("collection total = %s, total_unknown = %s, want null and %s", wire["total"], got, want)
			}
			var labels []string
			for _, item := range apitest.DecodeBody[api.ExperimentLabelsReadForTest](t, response).Items {
				labels = append(labels, item.Label)
			}
			if !slices.Equal(labels, tc.tied) {
				t.Errorf("collection items = %s, want only the tied labels %v", wire["items"], tc.tied)
			}
		})
	}
}
