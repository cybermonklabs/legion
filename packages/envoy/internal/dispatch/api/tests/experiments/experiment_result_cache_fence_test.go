//go:build testhooks

package experiments_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestExperimentResultCacheRelabelAndRestoreWithoutAnIntermediateRead(t *testing.T) {
	t.Parallel()
	m := mountResultCache(t, api.ExperimentSettings{ResultCachePublicOnly: true})
	other := createCacheExperimentIssue(t, m.handler, "Another issue for an experiment label")
	cacheItem(t, m.handler, cacheStart, "live")
	m.refresh(t, true)
	_, original := cacheItem(t, m.handler, cacheStart, "hit")
	compareCacheSession(t, original, m.issue, m.issue+"-session-1")

	for _, labelled := range []string{other, m.issue} {
		changed, err := m.database.Pool.Exec(t.Context(), `
			update issues set labels = case key when $1 then array[$2]::text[] else '{}'::text[] end
			where key in ($3, $4)`, labelled, cacheExperimentLabel, m.issue, other)
		if err != nil || changed.RowsAffected() != 2 {
			t.Fatalf("move the label to %s: changed %d issues, error %v", labelled, changed.RowsAffected(), err)
		}
	}
	m.store.version.Store(2)
	_, live := cacheItem(t, m.handler, cacheStart, "live")
	compareCacheSession(t, live, m.issue, m.issue+"-session-2")
	m.refresh(t, true)
	_, renewed := cacheItem(t, m.handler, cacheStart, "hit")
	compareCacheSession(t, renewed, m.issue, m.issue+"-session-2")
}

type cacheProofReplies struct {
	cacheAccessProvider
	currentReply, fillReply atomic.Pointer[cacheReadPause]
	replied                 atomic.Bool
}

func (p *cacheProofReplies) Current(ctx context.Context, scope telemetry.Scope) (core.ExperimentAccessSignal, error) {
	proof, err := p.cacheAccessProvider.Current(ctx, scope)
	return p.releaseReply(ctx, p.currentReply.Swap(nil), proof, err)
}

func (p *cacheProofReplies) Fill(ctx context.Context, scope telemetry.Scope, read func(context.Context) error) (core.ExperimentAccessSignal, error) {
	proof, err := p.cacheAccessProvider.Fill(ctx, scope, read)
	return p.releaseReply(ctx, p.fillReply.Swap(nil), proof, err)
}

func (p *cacheProofReplies) releaseReply(ctx context.Context, pause *cacheReadPause, proof core.ExperimentAccessSignal, err error) (core.ExperimentAccessSignal, error) {
	if err != nil || pause == nil {
		return proof, err
	}
	if !pause.wait(ctx) || ctx.Err() != nil {
		return core.ExperimentAccessSignal{}, ctx.Err()
	}
	p.replied.Store(true)
	return proof, nil
}

func newCacheProofReplies() *cacheProofReplies {
	return &cacheProofReplies{cacheAccessProvider: cacheAccessProvider{signal: core.ExperimentAccessSignal{
		Copy: "copy-a", Epoch: 5, DependencyRevision: "fixture-ties", Complete: true,
	}}}
}

func mountSignedInResultCache(t *testing.T, provider core.ExperimentAccessProvider, tracer pgx.QueryTracer, login string) cacheMount {
	t.Helper()
	settings := api.ExperimentSettings{ResultCacheAccess: provider, ResultCachePublicOnly: provider == nil}
	m := mountResultCache(t, settings)
	m.stop()

	sessions := peoplestore.NewPgSessionStore(m.database.Pool)
	generation, err := sessions.EnsureSession(t.Context(), login)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, apitest.TestSigningKey, false))
	if err != nil {
		t.Fatal(err)
	}
	options := m.options
	options.Store, options.Lifetime, options.Tracer = m.database, t.Context(), tracer
	options.Identity = identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, options)
	m.served = served
	m.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("X-Dispatch-User")
		r.AddCookie(cookie)
		handler.ServeHTTP(w, r.WithContext(t.Context()))
	})
	return m
}

