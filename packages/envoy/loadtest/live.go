package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/dispatchwire"
	dispatchlive "github.com/sjawhar/envoy/dispatchwire/live"
	"github.com/sjawhar/envoy/internal/contracts"
)

const liveSub = "events"

type liveFrame struct {
	at              int64
	id              int64
	created         int64
	marker          int64
	bytes           int64
	outOfOrder      bool
	replay          bool
	ownerOutOfOrder bool
	socket          int
}

type liveFrames struct {
	nonce       int64
	prevID      int64
	havePrev    bool
	lastByOwner map[string]int64
}

type framedEvent struct {
	ID         int64     `json:"id"`
	IssueKey   *string   `json:"issue_key"`
	ArtifactID *string   `json:"artifact_id"`
	Project    string    `json:"project"`
	Type       string    `json:"type"`
	CreatedAt  time.Time `json:"created_at"`
}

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
			var refusal dispatchwire.LiveError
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

const liveSocketDevBuild = "dev"

type servedDashboardBuilds struct {
	Serving string `json:"serving"`
}

func servedWebBuild(ctx context.Context, dispatch string, header http.Header) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dispatch+"/api/v1/dashboard/builds", nil)
	if err != nil {
		return "", err
	}
	req.Header = header.Clone()
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("read the dashboard build the Dispatch at %s serves: %w", redactURL(dispatch), err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return liveSocketDevBuild, nil
	default:
		return "", fmt.Errorf("read the dashboard build the Dispatch at %s serves: GET /api/v1/dashboard/builds answered %s", redactURL(dispatch), resp.Status)
	}
	var builds servedDashboardBuilds
	if err := json.NewDecoder(resp.Body).Decode(&builds); err != nil {
		return "", fmt.Errorf("read the dashboard build the Dispatch at %s serves: %w", redactURL(dispatch), err)
	}
	return cmp.Or(builds.Serving, liveSocketDevBuild), nil
}

func servedLiveSocketURL(ctx context.Context, dispatch, person string) (string, error) {
	header, err := personHeader(ctx, dispatch, person)
	if err != nil {
		return "", err
	}
	build, err := servedWebBuild(ctx, dispatch, header)
	if err != nil {
		return "", err
	}
	return liveSocketURL(dispatch, build)
}

func liveSocketURL(dispatch, build string) (string, error) {
	query := "?" + url.Values{contracts.LiveSocketWebBuildParam: {build}}.Encode()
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
	FramesWithinLimit        int64  `json:"live_frames_within_limit"`
	FrameMsFromCreatedAt     stat   `json:"live_frame_ms_from_created_at"`
	FrameMsFromWriteResponse stat   `json:"live_frame_ms_from_write_response"`

	Bus *deliveryTimes `json:"bus_deliveries,omitempty"`
}

func summarizeLive(frames []liveFrame, end int64, writes []writeRec, commits []commitRow) liveSummary {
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
			took := time.Duration(f.at - f.created)
			fromCreated = append(fromCreated, float64(took)/1e6)
			if took.Seconds() <= liveDeliveryLimit {
				out.FramesWithinLimit++
			}
		}
		if t, ok := committed[f.marker]; ok && f.id == t.primaryID {
			fromResponse = append(fromResponse, float64(f.at-t.response)/1e6)
		}
	}
	out.FrameMsFromCreatedAt = mkStat(fromCreated)
	out.FrameMsFromWriteResponse = mkStat(fromResponse)
	return out
}
