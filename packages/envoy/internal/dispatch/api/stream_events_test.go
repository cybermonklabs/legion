package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func encodeLiveEvent(event model.Event) ([]byte, error) {
	event.Trees = eventDisplayTrees(event)
	return json.Marshal(event)
}

func liveEventFrame(sub string, event relayedEvent) LiveEventFrame {
	encoded, err := json.Marshal(event.Event)
	if err != nil {
		panic(err)
	}
	return LiveEventFrame{Type: "event", Sub: sub, ID: strconv.FormatInt(event.Event.ID, 10), Event: encoded}
}

func expandedEventFixture(n int, tree json.RawMessage) relayedEvent {
	event := model.Event{ID: 42, Type: "fixture", Payload: json.RawMessage(`{"html":"<>&","nil":null}`), Trees: make(map[string]json.RawMessage, n)}
	for i := range n {
		event.Trees["payload.tasks."+strconv.Itoa(i)+".role_prompt"] = tree
	}
	return relayedEvent{Event: event}
}

func directStreamSocket(t testing.TB, compression bool, serve func(*liveSocket)) *gws.Conn {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := gws.Upgrader{EnableCompression: true}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		serve(newLiveSocket(r.Context(), conn, nil, clocktest.Held()))
	}))
	t.Cleanup(server.Close)
	dialer := &gws.Dialer{EnableCompression: compression}
	conn, response, err := dialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if compression && response.Header.Get("Sec-Websocket-Extensions") == "" {
		t.Fatal("socket did not negotiate compression")
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestStreamingSocketKeepsOneCompleteMessageAboveReplayAllowance(t *testing.T) {
	t.Parallel()
	tree := json.RawMessage(`{"type":"doc","text":"` + strings.Repeat("x", 1<<20) + `"}`)
	event := expandedEventFixture(17, tree)
	for _, compression := range []bool{false, true} {
		t.Run(strconv.FormatBool(compression), func(t *testing.T) {
			result := make(chan bool, 1)
			conn := directStreamSocket(t, compression, func(socket *liveSocket) {
				from := &liveSubscriptionStream{socket: socket}
				ok := socket.writeStreamFrame(t.Context(), liveStreamFrame{from: from, frame: liveEventFrameAt("events", event, nil)})
				result <- ok && from.progress.written == event.Event.ID
				if ok {
					socket.writeFrame(t.Context(), LiveHeartbeat{Type: "heartbeat"})
				}
			})
			kind, reader, err := conn.NextReader()
			if err != nil || kind != gws.TextMessage {
				t.Fatalf("event message: kind=%d err=%v", kind, err)
			}
			var frame LiveEventFrame
			decoder := json.NewDecoder(reader)
			if err := decoder.Decode(&frame); err != nil {
				t.Fatal(err)
			}
			if err := decoder.Decode(new(any)); err != io.EOF {
				t.Fatalf("message has a second value or incomplete ending: %v", err)
			}
			want, err := json.Marshal(event.Event)
			if err != nil || !bytes.Equal(frame.Event, want) || frame.ID != "42" || frame.Sub != "events" {
				t.Fatalf("event wrapper or bytes changed: bytes=%d err=%v", len(frame.Event), err)
			}
			var carried model.Event
			if err := json.Unmarshal(frame.Event, &carried); err != nil || len(carried.Trees) != 17 {
				t.Fatalf("event trees=%d err=%v", len(carried.Trees), err)
			}
			for path, got := range carried.Trees {
				if !bytes.Equal(got, tree) {
					t.Fatalf("incomplete tree at %s", path)
				}
			}
			if !testwait.Receive(t, "complete event write", result) {
				t.Fatal("event did not complete and advance progress")
			}
			if kind, _, err := conn.ReadMessage(); err != nil || kind != gws.TextMessage {
				t.Fatalf("message after the event: kind=%d err=%v", kind, err)
			}
		})
	}
}

func TestStreamingSocketRejectsExpiredEpochBeforeOutput(t *testing.T) {
	t.Parallel()
	epoch := make(chan struct{})
	close(epoch)
	result := make(chan eventWriteProgress, 1)
	conn := directStreamSocket(t, false, func(socket *liveSocket) {
		from := &liveSubscriptionStream{socket: socket}
		if !socket.writeStreamFrame(t.Context(), liveStreamFrame{from: from, frame: liveEventFrameAt("events", expandedEventFixture(1, json.RawMessage(`{"type":"doc"}`)), epoch)}) {
			return
		}
		result <- from.progress
		socket.writeFrame(t.Context(), LiveHeartbeat{Type: "heartbeat"})
	})
	_, body, err := conn.ReadMessage()
	if err != nil || !bytes.Contains(body, []byte(`"type":"heartbeat"`)) {
		t.Fatalf("expired event reached the socket: %s, %v", body, err)
	}
	progress := testwait.Receive(t, "epoch rejection", result)
	if progress.written != 0 || len(progress.dropped) != 1 {
		t.Fatalf("rejected event progress=%+v", progress)
	}
}

//nolint:paralleltest // TotalAlloc measures this process, so concurrent cases would change the result.
func TestStreamingSocketAllocationsDoNotFollowRepeatedWireTrees(t *testing.T) {
	tree := retainedRoleTree(t)
	for _, compression := range []bool{false, true} {
		allocated := func(n int) uint64 {
			event := expandedEventFixture(n, tree)
			result := make(chan uint64, 1)
			conn := directStreamSocket(t, compression, func(socket *liveSocket) {
				from := &liveSubscriptionStream{socket: socket}
				queued := liveStreamFrame{from: from, frame: liveEventFrameAt("events", event, nil)}
				if !socket.writeStreamFrame(t.Context(), queued) {
					result <- ^uint64(0)
					return
				}
				runtime.GC()
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				ok := socket.writeStreamFrame(t.Context(), queued)
				runtime.ReadMemStats(&after)
				if !ok || from.progress.written != 42 {
					result <- ^uint64(0)
					return
				}
				result <- after.TotalAlloc - before.TotalAlloc
			})
			for range 2 {
				kind, reader, err := conn.NextReader()
				if err != nil || kind != gws.TextMessage {
					t.Fatalf("read streamed event: kind=%d err=%v", kind, err)
				}
				if _, err := io.Copy(io.Discard, reader); err != nil {
					t.Fatal(err)
				}
			}
			got := testwait.Receive(t, "socket allocation sample", result)
			t.Logf("compression=%t occurrences=%d allocated=%d", compression, n, got)
			return got
		}
		small, large := allocated(8), allocated(32)
		if small == ^uint64(0) || large > small+(4<<20) {
			t.Fatalf("compression=%t serialization allocated %d then %d for the same unique tree", compression, small, large)
		}
	}
}

func TestStreamingSocketFailedMessageDoesNotAdvanceProgress(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"cancel", "encoding", "client"} {
		t.Run(failure, func(t *testing.T) {
			result := make(chan eventWriteProgress, 1)
			conn := directStreamSocket(t, false, func(socket *liveSocket) {
				from := &liveSubscriptionStream{socket: socket}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				event := expandedEventFixture(0, nil)
				event.Event.Payload = struct {
					Before string            `json:"before"`
					Stop   streamMarshalHook `json:"stop"`
					After  string            `json:"after"`
				}{
					Before: strings.Repeat("x", 8192),
					Stop: streamMarshalHook(func() ([]byte, error) {
						switch failure {
						case "cancel":
							cancel()
						case "encoding":
							return nil, errors.New("invalid event fixture")
						case "client":
							_ = socket.conn.Close()
						}
						return []byte("null"), nil
					}),
					After: strings.Repeat("y", 8192),
				}
				if socket.writeStreamFrame(ctx, liveStreamFrame{from: from, frame: liveEventFrameAt("events", event, nil)}) {
					result <- eventWriteProgress{written: -1}
					return
				}
				result <- from.progress
			})
			_ = conn.SetReadDeadline(time.Now().Add(liveSocketWriteWait))
			_, body, err := conn.ReadMessage()
			if err == nil {
				t.Fatalf("failed event completed a message of %d bytes", len(body))
			}
			if progress := testwait.Receive(t, "failed event write", result); progress.written != 0 {
				t.Fatalf("failed message advanced progress to %d", progress.written)
			}
		})
	}
}

