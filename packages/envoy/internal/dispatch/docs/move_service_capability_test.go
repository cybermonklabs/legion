package docs

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestMoveCapabilityFollowsAuthenticationOnItsOwnSocket(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "The survey notebook stays here.\n")
	settleCurrentGeneration(t, service, artifactID)
	server := httptest.NewServer(service)
	testcleanup.Add(t, server.Close)

	const (
		firstChallenge  = "a16f61a0-47df-43c8-ace6-27d3c0c759b1"
		secondChallenge = "b89f1269-737e-40f2-8b0d-ac6743421b0c"
		readerChallenge = "c277fa83-9b2d-441f-9772-abc74a9cec84"
	)
	version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	currentToken := strconv.Itoa(version)
	rows := []struct {
		name, challenge, token, scope, edit string
		wantStatus                          uint64
		conn                                *gws.Conn
	}{
		{name: "first writer with opt-in", challenge: firstChallenge, token: currentToken, scope: "read-write", edit: "The brass compass points north.", wantStatus: 1},
		{name: "second writer with opt-in", challenge: secondChallenge, token: currentToken, scope: "read-write", edit: "The blue lantern burned all night.", wantStatus: 1},
		{name: "read-only socket with opt-in", challenge: readerChallenge, token: strconv.Itoa(version + 1), scope: "readonly", edit: "The door remained shut.", wantStatus: 0},
		{name: "older writer without opt-in", token: currentToken, scope: "read-write", edit: "The tin cup stood on the shelf.", wantStatus: 1},
	}

	for i := range rows {
		row := &rows[i]
		query := page(version, creatable)
		if row.challenge != "" {
			query.Set("move_repair", row.challenge)
		}
		row.conn = mustDialPage(t, server.URL, artifactID, query)
	}
	for _, row := range rows {
		assertMoveCapabilityExchange(t, row.name+" before authentication", row.conn, artifactID, false, nil)
	}

	for _, row := range rows {
		want := []moveCapabilityAnswer{{tag: moveCapabilityAuthTag, code: 2, text: row.scope}}
		if row.challenge != "" && row.scope == "read-write" {
			want = append(want, moveCapabilityAnswer{tag: moveCapabilityStatelessTag, text: "dispatch-move/1:ready:" + row.challenge})
		}
		sendToken(t, row.conn, artifactID, row.token)
		assertMoveCapabilityExchange(t, row.name+" authenticating", row.conn, artifactID, false, want)
	}
	for _, row := range rows {
		assertMoveCapabilityExchange(t, row.name+" after the other sockets authenticated", row.conn, artifactID, false, nil)
	}

	for _, row := range rows {
		update := typedParagraph(t, row.edit)
		sendUpdate(t, row.conn, artifactID, update)
		assertMoveCapabilityExchange(t, row.name+" sending an ordinary Update", row.conn, artifactID, true,
			[]moveCapabilityAnswer{{tag: hocuspocusSyncStatus, code: row.wantStatus}})
		live := service.srv.GetDoc(artifactID)
		if live == nil {
			t.Fatal("the document is no longer live with its sockets open")
		}
		held, err := crdt.DocContainsUpdateV1(live, update)
		if err != nil || held != (row.wantStatus == 1) {
			t.Fatalf("%s: the live document contains the ordinary update = %t (error %v), want %t", row.name, held, err, row.wantStatus == 1)
		}
	}
	first, second := rows[0], rows[1]
	historyRequest := encoding.EncodeBytes(func(enc *encoding.Encoder) {
		enc.WriteVarString("dispatch-move/1:history")
	})
	writeHocuspocusFrame(t, first.conn, artifactID, moveCapabilityStatelessTag, historyRequest)
	sendToken(t, second.conn, artifactID, second.token)
	assertMoveCapabilityExchange(t, "the other writer reauthenticating", second.conn, artifactID, false, []moveCapabilityAnswer{
		{tag: moveCapabilityAuthTag, code: 2, text: "read-write"},
		{tag: moveCapabilityStatelessTag, text: "dispatch-move/1:ready:" + secondChallenge},
	})
	sendToken(t, first.conn, artifactID, first.token)
	assertMoveCapabilityExchange(t, "the writer that asked for its history", first.conn, artifactID, false, []moveCapabilityAnswer{
		{tag: moveCapabilityAuthTag, code: 2, text: "read-write"},
		{tag: moveCapabilityStatelessTag, text: "dispatch-move/1:history:" + firstChallenge},
	})
	for _, row := range rows {
		assertMoveCapabilityExchange(t, row.name+" after the ordinary updates", row.conn, artifactID, false, nil)
	}
}

