//go:build testhooks

package issuestate_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestClaimRefusesAHolderTheLiveListDroppedButTheStoreStillHolds(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/registry/session-one":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session_id": "session-one", "title": "worker session-one",
			})
		case "/v1/sessions":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"session_id": "session-two", "title": "worker session-two"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	testcleanup.Add(t, listener.Close)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	key := testserver.ClaimIssueKey(t, handler, "todo")

	if response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": apitest.ClaimActorBody("session-one", "Implementer"),
	}); response.Code != http.StatusOK {
		t.Fatalf("the holder's claim: status=%d body=%s", response.Code, response.Body.String())
	}

	contested := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": apitest.ClaimActorBody("session-two", "Second agent"),
	})
	if contested.Code != http.StatusConflict {
		t.Fatalf("a takeover from a holder the list dropped: status=%d body=%s, want 409",
			contested.Code, contested.Body.String())
	}
	body := apitest.DecodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, contested)
	if body.Code != "ISSUE_CLAIMED" {
		t.Fatalf("code = %q, want ISSUE_CLAIMED: %s", body.Code, body.Error)
	}
	if !strings.Contains(body.Error, "worker session-one") {
		t.Fatalf("the refusal must name the live holder by the title its record carries: %q", body.Error)
	}
	if holder := currentHolder(t, handler, key); holder != "session-one" {
		t.Fatalf("the working session keeps its claim: holder = %q", holder)
	}
}

func TestClaimRefusesWhenTheHoldersSessionReadDoesNotAnswer(t *testing.T) {
	t.Parallel()
	var refusing atomic.Bool
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/registry/") {
			http.NotFound(w, r)
			return
		}
		if refusing.Load() {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"envoy: the message bus did not answer: no responders"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session_id": strings.TrimPrefix(r.URL.Path, "/v1/registry/"), "title": "worker",
		})
	}))
	testcleanup.Add(t, listener.Close)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	key := testserver.ClaimIssueKey(t, handler, "todo")

	if response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": apitest.ClaimActorBody("session-one", "Implementer"),
	}); response.Code != http.StatusOK {
		t.Fatalf("the holder's claim: status=%d body=%s", response.Code, response.Body.String())
	}

	refusing.Store(true)
	contested := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": apitest.ClaimActorBody("session-two", "Second agent"),
	})
	if contested.Code != http.StatusServiceUnavailable {
		t.Fatalf("a takeover while the holder's record cannot be read: status=%d body=%s, want 503",
			contested.Code, contested.Body.String())
	}
	if code := apitest.DecodeBody[struct {
		Code string `json:"code"`
	}](t, contested).Code; code != "ENVOY_UNAVAILABLE" {
		t.Fatalf("code = %q, want ENVOY_UNAVAILABLE: %s", code, contested.Body.String())
	}
	if holder := currentHolder(t, handler, key); holder != "session-one" {
		t.Fatalf("an unanswered read leaves the claim alone: holder = %q", holder)
	}
}

func unresponsiveHolder(holder *model.IssueClaim, state string, lastSeen time.Time) issuekit.JudgementForTest {
	return *issuekit.NewJudgementForTest(issuekit.JudgementFieldsForTest{Holder: holder, Live: *issuekit.NewHolderLivenessForTest(core.HolderLivenessFieldsForTest{Fetched: true, Holder: &envoy.Session{
		SessionID: holder.Actor.ID, Title: "worker " + holder.Actor.ID,
		State: state, LastSeen: lastSeen.UnixMilli(),
	}})})
}

