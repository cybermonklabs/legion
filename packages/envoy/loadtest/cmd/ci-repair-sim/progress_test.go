package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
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

// A refused send keeps the listener's own answer (its status and the first bytes of its body,
// where a full stream names itself), and the sender knows from when the listener has refused
// every send. A send the listener takes ends that streak. The run of legion-rt-tqbvw lost the
// listener's reason with its pod; the progress line and the stop now print it.
func TestTheSenderKeepsTheListenersRefusalAndHowLongItHasRefused(t *testing.T) {
	var take atomic.Bool
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if take.Load() {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		http.Error(w, "stream ENVOY_NOTIFICATIONS is full: nats: maximum bytes exceeded", http.StatusServiceUnavailable)
	}))
	defer listener.Close()
	shapes, err := loadShapes()
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig(1, time.Now())
	cfg.Phases = []Phase{{Name: "1x", Duration: time.Minute, Scale: 1}}
	w := Generate(shapes, cfg)
	bodies, err := BodiesOf(w)
	if err != nil {
		t.Fatal(err)
	}
	var sent []int
	for i, d := range w.Deliveries {
		if d.Withheld == "" && len(sent) < 2 {
			sent = append(sent, i)
		}
	}
	s := NewSender(w, bodies, listener.URL, "secret", 1)
	if since, _ := s.Refusing(time.Now()); since != 0 {
		t.Fatalf("before any send the sender reads the listener refusing for %s", since)
	}
	s.send(t.Context(), sent[0], w.Deliveries[sent[0]])
	if len(s.losses) != 1 || !strings.Contains(s.losses[0], "answered 503: stream ENVOY_NOTIFICATIONS is full") {
		t.Errorf("the refused send's loss is %q, want the listener's 503 and its answer", s.losses)
	}
	since, answer := s.Refusing(time.Now().Add(time.Minute))
	if since < time.Minute || !strings.Contains(answer, "maximum bytes exceeded") {
		t.Errorf("after a refusal the sender reads the listener refusing for %s with %q, want at least 1m0s and its answer", since, answer)
	}
	take.Store(true)
	s.send(t.Context(), sent[1], w.Deliveries[sent[1]])
	if since, answer := s.Refusing(time.Now()); since != 0 || answer != "" {
		t.Errorf("after a taken send the sender reads the listener refusing for %s with %q, want none", since, answer)
	}
}

// The run stops once the listener has refused every send for the limit, naming how long and the
// listener's last answer, and not before.
func TestTheRunStopsOnceTheListenerRefusedEverySendForTheLimit(t *testing.T) {
	var calls atomic.Int32
	refusing := func(time.Time) (time.Duration, string) {
		if calls.Add(1) < 3 {
			return 9 * time.Minute, "answered 503: stream ENVOY_NOTIFICATIONS is full"
		}
		return 10 * time.Minute, "answered 503: stream ENVOY_NOTIFICATIONS is full"
	}
	stopped := make(chan string, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	watchRefusals(ctx, refusing, 10*time.Minute, 10*time.Millisecond, func(reason string) { stopped <- reason })
	select {
	case reason := <-stopped:
		if !strings.Contains(reason, "10m0s") || !strings.Contains(reason, "stream ENVOY_NOTIFICATIONS is full") {
			t.Errorf("the stop says %q, want the 10m0s of refusals and the listener's last answer", reason)
		}
		if n := calls.Load(); n != 3 {
			t.Errorf("the run stopped at check %d, want the first that read 10m0s (3)", n)
		}
	default:
		t.Fatal("the run did not stop after 10m0s of refusals")
	}
	if len(stopped) != 0 {
		t.Error("the run stopped twice")
	}
	below, stopBelow := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer stopBelow()
	watchRefusals(below, func(time.Time) (time.Duration, string) { return 9 * time.Minute, "x" }, 10*time.Minute, 10*time.Millisecond,
		func(reason string) { t.Errorf("the run stopped at 9m0s of refusals: %s", reason) })
}

// The progress line names the notification stream's messages, its bytes against its byte limit,
// and its retention, so a run the deadline kills still shows how full the stream was; a stream it
// could not read is UNKNOWN with the reason.
func TestTheStreamTextNamesItsFillAgainstItsLimit(t *testing.T) {
	info := &nats.StreamInfo{Config: nats.StreamConfig{Name: "ENVOY_NOTIFICATIONS", MaxBytes: 40 << 30, Retention: nats.LimitsPolicy},
		State: nats.StreamState{Msgs: 4451878, Bytes: 40<<30 - 1<<20}}
	text := streamText(info, nil)
	for _, want := range []string{"ENVOY_NOTIFICATIONS", "4451878 msgs", "40.00 of 40.00 GiB", "Limits"} {
		if !strings.Contains(text, want) {
			t.Errorf("the stream text %q does not name %q", text, want)
		}
	}
	if text := streamText(nil, errors.New("nats: no responders")); !strings.Contains(text, "UNKNOWN") || !strings.Contains(text, "no responders") {
		t.Errorf("an unread stream's text is %q, want UNKNOWN and the reason", text)
	}
}