func TestMoveHistoryReadChecksBothFences(t *testing.T) {
	t.Parallel()
	service, room := newTestService(t)
	ctx := t.Context()
	pool := service.store.Pool
	exec := func(query string) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, room); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into doc_room_state (artifact_id, generation, head, move_checkpoint, move_checkpoint_head,
		move_generation, move_deletes, move_correspondence)
		values ($1, 7, 3, '\x0000', 3, 7, 0,
			'{"characters":[{"source":{"start":{"client":42,"clock":9},"length":2},
			"destination":{"start":{"client":17,"clock":12},"length":2}}]}')
		on conflict (artifact_id) do update set generation = 7, head = 3,
			move_checkpoint = excluded.move_checkpoint, move_checkpoint_head = 3, move_generation = 7,
			move_deletes = 0, move_correspondence = excluded.move_correspondence`)

	for _, row := range []struct {
		name, update string
		generation   int64
		deletes      int64
		present      bool
	}{
		{name: "the archive belongs to the live document", generation: 7, present: true},
		{name: "history was replaced", update: `update doc_room_state set generation = 8 where artifact_id = $1`, generation: 8},
		{name: "the replacement has its own archive", update: `update doc_room_state set move_generation = 8 where artifact_id = $1`, generation: 8, present: true},
		{name: "the document was deleted and restored", update: `insert into artifact_deletions (artifact_id, delete_count)
			values ($1, 1)`, generation: 8, deletes: 1},
		{name: "the restored document has its own archive", update: `update doc_room_state set move_deletes = 1 where artifact_id = $1`, generation: 8, deletes: 1, present: true},
		{name: "the checkpoint is absent", update: `update doc_room_state set move_checkpoint_head = null where artifact_id = $1`, generation: 8, deletes: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.update != "" {
				exec(row.update)
			}
			history, err := readMoveMappings(ctx, pool, room)
			if err != nil {
				t.Fatal(err)
			}
			if history.Generation != row.generation || history.Deletes != row.deletes || history.Present != row.present {
				t.Fatalf("history generation, deletes, present = %d, %d, %t, want %d, %d, %t",
					history.Generation, history.Deletes, history.Present, row.generation, row.deletes, row.present)
			}
			needed, err := hasMoveArchive(ctx, pool, room)
			if err != nil || needed != row.present {
				t.Fatalf("peer read needs move projection = %t (%v), want %t", needed, err, row.present)
			}
			gate, err := readAppendGate(ctx, pool, room, nil)
			if err != nil || gate.moveArchive != row.present {
				t.Fatalf("append gate needs move projection = %t (%v), want %t", gate.moveArchive, err, row.present)
			}
			var want []moveCharacterLink
			if row.present {
				want = []moveCharacterLink{{
					Source:      moveTextRun{Start: moveItemID{Client: 42, Clock: 9}, Length: 2},
					Destination: moveTextRun{Start: moveItemID{Client: 17, Clock: 12}, Length: 2},
				}}
			}
			if !slices.Equal(history.Correspondence.Characters, want) {
				t.Fatalf("history character ranges = %+v, want %+v", history.Correspondence.Characters, want)
			}
		})
	}
}

const (
	moveCapabilityAuthTag      = 2
	moveCapabilityStatelessTag = 5
)

type moveCapabilityAnswer struct {
	tag, code uint64
	text      string
}

func assertMoveCapabilityExchange(t *testing.T, what string, conn *gws.Conn, room string, waitForReceipt bool, want []moveCapabilityAnswer) {
	t.Helper()
	if err := conn.SetReadDeadline(rowDeadline(t)); err != nil {
		t.Fatalf("%s: set the socket read deadline: %v", what, err)
	}
	var answers []moveCapabilityAnswer
	if !waitForReceipt {
		writeHocuspocusFrame(t, conn, room, hocuspocusPing, nil)
	}
	for {
		kind, frame, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("%s: read the socket after %v: %v", what, answers, err)
		}
		name, tag, read, ok := documentMessageKind(frame)
		if kind != gws.BinaryMessage || !ok || name != room {
			t.Fatalf("%s: received WebSocket kind %d with document name %q, want a binary message for %q", what, kind, name, room)
		}
		body := encoding.NewDecoder(frame[read:])
		answer := moveCapabilityAnswer{tag: tag}
		switch tag {
		case moveCapabilityAuthTag:
			answer.code, err = body.ReadVarUint()
			if err == nil {
				answer.text, err = body.ReadVarString()
			}
		case moveCapabilityStatelessTag:
			answer.text, err = body.ReadVarString()
			if raw, ok := strings.CutPrefix(answer.text, "dispatch-move/1:history:"); ok {
				challenge, payload, found := strings.Cut(raw, ":")
				var history struct {
					Generation                          string
					Deletes                             *int64
					Characters, Elements, Slots, Closed []json.RawMessage
				}
				if !found || json.Unmarshal([]byte(payload), &history) != nil ||
					history.Generation != "0" || history.Deletes == nil || *history.Deletes != 0 ||
					len(history.Characters)+len(history.Elements)+len(history.Slots)+len(history.Closed) != 0 {
					t.Fatalf("%s: history for an ordinary new document is %q, want generation zero without moves", what, payload)
				}
				answer.text = "dispatch-move/1:history:" + challenge
			}
		case hocuspocusSyncStatus:
			answer.code, err = body.ReadVarUint()
		case hocuspocusPong:
			if waitForReceipt || body.Remaining() != 0 || !slices.Equal(answers, want) {
				t.Fatalf("%s: got replies %+v before Pong, want %+v", what, answers, want)
			}
			return
		default:
			continue
		}
		if err != nil || body.Remaining() != 0 {
			t.Fatalf("%s: malformed reply %+v with %d bytes left: %v", what, answer, body.Remaining(), err)
		}
		answers = append(answers, answer)
		if tag == hocuspocusSyncStatus && waitForReceipt {
			waitForReceipt = false
			writeHocuspocusFrame(t, conn, room, hocuspocusPing, nil)
		}
	}
}