func TestAClaimSurvivesItsHoldersSilenceForTheGrace(t *testing.T) {
	t.Parallel()
	lastSeen := time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC)
	holder := &model.IssueClaim{
		Actor: model.Actor{Kind: "session", ID: "ses-stalled"},
		At:    lastSeen.Add(-2 * time.Hour),
	}
	contender := model.Actor{Kind: "session", ID: "ses-two"}
	grace := contracts.IssueClaimUnresponsiveGrace
	for _, rule := range []struct {
		name string
		issuekit.PersonRuleForTest
	}{
		{name: "a claim", PersonRuleForTest: *issuekit.NewPersonRuleForTest(core.PersonRuleFieldsForTest{Forcible: true})},
		{name: "an agent's release", PersonRuleForTest: issuekit.PersonRuleForTest{}},
	} {
		for _, tc := range []struct {
			name    string
			state   string
			now     time.Time
			anew    bool
			blocked bool
		}{
			{name: "while the holder is live", state: envoy.StateLive, now: lastSeen.Add(time.Minute), blocked: true},
			{name: "while it is unresponsive", state: envoy.StateUnresponsive, now: lastSeen.Add(10 * time.Minute), blocked: true},
			{name: "at the last moment of the grace", state: envoy.StateUnresponsive, now: lastSeen.Add(grace), blocked: true},
			{name: "once the silence outlasts the grace", state: envoy.StateUnresponsive, now: lastSeen.Add(grace + time.Second)},
			{name: "once the holder is gone", state: envoy.StateGone, now: lastSeen.Add(2 * time.Hour)},
			{name: "once the holder was gone and then claimed it anew", state: envoy.StateGone, now: lastSeen.Add(2 * time.Hour), anew: true, blocked: true},
		} {
			judged := unresponsiveHolder(holder, tc.state, lastSeen)
			current := *holder
			if tc.anew {
				current.At = tc.now
			}
			blocked := issuekit.ClaimBlockedByForTest(&current, contender, rule.PersonRuleForTest, judged, tc.now)
			if (blocked != nil) != tc.blocked {
				t.Fatalf("%s %s: %v, want blocked=%v", rule.name, tc.name, blocked, tc.blocked)
			}
			if !tc.blocked || tc.state != envoy.StateUnresponsive {
				continue
			}
			text := blocked.Error()
			for _, want := range []string{
				"session ses-stalled (worker ses-stalled)",
				"is unresponsive since " + lastSeen.Format(time.RFC3339),
				"keeps the claim until " + lastSeen.Add(grace).Format(time.RFC3339),
			} {
				if !strings.Contains(text, want) {
					t.Errorf("%s %s: refusal %q, want it to carry %q", rule.name, tc.name, text, want)
				}
			}
			if strings.Contains(text, "is still running") {
				t.Errorf("%s %s: refusal %q claims the holder is running, which no read established",
					rule.name, tc.name, text)
			}
		}
	}
	human := model.Actor{Kind: "user", ID: "alice@example.com"}
	judged := unresponsiveHolder(holder, envoy.StateUnresponsive, lastSeen)
	for _, rule := range []issuekit.PersonRuleForTest{*issuekit.NewPersonRuleForTest(core.PersonRuleFieldsForTest{Override: true, Forcible: true}), *issuekit.NewPersonRuleForTest(core.PersonRuleFieldsForTest{Override: true})} {
		if blocked := issuekit.ClaimBlockedByForTest(holder, human, rule, judged, lastSeen.Add(time.Minute)); blocked != nil {
			t.Fatalf("a person over an unresponsive holder: %v, want it allowed", blocked)
		}
	}
}

func TestAnUndatedSilenceKeepsTheClaim(t *testing.T) {
	t.Parallel()
	holder := &model.IssueClaim{Actor: model.Actor{Kind: "session", ID: "ses-stalled"}, At: time.Now().UTC()}
	judged := *issuekit.NewJudgementForTest(issuekit.JudgementFieldsForTest{Holder: holder, Live: *issuekit.NewHolderLivenessForTest(core.HolderLivenessFieldsForTest{Fetched: true, Holder: &envoy.Session{
		SessionID: "ses-stalled", State: envoy.StateUnresponsive,
	}})})
	blocked := issuekit.ClaimBlockedByForTest(holder, model.Actor{Kind: "session", ID: "ses-two"}, *issuekit.NewPersonRuleForTest(core.PersonRuleFieldsForTest{Forcible: true}), judged, time.Now())
	if blocked == nil {
		t.Fatal("an unresponsive holder with no last_seen lost its claim; nothing established when it was last seen")
	}
	if !strings.Contains(blocked.Error(), "is unresponsive, not gone") {
		t.Fatalf("refusal %q does not name the state the listener did give", blocked.Error())
	}
	if strings.Contains(blocked.Error(), "since") || strings.Contains(blocked.Error(), "0001-01-01") {
		t.Fatalf("refusal %q dates a silence the listener did not date", blocked.Error())
	}
}