func TestExperimentResultCacheIgnoresSupersededProofReplies(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"ColdCurrent", "Current", "Fill"} {
		t.Run(phase, func(t *testing.T) {
			provider := newCacheProofReplies()
			m := mountSignedInResultCache(t, provider, nil, "alice")
			cold := phase == "ColdCurrent"
			if !cold {
				cacheItem(t, m.handler, cacheStart, "live")
				m.refresh(t, true)
				cacheItem(t, m.handler, cacheStart, "hit")
			}

			pause, release := newCacheReadPause(t)
			from := cacheStart
			if phase != "Fill" {
				provider.currentReply.Store(pause)
			} else {
				from = "2026-12-26T00:00:01Z"
				provider.fillReply.Store(pause)
			}
			request := apitest.NewDispatchRequest(t, http.MethodGet, cacheExperimentTarget(from), nil, "")
			old := pendingExperimentCacheRequest(m.handler, request)
			testwait.Receive(t, "the provider sampled epoch 5 and held its reply", pause.started)
			provider.mu.Lock()
			provider.signal.Epoch = 6
			provider.mu.Unlock()
			m.store.version.Store(2)
			if cold {
				_, first := cacheItem(t, m.handler, cacheStart, "live")
				compareCacheSession(t, first, m.issue, m.issue+"-session-2")
			} else {
				assertCacheWithheld(t, m.handler)
			}
			release()

			response := apitest.AwaitResponse(t, old)
			apitest.WantStatus(t, "refuse the superseded request", response, http.StatusOK)
			figures := experimentItemAs[cacheFigures](t, response)
			if got := cacheMarkerOf(t, response).state; got != "withheld" || len(figures.Sessions) != 0 {
				t.Fatalf("superseded reply = %q, sessions %+v, want withheld and empty", got, figures.Sessions)
			}
			if !provider.replied.Load() {
				t.Fatal("the held valid reply expired before reaching Dispatch")
			}
			_, live := cacheItem(t, m.handler, cacheStart, "live")
			compareCacheSession(t, live, m.issue, m.issue+"-session-2")
			m.refresh(t, true)
			_, hit := cacheItem(t, m.handler, cacheStart, "hit")
			compareCacheSession(t, hit, m.issue, m.issue+"-session-2")
		})
	}
}

type cacheRosterWait struct {
	after      atomic.Int32
	pause      atomic.Pointer[cacheReadPause]
	holdResult bool
	landed     atomic.Pointer[string]
}

type cacheRosterResultPause struct{}

func (w *cacheRosterWait) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "roster.keys, roster.versions, roster.other_keys, roster.other_versions") &&
		len(data.Args) > 1 && data.Args[1] == cacheExperimentLabel && w.after.Add(-1) == 0 {
		w.landed.Store(new(cacheRosterCaller()))
		pause := w.pause.Swap(nil)
		if w.holdResult {
			return context.WithValue(ctx, cacheRosterResultPause{}, pause)
		}
		pause.wait(ctx)
	}
	return ctx
}

func (*cacheRosterWait) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if pause, ok := ctx.Value(cacheRosterResultPause{}).(*cacheReadPause); ok {
		pause.wait(ctx)
	}
}

// cacheRosterCaller names the Dispatch function that asked for the roster read being traced: the
// one that called experimentCacheSelect.
func cacheRosterCaller() string {
	var pcs [64]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	selecting := false
	for {
		frame, more := frames.Next()
		name := frame.Function[strings.LastIndex(frame.Function, ".")+1:]
		if selecting && strings.Contains(frame.Function, "/internal/dispatch/api.") {
			return name
		}
		selecting = selecting || name == "experimentCacheSelect"
		if !more {
			return "no caller of experimentCacheSelect"
		}
	}
}

