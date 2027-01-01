//go:build testhooks

package experiments_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/testwait"
)

const cacheStart = "2026-12-26T00:00:00.000000001Z"
const cacheRefusal = "Not ready. Current access could not be verified."
const cacheMeasuredTarget = "/api/v2/projects/SBX/activity/experiments/" + cacheExperimentLabel +
	"?from=2026-12-26T00:00:00Z&to=2026-12-27T00:00:00Z&include=sessions"

type cacheStore struct {
	version                                   atomic.Int32
	statements                                atomic.Int32
	bounds                                    atomic.Int32
	merges                                    atomic.Int32
	grades                                    atomic.Int32
	measured                                  atomic.Bool
	pause, mergePause, gradePause, hoursPause atomic.Pointer[cacheReadPause]
}

type cacheReadPause struct {
	started, resume chan struct{}
}

func newCacheReadPause(t *testing.T) (*cacheReadPause, func()) {
	t.Helper()
	pause := &cacheReadPause{started: make(chan struct{}), resume: make(chan struct{})}
	release := sync.OnceFunc(func() { close(pause.resume) })
	t.Cleanup(release)
	return pause, release
}

func (p *cacheReadPause) wait(ctx context.Context) bool {
	if p == nil {
		return true
	}
	close(p.started)
	select {
	case <-p.resume:
		return true
	case <-ctx.Done():
		return false
	}
}

func (s *cacheStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.statements.Add(1)
	sqlBytes, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read SQL body", http.StatusBadRequest)
		return
	}
	sql := string(sqlBytes)
	params := r.URL.Query()
	switch {
	case strings.Contains(sql, "experiment_session_ties_public") && strings.Contains(sql, "row_number()"):
		s.bounds.Add(1)
		s.pause.Swap(nil).wait(r.Context())
	case strings.Contains(sql, "experiment_session_ties_public"):
		issues := strings.Trim(params.Get("param_issues"), "[]'")
		for _, issue := range strings.Split(issues, "','") {
			if issue == "" {
				continue
			}
			fmt.Fprintf(w, `{"issue_key":%q,"host":"fixture-host","session_id":%q,"worker_role":"implementer","found_by":"cwd","started_at":"2026-12-26 01:00:00.000000000","ended_at":"2026-12-26 02:00:00.000000000","version":1,"periods":[]}`+"\n",
				issue, fmt.Sprintf("%s-session-%d", issue, s.version.Load()))
		}
	case strings.Contains(sql, "experiment_session_hours_public"):
		if !s.hoursPause.Swap(nil).wait(r.Context()) || !s.measured.Load() {
			return
		}
		pusd, ms, tool, starts := 1_250_000_000_000, 600, "read", 1
		if params.Get("param_host_filter") == "fixture-host" {
			pusd, ms, tool, starts = 2_750_000_000_000, 300, "bash", 3
		}
		issues := strings.Trim(params.Get("param_issues"), "[]'")
		for _, issue := range strings.Split(issues, "','") {
			if issue == "" {
				continue
			}
			fmt.Fprintf(w, `{"issue_key":%q,"host":"fixture-host","session_id":%q,"tie_version":1,"hours":1,`+
				`"first_hour":"2026-12-26 01:00:00","last_hour":"2026-12-26 01:00:00","unmeasured":0,`+
				`"open_ms":%d,"state_names":["tool_work"],"state_ms":[%d],"tool_names":[%q],"tool_ms":[%d],"tool_starts":[%d],`+
				`"priced_pusd":%d,"pusd_overflow":0,"nonfinite_hours":0,"null_pusd_hours":0,"model_calls":2,"unpriced":0,"published_at":"2026-12-26 02:00:00"}`+"\n",
				issue, fmt.Sprintf("%s-session-%d", issue, s.version.Load()), ms, ms, tool, ms, starts, pusd)
		}
	case strings.Contains(sql, telemetry.ExperimentMergeFactsRead):
		s.merges.Add(1)
		s.mergePause.Swap(nil).wait(r.Context())
	case strings.Contains(sql, telemetry.ExperimentGradeFactsRead):
		s.grades.Add(1)
		s.gradePause.Swap(nil).wait(r.Context())
	default:
		http.Error(w, "unexpected experiment read", http.StatusBadRequest)
	}
}

type cacheMount struct {
	handler  http.Handler
	database *store.Store
	served   *api.ServerForTest
	options  testserver.TestServerOptions
	stop     context.CancelFunc
	store    *cacheStore
	issue    string
}

