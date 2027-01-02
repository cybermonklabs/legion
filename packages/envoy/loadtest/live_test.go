package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestLiveSocketsFollowTheEventsView(t *testing.T) {
	const nonce = 42
	event := func(id int, extra string) string {
		return fmt.Sprintf(`{"type":"event","sub":"events","id":"%d","event":{"id":%d,"type":"comment.created"%s}}`, id, id, extra)
	}
	first := []string{
		`{"type":"events_start","sub":"events","since":"40","replay_complete":false}`,
		`{"type":"heartbeat"}`,
		event(41, `,"created_at":"2026-10-27T05:00:00.123456789Z","payload":{"body":"`+markerTag(nonce, 1234)+` hello"}`),
		`{"type":"event","sub":"timeline","id":"99","event":{"id":99}}`,
		event(40, `,"created_at":"2026-10-27T05:00:01Z","payload":{"body":"`+markerTag(nonce+1, 1234)+`"}`),
		`{"type":"ended","sub":"events","reason":"behind"}`,
	}
	afterResubscribe := []string{
		`{"type":"events_start","sub":"events","since":"41","replay_complete":false}`,
		event(42, ""),
	}
	second := []string{
		`{"type":"events_start","sub":"events","since":"38","replay_complete":false}`,
		event(39, `,"created_at":"2026-10-27T05:00:02Z"`),
	}
	var sent int64
	for _, batch := range [][]string{first, afterResubscribe, second} {
		for _, msg := range batch {
			sent += int64(len(msg))
		}
	}

	var mu sync.Mutex
	var subscribes [][]byte
	var viewers []string
	upgrader := websocket.Upgrader{EnableCompression: true}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/ws/live" || req.URL.Query().Get("web_build") != "dev" {
			http.NotFound(w, req)
			return
		}
		conn, err := upgrader.Upgrade(w, req, nil)
		if err != nil {
			t.Errorf("upgrade live socket: %v", err)
			return
		}
		defer conn.Close()
		mu.Lock()
		viewers = append(viewers, req.Header.Get("X-Dispatch-User"))
		socket := len(viewers)
		mu.Unlock()
		reply := func(batch []string) bool {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				t.Errorf("read subscribe: %v", err)
				return false
			}
			mu.Lock()
			subscribes = append(subscribes, msg)
			mu.Unlock()
			for _, frame := range batch {
				if err := conn.WriteMessage(websocket.TextMessage, []byte(frame)); err != nil {
					t.Errorf("send live frame: %v", err)
					return false
				}
			}
			return true
		}
		switch socket {
		case 1:
			if reply(first) && reply(afterResubscribe) {
				if err := conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(4001, "max age"), time.Now().Add(time.Second)); err != nil {
					t.Errorf("send max-age close: %v", err)
				}
			}
		case 2:
			if reply(second) {
				_, _, _ = conn.ReadMessage()
			}
		default:
			t.Errorf("unexpected connection %d", socket)
		}
	}))
	defer srv.Close()
	address, err := liveSocketURL(srv.URL, liveSocketDevBuild)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	frames := make(chan liveFrame, 16)
	sockets := &liveSockets{
		url: address, dialer: websocket.Dialer{EnableCompression: true}, nonce: nonce,
		frame: func(frame liveFrame) {
			select {
			case frames <- frame:
			case <-ctx.Done():
			}
		},
	}
	done := make(chan struct{})
	before := time.Now().UnixNano()
	go func() {
		defer close(done)
		sockets.run(ctx, 0)
	}()
	defer func() {
		cancel()
		<-done
	}()
	var got []liveFrame
	for len(got) < 4 {
		select {
		case f := <-frames:
			got = append(got, f)
		case <-done:
			t.Fatalf("socket driver stopped after %d frames, want four after redial", len(got))
		case <-ctx.Done():
			t.Fatalf("received %+v, want four event frames after redial", got)
		}
	}
	cancel()
	<-done
	after := time.Now().UnixNano()

	for i, want := range []liveFrame{
		{id: 41, created: time.Date(2026, 10, 27, 5, 0, 0, 123456789, time.UTC).UnixNano(), marker: 1234, bytes: int64(len(first[2]))},
		{id: 40, created: time.Date(2026, 10, 27, 5, 0, 1, 0, time.UTC).UnixNano(), outOfOrder: true, bytes: int64(len(first[4]))},
		{id: 42, bytes: int64(len(afterResubscribe[1]))},
		{id: 39, created: time.Date(2026, 10, 27, 5, 0, 2, 0, time.UTC).UnixNano(), bytes: int64(len(second[1]))},
	} {
		frame := got[i]
		if frame.at < before || frame.at > after {
			t.Errorf("frame %d arrived at %d, outside [%d, %d]", i, frame.at, before, after)
		}
		frame.at = 0
		if frame != want {
			t.Errorf("event frame %d = %+v, want %+v", i, frame, want)
		}
	}
	if len(frames) != 0 {
		t.Errorf("%d extra event frames after the four expected ones", len(frames))
	}
	if got := sockets.bytes.Load(); got != sent {
		t.Errorf("driver counted %d bytes, want all %d message bytes", got, sent)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(viewers, []string{"viewer-0", "viewer-0"}) {
		t.Errorf("socket viewers = %q, want viewer-0 on both connections", viewers)
	}
	if len(subscribes) != 3 {
		t.Fatalf("received %d subscriptions, want 3: one per socket and one after ended", len(subscribes))
	}
	for _, msg := range subscribes {
		var frame map[string]any
		if err := json.Unmarshal(msg, &frame); err != nil {
			t.Fatalf("decode subscription: %v", err)
		}
		view, _ := frame["view"].(map[string]any)
		if len(frame) != 3 || frame["type"] != "subscribe" || frame["sub"] != "events" || len(view) != 1 || view["kind"] != "events" {
			t.Errorf("subscription = %s, want only type, sub and the events view (no resume)", msg)
		}
	}
}

