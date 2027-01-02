package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestFramesOfCountsDistinctDeliveriesWithoutHidingDuplicates(t *testing.T) {
	t.Parallel()
	mr, commits, _ := missedEventRun()
	reader := &liveFrames{}
	frame := func(at int64) liveFrame {
		return reader.frame(at, 502, []byte(`{"id":502,"issue_key":"ACME-1","type":"comment.created"}`), false)
	}
	frames := []liveFrame{frame(50), frame(51)}
	got := mr.framesOf(commits, frames, 2)
	want := mixFrames{Events: 2, Expected: 4, Got: 1, Missed: 3, OutOfOrder: 1, LastAt: time.Unix(0, 51).UTC(),
		MissedEvents: []effectsMissedEvent{
			{EventID: 501, Type: "deploy.recorded", Write: "POST /api/v1/deploys", SocketsOwed: 2},
			{EventID: 502, Type: "comment.created", Write: "POST /api/v1/issues/{key}/comments", SocketsOwed: 2, SocketsGot: 1},
		}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("duplicate on socket 0: frames %+v, want %+v", got, want)
	}
}

func TestSSEDashboardKeepsEachReadersActualIdentity(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "id: 501\ndata: {\"id\":501,\"issue_key\":\"ACME-1\",\"type\":\"comment.created\"}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	st := &step{cfg: runConfig{live: 2, dashboard: dashboardSSE, duration: time.Minute}, lg: newLogger("test", io.Discard)}
	st.mix = newMixRun(&mixSetup{}, st.lg)
	st.openWindow(time.Now())
	st.mix.writes.add(mixWrite{marker: 1, entry: "POST /api/v1/issues/{key}/comments", status: 201, inWindow: true,
		sent: st.winStart.UnixNano(), acked: st.winStart.UnixNano()})
	ctx, cancel := context.WithCancel(context.Background())
	d := st.startDashboard(ctx, srv.URL, nil)
	defer func() {
		cancel()
		d.wait()
	}()
	testwait.Until(t, "both SSE readers' frames", func() (string, bool) {
		n := len(d.frames.snapshot())
		return fmt.Sprintf("%d frames", n), n == 2
	})
	commits := []commitRow{{EventID: 501, Type: "comment.created", Marker: 1}}
	got := st.mix.framesOf(commits, d.frames.snapshot(), 2)
	if got.Expected != 2 || got.Got != 2 || got.Missed != 0 || len(got.MissedEvents) != 0 || got.OutOfOrder != 0 {
		t.Errorf("one event delivered on each SSE reader: frames %+v, want two distinct deliveries and no missing event", got)
	}
}

