package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/testwait"
)

// On the first connection, each viewer gets one event and the server ends the
// feed. A second connection proves the client finished reading that feed.
func dashboardFixture(t *testing.T, path string) (*httptest.Server, <-chan string) {
	t.Helper()
	const event = `{"id":41,"type":"comment.created","created_at":"2026-10-27T05:00:00Z","payload":{"body":"lgm0000000421234x"}}`
	redialed := make(chan string, 2)
	var mu sync.Mutex
	visits := make(map[string]int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		viewer := r.Header.Get("X-Dispatch-User")
		var visit int
		if viewer == "viewer-0" || viewer == "viewer-1" {
			mu.Lock()
			visits[viewer]++
			visit = visits[viewer]
			mu.Unlock()
		} else if viewer != "viewer-probe" {
			t.Errorf("unexpected dashboard viewer %q", viewer)
			http.Error(w, "not a fixture viewer", http.StatusUnauthorized)
			return
		}
		if path == "/ws/live" {
			upgrader := websocket.Upgrader{EnableCompression: true}
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			if visit == 0 {
				return // The probe only needs to open the socket.
			}
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			if visit == 1 {
				if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"events_start","sub":"events","since":"40","replay_complete":false}`)); err != nil {
					return
				}
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"event","sub":"events","id":"41","event":`+event+`}`))
				return
			}
			if visit == 2 {
				redialed <- viewer
			}
			_, _, _ = conn.ReadMessage()
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if visit == 1 {
			_, _ = fmt.Fprintf(w, "id: 41\nevent: comment.created\ndata: %s\n\n", event)
			return
		}
		if visit == 2 {
			redialed <- viewer
		}
		if visit != 0 {
			<-r.Context().Done()
		}
	}))
	t.Cleanup(srv.Close)
	return srv, redialed
}

func TestDashboardChoice(t *testing.T) {
	for _, tc := range []struct{ path, kind string }{{"/ws/live", "live"}, {"/api/v1/events", "sse"}} {
		t.Run(tc.kind, func(t *testing.T) {
			srv, redialed := dashboardFixture(t, tc.path)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			kind, url, err := probeDashboard(ctx, srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			wantURL := srv.URL + tc.path
			if tc.kind == "live" {
				wantURL = "ws://" + strings.TrimPrefix(srv.URL, "http://") + tc.path + "?web_build=dev"
			}
			if kind != tc.kind || url != wantURL {
				t.Fatalf("probe chose %s on %s, want %s on %s", kind, url, tc.kind, wantURL)
			}
			start := time.Now()
			st := step{cfg: runConfig{live: 2, dashboard: kind}, nonce: 42,
				winStart: start.Add(-time.Minute), winEnd: start.Add(time.Minute)}
			ds := st.startDashboard(ctx, url, nil)
			stop := sync.OnceFunc(func() { cancel(); ds.wait() })
			defer stop()
			a := testwait.Receive(t, "a dashboard tab to read its first feed and redial", redialed)
			b := testwait.Receive(t, "the other dashboard tab to read its first feed and redial", redialed)
			stop()
			if a == b {
				t.Fatalf("only %s redialed, want both tabs", a)
			}
			frames := ds.frames.snapshot()
			if len(frames) != 2 {
				t.Fatalf("%d frames from two %s feeds, want 2", len(frames), kind)
			}
			for _, frame := range frames {
				if frame.id != 41 || frame.marker != 1234 || frame.at == 0 {
					t.Errorf("frame %+v: want event 41 with run marker 1234 and an arrival time", frame)
				}
			}
		})
	}
	t.Run("neither", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(http.NotFound))
		defer srv.Close()
		if _, _, err := probeDashboard(t.Context(), srv.URL); err == nil || !strings.Contains(err.Error(), "serves no dashboard stream") {
			t.Fatalf("probe error = %v, want refusal when neither stream exists", err)
		}
	})
}