// requireLanded fails unless the counted pause held the roster read that want asked for, so a
// change in the order of the roster reads fails rather than pausing another read.
func (w *cacheRosterWait) requireLanded(t *testing.T, want string) {
	t.Helper()
	if landed := w.landed.Load(); landed == nil || *landed != want {
		got := "no roster read"
		if landed != nil {
			got = "the roster read of " + *landed
		}
		t.Fatalf("the counted pause held %s, want the roster read of %s", got, want)
	}
}

func TestExperimentResultCacheChecksStoreAfterFinalDispatchSelection(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"Response", "Refresh"} {
		t.Run(phase, func(t *testing.T) {
			provider := newCacheProofReplies()
			roster := new(cacheRosterWait)
			m := mountSignedInResultCache(t, provider, roster, "alice")
			cacheItem(t, m.handler, cacheStart, "live")
			m.refresh(t, true)
			cacheItem(t, m.handler, cacheStart, "hit")
			pause, release := newCacheReadPause(t)

			var finish func()
			// The final Dispatch selection before the final Store check.
			landing := "checkExperimentWindow"
			if phase == "Response" {
				roster.pause.Store(pause)
				roster.after.Store(3)
				request := apitest.NewDispatchRequest(t, http.MethodGet, cacheExperimentTarget(cacheStart), nil, "")
				result := pendingExperimentCacheRequest(m.handler, request)
				finish = func() {
					res := apitest.AwaitResponse(t, result)
					apitest.WantStatus(t, "read the project after Store withdrew proof", res, http.StatusOK)
					figures := experimentItemAs[cacheFigures](t, res)
					if got := cacheMarkerOf(t, res).state; got != "withheld" || len(figures.Sessions) != 0 {
						t.Fatalf("response after Store withdrew proof = %q, sessions %+v, want withheld and empty", got, figures.Sessions)
					}
				}
			} else {
				landing = "refreshExperimentResults"
				fill, releaseFill := newCacheReadPause(t)
				provider.fillReply.Store(fill)
				published := make(chan bool, 1)
				go func() { published <- api.ServerRefreshExperimentResultsForTest(m.served, t.Context()) }()
				testwait.Receive(t, "the refresh filled its only window", fill.started)
				roster.pause.Store(pause)
				roster.after.Store(1)
				releaseFill()
				finish = func() {
					if testwait.Receive(t, "the refresh result", published) {
						t.Fatal("refresh published a generation after Store withdrew proof")
					}
				}
			}

			testwait.Receive(t, "the final PostgreSQL roster read reached its pause", pause.started)
			roster.requireLanded(t, landing)
			provider.mu.Lock()
			provider.signal.Complete = false
			provider.mu.Unlock()
			release()
			finish()
		})
	}
}

func TestExperimentResultCacheChecksPrivacyAfterFinalDispatchSelection(t *testing.T) {
	t.Parallel()
	roster := new(cacheRosterWait)
	m := mountSignedInResultCache(t, nil, roster, "alice")
	cacheItem(t, m.handler, cacheStart, "live")
	m.refresh(t, true)
	cacheItem(t, m.handler, cacheStart, "hit")

	pause, release := newCacheReadPause(t)
	roster.pause.Store(pause)
	roster.after.Store(2)
	request := apitest.NewDispatchRequest(t, http.MethodGet, cacheExperimentTarget(cacheStart), nil, "")
	result := pendingExperimentCacheRequest(m.handler, request)
	testwait.Receive(t, "the final public-only PostgreSQL roster read reached its pause", pause.started)
	roster.requireLanded(t, "checkExperimentWindow")
	if _, err := m.database.Pool.Exec(t.Context(), `
		insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		values ('SBX', 1, 'preparing', 'alice@example.com', now())`); err != nil {
		t.Fatal(err)
	}
	release()

	response := apitest.AwaitResponse(t, result)
	apitest.WantStatus(t, "read the public project during privacy preparation", response, http.StatusOK)
	figures := experimentItemAs[cacheFigures](t, response)
	if got := cacheMarkerOf(t, response).state; got != "withheld" || len(figures.Sessions) != 0 {
		t.Fatalf("response during privacy preparation = %q, sessions %+v, want withheld and empty", got, figures.Sessions)
	}
	m.refresh(t, false)
}

