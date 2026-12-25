//go:build storeaudit

package siterecord

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAListingCountsEachPageWithTheCallThatStartedIt: a stream listing of two pages sends two
// STREAM.LIST requests from a goroutine of nats.go, and each is confirmed once with the frames of
// the call that started the listing. It fails where the page goroutine loses the call's scope.
func TestAListingCountsEachPageWithTheCallThatStartedIt(t *testing.T) {
	for _, typed := range []bool{false, true} {
		t.Run(fmt.Sprintf("typed=%t", typed), func(t *testing.T) {
			path := recorderFile(t)
			_, uri := testnats.Start(t)
			conn, _ := tracedConnection(t, uri)
			plain, err := conn.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			const streams = 257
			for i := range streams {
				if _, err := plain.AddStream(&nats.StreamConfig{Name: fmt.Sprintf("S%d", i), Storage: nats.MemoryStorage}); err != nil {
					t.Fatal(err)
				}
			}
			listed, method := 0, "Streams"
			if typed {
				method = "ListStreams"
				inner, err := jetstream.New(conn, TypedTrace(conn, nil)...)
				if err != nil {
					t.Fatal(err)
				}
				lister := JetStreamNew(inner).ListStreams(testwait.Context(t))
				for range lister.Info() {
					listed++
				}
				if err := lister.Err(); err != nil {
					t.Fatal(err)
				}
			} else {
				for range tracedContext(t, conn).Streams(nats.Context(testwait.Context(t))) {
					listed++
				}
			}
			if listed != streams {
				t.Fatalf("listed %d streams, want %d", listed, streams)
			}
			_, ends := awaitEnded(t, path)
			got := confirmedLines(t, path)
			if len(got) != 2 || len(ends) != 2 {
				t.Fatalf("confirmed %d of %d candidates, want both pages", len(got), len(ends))
			}
			for _, r := range got {
				if r.Method != method || r.Verb != "LIST" || r.Store != "" || !framesHold(r, "TestAListingCountsEachPageWithTheCallThatStartedIt.func1") {
					t.Fatalf("page %+v lost the call that started the listing", r)
				}
			}
		})
	}
}

