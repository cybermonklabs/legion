package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMixRecordReadsTheDocSocketOpenCountCapturedBeforeCancel: the mix record's doc_sockets.open is
// the count execute captured before cancel (mr.docs.Open), not the live atomic, which every socket
// has decremented to 0 by the time the record is built. Seen failing first: record read
// mr.docOpen.Load(), so doc_sockets.open was the post-cancel value.
func TestMixRecordReadsTheDocSocketOpenCountCapturedBeforeCancel(t *testing.T) {
	t.Parallel()
	mr := &mixRun{setup: &mixSetup{}, counts: map[string]*mixEntryCounts{}, writes: newCollector[mixWrite](1)}
	mr.docOpen.Store(5)
	mr.docs.Open = 3
	rec := mr.record(nil, nil, nil, mixSocketCounts{})
	if rec.DocSockets.Open != 3 {
		t.Errorf("doc_sockets.open = %d, want the count captured before cancel (3), not the live atomic", rec.DocSockets.Open)
	}
}

func TestMixTargetRecordingFailureKeepsTheHTTPOutcome(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/refused" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	s := mixTestSetup(t, mixReplayOptions{only: "GET /api/v1/issues/{key}/events", hour: "22"})
	mr := newMixRun(s, newLogger("test", io.Discard))
	entry := s.entries[0]
	load := &requestLoad{recs: newCollector[reqRec](4)}
	calls := 0
	type persistKey struct{}
	ctx := context.WithValue(t.Context(), persistKey{}, "persist")
	callback := func(got context.Context) error {
		calls++
		if got.Value(persistKey{}) != "persist" {
			t.Error("the target recorder did not receive the send context")
		}
		return errors.New("target family persistence failed")
	}
	a := newAPI(srv.URL, "", 1)
	defer a.client.CloseIdleConnections()
	for _, path := range []string{"/ok", "/refused"} {
		mr.send(ctx, a, mixRequest{entry: entry, method: http.MethodPost, path: path, landed: callback}, true, load)
	}
	mr.send(ctx, refusedTestDial(), mixRequest{entry: entry, method: http.MethodPost, path: "/unsent", landed: callback}, true, load)
	rec := mr.record(load.recs.snapshot(), nil, nil, mixSocketCounts{})
	sum := summarizeRequests(load.recs.snapshot(), load.sends.snapshot(), 0, nil, 0, 1)
	if calls != 1 || rec.TargetRecordFailures != 1 || !strings.Contains(rec.TargetRecordError, "target family persistence failed") {
		t.Errorf("target recorder calls %d, report %+v; want only the successful write's persistence failure", calls, rec)
	}
	if sum.Sent != 2 || sum.Answered != 2 || sum.OK2xx != 1 || sum.Routes[entry.Name].TransportErrors != 1 ||
		sum.Refusals.ConnectionFailures[connectRefused] != 1 || rec.Entries[0].Sent != 2 {
		t.Errorf("HTTP outcome after persistence failure %+v, entry %+v; want two writes, 201, 403 and one refused dial", sum, rec.Entries[0])
	}
	if err := stepFailure(summary{Mix: rec}); err == nil || !strings.Contains(err.Error(), "target family persistence failed") {
		t.Errorf("step error %v, want the target persistence failure separate from HTTP", err)
	}
	mr.targetRecordError = ""
	mr.send(ctx, a, mixRequest{entry: entry, method: http.MethodPost, path: "/ok", landed: func(context.Context) error {
		return fmt.Errorf("record the target's family: %w", &pgconn.PgError{Severity: "ERROR", Code: "22P02", Message: `invalid input syntax for type json: "a private title"`})
	}}, true, load)
	if got, want := mr.record(load.recs.snapshot(), nil, nil, mixSocketCounts{}).TargetRecordError, entry.Name+": SQLSTATE 22P02"; got != want {
		t.Errorf("the target recorder's Postgres error is recorded as %q, want %q, without the message, which can quote a stored value", got, want)
	}
	rec.TargetRecordFailures, rec.TargetRecordError = 0, ""
	if err := stepFailure(summary{Mix: rec}); err != nil {
		t.Errorf("a report without target recording failures failed: %v", err)
	}
}

// TestDocRoomsDrawOnlyIdsTheCopyHolds: at multiple 3 every room docRooms draws is an id the copy
// holds. A room drawn from the copy's uuid pool is already a replica id and must be sent as drawn;
// only a source (production) id of the hole's top is mapped to one of its replicas. Seen failing
// first: docRooms ran copyReplicaID on every draw, so a pool id was mapped again to an id no row
// holds.
func TestDocRoomsDrawOnlyIdsTheCopyHolds(t *testing.T) {
	t.Parallel()
	s := mixTestSetup(t, mixReplayOptions{})
	s.copy.Multiple = 3
	valid := map[string]bool{}
	for _, id := range s.pools.ids["artifacts"] {
		valid[id] = true
	}
	for _, route := range s.doc.Routes {
		if route.Route != "/ws/doc/{room}" {
			continue
		}
		for _, k := range route.Keys {
			if k.Hole != "room" {
				continue
			}
			for _, tk := range k.Top {
				for r := range s.copy.Multiple {
					valid[copyReplicaID(tk.Key, r)] = true
				}
			}
		}
	}
	for _, room := range s.docRooms(5000) {
		if !valid[room] {
			t.Fatalf("docRooms drew %s, which the copy does not hold", room)
		}
	}
}

func missedEventRun() (*mixRun, []commitRow, []liveFrame) {
	mr := newMixRun(&mixSetup{}, newLogger("test", io.Discard))
	mr.winEnd = 100
	mr.writes.add(mixWrite{marker: 1, entry: "POST /api/v1/deploys", status: 201, inWindow: true, sent: 10, acked: 20})
	mr.writes.add(mixWrite{marker: 2, entry: "POST /api/v1/issues/{key}/comments", status: 201, inWindow: true, sent: 30, acked: 40})
	commits := []commitRow{{EventID: 501, Type: "deploy.recorded", Marker: 1}, {EventID: 502, Type: "comment.created", Marker: 2}}
	frames := []liveFrame{{socket: 0, id: 502, at: 50}, {socket: 1, id: 502, at: 51}}
	return mr, commits, frames
}

