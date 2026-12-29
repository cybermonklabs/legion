package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheOpenDocsMixFileHoldsTheReading(t *testing.T) {
	mix, err := openDocsReadMix("open-docs-2026-11-30.json")
	if err != nil {
		t.Fatalf("read committed reading file: %v", err)
	}
	if strings.Contains(mix.Source.Query, "projects/") || strings.Contains(mix.Source.Query, "/views/") || strings.Contains(mix.Source.Query, "/buckets/") {
		t.Errorf("source.query = %q must not name a project, bucket or view", mix.Source.Query)
	}
	if !strings.Contains(mix.Source.ViewAfter30Days, "projects/<project>/locations/global/buckets/<bucket>/views/<view>") {
		t.Errorf("source.view_after_30_days = %q must use placeholders only", mix.Source.ViewAfter30Days)
	}
	if strings.Contains(mix.Source.Log, "/views/") || strings.Contains(mix.Source.Log, "projects/") {
		t.Errorf("source.log = %q must not name a project or view", mix.Source.Log)
	}
}

func TestOpenDocsTargetsSpreadPlacesOverTheAddressesOfAName(t *testing.T) {
	answer, failure := []string{"10.0.0.2", "10.0.0.1"}, error(nil)
	targets := newOpenDocsTargets([]string{"http://dispatch-pods:8766"})
	targets.lookup = func(_ context.Context, host string) ([]string, error) {
		if host != "dispatch-pods" {
			t.Errorf("looked up %q, want the -url's host", host)
		}
		return answer, failure
	}
	places := func() map[string]int {
		held := map[string]int{}
		for place := range 4 {
			base, _ := targets.at(place)
			held[base]++
		}
		return held
	}
	closed := func(changed <-chan struct{}) bool {
		select {
		case <-changed:
			return true
		default:
			return false
		}
	}
	if err := targets.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, want := places(), map[string]int{"http://10.0.0.1:8766": 2, "http://10.0.0.2:8766": 2}; !maps.Equal(got, want) {
		t.Fatalf("places %v, want %v", got, want)
	}
	_, changed := targets.at(0)
	answer = []string{"10.0.0.1", "10.0.0.2"}
	if err := targets.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if closed(changed) {
		t.Error("the same addresses in another order moved the sockets")
	}
	answer = []string{"10.0.0.1", "10.0.0.3"}
	if err := targets.refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !closed(changed) {
		t.Error("a replaced address told no socket")
	}
	want := map[string]int{"http://10.0.0.1:8766": 2, "http://10.0.0.3:8766": 2}
	if got := places(); !maps.Equal(got, want) {
		t.Errorf("places after a replacement %v, want %v", got, want)
	}
	for _, c := range []struct {
		name    string
		answer  []string
		failure error
	}{{name: "no address"}, {name: "a failed lookup", failure: errors.New("no such host")}} {
		answer, failure = c.answer, c.failure
		if err := targets.refresh(t.Context()); err == nil {
			t.Errorf("%s: refresh reported nothing", c.name)
		}
		if got := places(); !maps.Equal(got, want) {
			t.Errorf("%s: places %v, want the last ones %v", c.name, got, want)
		}
	}
}

