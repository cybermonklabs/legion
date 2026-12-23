package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	dispatchlive "github.com/sjawhar/envoy/dispatchwire/live"
	"github.com/sjawhar/envoy/internal/contracts"
)

// liveSub is the one subscription a dashboard socket holds: the events view, the event feed a
// dashboard tab follows on its live socket.
const liveSub = "events"

// liveFrame is one event frame a dashboard live socket received. Dispatch sends each event of an
// events subscription as {"type":"event","sub":...,"id":"<n>","event":<the event's JSON>}
// (dispatchwire/live's LiveEventFrame); every other frame type (events_start, heartbeat, a
// delivery view's frames, ended, error) is not an event frame.
type liveFrame struct {
	at         int64 // Unix ns when the frame's message arrived
	id         int64 // the event's id (the frame's decimal id)
	created    int64 // Unix ns of the event's created_at; 0 when absent or unparsable
	marker     int64 // the counter of the run's marker in the frame's event JSON (findMarker); 0 when none
	bytes      int64 // the bytes of the message carrying the frame
	outOfOrder bool  // id <= the previous event frame's id on the same connection
	// replay is set by a resuming socket (-live-resume) on a frame its subscription replayed: one
	// whose id is at or below the event log's max(id) read just before the socket opened.
	replay bool
	// ownerOutOfOrder is set when the frame's event id is not above the previous frame's of the
	// same owner (its issue, else its document, else its project) on the same connection: the
	// order a reader of one owner's events is owed.
	ownerOutOfOrder bool
	// socket is the dashboard socket the frame arrived on (liveSockets.run), 0 on an SSE stream.
	socket int
}

// liveFrames builds the frames of one connection in order: each frame's marker and created_at come
// from the event's JSON, and outOfOrder says the connection's ids did not rise. The live socket
// reader and the SSE reader (sse.go) share it.
type liveFrames struct {
	nonce    int64
	prevID   int64
	havePrev bool
	// lastByOwner is each owner's highest event id so far on the connection.
	lastByOwner map[string]int64
}

// framedEvent is what a frame reader reads of one event of the feed as the server writes it: its
// id, type, time and owner. Its payload and its ProseMirror trees are passed over rather than
// decoded, since a frame reader reads every frame of a run. The decoder inventory holds its fields
// to the server's event (TestTheReplayDecodesOnlyFieldsOfTheServersShapes).
type framedEvent struct {
	ID         int64     `json:"id"`
	IssueKey   *string   `json:"issue_key"`
	ArtifactID *string   `json:"artifact_id"`
	Project    string    `json:"project"`
	Type       string    `json:"type"`
	CreatedAt  time.Time `json:"created_at"`
}

// frame is the frame of one event JSON that arrived at at, with id the connection's own id for it.
// idFromEvent takes the id the event names instead, which is the SSE reader's rule; the live
// socket keeps the frame's id.
func (fs *liveFrames) frame(at, id int64, event []byte, idFromEvent bool) liveFrame {
	f := liveFrame{at: at, id: id}
	f.marker, _ = findMarker(event, fs.nonce)
	var ev framedEvent
	if json.Unmarshal(event, &ev) == nil {
		if idFromEvent && ev.ID != 0 {
			f.id = ev.ID
		}
		if !ev.CreatedAt.IsZero() {
			f.created = ev.CreatedAt.UnixNano()
		}
		if owner := eventOwner(ev); owner != "" {
			if fs.lastByOwner == nil {
				fs.lastByOwner = map[string]int64{}
			}
			last, seen := fs.lastByOwner[owner]
			f.ownerOutOfOrder = seen && f.id <= last
			fs.lastByOwner[owner] = max(last, f.id)
		}
	}
	f.outOfOrder = fs.havePrev && f.id <= fs.prevID
	fs.prevID, fs.havePrev = f.id, true
	return f
}

// eventOwner is the owner whose order an event keeps: its issue, else its document, else its
// project; "" for none.
func eventOwner(ev framedEvent) string {
	switch {
	case ev.IssueKey != nil && *ev.IssueKey != "":
		return "issue:" + *ev.IssueKey
	case ev.ArtifactID != nil && *ev.ArtifactID != "":
		return "artifact:" + *ev.ArtifactID
	case ev.Project != "":
		return "project:" + ev.Project
	}
	return ""
}

// parseLiveID is a live frame's decimal id, 0 when it names none.
func parseLiveID(s string) int64 {
	id, _ := strconv.ParseInt(s, 10, 64)
	return id
}

