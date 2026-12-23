package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestLiveSocketsFollowTheEventsView(t *testing.T) {
	const nonce = 42
	const run = `,"created_at":"2026-10-27T05:00:00.123456789Z","payload":{"body":"`
	event := func(id int, extra string) string {
		return fmt.Sprintf(`{"type":"event","sub":"events","id":"%d","event":{"id":%d,"type":"comment.created"%s}}`, id, id, extra)
	}
	first := []string{
		`{"type":"events_start","sub":"events","since":"40","replay_complete":true}`,
		`{"type":"heartbeat"}`,
		event(41, run+markerTag(nonce, 1234)+` hello"}`),
		`{"type":"event","sub":"timeline","id":"99","event":{"id":99}}`,
		event(40, run+markerTag(nonce+1, 1234)+`"}`),
		`{"type":"ended","sub":"events","reason":"behind"}`,
	}
	next := []string{`{"type":"events_start","sub":"events","replay_complete":false}`, event(42, "")}
	newSocket := []string{`{"type":"events_start","sub":"events","replay_complete":true}`, event(39, "")}
	type subscribe struct {
		Type string `json:"type"`
		Sub  string `json:"sub"`
		View struct {
			Kind string `json:"kind"`
		} `json:"view"`
		Resume *struct {
			Since string `json:"since"`
		} `json:"resume"`
	}
	for _, tc := range []struct {
		name    string
		since   int64
		batches [][]string
		resumes []string
		starts  []bool
		frames  []liveFrame
	}{
		{
			name: "resubscribe after ending", since: 40, batches: [][]string{first, next}, resumes: []string{"40", "41"}, starts: []bool{true, false},
			frames: []liveFrame{
				{id: 41, marker: 1234, bytes: int64(len(first[2])), created: time.Date(2026, 10, 27, 5, 0, 0, 123456789, time.UTC).UnixNano()},
				{id: 40, bytes: int64(len(first[4])), outOfOrder: true, created: time.Date(2026, 10, 27, 5, 0, 0, 123456789, time.UTC).UnixNano()},
				{id: 42, bytes: int64(len(next[1]))},
			},
		},
		{
			name: "new socket starts at the head", batches: [][]string{newSocket}, resumes: []string{""}, starts: []bool{true},
			frames: []liveFrame{{id: 39, bytes: int64(len(newSocket[1]))}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := make(chan error, 1)
			upgrader := websocket.Upgrader{EnableCompression: true}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/ws/live" || r.URL.Query().Get("web_build") != "dev" {
					http.NotFound(w, r)
					served <- fmt.Errorf("unexpected live request %s", r.URL)
					return
				}
				conn, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					served <- err
					return
				}
				defer conn.Close()
				deadline := time.Now().Add(5 * time.Second)
				_ = conn.SetReadDeadline(deadline)
				_ = conn.SetWriteDeadline(deadline)
				for i, batch := range tc.batches {
					var frame subscribe
					if err := conn.ReadJSON(&frame); err != nil {
						served <- err
						return
					}
					resume := ""
					if frame.Resume != nil {
						resume = frame.Resume.Since
					}
					if frame.Type != "subscribe" || frame.Sub != "events" || frame.View.Kind != "events" || resume != tc.resumes[i] || (frame.Resume != nil) != (tc.resumes[i] != "") {
						served <- fmt.Errorf("subscribe %d: %+v with resume %q, want events view with resume %q", i, frame, resume, tc.resumes[i])
						return
					}
					for _, data := range batch {
						if err := conn.WriteMessage(websocket.TextMessage, []byte(data)); err != nil {
							served <- err
							return
						}
					}
				}
				served <- conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(4001, "max age"), deadline)
			}))
			defer server.Close()
			address, err := liveSocketURL(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			conn, _, err := websocket.DefaultDialer.Dial(address, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			arrived := time.Unix(1_700_000_000, 17)
			var starts []bool
			var frames []liveFrame
			gotBytes, readErr := readLive(conn, nonce, tc.since, func() time.Time { return arrived }, func(at int64, complete bool) {
				if at != arrived.UnixNano() {
					t.Errorf("subscription start arrived at %d, want %d", at, arrived.UnixNano())
				}
				starts = append(starts, complete)
			}, func(frame liveFrame) { frames = append(frames, frame) })
			if err := <-served; err != nil {
				t.Fatal(err)
			}
			if !websocket.IsCloseError(readErr, 4001) {
				t.Fatalf("socket ended with %v, want the server's max-age close", readErr)
			}
			if !slices.Equal(starts, tc.starts) {
				t.Errorf("observed replay-complete markers %v, want %v", starts, tc.starts)
			}
			for i := range tc.frames {
				tc.frames[i].at = arrived.UnixNano()
			}
			if !slices.Equal(frames, tc.frames) {
				t.Errorf("observed event frames %+v, want %+v", frames, tc.frames)
			}
			var wantBytes int64
			for _, batch := range tc.batches {
				for _, data := range batch {
					wantBytes += int64(len(data))
				}
			}
			if gotBytes != wantBytes {
				t.Errorf("counted %d bytes, want %d including non-event messages", gotBytes, wantBytes)
			}
		})
	}
}

