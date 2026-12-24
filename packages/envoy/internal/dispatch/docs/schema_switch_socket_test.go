package docs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func moveStoreAboveTheBuild(t *testing.T, database *store.Store, built int) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the type migration: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	const writer = `{"kind": "system", "id": "docs-schema-switch-test"}`
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values
			('supertag', 'future', 'supertag', 'project', 'live',
				jsonb_build_object('block_type', true, 'content', 'paragraph+', 'render', 'host',
					'version', $2::int, 'position', 98, 'since', $2::int, 'creatable_since', $2::int),
				now(), $1::jsonb, 0),
			('supertag', 'claim', 'supertag', 'project', 'live',
				jsonb_build_object('block_type', true, 'content', 'paragraph+', 'render', 'host',
					'version', $2::int, 'position', 99),
				now(), $1::jsonb, 0)`, []any{writer, built + 1}},
		{`update graph_nodes set attributes = jsonb_set(attributes, '{version}', to_jsonb($1::int))
		where kind = $2 and coalesce((attributes->>'block_type')::boolean, false)`, []any{built + 1, schemanodes.KindSupertag}},
	} {
		if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("write the type migration: %v", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the type migration: %v", err)
	}
}

func requireClosedForTheSchema(t *testing.T, connection *gws.Conn, what string) {
	t.Helper()
	_ = connection.SetReadDeadline(time.Now().Add(roomWait(t)))
	for {
		_, message, err := connection.ReadMessage()
		if err == nil {
			continue
		}
		var closed *gws.CloseError
		if !errors.As(err, &closed) || closed.Code != documentSchemaCloseCode {
			t.Fatalf("%s ended with %v (last frame %q), want the close %d the browser reads as a schema switch", what, err, message, documentSchemaCloseCode)
		}
		return
	}
}

func TestASchemaSwitchBetweenASocketsAdmissionAndItsHoldClosesTheSocket(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := createDocuments(t, database, 1)[0]
	var switched atomic.Bool
	service.afterSocketAdmitted = func(string) {
		if switched.CompareAndSwap(false, true) {
			if closed := service.CloseDocumentSockets(); closed != 0 {
				t.Errorf("the switch in the gap closed %d sockets, want none: the socket under test is not held yet", closed)
			}
		}
	}

	overtaken, response, err := documentDialer(t).Dial(socketURL(server.URL, artifactID), http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		t.Fatalf("open the socket a switch overtakes: %s, %v; want an upgrade the server closes", status, err)
	}
	testcleanup.Add(t, func() { _ = overtaken.Close() })
	requireClosedForTheSchema(t, overtaken, "the socket whose admission a switch overtook")
	if !switched.Load() {
		t.Fatalf("the switch never ran in the gap: the hook was not reached")
	}

	admitSocket(t, server.URL, artifactID, "a socket opened after the switch")
}

func installedSchema(t *testing.T) pmdoc.BlockSchema {
	t.Helper()
	var value pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &value); err != nil {
		t.Fatalf("decode the installed schema: %v", err)
	}
	return value
}