func mountResultCache(t *testing.T, settings api.ExperimentSettings) cacheMount {
	t.Helper()
	fixture := &cacheStore{}
	fixture.version.Store(1)
	endpoint := httptest.NewServer(fixture)
	t.Cleanup(endpoint.Close)
	ctx, stop := context.WithCancel(t.Context())
	options := testserver.TestServerOptions{
		Lifetime:    ctx,
		Telemetry:   telemetry.NewReader(telemetry.Config{URL: endpoint.URL, Read: telemetry.Login{User: "fixture-reader"}}),
		Experiments: settings,
		Clock: clocktest.WithNow(clock.Real(), func() time.Time {
			return time.Date(2026, 12, 27, 1, 0, 0, 123456789, time.UTC)
		}),
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	t.Cleanup(stop)
	apitest.SeedLegionProjects(t, handler, "SBX")
	issue := createCacheExperimentIssue(t, handler, "Experiment result cache first issue", cacheExperimentLabel)
	return cacheMount{handler: handler, database: database, served: served, options: options, stop: stop, store: fixture, issue: issue}
}

func (m cacheMount) refresh(t *testing.T, want bool) {
	t.Helper()
	if got := api.ServerRefreshExperimentResultsForTest(m.served, t.Context()); got != want {
		t.Fatalf("refresh published results = %v, want %v", got, want)
	}
}

func (m cacheMount) seedMeasurements() {
	through := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	api.ServerDepsForTest(m.served).ExperimentMembership = core.ExperimentMembershipCoverage{
		Memberships: through, Experiment: through,
	}
	m.store.measured.Store(true)
}

type cacheTool struct {
	Class  string
	MS     uint64
	Starts uint64
}

type cacheFigures struct {
	Issues   struct{ Keys []string }
	Sessions []struct {
		ID string `json:"session_id"`
	}
	Total struct {
		Sessions        *int
		SessionsUnknown *string `json:"sessions_unknown"`
		Hours           *uint64
		HoursUnknown    *string `json:"hours_unknown"`
		OpenMS          *uint64 `json:"open_ms"`
		OpenMSUnknown   *string `json:"open_ms_unknown"`
		Parts           struct{ Work *uint64 }
	}
	Cost struct {
		USD          *float64
		USDUnknown   *string `json:"usd_unknown"`
		ModelCalls   *uint64 `json:"model_calls"`
		Unpriced     *uint64
		Uncosted     *int
		CallsUnknown *string `json:"calls_unknown"`
	}
	Others struct {
		Hosts           []string
		Sessions        *int
		SessionsUnknown *string `json:"sessions_unknown"`
		USD             *float64
		USDUnknown      *string `json:"usd_unknown"`
		Tools           []cacheTool
		ToolsUnknown    *string `json:"tools_unknown"`
	}
	Sources struct{ Sessions struct{ Reason *string } }
	Notes   []string
}

func cacheItem(t *testing.T, handler http.Handler, from, status string) (*httptest.ResponseRecorder, cacheFigures) {
	t.Helper()
	return cacheItemFor(t, handler, "alice", from, status)
}

func cacheItemFor(t *testing.T, handler http.Handler, login, from, status string) (*httptest.ResponseRecorder, cacheFigures) {
	t.Helper()
	return cacheItemAt(t, handler, login, cacheExperimentTarget(from), status)
}

func cacheItemAt(t *testing.T, handler http.Handler, login, target, status string) (*httptest.ResponseRecorder, cacheFigures) {
	t.Helper()
	res := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
	apitest.WantStatus(t, "read the experiment item", res, http.StatusOK)
	if got := res.Header().Get("Dispatch-Experiment-Cache"); got != status {
		t.Fatalf("cache status = %q, want %q", got, status)
	}
	if got := res.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("cache control = %q, want no-store", got)
	}
	for _, name := range []string{"Dispatch-Experiment-Generation", "Dispatch-Experiment-Cutoff"} {
		if got := res.Header().Get(name); (got != "") != (status == "hit") {
			t.Fatalf("response status %s has %s = %q", status, name, got)
		}
	}
	return res, apitest.DecodeBody[cacheFigures](t, res)
}

func compareCacheSession(t *testing.T, figures cacheFigures, issue, session string) {
	t.Helper()
	if !slices.Equal(figures.Issues.Keys, []string{issue}) || len(figures.Sessions) != 1 || figures.Sessions[0].ID != session {
		t.Fatalf("got issue keys %v and sessions %+v, want %s and %s", figures.Issues.Keys, figures.Sessions, issue, session)
	}
}

func assertCacheWithheld(t *testing.T, handler http.Handler) {
	t.Helper()
	_, figures := cacheItem(t, handler, cacheStart, "withheld")
	wantCacheWithheldFigures(t, figures)
}

func wantCacheWithheldFigures(t *testing.T, figures cacheFigures) {
	t.Helper()
	if len(figures.Sessions) != 0 || figures.Total.Sessions != nil || figures.Total.SessionsUnknown == nil ||
		*figures.Total.SessionsUnknown != cacheRefusal || figures.Sources.Sessions.Reason == nil ||
		*figures.Sources.Sessions.Reason != cacheRefusal || !slices.Contains(figures.Notes, cacheRefusal) {
		t.Fatalf("withheld figures = %+v, want no affected values and %q", figures, cacheRefusal)
	}
	if total := figures.Total; total.Hours != nil || total.OpenMS != nil || total.Parts.Work != nil ||
		total.HoursUnknown == nil || *total.HoursUnknown != cacheRefusal ||
		total.OpenMSUnknown == nil || *total.OpenMSUnknown != cacheRefusal {
		t.Fatalf("withheld totals = %+v, want unknown hours and time with %q", total, cacheRefusal)
	}
	if cost := figures.Cost; cost.USD != nil || cost.ModelCalls != nil || cost.Unpriced != nil || cost.Uncosted != nil ||
		cost.USDUnknown == nil || *cost.USDUnknown != cacheRefusal || cost.CallsUnknown == nil || *cost.CallsUnknown != cacheRefusal {
		t.Fatalf("withheld cost = %+v, want unknown cost and counts with %q", cost, cacheRefusal)
	}
}

func wantMeasuredPrimary(t *testing.T, figures cacheFigures, issue string) {
	t.Helper()
	compareCacheSession(t, figures, issue, issue+"-session-1")
	if total := figures.Total; total.Sessions == nil || *total.Sessions != 1 || total.Hours == nil || *total.Hours != 1 ||
		total.OpenMS == nil || *total.OpenMS != 600 || total.Parts.Work == nil || *total.Parts.Work != 600 ||
		total.SessionsUnknown != nil || total.HoursUnknown != nil || total.OpenMSUnknown != nil {
		t.Fatalf("primary totals = %+v, want one session, one hour, and 600 ms of open and work time", total)
	}
	if cost := figures.Cost; cost.USD == nil || *cost.USD != 1.25 || cost.ModelCalls == nil || *cost.ModelCalls != 2 ||
		cost.Unpriced == nil || *cost.Unpriced != 0 || cost.Uncosted == nil || *cost.Uncosted != 0 ||
		cost.USDUnknown != nil || cost.CallsUnknown != nil {
		t.Fatalf("primary cost = %+v, want $1.25 for two model calls with zero unpriced calls or uncosted sessions", cost)
	}
}

