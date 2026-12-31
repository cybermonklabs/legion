package refs

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func deriveDocument(parts ...part) blockDoc {
	markdown, blocks := documentOf(parts)
	return blockDoc{markdown: markdown, blocks: blocks}
}

func deriveFixture(t *testing.T, first blockDoc) parentDocument {
	t.Helper()
	d := newParentDocument(t, parentDatabase(t), "DERIVE", "derive-md")
	record := d.writeVersion(t, 1, first.markdown, model.Actor{Kind: "user", ID: "alice"})
	if won, _ := d.indexVersion(t, 1, first, record); !won {
		t.Fatal("initial index lost its fence")
	}
	return d
}

func derivePlan(t *testing.T, d parentDocument, tx pgx.Tx, index BlockIndex, number int, doc blockDoc, record versionRecord) BlockIndexing {
	t.Helper()
	stored, err := ReadIndexedVersion(t.Context(), tx, d.artifact, number)
	if err != nil {
		t.Fatal(err)
	}
	var now time.Time
	if err := tx.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanBlocks(t.Context(), tx, versions.HeadForm, index, BlockIndexMarkingRule, now, VersionBlocks{
		ArtifactID: d.artifact, Record: stored, Number: number, At: record.at,
		Markdown: doc.markdown, Blocks: doc.blocks,
	})
	if err != nil || !plan.Won() {
		t.Fatalf("plan version %d: won %t, %v", number, plan.Won(), err)
	}
	return plan
}

func deriveComparedPlan(t *testing.T, d parentDocument, tx pgx.Tx, number int, doc blockDoc, record versionRecord, queued BlockIndex) BlockIndexing {
	t.Helper()
	derived, err := DeriveBlockIndex(t.Context(), tx, d.artifact, doc.markdown, doc.blocks, queued)
	if err != nil {
		t.Fatal(err)
	}
	whole, err := ReadBlockIndexOver(t.Context(), tx, d.artifact, queued)
	if err != nil {
		t.Fatal(err)
	}
	got := derivePlan(t, d, tx, derived, number, doc, record)
	want := derivePlan(t, d, tx, whole, number, doc, record)
	for _, row := range []struct {
		name      string
		got, want any
	}{
		{"deleted ids", got.deleted, want.deleted},
		{"written ids", got.ids, want.ids},
		{"text ids", got.textIDs, want.textIDs},
		{"text values", got.texts, want.texts},
		{"text sums", got.sums, want.sums},
		{"text versions", got.textVersions, want.textVersions},
		{"changed versions", got.since, want.since},
		{"changed times", got.sinceAt, want.sinceAt},
		{"stated nodes", got.Stated().Nodes, want.Stated().Nodes},
		{"stated tuples including cause and asserted state", got.Stated().Tuples, want.Stated().Tuples},
		{"links", got.Held().links, want.Held().links},
	} {
		if !reflect.DeepEqual(row.got, row.want) {
			t.Errorf("%s differ: derived %#v, whole %#v", row.name, row.got, row.want)
		}
	}
	return got
}

