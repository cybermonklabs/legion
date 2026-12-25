package main

import (
	"context"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestSocketJitterRepeatsNoScheduleDraws: under one -rng-seed, each live socket's reconnect
// jitter draws on a stream no schedule of the step draws. Socket 1's jitter repeats none of the
// numbers the event schedule draws, nor socket 2's those of the request schedule, as they did
// when socket i drew stream i.
func TestSocketJitterRepeatsNoScheduleDraws(t *testing.T) {
	t.Parallel()
	mix, err := parseEventMix(defaultEventMix)
	if err != nil {
		t.Fatal(err)
	}
	routes, err := loadRouteMix("")
	if err != nil {
		t.Fatal(err)
	}
	cfg := runConfig{sessions: 4, events: 40, requests: 100, warmup: time.Second, duration: 10 * time.Second,
		mix: mix, loopMix: mix, routes: routes, human: 0.1, rngSeed: 5, seedPath: "/loadtest/seed.json"}
	st := newStep(cfg, planFixtureSeed(8), log.New(io.Discard, "", 0), 0)
	st.openWindow(time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC))
	d := st.startDashboard(context.Background(), "", nil)
	defer d.wait()

	drawn := func(stream uint64, rate float64) map[uint64]bool {
		out := map[uint64]bool{}
		openLoopPlan(st.cfg.rngSeed, stream, st.ratePlan(rate), st.winStart, st.winEnd, func(r *rand.Rand, _ time.Time, _ bool) bool {
			out[r.Uint64()] = true
			return len(out) < 64
		})
		return out
	}
	p := st.pops[0]
	schedules := []struct {
		name  string
		drawn map[uint64]bool
	}{{"event schedule", drawn(p.eventStream, p.events)}, {"request schedule", drawn(p.requestStream, p.requests)}}
	for i := range 8 {
		jitter := d.sockets.jitter(i)
		repeats := make([]int, len(schedules))
		for range 256 {
			x := jitter.Uint64()
			for k, s := range schedules {
				if s.drawn[x] {
					repeats[k]++
				}
			}
		}
		for k, s := range schedules {
			if repeats[k] > 0 {
				t.Errorf("socket %d's reconnect jitter repeats %d of the %d numbers the %s draws under -rng-seed %d",
					i, repeats[k], len(s.drawn), s.name, cfg.rngSeed)
			}
		}
	}
}

// TestALiveOpenIsSentOnceItsUpgradeIsWritten: an open whose upgrade request the server reads and
// holds unanswered until a later open of its viewer slot has subscribed, which cancels it, counts
// as sent once and records no request outcome, and the later open counts as sent once and records
// its 101; an open whose dial is refused before it writes the request counts as not sent and
// records its failure. Neither set of sockets is given a dialer that marks the write.
func TestALiveOpenIsSentOnceItsUpgradeIsWritten(t *testing.T) {
	t.Parallel()
	type openCalls struct{ sent, dialed, status atomic.Int64 }
	replace := func(ctx context.Context, s *liveSockets, wg *sync.WaitGroup, c *openCalls) {
		s.replace(ctx, wg, func() { c.sent.Add(1) }, func(_, _ int64, status int, _ error) {
			c.dialed.Add(1)
			c.status.Store(int64(status))
		}, func(int) {})
	}
	ended := func(t *testing.T, what string, wg *sync.WaitGroup) {
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		testwait.Receive(t, what, done)
	}

	t.Run("an upgrade held until a later open of its slot subscribes", func(t *testing.T) {
		t.Parallel()
		held, release := make(chan struct{}), make(chan struct{})
		var upgrades atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if upgrades.Add(1) == 1 {
				close(held)
				<-release
				return
			}
			conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			for _, frame := range []string{
				`{"type":"events_start","sub":"events","since":"","replay_complete":true}`,
				`{"type":"event","sub":"events","id":"1","event":{"id":1}}`,
			} {
				if err := conn.WriteMessage(websocket.TextMessage, []byte(frame)); err != nil {
					return
				}
			}
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}))
		defer srv.Close()
		releaseHeld := sync.OnceFunc(func() { close(release) })
		defer releaseHeld()
		url, err := liveSocketURL(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		framed := make(chan struct{})
		onFrame := sync.OnceFunc(func() { close(framed) })
		sockets := &liveSockets{url: url, retry: time.Second, standing: 1, frame: func(liveFrame) { onFrame() }}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var wg sync.WaitGroup
		var cancelled, later openCalls
		replace(ctx, sockets, &wg, &cancelled)
		testwait.Receive(t, "the server to read the first open's upgrade and hold it", held)
		replace(ctx, sockets, &wg, &later)
		testwait.Receive(t, "the later open of the slot to subscribe and read a frame", framed)
		releaseHeld()
		cancel()
		ended(t, "both opens to end", &wg)
		if got := cancelled.sent.Load(); got != 1 {
			t.Errorf("the open whose written upgrade a later open of its slot cancelled counts as sent %d times, want once", got)
		}
		if got := cancelled.dialed.Load(); got != 0 {
			t.Errorf("the cancelled open recorded %d request outcomes, the last %d, want none", got, cancelled.status.Load())
		}
		if later.sent.Load() != 1 || later.dialed.Load() != 1 || later.status.Load() != http.StatusSwitchingProtocols {
			t.Errorf("the later open counts as sent %d times and recorded %d outcomes, the last %d; want once, one and 101",
				later.sent.Load(), later.dialed.Load(), later.status.Load())
		}
	})

	t.Run("a dial refused before it writes", func(t *testing.T) {
		t.Parallel()
		refusing, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		url, err := liveSocketURL("http://" + refusing.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		if err := refusing.Close(); err != nil {
			t.Fatal(err)
		}
		sockets := &liveSockets{url: url, retry: time.Second, standing: 1, frame: func(liveFrame) {}}
		var wg sync.WaitGroup
		var refused openCalls
		replace(t.Context(), sockets, &wg, &refused)
		ended(t, "the refused open to end", &wg)
		if refused.sent.Load() != 0 || refused.dialed.Load() != 1 || refused.status.Load() != 0 {
			t.Errorf("the refused open counts as sent %d times and recorded %d outcomes, the last %d; want none, one and no status",
				refused.sent.Load(), refused.dialed.Load(), refused.status.Load())
		}
	})
}