func TestPhaseReplayStartsNoUnmultipliedTraffic(t *testing.T) {
	t.Parallel()
	for _, copies := range []int{1, 2} {
		t.Run(fmt.Sprint(copies), func(t *testing.T) {
			s := mixTestSetup(t, mixReplayOptions{phaseCopies: copies, rate: 360, sessions: 1})
			if s.liveSockets != 0 || s.docSockets != 0 || s.liveOpens != nil || len(s.sockets) != 0 {
				t.Errorf("phase plans dashboard traffic: %d live sockets, %d document sockets, live opens %+v, sockets %+v",
					s.liveSockets, s.docSockets, s.liveOpens, s.sockets)
			}
			var calls atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if websocket.IsWebSocketUpgrade(r) {
					conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if err != nil {
						return
					}
					defer func() { _ = conn.Close() }()
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
					_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"events_start","sub":"events","since":"","replay_complete":true}`))
					for {
						if _, _, err := conn.ReadMessage(); err != nil {
							return
						}
					}
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer srv.Close()
			st := &step{cfg: runConfig{live: s.liveSockets, duration: 50 * time.Millisecond, rngSeed: 1},
				lg: newLogger("test", io.Discard), ids: s.sessionIDs()}
			st.cfg.ep.dispatch = srv.URL
			st.mix = newMixRun(s, st.lg)
			st.openWindow(time.Now())
			ctx, cancel := context.WithCancel(context.Background())
			liveURL := "ws" + strings.TrimPrefix(srv.URL, "http")
			d := st.startDashboard(ctx, liveURL, newAPI(srv.URL, "", 4))
			docs := st.startDocSockets(ctx)
			messages := st.startMessages(ctx, newAPI(srv.URL, "", 4))
			<-st.startLiveOpens(ctx, d, &requestLoad{recs: newCollector[reqRec](16)})
			messages.Wait()
			cancel()
			docs.Wait()
			d.wait()
			if got := calls.Load(); got != 0 {
				t.Errorf("phase sent %d dashboard or message requests, want none", got)
			}
			if st.mix.messages.Sessions != 0 || st.mix.msgSent.Load() != 0 {
				t.Errorf("phase planned %+v and sent %d one-off messages", st.mix.messages, st.mix.msgSent.Load())
			}
		})
	}
}

func TestNormalMixStillSendsSessionMessages(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/agents/session-1/messages" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	st := &step{cfg: runConfig{duration: 50 * time.Millisecond, rngSeed: 1}, ids: []string{"session-1"},
		lg: newLogger("test", io.Discard)}
	st.mix = newMixRun(&mixSetup{}, st.lg)
	st.openWindow(time.Now())
	st.startMessages(context.Background(), newAPI(srv.URL, "", 4)).Wait()
	if calls.Load() != 1 || st.mix.msgSent.Load() != 1 || st.mix.msgOK.Load() != 1 || st.mix.messages.Sessions != 1 {
		t.Errorf("normal mix: %d calls, %d sent, %d OK, %d message sessions; want one of each",
			calls.Load(), st.mix.msgSent.Load(), st.mix.msgOK.Load(), st.mix.messages.Sessions)
	}
}

func TestTheRequestsOutsideTheMixGoToTheNewAddresses(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		served routeSet
		want   []string
	}{
		"old": {nil, []string{"POST /api/v1/issues/FIXT-1/status-change", "POST /api/v1/issues/FIXT-1/claim", "POST /api/v1/agents/pane%2F1/messages"}},
		"new": {newRouteSet(newMounts()...), []string{"PATCH /api/v2/issues/FIXT-1", "PUT /api/v2/issues/FIXT-1/claim", "POST /api/v2/agents/pane%2F1/messages"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var seen []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				mu.Lock()
				defer mu.Unlock()
				if len(seen) == 0 && !strings.Contains(string(body), `"dry_run":true`) {
					t.Errorf("the dry run of a close sent %s, which would close the issue", body)
				}
				seen = append(seen, r.Method+" "+r.URL.EscapedPath())
				_, _ = io.WriteString(w, "{}")
			}))
			defer srv.Close()
			ctx, a := t.Context(), newAPI(srv.URL, "", 4)
			s := &mixSetup{opt: mixReplayOptions{served: c.served}}
			person := mixRequest{caller: mixPersonKind, who: who{person: "person-0"}}
			if refusal, err := s.dryRunClose(ctx, a, mixCloseIssue{key: "FIXT-1", caller: person}); err != nil || refusal != "" {
				t.Errorf("the dry run of a close gave %q, %v", refusal, err)
			}
			if err := claimAsPerson(ctx, a, c.served, "FIXT-1", []string{"person-0"}); err != nil {
				t.Error(err)
			}
			st := &step{cfg: runConfig{duration: 50 * time.Millisecond, rngSeed: 1}, ids: []string{"pane/1"}, lg: newLogger("test", io.Discard)}
			st.mix = newMixRun(s, st.lg)
			st.openWindow(time.Now())
			st.startMessages(ctx, a).Wait()
			if !slices.Equal(seen, c.want) {
				t.Errorf("the server saw %q, want %q", seen, c.want)
			}
		})
	}
}

// A run of one entry of the mix alone (-mix-only) sends that entry and no message to a session.
func TestAMixOfOneEntrySendsNoSessionMessages(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	st := &step{cfg: runConfig{duration: 50 * time.Millisecond, rngSeed: 1}, ids: []string{"session-1"},
		lg: newLogger("test", io.Discard)}
	st.mix = newMixRun(&mixSetup{opt: mixReplayOptions{only: "GET /api/v2/issues/{key}"}}, st.lg)
	st.openWindow(time.Now())
	st.startMessages(context.Background(), newAPI(srv.URL, "", 4)).Wait()
	if calls.Load() != 0 || st.mix.msgSent.Load() != 0 || st.mix.messages.Sessions != 0 {
		t.Errorf("-mix-only: %d calls, %d sent, %d message sessions; want none", calls.Load(), st.mix.msgSent.Load(), st.mix.messages.Sessions)
	}
}
