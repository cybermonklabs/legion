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
// of Events and each poll of Await, with its point, a copy of its matches and the number of events
// it found, and no other use of the Hooks reports one. A function that changes the matches it is
// given changes no read's result. With no function set, Await's poll asks its matches of the events
// up to the first that every match accepts, and no further.
func TestForcedOrderEachReadOfTheRecordedEventsIsReported(t *testing.T) {
	srv, hooks, _, js := heldStream(t)
	loaded := testnats.Point("store.loaded")
	create := func(name string) <-chan error {
		return answer(func() error {
			_, err := js.AddConsumer("HOLD", &natsgo.ConsumerConfig{Durable: name, AckPolicy: natsgo.AckExplicitPolicy})
			return err
		})
	}
	for _, name := range []string{"P", "Q"} {
		answered(t, create(name), "the create of "+name)
		hooks.Await(t, loaded, testnats.OnServer(srv), testnats.Consumer(name))
	}

	var asked []string
	first := hooks.Await(t, loaded, testnats.OnServer(srv), testnats.Where("any consumer", func(e testnats.Event) bool {
		asked = append(asked, e.Consumer)
		return true
	}))
	if first.Consumer != "P" || len(asked) != 1 {
		t.Fatalf("with no function set, Await returned %s and asked its match of %v; want P, asked of P alone", first, asked)
	}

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
	// The function records each read, then points the last of its matches at Q, whose store is
	// loaded, which a read would then find were the matches its caller's.
	testnats.SetOnRead(hooks, func(point testnats.Point, match []testnats.Match, found int) {
		names := make([]string, len(match))
		for i, m := range match {
			names[i] = m.String()
		}
		mu.Lock()
		reads = append(reads, read{point, strings.Join(names, ", "), found})
		mu.Unlock()
		match[len(match)-1] = testnats.Consumer("Q")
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
	match := []testnats.Match{testnats.OnServer(srv), testnats.Consumer("R")}
	matched := match[0].String() + ", " + match[1].String()

	if events := hooks.Events(loaded, match...); len(events) != 0 {
		t.Fatalf("Events found %d stores of R before its create: %+v", len(events), events)
	}
	if got := taken(); len(got) != 1 || got[0] != (read{loaded, matched, 0}) {
		t.Fatalf("one Events read of no event reported %+v, want one report at %s of %s that found 0", got, loaded, matched)
	}
	if match[1].String() != testnats.Consumer("R").String() {
		t.Fatalf("the reported function changed the caller's matches: %s", match[1])
	}

	// Arming a hold, the server's own events as the create of R comes to the held store, the
	// hold's Reached and Mark read no recorded event.
	hold := hooks.Hold(testnats.StoreCreate, testnats.OnServer(srv), testnats.Consumer("R"))
	created := create("R")
	t.Logf("held %s", hold.Reached(t))
	hooks.Mark()
	if got := taken(); len(got) != 0 {
		t.Fatalf("a hold, the server's events, Reached and Mark reported reads: %+v", got)
	}

	// Await's first poll finds no store of R, and its report lets the held store go; a later poll
	// finds the store, R's and not Q's.
	onMiss.Store(hold)
	if got := hooks.Await(t, loaded, match...); got.Consumer != "R" {
		t.Fatalf("Await for R's store returned %s", got)
	}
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