// TestARequestStartedAtTheClosedGateGoesOnTheNewConnection: while the gate file beside the record
// file stands, a request waits before its record opens and before it is sent, as one a periodic
// task starts while the rig waits to kick; the rig kicks the connection, and once the connection is
// back on a new socket it removes the gate, and the request is sent and confirmed there. It fails
// where a request passes the closed gate, since its candidate then opens on the socket the kick
// closes.
func TestARequestStartedAtTheClosedGateGoesOnTheNewConnection(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	plain, err := admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plain.AddStream(&nats.StreamConfig{Name: "S", Subjects: []string{"s.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	conn, dialer := tracedConnection(t, uri, nats.ReconnectWait(50*time.Millisecond))
	js := tracedContext(t, conn, nats.MaxWait(5*time.Second))
	if err := os.WriteFile(path+".gate", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	kicked := dialer.source()
	sent := make(chan error, 1)
	go func() {
		_, err := js.StreamInfo("S")
		sent <- err
	}()
	awaitHeld(t, path, 0)
	dialer.kick()
	testwait.Until(t, "the connection to come back on a new socket", func() (struct{}, bool) {
		return struct{}{}, conn.IsConnected() && dialer.source().Socket != kicked.Socket
	})
	if err := os.Remove(path + ".gate"); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the held request to return", sent); err != nil {
		t.Fatalf("the held request failed: %v", err)
	}
	candidates, ends := awaitEnded(t, path)
	fresh := dialer.source()
	if len(candidates) != 1 || candidates[0].Subject != "$JS.API.STREAM.INFO.S" || ends[candidates[0].ID] != "confirmed" || candidates[0].LocalAddr != fresh.LocalAddr {
		t.Fatalf("candidates %+v ending %v, want the one request confirmed on the new socket %s", candidates, ends, fresh.LocalAddr)
	}
}

// TestALegacyCallHeldAtTheGatePastItsWaitConfirmsNothing: a legacy call that brings no context of
// its own gets its deadline from its handle's MaxWait when it begins. The gate holds a request for
// at least one of its 10 ms polls, longer than this handle's 1 ms wait, so nats.go returns the
// deadline's error without sending: the call's candidate must end dropped, not fenced and confirmed
// by the next PONG, and must not stand for the same request sent after it, which alone is
// confirmed.
func TestALegacyCallHeldAtTheGatePastItsWaitConfirmsNothing(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	plain, err := admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plain.AddStream(&nats.StreamConfig{Name: "S", Subjects: []string{"s.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	conn, _ := tracedConnection(t, uri)
	short := tracedContext(t, conn, nats.MaxWait(time.Millisecond))
	if err := os.WriteFile(path+".gate", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	held := make(chan error, 1)
	go func() {
		_, err := short.StreamInfo("S")
		held <- err
	}()
	awaitHeld(t, path, 0)
	if err := os.Remove(path + ".gate"); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the held call to return", held); !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("the call held past its wait returned %v, want its deadline's error", err)
	}
	if _, err := tracedContext(t, conn, nats.MaxWait(5*time.Second)).StreamInfo("S"); err != nil {
		t.Fatal(err)
	}
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 2 || !candidates[0].Gated || ends[candidates[0].ID] != "dropped" || candidates[1].Gated || ends[candidates[1].ID] != "confirmed" {
		t.Fatalf("candidates %+v ending %v, want the held call's dropped and the next call's alone confirmed", candidates, ends)
	}
}

// TestATypedCallHeldAtTheGatePastItsTimeoutConfirmsNothing: a typed call whose context has no
// deadline takes its handle's DefaultTimeout, here 1 ms, when it begins. The gate holds its request
// for at least one of its 10 ms polls, so jetstream returns the deadline's error without sending:
// the call's candidate must end dropped, not fenced and confirmed by the next PONG, and must not
// stand for the same request sent after it, which alone is confirmed. It fails where the recorder
// leaves a typed call's timeout out of its deadline.
func TestATypedCallHeldAtTheGatePastItsTimeoutConfirmsNothing(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	plain, err := admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plain.AddStream(&nats.StreamConfig{Name: "S", Subjects: []string{"s.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	conn, _ := tracedConnection(t, uri)
	typed := func(opts ...jetstream.JetStreamOpt) jetstream.JetStream {
		inner, err := jetstream.New(conn, append(opts, TypedTrace(conn, opts)...)...)
		if err != nil {
			t.Fatal(err)
		}
		return JetStreamNew(inner)
	}
	short := typed(jetstream.WithDefaultTimeout(time.Millisecond))
	if err := os.WriteFile(path+".gate", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	held := make(chan error, 1)
	go func() {
		_, err := short.Stream(context.WithoutCancel(testwait.Context(t)), "S")
		held <- err
	}()
	awaitHeld(t, path, 0)
	if err := os.Remove(path + ".gate"); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the held call to return", held); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the call held past its timeout returned %v, want its deadline's error", err)
	}
	if _, err := typed().Stream(testwait.Context(t), "S"); err != nil {
		t.Fatal(err)
	}
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 2 || !candidates[0].Gated || ends[candidates[0].ID] != "dropped" || candidates[1].Gated || ends[candidates[1].ID] != "confirmed" {
		t.Fatalf("candidates %+v ending %v, want the held call's dropped and the next call's alone confirmed", candidates, ends)
	}
}

// TestATypedListingRefusedBeforeItsPublishIsNeverConfirmed: nats.go refuses the page request of a
// typed listing whose filter is past the max payload before it publishes it, and the listing ends
// with that error. The page's candidate is dropped. It fails where the end of a typed listing gives
// its requests no error, so a fence's PONG confirms a request never sent.
func TestATypedListingRefusedBeforeItsPublishIsNeverConfirmed(t *testing.T) {
	path := recorderFile(t)
	_, uri := testnats.Start(t)
	conn, _ := tracedConnection(t, uri)
	inner, err := jetstream.New(conn, TypedTrace(conn, nil)...)
	if err != nil {
		t.Fatal(err)
	}
	lister := JetStreamNew(inner).StreamNames(testwait.Context(t), jetstream.WithStreamListSubject(strings.Repeat("s", int(conn.MaxPayload())+1)))
	for name := range lister.Name() {
		t.Fatalf("the refused listing listed %s", name)
	}
	if err := lister.Err(); !errors.Is(err, nats.ErrMaxPayload) {
		t.Fatalf("the refused listing ended with %v, want the max payload's error", err)
	}
	candidates, ends := awaitEnded(t, path)
	if len(candidates) != 1 || ends[candidates[0].ID] != "dropped" {
		t.Fatalf("candidates %+v ending %v, want the refused page dropped", candidates, ends)
	}
}

// TestACanceledListingClosesOnceTheListingItForwardsHasEnded: a caller reads a typed listing's error
// once its channel closes, as internal/bus's read of the stream names does. Where the caller's
// context ends, the forwarded channel closes only once nats.go's own listing has closed and set its
// error, so the caller reads the context's error, not a nil that says the listing was whole. The
// listing stands in for nats.go's, which a test cannot hold between its context's end and its close.
// It fails where the forwarded channel closes as soon as the context ends.
func TestACanceledListingClosesOnceTheListingItForwardsHasEnded(t *testing.T) {
	ctx, cancel := context.WithCancel(testwait.Context(t))
	input, end := make(chan string), make(chan struct{})
	var listed error
	names, ended := forwardList(ctx, input, func() error { return listed }, &scope{})
	go func() {
		input <- "first"
		select {
		case input <- "second":
		case <-ctx.Done():
		}
		<-end
		listed = ctx.Err()
		close(input)
	}()
	if got := testwait.Receive(t, "the first name", names); got != "first" {
		t.Fatalf("forwarded %q, want first", got)
	}
	cancel()
	closedEarly := testwait.Holds(200*time.Millisecond, 10*time.Millisecond, func() bool {
		select {
		case _, open := <-names:
			return !open
		default:
			return false
		}
	})
	if closedEarly {
		t.Fatal("the forwarded listing closed while the listing it forwards still ran, before that listing set its error")
	}
	close(end)
	for range names {
	}
	if err := ended(); !errors.Is(err, context.Canceled) {
		t.Fatalf("the canceled listing ended with %v, want the context's error", err)
	}
}

// TestAPageHeldAtTheGatePastItsListingsDeadlineConfirmsNothing: a listing makes one context for all
// its pages when it begins, so a later page held at the gate past that context's end is never sent,
// though less than its handle's wait has passed since nats.go was about to send it. The page's
// candidate must end dropped, not fenced and confirmed by the next PONG, while its reply confirms the
// first page. It fails where the recorder counts a request's deadline from the moment nats.go is
// about to send it.
func TestAPageHeldAtTheGatePastItsListingsDeadlineConfirmsNothing(t *testing.T) {
	const wait = 2 * time.Second
	for _, typed := range []bool{false, true} {
		t.Run(fmt.Sprintf("typed=%t", typed), func(t *testing.T) {
			path := recorderFile(t)
			_, uri := testnats.Start(t)
			conn, _ := tracedConnection(t, uri)
			plain, err := conn.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			for i := range 257 {
				if _, err := plain.AddStream(&nats.StreamConfig{Name: fmt.Sprintf("S%d", i), Storage: nats.MemoryStorage}); err != nil {
					t.Fatal(err)
				}
			}
			var began time.Time
			var next func() bool
			if typed {
				opts := []jetstream.JetStreamOpt{jetstream.WithDefaultTimeout(wait)}
				inner, err := jetstream.New(conn, append(opts, TypedTrace(conn, opts)...)...)
				if err != nil {
					t.Fatal(err)
				}
				began = time.Now()
				infos := JetStreamNew(inner).ListStreams(context.Background()).Info()
				next = func() bool { _, open := <-infos; return open }
			} else {
				js := tracedContext(t, conn, nats.MaxWait(wait))
				began = time.Now()
				infos := js.Streams()
				next = func() bool { _, open := <-infos; return open }
			}
			if !next() {
				t.Fatal("the listing's first page listed no stream")
			}
			if err := os.WriteFile(path+".gate", nil, 0o600); err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "half the listing's wait to pass", func() (time.Duration, bool) {
				return time.Since(began), time.Since(began) > wait/2
			})
			listed := make(chan int, 1)
			go func() {
				n := 1
				for next() {
					n++
				}
				listed <- n
			}()
			awaitHeld(t, path, 2)
			testwait.Until(t, "the listing's own deadline to pass", func() (time.Duration, bool) {
				return time.Since(began), time.Since(began) > wait+wait/4
			})
			if err := os.Remove(path + ".gate"); err != nil {
				t.Fatal(err)
			}
			if n := testwait.Receive(t, "the listing to end", listed); n != 256 {
				t.Fatalf("listed %d streams, want the first page's 256", n)
			}
			candidates, ends := awaitEnded(t, path)
			if len(candidates) != 2 || candidates[0].Gated || ends[candidates[0].ID] != "confirmed" || !candidates[1].Gated || ends[candidates[1].ID] != "dropped" {
				t.Fatalf("candidates %+v ending %v, want the first page confirmed and the held page dropped", candidates, ends)
			}
		})
	}
}

// awaitHeld waits for a request to wait at the closed gate of the record file at path, and fails t
// where path then holds other than opened lines: a goroutine that sleeps in gated has found the
// gate standing, where one that only made the gate's lock file may not have looked yet.
func awaitHeld(t *testing.T, path string, opened int) {
	t.Helper()
	testwait.Until(t, "a request to wait at the closed gate", func() (struct{}, bool) {
		for _, stack := range strings.Split(string(allStacks()), "\n\n") {
			header, _, _ := strings.Cut(stack, "\n")
			if strings.Contains(header, "[sleep") && strings.Contains(stack, "siterecord.gated(") {
				return struct{}{}, true
			}
		}
		return struct{}{}, false
	})
	if lines := recorderLines(t, path); len(lines) != opened {
		t.Fatalf("the record held %v while the gate stood, want %d lines", lines, opened)
	}
}
