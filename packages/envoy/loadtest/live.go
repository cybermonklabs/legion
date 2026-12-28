package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

const liveSub = "events"

type liveFrame struct {
	at         int64
	id         int64
	created    int64
	marker     int64
	bytes      int64
	outOfOrder bool
	replay     bool
}

type liveFrames struct {
	nonce    int64
	prevID   int64
	havePrev bool
}

func (fs *liveFrames) frame(at, id int64, event []byte, idFromEvent bool) liveFrame {
	f := liveFrame{at: at, id: id}
	f.marker, _ = findMarker(event, fs.nonce)
	var ev struct {
		ID        *int64    `json:"id"`
		CreatedAt time.Time `json:"created_at"`
	}
	if json.Unmarshal(event, &ev) == nil {
		if idFromEvent && ev.ID != nil {
			f.id = *ev.ID
		}
		if !ev.CreatedAt.IsZero() {
			f.created = ev.CreatedAt.UnixNano()
		}
	}
	f.outOfOrder = fs.havePrev && f.id <= fs.prevID
	fs.prevID, fs.havePrev = f.id, true
	return f
}

func parseLiveID(s string) int64 {
	id, _ := strconv.ParseInt(s, 10, 64)
	return id
}

func liveSubscribe(since int64) map[string]any {
	frame := map[string]any{"type": "subscribe", "sub": liveSub, "view": map[string]string{"kind": "events"}}
	if since > 0 {
		frame["resume"] = map[string]string{"since": strconv.FormatInt(since, 10)}
	}
	return frame
}

type liveMessage struct {
	Type           string          `json:"type"`
	Sub            string          `json:"sub"`
	ID             string          `json:"id"`
	Event          json.RawMessage `json:"event"`
	ReplayComplete bool            `json:"replay_complete"`
	Reason         string          `json:"reason"`
	Code           string          `json:"code"`
	Message        string          `json:"message"`
}

func readLive(conn *websocket.Conn, nonce, since int64, now func() time.Time, onStart func(at int64, replayComplete bool), onFrame func(liveFrame)) (int64, error) {
	if err := conn.WriteJSON(liveSubscribe(since)); err != nil {
		return 0, err
	}
	var n int64
	fr := liveFrames{nonce: nonce}
	resume, last := since > 0, since
	started := false
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return n, err
		}
		at := now().UnixNano()
		n += int64(len(data))
		var m liveMessage
		if json.Unmarshal(data, &m) != nil || m.Sub != liveSub {
			continue
		}
		switch m.Type {
		case "events_start":
			started = true
			onStart(at, m.ReplayComplete)
		case "ended":
			if !started {
				return n, fmt.Errorf("the events subscription ended before it started (%s)", m.Reason)
			}
			started = false
			next := int64(0)
			if resume {
				next = last
			}
			if err := conn.WriteJSON(liveSubscribe(next)); err != nil {
				return n, err
			}
		case "error":
			return n, fmt.Errorf("the events subscription was refused: %s: %s", m.Code, m.Message)
		case "event":
			f := fr.frame(at, parseLiveID(m.ID), m.Event, false)
			f.bytes = int64(len(data))
			last = max(last, f.id)
			onFrame(f)
		}
	}
}

func liveSocketURL(dispatch string) (string, error) {
	query := "?" + contracts.LiveSocketWebBuildParam + "=dev"
	if rest, ok := strings.CutPrefix(dispatch, "http://"); ok {
		return "ws://" + rest + "/ws/live" + query, nil
	}
	if rest, ok := strings.CutPrefix(dispatch, "https://"); ok {
		return "wss://" + rest + "/ws/live" + query, nil
	}
	return "", fmt.Errorf("the Dispatch URL %s is neither http:// nor https://", redactURL(dispatch))
}

type liveSummary struct {
	Frames                   int    `json:"live_frames"`
	Transport                string `json:"transport,omitempty"`
	OrderViolations          int    `json:"live_order_violations"`
	FrameMsFromCreatedAt     stat   `json:"live_frame_ms_from_created_at"`
	FrameMsFromWriteResponse stat   `json:"live_frame_ms_from_write_response"`
}

func summarizeLive(frames []liveFrame, writes []writeRec, commits []commitRow) liveSummary {
	byMarker := commitsByMarker(commits)
	type timed struct{ primaryID, response int64 }
	committed := map[int64]timed{}
	for _, w := range writes {
		if !w.InWindow || w.TransportErr != "" || w.Status/100 != 2 {
			continue
		}
		if c := primaryCommit(byMarker[w.Marker], primaryEventType[w.Kind]); c != nil {
			committed[w.Marker] = timed{primaryID: c.EventID, response: w.Response}
		}
	}
	out := liveSummary{Frames: len(frames)}
	var fromCreated, fromResponse []float64
	for _, f := range frames {
		if f.outOfOrder {
			out.OrderViolations++
		}
		if f.replay {
			continue
		}
		if f.created != 0 {
			fromCreated = append(fromCreated, float64(f.at-f.created)/1e6)
		}
		if t, ok := committed[f.marker]; ok && f.id == t.primaryID {
			fromResponse = append(fromResponse, float64(f.at-t.response)/1e6)
		}
	}
	out.FrameMsFromCreatedAt = mkStat(fromCreated)
	out.FrameMsFromWriteResponse = mkStat(fromResponse)
	return out
}
