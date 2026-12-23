package api

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A direct Send's request key, of a root or of a reply, is stored in message_send_request_keys,
// given back to its author alone on the agent conversation reads, v1 and v2, and read in the as-of
// history through the shadowed messages joined to that table.
func TestTheSendRequestKeyIsKeptOnANewDatabaseAndOnOneThatRanTheColumn(t *testing.T) {
	t.Parallel()
	requireSendRequestKeysKept(t, storetest.Open(t))
}

// requireSendRequestKeysKept starts the server on database, makes alice's direct Send to s1 under
// the key press-1 and her reply to it under the key press-reply, and fails t unless those two
// messages give back their key: each is in message_send_request_keys, alice's v1 and v2 agent
// conversation reads give it as send_request_key, on a root or on a reply, and bob's give none,
// and the read of the message at a cut of now, the messages shadow joined to the key table, gives
// it.
func requireSendRequestKeysKept(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	listener, _ := newBroadcastListener(t, agentSessions)
	handler, _, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL, store: database})
	sent := postAgentMessageKeyed(t, handler, "s1", map[string]any{"body": "Where is the dashboard?", "delivery": "aside"}, "alice", "press-1")
	if sent.Code != http.StatusCreated {
		t.Fatalf("alice's keyed send: status=%d body=%s", sent.Code, sent.Body.String())
	}
	root := decodeBody[model.Message](t, sent).ID
	replied := postAgentMessageKeyed(t, handler, "s1", map[string]any{
		"body": "And the logs?", "delivery": "aside", "in_reply_to": root,
	}, "alice", "press-reply")
	if replied.Code != http.StatusCreated {
		t.Fatalf("alice's keyed reply: status=%d body=%s", replied.Code, replied.Body.String())
	}
	want := map[string]string{root: "press-1", decodeBody[model.Message](t, replied).ID: "press-reply"}

	rows, err := database.Pool.Query(ctx, `select message_id::text, send_request_key from message_send_request_keys`)
	if err != nil {
		t.Fatalf("read message_send_request_keys: %v", err)
	}
	inTable := map[string]string{}
	for rows.Next() {
		var id, key string
		if err := rows.Scan(&id, &key); err != nil {
			t.Fatalf("read a row of message_send_request_keys: %v", err)
		}
		inTable[id] = key
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read message_send_request_keys: %v", err)
	}
	if !maps.Equal(inTable, want) {
		t.Fatalf("message_send_request_keys holds %v, want %v", inTable, want)
	}

	// gives is the key a read gives a message: the key quoted, or "no key".
	gives := func(key *string) string {
		if key == nil {
			return "no key"
		}
		return strconv.Quote(*key)
	}
	aliceWants, bobWants := map[string]string{}, map[string]string{}
	for id, key := range want {
		aliceWants[id], bobWants[id] = gives(&key), "no key"
	}
	conversations := func(path, login string) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s's read of %s: status=%d body=%s", login, path, response.Code, response.Body.String())
		}
		return response
	}
	for login, wants := range map[string]map[string]string{"alice": aliceWants, "bob": bobWants} {
		v1 := map[string]string{}
		for _, read := range decodeBody[[]agentConversationRead](t, conversations("/api/v1/agents/s1/messages", login)) {
			v1[read.Message.ID] = gives(read.Message.SendRequestKey)
			for _, reply := range read.Replies {
				v1[reply.ID] = gives(reply.SendRequestKey)
			}
		}
		if !maps.Equal(v1, wants) {
			t.Errorf("%s's v1 read gives the messages %v, want %v", login, v1, wants)
		}
		v2 := map[string]string{}
		for _, item := range decodeBody[page[agentMessageV2]](t, conversations("/api/v2/agents/s1/messages", login)).Items {
			v2[item.ID] = gives(item.SendRequestKey)
			for _, reply := range item.Replies {
				v2[reply.ID] = gives(reply.SendRequestKey)
			}
		}
		if !maps.Equal(v2, wants) {
			t.Errorf("%s's v2 read gives the messages %v, want %v", login, v2, wants)
		}
	}

	atNow := asof.WithCut(ctx, databaseCut(t, database))
	for id, key := range want {
		var atCut string
		if err := database.Pool.QueryRow(atNow, `
			select k.send_request_key from messages m join message_send_request_keys k on k.message_id = m.id where m.id = $1
		`, id).Scan(&atCut); err != nil {
			t.Fatalf("read the key of message %s at a cut of now: %v", id, err)
		}
		if atCut != key {
			t.Errorf("the key of message %s at a cut of now is %q, want %q", id, atCut, key)
		}
	}
}