func TestTheRefusalAndTheIssueReadShareTheGracesBoundary(t *testing.T) {
	t.Parallel()
	lastSeen := time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC)
	holder := &model.IssueClaim{
		Actor: model.Actor{Kind: "session", ID: "ses-stalled"},
		At:    lastSeen.Add(-2 * time.Hour),
	}
	contender := model.Actor{Kind: "session", ID: "ses-two"}
	takeableAt := lastSeen.Add(contracts.IssueClaimUnresponsiveGrace)
	roster := core.BuildRouteRosterForTest([]envoy.Session{{
		SessionID: holder.Actor.ID, Title: "worker " + holder.Actor.ID,
		State: envoy.StateUnresponsive, LastSeen: lastSeen.UnixMilli(),
	}})
	for _, tc := range []struct {
		name    string
		now     time.Time
		blocked bool
	}{
		{name: "a millisecond before the grace runs out", now: takeableAt.Add(-time.Millisecond), blocked: true},
		{name: "exactly at the grace", now: takeableAt, blocked: true},
		{name: "a millisecond past it", now: takeableAt.Add(time.Millisecond)},
	} {
		judged := unresponsiveHolder(holder, envoy.StateUnresponsive, lastSeen)
		blocked := issuekit.ClaimBlockedByForTest(holder, contender, *issuekit.NewPersonRuleForTest(core.PersonRuleFieldsForTest{Forcible: true}), judged, tc.now)
		if (blocked != nil) != tc.blocked {
			t.Fatalf("%s: a take is refused with %v, want blocked=%v", tc.name, blocked, tc.blocked)
		}
		read := core.RouteRosterClaimLivenessForTest(roster, holder, tc.now)
		if read.HolderState == nil || *read.HolderState != envoy.StateUnresponsive {
			t.Fatalf("%s: holder_state = %v, want unresponsive", tc.name, read.HolderState)
		}
		if read.TakeableAt == nil || !read.TakeableAt.Equal(takeableAt) {
			t.Fatalf("%s: takeable_at = %v, want %s, the heartbeat plus the grace",
				tc.name, read.TakeableAt, takeableAt.Format(time.RFC3339Nano))
		}
		if free := tc.now.After(*read.TakeableAt); free == tc.blocked {
			t.Fatalf("%s: the page reads the claim free=%v while the write answered %v: one rule, two answers",
				tc.name, free, blocked)
		}
		if !tc.blocked {
			continue
		}
		if want := "keeps the claim until " + takeableAt.Format(time.RFC3339); !strings.Contains(blocked.Error(), want) {
			t.Fatalf("%s: refusal %q, want it to name %q, the instant the read names", tc.name, blocked.Error(), want)
		}
	}
}

type stalledListener struct {
	mu       sync.Mutex
	state    string
	lastSeen time.Time
}

func (l *stalledListener) Set(state string, lastSeen time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.state, l.lastSeen = state, lastSeen
}

func (l *stalledListener) row() map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	return map[string]any{
		"session_id": "session-one", "title": "worker session-one",
		"state": l.state, "last_seen": l.lastSeen.UnixMilli(),
	}
}

// unregistered is the session as Envoy's public interfaces know one that runs with no registration.
func (l *stalledListener) unregistered() *apitest.EnvoySessions {
	return &apitest.EnvoySessions{
		Found: func(sessionID string) (listenerwire.ResolvedSession, error) {
			if sessionID != "session-one" {
				return listenerwire.ResolvedSession{SessionID: sessionID, State: listenerwire.ResolvedUnknown}, nil
			}
			l.mu.Lock()
			defer l.mu.Unlock()
			return listenerwire.ResolvedSession{SessionID: sessionID, Title: "worker " + sessionID, State: l.state, LastSeen: l.lastSeen.UnixMilli()}, nil
		},
		Unregistered: func() []listenerwire.UnregisteredSession {
			l.mu.Lock()
			defer l.mu.Unlock()
			return []listenerwire.UnregisteredSession{{SessionID: "session-one", Title: "worker session-one", LastSeen: l.lastSeen.UnixMilli(), Roles: []string{}}}
		},
	}
}

