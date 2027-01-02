package main

import (
	"context"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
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

func TestALiveOpenIsSentOnceItsUpgradeIsWritten(t *testing.T) {
	t.Parallel()
	type openCalls struct {
		sent, dialed, status atomic.Int64
		writeAfter, readAt   atomic.Int64
		load                 *requestLoad
	}
	replace := func(ctx context.Context, s *liveSockets, wg *sync.WaitGroup, c *openCalls) {
		c.load = &requestLoad{recs: newCollector[reqRec](1)}
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			GotConn:              func(httptrace.GotConnInfo) { c.writeAfter.Store(time.Now().UnixNano()) },
			GotFirstResponseByte: func() { c.readAt.Store(time.Now().UnixNano()) },
		})
		s.replace(ctx, wg, func(wrote int64) {
			c.sent.Add(1)
			c.load.sends.record(wrote)
		}, func(start, end int64, status int, _ error) {
			c.dialed.Add(1)
			c.status.Store(int64(status))
			c.load.recs.add(reqRec{route: "GET /ws/live", at: start, latency: time.Duration(end - start),
				status: status, transport: status == 0, tolerated: status == http.StatusSwitchingProtocols})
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
		url, err := liveSocketURL(srv.URL, liveSocketDevBuild)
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
		cancelledSends, laterSends := cancelled.load.sends.snapshot(), later.load.sends.snapshot()
		if cancelledSends.latest < cancelled.writeAfter.Load() || cancelledSends.latest >= cancelled.readAt.Load() {
			t.Errorf("held upgrade write %d, want within [%d, %d] despite cancellation before its delayed answer",
				cancelledSends.latest, cancelled.writeAfter.Load(), cancelled.readAt.Load())
		}
		if laterSends.latest < later.writeAfter.Load() || laterSends.latest > later.readAt.Load() {
			t.Errorf("replacing upgrade write %d, want within [%d, %d], before the subscription and later frames",
				laterSends.latest, later.writeAfter.Load(), later.readAt.Load())
		}
		outcomes := append(cancelled.load.recs.snapshot(), later.load.recs.snapshot()...)
		sends := requestSendSnapshot{count: cancelledSends.count + laterSends.count, latest: max(cancelledSends.latest, laterSends.latest)}
		sum := summarizeRequests(outcomes, sends, 0, nil, 2, 1)
		if sum.Sent != 2 || sum.Answered != 1 || sum.OK2xx != 0 || sum.Routes["GET /ws/live"].Tolerated != 1 {
			t.Errorf("held and replacing opens summarized %+v, want two sends, one answered/tolerated 101 and no 2xx", sum)
		}
		if sum.LastSent == nil || sum.LastSent.UnixNano() != laterSends.latest {
			t.Errorf("both opens' last send %v, want the replacing upgrade's actual write %d", sum.LastSent, laterSends.latest)
		}
	})

	t.Run("a dial refused before it writes", func(t *testing.T) {
		t.Parallel()
		refusing, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		url, err := liveSocketURL("http://"+refusing.Addr().String(), liveSocketDevBuild)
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
		sum := summarizeRequests(refused.load.recs.snapshot(), refused.load.sends.snapshot(), 0, nil, 1, 1)
		if sum.Sent != 0 || sum.LastSent != nil || sum.Answered != 0 || sum.Routes["GET /ws/live"].TransportErrors != 1 || sum.LatencyMs.N != 1 {
			t.Errorf("refused open summarized %+v, want no send or last-write time and one transport outcome/latency", sum)
		}
	})
}

type slowReturn struct {
	net.Conn
	wait func()
}

func (c slowReturn) Write(b []byte) (int, error) {
	c.wait()
	return len(b), nil
}

func TestTheLastSentOpenIsTheLastToWriteItsUpgrade(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var opens sync.WaitGroup
		var sends requestSendTally
		open := func(returnsAfter time.Duration) {
			opens.Go(func() {
				wrote := new(upgradeWrite)
				if _, err := (writeMarkedConn{Conn: slowReturn{wait: func() { time.Sleep(returnsAfter) }}, wrote: wrote}).Write([]byte("GET /ws/live HTTP/1.1\r\n\r\n")); err != nil {
					t.Errorf("write the upgrade: %v", err)
				}
				sends.record(wrote.freeze())
			})
		}
		open(2 * time.Second)
		time.Sleep(time.Second)
		last := time.Now().UnixNano()
		open(0)
		opens.Wait()
		if got := sends.snapshot(); got.count != 2 || got.latest != last {
			t.Errorf("%d opens sent, the last %v after the later write; want 2 and the later write's own time, though the earlier write returned after it",
				got.count, time.Duration(got.latest-last))
		}
	})
}
