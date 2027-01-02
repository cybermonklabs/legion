package docs

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestMoveSocketRenegotiatesWhenEarlierProcessesComeAndGo(t *testing.T) {
	t.Parallel()
	service, room := newTestService(t)
	server := httptest.NewServer(service)
	testcleanup.Add(t, server.Close)
	ctx := t.Context()
	pool := service.store.Pool
	version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()
	registration, err := processes.Register(ctx, pool, processes.Instance{
		SigningKeys: []string{"fingerprint"}, SchemaVersion: version, SchemaCreatable: creatable,
	}, nil)
	if err != nil {
		t.Fatalf("register the current process: %v", err)
	}
	testcleanup.Add(t, func() {
		if err := registration.Deregister(context.WithoutCancel(ctx)); err != nil {
			t.Errorf("deregister the current process: %v", err)
		}
	})
	insertEarlier := func() string {
		t.Helper()
		var id string
		if err := pool.QueryRow(ctx, `
			insert into server_processes (instance, signing_keys, schema_version, schema_creatable, owner_lock_protocol)
			values (gen_random_uuid(), '{fingerprint}', $1, $2, $3)
			returning instance::text`, version, creatable, store.OwnerLockProtocol).Scan(&id); err != nil {
			t.Fatalf("register an earlier process with the same document schema: %v", err)
		}
		return id
	}
	recheck := func() {
		t.Helper()
		if err := service.recheckSchemaAdmissions(ctx); err != nil {
			t.Fatalf("re-check the document sockets: %v", err)
		}
	}

	const challenge = "4f0e3a0d-2223-43f5-b2ad-f40e6042b29c"
	query := page(version, creatable)
	query.Set("move_repair", challenge)
	token := query.Get("schema_version")
	writable := moveCapabilityAnswer{tag: moveCapabilityAuthTag, code: 2, text: "read-write"}
	ready := moveCapabilityAnswer{tag: moveCapabilityStatelessTag, text: "dispatch-move/1:ready:" + challenge}
	receipt := []moveCapabilityAnswer{{tag: hocuspocusSyncStatus, code: 1}}

	earlier := insertEarlier()
	fixed := mustDialPage(t, server.URL, room, query)
	sendToken(t, fixed, room, token)
	assertMoveCapabilityExchange(t, "fixed writable socket with a live earlier process", fixed, room, false, []moveCapabilityAnswer{writable})
	invalidRecord := encoding.EncodeBytes(func(enc *encoding.Encoder) {
		enc.WriteVarString("dispatch-move/1:{")
	})
	writeHocuspocusFrame(t, fixed, room, moveCapabilityStatelessTag, invalidRecord)
	sendUpdate(t, fixed, room, typedParagraph(t, "The fixed editor can still type."))
	assertMoveCapabilityExchange(t, "fixed editor typing after an uncollected move frame", fixed, room, true, receipt)

	oldEditor := mustDialPage(t, server.URL, room, page(version, creatable))
	sendToken(t, oldEditor, room, token)
	assertMoveCapabilityExchange(t, "old editor authenticating", oldEditor, room, false, []moveCapabilityAnswer{writable})

	if _, err := pool.Exec(ctx, `delete from server_processes where instance = $1`, earlier); err != nil {
		t.Fatalf("remove the earlier process from the registry: %v", err)
	}
	recheck()
	requireRevokedClose(t, fixed, "the fixed editor once the fleet can archive moves")
	fixed = mustDialPage(t, server.URL, room, query)
	sendToken(t, fixed, room, token)
	assertMoveCapabilityExchange(t, "fixed editor reconnecting after the earlier process leaves", fixed, room, false, []moveCapabilityAnswer{writable, ready})

	earlier = insertEarlier()
	recheck()
	requireRevokedClose(t, fixed, "the fixed editor once an earlier process returns")
	fixed = mustDialPage(t, server.URL, room, query)
	sendToken(t, fixed, room, token)
	assertMoveCapabilityExchange(t, "fixed editor reconnecting after an earlier process returns", fixed, room, false, []moveCapabilityAnswer{writable})

	sendUpdate(t, oldEditor, room, typedParagraph(t, "The old editor stays connected and can type."))
	assertMoveCapabilityExchange(t, "old editor typing after both fleet changes", oldEditor, room, true, receipt)

	if _, err := pool.Exec(ctx, `update server_processes set heartbeat_at = now() - interval '1 hour' where instance = $1`, earlier); err != nil {
		t.Fatalf("expire the earlier process's heartbeat: %v", err)
	}
	recheck()
	requireRevokedClose(t, fixed, "the fixed editor once the earlier process's heartbeat expires")
	fixed = mustDialPage(t, server.URL, room, query)
	sendToken(t, fixed, room, token)
	assertMoveCapabilityExchange(t, "fixed editor reconnecting after the earlier heartbeat expires", fixed, room, false, []moveCapabilityAnswer{writable, ready})

	insertEarlier()
	sendToken(t, fixed, room, token)
	requireRevokedClose(t, fixed, "the ready editor asking again after an earlier process returns")
}
