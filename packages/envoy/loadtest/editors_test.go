package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygows "github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// seededDocument is a document holding a seeded spec, written as Dispatch writes a document it
// creates from markdown (internal/dispatch/docs encodeDocumentTree): the parsed tree through
// pmdoc.Update into the prosemirror fragment, with the marks map, in one transaction.
func seededDocument(t *testing.T) *crdt.Doc {
	t.Helper()
	markdown, _ := specMarkdown(rand.New(rand.NewPCG(1, 1)), "LGA-0001", 4000, false)
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse the seeded spec: %v", err)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment(proofFragment)
	doc.GetMap("marks")
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		t.Fatalf("write the seeded spec: %v", err)
	}
	return doc
}

// render reads doc's tree and renders it as Dispatch does, failing the test when either refuses
// it: a tree outside the Proof schema.
func render(t *testing.T, doc *crdt.Doc) string {
	t.Helper()
	tree, err := pmdoc.Read(doc.GetXmlFragment(proofFragment))
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render the document: %v", err)
	}
	return markdown
}

func TestEditParagraphStaysInsideTheProofSchema(t *testing.T) {
	doc := seededDocument(t)
	r := rand.New(rand.NewPCG(7, 7))
	for i := range 300 {
		text := " " + words[r.IntN(len(words))]
		if i%editorMarkerEvery == 0 {
			text = " " + editorMarker(int64(i))
		}
		if editParagraph(doc, r, text, false) == nil {
			t.Fatalf("edit %d made no update", i)
		}
	}
	markdown := render(t, doc)
	if !strings.Contains(markdown, "\n\nRevision token r0\n\n") {
		t.Fatalf("the edits changed the revision token line:\n%s", markdown)
	}
	if !strings.Contains(markdown, editorMarker(250)) {
		t.Fatalf("the document lacks the marker %s whole:\n%s", editorMarker(250), markdown)
	}
	for _, block := range strings.Split(markdown, "\n\n") {
		if block != strings.TrimSpace(block) && !strings.HasPrefix(block, "|") {
			t.Fatalf("an edit left a paragraph that starts or ends with a space: %q", block)
		}
	}
	// The same edits applied to a copy that only received the updates render the same.
	replica := crdt.New()
	if err := crdt.ApplyUpdateV1(replica, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		t.Fatalf("apply the edited document to a replica: %v", err)
	}
	if got := render(t, replica); got != markdown {
		t.Fatal("a replica of the edited document renders differently")
	}
}

