package main

import (
	"context"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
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
		if editParagraph(doc, r, text) == nil {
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
	if err := a.send(rand.New(rand.NewPCG(3, 3)), " "+marker, true, func(at time.Time) { sentAt = at }); err != nil {
		t.Fatalf("send the edit: %v", err)
	}
	waitUntil(t, "the room to acknowledge the edit and b to receive it", func() bool {
		stats.mu.Lock()
		defer stats.mu.Unlock()
		return stats.acked == 1 && len(stats.relayMs) == 1
	})
	stats.mu.Lock()
	refused, readOnly, closes, relay := stats.refused, stats.readOnly, len(stats.closes), stats.relayMs[0]
	stats.mu.Unlock()
	if refused != 0 || readOnly != 0 || closes != 0 {
		t.Fatalf("refused %d, read-only %d, closes %d; want none", refused, readOnly, closes)
	}
	if relay < 0 || relay > float64(time.Since(sentAt))/1e6 {
		t.Fatalf("relay latency %.3f ms is outside the send-to-now interval", relay)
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

// TestEditorSchedulesAreNoOtherGenerators: under one -rng-seed, each editor's schedule is its own.
// A schedule's first arrival is the first number its stream draws, so two schedules on one
// stream, at one rate from one start, first arrive at one instant. With every schedule of a
// two-population step with unit sessions and three editors at one rate, no two first arrive
// together: editor 0 does not first type when the unit sessions first start, nor editors 1 and 2
// when the loop population first writes and first reads, as they did when editor i drew stream
// 3+i. Editor 0 and the unit sessions each draw one number at an arrival, so on one stream they
// would arrive together throughout; editor 0 types at none of the instants a unit session starts.
func TestEditorSchedulesAreNoOtherGenerators(t *testing.T) {
	sf, ls := planFixtureSeed(8), loopTestSeed(t)
	mix, err := parseEventMix(defaultEventMix)
	if err != nil {
		t.Fatal(err)
	}
	loopMix, err := parseEventMix(loopEventMix)
	if err != nil {
		t.Fatal(err)
	}
	loopRoutes, err := loadRouteMix(specLoopRouteMixName)
	if err != nil {
		t.Fatal(err)
	}
	baselineRoutes, err := loadRouteMix("")
	if err != nil {
		t.Fatal(err)
	}
	const rate = 5.0
	cfg := runConfig{
		bothSeeds: true, seedPath: "/loadtest/seed.json", loopSeedPath: "/loadtest/loopseed.seed.json", loop: ls,
		sessions: 4, events: 2 * rate, requests: 2 * rate, baselineEvents: rate, baselineRequests: rate,
		warmup: 10 * time.Second, duration: 30 * time.Second,
		mix: mix, loopMix: loopMix, routes: loopRoutes, baselineRoutes: baselineRoutes,
		human: 0.1, rngSeed: 5, unitStarts: rate, unitLife: time.Second,
		editors: editorConfig{editors: 3, rate: rate, docs: 1},
	}
	st := newStep(cfg, sf, log.New(io.Discard, "", 0), 0)
	st.openWindow(time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC))

	// Each schedule is walked as the step walks it: a population's writes and reads as
	// runEvents and runRequests do, the unit sessions' starts as runUnits does, and each
	// editor's updates as startEditors does.
	type first struct {
		name string
		at   time.Time
	}
	var firsts []first
	for _, p := range st.pops {
		for _, s := range []struct {
			what   string
			stream uint64
			rate   float64
		}{{"writes", p.eventStream, p.events}, {"reads", p.requestStream, p.requests}} {
			openLoopPlan(st.cfg.rngSeed, s.stream, st.ratePlan(s.rate), st.winStart, st.winEnd, func(_ *rand.Rand, at time.Time, _ bool) bool {
				firsts = append(firsts, first{"the " + p.name + " population's " + s.what, at})
				return false
			})
		}
	}
	var units []time.Time
	planUnitStarts(cfg.rngSeed, cfg.unitStarts, cfg.unitLife, newUnitPlacer(ls, unitCapPerProposal), st.start, st.winStart, st.winEnd,
		func(u unitStart) bool {
			units = append(units, u.At)
			return true
		})
	if len(units) == 0 {
		t.Fatal("the unit sessions start none")
	}
	firsts = append(firsts, first{"the unit sessions' starts", units[0]})
	editors := make([][]time.Time, cfg.editors.editors)
	for i := range editors {
		st.planEditor(i, func(at time.Time, _ bool, _ string) bool {
			editors[i] = append(editors[i], at)
			return true
		})
		if len(editors[i]) == 0 {
			t.Fatalf("editor %d types nothing", i)
		}
		firsts = append(firsts, first{"editor " + strconv.Itoa(i) + "'s updates", editors[i][0]})
	}
	if len(firsts) != 8 {
		t.Fatalf("walked %d schedules, want both populations' writes and reads, the unit sessions' starts and three editors", len(firsts))
	}
	for i, a := range firsts {
		for _, b := range firsts[i+1:] {
			if a.at.Equal(b.at) {
				t.Errorf("%s and %s first arrive together, at %s: they draw one stream of -rng-seed %d",
					a.name, b.name, a.at.Format(time.RFC3339Nano), cfg.rngSeed)
			}
		}
	}
	starts := map[int64]bool{}
	for _, at := range units {
		starts[at.UnixNano()] = true
	}
	shared := 0
	for _, at := range editors[0] {
		if starts[at.UnixNano()] {
			shared++
		}
	}
	if shared > 0 {
		t.Errorf("editor 0 types at %d of its %d instants when a unit session starts", shared, len(editors[0]))
	}
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	testwait.WithinPolling(t, 10*time.Second, 5*time.Millisecond, what, done)
}