func TestExperimentResultCachePublishesThePrimaryWindowOnly(t *testing.T) {
	t.Parallel()
	m := mountResultCache(t, api.ExperimentSettings{ResultCachePublicOnly: true})
	_, live := cacheItem(t, m.handler, cacheStart, "live")
	compareCacheSession(t, live, m.issue, m.issue+"-session-1")
	m.refresh(t, true)
	bounds, merges, grades := m.store.bounds.Load(), m.store.merges.Load(), m.store.grades.Load()
	m.store.version.Store(2)
	hitResponse, hit := cacheItem(t, m.handler, "2026-12-25T19:00:00.000000001-05:00", "hit")
	compareCacheSession(t, hit, m.issue, m.issue+"-session-1")
	if got := hitResponse.Header().Get("Dispatch-Experiment-Generation"); got != "1" {
		t.Errorf("first cache generation = %q, want 1", got)
	}
	if got := hitResponse.Header().Get("Dispatch-Experiment-Cutoff"); got != "2026-12-27T01:00:00.123456789Z" {
		t.Errorf("cache cutoff = %q, want the exact Dispatch clock reading", got)
	}
	if m.store.bounds.Load() != bounds || m.store.merges.Load() <= merges || m.store.grades.Load() <= grades {
		t.Fatalf("hit Store reads: initial bounds/merge/grade %d/%d/%d, now %d/%d/%d; want only independent reads to advance",
			bounds, merges, grades, m.store.bounds.Load(), m.store.merges.Load(), m.store.grades.Load())
	}
	_, adjacent := cacheItem(t, m.handler, "2026-12-26T00:00:00.000000002Z", "live")
	compareCacheSession(t, adjacent, m.issue, m.issue+"-session-2")
	bob := apitest.DispatchRequest(t, m.handler, http.MethodGet, cacheExperimentTarget(cacheStart), nil, "bob")
	apitest.WantStatus(t, "Bob reads the same project and window under his own identity", bob, http.StatusOK)
	if got := bob.Header().Get("Dispatch-Experiment-Cache"); got != "live" {
		t.Fatalf("a separate admitted caller got cache status %q, want live", got)
	}
	compareCacheSession(t, apitest.DecodeBody[cacheFigures](t, bob), m.issue, m.issue+"-session-2")
}

func TestExperimentResultCacheRelabelDoesNotReuseTheOldRoster(t *testing.T) {
	t.Parallel()
	m := mountResultCache(t, api.ExperimentSettings{ResultCachePublicOnly: true})
	cacheItem(t, m.handler, cacheStart, "live")
	m.refresh(t, true)
	cacheItem(t, m.handler, cacheStart, "hit")
	newIssue := createCacheExperimentIssue(t, m.handler, "Experiment result cache second issue")
	setLabels := func(labelled, unlabelled string) {
		t.Helper()
		if _, err := m.database.Pool.Exec(t.Context(), `update issues set labels = case key when $1 then array[$3]::text[] else '{}'::text[] end where key in ($1, $2)`, labelled, unlabelled, cacheExperimentLabel); err != nil {
			t.Fatalf("move experiment label from %s to %s: %v", unlabelled, labelled, err)
		}
	}
	pause := &cacheReadPause{started: make(chan struct{}), resume: make(chan struct{})}
	m.store.pause.Store(pause)
	finished := make(chan bool, 1)
	go func() { finished <- api.ServerRefreshExperimentResultsForTest(m.served, t.Context()) }()
	testwait.Receive(t, "the first roster entered the Store", pause.started)
	setLabels(newIssue, m.issue)
	m.store.version.Store(2)
	_, changed := cacheItem(t, m.handler, cacheStart, "live")
	compareCacheSession(t, changed, newIssue, newIssue+"-session-2")
	setLabels(m.issue, newIssue)
	_, restored := cacheItem(t, m.handler, cacheStart, "live")
	compareCacheSession(t, restored, m.issue, m.issue+"-session-2")
	close(pause.resume)
	if testwait.Receive(t, "the first roster's refresh ended", finished) {
		t.Fatal("a refresh for the first roster published after the item was replaced")
	}
	cacheItem(t, m.handler, cacheStart, "live")
}

func TestExperimentResultCacheDiscardedGenerationCannotRepublish(t *testing.T) {
	t.Parallel()
	m := mountResultCache(t, api.ExperimentSettings{ResultCachePublicOnly: true})
	cacheItem(t, m.handler, cacheStart, "live")
	m.refresh(t, true)
	cacheItem(t, m.handler, cacheStart, "hit")
	pause := &cacheReadPause{started: make(chan struct{}), resume: make(chan struct{})}
	m.store.pause.Store(pause)
	finished := make(chan bool, 1)
	go func() { finished <- api.ServerRefreshExperimentResultsForTest(m.served, t.Context()) }()
	testwait.Receive(t, "background read entered the Store", pause.started)
	api.ServerSocketAccessForTest(m.served).Invalidate()
	m.store.version.Store(2)
	_, live := cacheItem(t, m.handler, cacheStart, "live")
	compareCacheSession(t, live, m.issue, m.issue+"-session-2")
	close(pause.resume)
	if testwait.Receive(t, "invalidated background read ended", finished) {
		t.Fatal("old generation published after access invalidation")
	}
	cacheItem(t, m.handler, cacheStart, "live")
	m.refresh(t, true)
	res, _ := cacheItem(t, m.handler, cacheStart, "hit")
	if got := res.Header().Get("Dispatch-Experiment-Generation"); got != "2" {
		t.Errorf("generation after discarding an in-flight refresh = %q, want 2", got)
	}
}

