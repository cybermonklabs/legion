package main

import (
	"context"
	"errors"
	"io"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

func TestTheRosterKeepsItsSessionsInThePresenceBucket(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	nc := testnats.Connect(t, url)
	testnats.CreateKeyValueOn(t, nc, &nats.KeyValueConfig{Bucket: native.PresenceBucket})
	const n = 300
	records, err := rosterRecords(n)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(testwait.Context(t))
	said, says := io.Pipe()
	kept := make(chan error, 1)
	go func() {
		kept <- (&roster{records: records, clock: clock.Real(), lg: log.New(says, "", 0),
			write: func(ctx context.Context, record native.Presence) error {
				_, err := presence.Write(ctx, nc, record.SessionID, record)
				return err
			}}).keep(ctx)
	}()
	line := make([]byte, 200)
	read, err := said.Read(line)
	if err != nil || !strings.HasPrefix(string(line[:read]), "the presence bucket holds 300 sessions") {
		t.Fatalf("the roster said %q (%v), not that the bucket holds its sessions", line[:read], err)
	}
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := presence.ListSessions(testwait.Context(t), js, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != n {
		t.Fatalf("the presence bucket lists %d sessions, want %d", len(listed), n)
	}
	panes := 0
	for k, row := range listed {
		id, record := listseed.SessionID(k), row.Entries[0].Record
		if row.SessionID != id || record.Title != "load "+id || record.Dir != "/work/"+id {
			t.Fatalf("session %d of the list is %+v, want %s with a title and a directory of its own", k, row, id)
		}
		if place := record.TmuxPlace; place != nil {
			panes++
			if place.WindowName != id {
				t.Fatalf("session %s is in the window %q", id, place.WindowName)
			}
		}
	}
	if panes != n/3 {
		t.Fatalf("%d of the %d sessions are in a tmux pane, want a third", panes, n)
	}
	stop()
	go func() { _, _ = io.Copy(io.Discard, said) }()
	if err := testwait.Receive(t, "the roster to stop", kept); err != nil {
		t.Fatalf("the roster ended with %v", err)
	}
}

func TestTheRosterWritesEachSessionOnceACycle(t *testing.T) {
	t.Parallel()
	const n = 22890
	records, err := rosterRecords(n)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	wrote := map[string]int{}
	r := &roster{records: records, clock: clock.Real(), write: func(_ context.Context, record native.Presence) error {
		mu.Lock()
		defer mu.Unlock()
		wrote[record.SessionID]++
		return nil
	}}
	pass := func(from, to time.Duration) int {
		t.Helper()
		clear(wrote)
		if err := r.writeRange(testwait.Context(t), r.writesBy(from), r.writesBy(to)); err != nil {
			t.Fatal(err)
		}
		for id, times := range wrote {
			if times != 1 {
				t.Fatalf("from %s to %s, session %s was written %d times", from, to, id, times)
			}
		}
		return len(wrote)
	}
	if first := r.writesBy(0); first != n {
		t.Fatalf("the roster owes %d writes at its start, want one for each of the %d sessions", first, n)
	}
	const hour = time.Hour + 2*time.Minute + 3456*time.Millisecond
	if cycle := pass(hour, hour+rosterCycle); cycle != n {
		t.Fatalf("one cycle wrote %d of the %d sessions", cycle, n)
	}
	if shortly := pass(hour, hour+5*time.Second); shortly < n/20 || shortly > n/16 {
		t.Fatalf("5 s of a cycle wrote %d of the %d sessions, want about 1 in 18", shortly, n)
	}
	if late := pass(hour, hour+10*rosterCycle); late != n {
		t.Fatalf("after ten cycles without a write, the roster wrote %d sessions, want each of the %d once", late, n)
	}
}

func TestTheRosterRefusesABucketThatItCannotWrite(t *testing.T) {
	t.Parallel()
	records, err := rosterRecords(100)
	if err != nil {
		t.Fatal(err)
	}
	refused := errors.New("no such bucket")
	r := &roster{records: records, clock: clock.Real(), lg: log.New(io.Discard, "", 0),
		write: func(context.Context, native.Presence) error { return refused }}
	if err := r.keep(testwait.Context(t)); !errors.Is(err, refused) {
		t.Fatalf("the roster's first pass ended with %v, want the write's failure", err)
	}
}