func TestAnEditorTiesEachAnswerToItsOwnMarker(t *testing.T) {
	got := map[int64]bool{}
	conn := &editorConn{
		doc:   &editorDoc{answered: func(marker int64, applied bool) { got[marker] = applied }},
		stats: newEditorStats(),
		acks:  []ackWait{{}, {update: true, inWindow: true, marker: 7}, {update: true, inWindow: true, marker: 8}, {update: true, marker: 9}},
	}
	for _, applied := range []uint64{1, 1, 0} {
		frame := encoding.EncodeBytes(func(e *encoding.Encoder) {
			e.WriteVarString("doc")
			e.WriteVarUint(hocuspocusSyncStatus)
			e.WriteVarUint(applied)
		})
		if err := conn.handle(frame, testwait.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if want := map[int64]bool{7: true, 8: false}; !maps.Equal(got, want) {
		t.Errorf("answers %v, want %v", got, want)
	}
	if !conn.awaitsAnswer() {
		t.Error("the update with no answer yet is not awaited")
	}
}

func TestAnEditorRecordsAMarkerBeforeRemovingItsAnswer(t *testing.T) {
	markers := newOpenDocsMarkers(1)
	marker := markers.next(0)
	conn := &editorConn{stats: newEditorStats(), acks: []ackWait{{update: true, inWindow: true, marker: marker}}}
	pending := false
	conn.doc = &editorDoc{answered: func(n int64, applied bool) {
		pending = len(conn.acks) == 1
		markers.answer(0, n, applied)
	}}
	frame := encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarString("doc")
		e.WriteVarUint(hocuspocusSyncStatus)
		e.WriteVarUint(1)
	})
	if err := conn.handle(frame, testwait.Now()); err != nil {
		t.Fatal(err)
	}
	if !pending {
		t.Error("the answer left the queue before its marker was recorded")
	}
	doc := markers.document(0, "doc")
	if conn.awaitsAnswer() || len(doc.Unanswered) != 0 || !slices.Equal(doc.Acknowledged, []int64{marker}) {
		t.Fatalf("after the answer: pending %t, markers %+v", conn.awaitsAnswer(), doc)
	}
}

func TestOpenDocsWaitsForAnswersOnAMovingSocket(t *testing.T) {
	accepted := make(chan *gws.Conn, 1)
	upgrader := gws.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err == nil {
			accepted <- conn
		}
	}))
	defer server.Close()
	conn, err := dialEditor(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), "editor", "token",
		&editorDoc{artifactID: "doc"}, newEditorStats())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.close()
	peer := testwait.Receive(t, "the moving socket's websocket", accepted)
	defer peer.Close()
	go func() {
		for {
			if _, _, err := peer.ReadMessage(); err != nil {
				return
			}
		}
	}()
	conn.ackMu.Lock()
	conn.acks = append(conn.acks, ackWait{update: true})
	conn.ackMu.Unlock()
	socket := &openDocsDriveSocket{}
	socket.current.Store(conn)
	drive := &openDocsDrive{targets: newOpenDocsTargets([]string{"http://new"})}
	changed := make(chan struct{})
	close(changed)
	moved := make(chan bool, 1)
	go func() { moved <- drive.holdOpen(t.Context(), socket, conn, "http://old", changed) }()
	testwait.Eventually(t, "the socket to wait while moving", func() bool { return socket.moving.Load() == conn })
	if !socket.awaitsAnswers() {
		t.Fatal("a moving socket's unanswered edit was omitted")
	}
	select {
	case <-moved:
		t.Fatal("the socket moved before its edit was answered")
	default:
	}
	frame := encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarString("doc")
		e.WriteVarUint(hocuspocusSyncStatus)
		e.WriteVarUint(1)
	})
	if err := peer.WriteMessage(gws.BinaryMessage, frame); err != nil {
		t.Fatal(err)
	}
	if !testwait.Receive(t, "the socket to finish moving", moved) || socket.awaitsAnswers() || socket.moving.Load() != nil {
		t.Fatal("the answered socket did not finish moving")
	}
}