func TestExperimentResultCacheStopsAndRestartsEmpty(t *testing.T) {
	t.Parallel()
	m := mountResultCache(t, api.ExperimentSettings{ResultCachePublicOnly: true})
	cacheItem(t, m.handler, cacheStart, "live")
	m.refresh(t, true)
	cacheItem(t, m.handler, cacheStart, "hit")
	m.stop()
	assertCacheWithheld(t, m.handler)
	m.refresh(t, false)
	options := m.options
	options.Store, options.Lifetime = m.database, t.Context()
	restarted, _, _, _ := testserver.NewRegisteredTestServer(t, options)
	m.store.version.Store(2)
	_, fresh := cacheItem(t, restarted, cacheStart, "live")
	compareCacheSession(t, fresh, m.issue, m.issue+"-session-2")
}

func TestExperimentResultCacheWithholdsDuringPrivacyPreparation(t *testing.T) {
	t.Parallel()
	for _, project := range []string{"SBX", "HID"} {
		t.Run(project, func(t *testing.T) {
			m := mountResultCache(t, api.ExperimentSettings{ResultCachePublicOnly: true})
			if project != "SBX" {
				apitest.SeedLegionProjects(t, m.handler, project)
			}
			cacheItem(t, m.handler, cacheStart, "live")
			m.refresh(t, true)
			cacheItem(t, m.handler, cacheStart, "hit")
			prepareCacheProjectPrivacy(t, m, project)
			assertCacheWithheld(t, m.handler)
			m.refresh(t, false)
		})
	}
}

func prepareCacheProjectPrivacy(t *testing.T, m cacheMount, project string) {
	t.Helper()
	changed, err := m.database.Pool.Exec(t.Context(), `
		insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		values ($1, 1, 'preparing', 'alice@example.com', now())`, project)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("prepare privacy for %s: affected %d rows, error %v", project, changed.RowsAffected(), err)
	}
}

type cacheAccessProvider struct {
	mu           sync.Mutex
	signal       core.ExperimentAccessSignal
	fillProof    *core.ExperimentAccessSignal
	currentPause atomic.Pointer[cacheReadPause]
	pauseAfter   atomic.Int32
	wantScope    *telemetry.Scope
	currentCalls atomic.Int32
	fillCalls    atomic.Int32
}

func (p *cacheAccessProvider) checkScope(scope telemetry.Scope) error {
	if want := p.wantScope; want != nil && (scope.Project != want.Project || !slices.Equal(scope.Visible, want.Visible)) {
		return fmt.Errorf("Store proof scope = %+v, want %+v", scope, *want)
	}
	return nil
}

func (p *cacheAccessProvider) Fill(ctx context.Context, scope telemetry.Scope, read func(context.Context) error) (core.ExperimentAccessSignal, error) {
	if err := p.checkScope(scope); err != nil {
		return core.ExperimentAccessSignal{}, err
	}
	p.fillCalls.Add(1)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := read(ctx); err != nil {
		return core.ExperimentAccessSignal{}, err
	}
	if p.fillProof != nil {
		return *p.fillProof, nil
	}
	return p.signal, nil
}

func (p *cacheAccessProvider) Current(ctx context.Context, scope telemetry.Scope) (core.ExperimentAccessSignal, error) {
	if err := p.checkScope(scope); err != nil {
		return core.ExperimentAccessSignal{}, err
	}
	p.currentCalls.Add(1)
	if p.pauseAfter.Add(-1) == 0 && !p.currentPause.Swap(nil).wait(ctx) {
		return core.ExperimentAccessSignal{}, ctx.Err()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.signal, nil
}

func TestExperimentResultCacheConfiguredAccessRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		current core.ExperimentAccessSignal
	}{
		{"missing", core.ExperimentAccessSignal{}},
		{"incomplete", core.ExperimentAccessSignal{Copy: "fixture-copy", Epoch: 5, DependencyRevision: "fixture-ties"}},
		{"missing-copy", core.ExperimentAccessSignal{Epoch: 5, DependencyRevision: "fixture-ties", Complete: true}},
		{"missing-epoch", core.ExperimentAccessSignal{Copy: "fixture-copy", DependencyRevision: "fixture-ties", Complete: true}},
		{"changed-copy", core.ExperimentAccessSignal{Copy: "different-copy", Epoch: 5, DependencyRevision: "fixture-ties", Complete: true}},
		{"changed-epoch", core.ExperimentAccessSignal{Copy: "fixture-copy", Epoch: 6, DependencyRevision: "fixture-ties", Complete: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			valid := core.ExperimentAccessSignal{Copy: "fixture-copy", Epoch: 5, DependencyRevision: "fixture-ties", Complete: true}
			provider := &cacheAccessProvider{signal: valid}
			m := mountResultCache(t, api.ExperimentSettings{ResultCacheAccess: provider})
			m.seedMeasurements()
			_, live := cacheItemAt(t, m.handler, "alice", cacheMeasuredTarget, "live")
			compareCacheSession(t, live, m.issue, m.issue+"-session-1")
			m.refresh(t, true)
			_, hit := cacheItemAt(t, m.handler, "alice", cacheMeasuredTarget, "hit")
			wantMeasuredPrimary(t, hit, m.issue)
			provider.mu.Lock()
			provider.signal = tc.current
			provider.mu.Unlock()
			_, withheld := cacheItemAt(t, m.handler, "alice", cacheMeasuredTarget, "withheld")
			wantCacheWithheldFigures(t, withheld)
			provider.mu.Lock()
			if tc.current.Complete && tc.current.Copy != "" && tc.current.Epoch != 0 {
				valid = tc.current
			}
			provider.signal = valid
			provider.mu.Unlock()
			m.store.version.Store(2)
			_, next := cacheItemAt(t, m.handler, "alice", cacheMeasuredTarget, "live")
			compareCacheSession(t, next, m.issue, m.issue+"-session-2")
		})
	}
}