// liveSubscribe is the subscribe frame a dashboard tab sends for the events view. It resumes
// after the event since, or, with since 0, names no resume and follows the feed from its head.
func liveSubscribe(since int64) map[string]any {
	frame := map[string]any{"type": "subscribe", "sub": liveSub, "view": map[string]string{"kind": "events"}}
	if since > 0 {
		frame["resume"] = map[string]string{"since": strconv.FormatInt(since, 10)}
	}
	return frame
}

// readLive subscribes conn to the events view, resuming after the event since (0: from the feed's
// head), and reads it until the socket ends. Every frame is read as the server's event frame
// (api.LiveEventFrame), whose type and sub every frame carries, and a frame of another type as its
// own server type. onStart gets the arrival of each events_start frame
// and its replay_complete, the subscription's word that it replayed every event after the resume
// it was sent; onFrame gets each event frame with at set from now(), its message's bytes and the
// marker of the run with this nonce. The order check starts over with each call, one socket. A
// subscription Dispatch ends (an ended frame, when it fell behind) is subscribed again at once,
// as a dashboard tab does: a resuming socket from the last event it read, one that follows the
// head from the head. A subscription ended before its events_start, or refused with an error
// frame, ends the read, and the caller reconnects after its pause, so a feed that cannot start is
// not asked again in a tight loop. It returns the bytes of every message read and the error that
// ended the socket.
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
		var m dispatchlive.LiveEventFrame
		if json.Unmarshal(data, &m) != nil || m.Sub != liveSub {
			continue
		}
		switch m.Type {
		case "events_start":
			var start dispatchlive.LiveEventsStart
			if json.Unmarshal(data, &start) != nil {
				continue
			}
			started = true
			onStart(at, start.ReplayComplete)
		case "ended":
			var ended dispatchlive.LiveEnded
			_ = json.Unmarshal(data, &ended)
			if !started {
				return n, fmt.Errorf("the events subscription ended before it started (%s)", ended.Reason)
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
			var refusal dispatchlive.LiveError
			_ = json.Unmarshal(data, &refusal)
			return n, fmt.Errorf("the events subscription was refused: %s: %s", refusal.Code, refusal.Message)
		case "event":
			f := fr.frame(at, parseLiveID(m.ID), m.Event, false)
			f.bytes = int64(len(data))
			last = max(last, f.id)
			onFrame(f)
		}
	}
}

// liveSocketURL is the ws:// (or wss://) URL of Dispatch's GET /ws/live, from its http(s) base.
// The load generator authenticates its dashboard viewers through the trusted identity header as
// signed-in pages do, so its socket names web_build=dev.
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

// liveSummary times the dashboard streams' event frames that arrived in the window, on either
// dashboard stream (probeDashboard).
type liveSummary struct {
	Frames int `json:"live_frames"`
	// Transport is how a step of an older run's streams followed the event feed: ws, sse or
	// none. Only a summary.json written before the dashboard probe moved to config.dashboard
	// holds one; this harness reads it (liveTransport) and never writes it, so a summary.json
	// this build writes carries no transport key at all (omitempty), never an empty one.
	Transport string `json:"transport,omitempty"`
	// OrderViolations counts frames whose event id is not above the previous frame's on the same
	// connection.
	OrderViolations int `json:"live_order_violations"`
	// FrameMsFromCreatedAt is the frame's arrival minus its event's created_at, over every live
	// frame with a created_at.
	FrameMsFromCreatedAt stat `json:"live_frame_ms_from_created_at"`
	// FrameMsFromWriteResponse is the frame's arrival minus the response of the write whose
	// primary event the frame carries, over the live frames of in-window writes that got a 2xx
	// status and committed.
	FrameMsFromWriteResponse stat `json:"live_frame_ms_from_write_response"`
}

// summarizeLive reduces the frames of every live socket that arrived before end, the window's end:
// the dashboard reads on past it for the mix's frame tally alone (step.framesUntil). A frame is
// timed from its write's response when it carries the write's marker and is the write's primary
// event (primaryCommit) among the commit rows, as a NATS receipt is. A replayed frame
// (liveFrame.replay) counts, but is not timed: its delay is the socket's absence, not delivery.
func summarizeLive(frames []liveFrame, end int64, writes []writeRec, commits []commitRow) liveSummary {
	byMarker := commitsByMarker(commits)
	type timed struct{ primaryID, response int64 }
	committed := map[int64]timed{} // by marker
	for _, w := range writes {
		if !w.InWindow || w.TransportErr != "" || w.Status/100 != 2 {
			continue
		}
		if c := primaryCommit(byMarker[w.Marker], primaryEventType[w.Kind]); c != nil {
			committed[w.Marker] = timed{primaryID: c.EventID, response: w.Response}
		}
	}
	var out liveSummary
	var fromCreated, fromResponse []float64
	for _, f := range frames {
		if f.at >= end {
			continue
		}
		out.Frames++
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
