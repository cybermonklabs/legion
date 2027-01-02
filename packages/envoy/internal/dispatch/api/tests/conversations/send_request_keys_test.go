//go:build testhooks

package conversations_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiconversations "github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheSendRequestKeyIsKeptOnANewDatabaseAndOnOneThatRanTheColumn(t *testing.T) {
	t.Parallel()
	requireSendRequestKeysKept(t, storetest.Open(t))
}

func requireSendRequestKeysKept(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	listener := envoytest.New(t, apitest.AgentSessions...)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Store: database})
	sent := apitest.PostAgentMessageKeyed(t, handler, "s1", map[string]any{"body": "Where is the dashboard?", "delivery": "aside"}, "alice", "press-1")
	if sent.Code != http.StatusCreated {
		t.Fatalf("alice's keyed send: status=%d body=%s", sent.Code, sent.Body.String())
	}
	root := apitest.DecodeBody[model.Message](t, sent).ID
	replied := apitest.PostAgentMessageKeyed(t, handler, "s1", map[string]any{
		"body": "And the logs?", "delivery": "aside", "in_reply_to": root,
	}, "alice", "press-reply")
	if replied.Code != http.StatusCreated {
		t.Fatalf("alice's keyed reply: status=%d body=%s", replied.Code, replied.Body.String())
	}
	want := map[string]string{root: "press-1", apitest.DecodeBody[model.Message](t, replied).ID: "press-reply"}

	if inTable := sendRequestKeysIn(t, database, "comment_send_request_keys", "comment_id"); !maps.Equal(inTable, want) {
		t.Fatalf("comment_send_request_keys holds %v, want %v", inTable, want)
	}
	if inTable := sendRequestKeysIn(t, database, "message_send_request_keys", "message_id"); len(inTable) != 0 {
		t.Fatalf("message_send_request_keys holds %v, want no message-side keys for new posts", inTable)
	}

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
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s's read of %s: status=%d body=%s", login, path, response.Code, response.Body.String())
		}
		return response
	}
	for login, wants := range map[string]map[string]string{"alice": aliceWants, "bob": bobWants} {
		v1 := map[string]string{}
		for _, read := range apitest.DecodeBody[[]apiconversations.AgentConversationReadForTest](t, conversations("/api/v1/agents/s1/messages", login)) {
			v1[read.Message.ID] = gives(read.Message.SendRequestKey)
			for _, reply := range read.Replies {
				v1[reply.ID] = gives(reply.SendRequestKey)
			}
		}
		if !maps.Equal(v1, wants) {
			t.Errorf("%s's v1 read gives the messages %v, want %v", login, v1, wants)
		}
		v2 := map[string]string{}
		for _, item := range apitest.DecodeBody[core.PageForTest[apiconversations.AgentMessageV2ForTest]](t, conversations("/api/v2/agents/s1/messages", login)).Items {
			v2[item.ID] = gives(item.SendRequestKey)
			for _, reply := range item.Replies {
				v2[reply.ID] = gives(reply.SendRequestKey)
			}
		}
		if !maps.Equal(v2, wants) {
			t.Errorf("%s's v2 read gives the messages %v, want %v", login, v2, wants)
		}
	}

	atNow := asof.WithCut(ctx, apitest.DatabaseCut(t, database))
	for id, key := range want {
		var atCut string
		if err := database.Pool.QueryRow(atNow, `
			select k.send_request_key from comments c join comment_send_request_keys k on k.comment_id = c.id where c.id = $1
		`, id).Scan(&atCut); err != nil {
			t.Fatalf("read the key of message %s at a cut of now: %v", id, err)
		}
		if atCut != key {
			t.Errorf("the key of message %s at a cut of now is %q, want %q", id, atCut, key)
		}
	}
}

func sendRequestKeysIn(t *testing.T, database *store.Store, table, column string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select `+column+`::text, send_request_key from `+table)
	if err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var pair [2]string
		err := row.Scan(&pair[0], &pair[1])
		return pair, err
	})
	if err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	inTable := make(map[string]string, len(keys))
	for _, pair := range keys {
		inTable[pair[0]] = pair[1]
	}
	return inTable
}
