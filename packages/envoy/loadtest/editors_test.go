package main

import (
	"encoding/json"
	"errors"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
