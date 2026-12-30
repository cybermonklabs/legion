package docs

import (
	"context"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestVersionStateKeepsLatestVersionAndMeasuredIdentity(t *testing.T) {
	t.Parallel()
	service, id := newTestService(t)
	seedServiceText(t, service, id, "First.\n\nSecond.\n")
	doc := documentOf(t, "First.\n\nSecond.\n")
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatal(err)
	}
	markdown, layout, _ := totalsContextReference(t, tree)
	state := versionStateInViewOfTest(doc)
	row := versionStateRowOf(markdown, layout, state)
	if row == nil {
		t.Fatal("the rendered source produced no state row")
	}
	tx, err := service.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := storeVersionRows(t.Context(), tx, id, 2, nil, row); err != nil {
		t.Fatal(err)
	}
	if err := storeVersionRows(t.Context(), tx, id, 1, nil, row); err != nil {
		t.Fatal(err)
	}
	var number int
	var digest, sum string
	if err := tx.QueryRow(t.Context(), `select version,schema_digest,markdown_sha256 from document_version_states where artifact_id=$1`, id).Scan(&number, &digest, &sum); err != nil {
		t.Fatal(err)
	}
	if number != 2 || digest != layout.Schema().Digest() || sum != markdownSum(markdown) {
		t.Fatalf("stored state version=%d schema=%s sum=%s", number, digest, sum)
	}
	if versionStateRowOf(markdown+"wrong", layout, state) != nil {
		t.Fatal("state accepted another rendering's boundaries")
	}
}

func versionStateInViewOfTest(doc *crdt.Doc) *versionState {
	var state *versionState
	doc.View(func(view *crdt.ApplyView) { state = versionStateInView(view) })
	return state
}

func TestVersionStateDeltaNamesChangedAndRemovedBlocks(t *testing.T) {
	t.Parallel()
	doc := documentOf(t, "First.\n\nSecond.\n\nThird.\n")
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	row := versionStateRowOf(markdown, layout, versionStateOf(doc))
	stored := storedVersionState{stateVector: row.state.stateVector, deleteSet: row.state.deleteSet, ends: row.ends, spreads: row.spreads, flags: row.flags}
	tree.Children[0].Children[0].Text = "Changed."
	tree.Children = tree.Children[:2]
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, txn.GetXmlFragment(fragmentName), tree) }); err != nil {
		t.Fatal(err)
	}
	change, ok := changeSinceVersion(doc, &stored)
	if !ok || change.versionBlocks != 3 || change.loadBlocks != 2 || len(change.removed) != 2 || change.removed[0] != 0 || change.removed[1] != 2 {
		t.Fatalf("delta=%+v accepted=%t", change, ok)
	}
	stored.transformed = pmdoc.EncodeOrdinals([]int{3})
	if _, ok := changeSinceVersion(doc, &stored); ok {
		t.Fatal("an out-of-range transformed block was accepted")
	}
}

