package main

import (
	"context"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPollsComeFromEverySessionAndWritesFromTheRegisteredOnes(t *testing.T) {
	t.Parallel()
	s := mixTestSetup(t, mixReplayOptions{sessions: 10, registered: 1, changes: []string{"add GET /api/v1/agents/{session_id}/messages like GET /api/v1/issues/{key} share=0.5"}})
	all := mixTestSetup(t, mixReplayOptions{sessions: 10})
	if s.sessions != all.sessions || s.pollsPerSecond != all.pollsPerSecond || s.liveSockets != all.liveSockets || s.registered*10 != all.registered {
		t.Fatalf("a tenth registered gives %d sessions, %g polls a second, %d live sockets and %d registered; want all the load of %d, %g and %d, and a tenth of %d",
			s.sessions, s.pollsPerSecond, s.liveSockets, s.registered, all.sessions, all.pollsPerSecond, all.liveSockets, all.registered)
	}
	ids := s.sessionIDs()
	registered := s.registeredIDs(ids)
	unregisteredPolls, writes, named := 0, 0, 0
	var marker int64
	d := newMixDrawer(s, ids, 1, func() int64 { marker++; return marker })
	r := rand.New(rand.NewPCG(5, 11))
	for range 60000 {
		req, drawn := d.draw(r)
		if !drawn {
			continue
		}
		fromSession := slices.Contains(ids, req.reader)
		switch {
		case req.entry.poll:
			if !slices.Contains(registered, req.reader) {
				unregisteredPolls++
			}
		case req.entry.Method != http.MethodGet && fromSession:
			writes++
			if !slices.Contains(registered, req.reader) {
				t.Fatalf("%s %s is sent by %s, which is not registered", req.entry.Method, req.path, req.reader)
			}
		}
		if !req.entry.poll {
			for _, seg := range strings.Split(req.path, "/") {
				if slices.Contains(ids, seg) {
					named++
					if !slices.Contains(registered, seg) {
						t.Fatalf("%s %s names a session that is not registered", req.entry.Method, req.path)
					}
				}
			}
		}
	}
	if unregisteredPolls == 0 || writes == 0 || named == 0 {
		t.Errorf("the draws held %d polls of sessions that are not registered, %d writes by a session and %d requests that name one; want each above 0", unregisteredPolls, writes, named)
	}
	if p := planMix(s, time.Minute, 1); p.Sessions != all.sessions || p.Registered != s.registered || p.Messages != len(mixMessageSessions(registered)) {
		t.Errorf("the plan gives %d sessions, %d registered and messages to %d, want %d, %d and %d", p.Sessions, p.Registered, p.Messages, all.sessions, s.registered, len(mixMessageSessions(registered)))
	}
}

func TestARunRegistersTheFirstOfTheCopysSessionsAndPollsAsAllOfThem(t *testing.T) {
	t.Parallel()
	to := time.Now().UTC().Truncate(time.Second)
	var events []callersEvent
	for _, id := range []string{"ses-a", "ses-b", "ses-c", "ses-d"} {
		events = append(events, callersEvent{"session", id, to.Add(-time.Hour)})
	}
	st, err := callersStep(t, callersCopy(t, events, nil), []mixRoute{readRoute(http.MethodGet, "/api/v1/agents/{session_id}/answers", 86400)}, 4, callersRecord(1, to.Add(-24*time.Hour), to))
	if err != nil {
		t.Fatal(err)
	}
	st.mix.setup.registered = 1
	if err := st.prepareMixCallers(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(st.ids) != 1 || len(st.mix.ids) != 4 || st.ids[0] != st.mix.ids[0] {
		t.Fatalf("the run registers %q of its sessions %q, want the first alone", st.ids, st.mix.ids)
	}
	d, r := st.mixDrawer(), rand.New(rand.NewPCG(5, 11))
	polled := map[string]bool{}
	for range 40 {
		req, _ := d.draw(r)
		polled[req.reader] = true
	}
	if len(polled) != 4 {
		t.Errorf("the polls come from %v, want all four sessions", polled)
	}
}

func TestARunWithARosterActsAsItsSessionsAndRegistersTheRegisteredOnes(t *testing.T) {
	t.Parallel()
	to := time.Now().UTC().Truncate(time.Second)
	st, err := callersStep(t, callersCopy(t, []callersEvent{{"session", "ses-a", to.Add(-time.Hour)}}, nil),
		[]mixRoute{readRoute(http.MethodGet, "/api/v1/agents/{session_id}/answers", 86400)}, 4, callersRecord(1, to.Add(-24*time.Hour), to))
	if err != nil {
		t.Fatal(err)
	}
	s := st.mix.setup
	s.registered, s.opt.rosterIDs = 1, []string{"ses-writer", "ses-b", "ses-c", "ses-d"}
	if err := st.prepareMixCallers(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.ids, []string{"ses-writer"}) || !slices.Equal(st.mix.ids, s.opt.rosterIDs) || !s.callers.Sessions.Roster || s.callers.Sessions.RunSessions != 4 {
		t.Fatalf("the run registers %q of its sessions %q and records %+v, want the roster's four and its first alone registered", st.ids, st.mix.ids, s.callers)
	}
}