func TestReadLiveResumesAfterTheLastEventAndReportsReplayCompletion(t *testing.T) {
	batches := [2][]string{
		{
			`{"type":"events_start","sub":"events","since":"40","replay_complete":true}`,
			`{"type":"event","sub":"events","id":"41","event":{"id":41}}`,
			`{"type":"event","sub":"events","id":"40","event":{"id":40}}`,
			`{"type":"ended","sub":"events","reason":"behind"}`,
		},
		{`{"type":"events_start","sub":"events","since":"41","replay_complete":false}`},
	}
	type result struct {
		since [2]string
		err   error
	}
	served := make(chan result, 1)
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var observed result
		defer func() { served <- observed }()
		conn, err := upgrader.Upgrade(w, req, nil)
		if err != nil {
			observed.err = err
			return
		}
		defer conn.Close()
		deadline := time.Now().Add(5 * time.Second)
		_ = conn.SetReadDeadline(deadline)
		_ = conn.SetWriteDeadline(deadline)
		for i, batch := range batches {
			var subscription struct {
				Resume struct {
					Since string `json:"since"`
				} `json:"resume"`
			}
			if err := conn.ReadJSON(&subscription); err != nil {
				observed.err = fmt.Errorf("read subscription %d: %w", i, err)
				return
			}
			observed.since[i] = subscription.Resume.Since
			for _, message := range batch {
				if err := conn.WriteMessage(websocket.TextMessage, []byte(message)); err != nil {
					observed.err = fmt.Errorf("write feed batch %d: %w", i, err)
					return
				}
			}
		}
		observed.err = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(4001, "max age"), deadline)
	}))
	defer srv.Close()
	address, err := liveSocketURL(srv.URL, liveSocketDevBuild)
	if err != nil {
		t.Fatal(err)
	}
	conn, _, err := websocket.DefaultDialer.Dial(address, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

	at := time.Unix(1_700_000_000, 17)
	type start struct {
		at       int64
		complete bool
	}
	var starts []start
	var ids []int64
	_, readErr := readLive(conn, 42, 40, func() time.Time { return at },
		func(ns int64, complete bool) { starts = append(starts, start{ns, complete}) },
		func(frame liveFrame) { ids = append(ids, frame.id) })
	observed := <-served
	if observed.err != nil {
		t.Fatal(observed.err)
	}
	if !websocket.IsCloseError(readErr, 4001) {
		t.Errorf("socket ended with %v, want the server's max-age close", readErr)
	}
	if want := [2]string{"40", "41"}; observed.since != want {
		t.Errorf("subscribe resume IDs = %q, want %q", observed.since, want)
	}
	if want := []start{{at.UnixNano(), true}, {at.UnixNano(), false}}; !slices.Equal(starts, want) {
		t.Errorf("subscription starts = %+v, want %+v", starts, want)
	}
	if !slices.Equal(ids, []int64{41, 40}) {
		t.Errorf("delivered IDs = %v, want 41 then 40", ids)
	}
}

func TestLiveSocketURL(t *testing.T) {
	for _, tc := range []struct{ in, build, want string }{
		{"http://127.0.0.1:18777", liveSocketDevBuild, "ws://127.0.0.1:18777/ws/live?web_build=dev"},
		{"https://dispatch.example", "/assets/index-zyBoWGzL.js", "wss://dispatch.example/ws/live?web_build=%2Fassets%2Findex-zyBoWGzL.js"},
	} {
		if got, err := liveSocketURL(tc.in, tc.build); err != nil || got != tc.want {
			t.Errorf("liveSocketURL(%q, %q) = %q, %v; want %q", tc.in, tc.build, got, err, tc.want)
		}
	}
	if _, err := liveSocketURL("ftp://example.test", liveSocketDevBuild); err == nil {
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
	got := summarizeLive(frames, 10_000*ms, writes, commits)
	if got.Frames != 6 || got.OrderViolations != 1 {
		t.Fatalf("frames %d order violations %d, want 6 and 1", got.Frames, got.OrderViolations)
	}
	if want := (stat{N: 4, P50: 110, P90: 110, P95: 110, P99: 110, Max: 120}); got.FrameMsFromCreatedAt != want {
		t.Errorf("created-to-delivery summary %+v, want %+v", got.FrameMsFromCreatedAt, want)
	}
	if got.FramesWithinLimit != 4 {
		t.Errorf("%d frames came within %g s of their event's created_at, want all 4 that are timed", got.FramesWithinLimit, liveDeliveryLimit)
	}
	if want := (stat{N: 1, P50: 50, P90: 50, P95: 50, P99: 50, Max: 50}); got.FrameMsFromWriteResponse != want {
		t.Errorf("response-to-delivery summary %+v, want %+v", got.FrameMsFromWriteResponse, want)
	}
}

func TestNewSummaryNamesNoLiveTransport(t *testing.T) {
	doc, err := json.Marshal(summarizeLive(nil, 0, nil, nil))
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
