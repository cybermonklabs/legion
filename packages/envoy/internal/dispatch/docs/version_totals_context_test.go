package docs

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

func totalsTaskSchema(t *testing.T, staged bool) pmdoc.BlockSchema {
	t.Helper()
	schema := installedSchema(t)
	for index := range schema.Types {
		if schema.Types[index].Name == "plan_task" {
			schema.Types[index].CreatableSince = schema.Version
			if staged {
				schema.Types[index].CreatableSince++
			}
		}
	}
	return schema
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

//nolint:paralleltest // It installs a process-wide creation rule between measurement and insertion.
func TestPersistedTotalsQueuedWriteKeepsMeasuredProvenance(t *testing.T) {
	pmdoctest.UseBlockSchema(t, totalsTaskSchema(t, false))
	service, id := newTestService(t)
	seedServiceText(t, service, id, "Target.\n\n:::plan_task{#held}\nAlready here.\n:::\n")
	tree, err := service.storedTree(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	markdown, layout, want := totalsContextReference(t, tree)
	old := layout.Schema()
	number, _ := newestVersion(t, service, id)
	row, err := versionTotalsRowOf(id, number, markdown, layout)
	if err != nil || row == nil {
		t.Fatalf("measured row=%v, %v", row, err)
	}
	tx, err := service.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	joined, ledger := service.Join(t.Context(), tx)
	defer ledger.Discard()
	if err := storeVersionRows(joined, tx, id, number, row, nil); err != nil {
		t.Fatal(err)
	}
	if err := pmdoc.Install(totalsTaskSchema(t, true)); err != nil {
		t.Fatal(err)
	}
	current := pmdoc.ServedSchema()
	if current.Digest() == old.Digest() {
		t.Fatal("the fixture did not change effective schema")
	}
	if err := ledger.Commit(joined); err != nil {
		t.Fatal(err)
	}
	got, held, err := readStoredTotals(t.Context(), service.store.Pool, id, markdown, old)
	if err != nil || !held || !reflect.DeepEqual(got, want) {
		t.Fatalf("old measured totals=%+v held=%t error=%v", got, held, err)
	}
	if got, held, err := readStoredTotals(t.Context(), service.store.Pool, id, markdown, current); err != nil || held {
		t.Fatalf("ambient schema claimed old totals=%+v held=%t error=%v", got, held, err)
	}
	var storedDigest string
	var raw []byte
	if err := service.store.Pool.QueryRow(t.Context(), `select schema_digest,totals from document_version_totals where artifact_id=$1 and markdown_sha256=$2`, id, markdownSum(markdown)).Scan(&storedDigest, &raw); err != nil {
		t.Fatal(err)
	}
	var stored pmdoc.DocumentTotals
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	if storedDigest != old.Digest() || stored.Uncreatable != 0 {
		t.Fatalf("stored digest=%s totals=%+v", storedDigest, stored)
	}
}

func TestPersistedTotalsUpgradeLegacyExceptionCounts(t *testing.T) {
	t.Parallel()
	service, id := newTestService(t)
	seedServiceText(t, service, id, "First.\n\nSecond.\n")
	tree, err := service.storedTree(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	markdown, layout, want := totalsContextReference(t, tree)
	number, _ := newestVersion(t, service, id)
	row, err := versionTotalsRowOf(id, number, markdown, layout)
	if err != nil || row == nil {
		t.Fatalf("totals row=%v error=%v", row, err)
	}
	tx, err := service.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), versionTotalsInsert, row.appendArgs(nil, id, number)...); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `update document_version_totals set totals=totals-'stored_version'-'stored' where artifact_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, held, err := readStoredTotals(t.Context(), tx, id, markdown, layout.Schema()); err != nil || held {
		t.Fatalf("legacy incomplete totals held=%t error=%v", held, err)
	}
	read, err := readLoadTotals(t.Context(), tx, id, markdown, layout.Schema())
	if err != nil || read.own != nil || !read.ownMismatch {
		t.Fatalf("legacy initialization state=%+v error=%v", read, err)
	}
	if _, err := tx.Exec(t.Context(), versionTotalsInsert, row.appendArgs(nil, id, number)...); err != nil {
		t.Fatal(err)
	}
	got, held, err := readStoredTotals(t.Context(), tx, id, markdown, layout.Schema())
	if err != nil || !held || !reflect.DeepEqual(got, want) {
		t.Fatalf("upgraded totals=%+v held=%t error=%v", got, held, err)
	}
}