func TestOpenDocsFinalMarkersIncludeAnswersReceivedWhileClosing(t *testing.T) {
	for _, stored := range []bool{true, false} {
		t.Run(map[bool]string{true: "stored", false: "lost"}[stored], func(t *testing.T) {
			dir := t.TempDir()
			markers := newOpenDocsMarkers(1)
			marker := markers.next(0)
			before := markers.document(0, "doc")
			before.Copies = []openDocsMarkerCopy{{Source: "stored"}, {Source: "socket browser"}}
			state := crdt.New()
			if stored {
				editParagraph(state, rand.New(rand.NewPCG(1, 2)), markerTag(markers.nonce, marker), true, true)
			}
			update := crdt.EncodeStateAsUpdateV1(state, nil)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(openDocsYjsState{Stored: update})
			}))
			defer server.Close()
			markers.answer(0, marker, true)
			drive := &openDocsDrive{markers: markers, out: dir, stdout: io.Discard, api: newAPI(server.URL, "token", 1)}
			defer drive.api.client.CloseIdleConnections()
			err := drive.finishMarkers(t.Context(), openDocsMarkersFile{
				Nonce: markers.nonce, Documents: []openDocsMarkersDocument{before},
			})
			if stored && err != nil {
				t.Fatal(err)
			}
			if !stored && (err == nil || !strings.Contains(err.Error(), "not stored")) {
				t.Fatalf("a late acknowledged edit absent from storage: %v", err)
			}
			var file openDocsMarkersFile
			if err := readJSONFile(filepath.Join(dir, "markers.json"), &file); err != nil {
				t.Fatal(err)
			}
			got := file.Documents[0]
			if len(got.Unanswered) != 0 || !slices.Equal(got.Acknowledged, []int64{marker}) {
				t.Fatalf("final marker classifications: %+v", got)
			}
			if _, err := time.Parse(time.RFC3339Nano, got.AcknowledgedAt[marker]); err != nil {
				t.Fatalf("final acknowledgement has no timestamp: %+v", got)
			}
		})
	}
}

func TestAnEditorSendsAndRenewsAwareness(t *testing.T) {
	accepted := make(chan *gws.Conn, 1)
	upgrader := gws.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err == nil {
			accepted <- conn
		}
	}))
	defer server.Close()
	stats := newEditorStats()
	conn, err := dialEditor(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), "editor", "token",
		&editorDoc{artifactID: "doc", anyParagraph: true}, stats)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.close()
	peer := testwait.Receive(t, "the editor's websocket", accepted)
	defer peer.Close()
	_ = peer.SetReadDeadline(time.Now().Add(25 * time.Second))
	read := func(want uint64) *encoding.Decoder {
		t.Helper()
		_, frame, err := peer.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		decoder := encoding.NewDecoder(frame)
		doc, err := decoder.ReadVarString()
		if err != nil || doc != "doc" {
			t.Fatalf("frame document %q, %v", doc, err)
		}
		tag, err := decoder.ReadVarUint()
		if err != nil || tag != want {
			t.Fatalf("frame kind %d, %v; want %d", tag, err, want)
		}
		return decoder
	}
	read(hocuspocusAuth)
	step1 := read(hocuspocusSync).RemainingBytes()
	step2, err := ygsync.EncodeSyncStep2(crdt.New(), step1)
	if err != nil {
		t.Fatal(err)
	}
	frame := encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarString("doc")
		e.WriteVarUint(hocuspocusSync)
		e.WriteRaw(step2)
	})
	if err := peer.WriteMessage(gws.BinaryMessage, frame); err != nil {
		t.Fatal(err)
	}
	awareness := func(wantClock, wantEdit uint64) {
		t.Helper()
		payload, err := read(hocuspocusAwareness).ReadVarBytes()
		if err != nil {
			t.Fatal(err)
		}
		d := encoding.NewDecoder(payload)
		count, e1 := d.ReadVarUint()
		client, e2 := d.ReadVarUint()
		clock, e3 := d.ReadVarUint()
		raw, e4 := d.ReadVarString()
		var state struct {
			User struct {
				Name string `json:"name"`
			} `json:"user"`
			Cursor struct {
				Edit uint64 `json:"edit"`
			} `json:"cursor"`
		}
		e5 := json.Unmarshal([]byte(raw), &state)
		if errors.Join(e1, e2, e3, e4, e5) != nil || count != 1 || client != uint64(conn.client) ||
			clock != wantClock || state.User.Name == "" || state.Cursor.Edit != wantEdit {
			t.Fatalf("awareness count %d client %d clock %d state %s, errors %v; want clock %d edit %d",
				count, client, clock, raw, errors.Join(e1, e2, e3, e4, e5), wantClock, wantEdit)
		}
		frame := encoding.EncodeBytes(func(e *encoding.Encoder) {
			e.WriteVarString("doc")
			e.WriteVarUint(hocuspocusAwareness)
			e.WriteVarBytes(payload)
		})
		if err := peer.WriteMessage(gws.BinaryMessage, frame); err != nil {
			t.Fatal(err)
		}
	}
	awareness(1, 0)
	testwait.Eventually(t, "the editor to finish sync", conn.synced.Load)
	if err := conn.send(rand.New(rand.NewPCG(1, 2)), " edit", 0, true, nil); err != nil {
		t.Fatal(err)
	}
	read(hocuspocusSync)
	awareness(2, 1)
	awareness(3, 1)
	testwait.Eventually(t, "three successful awareness sends and receipts", func() bool {
		stats.mu.Lock()
		defer stats.mu.Unlock()
		return stats.awarenessSent == 3 && stats.awarenessReceived == 3
	})
	bad := encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarString("doc")
		e.WriteVarUint(hocuspocusSyncStatus)
	})
	if err := conn.handle(bad, time.Now()); err == nil {
		t.Fatal("a truncated acknowledgement was accepted")
	}
}