func TestExperimentResultCacheConfiguredFillNeedsTheCurrentCopyAndEpoch(t *testing.T) {
	t.Parallel()
	valid := core.ExperimentAccessSignal{Copy: "fixture-copy", Epoch: 5, DependencyRevision: "fixture-ties", Complete: true}
	provider := &cacheAccessProvider{
		signal:    valid,
		fillProof: &core.ExperimentAccessSignal{Copy: "other-copy", Epoch: 5, DependencyRevision: "fixture-ties", Complete: true},
		wantScope: &telemetry.Scope{Project: "SBX", Visible: []string{"SBX"}},
	}
	for _, scope := range []telemetry.Scope{
		{Project: "SBX", Visible: []string{"HID", "SBX"}},
		{Project: "SBX"},
		{},
	} {
		if _, err := provider.Current(t.Context(), scope); err == nil {
			t.Fatalf("Current accepted the planted scope %+v", scope)
		}
		if _, err := provider.Fill(t.Context(), scope, func(context.Context) error {
			t.Errorf("Fill ran its Store read under the planted scope %+v", scope)
			return nil
		}); err == nil {
			t.Fatalf("Fill accepted the planted scope %+v", scope)
		}
	}
	m := mountResultCache(t, api.ExperimentSettings{ResultCacheAccess: provider})
	apitest.SeedLegionProjects(t, m.handler, "HID")
	grant, _ := restrictedCacheReader(t, m)
	grant()
	hidden := apitest.DispatchRequest(t, m.handler, http.MethodGet, "/api/v2/projects/HID/activity/experiments", nil, "bob")
	wantCacheRefusal(t, hidden, http.StatusNotFound, "PROJECT_NOT_FOUND")
	_, withheld := cacheItemFor(t, m.handler, "bob", cacheStart, "withheld")
	wantCacheWithheldFigures(t, withheld)
	m.refresh(t, false)
	provider.mu.Lock()
	provider.fillProof = nil
	provider.mu.Unlock()
	requireProofCalls := func(step string, run func()) {
		t.Helper()
		current, fill := provider.currentCalls.Load(), provider.fillCalls.Load()
		run()
		if calledCurrent, calledFill := provider.currentCalls.Load()-current, provider.fillCalls.Load()-fill; calledCurrent < 1 || calledFill < 1 {
			t.Fatalf("%s called Current %d and Fill %d times with Bob's scope, want both", step, calledCurrent, calledFill)
		}
	}
	requireProofCalls("Bob's live request", func() {
		_, figures := cacheItemFor(t, m.handler, "bob", cacheStart, "live")
		compareCacheSession(t, figures, m.issue, m.issue+"-session-1")
	})
	requireProofCalls("ordinary refresh", func() { m.refresh(t, true) })
	cacheItemFor(t, m.handler, "bob", cacheStart, "hit")
}

func TestExperimentResultCacheConfiguredOtherIssuesNeedTheirOwnProof(t *testing.T) {
	t.Parallel()
	valid := core.ExperimentAccessSignal{Copy: "fixture-copy", Epoch: 5, DependencyRevision: "fixture-ties", Complete: true}
	provider := &cacheAccessProvider{signal: valid}
	m := mountResultCache(t, api.ExperimentSettings{ResultCacheAccess: provider})
	m.seedMeasurements()
	createCacheExperimentIssue(t, m.handler, "Other issue on the experiment host")
	cacheItemAt(t, m.handler, "alice", cacheMeasuredTarget, "live")
	m.refresh(t, true)
	_, good := cacheItemAt(t, m.handler, "alice", cacheMeasuredTarget, "hit")
	wantMeasuredPrimary(t, good, m.issue)
	if other := good.Others; !slices.Equal(other.Hosts, []string{"fixture-host"}) ||
		other.Sessions == nil || *other.Sessions != 1 || other.USD == nil || *other.USD != 2.75 ||
		!slices.Equal(other.Tools, []cacheTool{{Class: "bash", MS: 300, Starts: 3}}) ||
		other.SessionsUnknown != nil || other.USDUnknown != nil || other.ToolsUnknown != nil {
		t.Fatalf("other-issue figures with proof = %+v, want one session on fixture-host, $2.75 and three bash starts over 300 ms", other)
	}
	provider.mu.Lock()
	provider.fillProof = &core.ExperimentAccessSignal{Copy: "fixture-copy", Epoch: 5, DependencyRevision: "changed-ties", Complete: true}
	provider.mu.Unlock()
	fills := provider.fillCalls.Load()
	_, unproved := cacheItemAt(t, m.handler, "alice", cacheMeasuredTarget, "hit")
	if provider.fillCalls.Load() <= fills {
		t.Fatal("the other-issue read did not reach Store Fill")
	}
	wantMeasuredPrimary(t, unproved, m.issue)
	if other := unproved.Others; !slices.Equal(other.Hosts, []string{"fixture-host"}) ||
		other.Sessions != nil || other.USD != nil || len(other.Tools) != 0 ||
		other.SessionsUnknown == nil || *other.SessionsUnknown != cacheRefusal ||
		other.USDUnknown == nil || *other.USDUnknown != cacheRefusal ||
		other.ToolsUnknown == nil || *other.ToolsUnknown != cacheRefusal {
		t.Fatalf("other-issue figures without proof = %+v, want the host with count, cost and tools withheld", other)
	}
}