func TestSnapshotStoresItsSourceVersionState(t *testing.T) {
	t.Parallel()
	service, id := newTestService(t)
	seedServiceText(t, service, id, "First.\n\nSecond.\n")
	browserReplaceText(t, service, id, "First changed.\n\nSecond.\n", model.Actor{Kind: "user", ID: "alice"})
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.SnapshotVersion(ctx, id, model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var number int
	var markdown, digest string
	var vector, deleted []byte
	if err := service.store.Pool.QueryRow(t.Context(), `
		select s.version,`+versions.TextOf("v")+`,s.schema_digest,s.state_vector,s.delete_set
		from document_version_states s
		join artifact_versions v on v.artifact_id=s.artifact_id and v.number=s.version
		where s.artifact_id=$1`, id).Scan(&number, &markdown, &digest, &vector, &deleted); err != nil {
		t.Fatal(err)
	}
	if number < 1 || digest != pmdoc.ServedSchema().Digest() || len(vector) == 0 || len(deleted) == 0 {
		t.Fatalf("snapshot source version=%d schema=%s vector=%x deletes=%x", number, digest, vector, deleted)
	}
	doc, err := service.persistence.LoadDocument(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := treeOf(doc.Doc)
	if err != nil {
		t.Fatal(err)
	}
	rendered, _, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil || rendered != markdown {
		t.Fatalf("source rendering=%q stored=%q error=%v", rendered, markdown, err)
	}
	row := versionStateRowOf(markdown, layout, &versionState{stateVector: vector, deleteSet: deleted})
	if row == nil {
		t.Fatal("snapshot state does not describe the source rendering")
	}
	stored := &storedVersionState{stateVector: vector, deleteSet: deleted, ends: row.ends, spreads: row.spreads, flags: row.flags}
	change, held := changeSinceVersion(doc.Doc, stored)
	if !held || len(change.removed) != 0 || change.versionBlocks != 2 || change.loadBlocks != 2 {
		t.Fatalf("snapshot disagrees with its source: held=%t delta=%+v", held, change)
	}
}

func TestVersionTotalsAndStateMigrationsKeepReaderAccessAndCascade(t *testing.T) {
	t.Parallel()
	database := storetest.OpenFrom(t, "this tree's runner with the read role's grants kept (docs.TestVersionTotalsAndStateMigrationsKeepReaderAccessAndCascade)", func(databaseURL string) error {
		ctx := context.Background()
		migrated, err := store.Open(ctx, databaseURL)
		if err != nil {
			return err
		}
		storetest.WithBuildDeadline(migrated)
		defer migrated.Pool.Close()
		return migrated.Migrate(ctx)
	})
	id := createDocument(t, database, "# First")
	service := newTestServiceOn(t, database)
	seedServiceText(t, service, id, "First.\n\nSecond.\n")
	actor := model.Actor{Kind: "user", ID: "alice"}
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.SnapshotVersion(ctx, id, actor)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for table, columns := range map[string][]string{
		"document_version_totals": {"artifact_id", "markdown_sha256", "schema_digest", "schema_version", "renderer_version", "version", "totals", "written_at"},
		"document_version_states": {"artifact_id", "version", "markdown_sha256", "schema_digest", "renderer_version", "state_vector", "delete_set", "block_ends", "spread_blocks", "transformed_blocks", "render_flags", "written_at"},
	} {
		for _, column := range columns {
			var readable bool
			if err := service.store.Pool.QueryRow(t.Context(), `select has_column_privilege('dispatch_reader', $1, $2, 'SELECT')`, table, column).Scan(&readable); err != nil {
				t.Fatal(err)
			}
			if !readable {
				t.Fatalf("dispatch_reader cannot select %s.%s", table, column)
			}
		}
	}
	tx, err := service.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := lockDocumentRoom(t.Context(), tx, id); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		versions.DeleteVersionsOf,
		`delete from doc_updates where artifact_id = $1`,
		`delete from doc_snapshots where artifact_id = $1`,
		`delete from doc_checkpoints where artifact_id = $1`,
	} {
		if _, err := tx.Exec(t.Context(), statement, id); err != nil {
			t.Fatalf("clear the document before its removal (%s): %v", statement, err)
		}
	}
	var totals, states int
	if err := tx.QueryRow(t.Context(), `select
		(select count(*) from document_version_totals where artifact_id=$1),
		(select count(*) from document_version_states where artifact_id=$1)`, id).Scan(&totals, &states); err != nil {
		t.Fatal(err)
	}
	if totals == 0 || states != 1 {
		t.Fatalf("version retained %d totals and %d states", totals, states)
	}
	if _, err := tx.Exec(t.Context(), `delete from artifacts where id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), `select
		(select count(*) from document_version_totals where artifact_id=$1),
		(select count(*) from document_version_states where artifact_id=$1)`, id).Scan(&totals, &states); err != nil {
		t.Fatal(err)
	}
	if totals != 0 || states != 0 {
		t.Fatalf("deleted document retained %d totals and %d states", totals, states)
	}
}

func totalsContextReference(t *testing.T, tree *pmdoc.Node) (string, *pmdoc.Layout, pmdoc.DocumentTotals) {
	t.Helper()
	markdown, _, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	measured, err := layout.Schema().MeasureOwnedTotals(layout, markdown, func(index int) (*pmdoc.Node, error) { return tree.Children[index], nil })
	if err != nil {
		t.Fatal(err)
	}
	totals, held := measured.DocumentTotals()
	if !held {
		t.Fatal("the complete rendering has no totals")
	}
	return markdown, measured, totals
}