func TestOpenDocsHandoverRequiresOwnersAndEveryLiveProcess(t *testing.T) {
	const nonce = 7
	at := func(n int) string { return openDocsSeriesTestAt(time.Duration(n) * time.Second) }
	vector := map[string]uint64{"11": 40}
	copies := []openDocsMarkerCopy{
		{Source: "stored", StateVector: vector},
		{Source: "live http://pod-b", Process: "pod-b", StateVector: vector},
		{Source: "live http://pod-c", Process: "pod-c", StateVector: vector},
		{Source: "socket browser", Process: "pod-b", StateVector: vector},
	}
	for _, tc := range []struct {
		name   string
		change func(*openDocsMarkersFile, *openDocsHandover)
		want   string
	}{
		{name: "a replaced owner and two live processes"},
		{name: "one of two owner moves has bracketing markers", change: func(_ *openDocsMarkersFile, h *openDocsHandover) {
			h.Owners = append([]openDocsHandoverOwner{{Doc: "doc", At: at(1), Owner: "earlier-owner", Fence: 3}}, h.Owners...)
		}},
		{name: "no owner moved", change: func(_ *openDocsMarkersFile, h *openDocsHandover) { h.Owners[1].Owner = "owner-a" }, want: "no owner moved"},
		{name: "no fence raised", change: func(_ *openDocsMarkersFile, h *openDocsHandover) { h.Owners[1].Fence = 4 }, want: "fence"},
		{name: "only one process served", change: func(f *openDocsMarkersFile, _ *openDocsHandover) { f.Documents[0].Serving = []string{"pod-b"} }, want: "only 1 process"},
		{name: "a browser cannot replace a live room", change: func(f *openDocsMarkersFile, _ *openDocsHandover) {
			f.Documents[0].Copies = slices.Delete(f.Documents[0].Copies, 2, 3)
		}, want: "pod-c has no live copy"},
		{name: "a process identity is missing", change: func(f *openDocsMarkersFile, _ *openDocsHandover) { f.Documents[0].Serving = []string{"pod-b", ""} }, want: "only 1 process"},
		{name: "a replaced process ended outside the window", change: func(_ *openDocsMarkersFile, h *openDocsHandover) { h.Processes[0].Ended = at(-1) }, want: "outside the measured window"},
		{name: "an owner moved only after the window", change: func(_ *openDocsMarkersFile, h *openDocsHandover) { h.Owners[1].At = at(61) }, want: "no owner moved"},
		{name: "a process was omitted", change: func(_ *openDocsMarkersFile, h *openDocsHandover) { h.Processes = h.Processes[1:] }, want: "pod-a has no lifetime"},
		{name: "no process ended", change: func(_ *openDocsMarkersFile, h *openDocsHandover) { h.Processes[0].Ended = "" }, want: "no serving process ended inside"},
		{name: "an unrelated process ended", change: func(_ *openDocsMarkersFile, h *openDocsHandover) {
			h.Processes[0].Ended = ""
			h.Processes = append(h.Processes, openDocsHandoverProcess{Process: "unrelated", Ended: at(30)})
		}, want: "no serving process ended inside"},
		{name: "a process ended at the window start", change: func(_ *openDocsMarkersFile, h *openDocsHandover) { h.Processes[0].Ended = at(0) }, want: "no serving process ended inside"},
		{name: "a process ended at the window end", change: func(_ *openDocsMarkersFile, h *openDocsHandover) { h.Processes[0].Ended = at(60) }, want: "no serving process ended inside"},
		{name: "old markers have no timestamps", change: func(f *openDocsMarkersFile, _ *openDocsHandover) { f.Documents[0].AcknowledgedAt = nil }, want: "unproven"},
		{name: "markers only before the move", change: func(f *openDocsMarkersFile, _ *openDocsHandover) { f.Documents[0].AcknowledgedAt[2] = at(14) }, want: "before and after"},
		{name: "markers only after the move", change: func(f *openDocsMarkersFile, _ *openDocsHandover) { f.Documents[0].AcknowledgedAt[1] = at(46) }, want: "before and after"},
		{name: "markers inside the uncertain move interval", change: func(f *openDocsMarkersFile, _ *openDocsHandover) {
			f.Documents[0].AcknowledgedAt = map[int64]string{1: at(20), 2: at(40)}
		}, want: "before and after"},
		{name: "markers outside the measured window", change: func(f *openDocsMarkersFile, _ *openDocsHandover) {
			f.Documents[0].AcknowledgedAt = map[int64]string{1: at(-1), 2: at(61)}
		}, want: "before and after"},
		{name: "an invalid acknowledgement timestamp", change: func(f *openDocsMarkersFile, _ *openDocsHandover) { f.Documents[0].AcknowledgedAt[1] = "invalid" }, want: "unproven"},
		{name: "unacknowledged markers cannot bracket a move", change: func(f *openDocsMarkersFile, _ *openDocsHandover) {
			f.Documents[0].Acknowledged = []int64{1}
			f.Documents[0].Unanswered = []int64{2}
		}, want: "before and after"},
		{name: "another document cannot bracket a move", change: func(f *openDocsMarkersFile, _ *openDocsHandover) {
			f.Documents = append(f.Documents, openDocsMarkersDocument{ID: "other", Acknowledged: []int64{3, 4}, AcknowledgedAt: map[int64]string{3: at(10), 4: at(50)},
				Copies: slices.Clone(copies)})
			f.Documents[0].AcknowledgedAt[2] = at(14)
		}, want: "before and after"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			file := openDocsMarkersFile{Nonce: nonce, Documents: []openDocsMarkersDocument{{
				ID: "doc", Sockets: 2, Processes: []string{"pod-a", "pod-b", "pod-c"}, Serving: []string{"pod-b", "pod-c"},
				Acknowledged: []int64{1, 2}, AcknowledgedAt: map[int64]string{1: at(10), 2: at(50)}, Copies: slices.Clone(copies),
			}}}
			handover := openDocsHandover{
				Measured:  openDocsSeriesWindow{From: at(0), To: at(60)},
				Processes: []openDocsHandoverProcess{{Process: "pod-a", Ended: at(30)}, {Process: "pod-b"}, {Process: "pod-c"}},
				Owners:    []openDocsHandoverOwner{{Doc: "doc", At: at(15), Owner: "owner-a", Fence: 4}, {Doc: "doc", At: at(45), Owner: "owner-b", Fence: 5}},
			}
			if tc.change != nil {
				tc.change(&file, &handover)
			}
			writeFixtureJSON(t, filepath.Join(dir, "markers.json"), file)
			writeFixtureJSON(t, filepath.Join(dir, "open-docs.json"), openDocsReport{
				Started: new(at(0)), DurationS: 60,
				Sockets: []openDocsReportSocket{
					{Doc: "doc", Process: "warmup-only", Opened: at(-20), Closed: at(-1)},
					{Doc: "doc", Process: "pod-a", Opened: at(0), Closed: at(30)},
					{Doc: "doc", Process: "pod-b", Opened: at(0)},
					{Doc: "doc", Process: "pod-c", Opened: at(30)},
				},
			})
			path := filepath.Join(dir, "handover.json")
			writeFixtureJSON(t, path, handover)
			openDocsTestStoredText(t, dir, openDocsStoredText{ID: "doc", Text: markerTag(nonce, 1) + markerTag(nonce, 2)},
				openDocsStoredText{ID: "other", Text: markerTag(nonce, 3) + markerTag(nonce, 4)})
			err := openDocsDriveRunWith(t.Context(), []string{"-recount", dir, "-handover", path},
				openDocsDriveDeps{stdout: io.Discard, stderr: io.Discard})
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("handover: %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var kept openDocsMarkersFile
			if err := readJSONFile(filepath.Join(dir, "markers.json"), &kept); err != nil {
				t.Fatal(err)
			}
			if kept.Handover == nil || kept.Handover.Processes[0].Ended != at(30) {
				t.Fatal("the replaced process's end time was not retained")
			}
			if !slices.Equal(kept.Documents[0].Processes, []string{"pod-a", "pod-b", "pod-c"}) ||
				kept.Handover.Measured != (openDocsSeriesWindow{From: at(0), To: at(60)}) {
				t.Fatalf("handover evidence has the wrong measured window or serving history: %+v", kept)
			}
			if err := openDocsCheckMarkers(dir, io.Discard); err != nil {
				t.Fatalf("recount retained handover: %v", err)
			}
		})
	}
}

