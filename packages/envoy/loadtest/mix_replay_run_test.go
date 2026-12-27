package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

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
	url, err := liveSocketURL(srv.URL)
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
