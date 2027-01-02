package main

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/testwait"
)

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
		&editorDoc{artifactID: "doc", anyParagraph: true, awarenessEvery: 100 * time.Millisecond}, stats)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.close()
	peer := testwait.Receive(t, "the editor's websocket", accepted)
	defer peer.Close()
	_ = peer.SetReadDeadline(time.Now().Add(25 * time.Second))
	next := func() (uint64, *encoding.Decoder) {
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
		kind, err := decoder.ReadVarUint()
		if err != nil {
			t.Fatal(err)
		}
		return kind, decoder
	}
	read := func(want uint64) *encoding.Decoder {
		t.Helper()
		kind, decoder := next()
		if kind != want {
			t.Fatalf("frame kind %d, want %d", kind, want)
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
	wantClock := uint64(0)
	awareness := func(decoder *encoding.Decoder) uint64 {
		t.Helper()
		wantClock++
		payload, err := decoder.ReadVarBytes()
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
			clock != wantClock || state.User.Name == "" {
			t.Fatalf("awareness count %d client %d clock %d state %s, errors %v; want clock %d",
				count, client, clock, raw, errors.Join(e1, e2, e3, e4, e5), wantClock)
		}
		frame := encoding.EncodeBytes(func(e *encoding.Encoder) {
			e.WriteVarString("doc")
			e.WriteVarUint(hocuspocusAwareness)
			e.WriteVarBytes(payload)
		})
		if err := peer.WriteMessage(gws.BinaryMessage, frame); err != nil {
			t.Fatal(err)
		}
		return state.Cursor.Edit
	}
	if edit := awareness(read(hocuspocusAwareness)); edit != 0 {
		t.Fatalf("the first cursor names edit %d, want none", edit)
	}
	testwait.Eventually(t, "the editor to finish sync", conn.synced.Load)
	if err := conn.send(rand.New(rand.NewPCG(1, 2)), " edit", 0, true, nil); err != nil {
		t.Fatal(err)
	}
	synced, edits := false, uint64(0)
	for edits == 0 {
		kind, decoder := next()
		switch kind {
		case hocuspocusSync:
			synced = true
		case hocuspocusAwareness:
			edits = awareness(decoder)
		default:
			t.Fatalf("frame kind %d after an edit", kind)
		}
	}
	if edit := awareness(read(hocuspocusAwareness)); !synced || edits != 1 || edit != 1 {
		t.Fatalf("the cursor after an edit names edit %d and its renewal %d, want 1 and 1 after the edit's own frame (seen: %t)", edits, edit, synced)
	}
	testwait.Eventually(t, "each cursor message to be counted as sent and received", func() bool {
		stats.mu.Lock()
		defer stats.mu.Unlock()
		return uint64(stats.awarenessSent) >= wantClock && uint64(stats.awarenessReceived) >= wantClock
	})
	bad := encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarString("doc")
		e.WriteVarUint(hocuspocusSyncStatus)
	})
	if err := conn.handle(bad, time.Now()); err == nil {
		t.Fatal("a truncated acknowledgement was accepted")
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
	t.Parallel()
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
