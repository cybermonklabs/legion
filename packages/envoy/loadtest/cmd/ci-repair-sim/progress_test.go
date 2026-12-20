package main

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The run prints a progress line while it sends and while it waits, because its phases take hours
// and the pod's $OUT is gone when the Job ends: a run the Job's deadline kills shows how far it
// came only in what it printed.

func senderOfSize(n int) *Sender {
	return &Sender{SentAt: make([]atomic.Int64, n), Status: make([]atomic.Int32, n)}
}

func TestSentCountsTheDeliveriesThatWentOutAndThoseTheListenerRefused(t *testing.T) {
	s := senderOfSize(4)
	s.SentAt[0].Store(time.Now().UnixNano())
	s.Status[0].Store(202)
	s.SentAt[1].Store(time.Now().UnixNano())
	s.Status[1].Store(500)
	s.Status[2].Store(-1) // withheld: never sent
	sent, failed := s.Sent()
	if sent != 2 || failed != 1 {
		t.Errorf("of 4 deliveries, one taken, one refused, one withheld and one not sent: Sent read %d sent and %d failed, want 2 and 1", sent, failed)
	}
}

func TestOwedAppliedCountsOnlyTheItemsARouteOwes(t *testing.T) {
	at := time.Now()
	ob := &observers{items: []*Item{
		{Route: RouteNone},                  // owed by no route
		{Route: "proof"},                    // owed, not yet applied
		{Route: "quiet-head", Applied: &at}, // owed and applied
	}}
	applied, owed := ob.owedApplied()
	if applied != 1 || owed != 2 {
		t.Errorf("owedApplied read %d of %d, want 1 of 2", applied, owed)
	}
	if ob.allApplied() {
		t.Error("allApplied says every owed item is held while one is not")
	}
}

func TestTheProgressLineNamesBothCountsAndTheTimeSoFar(t *testing.T) {
	line := progressLine("sending", 12*time.Minute+30*time.Second, 300, 1000, 2, 5)
	for _, want := range []string{"sending", "12m30s", "300 of 1000", "2 of 5"} {
		if !strings.Contains(line, want) {
			t.Errorf("the progress line %q does not name %q", line, want)
		}
	}
}