// The open-documents drive's documents are not seeded specs: the 0-byte row's issue has no spec,
// the smallest rows' specs are a heading and one paragraph, a -docs document's first paragraph is
// ordinary text, and a paragraph may hold one character, as one the drive made from the word "a"
// does. The drive's rule types into each of them; the editors' rule into none.
func TestTheDrivesEditTypesIntoEveryDocument(t *testing.T) {
	// copyOf is a socket's copy of a document holding markdown once the room has sent it: the
	// document Dispatch writes from markdown (openDocsTestDocument), or an empty one for none.
	copyOf := func(t *testing.T, markdown string) *crdt.Doc {
		t.Helper()
		doc := crdt.New()
		if markdown == "" {
			return doc
		}
		update, err := openDocsTestDocument(markdown)
		if err != nil {
			t.Fatal(err)
		}
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			t.Fatalf("apply the document to a copy: %v", err)
		}
		return doc
	}
	documents := []struct {
		name, markdown, heading string
		// appends is whether the copy holds no paragraph the drive may type into, so its first
		// edit adds one; blocks is what it holds after the edits, since every later edit types into
		// a paragraph it holds.
		appends bool
		blocks  int
	}{
		{name: "an empty document", appends: true, blocks: 1},
		{name: "a heading and one paragraph", markdown: "# Open document 1\n\nThe outbox publishes each committed event.\n", heading: "# Open document 1", blocks: 2},
		{name: "a heading and a one-character paragraph", markdown: "# Open document 3\n\na\n", heading: "# Open document 3", blocks: 2},
		{name: "a heading alone", markdown: "# Open document 2\n", heading: "# Open document 2", appends: true, blocks: 2},
	}
	for _, tc := range documents {
		t.Run("the drive's rule types into "+tc.name, func(t *testing.T) {
			doc := copyOf(t, tc.markdown)
			r := rand.New(rand.NewPCG(7, 7))
			for i := range 60 {
				word := words[r.IntN(len(words))]
				if editParagraph(doc, r, " "+word, true) == nil {
					t.Fatalf("edit %d made no update", i)
				}
				if i > 0 || !tc.appends {
					continue
				}
				// The first edit adds a paragraph at the document's end that holds the word alone.
				want := word + "\n"
				if tc.markdown != "" {
					want = tc.markdown + "\n" + want
				}
				if got := render(t, doc); got != want {
					t.Fatalf("the first edit of %q made %q, want %q", tc.markdown, got, want)
				}
			}
			markdown := render(t, doc)
			if tc.heading != "" && !strings.HasPrefix(markdown, tc.heading+"\n\n") {
				t.Fatalf("the edits changed the heading line %q:\n%s", tc.heading, markdown)
			}
			blocks := strings.Split(strings.TrimSuffix(markdown, "\n"), "\n\n")
			if len(blocks) != tc.blocks {
				t.Fatalf("the edits made %d blocks, want %d: every edit after the first types into a paragraph the copy holds:\n%s", len(blocks), tc.blocks, markdown)
			}
			// The renderer writes a space at a paragraph's start or end as the reference &#32;.
			for _, block := range blocks {
				if block != strings.TrimSpace(block) || strings.HasPrefix(block, "&#32;") || strings.HasSuffix(block, "&#32;") {
					t.Fatalf("an edit left a paragraph that starts or ends with a space: %q", block)
				}
			}
			replica := crdt.New()
			if err := crdt.ApplyUpdateV1(replica, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
				t.Fatalf("apply the edited document to a replica: %v", err)
			}
			if got := render(t, replica); got != markdown {
				t.Fatalf("a replica of the edited document renders %q, want %q", got, markdown)
			}
		})
	}
	t.Run("the editors' rule still types into none of them", func(t *testing.T) {
		for _, tc := range documents {
			doc := copyOf(t, tc.markdown)
			before := crdt.EncodeStateAsUpdateV1(doc, nil)
			if editParagraph(doc, rand.New(rand.NewPCG(7, 7)), " outbox", false) != nil {
				t.Errorf("the editors' rule made an update on %s", tc.name)
			}
			if !bytes.Equal(crdt.EncodeStateAsUpdateV1(doc, nil), before) {
				t.Errorf("the editors' rule changed %s", tc.name)
			}
		}
	})
}

func TestEditorUpdateAppliesOnARoomAndRelays(t *testing.T) {
	room := "0b6a2c8e-7f4d-4c1a-9e7b-3d2f1a0c9b8e"
	schema := strconv.Itoa(pmdoc.SchemaVersion())
	seeded := crdt.EncodeStateAsUpdateV1(seededDocument(t), nil)
	// A room as Dispatch's document server runs one: ygo's websocket server on Hocuspocus
	// framing, which loads the document from its stored state and admits a token equal to the
	// server's schema version read-write.
	srv := ygows.NewServer()
	srv.HocuspocusFraming = true
	srv.OnTokenAuth = func(_, token string) (ygows.ConnectionConfig, error) {
		return ygows.ConnectionConfig{ReadOnly: token != schema}, nil
	}
	srv.OnLoadDocument = func(_ context.Context, _ string, doc *crdt.Doc) error {
		return crdt.ApplyUpdateV1(doc, seeded, nil)
	}
	mux := http.NewServeMux()
	mux.Handle("/ws/doc/{room}", srv)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + room + "?schema_version=" + schema
	d := &editorDoc{key: "LGA-0001", artifactID: room, editors: 2}
	stats := newEditorStats()
	ctx := context.Background()
	a, err := dialEditor(ctx, url, "person-0", schema, d, stats)
	if err != nil {
		t.Fatalf("connect editor a: %v", err)
	}
	t.Cleanup(a.close)
	b, err := dialEditor(ctx, url, "person-1", schema, d, stats)
	if err != nil {
		t.Fatalf("connect editor b: %v", err)
	}
	t.Cleanup(b.close)
	waitUntil(t, "both editors to sync", func() bool { return a.synced.Load() && b.synced.Load() })

	marker := editorMarker(1)
	var sentAt time.Time
	if err := a.send(rand.New(rand.NewPCG(3, 3)), " "+marker, 1, true, func(at time.Time) { sentAt = at }); err != nil {
		t.Fatalf("send the edit: %v", err)
	}
	waitUntil(t, "the room to acknowledge the edit and b to receive it", func() bool {
		stats.mu.Lock()
		defer stats.mu.Unlock()
		return stats.acked == 1 && len(stats.relayMs) == 1
	})
	stats.mu.Lock()
	refused, readOnly, closes, relay := stats.refused, stats.readOnly, len(stats.closes), stats.relayMs[0]
	markerRelay := slices.Clone(stats.markerRelayMs[1])
	stats.mu.Unlock()
	if refused != 0 || readOnly != 0 || closes != 0 {
		t.Fatalf("refused %d, read-only %d, closes %d; want none", refused, readOnly, closes)
	}
	if relay < 0 || relay > float64(time.Since(sentAt))/1e6 {
		t.Fatalf("relay latency %.3f ms is outside the send-to-now interval", relay)
	}
	if len(markerRelay) != 1 || markerRelay[0] != relay {
		t.Fatalf("marker 1's own deliveries are %v, want the one relay latency %.3f ms", markerRelay, relay)
	}
	roomDoc := srv.GetDoc(room)
	if roomDoc == nil {
		t.Fatal("the room is not resident while its editors are connected")
	}
	markdown := render(t, roomDoc)
	if !strings.Contains(markdown, marker) {
		t.Fatalf("the room's document lacks the marker:\n%s", markdown)
	}
	if got := render(t, b.ydoc); got != markdown {
		t.Fatal("editor b's copy renders differently from the room's")
	}
}

