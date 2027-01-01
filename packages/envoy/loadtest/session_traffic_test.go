package main

import (
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestListedMixSessionsExcludePullRequestSubscribers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		listed      int64
		subscribers *int64
		why         string
		state       measureState
	}{
		{"full mix", 22990, new(int64(100)), "", measurePass},
		{"subscribers mask missing mix sessions", 22890, new(int64(100)), "", measureFail},
		{"subscriber record unread", 22990, nil, "subscriber heartbeat failed", measureUnmeasured},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := loadMeasures(judgeInput{Floors: floorsTenfold, Load: &loadFacts{RegisteredScheduled: 2289, SessionsScheduled: 22890, SessionsListed: &listedSessions{Path: listedSessionsPath, Reads: 60, Lowest: &tc.listed, LowestAt: new(time.Unix(0, 0)), Highest: &tc.listed}, Subscribers: tc.subscribers, SubscribersReason: tc.why}})
			for _, m := range rows {
				if m.ID != measureLoadLiveSessions {
					continue
				}
				if m.State != tc.state {
					t.Fatalf("listed line = %+v, want %s", m, tc.state)
				}
				if tc.why != "" && !strings.Contains(m.Reason, tc.why) {
					t.Fatalf("missing subscriber refusal: %+v", m)
				}
				return
			}
			t.Fatal("no listed live-session measure")
		})
	}
}

func TestSessionTrafficChecksTheIdsSentAgainstTheFullPopulationPlan(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "full population", true: "registered-only control"}[control], func(t *testing.T) {
			s := &mixSetup{registered: 1, sessions: 3, opt: mixReplayOptions{rosterIDs: []string{"registered", "added-1", "added-2"}}}
			e := &mixEntry{Name: "GET /api/v1/agents/{session_id}/messages", Method: "GET", Route: "/api/v1/agents/{session_id}/messages", Kind: kindRead, poll: true, source: &mixRoute{}, rates: map[string]float64{"session": 1}, segments: []string{"api", "v1", "agents", "{session_id}", "messages"}}
			e.finish()
			s.entries = []*mixEntry{e}
			s.holes = map[string][]*mixHoleDraw{e.Name: {{hole: "session_id"}}}
			ids := s.sessionIDs()
			if control {
				ids = s.registeredIDs(ids)
			}
			mr := newMixRun(s, newLogger("test", io.Discard))
			d := newMixDrawer(s, ids, 1, nil)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `[]`) }))
			defer server.Close()
			a := newAPI(server.URL, "shared", 1)
			defer a.client.CloseIdleConnections()
			rng := rand.New(rand.NewPCG(1, 2))
			for range s.sessions {
				req, held := d.draw(rng)
				if !held {
					t.Fatal("poll drew no request")
				}
				mr.sessionTraffic.plan(req)
				mr.send(context.Background(), a, req, true, &requestLoad{recs: newCollector[reqRec](1)})
			}
			rec := mr.sessionTraffic.record()
			rows := sessionTrafficMeasures(judgeInput{SessionTraffic: rec})
			want := measurePass
			if control {
				want = measureFail
			}
			for _, m := range rows {
				if (m.ID == measureSessionSilent || m.ID == measureSessionDifferent) && m.State != want {
					t.Errorf("traffic line %+v, want %s; record %+v", m, want, rec)
				}
			}
			if rec.Added.Planned != 2 {
				t.Fatalf("plan forgot added ids: %+v", rec)
			}
		})
	}
}

func TestSessionWritesCountDaemonCredentialsApartFromListenerSessions(t *testing.T) {
	t.Parallel()
	s := &mixSetup{registered: 1, sessions: 2, opt: mixReplayOptions{rosterIDs: []string{"author", "added"}}}
	c := newSessionTraffic(s)
	e := &mixEntry{Method: "POST", Route: "/api/v1/agents/{session_id}/messages", Kind: kindWrite}
	for _, id := range []string{"author", "added", "unknown", "legion-daemon:ACME"} {
		req := mixRequest{entry: e, path: "/api/v1/agents/author/messages", sender: id}
		c.wrote(req, map[string]any{"actor": sessionActor(id)})
	}
	c.wrote(mixRequest{entry: e, path: "/api/v1/agents/added/messages"}, nil)
	rec := c.record()
	if rec.Writes.Registered != 1 || rec.Writes.Added != 1 || rec.Writes.Unknown != 1 || rec.Writes.Daemon != 1 || rec.Writes.UnregisteredAddressee != 1 {
		t.Fatalf("write classes: %+v", rec.Writes)
	}
	for _, m := range sessionTrafficMeasures(judgeInput{SessionTraffic: rec}) {
		if m.ID == measureSessionWrites && m.State != measureFail {
			t.Fatalf("unregistered write passed: %+v", m)
		}
		if m.ID == measureSessionDaemonWrites && m.Gated {
			t.Fatalf("daemon writes are gated: %+v", m)
		}
	}
}
