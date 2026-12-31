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

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
			before.Serving = []string{"pod"}
			before.Copies = openDocsTestCopies(nil)
			state := crdt.New()
			if stored {
				editParagraph(state, rand.New(rand.NewPCG(1, 2)), markerTag(markers.nonce, marker), true, true)
			}
			markers.answer(0, marker, true)
			drive := &openDocsDrive{markers: markers, out: dir, stdout: io.Discard,
				stored: func(context.Context, string) (*crdt.Doc, error) { return state, nil }}
			err := drive.finishMarkers(t.Context(), openDocsMarkersFile{
				Nonce: markers.nonce, Documents: []openDocsMarkersDocument{before},
			})
			if stored && err != nil {
				t.Fatal(err)
			}
			if !stored && (err == nil || !strings.Contains(err.Error(), "not in the stored text")) {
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

func TestOpenDocsMarkersAreCountedInEveryCopy(t *testing.T) {
	const nonce = 7
	tag := func(n int64) string { return markerTag(nonce, n) }
	vector := map[string]uint64{"11": 40, "12": 9}
	const later = "2026-10-29T00:00:01Z"
	for _, c := range []struct {
		name            string
		doc             openDocsMarkersDocument
		text, otherText string
		copies          func([]openDocsMarkerCopy) []openDocsMarkerCopy
		wants           []string
	}{
		{name: "each once", doc: openDocsMarkersDocument{Acknowledged: []int64{1, 11}}, text: "a " + tag(11) + " " + tag(1)},
		{name: "an unanswered edit lost or stored", doc: openDocsMarkersDocument{Acknowledged: []int64{1}, Unanswered: []int64{2, 3}}, text: tag(1) + tag(3)},
		{name: "an acknowledged edit lost beside one that extends its digits", doc: openDocsMarkersDocument{Acknowledged: []int64{1, 11}}, text: tag(11),
			wants: []string{tag(1), "doc-a", "not in the stored text"}},
		{name: "an acknowledged edit stored twice", doc: openDocsMarkersDocument{Acknowledged: []int64{1}}, text: tag(1) + " b " + tag(1),
			wants: []string{tag(1), "doc-a", "in the stored text 2 times"}},
		{name: "an unanswered edit stored twice", doc: openDocsMarkersDocument{Acknowledged: []int64{1}, Unanswered: []int64{2}}, text: tag(1) + tag(2) + tag(2),
			wants: []string{tag(2), "doc-a", "in the stored text 2 times"}},
		{name: "an edit stored in another document", doc: openDocsMarkersDocument{Acknowledged: []int64{1}}, text: tag(1),
			otherText: tag(1), wants: []string{tag(1), "doc-b", "no edit of this document"}},
		{name: "another run's marker", doc: openDocsMarkersDocument{Acknowledged: []int64{1}}, text: tag(1) + markerTag(8, 5) + markerTag(8, 5)},
		{name: "copies that differ", doc: openDocsMarkersDocument{Acknowledged: []int64{1}}, text: tag(1),
			copies: func(all []openDocsMarkerCopy) []openDocsMarkerCopy {
				all[1].StateVector = map[string]uint64{"11": 40, "12": 8}
				return all
			}, wants: []string{"doc-a", "live http://pod", "differ"}},
		{name: "a copy without a client", doc: openDocsMarkersDocument{Acknowledged: []int64{1}}, text: tag(1),
			copies: func(all []openDocsMarkerCopy) []openDocsMarkerCopy {
				all[1].StateVector = map[string]uint64{"11": 40}
				return all
			}, wants: []string{"doc-a", "live http://pod", "differ"}},
		{name: "a copy without an edit acknowledged before it was read", doc: openDocsMarkersDocument{Acknowledged: []int64{1}}, text: tag(1),
			copies: func(all []openDocsMarkerCopy) []openDocsMarkerCopy {
				all[1].Markers = nil
				return all
			}, wants: []string{"doc-a", tag(1), "not in the copy live http://pod"}},
		{name: "a copy without an edit acknowledged after it was read", text: tag(1),
			doc: openDocsMarkersDocument{Acknowledged: []int64{1}, AcknowledgedAt: map[int64]string{1: later}},
			copies: func(all []openDocsMarkerCopy) []openDocsMarkerCopy {
				all[1].Markers = nil
				return all
			}},
		{name: "a copy with an edit twice", doc: openDocsMarkersDocument{Acknowledged: []int64{1}}, text: tag(1),
			copies: func(all []openDocsMarkerCopy) []openDocsMarkerCopy {
				all[2].Markers = []int64{1, 1}
				return all
			}, wants: []string{"doc-a", tag(1), "in the copy socket browser 2 times"}},
		{name: "one copy", doc: openDocsMarkersDocument{Acknowledged: []int64{1}}, text: tag(1),
			copies: func(all []openDocsMarkerCopy) []openDocsMarkerCopy { return all[:1] }, wants: []string{"doc-a", "nothing to compare", "no live copy"}},
		{name: "no edit acknowledged", doc: openDocsMarkersDocument{Unanswered: []int64{1}}, text: tag(1), wants: []string{"no edit was acknowledged"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			doc := c.doc
			doc.ID, doc.Serving, doc.Copies = "doc-a", []string{"pod"}, openDocsTestCopies(vector, doc.Acknowledged...)
			if c.copies != nil {
				doc.Copies = c.copies(doc.Copies)
			}
			if doc.AcknowledgedAt == nil {
				doc.AcknowledgedAt = map[int64]string{}
				for _, n := range doc.Acknowledged {
					doc.AcknowledgedAt[n] = "2026-10-28T23:59:59Z"
				}
			}
			writeFixtureJSON(t, filepath.Join(dir, "markers.json"), openDocsMarkersFile{Nonce: nonce, Documents: []openDocsMarkersDocument{
				doc, {ID: "doc-b", Serving: []string{"pod"}, Copies: openDocsTestCopies(vector)},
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

func TestOpenDocsRecountNeedsOneStoredRowOfEachDocument(t *testing.T) {
	row := openDocsStoredText{ID: "doc", Text: markerTag(7, 1)}
	for name, rows := range map[string][]openDocsStoredText{
		"has two rows": {row, row},
		"has no row":   {{ID: "other"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFixtureJSON(t, filepath.Join(dir, "markers.json"), openDocsMarkersFile{Nonce: 7, Documents: []openDocsMarkersDocument{{
				ID: "doc", Acknowledged: []int64{1}, Serving: []string{"pod"}, Copies: openDocsTestCopies(nil, 1),
			}}})
			openDocsTestStoredText(t, dir, rows...)
			if err := openDocsCheckMarkers(dir, io.Discard); err == nil || !strings.Contains(err.Error(), "document doc "+name) {
				t.Fatalf("recount: %v, want that document doc %s", err, name)
			}
		})
	}
}

func openDocsTestCopies(vector map[string]uint64, markers ...int64) []openDocsMarkerCopy {
	const read = "2026-10-29T00:00:00Z"
	return []openDocsMarkerCopy{
		{Source: "stored", ReadAt: read, StateVector: vector, Markers: markers},
		{Source: "live http://pod", Process: "pod", ReadAt: read, StateVector: vector, Markers: markers},
		{Source: "socket browser", Process: "pod", ReadAt: read, StateVector: vector, Markers: markers},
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

func TestOpenDocsPageReturnsToItsServerAfterItGaveUpTheDocument(t *testing.T) {
	const (
		refuse     = "refuse the connection"
		giveUp     = "serve the page, then close it with 4412"
		neverServe = "close the page with 4412 before it is served"
		lose       = "serve the page, then lose the connection"
	)
	revoked := gws.FormatCloseMessage(contracts.DocumentAdmissionRevokedCloseCode, "")
	for _, tc := range []struct {
		name  string
		steps []string
		want  []string
	}{
		{"it gave up a page that it served", []string{giveUp}, []string{"own", "own"}},
		{"it never served the page", []string{neverServe}, []string{"own", "other"}},
		{"it refused the connection", []string{refuse}, []string{"own", "other"}},
		{"it lost the page, and the other server gave it up", []string{lose, giveUp}, []string{"own", "other", "own"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dialled := make(chan string, len(tc.want))
			var turn atomic.Int64
			upgrader := gws.Upgrader{}
			serve := func(name string) string {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					step := ""
					if n := int(turn.Add(1)); n <= len(tc.steps) {
						step = tc.steps[n-1]
					}
					dialled <- name
					if step == refuse {
						http.Error(w, "", http.StatusServiceUnavailable)
						return
					}
					conn, err := upgrader.Upgrade(w, r, http.Header{"X-Dispatch-Process": []string{name}})
					if err != nil {
						return
					}
					defer conn.Close()
					for range 2 {
						if _, _, err := conn.ReadMessage(); err != nil {
							return
						}
					}
					if step != neverServe {
						if err := sendWholeCopy(conn, crdt.New()); err != nil {
							return
						}
					}
					switch step {
					case giveUp, neverServe:
						_ = conn.WriteControl(gws.CloseMessage, revoked, time.Now().Add(time.Second))
					case lose:
						return
					}
					for {
						if _, _, err := conn.ReadMessage(); err != nil {
							return
						}
					}
				}))
				t.Cleanup(server.Close)
				return server.URL
			}
			drive := &openDocsDrive{targets: newOpenDocsTargets([]string{serve("own"), serve("other")})}
			socket := &openDocsDriveSocket{login: "browser", path: "/", ed: &editorDoc{artifactID: "doc"}}
			ctx, cancel := context.WithCancel(t.Context())
			kept := make(chan struct{})
			go func() {
				defer close(kept)
				drive.keepOpen(ctx, socket, make(chan struct{}, 1), newEditorStats())
			}()
			var got []string
			for range tc.want {
				got = append(got, testwait.Receive(t, "the page to dial a server", dialled))
			}
			cancel()
			testwait.Receive(t, "the page to close", kept)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("the page dialled %q, want %q", got, tc.want)
			}
		})
	}
}