// TestFramesOfNamesTheEventTheSocketsMissed: of two events owed to two standing sockets, framesOf
// names the one neither socket got, with its type, the write it came from, 2 sockets owed and 0
// that got it, and not the one both got, beside the counts it kept, Missed at Expected - Got.
func TestFramesOfNamesTheEventTheSocketsMissed(t *testing.T) {
	t.Parallel()
	mr, commits, frames := missedEventRun()
	want := mixFrames{Events: 2, Expected: 4, Got: 2, Missed: 2, LastAt: time.Unix(0, 51).UTC(),
		MissedEvents: []effectsMissedEvent{{EventID: 501, Type: "deploy.recorded", Write: "POST /api/v1/deploys", SocketsOwed: 2}}}
	if got := mr.framesOf(commits, frames, 2); !reflect.DeepEqual(got, want) {
		t.Errorf("framesOf = %+v, want %+v", got, want)
	}
}

// TestEffectsFaultsNameTheEventTheSocketsMissed: the run's effects files of that run's frames.
// effects-faults.json, read back, names the missed event beside the count of missed frames, and
// effects.json, read back, judges effects.missed_frames and effects.out_of_order from the counts
// alone, as before the events were named.
func TestEffectsFaultsNameTheEventTheSocketsMissed(t *testing.T) {
	t.Parallel()
	mr, commits, frames := missedEventRun()
	dir := t.TempDir()
	writeEffectsFiles(dir, mr.effects(1, commits, mr.framesOf(commits, frames, 2)), time.Unix(0, 100), newLogger("test", io.Discard))
	read := func(name string, into any) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, into); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	var faults effectsFaults
	read(effectsFaultsFile, &faults)
	want := effectsFrameFaults{Count: 2, LastFrameAt: "1970-01-01T00:00:00.000000051Z", EventCount: 1,
		Events: []effectsMissedEvent{{EventID: 501, Type: "deploy.recorded", Write: "POST /api/v1/deploys", SocketsOwed: 2}}}
	if !reflect.DeepEqual(faults.MissedFrames, want) {
		t.Errorf("%s's missed_frames = %+v, want %+v", effectsFaultsFile, faults.MissedFrames, want)
	}
	var input effectsInput
	read(effectsInputFile, &input)
	if state, v := effectsState(t, input, measureEffectsMissed); state != measureFail || v != 2 {
		t.Errorf("effects.missed_frames read back from %s is %s at %g, want a fail at 2", effectsInputFile, state, v)
	}
	if state, v := effectsState(t, input, measureEffectsOrder); state != measurePass || v != 0 {
		t.Errorf("effects.out_of_order read back from %s is %s at %g, want a pass at 0", effectsInputFile, state, v)
	}
}

