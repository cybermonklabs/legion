//go:build odatrace

package hooktest

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A read of the events the hook has recorded is reported to the function SetOnRead set: each call
// of Events and each poll of Await, with its point, its matches and the number of events it found,
// and no other use of the Hooks reports one. Its controls are the runs with the report taken out of
// Events, which fails the test at the count of reports after the Events read, and out of Await,
// whose poll then never lets the held store go, so the test fails at Await's give-up.
func TestForcedOrderEachReadOfTheRecordedEventsIsReported(t *testing.T) {
	srv, hooks, _, js := heldStream(t)
	type read struct {
		point testnats.Point
		match string
		found int
	}
	var (
		mu    sync.Mutex
		reads []read
		// onMiss is the hold a reported read that finds nothing releases, once the test arms it.
		onMiss atomic.Pointer[testnats.Hold]
	)
	testnats.SetOnRead(hooks, func(point testnats.Point, match []testnats.Match, found int) {
		names := make([]string, len(match))
		for i, m := range match {
			names[i] = m.String()
		}
		mu.Lock()
		reads = append(reads, read{point, strings.Join(names, ", "), found})
		mu.Unlock()
		if hold := onMiss.Load(); hold != nil && found == 0 {
			hold.Release()
		}
	})
	taken := func() []read {
		mu.Lock()
		defer mu.Unlock()
		got := reads
		reads = nil
		return got
	}
	loaded := testnats.Point("store.loaded")
	match := []testnats.Match{testnats.OnServer(srv), testnats.Consumer("R")}
	matched := match[0].String() + ", " + match[1].String()

	if events := hooks.Events(loaded, match...); len(events) != 0 {
		t.Fatalf("Events found %d stores of R before its create: %+v", len(events), events)
	}
	if got := taken(); len(got) != 1 || got[0] != (read{loaded, matched, 0}) {
		t.Fatalf("one Events read of no event reported %+v, want one report at %s of %s that found 0", got, loaded, matched)
	}

	// Arming a hold, the server's own events as the create of R comes to the held store, the
	// hold's Reached and Mark read no recorded event.
	hold := hooks.Hold(testnats.StoreCreate, testnats.OnServer(srv), testnats.Consumer("R"))
	created := answer(func() error {
		_, err := js.AddConsumer("HOLD", &natsgo.ConsumerConfig{Durable: "R", AckPolicy: natsgo.AckExplicitPolicy})
		return err
	})
	t.Logf("held %s", hold.Reached(t))
	hooks.Mark()
	if got := taken(); len(got) != 0 {
		t.Fatalf("a hold, the server's events, Reached and Mark reported reads: %+v", got)
	}

	// Await's first poll finds no store of R, and its report lets the held store go; a later poll
	// finds the store.
	onMiss.Store(hold)
	t.Logf("awaited %s", hooks.Await(t, loaded, match...))
	answered(t, created, "the create of R")
	got := taken()
	if len(got) < 2 {
		t.Fatalf("Await reported %d polls, want one that found nothing and one that found the store: %+v", len(got), got)
	}
	for i, r := range got {
		want := read{loaded, matched, 0}
		if i == len(got)-1 {
			want.found = 1
		}
		if r != want {
			t.Fatalf("Await's poll %d of %d reported %+v, want %+v", i+1, len(got), r, want)
		}
	}
}