func TestOpenDocsMarkersWithoutQualificationDoNotJudgeHandover(t *testing.T) {
	dir := t.TempDir()
	writeFixtureJSON(t, filepath.Join(dir, "markers.json"), openDocsMarkersFile{Nonce: 7, Documents: []openDocsMarkersDocument{{
		ID: "doc", Acknowledged: []int64{1}, Copies: []openDocsMarkerCopy{{Source: "stored"}, {Source: "socket browser"}},
	}}})
	openDocsTestStoredText(t, dir, openDocsStoredText{ID: "doc", Text: markerTag(7, 1)})
	var out bytes.Buffer
	if err := openDocsDriveRunWith(t.Context(), []string{"-recount", dir}, openDocsDriveDeps{stdout: &out, stderr: io.Discard}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "handover not judged") {
		t.Fatalf("unqualified recount did not state its limit: %s", out.String())
	}
}

func TestOpenDocsCopiesRequireTheProcessesServingTheRoom(t *testing.T) {
	var loaded atomic.Bool
	loaded.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		state := openDocsYjsState{Stored: crdt.EncodeStateAsUpdateV1(crdt.New(), nil)}
		if loaded.Load() {
			state.Live = state.Stored
		}
		_ = json.NewEncoder(w).Encode(state)
	}))
	defer server.Close()
	drive := &openDocsDrive{api: newAPI(server.URL, "token", 1), targets: newOpenDocsTargets([]string{server.URL}),
		docs: []*openDocsDocument{{id: "doc", sockets: 2}}}
	defer drive.api.client.CloseIdleConnections()
	drive.targets.recordProcess(server.URL, "pod")
	conn := &editorConn{process: "pod", ydoc: crdt.New()}
	conn.synced.Store(true)
	socket := &openDocsDriveSocket{doc: 0, login: "browser"}
	socket.current.Store(conn)
	sockets := []*openDocsDriveSocket{socket}
	copies, err := drive.copies(t.Context(), 0, sockets)
	if err != nil || len(copies) != 3 {
		t.Fatalf("loaded room copies %v: %v", copies, err)
	}
	document := openDocsMarkersDocument{ID: "doc", Sockets: 2, Serving: []string{"pod"}, Copies: copies}
	if faults := openDocsLiveFaults(document); len(faults) != 0 {
		t.Fatalf("loaded room: %v", faults)
	}
	loaded.Store(false)
	document.Copies, err = drive.copies(t.Context(), 0, sockets)
	if err != nil {
		t.Fatal(err)
	}
	if faults := openDocsLiveFaults(document); len(faults) != 1 || !strings.Contains(faults[0], "pod has no live copy") {
		t.Fatalf("missing live room: %v", faults)
	}
}

