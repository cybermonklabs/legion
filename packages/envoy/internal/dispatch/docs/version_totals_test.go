package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// measuredTotalsOf is the rendering of the document service holds of artifactID and the totals a
// measure of every one of its blocks sums to (totalsOfTree).
func measuredTotalsOf(tb testing.TB, service *Service, artifactID string) (string, pmdoc.DocumentTotals) {
	tb.Helper()
	tree, err := serviceTree(service, artifactID)
	if err != nil {
		tb.Fatalf("read document %s: %v", artifactID, err)
	}
	return totalsOfTree(tb, tree)
}

// serviceTree is the tree service holds of artifactID.
func serviceTree(service *Service, artifactID string) (tree *pmdoc.Node, err error) {
	err = joinedWrite(service, func(ctx context.Context) (err error) {
		tree, err = service.docTree(ctx, artifactID)
		return err
	})
	return tree, err
}

// totalsOfTree is the rendering of tree and the totals a measure of every one of its blocks sums
// to: what an edit that met that rendering with no stored totals would measure, and what the
// version an edit leaves it at must store.
func totalsOfTree(tb testing.TB, tree *pmdoc.Node) (string, pmdoc.DocumentTotals) {
	tb.Helper()
	markdown, totals, err := measureTreeTotals(tree)
	if err != nil {
		tb.Fatal(err)
	}
	return markdown, totals
}

// measureTreeTotals is the rendering of tree and the totals of its blocks as
// pmdoc.Layout.WithMeasuredTotals measures them, and the error a rendering the measure refuses
// answers: one whose blocks do not read as their own bytes, where an index pass stores nothing
// (recordVersionTotals).
func measureTreeTotals(tree *pmdoc.Node) (string, pmdoc.DocumentTotals, error) {
	markdown, _, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		return "", pmdoc.DocumentTotals{}, fmt.Errorf("render the document: %w", err)
	}
	measured, err := layout.WithMeasuredTotals(markdown, func(index int) (*pmdoc.Node, error) { return tree.Children[index], nil })
	if err != nil {
		return "", pmdoc.DocumentTotals{}, fmt.Errorf("measure the document: %w", err)
	}
	totals, held := measured.DocumentTotals()
	if !held {
		return "", pmdoc.DocumentTotals{}, errors.New("the measured layout holds no totals")
	}
	return markdown, totals, nil
}

// seedVersionTotals stores the totals of the rendering service holds of artifactID, as the index
// pass of the version an edit starts from records them (recordVersionTotals), so the edit a test
// measures next starts from a rendering whose totals are stored rather than measuring them once,
// which TestAnEditOfAnUntotalledRenderingMeasuresItOnce holds on its own. A rendering the measure
// refuses - a guarded document, whose blocks do not read as their own bytes - stores nothing, as
// the index pass stores nothing for it, and the edit takes its whole path for the guard's cause.
func seedVersionTotals(tb testing.TB, service *Service, artifactID string) {
	tb.Helper()
	tree, err := serviceTree(service, artifactID)
	if err != nil {
		tb.Logf("seed no totals of document %s: %v", artifactID, err)
		return
	}
	markdown, totals, err := measureTreeTotals(tree)
	if err != nil {
		tb.Logf("seed no totals of document %s: %v", artifactID, err)
		return
	}
	storeTotalsRow(tb, service.store.Pool, artifactID, markdown, totals)
}

// storeTotalsRow stores totals as the totals of artifactID's rendering markdown, as
// storeVersionTotals stores them, under the document's newest version.
func storeTotalsRow(tb testing.TB, pool interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, artifactID, markdown string, totals pmdoc.DocumentTotals) {
	tb.Helper()
	raw, err := json.Marshal(totals)
	if err != nil {
		tb.Fatalf("encode the totals of document %s: %v", artifactID, err)
	}
	if _, err := pool.Exec(context.Background(), `
		insert into document_version_totals (artifact_id, markdown_sha256, schema_version, renderer_version, version, totals)
		values ($1, $2, $3, $4, (select coalesce(max(number), 0) from artifact_versions where artifact_id = $1), $5)
		on conflict (artifact_id, markdown_sha256, schema_version, renderer_version) do update set totals = excluded.totals`,
		artifactID, markdownSum(markdown), pmdoc.SchemaVersion(), pmdoc.RendererVersion, raw); err != nil {
		tb.Fatalf("store the totals of document %s: %v", artifactID, err)
	}
}

// storedTotals is the totals document_version_totals holds of artifactID's rendering markdown, and
// false where it holds none.
func storedTotals(tb testing.TB, service *Service, artifactID, markdown string) (pmdoc.DocumentTotals, bool) {
	tb.Helper()
	var raw []byte
	err := service.store.Pool.QueryRow(context.Background(), `
		select totals from document_version_totals
		where artifact_id = $1 and markdown_sha256 = $2 and schema_version = $3 and renderer_version = $4`,
		artifactID, markdownSum(markdown), pmdoc.SchemaVersion(), pmdoc.RendererVersion).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return pmdoc.DocumentTotals{}, false
	}
	if err != nil {
		tb.Fatalf("read the stored totals of document %s: %v", artifactID, err)
	}
	var totals pmdoc.DocumentTotals
	if err := json.Unmarshal(raw, &totals); err != nil {
		tb.Fatalf("decode the stored totals of document %s: %v", artifactID, err)
	}
	return totals, true
}

