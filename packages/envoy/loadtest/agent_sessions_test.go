package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

func agentRequest(method, route, credential string) mixRequest {
	return mixRequest{entry: &mixEntry{Method: method, Route: route}, method: method, credential: credential}
}

func sessionsSending(t *testing.T, multiple float64, requests ...float64) *agentSessions {
	t.Helper()
	s, err := newAgentSessions(agentSessionSpread{Requests: requests}, multiple, "run")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestALargerLoadComesFromMoreSessionsAndNotFromBusierOnes(t *testing.T) {
	t.Parallel()
	const perMultiple = 40000
	for _, multiple := range []float64{1, 2.5, 10} {
		s := sessionsSending(t, multiple, 5, 3, 2)
		s.nextNew = time.Unix(1<<40, 0)
		for range int(perMultiple * multiple) {
			s.next("GET /r", time.Unix(0, 0))
		}
		if want := 3 * int(math.Ceil(multiple)); len(s.sent) != want {
			t.Errorf("at %g times the load %d sessions sent a request, not %d", multiple, len(s.sent), want)
		}
		for at, share := range []float64{5, 3, 2} {
			if got, want := float64(s.sent[heldAgentSession(at)]), perMultiple*share/10; math.Abs(got-want) > want/20 {
				t.Errorf("at %g times the load session %d sent %g requests, not about %g", multiple, at+1, got, want)
			}
		}
		if got, want := float64(s.sent[heldAgentSession(6)]), perMultiple*0.5*0.5; multiple == 2.5 && math.Abs(got-want) > want/20 {
			t.Errorf("the busiest session of the last half sent %g requests, not about %g", got, want)
		}
	}
}

func TestNewSessionsComeAtProductionsRateTimesTheLoad(t *testing.T) {
	t.Parallel()
	s := sessionsSending(t, 10, 1, 1, 1, 1)
	from := time.Unix(1000, 0)
	for at := range 3600 {
		s.next("GET /r", from.Add(time.Duration(at)*time.Second))
	}
	if got := s.report().New; got < 358 || got > 360 {
		t.Errorf("in an hour of ten times the load %d sessions were new, not 360", got)
	}
	s.measure(from.Add(2*time.Hour), func(time.Time) float64 { return 20 })
	for at := range 7200 {
		s.next("GET /r", from.Add(time.Hour+time.Duration(at)*time.Second))
	}
	r := s.report()
	if r.New < 715 || r.New > 721 || r.Requests != 3600 {
		t.Errorf("in the measured hour of twenty times the load: %+v, not 720 new sessions and 3600 requests", r)
	}
}

func TestARouteGoesOutAsTheSessionsThatSendItInProduction(t *testing.T) {
	t.Parallel()
	s, err := readAgentSessions("testdata/agent-sessions.json", 1)
	if err != nil {
		t.Fatal(err)
	}
	s.nextNew = time.Unix(1<<40, 0)
	const polled = "GET /api/v2/issues/{key}/events"
	for range 1000 {
		s.next(polled, time.Unix(0, 0))
	}
	if got := s.sent[heldAgentSession(0)]; got < 900 {
		t.Errorf("production's busiest session sends %d of 1000 requests of %s, not nearly all", got, polled)
	}
	clear(s.sent)
	for range 10000 {
		s.next("GET /a/route/of/no/session", time.Unix(0, 0))
	}
	if got := s.report(); got.Busiest < 0.22 || got.Busiest > 0.28 || got.Sessions < 300 {
		t.Errorf("a route that the hour does not hold goes out as %+v, not as all sessions by their requests", got)
	}
	if _, err := newAgentSessions(agentSessionSpread{Requests: []float64{1}, Routes: map[string][][2]float64{"GET /r": {{1, 1}}}}, 1, "run"); err == nil {
		t.Error("a route that names a session outside the list is taken")
	}
}

func TestOnlyRequestsThatAnySessionMayMakeAreSpread(t *testing.T) {
	t.Parallel()
	own := &callerCredential{token: "known"}
	s := sessionsSending(t, 1, 1)
	for _, c := range []struct {
		req    mixRequest
		spread bool
	}{
		{agentRequest("GET", "/api/v1/issues/{key}", accesslog.KindBrokerToken), true},
		{agentRequest("POST", "/api/v1/issues/{key}/comments", accesslog.KindBrokerToken), true},
		{agentRequest("PATCH", "/api/v1/issues/{key}", accesslog.KindBrokerToken), false},
		{agentRequest("GET", "/api/v2/agents/{session_id}/unsubscribe-requests", accesslog.KindBrokerToken), false},
		{agentRequest("GET", "/api/v1/issues/{key}", accesslog.KindToken), false},
	} {
		_, session, _, spread := splitAuthorBrokerToken(s.credential(c.req, own).token)
		if spread != c.spread || spread && session != heldAgentSession(0) {
			t.Errorf("%s %s with %s goes out as the session %q", c.req.method, c.req.entry.Route, c.req.credential, session)
		}
	}
	author := &callerCredential{token: authorBrokerToken("known", "ses_author", "ada")}
	if got := s.credential(agentRequest("GET", "/r", accesslog.KindBrokerToken), author); got != author {
		t.Error("a request of its item's author goes out as another session")
	}
	var none *agentSessions
	if got := none.credential(agentRequest("GET", "/r", accesslog.KindBrokerToken), own); got != own {
		t.Error("without -agent-sessions a request goes out with another credential")
	}
	if r := s.report(); r.Requests != 4 || r.Sessions != 2 {
		t.Errorf("the report counts %+v, not the 4 requests of 2 sessions", r)
	}
}

func TestEachSessionThatTheLoadCanUseMakesARequestBeforeTheRun(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	seen := map[string]int{}
	refused := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, session, _, _ := splitAuthorBrokerToken(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		mu.Lock()
		defer mu.Unlock()
		if seen[session]++; seen[session] == 1 && session == heldAgentSession(4) || session == refused {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, "{}")
	}))
	t.Cleanup(server.Close)
	a := newAPI(server.URL, "", 4)
	s := sessionsSending(t, 1, 2, 1)
	n, err := s.prime(t.Context(), a, &callerCredential{token: "known"}, 2.1)
	if err != nil || n != 6 || len(seen) != 6 {
		t.Fatalf("%d sessions, %d of them seen, error %v; want 6 and none", n, len(seen), err)
	}
	if len(s.sent) != 0 {
		t.Errorf("the run counts %d sessions before its first request", len(s.sent))
	}
}

func TestTheStandInAnswersForASessionWrittenBehindAToken(t *testing.T) {
	t.Parallel()
	s := &stubBroker{introspections: map[string]json.RawMessage{"known": json.RawMessage(`{"active":true,"session":"s1","person":"ada","jkt":"k"}`)}}
	introspect := func(token string) brokerIntrospection {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(url.Values{"token": {token}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		_, body := s.introspect(r)
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		var got brokerIntrospection
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := introspect(authorBrokerToken("known", "s2", "")); !got.Active || got.Session != "s2" || got.Person != "ada" || got.Thumbprint != "k" {
		t.Errorf("the answer for s2 behind a known token is %+v", got)
	}
	if got := introspect(authorBrokerToken("unknown", "s2", "")); got.Active {
		t.Errorf("the answer for s2 behind an unknown token is active: %+v", got)
	}
}
