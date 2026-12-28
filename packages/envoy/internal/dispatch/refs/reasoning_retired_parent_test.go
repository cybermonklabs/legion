package refs

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A lens on a retired document that no version records is named under no pinned version
// (pinnedParentSQL), so its parent is resolved by the document's address, which answers the
// document's issue (loadArtifactNodes): the lens's parent is that issue, read one batch at a time
// and one statement at a time alike.
func TestALensOnARetiredDocumentStandsUnderItsIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	refKey, lens := seedRetiredDocumentParent(t, database)

	want := &model.NodeParent{Kind: "issue", ID: "OPS-1", Ref: "dispatch://OPS-1"}
	for _, read := range []struct {
		name string
		q    store.Queryer
	}{
		{"one batch at a time", database.Pool},
		{"one statement at a time", struct{ store.Queryer }{database.Pool}},
	} {
		t.Run(read.name, func(t *testing.T) {
			nodes, err := resolveNodes(ctx, read.q, model.ServerReader, false, allScopes, []edgeRow{{otherKind: graphstore.KindLens, otherID: lens}})
			if err != nil {
				t.Fatalf("resolve the lens: %v", err)
			}
			node, found := nodes[[2]string{graphstore.KindLens, lens}]
			if !found {
				t.Fatalf("the lens %s resolved to nothing", lens)
			}
			if !reflect.DeepEqual(node.Parent, want) {
				t.Errorf("the lens on the retired document %s has the parent %#v, want its issue %#v", refKey, node.Parent, want)
			}
		})
	}
}

func seedRetiredDocumentParent(t *testing.T, database *store.Store) (refKey, lens string) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fixture: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	createReferenceProject(t, tx, "OPS")
	createReferenceIssue(t, tx, "OPS-1", "OPS")
	var document string
	if err := tx.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('OPS-1', 'OPS', 'retired-md', 'retired-md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text, ref_key`).Scan(&document, &refKey); err != nil {
		t.Fatalf("create the document: %v", err)
	}
	execFixture(t, tx, "retire the document", `insert into artifact_retirements (artifact_id) values ($1::uuid)`, document)
	lens = "00000000-0000-4000-8000-0000000003b1"
	writer, at := model.Actor{Kind: "user", ID: "alice"}, time.Now().UTC()
	if err := graphstore.Write(ctx, tx, []graphstore.Node{{
		Kind: graphstore.KindLens, ID: lens, Supertag: graphstore.KindLens, Visibility: graphstore.VisibilityProject,
		State: graphstore.StateLive, Project: "OPS", MadeAt: at, MadeBy: writer, SourceEvent: graphstore.NoEvent,
	}}, []graphstore.Tuple{{
		FromKind: graphstore.KindLens, FromID: lens, Kind: graphstore.TuplePartOf, ToKind: graphstore.KindArtifact, ToID: refKey,
		At: at, Who: writer, SourceEvent: graphstore.NoEvent, Asserted: true,
	}}); err != nil {
		t.Fatalf("write the lens on %s: %v", refKey, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the fixture: %v", err)
	}
	return refKey, lens
}