// versionTotalsMarkdown is a document the totals tests edit: prose, a task list with one item
// checked, and a table, whose cells the padding totals count.
const versionTotalsMarkdown = "Intro paragraph names the work.\n\n- [ ] draft the plan\n- [x] read the spec\n\n| a | b |\n| --- | --- |\n| 1 | 2 |\n\nTail paragraph closes it.\n"

// versionTotalsRoom is a service holding versionTotalsMarkdown, its seed version indexed and
// stamped with this build's renderer as the edit-work rows stamp theirs (editWorkRow.run).
func versionTotalsRoom(t *testing.T) (*Service, string) {
	t.Helper()
	service, artifactID := editCostRoom(t, versionTotalsMarkdown)
	indexSeededVersion(t, service, artifactID)
	stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
	return service, artifactID
}

// An agent edit of a rendering whose totals a version stored reads them rather than measuring a
// block it does not touch, and the version it writes stores the totals of its new rendering: the
// totals it started from, less the block it replaced, plus the block it rendered, which equal what
// a measure of every block of the new rendering sums to. It reads nothing whole.
func TestAnAgentEditStoresTheTotalsOfTheRenderingItWrites(t *testing.T) {
	t.Parallel()
	service, artifactID := versionTotalsRoom(t)
	seedVersionTotals(t, service, artifactID)
	if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Tail paragraph closes it.", With: "Tail paragraph closes the plan."}}, nil); err != nil {
		t.Fatalf("the edit answered %v, want it taken", err)
	}
	work, held := readBlockWork(t, service)
	if !held {
		t.Fatal("this tree's document service records no block work")
	}
	editWorkNoWhole(t, "the edit of a rendering whose totals are stored", work)
	markdown, want := measuredTotalsOf(t, service, artifactID)
	got, stored := storedTotals(t, service, artifactID, markdown)
	if !stored {
		t.Fatalf("the version the edit wrote stored no totals of its rendering %q", markdown)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the edit stored the totals %+v; a measure of every block of its rendering sums to %+v", got, want)
	}
	if want.Tasks != 2 || want.Checked != 1 || want.Padding == 0 && want.ReadSpanless == 0 && want.ReadWritten == 0 && want.Nodes == 0 {
		t.Errorf("the measured totals %+v do not count the fixture's two task items, one checked, and its table: the comparison is of nothing", want)
	}
}

// An edit of a rendering no version stored totals of - one written before totals were stored, or
// a room's rendering of changes no version took - measures every block once, counted as a whole
// read with the cause owed totals, and the version it writes stores the totals, so the next edit
// of that rendering measures none.
func TestAnEditOfAnUntotalledRenderingMeasuresItOnce(t *testing.T) {
	t.Parallel()
	service, artifactID := versionTotalsRoom(t)
	// A rendering the index pass has not reached yet: no version holds its totals.
	if _, err := service.store.Pool.Exec(context.Background(), `delete from document_version_totals where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("clear the stored totals of document %s: %v", artifactID, err)
	}
	owed := func(work blockWork) int {
		count := 0
		for _, whole := range work.Whole {
			if whole.Cause == wholeCauseOwedTotals {
				count++
			}
		}
		return count
	}
	if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Intro paragraph names", With: "Intro paragraph states"}}, nil); err != nil {
		t.Fatalf("the first edit answered %v, want it taken", err)
	}
	first, held := readBlockWork(t, service)
	if !held {
		t.Fatal("this tree's document service records no block work")
	}
	if got := owed(first); got != 1 {
		t.Errorf("the first edit, of a rendering with no stored totals, measured it %d times with cause %q, want once (%+v)", got, wholeCauseOwedTotals, first.Whole)
	}
	if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Tail paragraph closes it.", With: "Tail paragraph ends it."}}, nil); err != nil {
		t.Fatalf("the second edit answered %v, want it taken", err)
	}
	second, _ := readBlockWork(t, service)
	editWorkNoWhole(t, "the second edit, of the rendering the first stored the totals of", second)
	markdown, want := measuredTotalsOf(t, service, artifactID)
	if got, stored := storedTotals(t, service, artifactID, markdown); !stored || !reflect.DeepEqual(got, want) {
		t.Errorf("after the second edit the stored totals are %+v (%t); a measure of its rendering sums to %+v", got, stored, want)
	}
}

// A version a browser's commit leads to, written by its settlement, stores the totals of its
// rendering as its index pass records them (recordVersionTotals), so the agent edit after it
// measures none of its blocks: no whole read with the cause owed totals, nor any other.
func TestABrowserSavedVersionStoresTheTotalsTheNextEditReads(t *testing.T) {
	t.Parallel()
	service, artifactID := versionTotalsRoom(t)
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children[0].Text = "Intro paragraph the browser rewrote."
		return tree
	})
	settleNow(service, artifactID)
	markdown, want := measuredTotalsOf(t, service, artifactID)
	if got, stored := storedTotals(t, service, artifactID, markdown); !stored || !reflect.DeepEqual(got, want) {
		t.Fatalf("the browser's settled version stored the totals %+v (%t); a measure of its rendering %q sums to %+v", got, stored, markdown, want)
	}
	if _, err := editCostApply(service, artifactID, []model.EditOp{{Op: "replace", Find: "Tail paragraph closes it.", With: "Tail paragraph ends it."}}, nil); err != nil {
		t.Fatalf("the agent edit answered %v, want it taken", err)
	}
	work, held := readBlockWork(t, service)
	if !held {
		t.Fatal("this tree's document service records no block work")
	}
	editWorkNoWhole(t, "the agent edit after the browser's settled version", work)
}