// The summary pairs each marker edit's delivery with that same marker's store wait: a delivery
// counts with its own marker only, a marker with no store wait or no delivery is left out, and a
// marker delivered to two editors counts once among the paired markers and twice in the stat.
func TestTheSummaryPairsEachMarkersDeliveryWithItsOwnStoreWait(t *testing.T) {
	t.Parallel()
	stats := newEditorStats()
	stats.markerRelayMs = map[int64][]float64{1: {130}, 2: {900, 910}, 3: {50}, 4: {70}}
	probe := &durableProbe{foundByMarker: map[int64]float64{1: 100, 2: 880, 3: 60, 5: 40}}
	w := &editorWorkload{cfg: editorConfig{editors: 2, docs: 1, rate: 1}, stats: stats, probe: probe}
	out := w.summary(1)
	if out.PairedMarkers != 3 {
		t.Fatalf("paired markers = %d, want 3 (marker 4 has no store wait, marker 5 no delivery)", out.PairedMarkers)
	}
	// The deliveries over their own stores are 30, 20, 30 and -10 ms.
	if got := out.DeliveryOverStoreMs; got.N != 4 || got.Max != 30 || got.P50 != 20 {
		t.Fatalf("delivery over store = %+v, want n 4, p50 20, max 30", got)
	}
	want := []markerPair{{1, 100, []float64{130}}, {2, 880, []float64{900, 910}}, {3, 60, []float64{50}}}
	if !reflect.DeepEqual(out.MarkerPairs, want) {
		t.Fatalf("marker pairs = %+v, want %+v", out.MarkerPairs, want)
	}
}