// TestTheDashboardReadsTheReceiptDeadlinePastTheWindowsEnd: the dashboard's standing socket keeps
// reading for the receipt deadline after the window's end, so a write answered 1 ms before the end
// whose frame arrives after the end, inside that deadline, counts as delivered, not missed.
func TestTheDashboardReadsTheReceiptDeadlinePastTheWindowsEnd(t *testing.T) {
	t.Parallel()
	const deadline = 2 * time.Second
	st := &step{cfg: runConfig{live: 1, duration: 200 * time.Millisecond, receiptDeadline: deadline}, lg: newLogger("test", io.Discard)}
	st.mix = newMixRun(&mixSetup{}, st.lg)
	st.mix.deadline = deadline
	st.openWindow(time.Now())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		if conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"events_start","sub":"events","since":"","replay_complete":true}`)) != nil {
			return
		}
		if !sleepUntil(r.Context(), st.winEnd.Add(50*time.Millisecond)) {
			return
		}
		frame := `{"type":"event","sub":"events","id":"501","event":{"id":501,"issue_key":"ACME-1","type":"comment.created"}}`
		if conn.WriteMessage(websocket.TextMessage, []byte(frame)) != nil {
			return
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	url, err := liveSocketURL(srv.URL, liveSocketDevBuild)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	d := st.startDashboard(ctx, url, nil)
	defer func() {
		cancel()
		d.wait()
	}()
	mr := st.mix
	mr.live = d.sockets
	mr.writes.add(mixWrite{marker: 1, entry: "POST /api/v1/issues/{key}/comments", status: 201, inWindow: true,
		sent: st.winEnd.Add(-40 * time.Millisecond).UnixNano(), acked: st.winEnd.Add(-time.Millisecond).UnixNano()})
	commits := []commitRow{{EventID: 501, Type: "comment.created", Marker: 1}}
	readEnd := st.winEnd.Add(deadline)
	testwait.Until(t, "the socket's frame of event 501 held, or the receipt deadline after the window's end passed", func() (string, bool) {
		held := len(d.frames.snapshot())
		return fmt.Sprintf("%d frames held", held), held > 0 || time.Now().After(readEnd)
	})
	got := mr.framesOf(commits, d.frames.snapshot(), st.cfg.live)
	if got.Expected != 1 || got.Got != 1 || got.Missed != 0 {
		t.Fatalf("a write answered 1 ms before the window's end, its frame sent 50 ms after the end: frames %+v, want it owed once, got and not missed inside the %s receipt deadline", got, deadline)
	}
	if !got.LastAt.After(st.winEnd) {
		t.Errorf("the frame got arrived at %s, not after the window's end %s", got.LastAt, st.winEnd.UTC())
	}
}

// TestAReopenedSocketGetsTheEventsOfItsGap: the server ends a standing socket at its greatest age, and
// the socket reopens as the web app does, with since its last event. An event of the gap that the
// server sends again is delivered, not missed; one that the server never sends stays missed.
func TestAReopenedSocketGetsTheEventsOfItsGap(t *testing.T) {
	t.Parallel()
	st := &step{cfg: runConfig{live: 1, duration: 10 * time.Second}, lg: newLogger("test", io.Discard)}
	st.mix = newMixRun(&mixSetup{}, st.lg)
	st.mix.deadline = time.Second
	st.openWindow(time.Now())
	asked := make(chan string, 2)
	var dials atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		var subscribe struct {
			Resume struct {
				Since string `json:"since"`
			} `json:"resume"`
		}
		if conn.ReadJSON(&subscribe) != nil {
			return
		}
		asked <- subscribe.Resume.Since
		send := func(frame string) { _ = conn.WriteMessage(websocket.TextMessage, []byte(frame)) }
		event := func(id int) {
			send(fmt.Sprintf(`{"type":"event","sub":"events","id":"%d","event":{"id":%d,"issue_key":"ACME-1","type":"comment.created"}}`, id, id))
		}
		send(`{"type":"events_start","sub":"events","since":"","replay_complete":true}`)
		if dials.Add(1) == 1 {
			event(501)
			_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(4001, "max age"))
			return
		}
		event(502)
		event(504)
		_, _, _ = conn.ReadMessage()
	}))
	defer srv.Close()
	url, err := liveSocketURL(srv.URL, liveSocketDevBuild)
	if err != nil {
		t.Fatal(err)
	}
	frames := newCollector[liveFrame](8)
	sockets := &liveSockets{url: url, resume: true, standing: 1, frame: frames.add,
		head: func(context.Context) (int64, error) { return 503, nil }, restartBegun: func() bool { return false }}
	for sockets.jitter(0).Float64() > 0.01 {
		sockets.seed++
	}
	ctx, cancel := context.WithCancel(context.Background())
	var done sync.WaitGroup
	defer func() {
		cancel()
		done.Wait()
	}()
	sockets.stand(ctx, &done)
	mr := st.mix
	mr.live = sockets
	var commits []commitRow
	for m := range int64(4) {
		mr.writes.add(mixWrite{marker: m + 1, entry: "POST /api/v1/issues/{key}/comments", status: 201, inWindow: true,
			sent: st.winStart.Add(time.Second).UnixNano(), acked: st.winStart.Add(2 * time.Second).UnixNano()})
		commits = append(commits, commitRow{EventID: 501 + m, Type: "comment.created", Marker: m + 1})
	}
	testwait.Until(t, "the reopened socket held event 504", func() (string, bool) {
		held := frames.snapshot()
		return fmt.Sprintf("%d frames held", len(held)), slices.ContainsFunc(held, func(f liveFrame) bool { return f.id == 504 })
	})
	if first, second := <-asked, <-asked; first != "" || second != "501" {
		t.Errorf("the socket subscribed with since %q and then %q, want none and then its last event, 501", first, second)
	}
	got := mr.framesOf(commits, frames.snapshot(), 1)
	want := []effectsMissedEvent{{EventID: 503, Type: "comment.created", Write: "POST /api/v1/issues/{key}/comments", SocketsOwed: 1}}
	if got.Expected != 4 || got.Got != 3 || got.Missed != 1 || !reflect.DeepEqual(got.MissedEvents, want) {
		t.Errorf("frames %+v, want 4 owed, the gap's 502 got by the replay, and 503, which the server never sent, missed", got)
	}
}

// TestAWriteAnsweredAfterTheWindowsEndIsOwedToNoSocket: a write the replay sent in the window whose
// answer came at or after the window's end is not the window's, so no socket, standing or opened,
// is owed its event: its frame counts for nothing and its absence is no miss. A write answered 1 ms
// before the end stays owed to every socket open then.
func TestAWriteAnsweredAfterTheWindowsEndIsOwedToNoSocket(t *testing.T) {
	t.Parallel()
	st := &step{cfg: runConfig{duration: 10 * time.Second}, lg: newLogger("test", io.Discard)}
	st.mix = newMixRun(&mixSetup{}, st.lg)
	st.mix.deadline = time.Second
	st.openWindow(time.Unix(1_000, 0))
	mr := st.mix
	at := func(d time.Duration) int64 { return st.winEnd.Add(d).UnixNano() }
	mr.live = &liveSockets{standing: 2, socks: []*liveSocket{
		{life: liveLife{subscribed: at(-20 * time.Second), closed: at(-8 * time.Second)}},
		{life: liveLife{subscribed: at(-20 * time.Second)}},
		{life: liveLife{subscribed: at(-8 * time.Second)}}}}
	for m, acked := range map[int64]time.Duration{1: -time.Millisecond, 2: time.Millisecond, 3: 0} {
		mr.writes.add(mixWrite{marker: m, entry: "POST /api/v1/issues/{key}/comments", status: 201, inWindow: true, sent: at(acked - 40*time.Millisecond), acked: at(acked)})
	}
	commits := []commitRow{{EventID: 501, Type: "comment.created", Marker: 1}, {EventID: 502, Type: "comment.created", Marker: 2}, {EventID: 503, Type: "comment.created", Marker: 3}}
	var frames []liveFrame
	for _, socket := range []int{1, 2} {
		for _, id := range []int64{501, 502} {
			frames = append(frames, liveFrame{socket: socket, id: id, at: at(50 * time.Millisecond)})
		}
	}
	got := mr.framesOf(commits, frames, 2)
	if got.Events != 3 || got.Expected != 2 || got.Got != 2 || got.Missed != 0 || got.MissedEvents != nil {
		t.Errorf("frames %+v, want 501 alone owed, to sockets 1 and 2, and got by both: 502 and 503, answered at or after the window's end, owed to no socket", got)
	}
}

// TestTheDashboardStopsCountingFramesAtTheReceiptDeadlineAfterTheWindow: the dashboard keeps the
// frames that arrive from the window's start until the receipt deadline after its end, and none
// later, so of two writes answered 1 ms before the end, the one whose frame came 1 ns inside that
// deadline is got and the one whose frame came at it is missed.
func TestTheDashboardStopsCountingFramesAtTheReceiptDeadlineAfterTheWindow(t *testing.T) {
	t.Parallel()
	st := &step{cfg: runConfig{duration: 10 * time.Second, receiptDeadline: time.Second}, lg: newLogger("test", io.Discard)}
	st.mix = newMixRun(&mixSetup{}, st.lg)
	st.mix.deadline = st.cfg.receiptDeadline
	st.openWindow(time.Unix(1_000, 0))
	d := st.startDashboard(context.Background(), "", nil)
	defer d.wait()
	at := func(off time.Duration) int64 { return st.winEnd.Add(off).UnixNano() }
	for _, f := range []liveFrame{{id: 501, at: st.winStart.UnixNano() - 1}, {id: 502, at: at(time.Second - 1)}, {id: 503, at: at(time.Second)}} {
		d.sockets.frame(f)
	}
	frames := d.frames.snapshot()
	if len(frames) != 1 || frames[0].id != 502 {
		t.Fatalf("the dashboard kept %+v, want 502's frame alone: 501's came before the window and 503's at the receipt deadline after its end", frames)
	}
	mr := st.mix
	for m := int64(2); m <= 3; m++ {
		mr.writes.add(mixWrite{marker: m, entry: "POST /api/v1/issues/{key}/comments", status: 201, inWindow: true, sent: at(-40 * time.Millisecond), acked: at(-time.Millisecond)})
	}
	commits := []commitRow{{EventID: 502, Type: "comment.created", Marker: 2}, {EventID: 503, Type: "comment.created", Marker: 3}}
	if got := mr.framesOf(commits, frames, 1); got.Expected != 2 || got.Got != 1 || got.Missed != 1 || len(got.MissedEvents) != 1 || got.MissedEvents[0].EventID != 503 {
		t.Errorf("frames %+v, want 502 got and 503 missed", got)
	}
}

// TestTheWindowsLiveSummaryLeavesOutThePostWindowRead: the frames the dashboard reads after the
// window's end are the mix's frame tally's alone; summary.json's live counts and times only those
// that arrived before the end.
func TestTheWindowsLiveSummaryLeavesOutThePostWindowRead(t *testing.T) {
	t.Parallel()
	const end = int64(10_000_000)
	frames := []liveFrame{{id: 1, at: end - 1, created: end - 1_000_001}, {id: 2, at: end, created: end - 1_000_000, outOfOrder: true}}
	if got := summarizeLive(frames, end, nil, nil); got.Frames != 1 || got.OrderViolations != 0 || got.FrameMsFromCreatedAt.N != 1 {
		t.Errorf("live %+v, want the one frame that arrived before the window's end counted and timed, and not the one at its end", got)
	}
}

// TestTheMissedFramesLineNamesThePostWindowRead: summary.json's mix frames and effects.json carry
// how long the live sockets read after the window's end, and REPORT.md's effects.missed_frames line
// names it.
func TestTheMissedFramesLineNamesThePostWindowRead(t *testing.T) {
	t.Parallel()
	mr, commits, frames := missedEventRun()
	mr.deadline = 1500 * time.Millisecond
	tally := mr.framesOf(commits, frames, 2)
	if b, err := json.Marshal(tally); err != nil || !strings.Contains(string(b), `"read_after_window_s":1.5`) {
		t.Errorf("summary.json's mix frames are %s (%v), want read_after_window_s 1.5", b, err)
	}
	dir := t.TempDir()
	writeEffectsFiles(dir, mr.effects(1, commits, tally), time.Unix(0, 100), newLogger("test", io.Discard))
	b, err := os.ReadFile(filepath.Join(dir, effectsInputFile))
	if err != nil {
		t.Fatal(err)
	}
	var input effectsInput
	if err := json.Unmarshal(b, &input); err != nil {
		t.Fatal(err)
	}
	const want = "the live sockets read frames for 1.5 s after the window's end"
	for line := range strings.Lines(renderReportMarkdown(report{Measures: evaluateEffects(input)})) {
		if strings.HasPrefix(line, "| "+measureEffectsMissed+" |") {
			if !strings.Contains(line, want) {
				t.Errorf("REPORT.md's line %q does not say %q", line, want)
			}
			return
		}
	}
	t.Errorf("REPORT.md has no %s line", measureEffectsMissed)
}

// TestTheClientsLiveTimeCountsEachFreshFrameOncePerSocket: the mix record's client time runs from
// an event's created_at to its frame's arrival, over each frame that holds a created_at, arrived
// before the window's end and is of an event created after its socket subscribed, once for each
// socket that got it: event 1 counts on sockets 0 and 1, at its first frame on socket 0 and never
// at the second. A frame replayed to socket 1 of an event created after it subscribed counts; a
// catch-up frame of an event from before it subscribed, a frame with no created_at and one that
// arrived at the window's end count for nothing. Beside it is the offset of Postgres's clock that
// the run read.
func TestTheClientsLiveTimeCountsEachFreshFrameOncePerSocket(t *testing.T) {
	t.Parallel()
	const ms = int64(time.Millisecond)
	mr := newMixRun(&mixSetup{}, newLogger("test", io.Discard))
	mr.winEnd = 10_000 * ms
	mr.live = &liveSockets{standing: 3, socks: []*liveSocket{
		{life: liveLife{subscribed: 500 * ms}}, {life: liveLife{subscribed: 500 * ms}}, {life: liveLife{subscribed: 500 * ms}}}}
	ahead, bound := 0.0012, 0.0004
	mr.pgClock = pgClockOffset{AheadS: &ahead, BoundS: &bound}
	frames := []liveFrame{
		{socket: 0, id: 1, created: 1000 * ms, at: 1010 * ms},
		{socket: 1, id: 1, created: 1000 * ms, at: 1030 * ms},
		{socket: 0, id: 1, created: 1000 * ms, at: 1500 * ms},
		{socket: 0, id: 2, created: 2000 * ms, at: 2020 * ms},
		{socket: 2, id: 3, created: 3000 * ms, at: 3040 * ms},
		{socket: 1, id: 5, created: 4000 * ms, at: 4060 * ms, replay: true},
		{socket: 1, id: 6, created: 100 * ms, at: 9000 * ms, replay: true},
		{socket: 1, id: 4, at: 4000 * ms},
		{socket: 0, id: 7, created: 9000 * ms, at: 10_000 * ms},
	}
	want := liveClientFrames{MsFromCreatedAt: stat{N: 5, P50: 30, P90: 40, P95: 40, P99: 40, Max: 60},
		PGClock: pgClockOffset{AheadS: &ahead, BoundS: &bound}}
	if got := mr.framesOf(nil, frames, 3).Client; !reflect.DeepEqual(got, want) {
		t.Errorf("the client time is %+v with the clock %+v, want 10, 30, 20, 40 and the replayed 60 ms counted, %+v, beside the clock %+v",
			got.MsFromCreatedAt, got.PGClock, want.MsFromCreatedAt, want.PGClock)
	}
}

// TestAFrameReplayedToALaggingSocketStaysInTheClientsP99: a socket the server closed for falling
// behind reconnects and gets by replay two events created while it was subscribed, 3 s after their
// created_at. Both count beside its ten fresh frames at 100 ms, so live.client.p99 is 3 s and
// fails.
func TestAFrameReplayedToALaggingSocketStaysInTheClientsP99(t *testing.T) {
	t.Parallel()
	const ms = int64(time.Millisecond)
	mr := newMixRun(&mixSetup{}, newLogger("test", io.Discard))
	mr.winEnd = 100_000 * ms
	mr.live = &liveSockets{standing: 1, socks: []*liveSocket{{life: liveLife{subscribed: 1000 * ms}}}}
	var frames []liveFrame
	for i := range int64(10) {
		created := 1000*ms + (i+1)*100*ms
		frames = append(frames, liveFrame{id: i + 1, created: created, at: created + 100*ms})
	}
	for _, id := range []int64{11, 12} {
		created := 3000*ms + id*ms
		frames = append(frames, liveFrame{id: id, created: created, at: created + 3000*ms, replay: true})
	}
	client := mr.framesOf(nil, frames, 1).Client
	if client.MsFromCreatedAt.N != 12 {
		t.Errorf("the client time counts %d frames, want the 10 fresh and the 2 replayed", client.MsFromCreatedAt.N)
	}
	if m := measureByID(t, runJudgeMeasures(judgeInput{LiveClient: &client}), "live.client.p99"); m.State != measureFail || m.Value == nil || *m.Value != 3 {
		t.Errorf("live.client.p99 is %+v (value %v), want a fail at 3 s, the replayed frames' time", m, shown(m.Value))
	}
}

// TestTheClientsLiveP99IsGatedAtTheLiveLimit: the judge holds live.client.p99, read from the
// replay's frames, to the server's live limit of at most 1 s, gated. Frames that arrive 1,001 ms
// after their created_at fail it and the exit fails naming it; frames that arrive 1,000 ms after
// pass it at the limit, and the exit does not name it.
func TestTheClientsLiveP99IsGatedAtTheLiveLimit(t *testing.T) {
	t.Parallel()
	const ms = int64(time.Millisecond)
	for _, c := range []struct {
		after int64
		want  measureState
	}{{1001 * ms, measureFail}, {1000 * ms, measurePass}} {
		mr := newMixRun(&mixSetup{}, newLogger("test", io.Discard))
		mr.winEnd = 100_000 * ms
		var frames []liveFrame
		for i := range int64(100) {
			created := (i + 1) * 100 * ms
			frames = append(frames, liveFrame{socket: int(i % 3), id: i + 1, created: created, at: created + c.after})
		}
		client := mr.framesOf(nil, frames, 3).Client
		measures := runJudgeMeasures(judgeInput{LiveClient: &client})
		m := measureByID(t, measures, "live.client.p99")
		if m.State != c.want || !m.Gated || m.Limit == nil || *m.Limit != 1 || m.Comparison != compareAtMost || m.Value == nil || *m.Value != float64(c.after)/1e9 {
			t.Errorf("with frames %d ms after their created_at live.client.p99 is %+v (value %v, limit %v), want a gated %s at %g s against at most 1 s",
				c.after/ms, m, shown(m.Value), shown(m.Limit), c.want, float64(c.after)/1e9)
		}
		code, named := reportExit(measures)
		if failed := c.want == measureFail; slices.Contains(named, "live.client.p99") != failed || failed && code != exitFailed {
			t.Errorf("with frames %d ms after their created_at the exit is %d naming %q, want live.client.p99 named, with exit 1, only when it fails", c.after/ms, code, named)
		}
	}
}

// TestTheRunRefusesAPlanOfAnotherLoad: with the plan of its own flags, loadgen run -plan goes on to
// its next check, of its credentials or its target, and replay-plan -plan prints its plan. Both
// refuse any other file, by both values of each input that differs, and by the number of the entries
// that differ and the first three: the run before it makes its step's directory, and replay-plan
// with no plan printed.
func TestTheRunRefusesAPlanOfAnotherLoad(t *testing.T) {
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	const target, credentials = "guard: dispatch check failed", "callers present credentials this run holds none of"
	token := credentialFileAt(t, "token", "fixture-token")
	run := func(t *testing.T, plan string, flags []string) (string, error) {
		t.Helper()
		out := filepath.Join(t.TempDir(), "step")
		return out, runLoad(slices.Concat([]string{"-allow-foreign", "-url", "http://127.0.0.1:1", "-listener", "http://127.0.0.1:1", "-nats", "nats://127.0.0.1:1",
			"-nats-mon", "http://127.0.0.1:1", "-pprof", "http://127.0.0.1:1", "-pg", "postgres://postgres@127.0.0.1:1/dispatch",
			"-token-file", token, "-listener-token-file", token, "-events", "0", "-requests", "0", "-out", out, "-plan", plan}, flags))
	}
	replayPlan := func(t *testing.T, plan string, flags []string) (code int, printed, refusal string) {
		t.Helper()
		f, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
		if err != nil {
			t.Fatal(err)
		}
		stdout := os.Stdout
		os.Stdout = f
		defer func() { os.Stdout = stdout }()
		var stderr strings.Builder
		code, _ = runLoadgen(slices.Concat([]string{"replay-plan", "-plan", plan}, flags), io.Discard, &stderr)
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		return code, string(b), stderr.String()
	}
	capture := []string{"-source", "mix", "-mix", mixFixtureFile, "-copy", copyFixtureFile, "-duration", "1m", "-rate-multiple", "0.01", "-session-multiple", "0.01"}
	agents := []string{"-source", "mix", "-mix", agentsMixFile(t), "-copy", copyFixtureFile, "-duration", "1m", "-schedule", mixScheduleFixture,
		"-rate-multiple", "190.75", "-session-multiple", "190.75"}
	agentsAtHalf := slices.Concat(agents, []string{"-share", "0.5"})
	planOf := func(flags []string) mixPlanCounts {
		t.Helper()
		p, err := mixReplayPlanOf(flags)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	own, whole, half := planOf(capture), planOf(agents), planOf(agentsAtHalf)
	noShare := whole
	noShare.Share = 0
	withEntries := func(change func([]mixPlanEntry)) mixPlanCounts {
		p := own
		p.Entries = slices.Clone(own.Entries)
		change(p.Entries)
		return p
	}

	for name, tc := range map[string]struct {
		plan  mixPlanCounts
		flags []string
		next  string
	}{
		"the plan of a capture":          {own, capture, target},
		"a rate summed in another order": {withEntries(func(e []mixPlanEntry) { e[0].PerSecond = math.Nextafter(e[0].PerSecond, 1) }), capture, target},
		"the plan at a share":            {half, agentsAtHalf, credentials},
		"a plan that names no share":     {noShare, agents, credentials},
	} {
		t.Run(name, func(t *testing.T) {
			path := writeTestJSON(t, "plan.json", tc.plan)
			if code, printed, refusal := replayPlan(t, path, tc.flags); code != 0 || !strings.Contains(printed, `"entries"`) {
				t.Errorf("replay-plan with its own plan exits %d saying %q and prints %q, want exit 0 and the plan", code, refusal, printed)
			}
			out, err := run(t, path, tc.flags)
			if err == nil || !strings.Contains(err.Error(), tc.next) {
				t.Fatalf("got %v, want the run to go on to %q", err, tc.next)
			}
			if tc.next != target {
				return
			}
			plan, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if written, err := os.ReadFile(filepath.Join(out, "run.log")); err != nil || !strings.Contains(string(written), "plan file of SHA-256 "+sha256Hex(plan)) {
				t.Errorf("run.log says %q (%v), want the plan file's SHA-256 %s", written, err, sha256Hex(plan))
			}
		})
	}

	refused := func(t *testing.T, path string, flags []string, wants ...string) string {
		t.Helper()
		out, err := run(t, path, flags)
		if err == nil || !strings.HasPrefix(err.Error(), "-plan") {
			t.Fatalf("got %v, want a refusal of -plan", err)
		}
		code, printed, planRefusal := replayPlan(t, path, flags)
		if code != 1 || printed != "" || !strings.HasPrefix(planRefusal, "loadgen replay-plan: -plan") {
			t.Errorf("replay-plan exits %d saying %q and prints %q, want exit 1, a refusal of -plan and no plan", code, planRefusal, printed)
		}
		for _, want := range wants {
			if !strings.Contains(err.Error(), want) || !strings.Contains(planRefusal, want) {
				t.Errorf("the run says %v and replay-plan %q, want a refusal holding %q from each", err, planRefusal, want)
			}
		}
		if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the step's directory after the refusal: %v, want none", err)
		}
		return err.Error()
	}
	copied, err := os.ReadFile(copyFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	otherCopy := credentialFileAt(t, "copy.json", string(copied)+"\n")
	first := own.Entries[0].Name
	for name, tc := range map[string]struct {
		plan  mixPlanCounts
		flags []string
		wants []string
		not   string
	}{
		"another share":                  {half, agents, []string{"share is 0.5 in the plan and 1 in this run"}, "rate_multiple is"},
		"no share, for a run at a share": {noShare, agentsAtHalf, []string{"share is 1 in the plan and 0.5 in this run"}, "rate_multiple is"},
		"another copy":                   {own, slices.Concat(capture, []string{"-copy", otherCopy}), []string{fmt.Sprintf("copy_sha256 is %q in the plan and ", own.CopySHA256)}, "entries differ"},
		"another rate multiple":          {own, slices.Concat(capture, []string{"-rate-multiple", "0.02"}), []string{"rate_multiple is 0.01 in the plan and 0.02 in this run", " entries differ: "}, "share is"},
		"four entries of other counts": {withEntries(func(e []mixPlanEntry) {
			for i := range 4 {
				e[i].Offered++
			}
		}), capture, []string{fmt.Sprintf("4 of %d entries differ: ", len(own.Entries)), first + " is ", own.Entries[1].Name + " is ", own.Entries[2].Name + " is "}, own.Entries[3].Name + " is "},
		"an entry of another name": {withEntries(func(e []mixPlanEntry) { e[0].Name = "GET /absent" }), capture,
			[]string{fmt.Sprintf("2 of %d entries differ: ", len(own.Entries)+1), first + " is absent in the plan", "GET /absent is ", " and absent in this run"}, own.Entries[1].Name + " is "},
		"every input": {mixPlanCounts{MixSHA256: "m", CopySHA256: "c", MixHour: mixHourDay, RateMultiple: 2, Share: 0.5, SessionMultiple: 3, Registered: 4, CorpusMultiple: 5, DurationS: 6,
			Changes: []mixChange{{Text: "add one"}, {Text: "add two"}}, Only: "GET /only", CreateProject: "OTHER", Schedule: &mixPlanSchedule{SHA256: "s", StartMinute: 7}, Items: &mixItemsSource{SHA256: "i"}, Entries: own.Entries}, capture,
			[]string{`mix_sha256 is "m" in`, `copy_sha256 is "c" in`, `items_file.sha256 is "i" in`, `mix_hour is "day" in the plan and "peak" in this run`, "rate_multiple is 2 in", "share is 0.5 in", "session_multiple is 3 in",
				"registered_sessions is 4 in", "corpus_multiple is 5 in", "duration_s is 6 in the plan and 60 in this run", `changes is "add one; add two" in the plan and "" in this run`,
				`only is "GET /only" in`, `create_project is "OTHER" in`, `schedule.sha256 is "s" in`, "schedule.start_minute is 7 in the plan and 0 in this run"}, "entries differ"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := refused(t, writeTestJSON(t, "plan.json", tc.plan), tc.flags, tc.wants...); strings.Contains(got, tc.not) {
				t.Errorf("got %s, want nothing of %q", got, tc.not)
			}
		})
	}

	encoded, err := json.Marshal(own)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ path, want string }{
		"no file":               {filepath.Join(t.TempDir(), "absent.json"), "absent.json"},
		"a file of no plan":     {credentialFileAt(t, "plan.json", `{"mix_sha256":"m","copy_sha256":"c"}`), "is no output of loadgen replay-plan -source mix"},
		"two plans in one file": {credentialFileAt(t, "plan.json", string(encoded)+string(encoded)), "after top-level value"},
	} {
		t.Run(name, func(t *testing.T) { refused(t, tc.path, capture, tc.want) })
	}
	for _, source := range []string{sourceRequests, sourceReplay} {
		if _, err := run(t, "plan.json", []string{"-source", source}); err == nil || !strings.Contains(err.Error(), "-plan applies only to -source mix") {
			t.Errorf("-source %s: got %v, want -plan refused", source, err)
		}
	}
}

// TestMixRecordCountsTheSearchAnswersThatFoundAnItem: each entry of the search family counts its 2xx
// answers in the window that list their items, as an array or an object's results or items, those
// that list at least one, and those that list none at all; an answer outside 2xx or outside the
// window, and any answer of another family, counts for none.
func TestMixRecordCountsTheSearchAnswersThatFoundAnItem(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch path.Base(r.URL.Path) {
		case "hit":
			_, _ = io.WriteString(w, `{"results":[{"key":"A-1"}],"total":1}`)
		case "none":
			_, _ = io.WriteString(w, `{"results":[],"total":0}`)
		case "v2":
			_, _ = io.WriteString(w, `{"items":[{"key":"A-2"}]}`)
		case "related":
			_, _ = io.WriteString(w, `[{"key":"A-3"},{"key":"A-4"}]`)
		case "empty-related":
			_, _ = io.WriteString(w, `[]`)
		case "unlisted":
			_, _ = io.WriteString(w, `{"busy":true}`)
		case "fault":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"results":[{"key":"A-5"}]}`)
		default:
			_, _ = io.WriteString(w, `{"results":[{"key":"A-6"}]}`)
		}
	}))
	defer srv.Close()
	search := &mixEntry{Name: "GET /api/v1/search", Method: "GET", Route: "/api/v1/search", Family: familySearch, source: &mixRoute{}}
	issue := &mixEntry{Name: "GET /api/v1/issues/{key}", Method: "GET", Route: "/api/v1/issues/{key}", Family: familyIssueRead, source: &mixRoute{}}
	mr := newMixRun(&mixSetup{entries: []*mixEntry{search, issue}}, newLogger("test", io.Discard))
	a := newAPI(srv.URL, "", 4)
	recs := newCollector[reqRec](64)
	for _, c := range []struct {
		entry  *mixEntry
		answer string
		in     bool
	}{
		{search, "hit", true}, {search, "hit", true}, {search, "none", true}, {search, "v2", true}, {search, "related", true},
		{search, "empty-related", true}, {search, "unlisted", true}, {search, "fault", true}, {search, "hit", false},
		{issue, "issue", true},
	} {
		mr.send(context.Background(), a, mixRequest{entry: c.entry, method: "GET", path: "/answers/" + c.answer}, c.in, &requestLoad{recs: recs})
	}
	rec := mr.record(recs.snapshot(), nil, nil, mixSocketCounts{})
	got := map[string][3]int64{}
	for _, e := range rec.Entries {
		got[e.Name] = [3]int64{e.SearchAnswers, e.SearchFound, e.SearchUnlisted}
	}
	if want := [3]int64{6, 4, 1}; got[search.Name] != want {
		t.Errorf("the search entry counts %v answers, found and unlisted, want %v", got[search.Name], want)
	}
	if want := [3]int64{}; got[issue.Name] != want {
		t.Errorf("the issue read counts %v search answers, want none", got[issue.Name])
	}
}