func writeDerivedPlans(t *testing.T, tx pgx.Tx, plans []BlockIndexing, records []versionRecord) {
	t.Helper()
	if err := store.RunWrite(t.Context(), tx, func(batch *store.WriteBatch) error {
		for _, plan := range plans {
			plan.Queue(batch)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for at, plan := range plans {
		if err := graphstore.Caused(t.Context(), tx, plan.Stated(), records[at].event); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestADerivedIndexRestoresABlockDroppedEarlierInTheTransaction(t *testing.T) {
	t.Parallel()
	first := deriveDocument(part{"kept", "paragraph", "Kept."}, part{"restored", "paragraph", "Restored."})
	without := deriveDocument(part{"kept", "paragraph", "Kept."})
	d := deriveFixture(t, first)
	second := d.writeVersion(t, 2, without.markdown, model.Actor{Kind: "user", ID: "alice"})
	third := d.writeVersion(t, 3, first.markdown, model.Actor{Kind: "user", ID: "alice"})
	tx, err := d.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	drop := deriveComparedPlan(t, d, tx, 2, without, second, BlockIndex{})
	if !slices.Contains(drop.deleted, "restored") {
		t.Fatal("first plan dropped no restored block")
	}
	restore := deriveComparedPlan(t, d, tx, 3, first, third, drop.Held())
	if !slices.Contains(restore.ids, "restored") {
		t.Fatal("later plan did not write the restored row afresh")
	}
	writeDerivedPlans(t, tx, []BlockIndexing{drop, restore}, []versionRecord{second, third})
	if version := d.changes(t)["restored"].version; version != 3 {
		t.Fatalf("restored block stands at version %d, want 3", version)
	}
	d.requireParentsProjected(t, "after restoration")
}

func TestADerivedIndexTakesAQueuedWholeIndex(t *testing.T) {
	t.Parallel()
	first := deriveDocument(part{"kept", "paragraph", "Before."}, part{"dropped", "paragraph", "Dropped."})
	next := deriveDocument(part{"kept", "paragraph", "After."}, part{"added", "paragraph", "Added."})
	d := deriveFixture(t, first)
	second := d.writeVersion(t, 2, next.markdown, model.Actor{Kind: "user", ID: "alice"})
	third := d.writeVersion(t, 3, next.markdown, model.Actor{Kind: "user", ID: "alice"})
	tx, err := d.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	index, err := ReadBlockIndex(t.Context(), tx, d.artifact)
	if err != nil {
		t.Fatal(err)
	}
	whole := derivePlan(t, d, tx, index, 2, next, second)
	later := deriveComparedPlan(t, d, tx, 3, next, third, whole.Held())
	if len(later.ids) != 0 || len(later.deleted) != 0 {
		t.Fatalf("queued whole index was not taken: writes %v, deletes %v", later.ids, later.deleted)
	}
	if !later.Held().HasNode("added") || later.Held().HasNode("dropped") || later.Held().HasNode("absent") {
		t.Fatal("queued whole index lost its node membership")
	}
	writeDerivedPlans(t, tx, []BlockIndexing{whole, later}, []versionRecord{second, third})
	d.requireParentsProjected(t, "after queued whole index")
}

func TestADerivedIndexAnswersHasNodeForUntouchedBlocks(t *testing.T) {
	t.Parallel()
	first := deriveDocument(part{"changed", "paragraph", "Before."}, part{"untouched", "paragraph", "Untouched."}, part{"nodeless", "paragraph", "Nodeless."})
	d := deriveFixture(t, first)
	if _, err := d.database.Pool.Exec(t.Context(), `update document_blocks set node_kind = null, node_address = null where artifact_id = $1 and block_id = 'nodeless'`, d.artifact); err != nil {
		t.Fatal(err)
	}
	next := deriveDocument(part{"changed", "paragraph", "After."}, part{"untouched", "paragraph", "Untouched."}, part{"nodeless", "paragraph", "Nodeless."}, part{"new", "paragraph", "New."})
	index, err := DeriveBlockIndex(t.Context(), d.database.Pool, d.artifact, next.markdown, next.blocks, BlockIndex{})
	if err != nil {
		t.Fatal(err)
	}
	if _, retained := index.blocks["untouched"]; retained {
		t.Fatal("derived read retained an untouched row")
	}
	for id, want := range map[string]bool{"untouched": true, "changed": true, "nodeless": false, "new": false, "absent": false, "": false, strings.Repeat("x", 3000): false} {
		if got := index.HasNode(id); got != want {
			t.Errorf("HasNode(%q) = %t, want %t", id, got, want)
		}
	}
	second := d.writeVersion(t, 2, next.markdown, model.Actor{Kind: "user", ID: "alice"})
	tx, err := d.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	held := derivePlan(t, d, tx, index, 2, next, second).Held()
	for _, id := range []string{"untouched", "changed", "nodeless", "new"} {
		if node, ok := held.NodeOf(id); !ok || node != d.address(id) {
			t.Errorf("Held.NodeOf(%q) = %q, %t", id, node, ok)
		}
	}
	if node, ok := held.NodeOf("absent"); ok {
		t.Errorf("Held.NodeOf(absent) = %q, true", node)
	}
}

type deriveScanCounter struct {
	store.Queryer
	scans int
}

func (q *deriveScanCounter) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if sql == derivedBlocksWithParentsQuery {
		q.scans++
	}
	return q.Queryer.Query(ctx, sql, args...)
}

func TestADerivedIndexPlacesBlocksFromOneScan(t *testing.T) {
	t.Parallel()
	d := deriveFixture(t, moverUnderLeft())
	next := moverUnderRight()
	record := d.writeVersion(t, 2, next.markdown, model.Actor{Kind: "user", ID: "alice"})
	tx, err := d.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	q := &deriveScanCounter{Queryer: tx}
	index, err := DeriveBlockIndex(t.Context(), q, d.artifact, next.markdown, next.blocks, BlockIndex{})
	if err != nil {
		t.Fatal(err)
	}
	if q.scans != 1 {
		t.Fatalf("read document block rows %d times, want once", q.scans)
	}
	plan := derivePlan(t, d, tx, index, 2, next, record)
	writeDerivedPlans(t, tx, []BlockIndexing{plan}, []versionRecord{record})
	if parent := d.currentParent(t, "mover"); parent.ToID != d.address("right") {
		t.Fatalf("mover parent = %q, want right", parent.ToID)
	}
	d.requireParentsProjected(t, "after one-scan move")
}

func (d parentDocument) blockPlaces(t *testing.T) map[string]string {
	t.Helper()
	rows, err := d.database.Pool.Query(t.Context(), `select block_id, coalesce(parent_block_id, 'top') || ' ' || coalesce(position::text, 'none') from document_blocks where artifact_id = $1`, d.artifact)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	places := map[string]string{}
	for rows.Next() {
		var id, place string
		if err := rows.Scan(&id, &place); err != nil {
			t.Fatal(err)
		}
		places[id] = place
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return places
}

func TestADerivedIndexGeneratedPlacementsMatchTheWholeIndex(t *testing.T) {
	t.Parallel()
	const seed = 7430
	random := rand.New(rand.NewPCG(seed, 5))
	parts := []part{{"a", "paragraph", "Alpha."}, {"b", "paragraph", "Bravo."}, {"c", "paragraph", "Charlie."}, {"d", "paragraph", "Delta."}}
	doc := deriveDocument(parts...)
	d := deriveFixture(t, doc)
	const cases = 48
	for step := range cases {
		if step%3 == 0 {
			at := random.IntN(len(parts) + 1)
			parts = slices.Insert(parts, at, part{fmt.Sprintf("new-%d", step), "paragraph", fmt.Sprintf("New %d.", step)})
		} else {
			a, b := random.IntN(len(parts)), random.IntN(len(parts))
			parts[a], parts[b] = parts[b], parts[a]
		}
		next := deriveDocument(parts...)
		record := d.writeVersion(t, step+2, next.markdown, model.Actor{Kind: "user", ID: "alice"})
		tx, err := d.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		plan := deriveComparedPlan(t, d, tx, step+2, next, record, BlockIndex{})
		writeDerivedPlans(t, tx, []BlockIndexing{plan}, []versionRecord{record})
		want := map[string]string{}
		for position, block := range next.blocks {
			want[block.ID] = fmt.Sprintf("top %d", position)
		}
		if got := d.blockPlaces(t); !maps.Equal(got, want) {
			t.Fatalf("seed %d case %d: placements %v, want %v", seed, step, got, want)
		}
	}
	t.Logf("seed=%d generated=%d", seed, cases)
}

func TestADerivedIndexKeepsRepeatedIDOrdinals(t *testing.T) {
	t.Parallel()
	first := deriveDocument(part{"a", "paragraph", "Alpha."}, part{"b", "paragraph", "Bravo."}, part{"c", "paragraph", "Charlie."})
	next := deriveDocument(part{"a", "paragraph", "Alpha."}, part{"a", "paragraph", "Repeated."}, part{"b", "paragraph", "Bravo."}, part{"c", "paragraph", "Changed."})
	d := deriveFixture(t, first)
	record := d.writeVersion(t, 2, next.markdown, model.Actor{Kind: "user", ID: "alice"})
	tx, err := d.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	plan := deriveComparedPlan(t, d, tx, 2, next, record, BlockIndex{})
	writeDerivedPlans(t, tx, []BlockIndexing{plan}, []versionRecord{record})
	if want := map[string]string{"a": "top 0", "b": "top 1", "c": "top 2"}; !maps.Equal(d.blockPlaces(t), want) {
		t.Fatalf("repeated id changed node ordinals: %v", d.blockPlaces(t))
	}
}

func TestADerivedIndexHasNodeRejectsAnUnknownKey(t *testing.T) {
	t.Parallel()
	index := BlockIndex{partial: true, blocks: map[string]storedBlock{}, known: versionNodes{blocks: []pmdoc.BlockOffset{{ID: "kept"}}}, order: []int32{0}}
	if index.HasNode("missing") || !index.HasNode("kept") || index.HasNode("bad\x00key") {
		t.Fatal("partial index inferred presence without checking its offset-view permutation")
	}
}