func TestExperimentResultCacheRefreshChecksPrivacyAfterFinalDispatchSelection(t *testing.T) {
	t.Parallel()
	roster := new(cacheRosterWait)
	m := mountSignedInResultCache(t, nil, roster, "alice")
	cacheItem(t, m.handler, cacheStart, "live")
	m.refresh(t, true)
	cacheItem(t, m.handler, cacheStart, "hit")

	hours, releaseHours := newCacheReadPause(t)
	selection, releaseSelection := newCacheReadPause(t)
	m.store.hoursPause.Store(hours)
	published := make(chan bool, 1)
	go func() { published <- api.ServerRefreshExperimentResultsForTest(m.served, t.Context()) }()
	testwait.Receive(t, "the refresh reached its hours read", hours.started)
	roster.pause.Store(selection)
	roster.after.Store(1)
	releaseHours()

	testwait.Receive(t, "the refresh reached its final PostgreSQL roster read", selection.started)
	prepareCacheProjectPrivacy(t, m, "SBX")
	releaseSelection()
	if testwait.Receive(t, "the refresh result", published) {
		t.Fatal("refresh published a generation during privacy preparation")
	}
}

func TestExperimentResultCacheRefusesTokenExpiryDuringFinalCurrent(t *testing.T) {
	t.Parallel()
	provider := newCacheProofReplies()
	m := mountResultCache(t, api.ExperimentSettings{ResultCacheAccess: provider})
	m.stop()
	options := m.options
	options.Store, options.Lifetime = m.database, t.Context()
	var elapsed atomic.Int64
	options.Clock = clocktest.WithNow(m.options.Clock, func() time.Time {
		return m.options.Clock.Now().Add(time.Duration(elapsed.Load()))
	})
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, options)
	token := apitest.MintPersonalToken(t, handler, "alice", "token held across the final proof", []string{"read"})
	var expires time.Time
	if err := m.database.Pool.QueryRow(t.Context(), `
		update agent_read_tokens set expires_at = clock_timestamp() + interval '1 minute' where id = $1
		returning expires_at`, token.ID).Scan(&expires); err != nil {
		t.Fatalf("set the token's expiry: %v", err)
	}

	pause, release := newCacheReadPause(t)
	provider.currentPause.Store(pause)
	provider.pauseAfter.Store(3)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, cacheExperimentTarget(cacheStart), nil)
	request.Header.Set("Authorization", "Bearer "+token.Token)
	result := pendingExperimentCacheRequest(handler, request)
	testwait.Receive(t, "the token passed the final PostgreSQL selection and reached Store Current", pause.started)
	elapsed.Store(int64(2 * time.Minute))
	release()
	response := apitest.AwaitResponse(t, result)
	wantCacheRefusal(t, response, http.StatusUnauthorized, "TOKEN_EXPIRED")
	wantCacheRefusalBody(t, response, experimentRefusal("TOKEN_EXPIRED", http.StatusUnauthorized, "agent token expired at "+
		expires.Format(time.RFC3339Nano)+"; its owner mints a new one in Settings"))
}