// TestAnEventALaterTransactionWroteIsOwedToTheSocketsOpenThen: an event that carries an earlier
// write's marker and that a later transaction wrote, as an edit does for the approval request open on
// its document, is owed to the sockets open when it was written: not to one closed since the marker's
// write, and to one opened since. One of those that did not get it still counts as a miss.
func TestAnEventALaterTransactionWroteIsOwedToTheSocketsOpenThen(t *testing.T) {
	t.Parallel()
	st := &step{cfg: runConfig{duration: 10 * time.Second}, lg: newLogger("test", io.Discard)}
	st.mix = newMixRun(&mixSetup{}, st.lg)
	st.mix.deadline = time.Second
	st.openWindow(time.Unix(1_000, 0))
	mr := st.mix
	at := func(d time.Duration) int64 { return st.winEnd.Add(d).UnixNano() }
	mr.live = &liveSockets{standing: 2, socks: []*liveSocket{
		{life: liveLife{subscribed: at(-20 * time.Second), closed: at(-5 * time.Second)}},
		{life: liveLife{subscribed: at(-20 * time.Second)}},
		{life: liveLife{subscribed: at(-4 * time.Second)}}}}
	mr.writes.add(mixWrite{marker: 1, entry: "POST /api/v1/artifacts/{id}/approval-requests", status: 201, inWindow: true, sent: at(-8040 * time.Millisecond), acked: at(-8 * time.Second)})
	commits := []commitRow{{EventID: 501, Type: "ask.opened", Marker: 1, CreatedNs: at(-8020 * time.Millisecond)}, {EventID: 502, Type: "ask.edited", Marker: 1, CreatedNs: at(-2 * time.Second)}}
	frames := []liveFrame{{socket: 0, id: 501, at: at(-7900 * time.Millisecond)}, {socket: 1, id: 501, at: at(-7900 * time.Millisecond)},
		{socket: 1, id: 502, at: at(-1900 * time.Millisecond)}, {socket: 2, id: 502, at: at(-1900 * time.Millisecond)}}
	if got := mr.framesOf(commits, frames, 2); got.Expected != 4 || got.Got != 4 || got.Missed != 0 {
		t.Errorf("frames %+v, want 501 owed to sockets 0 and 1 and 502 to sockets 1 and 2, each got", got)
	}
	want := []effectsMissedEvent{{EventID: 502, Type: "ask.edited", Write: "POST /api/v1/artifacts/{id}/approval-requests", SocketsOwed: 2, SocketsGot: 1}}
	if got := mr.framesOf(commits, frames[:3], 2); got.Missed != 1 || !reflect.DeepEqual(got.MissedEvents, want) {
		t.Errorf("without 502's frame at socket 2, frames %+v, want that one miss: %+v", got, want)
	}
}