func TestOpenDocsMarkersAreCountedInTheStoredText(t *testing.T) {
	const nonce = 7
	tag := func(n int64) string { return markerTag(nonce, n) }
	vector := map[string]uint64{"11": 40, "12": 9}
	same := []openDocsMarkerCopy{{Source: "stored", StateVector: vector}, {Source: "socket opendocs-0-0", StateVector: vector}}
	for _, c := range []struct {
		name                     string
		acknowledged, unanswered []int64
		copies                   []openDocsMarkerCopy
		text, otherText          string
		wants                    []string
	}{
		{name: "each once", acknowledged: []int64{1, 11}, text: "a " + tag(11) + " " + tag(1)},
		{name: "an unanswered edit lost or stored", acknowledged: []int64{1}, unanswered: []int64{2, 3}, text: tag(1) + tag(3)},
		{name: "an acknowledged edit lost beside one that extends its digits", acknowledged: []int64{1, 11}, text: tag(11),
			wants: []string{tag(1), "doc-a", "not stored"}},
		{name: "an acknowledged edit stored twice", acknowledged: []int64{1}, text: tag(1) + " b " + tag(1),
			wants: []string{tag(1), "doc-a", "stored 2 times"}},
		{name: "an unanswered edit stored twice", acknowledged: []int64{1}, unanswered: []int64{2}, text: tag(1) + tag(2) + tag(2),
			wants: []string{tag(2), "doc-a", "stored 2 times"}},
		{name: "an edit stored in another document", acknowledged: []int64{1}, text: tag(1),
			otherText: tag(1), wants: []string{tag(1), "doc-b", "no edit of this document"}},
		{name: "another run's marker", acknowledged: []int64{1}, text: tag(1) + markerTag(8, 5) + markerTag(8, 5)},
		{name: "copies that differ", acknowledged: []int64{1}, text: tag(1),
			copies: append(slices.Clone(same), openDocsMarkerCopy{Source: "live http://10.0.0.2:8766", StateVector: map[string]uint64{"11": 40, "12": 8}}),
			wants:  []string{"doc-a", "live http://10.0.0.2:8766", "differ"}},
		{name: "a copy without a client", acknowledged: []int64{1}, text: tag(1),
			copies: append(slices.Clone(same), openDocsMarkerCopy{Source: "live http://10.0.0.2:8766", StateVector: map[string]uint64{"11": 40}}),
			wants:  []string{"doc-a", "live http://10.0.0.2:8766", "differ"}},
		{name: "one copy", acknowledged: []int64{1}, text: tag(1), copies: same[:1],
			wants: []string{"doc-a", "nothing to compare"}},
		{name: "no edit acknowledged", unanswered: []int64{1}, text: tag(1), wants: []string{"no edit was acknowledged"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			copies := c.copies
			if copies == nil {
				copies = same
			}
			writeFixtureJSON(t, filepath.Join(dir, "markers.json"), openDocsMarkersFile{Nonce: nonce, Documents: []openDocsMarkersDocument{
				{ID: "doc-a", Acknowledged: c.acknowledged, Unanswered: c.unanswered, Copies: copies},
				{ID: "doc-b", Copies: same},
			}})
			openDocsTestStoredText(t, dir, openDocsStoredText{ID: "doc-a", Text: c.text}, openDocsStoredText{ID: "doc-b", Text: c.otherText})
			err := openDocsDriveRunWith(t.Context(), []string{"-recount", dir}, openDocsDriveDeps{stdout: io.Discard, stderr: io.Discard})
			if len(c.wants) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("the count passed")
			}
			for _, want := range c.wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the count said %q, want it to name %q", err, want)
				}
			}
		})
	}
}

func openDocsTestStoredText(t *testing.T, dir string, texts ...openDocsStoredText) {
	t.Helper()
	var b bytes.Buffer
	for _, text := range texts {
		if err := json.NewEncoder(&b).Encode(text); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "stored-text.jsonl"), b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}
