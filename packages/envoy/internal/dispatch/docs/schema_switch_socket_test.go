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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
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

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAStoreSchemaAboveTheBuildInstallsItsOwnVersionAndClosesTheDocumentSockets(t *testing.T) {
	ctx := context.Background()
	pmdoctest.UseBlockSchema(t, installedSchema(t))
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := createDocuments(t, database, 1)[0]
	built := pmdoc.BuiltSchemaVersion()

	if err := schemanodes.InstallFromStore(ctx, database.Pool); err != nil {
		t.Fatalf("install the store's schema at boot: %v", err)
	}
	if pmdoc.SchemaVersion() != built {
		t.Fatalf("after the boot's read the process serves version %d, want this build's %d", pmdoc.SchemaVersion(), built)
	}
	open := admitSocket(t, server.URL, artifactID, "a socket opened on the schema this build serves")

	wake := make(chan struct{}, 1)
	installing, stopInstalling := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		(&schemanodes.Installer{
			Store:    database.Pool,
			Wake:     wake,
			OnSwitch: func() { service.CloseDocumentSockets() },
		}).Run(installing)
	}()
	testcleanup.Add(t, func() {
		stopInstalling()
		<-stopped
	})

	moveStoreAboveTheBuild(t, database, built)
	wake <- struct{}{}

	requireClosedForTheSchema(t, open, "the socket opened before the store moved above this build")
	if pmdoc.SchemaVersion() != built {
		t.Errorf("with the store at version %d the installed schema is version %d, want this build's own %d", built+1, pmdoc.SchemaVersion(), built)
	}
	if !pmdoc.IsTypedBlock("claim") {
		t.Errorf("with the store at version %d the claim type, read from version 1, is not installed", built+1)
	}
	if pmdoc.IsTypedBlock("future") {
		t.Errorf("with the store at version %d the typed block future, which that version introduces, is installed by a build of version %d", built+1, built)
	}

	admitSocket(t, server.URL, artifactID, "a socket opened once the store is above this build")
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