func failedRequestsWritten(t *testing.T, f *failedRequests) (head string, all []byte) {
	t.Helper()
	dir := t.TempDir()
	if err := f.write(dir); err != nil {
		t.Fatal(err)
	}
	all, err := os.ReadFile(filepath.Join(dir, failedRequestsFile))
	if err != nil {
		t.Fatal(err)
	}
	line, _, _ := bytes.Cut(all, []byte{'\n'})
	return string(line), all
}

// The requests that the judge counts as failed each leave a line with the pod that answered, and no line holds the
// text of a search.
func TestEachFailedRequestOfTheWindowLeavesALine(t *testing.T) {
	t.Parallel()
	const pod = "dispatch-5d9c-7x9kq"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Dispatch-Process", pod)
		status, code := http.StatusOK, ""
		switch {
		case strings.HasSuffix(r.URL.Path, "/ED-503"), r.URL.Path == "/api/v1/search":
			status, code = http.StatusServiceUnavailable, "DATABASE_BUSY"
		case strings.HasSuffix(r.URL.Path, "/ED-404"):
			status, code = http.StatusNotFound, "NOT_FOUND"
		case strings.HasSuffix(r.URL.Path, "/ED-304"):
			status = http.StatusNotModified
		case r.URL.Path == "/api/v2/rum/forward":
			status, code = http.StatusServiceUnavailable, "RUM_DISABLED"
		}
		w.WriteHeader(status)
		if code != "" {
			_, _ = fmt.Fprintf(w, `{"error":"refused","code":%q}`, code)
		}
	}))
	defer srv.Close()
	a := newAPI(srv.URL, "", 1)
	defer a.client.CloseIdleConnections()

	issue := &mixEntry{Name: "GET /api/v2/issues/{key}", Method: http.MethodGet, Route: "/api/v2/issues/{key}", source: &mixRoute{}}
	search := &mixEntry{Name: "GET /api/v1/search", Method: http.MethodGet, Route: "/api/v1/search", source: &mixRoute{}}
	rum := &mixEntry{Name: "POST /api/v2/rum/forward", Method: http.MethodPost, Route: "/api/v2/rum/forward", source: &mixRoute{}}
	mr := newMixRun(&mixSetup{entries: []*mixEntry{issue, search, rum}}, newLogger("test", io.Discard))
	load := &requestLoad{recs: newCollector[reqRec](8)}
	before := time.Now()
	for _, sent := range []struct {
		entry *mixEntry
		api   *api
		path  string
		in    bool
	}{
		{issue, a, "/api/v2/issues/ED-503", false},
		{issue, a, "/api/v2/issues/ED-503?exclude=artifacts", true},
		{search, a, "/api/v1/search?keywords_only=true&project=ED&q=merger", true},
		{issue, refusedTestDial(), "/api/v2/issues/ED-7", true},
		{issue, a, "/api/v2/issues/ED-200", true},
		{issue, a, "/api/v2/issues/ED-304", true},
		{issue, a, "/api/v2/issues/ED-404", true},
		{rum, a, "/api/v2/rum/forward", true},
	} {
		mr.send(t.Context(), sent.api, mixRequest{entry: sent.entry, method: sent.entry.Method, path: sent.path}, sent.in, load)
	}

	head, all := failedRequestsWritten(t, &mr.failed)
	if !strings.HasPrefix(head, "# requests of the window that failed: 3, lines kept: 3, dropped: 0;") {
		t.Errorf("the file's first line is %q, want 3 failed requests, all kept", head)
	}
	r := csv.NewReader(bytes.NewReader(all))
	r.Comma, r.Comment = '\t', '#'
	rows, err := r.ReadAll()
	if err != nil || len(rows) == 0 {
		t.Fatalf("the file holds %d rows: %v", len(rows), err)
	}
	for i, row := range rows[1:] {
		at, err := time.Parse(time.RFC3339Nano, row[0])
		if took, tookErr := strconv.ParseFloat(row[6], 64); err != nil || at.Before(before.Truncate(0)) || at.After(time.Now()) || tookErr != nil || took < 0 {
			t.Errorf("line %d was sent at %q and took %q ms", i, row[0], row[6])
		}
		row[0], row[6] = "", ""
	}
	want := [][]string{
		{"sent_at", "method", "route", "address", "status", "error", "took_ms", "pod"},
		{"", "GET", "/api/v2/issues/{key}", "/api/v2/issues/ED-503?exclude=artifacts", "503", "DATABASE_BUSY", "", pod},
		{"", "GET", "/api/v1/search", "/api/v1/search?keywords_only=true&project=ED&q=", "503", "DATABASE_BUSY", "", pod},
		{"", "GET", "/api/v2/issues/{key}", "/api/v2/issues/ED-7", "0", connectRefused, "", ""},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Errorf("the failed requests are\n%q\nwant\n%q", rows, want)
	}
}