func serveStalledSession(t *testing.T, lastSeen time.Time, direct bool) (http.Handler, *stalledListener) {
	t.Helper()
	stalled := &stalledListener{state: envoy.StateLive, lastSeen: lastSeen}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		row := stalled.row()
		asked := r.URL.Query().Get("include") == "unresponsive"
		live := row["state"] == envoy.StateLive
		switch {
		case r.URL.Path == "/v1/sessions":
			rows := []map[string]any{}
			if live || asked {
				rows = append(rows, row)
			}
			_ = json.NewEncoder(w).Encode(rows)
		case r.URL.Path == "/v1/registry/session-one" && (live || asked):
			_ = json.NewEncoder(w).Encode(row)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session"}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	options := testserver.TestServerOptions{EnvoyURL: listener.URL}
	if direct {
		options.EnvoyDirectory = testserver.Direct(stalled.unregistered(), nil, nil)
	}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, options)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = 0, 0
	return handler, stalled
}

type issueClaimLiveness struct {
	Claim *struct {
		Actor struct {
			ID string `json:"id"`
		} `json:"actor"`
	} `json:"claim"`
	HolderState *string `json:"holder_state"`
	LastSeen    *string `json:"last_seen"`
	TakeableAt  *string `json:"takeable_at"`
}

func (l issueClaimLiveness) String() string {
	read, _ := json.Marshal(l)
	return string(read)
}

func readIssueClaimLiveness(t *testing.T, handler http.Handler, key string) issueClaimLiveness {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read issue %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[issueClaimLiveness](t, response)
}

func TestAnotherAgentCannotTakeOrReleaseAnUnresponsiveHoldersIssue(t *testing.T) {
	t.Parallel()
	t.Run("over the listener's routes", func(t *testing.T) {
		t.Parallel()
		handler, stalled := serveStalledSession(t, time.Now(), false)
		requireAnUnresponsiveHolderKeepsItsIssue(t, handler, stalled)
	})
	t.Run("over Envoy's public interfaces, which know the holder by no registration", func(t *testing.T) {
		t.Parallel()
		handler, stalled := serveStalledSession(t, time.Now(), true)
		requireAnUnresponsiveHolderKeepsItsIssue(t, handler, stalled)
	})
}

func requireAnUnresponsiveHolderKeepsItsIssue(t *testing.T, handler http.Handler, stalled *stalledListener) {
	t.Helper()
	key := testserver.ClaimIssueKey(t, handler, "todo")
	if response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": apitest.ClaimActorBody("session-one", "Implementer"),
	}); response.Code != http.StatusOK {
		t.Fatalf("the holder's claim: status=%d body=%s", response.Code, response.Body.String())
	}

	lastSeen := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Millisecond)
	stalled.Set(envoy.StateUnresponsive, lastSeen)
	if read := readIssueClaimLiveness(t, handler, key); read.HolderState == nil || *read.HolderState != envoy.StateUnresponsive {
		t.Fatalf("the issue reads %+v, want its claim held by an unresponsive session", read)
	}
	for _, attempt := range []struct {
		name   string
		method string
	}{
		{name: "a claim", method: http.MethodPost},
		{name: "a release", method: http.MethodDelete},
	} {
		refused := apitest.BearerRequest(t, handler, attempt.method, "/api/v1/issues/"+key+"/claim", map[string]any{
			"actor": apitest.ClaimActorBody("session-two", "Second agent"),
		})
		if refused.Code != http.StatusConflict {
			t.Fatalf("%s over an unresponsive holder: status=%d body=%s, want 409",
				attempt.name, refused.Code, refused.Body.String())
		}
		body := apitest.DecodeBody[struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}](t, refused)
		if body.Code != "ISSUE_CLAIMED" {
			t.Fatalf("%s: code = %q, want ISSUE_CLAIMED: %s", attempt.name, body.Code, body.Error)
		}
		for _, want := range []string{
			"is unresponsive since " + lastSeen.Format(time.RFC3339),
			"keeps the claim until " + lastSeen.Add(contracts.IssueClaimUnresponsiveGrace).Format(time.RFC3339),
		} {
			if !strings.Contains(body.Error, want) {
				t.Fatalf("%s: refusal %q, want it to carry %q", attempt.name, body.Error, want)
			}
		}
		if holder := currentHolder(t, handler, key); holder != "session-one" {
			t.Fatalf("%s: holder = %q, want the stalled session to keep its issue", attempt.name, holder)
		}
	}

	stalled.Set(envoy.StateUnresponsive, time.Now().Add(-(contracts.IssueClaimUnresponsiveGrace + time.Minute)))
	taken := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": apitest.ClaimActorBody("session-two", "Second agent"),
	})
	if taken.Code != http.StatusOK {
		t.Fatalf("a claim once the silence outlasted the grace: status=%d body=%s", taken.Code, taken.Body.String())
	}
	if holder := currentHolder(t, handler, key); holder != "session-two" {
		t.Fatalf("holder = %q, want session-two", holder)
	}
}