func TestLiveSocketURL(t *testing.T) {
	for in, want := range map[string]string{
		"http://127.0.0.1:18777":     "ws://127.0.0.1:18777/ws/live?web_build=dev",
		"https://dispatch.example": "wss://dispatch.example/ws/live?web_build=dev",
	} {
		if got, err := liveSocketURL(in); err != nil || got != want {
			t.Errorf("liveSocketURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := liveSocketURL("ftp://example.test"); err == nil {
		t.Error("a non-HTTP endpoint was accepted")
	}
}

func TestSummarizeLive(t *testing.T) {
	const ms = int64(time.Millisecond)
	writes := []writeRec{
		{Marker: 1, Kind: kindComment, InWindow: true, Response: 1100 * ms, Status: 201},
		{Marker: 2, Kind: kindEdit, InWindow: true, Response: 32000 * ms, TransportErr: "context deadline exceeded"},
		{Marker: 3, Kind: kindComment, InWindow: false, Response: 20 * ms, Status: 201},
	}
	commits := []commitRow{
		{EventID: 10, Type: "comment.created", Marker: 1},
		{EventID: 11, Type: "artifact.version", Marker: 1},
		{EventID: 20, Type: "artifact.version", Marker: 2},
		{EventID: 30, Type: "comment.created", Marker: 3},
	}
	frames := []liveFrame{
		{at: 1150 * ms, id: 10, marker: 1, created: 1040 * ms},
		{at: 1160 * ms, id: 11, marker: 1, created: 1040 * ms},
		{at: 2600 * ms, id: 20, marker: 2, created: 2500 * ms},
		{at: 2610 * ms, id: 30, marker: 3, created: 2500 * ms, outOfOrder: true},
		{at: 2700 * ms, id: 31},
		{at: 9000 * ms, id: 10, marker: 1, created: 1040 * ms, replay: true},
	}
	got := summarizeLive(frames, writes, commits)
	if got.Frames != 6 || got.OrderViolations != 1 {
		t.Fatalf("frames %d order violations %d, want 6 and 1", got.Frames, got.OrderViolations)
	}
	if want := (stat{N: 4, P50: 110, P90: 110, P99: 110, Max: 120}); got.FrameMsFromCreatedAt != want {
		t.Errorf("created-to-delivery summary %+v, want %+v", got.FrameMsFromCreatedAt, want)
	}
	if want := (stat{N: 1, P50: 50, P90: 50, P99: 50, Max: 50}); got.FrameMsFromWriteResponse != want {
		t.Errorf("response-to-delivery summary %+v, want %+v", got.FrameMsFromWriteResponse, want)
	}
}

func TestNewSummaryNamesNoLiveTransport(t *testing.T) {
	doc, err := json.Marshal(summarizeLive(nil, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	var live map[string]json.RawMessage
	if err := json.Unmarshal(doc, &live); err != nil {
		t.Fatal(err)
	}
	if got := live["transport"]; got != nil {
		t.Errorf("summary reports unobserved transport %q", got)
	}
}