func TestExperimentResultCacheRemembersProjectLossAfterRegrant(t *testing.T) {
	t.Parallel()
	roster := &cacheRosterWait{holdResult: true}
	m := mountSignedInResultCache(t, newCacheProofReplies(), roster, "bob")
	change := func(sql string) {
		t.Helper()
		n, err := m.database.Pool.Exec(t.Context(), sql)
		if err != nil || n.RowsAffected() != 1 {
			t.Fatalf("change Bob's access: affected %d rows, error %v", n.RowsAffected(), err)
		}
	}
	grant := `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('SBX', 'person', 'bob', '{"kind":"user","id":"alice"}')`
	change(`update people set member_kind = 'restricted' where email = 'bob'`)
	ungranted := apitest.DispatchRequest(t, m.handler, http.MethodGet, cacheExperimentTarget(cacheStart), nil, "")
	wantCacheRefusal(t, ungranted, http.StatusNotFound, "PROJECT_NOT_FOUND")
	change(grant)
	cacheItem(t, m.handler, cacheStart, "live")

	bounds, releaseBounds := newCacheReadPause(t)
	selected, releaseSelection := newCacheReadPause(t)
	m.store.pause.Store(bounds)
	request := apitest.NewDispatchRequest(t, http.MethodGet, cacheExperimentTarget(cacheStart), nil, "")
	result := pendingExperimentCacheRequest(m.handler, request)
	testwait.Receive(t, "the admitted request reached Store page bounds", bounds.started)
	change(`delete from project_access where project_key = 'SBX' and principal_kind = 'person' and principal = 'bob'`)
	roster.pause.Store(selected)
	roster.after.Store(1)
	releaseBounds()

	testwait.Receive(t, "the page selector read the revoked grant", selected.started)
	change(grant)
	releaseSelection()
	wantCacheRefusal(t, apitest.AwaitResponse(t, result), http.StatusNotFound, "PROJECT_NOT_FOUND")
	cacheItem(t, m.handler, cacheStart, "live")
}

func TestExperimentResultCacheWithholdsWhenTheAdmittedLabelLosesItsLastIssue(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"Live", "Hit"} {
		t.Run(phase, func(t *testing.T) {
			m := mountSignedInResultCache(t, nil, nil, "alice")
			if phase == "Hit" {
				cacheItem(t, m.handler, cacheStart, "live")
				m.refresh(t, true)
				cacheItem(t, m.handler, cacheStart, "hit")
			}

			pause, release := newCacheReadPause(t)
			m.store.mergePause.Store(pause)
			request := apitest.NewDispatchRequest(t, http.MethodGet, cacheExperimentTarget(cacheStart), nil, "")
			result := pendingExperimentCacheRequest(m.handler, request)
			testwait.Receive(t, "the admitted item reached its independent merge read", pause.started)
			bounds, grades := m.store.bounds.Load(), m.store.grades.Load()
			changed, err := m.database.Pool.Exec(t.Context(), `update issues set labels = '{}' where key = $1`, m.issue)
			if err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("remove the last experiment label: affected %d issues, error %v", changed.RowsAffected(), err)
			}
			release()

			response := apitest.AwaitResponse(t, result)
			apitest.WantStatus(t, "retain the admitted item while withholding affected figures", response, http.StatusOK)
			figures := experimentItemAs[cacheFigures](t, response)
			if got := cacheMarkerOf(t, response).state; got != "withheld" || len(figures.Issues.Keys) != 0 {
				t.Fatalf("reply after removing the last label = %q with keys %v, want withheld and no keys", got, figures.Issues.Keys)
			}
			wantCacheWithheldFigures(t, figures)
			if m.store.bounds.Load() != bounds || m.store.grades.Load() <= grades {
				t.Fatal("the admitted request must complete independent grade reads without reading another primary window")
			}
			m.refresh(t, false)
			fresh := apitest.DispatchRequest(t, m.handler, http.MethodGet, cacheExperimentTarget(cacheStart), nil, "")
			apitest.WantStatus(t, "read the label after its last issue lost it", fresh, http.StatusOK)
			if listed := apitest.DecodeBody[api.ExperimentLabelsReadForTest](t, fresh); len(listed.Items) != 0 || listed.Total == nil || *listed.Total != 0 {
				t.Fatalf("the label no issue carries answers %s, want no row and a total of 0", fresh.Body.String())
			}
		})
	}
}

