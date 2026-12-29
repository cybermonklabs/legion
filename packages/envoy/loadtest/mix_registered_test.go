package main

import (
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