func TestIssueReadCarriesTheClaimHoldersStateBesideTheClaim(t *testing.T) {
	t.Parallel()
	seen := time.Now().Add(-time.Minute).UTC().Truncate(time.Millisecond)
	handler, stalled := serveStalledSession(t, seen, false)
	key := testserver.ClaimIssueKey(t, handler, "todo")
	if response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": apitest.ClaimActorBody("session-one", "Implementer"),
	}); response.Code != http.StatusOK {
		t.Fatalf("the holder's claim: status=%d body=%s", response.Code, response.Body.String())
	}

	live := readIssueClaimLiveness(t, handler, key)
	if live.Claim == nil || live.Claim.Actor.ID != "session-one" {
		t.Fatalf("claim = %#v, want session-one", live.Claim)
	}
	if live.HolderState == nil || *live.HolderState != "live" {
		t.Fatalf("holder_state = %v, want live", live.HolderState)
	}
	if live.LastSeen == nil || *live.LastSeen != seen.Format(time.RFC3339Nano) {
		t.Fatalf("last_seen = %v, want the holder's heartbeat %s", live.LastSeen, seen.Format(time.RFC3339Nano))
	}
	if live.TakeableAt != nil {
		t.Fatalf("takeable_at = %v for a live holder, want null", *live.TakeableAt)
	}

	stalled.Set(envoy.StateUnresponsive, seen)
	stale := readIssueClaimLiveness(t, handler, key)
	if stale.HolderState == nil || *stale.HolderState != "unresponsive" {
		t.Fatalf("holder_state = %v, want unresponsive", stale.HolderState)
	}
	takeable := seen.Add(contracts.IssueClaimUnresponsiveGrace).Format(time.RFC3339Nano)
	if stale.TakeableAt == nil || *stale.TakeableAt != takeable {
		t.Fatalf("takeable_at = %v, want %s: the heartbeat plus the grace", stale.TakeableAt, takeable)
	}
}