func TestExperimentResultCacheChecksProjectAccessAfterIndependentReads(t *testing.T) {
	t.Parallel()
	const from = "2026-12-20T00:00:00.000000009Z"
	for _, caseName := range []string{"hit", "withheld", "during-grades"} {
		t.Run(caseName, func(t *testing.T) {
			p := &cacheAccessProvider{signal: core.ExperimentAccessSignal{Copy: "fixture-copy", Epoch: 5, DependencyRevision: "fixture-ties", Complete: true}}
			m := mountResultCache(t, api.ExperimentSettings{ResultCacheAccess: p})
			grant, revoke := restrictedCacheReader(t, m)
			grant()
			cacheItemFor(t, m.handler, "bob", from, "live")
			m.refresh(t, true)
			cacheItemFor(t, m.handler, "bob", from, "hit")
			if caseName == "withheld" {
				p.mu.Lock()
				p.signal = core.ExperimentAccessSignal{}
				p.mu.Unlock()
				cacheItemFor(t, m.handler, "bob", from, "withheld")
			}
			pause, release := newCacheReadPause(t)
			if caseName == "during-grades" {
				m.store.gradePause.Store(pause)
			} else {
				m.store.mergePause.Store(pause)
			}
			current, releaseCurrent := newCacheReadPause(t)
			p.currentPause.Store(current)
			p.pauseAfter.Store(1)
			target := cacheExperimentTarget(from)
			request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "bob")
			result := pendingExperimentCacheRequest(m.handler, request)
			testwait.Receive(t, "Bob's selected primary scope reached Store Current", current.started)
			releaseCurrent()
			testwait.Receive(t, "the independent Store read started", pause.started)
			statements := m.store.statements.Load()
			revoke()
			fresh := apitest.DispatchRequest(t, m.handler, http.MethodGet, target, nil, "bob")
			wantCacheRefusal(t, fresh, http.StatusNotFound, "PROJECT_NOT_FOUND")
			if got := m.store.statements.Load(); got != statements {
				t.Fatalf("the fresh denied request started %d Store statements", got-statements)
			}
			release()
			wantCacheRefusal(t, apitest.AwaitResponse(t, result), http.StatusNotFound, "PROJECT_NOT_FOUND")
			if got := m.store.statements.Load(); got != statements {
				t.Fatalf("the in-flight denied request started %d more Store statements", got-statements)
			}
			merges, grades := m.store.merges.Load(), m.store.grades.Load()
			owner := apitest.DispatchRequest(t, m.handler, http.MethodGet, target, nil, "alice")
			apitest.WantStatus(t, "the owner can still read the project", owner, http.StatusOK)
			// Alice's own key holds no published read, so she reads live, or withheld while the Store
			// proves nothing.
			ownerFigures, ownerCache := apitest.DecodeBody[cacheFigures](t, owner), owner.Header().Get("Dispatch-Experiment-Cache")
			if caseName == "withheld" {
				if ownerCache != "withheld" || !slices.Equal(ownerFigures.Issues.Keys, []string{m.issue}) {
					t.Fatalf("the owner's read = %q with issues %v, want withheld with %s", ownerCache, ownerFigures.Issues.Keys, m.issue)
				}
				wantCacheWithheldFigures(t, ownerFigures)
			} else {
				if ownerCache != "live" {
					t.Fatalf("the owner's read = %q, want live", ownerCache)
				}
				compareCacheSession(t, ownerFigures, m.issue, m.issue+"-session-1")
			}
			if m.store.merges.Load()-merges < 2 || m.store.grades.Load()-grades < 2 {
				t.Fatal("the authorized control did not reach later pieces of both independent Store reads")
			}
		})
	}
}

func TestExperimentResultCacheRegrantDoesNotReuseTheOldAuthority(t *testing.T) {
	t.Parallel()
	p := &cacheAccessProvider{signal: core.ExperimentAccessSignal{Copy: "fixture-copy", Epoch: 5, DependencyRevision: "fixture-ties", Complete: true}}
	m := mountResultCache(t, api.ExperimentSettings{ResultCacheAccess: p})
	grant, revoke := restrictedCacheReader(t, m)
	grant()
	cacheItemFor(t, m.handler, "bob", cacheStart, "live")
	m.refresh(t, true)
	cacheItemFor(t, m.handler, "bob", cacheStart, "hit")
	regrant := func() {
		t.Helper()
		revoke()
		grant()
	}
	regrant()
	m.store.version.Store(2)
	_, fresh := cacheItemFor(t, m.handler, "bob", cacheStart, "live")
	compareCacheSession(t, fresh, m.issue, m.issue+"-session-2")
	m.refresh(t, true)
	cacheItemFor(t, m.handler, "bob", cacheStart, "hit")

	pause, release := newCacheReadPause(t)
	p.currentPause.Store(pause)
	p.pauseAfter.Store(2)
	published := make(chan bool, 1)
	go func() { published <- api.ServerRefreshExperimentResultsForTest(m.served, t.Context()) }()
	testwait.Receive(t, "a completed fill reached its Store Current check", pause.started)
	regrant()
	release()
	if testwait.Receive(t, "refresh after the grant changed", published) {
		t.Error("refresh published under obsolete Dispatch access")
	}
	m.store.version.Store(3)
	_, latest := cacheItemFor(t, m.handler, "bob", cacheStart, "live")
	compareCacheSession(t, latest, m.issue, m.issue+"-session-3")
}

func restrictedCacheReader(t *testing.T, m cacheMount) (grant, revoke func()) {
	t.Helper()
	write := func(statement string) {
		t.Helper()
		changed, err := m.database.Pool.Exec(t.Context(), statement)
		if err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("change Bob's access: affected %d rows, error %v", changed.RowsAffected(), err)
		}
	}
	write(`update people set member_kind = 'restricted' where email = 'bob'`)
	fresh := apitest.DispatchRequest(t, m.handler, http.MethodGet, cacheExperimentTarget(cacheStart), nil, "bob")
	wantCacheRefusal(t, fresh, http.StatusNotFound, "PROJECT_NOT_FOUND")
	return func() {
			write(`insert into project_access (project_key, principal_kind, principal, added_by)
				values ('SBX', 'person', 'bob', '{"kind":"user","id":"alice"}')`)
		}, func() {
			write(`delete from project_access where project_key = 'SBX' and principal_kind = 'person' and principal = 'bob'`)
		}
}