func TestTheFailedRequestsFileSaysHowManyLinesItDropped(t *testing.T) {
	t.Parallel()
	e := &mixEntry{Method: http.MethodGet, Route: "/api/v2/issues/{key}"}
	for name, c := range map[string]struct {
		address   string
		add, kept int
	}{
		"lines": {"/api/v2/issues/ED-1", failedRequestsMost + 3, failedRequestsMost},
		"bytes": {"/" + strings.Repeat("a", failedRequestsMostBytes/4), 7, 4},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var f failedRequests
			for range c.add {
				f.add(e, e.address(), c.address, "", 1, reqRec{status: http.StatusBadGateway})
			}
			head, all := failedRequestsWritten(t, &f)
			lines := bytes.Count(all, []byte{'\n'}) - 2
			want := fmt.Sprintf("# requests of the window that failed: %d, lines kept: %d, dropped: %d;", c.add, c.kept, c.add-c.kept)
			if !strings.HasPrefix(head, want) || lines != c.kept {
				t.Errorf("the file holds %d lines under %q, want %d under %q", lines, head, c.kept, want)
			}
		})
	}
}

func TestAnAddressKeepsEachQueryValueButATexts(t *testing.T) {
	t.Parallel()
	check := func(mount, name, value string, text bool) {
		pair := name + "=" + value
		want := "/?" + pair
		if text {
			want = "/?" + name + "="
		}
		if got := addressWithoutText(mount, "/?"+pair); got != want {
			t.Errorf("%s: the address %q is recorded as %q, want %q", mount, "/?"+pair, got, want)
		}
	}
	for mount, q := range mixReadQueries {
		for _, query := range []string{q.Query, q.Browser} {
			for pair := range strings.SplitSeq(query, "&") {
				if name, value, valued := strings.Cut(pair, "="); valued {
					check(mount, name, value, value == string(drawWords))
				}
			}
		}
	}
	for mount, read := range mixItemReads {
		for name := range read.dry {
			check(mount, name, "1", false)
		}
	}
}
