package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A direct Send's request key is stored in message_send_request_keys, given back to its author
// alone on the agent conversation reads, v1 and v2, and read in the as-of history through the
// shadowed messages joined to that table. That holds on a new database, and on one that a release
// holding #7080's text of 20261204090404 left (storetest.OpenAtSendRequestKeyColumn), where the
// key that release stored in the column of messages is kept: the next release's migrations carry
// it into the table (20261206082611), and leave the row it was stored on as it was.
func TestTheSendRequestKeyIsKeptOnANewDatabaseAndOnOneThatRanTheColumn(t *testing.T) {
	t.Parallel()
	t.Run("on a new database", func(t *testing.T) {
		t.Parallel()
		requireSendRequestKeysKept(t, storetest.Open(t), nil)
	})
	t.Run("on a database that ran the column", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.OpenAtSendRequestKeyColumn(t)
		const stored = "press-before"
		before := sendStoredInTheColumn(t, database, stored)
		rowBefore := messageRowAsStored(t, database, before)
		if err := database.Migrate(ctx); err != nil {
			t.Fatalf("migrate the database as the next release's boot does: %v", err)
		}
		if rowAfter := messageRowAsStored(t, database, before); rowAfter != rowBefore {
			t.Fatalf("the migrations changed the row of the send stored before them: %s, want it as it was: %s", rowAfter, rowBefore)
		}
		var column *string
		if err := database.Pool.QueryRow(ctx, `select to_jsonb(m)->>'send_request_key' from messages m where m.id = $1`, before).Scan(&column); err != nil {
			t.Fatalf("read the old column of the send stored before the migrations: %v", err)
		}
		if column == nil || *column != stored {
			t.Fatalf("the old column of the send stored before the migrations holds %v, want %q", column, stored)
		}
		requireSendRequestKeysKept(t, database, map[string]string{before: stored})
	})
}

// sendStoredInTheColumn writes alice's direct Send to s1 under key as a release holding #7080's
// text of 20261204090404 stored it: the messages row through the insert of that release's
// createStoredMessage (main at 4cf2bd80), with no issue and the key in send_request_key. It
// answers the message's id.
func sendStoredInTheColumn(t *testing.T, database *store.Store, key string) string {
	t.Helper()
	ctx := context.Background()
	author, err := json.Marshal(model.Actor{Kind: "user", ID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	var createdAt time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&createdAt); err != nil {
		t.Fatalf("read the database's now: %v", err)
	}
	id, target := uuid.NewString(), "session:s1"
	var issueKey, inReplyTo, repliesToBlock, quote *string
	var occurrence *int
	if _, err := database.Pool.Exec(ctx, `
		insert into messages (id, issue_key, author, body, target, in_reply_to, replies_to_block, replies_to_quote, replies_to_occurrence, created_at, send_request_key)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
	`, id, issueKey, author, "Sent before the upgrade.", &target, inReplyTo, repliesToBlock, quote, occurrence, createdAt, &key); err != nil {
		t.Fatalf("store the send as the release holding the column did: %v", err)
	}
	return id
}

// messageRowAsStored is the row version and every column of the message id, as text.
func messageRowAsStored(t *testing.T, database *store.Store, id string) string {
	t.Helper()
	var version, row string
	if err := database.Pool.QueryRow(context.Background(),
		`select m.xmin::text, to_jsonb(m)::text from messages m where m.id = $1`, id).Scan(&version, &row); err != nil {
		t.Fatalf("read the message %s: %v", id, err)
	}
	return version + " " + row
}

// requireSendRequestKeysKept starts the server on database, makes alice's direct Send to s1 under
// the key press-1, and fails t unless that message and each message of stored, a message id to the
// key a send stored before, give back their key: each is in message_send_request_keys, alice's
// v1 and v2 agent conversation reads give it as send_request_key and bob's give none, and the read
// of the message at a cut of now, the messages shadow joined to the key table, gives it.
func requireSendRequestKeysKept(t *testing.T, database *store.Store, stored map[string]string) {
	t.Helper()
	ctx := context.Background()
	listener, _ := newBroadcastListener(t, agentSessions)
	handler, _, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL, store: database})
	sent := postAgentMessageKeyed(t, handler, "s1", map[string]any{"body": "Where is the dashboard?", "delivery": "aside"}, "alice", "press-1")
	if sent.Code != http.StatusCreated {
		t.Fatalf("alice's keyed send: status=%d body=%s", sent.Code, sent.Body.String())
	}
	want := map[string]string{decodeBody[model.Message](t, sent).ID: "press-1"}
	maps.Copy(want, stored)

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
		}
		if !maps.Equal(v1, wants) {
			t.Errorf("%s's v1 read gives the messages %v, want %v", login, v1, wants)
		}
		v2 := map[string]string{}
		for _, item := range decodeBody[page[agentMessageV2]](t, conversations("/api/v2/agents/s1/messages", login)).Items {
			v2[item.ID] = gives(item.SendRequestKey)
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