func TestIssueReadSaysUnknownWhileAClaimWriteRefusesWithNoListener(t *testing.T) {
	t.Parallel()
	var refilling atomic.Bool
	var reachable atomic.Bool
	reachable.Store(true)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case refilling.Load():
			testserver.AnswerListRefilling(w, "7")
		case !reachable.Load():
			http.Error(w, "listener restarting", http.StatusServiceUnavailable)
		case r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(`[{"session_id":"session-one","title":"worker","state":"live","last_seen":1}]`))
		default:
			_, _ = w.Write([]byte(`{"session_id":"session-one","title":"worker","state":"live","last_seen":1}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = 0, 0
	key := testserver.ClaimIssueKey(t, handler, "todo")
	if response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": apitest.ClaimActorBody("session-one", "Implementer"),
	}); response.Code != http.StatusOK {
		t.Fatalf("the holder's claim: status=%d body=%s", response.Code, response.Body.String())
	}

	for _, tc := range []struct {
		name  string
		apply func()
	}{
		{name: "the listener is unreachable", apply: func() { reachable.Store(false) }},
		{name: "the listener is refilling its list", apply: func() { refilling.Store(true) }},
	} {
		refilling.Store(false)
		reachable.Store(true)
		tc.apply()
		read := readIssueClaimLiveness(t, handler, key)
		if read.HolderState == nil || *read.HolderState != "unknown" {
			t.Fatalf("%s: holder_state = %v, want unknown", tc.name, read.HolderState)
		}
		if read.TakeableAt != nil || read.LastSeen != nil {
			t.Fatalf("%s: last_seen=%v takeable_at=%v, want both null when nothing was established",
				tc.name, read.LastSeen, read.TakeableAt)
		}
		refused := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
			"actor": apitest.ClaimActorBody("session-two", "Second agent"),
		})
		if refused.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: a claim write answered status=%d body=%s, want 503",
				tc.name, refused.Code, refused.Body.String())
		}
		if code := apitest.DecodeBody[struct {
			Code string `json:"code"`
		}](t, refused).Code; code != "ENVOY_UNAVAILABLE" {
			t.Fatalf("%s: code = %q, want ENVOY_UNAVAILABLE: %s", tc.name, code, refused.Body.String())
		}
		if holder := currentHolder(t, handler, key); holder != "session-one" {
			t.Fatalf("%s: holder = %q, want the claim left alone", tc.name, holder)
		}
	}
}

func TestIssueListingCarriesAuthoritativeClaimLiveness(t *testing.T) {
	seen := time.Now().Add(-time.Minute).UTC().Truncate(time.Millisecond)
	handler, stalled := serveStalledSession(t, seen, false)
	key := testserver.ClaimIssueKey(t, handler, "todo")
	if response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": apitest.ClaimActorBody("session-one", "Implementer"),
	}); response.Code != http.StatusOK {
		t.Fatalf("the holder's claim: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, state := range []string{envoy.StateUnresponsive, envoy.StateGone} {
		stalled.Set(state, seen)
		requireListedHolderState(t, handler, key, state)
	}
}

func requireListedHolderState(t *testing.T, handler http.Handler, key, state string) {
	t.Helper()
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, prefix+"/issues?limit=100", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list issue %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
		var row struct {
			Key           string              `json:"key"`
			ClaimLiveness *issueClaimLiveness `json:"claim_liveness"`
		}
		list := apitest.DecodeBody[struct {
			Issues json.RawMessage `json:"issues"`
			Items  json.RawMessage `json:"items"`
		}](t, response)
		raw := list.Issues
		if len(raw) == 0 {
			raw = list.Items
		}
		var rows []json.RawMessage
		if err := json.Unmarshal(raw, &rows); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, encoded := range rows {
			if err := json.Unmarshal(encoded, &row); err != nil {
				t.Fatal(err)
			}
			if row.Key == key {
				found = true
				break
			}
		}
		if !found || row.ClaimLiveness == nil || row.ClaimLiveness.HolderState == nil || *row.ClaimLiveness.HolderState != state {
			t.Errorf("GET %s: claim liveness for %s = %+v, want %q", prefix, key, row.ClaimLiveness, state)
		}
	}
}

func TestNoClaimGetsFreeWhileTheReadServiceIsAway(t *testing.T) {
	t.Parallel()
	for _, holder := range []struct {
		name   string
		stored map[string]time.Time
		back   string
	}{
		{"an old presence", map[string]time.Time{"session-one": time.Now().Add(-30 * time.Minute)}, envoy.StateUnresponsive},
		{"no presence", nil, envoy.StateGone},
	} {
		t.Run(holder.name, func(t *testing.T) {
			t.Parallel()
			sessions := &apitest.NativeSessions{}
			sessions.Stand(apitest.ReadServiceAway(), map[string]time.Time{"session-one": time.Now()})
			handler := testserver.NativeServer(t, sessions)
			key := testserver.ClaimIssueKey(t, handler, "todo")
			unclaimed := apitest.CreateIssue(t, handler, map[string]any{"project": "TEST", "title": "Nobody holds this one"}, "alice").Key
			claim := func(session string) *httptest.ResponseRecorder {
				return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
					"actor": apitest.ClaimActorBody(session, "Implementer"),
				})
			}
			requireClaims := func(when, state string, takeable bool) {
				t.Helper()
				read := readIssueClaimLiveness(t, handler, key)
				if read.HolderState == nil || *read.HolderState != state || (read.TakeableAt != nil) != takeable {
					t.Errorf("%s, the issue reads %+v, want the holder %s and its claim takeable: %t", when, read, state, takeable)
				}
				requireListedHolderState(t, handler, key, state)
				response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues?claim=takeable&limit=100", nil, "alice")
				var free []string
				for _, row := range apitest.DecodeBody[core.PageForTest[struct {
					Key string `json:"key"`
				}]](t, response).Items {
					free = append(free, row.Key)
				}
				if slices.Contains(free, key) != takeable || !slices.Contains(free, unclaimed) {
					t.Errorf("%s, the free issues are %v, want %s among them, and %s: %t", when, free, unclaimed, key, takeable)
				}
			}
			if response := claim("session-one"); response.Code != http.StatusOK {
				t.Fatalf("the holder's claim: status=%d body=%s", response.Code, response.Body.String())
			}
			requireClaims("while the holder is live", envoy.StateLive, false)

			sessions.Stand(apitest.ReadServiceAway(), holder.stored)
			requireClaims("while the read service is away", model.ClaimHolderUnknown, false)
			refused := claim("session-two")
			if code := apitest.DecodeBody[struct {
				Code string `json:"code"`
			}](t, refused).Code; refused.Code != http.StatusServiceUnavailable || code != "ENVOY_UNAVAILABLE" {
				t.Errorf("another agent's claim: status=%d body=%s, want 503 ENVOY_UNAVAILABLE", refused.Code, refused.Body.String())
			}
			if now := currentHolder(t, handler, key); now != "session-one" {
				t.Fatalf("holder = %q, want the claim left alone", now)
			}

			sessions.Stand(apitest.ReadServiceBack(), holder.stored)
			requireClaims("once the read service has been back for five minutes", holder.back, true)
			if taken := claim("session-two"); taken.Code != http.StatusOK {
				t.Errorf("another agent's claim of the free issue: status=%d body=%s, want 200", taken.Code, taken.Body.String())
			}
		})
	}
}

func TestARefusedClaimDoesNotTellWhetherAHiddenHolderRuns(t *testing.T) {
	t.Parallel()
	sessions := &apitest.NativeSessions{}
	listener := httptest.NewServer(http.NotFoundHandler())
	testcleanup.Add(t, listener.Close)
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, EnvoyDirectory: testserver.NativeDirectory(sessions),
	}), nil)
	apitest.SeedExec(t, f.Rig.Database, "give the claim to the hidden session", `
		update issues set claimed_at = now(), claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text) where key = $1`,
		f.Seen.Issue, apitest.SightHiddenSession)
	const token = "token-of-an-agent-of-another-project"
	agent := testserver.NewBrokerCaller(t)
	granted := apitest.LiveNamedToken(agent.Jkt)
	granted.Person, granted.Projects = apitest.SightControl, []string{apitest.SightSeen}
	f.Rig.Broker.Says(token, granted)
	for _, write := range []struct{ name, method, version string }{
		{"a claim", http.MethodPost, "v1"},
		{"a claim of version 2", http.MethodPut, "v2"},
		{"a release", http.MethodDelete, "v1"},
		{"a release of version 2", http.MethodDelete, "v2"},
	} {
		answer := func(stored map[string]time.Time) string {
			sessions.Stand(apitest.ReadServiceAway(), stored)
			response := f.Rig.Serve(agent.Presenting(t, write.method, "/api/"+write.version+"/issues/"+f.Seen.Issue+"/claim", token, map[string]any{}))
			return strconv.Itoa(response.Code) + " " + response.Body.String()
		}
		live := answer(map[string]time.Time{apitest.SightHiddenSession: time.Now()})
		if !strings.HasPrefix(live, "409 ") || !strings.Contains(live, `"ISSUE_CLAIMED"`) {
			t.Fatalf("%s while the hidden holder is live: %s, want 409 ISSUE_CLAIMED", write.name, live)
		}
		for name, stored := range map[string]map[string]time.Time{
			"ended":               nil,
			"silent for too long": {apitest.SightHiddenSession: time.Now().Add(-30 * time.Minute)},
		} {
			if got := answer(stored); got != live {
				t.Errorf("%s while the hidden holder is %s: %s, want what a live one gives: %s", write.name, name, got, live)
			}
		}
	}
}