func TestExperimentResultCacheChecksRosterAfterStoreCurrent(t *testing.T) {
	t.Parallel()
	p := &cacheAccessProvider{signal: core.ExperimentAccessSignal{Copy: "fixture-copy", Epoch: 5, DependencyRevision: "fixture-ties", Complete: true}}
	m := mountResultCache(t, api.ExperimentSettings{ResultCacheAccess: p})
	newIssue := createCacheExperimentIssue(t, m.handler, "Replacement roster during Store Current")
	cacheItem(t, m.handler, cacheStart, "live")
	m.refresh(t, true)
	cacheItem(t, m.handler, cacheStart, "hit")
	bounds := m.store.bounds.Load()

	pause, release := newCacheReadPause(t)
	p.currentPause.Store(pause)
	p.pauseAfter.Store(2)
	request := apitest.NewDispatchRequest(t, http.MethodGet, cacheExperimentTarget(cacheStart), nil, "alice")
	result := pendingExperimentCacheRequest(m.handler, request)
	testwait.Receive(t, "display check reached Store Current", pause.started)
	moveCacheLabel(t, m, newIssue)
	m.store.version.Store(2)
	release()
	fresh := apitest.AwaitResponse(t, result)
	apitest.WantStatus(t, "read the current authorized roster", fresh, http.StatusOK)
	if got := fresh.Header().Get("Dispatch-Experiment-Cache"); got != "live" {
		t.Fatalf("reply after Store Current = %q, want live", got)
	}
	compareCacheSession(t, apitest.DecodeBody[cacheFigures](t, fresh), newIssue, newIssue+"-session-2")
	if got := m.store.bounds.Load() - bounds; got != 1 {
		t.Fatalf("read %d fresh windows, want one", got)
	}
}

func TestExperimentResultCacheWithholdsChangedRosterOnALiveMiss(t *testing.T) {
	t.Parallel()
	m := mountResultCache(t, api.ExperimentSettings{ResultCachePublicOnly: true})
	newIssue := createCacheExperimentIssue(t, m.handler, "Replacement roster during a live miss")
	pause, release := newCacheReadPause(t)
	m.store.hoursPause.Store(pause)
	request := apitest.NewDispatchRequest(t, http.MethodGet, cacheExperimentTarget(cacheStart), nil, "alice")
	result := pendingExperimentCacheRequest(m.handler, request)
	testwait.Receive(t, "the live miss has read ties", pause.started)
	moveCacheLabel(t, m, newIssue)
	release()
	response := apitest.AwaitResponse(t, result)
	apitest.WantStatus(t, "withhold old sessions while the current label remains readable", response, http.StatusOK)
	figures := apitest.DecodeBody[cacheFigures](t, response)
	if got := response.Header().Get("Dispatch-Experiment-Cache"); got != "withheld" || !slices.Equal(figures.Issues.Keys, []string{newIssue}) ||
		len(figures.Sessions) != 0 || figures.Total.SessionsUnknown == nil || *figures.Total.SessionsUnknown != cacheRefusal {
		t.Fatalf("reply to changed live roster = %q %+v, want current issue keys and withheld figures", got, figures)
	}
}

func TestExperimentResultCachePersonalTokensStayLiveAndRequireCurrentValidity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		scope  string
		cached bool
	}{
		{name: "read", scope: "read", cached: true},
		{name: "person", scope: "person", cached: true},
		{name: "ordinary-read", scope: "read"},
		{name: "ordinary-person", scope: "person"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mountResultCache(t, api.ExperimentSettings{ResultCachePublicOnly: tc.cached})
			token := apitest.MintPersonalToken(t, m.handler, "alice", "fixture experiment reader", []string{tc.scope})
			read := func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, m.handler, http.MethodGet, cacheExperimentTarget(cacheStart), nil, token.Token)
			}
			first := read()
			apitest.WantStatus(t, "personal token reads synchronously", first, http.StatusOK)
			if got := first.Header().Get("Dispatch-Experiment-Cache"); got != "live" {
				t.Fatalf("personal token cache status = %q, want live", got)
			}
			compareCacheSession(t, apitest.DecodeBody[cacheFigures](t, first), m.issue, m.issue+"-session-1")
			if api.ServerRefreshExperimentResultsForTest(m.served, t.Context()) {
				t.Error("personal token queued work for background refresh")
			}
			refused := apitest.DispatchRequest(t, m.handler, http.MethodDelete, "/api/v1/me/agent-tokens/"+token.ID, nil, "bob")
			apitest.WantStatus(t, "Bob cannot revoke Alice's token", refused, http.StatusNotFound)
			apitest.WantStatus(t, "Alice's token still works", read(), http.StatusOK)

			var merge *cacheReadPause
			var releaseMerge func()
			if tc.cached {
				merge, releaseMerge = newCacheReadPause(t)
				m.store.mergePause.Store(merge)
			}
			hours, releaseHours := newCacheReadPause(t)
			m.store.hoursPause.Store(hours)
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, cacheExperimentTarget(cacheStart), nil)
			request.Header.Set("Authorization", "Bearer "+token.Token)
			result := pendingExperimentCacheRequest(m.handler, request)
			testwait.Receive(t, "Alice's token reached the primary hours read after authorized ties", hours.started)
			release := releaseHours
			if merge != nil {
				releaseHours()
				testwait.Receive(t, "independent merge read started", merge.started)
				release = releaseMerge
			}
			revoked := apitest.DispatchRequest(t, m.handler, http.MethodDelete, "/api/v1/me/agent-tokens/"+token.ID, nil, "alice")
			apitest.WantStatus(t, "Alice revokes her token", revoked, http.StatusNoContent)
			wantCacheRefusal(t, read(), http.StatusUnauthorized, "TOKEN_REVOKED")
			release()
			wantCacheRefusal(t, apitest.AwaitResponse(t, result), http.StatusUnauthorized, "TOKEN_REVOKED")
			m.refresh(t, false)
			cacheItem(t, m.handler, cacheStart, "live")
		})
	}
}

