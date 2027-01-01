//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// seedReloadRoom writes the generated fixture through the normal append and ledger. The
// reload scenarios begin after that write and run their own browser warm-up and reloads.
func seedReloadRoom(t *testing.T, service *Service, artifactID, markdown string) {
	t.Helper()
	tree, err := pmdoc.Parse(strings.Replace(markdown, "Paragraph 0 opens", "Paragraph 0 changed", 1))
	if err != nil {
		t.Fatalf("parse reload fixture: %v", err)
	}
	seeded, err := wholeDocumentRendering(tree, notInTransaction)
	if err != nil {
		t.Fatalf("render reload fixture: %v", err)
	}
	update, err := encodeDocumentTree(seeded.tree)
	if err != nil {
		t.Fatalf("encode reload fixture: %v", err)
	}
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin reload fixture: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.persistence.AppendUpdateTx(joined, tx, artifactID, update, true); err != nil {
		t.Fatalf("append reload fixture: %v", err)
	}
	actor := model.Actor{Kind: "user", ID: "seed"}
	ledger.seeded(artifactID, seeded, askBlockIDs(seeded.tree), actor)
	whole := wholeText{
		markdown: seeded.markdown, schemaVersion: pmdoc.DocumentSince(seeded.tree),
		stamp: renderStampOf(service.logger, artifactID, seeded.tree, pmdoc.ServedSchema()),
	}
	if err := ledger.wroteWholeText(joined, tx, artifactID, whole, seeded.tree); err != nil {
		t.Fatalf("record reload fixture text: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit reload fixture: %v", err)
	}
}

var mintedReloadBlockID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

type reloadSeedState struct {
	tree       *pmdoc.Node
	stored     string
	version    int64
	generation int64
	asks       map[string]model.Actor
	paths      renderPaths
}

func readReloadSeedState(t *testing.T, service *Service, artifactID string) reloadSeedState {
	t.Helper()
	ctx := context.Background()
	loaded, err := service.persistence.LoadDocument(ctx, artifactID)
	if err != nil {
		t.Fatalf("load stored reload fixture: %v", err)
	}
	tree, err := treeOf(loaded.Doc)
	if err != nil {
		t.Fatalf("decode stored reload fixture: %v", err)
	}
	if len(tree.Children) == 0 || pmdoc.BlockIDRepairCount(tree) != 0 {
		t.Fatal("the reload fixture has no blocks or needs block ID repair")
	}
	minted := 0
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if mintedReloadBlockID.MatchString(node.ID()) {
			minted++
			node.Attrs.BlockID = pmdoc.Some(fmt.Sprintf("generated-%d", minted))
		}
		return true
	})
	if minted == 0 {
		t.Fatal("the reload fixture has no generated block IDs")
	}
	asks, err := readRecordedAskAuthors(ctx, service.store.Pool, artifactID)
	if err != nil || len(asks) == 0 {
		t.Fatalf("read reload fixture ask authors: %d entries, %v", len(asks), err)
	}
	var stored string
	var updates int
	if err := service.store.Pool.QueryRow(ctx, `
		select jsonb_build_object(
		  'history', (select jsonb_agg(jsonb_build_array(version, content_changed) order by version)
		              from doc_updates where artifact_id = $1),
		  'versions', (select jsonb_agg(jsonb_build_array(number, markdown, authors) order by number)
		               from artifact_versions where artifact_id = $1),
		  'owed', (select jsonb_build_array(last_actor, last_person)
		           from doc_settlements_pending where artifact_id = $1)
		)::text, (select count(*) from doc_updates where artifact_id = $1)
	`, artifactID).Scan(&stored, &updates); err != nil {
		t.Fatalf("read stored reload fixture rows: %v", err)
	}
	if updates == 0 || !strings.Contains(stored, `"owed": [`) {
		t.Fatal("the reload fixture left no stored update or pending settlement")
	}
	return reloadSeedState{tree: tree, stored: stored, version: loaded.Stamp.Version,
		generation: loaded.Generation, asks: asks, paths: readRenderPaths(service)}
}

func TestBulkReloadSeedMatchesTheCheckedSeed(t *testing.T) {
	t.Parallel()
	checked, checkedID, checkedShadow := newRenderReuseServiceTo(t, nil)
	bulk, bulkID, bulkShadow := newRenderReuseServiceWithSeed(t, nil, seedReloadRoom)
	compare := func(stage string) {
		t.Helper()
		want := readReloadSeedState(t, checked, checkedID)
		got := readReloadSeedState(t, bulk, bulkID)
		if !reflect.DeepEqual(got.tree, want.tree) {
			t.Fatalf("%s: bulk reload seed tree differs from the checked seed", stage)
		}
		if got.stored != want.stored || got.version != want.version || got.generation != want.generation ||
			!reflect.DeepEqual(got.asks, want.asks) || got.paths != want.paths {
			t.Fatalf("%s: bulk reload rows, version, author or render paths differ from the checked seed", stage)
		}
	}
	compare("cold seed")
	warmRenderReuseRoom(t, checked, checkedID, checkedShadow)
	warmRenderReuseRoom(t, bulk, bulkID, bulkShadow)
	compare("after warm peer")
}
