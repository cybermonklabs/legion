package docs

import (
	"context"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, doc.GetXmlFragment(fragmentName), tree) }); err != nil {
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