func TestExperimentResultCacheWithholdsOtherIssuesWhenTheirRosterChanges(t *testing.T) {
	t.Parallel()
	p := &cacheAccessProvider{signal: core.ExperimentAccessSignal{Copy: "fixture-copy", Epoch: 5, DependencyRevision: "fixture-ties", Complete: true}}
	m := mountResultCache(t, api.ExperimentSettings{ResultCacheAccess: p})
	through := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	api.ServerDepsForTest(m.served).ExperimentMembership = core.ExperimentMembershipCoverage{
		Memberships: through, Experiment: through,
	}
	createCacheExperimentIssue(t, m.handler, "First other issue on the experiment host")
	cacheItem(t, m.handler, cacheStart, "live")
	m.refresh(t, true)
	_, first := cacheItem(t, m.handler, cacheStart, "hit")
	if first.Others.Sessions == nil || *first.Others.Sessions != 1 {
		t.Fatalf("other issues before the new issue = %+v, want one session", first.Others)
	}
	pause, release := newCacheReadPause(t)
	m.store.hoursPause.Store(pause)
	request := apitest.NewDispatchRequest(t, http.MethodGet, cacheExperimentTarget(cacheStart), nil, "alice")
	result := pendingExperimentCacheRequest(m.handler, request)
	testwait.Receive(t, "other-issue queries have read their initial ties", pause.started)
	createCacheExperimentIssue(t, m.handler, "Second other issue on the experiment host")
	release()
	response := apitest.AwaitResponse(t, result)
	apitest.WantStatus(t, "the primary hit survives the changed other-issue roster", response, http.StatusOK)
	figures := apitest.DecodeBody[cacheFigures](t, response)
	compareCacheSession(t, figures, m.issue, m.issue+"-session-1")
	if got := response.Header().Get("Dispatch-Experiment-Cache"); got != "hit" ||
		!slices.Equal(figures.Others.Hosts, []string{"fixture-host"}) || figures.Others.Sessions != nil ||
		figures.Others.SessionsUnknown == nil || *figures.Others.SessionsUnknown != cacheRefusal {
		t.Fatalf("reply with an outdated other-issue roster = %q %+v, want the known host and the generic reason", got, figures.Others)
	}
	_, latest := cacheItem(t, m.handler, cacheStart, "hit")
	if latest.Others.Sessions == nil || *latest.Others.Sessions != 2 {
		t.Fatalf("other issues after the new issue = %+v, want two sessions", latest.Others)
	}
}

func TestExperimentResultCacheRemembersTheEpochOfAMismatchedFill(t *testing.T) {
	t.Parallel()
	valid := core.ExperimentAccessSignal{Copy: "fixture-copy", Epoch: 5, DependencyRevision: "fixture-ties", Complete: true}
	p := &cacheAccessProvider{signal: valid}
	m := mountResultCache(t, api.ExperimentSettings{ResultCacheAccess: p})
	cacheItem(t, m.handler, cacheStart, "live")
	m.refresh(t, true)
	cacheItem(t, m.handler, cacheStart, "hit")
	p.mu.Lock()
	p.fillProof = &core.ExperimentAccessSignal{Copy: "fixture-copy", Epoch: 7, DependencyRevision: "fixture-ties", Complete: true}
	p.mu.Unlock()
	m.refresh(t, false)
	p.mu.Lock()
	p.signal = core.ExperimentAccessSignal{Copy: "fixture-copy", Epoch: 6, DependencyRevision: "fixture-ties", Complete: true}
	p.fillProof = nil
	p.mu.Unlock()
	assertCacheWithheld(t, m.handler)
	assertCacheWithheld(t, m.handler)
	p.mu.Lock()
	p.signal = core.ExperimentAccessSignal{Copy: "fixture-copy", Epoch: 7, DependencyRevision: "fixture-ties", Complete: true}
	p.mu.Unlock()
	assertCacheWithheld(t, m.handler)
}

func moveCacheLabel(t *testing.T, m cacheMount, newIssue string) {
	t.Helper()
	if _, err := m.database.Pool.Exec(t.Context(), `update issues set labels = case key when $1 then array[$3]::text[] else '{}'::text[] end where key in ($1, $2)`,
		newIssue, m.issue, cacheExperimentLabel); err != nil {
		t.Fatal(err)
	}
}

func pendingExperimentCacheRequest(handler http.Handler, request *http.Request) <-chan *httptest.ResponseRecorder {
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		result <- response
	}()
	return result
}

func wantCacheRefusal(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	apitest.WantStatus(t, "refuse the experiment request", response, status)
	if got := apitest.ResponseCode(t, response); got != code || strings.Contains(response.Body.String(), `"delivered"`) {
		t.Fatalf("reply = %s, want %s without experiment figures", response.Body.String(), code)
	}
	switch code {
	case "PROJECT_NOT_FOUND":
		if response.Body.String() != experimentProjectRefusal {
			t.Fatal("the response differs from the ordinary project denial body")
		}
	case "TOKEN_REVOKED":
		wantCacheRefusalBody(t, response, cacheTokenRevoked)
	}
}

var cacheTokenRevoked = experimentRefusal("TOKEN_REVOKED", http.StatusUnauthorized, "agent token has been revoked")

// wantCacheRefusalBody compares a refusal's whole body, byte for byte.
func wantCacheRefusalBody(t *testing.T, response *httptest.ResponseRecorder, body string) {
	t.Helper()
	if got := response.Body.String(); got != body {
		t.Fatalf("refusal body = %q, want %q", got, body)
	}
}