type streamMarshalHook func() ([]byte, error)

func (hook streamMarshalHook) MarshalJSON() ([]byte, error) { return hook() }

func TestStreamingSocketAdvancesProgressOnlyAfterMessageClose(t *testing.T) {
	t.Parallel()
	atPayloadEnd := make(chan int64, 1)
	release := make(chan struct{})
	result := make(chan eventWriteProgress, 1)
	conn := directStreamSocket(t, false, func(socket *liveSocket) {
		from := &liveSubscriptionStream{socket: socket}
		event := expandedEventFixture(0, nil)
		event.Event.Payload = streamMarshalHook(func() ([]byte, error) {
			atPayloadEnd <- from.progress.written
			select {
			case <-release:
			case <-t.Context().Done():
			}
			return []byte(`{"complete":true}`), nil
		})
		if !socket.writeStreamFrame(t.Context(), liveStreamFrame{from: from, frame: liveEventFrameAt("events", event, nil)}) {
			result <- eventWriteProgress{written: -1}
			return
		}
		result <- from.progress
	})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	if written := testwait.Receive(t, "payload before message completion", atPayloadEnd); written != 0 {
		t.Fatalf("progress advanced to %d before the payload completed", written)
	}
	close(release)
	if _, body, err := conn.ReadMessage(); err != nil || !json.Valid(body) {
		t.Fatalf("completed event: %v", err)
	}
	if progress := testwait.Receive(t, "complete message and progress", result); progress.written != 42 {
		t.Fatalf("complete message left progress at %d", progress.written)
	}
}