// Each in-window marker update's delivery is told by the step's end, found or not, one document
// per case: marker 1 received by its document's other editor 30 ms after its send (delivered,
// found); marker 2 received by nobody while its receiver lasted to the end (not delivered, so
// neither stored nor delivered); marker 3 not received before its receiver's connection ended
// without the room's close frame (unknown); marker 4 sent with no other editor relaying (unknown);
// marker 5 received 50 ms after its send, after its sender had left (delivered, never found: the
// case where an editor reads an edit no store held); marker 6 whose frame could not be written
// (no record). Control: let leave drop the other editors' cursors on the editor that left, as it
// did, and marker 5 reads "not delivered".
func TestEachMarkersDeliveryIsToldByTheStepsEnd(t *testing.T) {
	t.Parallel()
	seeded := crdt.EncodeStateAsUpdateV1(seededDocument(t), nil)
	stats := newEditorStats()
	conn := func(d *editorDoc) *editorConn {
		t.Helper()
		ydoc := crdt.New()
		if err := crdt.ApplyUpdateV1(ydoc, seeded, nil); err != nil {
			t.Fatal(err)
		}
		c := &editorConn{doc: d, stats: stats, ydoc: ydoc, client: ydoc.ClientID(), cursors: map[*editorConn]int{}}
		c.join()
		return c
	}
	sent := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	r := rand.New(rand.NewPCG(9, 9))
	// send makes sender type marker n and records it as editorConn.send does; it returns the update.
	send := func(sender *editorConn, n int64) []byte {
		t.Helper()
		update := editParagraph(sender.ydoc, r, " "+editorMarker(n), false)
		if update == nil {
			t.Fatal("the seeded document took no edit")
		}
		sender.recordSent(sender.ydoc.StateVector().Clock(sender.client), sent, true, n)
		return update
	}
	deliver := func(receiver *editorConn, update []byte, after time.Duration) {
		t.Helper()
		if err := crdt.ApplyUpdateV1(receiver.ydoc, update, nil); err != nil {
			t.Fatal(err)
		}
		receiver.received(sent.Add(after))
	}
	var docs []*editorDoc
	doc := func() *editorDoc {
		d := &editorDoc{key: fmt.Sprintf("LGA-%d", len(docs)+1), editors: 2}
		docs = append(docs, d)
		return d
	}

	d1 := doc()
	s1, a1 := conn(d1), conn(d1)
	deliver(a1, send(s1, 1), 30*time.Millisecond)

	d2 := doc()
	s2, a2 := conn(d2), conn(d2)
	send(s2, 2)

	d3 := doc()
	s3, a3 := conn(d3), conn(d3)
	send(s3, 3)
	a3.uncleanEnd = true
	a3.leave()

	d4 := doc()
	s4 := conn(d4)
	send(s4, 4)

	d5 := doc()
	s5, a5 := conn(d5), conn(d5)
	update5 := send(s5, 5)
	s5.leave()
	deliver(a5, update5, 50*time.Millisecond)

	d6 := doc()
	s6 := conn(d6)
	if track := s6.recordSent(1, sent, true, 6); track != nil {
		track.unsent = true
	}

	// The step's end: every connection still in its document leaves on the editor's own close.
	for _, c := range []*editorConn{s1, a1, s2, a2, s3, s4, a5, s6} {
		c.leave()
	}
	w := &editorWorkload{cfg: editorConfig{editors: 2, docs: len(docs), rate: 1}, stats: stats, docs: docs,
		probe: &durableProbe{foundByMarker: map[int64]float64{1: 10}}}
	out := w.summary(1)
	ms := func(v float64) *float64 { return &v }
	want := []markerDelivery{
		{Marker: 1, Found: true, Receivers: 1, Received: 1, FirstDeliveryMs: ms(30), Delivery: "delivered"},
		{Marker: 2, Receivers: 1, Delivery: "not delivered"},
		{Marker: 3, Receivers: 1, Delivery: "unknown"},
		{Marker: 4, Receivers: 0, Delivery: "unknown"},
		{Marker: 5, Receivers: 1, Received: 1, FirstDeliveryMs: ms(50), Delivery: "delivered"},
	}
	if !reflect.DeepEqual(out.MarkerDeliveries, want) {
		got, _ := json.Marshal(out.MarkerDeliveries)
		wanted, _ := json.Marshal(want)
		t.Fatalf("marker deliveries\n got %s\nwant %s", got, wanted)
	}
	if out.MarkersDeliveredNotFound != 1 || out.MarkersDeliveryUnknownNotFound != 2 || out.MarkersNeitherStoredNorDelivered != 1 {
		t.Fatalf("not found: delivered %d, delivery unknown %d, neither stored nor delivered %d; want 1, 2 and 1",
			out.MarkersDeliveredNotFound, out.MarkersDeliveryUnknownNotFound, out.MarkersNeitherStoredNorDelivered)
	}
}

func TestDialEditorReturnsTheProcessHeader(t *testing.T) {
	room := "0b6a2c8e-7f4d-4c1a-9e7b-3d2f1a0c9b8e"
	schema := strconv.Itoa(pmdoc.SchemaVersion())
	for _, tc := range []struct {
		name, process string
	}{
		{"the upgrade names its process", "dispatch-pod-a"},
		{"an upgrade that names no process gives none", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openDocsTestServe(t, openDocsTestConfig{process: tc.process})
			d := &editorDoc{key: "LGA-0001", artifactID: room, editors: 1}
			c, err := dialEditor(context.Background(), s.wsURL(room), "person-0", schema, d, newEditorStats())
			if err != nil {
				t.Fatalf("connect the editor: %v", err)
			}
			t.Cleanup(c.close)
			if c.process != tc.process {
				t.Fatalf("the editor's process is %q, want %q", c.process, tc.process)
			}
			waitUntil(t, "the editor to sync", c.synced.Load)
		})
	}
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	testwait.WithinPolling(t, 10*time.Second, 5*time.Millisecond, what, done)
}
