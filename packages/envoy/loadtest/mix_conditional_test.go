package main

import (
	"math/rand/v2"
	"testing"
)

// TestOnlyAPersonsGetIsConditional: the replay sends If-None-Match only on a person's GET other
// than the answers poll, as a browser revalidates through its HTTP cache. Envoy-client and the
// daemon's Dispatch client send none, so an agent's or an anonymous caller's repeated read is
// unconditional and reads its rows as production's does.
func TestOnlyAPersonsGetIsConditional(t *testing.T) {
	t.Parallel()
	s := mixTestSetup(t, mixReplayOptions{})
	d := newMixDrawer(s, s.sessionIDs(), 0, nil)
	r := rand.New(rand.NewPCG(1, 1))
	var personGets, otherGets int
	for range 20000 {
		req, _ := d.draw(r)
		if req.method != "GET" || req.entry.poll {
			if req.conditional {
				t.Fatalf("%s %s is conditional, but only a GET other than the answers poll may be", req.method, req.entry.Name)
			}
			continue
		}
		if req.who.person != "" {
			personGets++
			if !req.conditional {
				t.Fatalf("%s from %s is unconditional, want a person's GET conditional", req.entry.Name, req.who.person)
			}
			continue
		}
		otherGets++
		if req.conditional {
			t.Fatalf("%s from reader %s is conditional, want an agent's or anonymous caller's GET unconditional", req.entry.Name, req.reader)
		}
	}
	if personGets == 0 || otherGets == 0 {
		t.Fatalf("the draw gave %d person GETs and %d other GETs, want some of each", personGets, otherGets)
	}
}
