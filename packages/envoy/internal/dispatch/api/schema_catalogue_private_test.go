package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheBlockSchemaRouteAnswersEveryCallerTheCatalogueOfNoProject is the block schema route's
// row of plan rd-merge condition 8 (R5, dispatch://INFRA-6168/comment/f3615f5b-160d-4268-a89e-b7e55a75e619):
// GET /api/v1/schema/blocks reads the store's types and the lens catalogue on the system store,
// and the catalogue reads only nodes of no project (refs.LensCatalogue).
//
// While every project is public, a caller with no credential reads the route's answer. Then PRIV
// turns private, owned by alice, so bob, a full member, does not see it; and, written as the owner
// on the system store, a lens kind of PRIV, a constraint of PRIV, a constrained_by tuple from that
// kind to that constraint and a second from the seeded pre-mortem to it. The answer to a caller
// with no credential and the answer to bob each equal, byte for byte, the answer read while every
// project was public: neither lists the lens kind of PRIV, and neither names the constraint of
// PRIV as a source of any kind, pre-mortem's own included.
//
// It fails with a read that drops `project_key is null` from refs/catalogue_nodes.go
// (/legion/scratch/tmp/infra6168-proof-resume/red-catalogue-filter.patch): both answers then list
// the lens kind of PRIV with its source, and pre-mortem with the constraint of PRIV beside its own.
func TestTheBlockSchemaRouteAnswersEveryCallerTheCatalogueOfNoProject(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	const plantedKind, plantedConstraint = "planted-in-priv", "0d5e1c0a-0000-4000-8000-0000000000c1"
	seedExec(t, database, "alice, bob and the project PRIV", `
		insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full') on conflict do nothing;
		insert into projects (key, name, default_assignee, visibility) values ('PRIV', 'Private', 'alice', 'public')`)
	answer := func(login string) []byte {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, newDispatchRequest(t, http.MethodGet, "/api/v1/schema/blocks", nil, login))
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/schema/blocks as %q: status=%d body=%s", login, response.Code, response.Body.String())
		}
		return response.Body.Bytes()
	}
	public := answer("")

	by := model.Actor{Kind: "user", ID: "alice"}
	if err := access.WriteWithBucket(ctx, database.Pool.Begin, access.NoBucket(), func(tx pgx.Tx, bucket *access.BucketWrite) error {
		if _, _, err := access.SetOwner(ctx, tx, bucket, deps.Events, "PRIV", "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, bucket, deps.Events, "PRIV", model.ProjectPrivate, by)
		return err
	}); err != nil {
		t.Fatalf("make PRIV private, owned by alice: %v", err)
	}
	seedExec(t, database, "a lens kind and a constraint of PRIV, tied", `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key) values
			('lens_kind', '`+plantedKind+`', 'lens_kind', 'project', 'live', '{"words": "A kind of PRIV."}', now(), '{"kind": "system", "id": "test"}', 0, 'PRIV'),
			('constraint', '`+plantedConstraint+`', 'constraint', 'project', 'live', '{"standard": "A standard of PRIV.", "reference": "PRIV"}', now(), '{"kind": "system", "id": "test"}', 0, 'PRIV');
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			('lens_kind', '`+plantedKind+`', 'constrained_by', 'constraint', '`+plantedConstraint+`', now(), '{"kind": "system", "id": "test"}', 0, true),
			('lens_kind', 'pre-mortem', 'constrained_by', 'constraint', '`+plantedConstraint+`', now(), '{"kind": "system", "id": "test"}', 0, true)`)

	for _, caller := range []struct{ name, login string }{
		{"a caller with no credential", ""},
		{"bob, who does not see PRIV", "bob"},
	} {
		read := answer(caller.login)
		if !bytes.Equal(read, public) {
			t.Errorf("%s reads a block schema of %d bytes that differs from the %d bytes read while every project was public", caller.name, len(read), len(public))
		}
		var decoded blockSchemaRead
		if err := json.Unmarshal(read, &decoded); err != nil {
			t.Fatalf("decode the block schema %s reads: %v", caller.name, err)
		}
		for _, kind := range decoded.LensKinds {
			if kind.ID == plantedKind {
				t.Errorf("%s reads the lens kind %s of PRIV", caller.name, plantedKind)
			}
			for _, source := range kind.Sources {
				if source.ID == plantedConstraint {
					t.Errorf("%s reads the constraint %s of PRIV as a source of the lens kind %s", caller.name, plantedConstraint, kind.ID)
				}
			}
		}
	}
}
