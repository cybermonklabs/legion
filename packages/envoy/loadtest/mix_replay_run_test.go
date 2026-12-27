package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheReplaysDocumentSocketCarriesTheBrowsersDeleteFence: on a server built at the head, the
// replay opens a document socket with the query a page of today's web app sends, in its order:
// schema_creatable, schema_version, delete_count and web_capabilities=document-delete, delete_count
// being the document's count of deletes, which the replay read with its document pools before the
// window: 2 for a document deleted twice and restored. The control is the socket as the replay
// opened it before, with neither delete_count nor web_capabilities, which the server takes for an
// earlier page's.
func TestTheReplaysDocumentSocketCarriesTheBrowsersDeleteFence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	handler := newAgentTestServer(t, database)
	editTestOK(t, handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": "TD", "name": "Document sockets"})
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "TD", "title": "Open the document", "spec": "# Spec\n\nThe page opens the document.\n"})
	var spec string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'TD-1' and is_primary`).Scan(&spec); err != nil {
		t.Fatalf("read TD-1's spec: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into artifact_deletions (artifact_id, delete_count) values ($1::uuid, 2)`, spec); err != nil {
		t.Fatalf("record two deletes of TD-1's spec: %v", err)
	}
	wire := &treesWire{handler: handler, path: "/ws/doc/"}
	server := httptest.NewServer(wire)
	t.Cleanup(server.Close)
	doc := mixDocument{Schema: mixSchema, Routes: []mixRoute{readRoute(http.MethodGet, "/api/v1/artifacts/{id}/text", 2*mixRefuseAbove)},
		Sockets: []mixSocket{{Route: mixDocSocketRoute, MeanConcurrent: 1}}}
	mr, _ := changedDrawer(t, isolatedTestDatabaseURL(t, ctx, database), doc, copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "TD", Issues: 1}}})
	st := &step{lg: newLogger("test", io.Discard), mix: mr}
	st.cfg.ep.dispatch = server.URL
	running, cancel := context.WithCancel(ctx)
	sockets := st.startDocSockets(running)
	read := wire.first(t, "the replay's document socket to reach the server")
	cancel()
	sockets.Wait()
	want := "schema_creatable=" + strconv.Itoa(pmdoc.SchemaCreatable()) + "&schema_version=" + strconv.Itoa(pmdoc.SchemaVersion()) +
		"&delete_count=2&web_capabilities=document-delete"
	if read.path != "/ws/doc/"+spec || read.query != want {
		t.Errorf("the replay opened %s?%s at the server, want /ws/doc/%s?%s", read.path, read.query, spec, want)
	}
}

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

// TestTheRunReadsTheOffsetOfPostgresClock: against the test Postgres, whose clock agrees with the
// runner's, the offset is near 0 and its bound, half the round trip of the read it came from, is
// positive. A Postgres that does not answer leaves both absent and says why.
func TestTheRunReadsTheOffsetOfPostgresClock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	got := readPGClockOffset(ctx, isolatedTestDatabaseURL(t, ctx, storetest.Open(t)))
	if got.Error != "" || got.AheadS == nil || got.BoundS == nil || math.Abs(*got.AheadS) > 0.5 || *got.BoundS <= 0 {
		t.Errorf("the offset read is %+v (ahead %v s, bound %v s), want one within 0.5 s of 0 and a positive bound", got, shown(got.AheadS), shown(got.BoundS))
	}
	failed := readPGClockOffset(ctx, missingPostgresForProbe(t))
	if failed.Error == "" || failed.AheadS != nil || failed.BoundS != nil {
		t.Errorf("a Postgres that does not answer gives the offset %+v, want no offset or bound and the error", failed)
	}
}