func TestExperimentResultCacheRejectsAnOlderEpochAfterSwitchingCopies(t *testing.T) {
	t.Parallel()
	provider := &cacheAccessProvider{signal: core.ExperimentAccessSignal{Copy: "copy-a", Epoch: 6, DependencyRevision: "fixture-ties", Complete: true}}
	m := mountResultCache(t, api.ExperimentSettings{ResultCacheAccess: provider})
	setSignal := func(copy string, epoch uint64) {
		provider.mu.Lock()
		defer provider.mu.Unlock()
		provider.signal = core.ExperimentAccessSignal{Copy: copy, Epoch: epoch, DependencyRevision: "fixture-ties", Complete: true}
	}
	cacheItem(t, m.handler, cacheStart, "live")
	m.refresh(t, true)
	cacheItem(t, m.handler, cacheStart, "hit")
	setSignal("copy-b", 8)
	assertCacheWithheld(t, m.handler)
	cacheItem(t, m.handler, cacheStart, "live")
	m.refresh(t, true)
	cacheItem(t, m.handler, cacheStart, "hit")

	setSignal("copy-a", 5)
	assertCacheWithheld(t, m.handler)
	assertCacheWithheld(t, m.handler)
	m.refresh(t, false)
	setSignal("copy-a", 7)
	assertCacheWithheld(t, m.handler)
}

func TestExperimentResultCacheRestartsWithPrivacyPreparation(t *testing.T) {
	t.Parallel()
	m := mountResultCache(t, api.ExperimentSettings{ResultCachePublicOnly: true})
	apitest.SeedLegionProjects(t, m.handler, "HID")
	cacheItem(t, m.handler, cacheStart, "live")
	m.refresh(t, true)
	cacheItem(t, m.handler, cacheStart, "hit")
	m.stop()
	prepareCacheProjectPrivacy(t, m, "HID")

	options := m.options
	options.Store, options.Lifetime = m.database, t.Context()
	restarted, _, _, served := testserver.NewRegisteredTestServer(t, options)
	queries := m.store.bounds.Load()
	assertCacheWithheld(t, restarted)
	if api.ServerRefreshExperimentResultsForTest(served, t.Context()) {
		t.Fatal("the restarted preview published a cache generation during privacy preparation")
	}
	if got := m.store.bounds.Load(); got != queries {
		t.Fatalf("the restarted preview issued %d new primary reads during privacy preparation", got-queries)
	}
}

func TestExperimentResultCacheRequiresCurrentDependencyRevision(t *testing.T) {
	t.Parallel()
	initial := core.ExperimentAccessSignal{
		Copy: "fixture-copy", Epoch: 5, DependencyRevision: "fixture-ties", Complete: true,
	}
	provider := &cacheAccessProvider{signal: initial}
	m := mountResultCache(t, api.ExperimentSettings{ResultCacheAccess: provider})
	cacheItem(t, m.handler, cacheStart, "live")
	m.refresh(t, true)
	_, hit := cacheItem(t, m.handler, cacheStart, "hit")
	compareCacheSession(t, hit, m.issue, m.issue+"-session-1")

	provider.mu.Lock()
	provider.signal.DependencyRevision = ""
	provider.mu.Unlock()
	bounds := m.store.bounds.Load()
	calls := provider.currentCalls.Load()
	m.refresh(t, false)
	if provider.currentCalls.Load() <= calls {
		t.Fatal("the queued refresh did not ask Store for its current dependency revision")
	}
	assertCacheWithheld(t, m.handler)
	assertCacheWithheld(t, m.handler)
	if got := m.store.bounds.Load(); got != bounds {
		t.Fatalf("missing dependency proof allowed %d new primary reads", got-bounds)
	}

	m.store.version.Store(2)
	provider.mu.Lock()
	provider.signal.DependencyRevision = "corrected-ties"
	provider.mu.Unlock()
	assertCacheWithheld(t, m.handler)
	_, current := cacheItem(t, m.handler, cacheStart, "live")
	compareCacheSession(t, current, m.issue, m.issue+"-session-2")
	m.refresh(t, true)
	_, current = cacheItem(t, m.handler, cacheStart, "hit")
	compareCacheSession(t, current, m.issue, m.issue+"-session-2")
}
