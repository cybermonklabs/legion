package refs

import (
	"context"
	"maps"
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
	"github.com/sjawhar/envoy/internal/dispatch/text"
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
		t.Fatal("the initial whole index lost its fence")
	}
	return d
}

func derivePlan(t *testing.T, d parentDocument, tx pgx.Tx, index BlockIndex, number int, doc blockDoc, record versionRecord) BlockIndexing {
	t.Helper()
	stored, err := ReadIndexedVersion(context.Background(), tx, d.artifact, number)
	if err != nil {
		t.Fatal(err)
	}
	var now time.Time
	if err := tx.QueryRow(context.Background(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanBlocks(context.Background(), tx, versions.HeadForm, index, BlockIndexMarkingRule, now, VersionBlocks{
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
	ctx := context.Background()
	derived, err := DeriveBlockIndex(ctx, tx, d.artifact, doc.markdown, doc.blocks, queued)
	if err != nil {
		t.Fatal(err)
	}
	whole, err := ReadBlockIndexOver(ctx, tx, d.artifact, queued)
	if err != nil {
		t.Fatal(err)
	}
	got := derivePlan(t, d, tx, derived, number, doc, record)
	want := derivePlan(t, d, tx, whole, number, doc, record)
	// A whole pass places all blocks; compare the placements that actually change
	// the store, not its larger probe of parents already standing correctly.
	for _, row := range []struct {
		name      string
		got, want any
	}{
		{"deleted ids", got.deleted, want.deleted},
		{"written ids", got.ids, want.ids},
		{"text ids", got.textIDs, want.textIDs},
		{"text values", got.texts, want.texts},
		{"text sums", got.sums, want.sums},
		{"stated nodes", got.Stated().Nodes, want.Stated().Nodes},
		{"stated tuples", got.Stated().Tuples, want.Stated().Tuples},
	} {
		if !reflect.DeepEqual(row.got, row.want) {
			t.Errorf("%s differ: derived %#v, whole %#v", row.name, row.got, row.want)
		}
	}
	return got
}

func writeDerivedPlans(t *testing.T, tx pgx.Tx, plans []BlockIndexing, records []versionRecord) {
	t.Helper()
	ctx := context.Background()
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for _, plan := range plans {
			plan.Queue(batch)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for at, plan := range plans {
		if err := graphstore.Caused(ctx, tx, plan.Stated(), records[at].event); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestADerivedIndexRestoresABlockDroppedEarlierInTheTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first := deriveDocument(part{"kept", "paragraph", "Kept."}, part{"restored", "paragraph", "Restored."})
	without := deriveDocument(part{"kept", "paragraph", "Kept."})
	d := deriveFixture(t, first)
	second := d.writeVersion(t, 2, without.markdown, model.Actor{Kind: "user", ID: "alice"})
	third := d.writeVersion(t, 3, first.markdown, model.Actor{Kind: "user", ID: "alice"})
	tx, err := d.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	drop := deriveComparedPlan(t, d, tx, 2, without, second, BlockIndex{})
	if !slices.Contains(drop.deleted, "restored") {
		t.Fatal("the first plan dropped no restored block")
	}
	restore := deriveComparedPlan(t, d, tx, 3, first, third, drop.Held())
	if !slices.Contains(restore.ids, "restored") {
		t.Fatal("the later plan did not write the restored row afresh")
	}
	writeDerivedPlans(t, tx, []BlockIndexing{drop, restore}, []versionRecord{second, third})
	var version int
	if err := d.database.Pool.QueryRow(ctx, `select changed_version from document_blocks where artifact_id = $1 and block_id = 'restored'`, d.artifact).Scan(&version); err != nil || version != 3 {
		t.Fatalf("the restored block stands at version %d: %v; want version 3", version, err)
	}
	d.requireParentsProjected(t, "after restoration")
}

func TestADerivedIndexTakesAQueuedWholeIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first := deriveDocument(part{"kept", "paragraph", "Before."}, part{"dropped", "paragraph", "Dropped."})
	next := deriveDocument(part{"kept", "paragraph", "After."}, part{"added", "paragraph", "Added."})
	d := deriveFixture(t, first)
	second := d.writeVersion(t, 2, next.markdown, model.Actor{Kind: "user", ID: "alice"})
	third := d.writeVersion(t, 3, next.markdown, model.Actor{Kind: "user", ID: "alice"})
	tx, err := d.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	index, err := ReadBlockIndex(ctx, tx, d.artifact)
	if err != nil {
		t.Fatal(err)
	}
	whole := derivePlan(t, d, tx, index, 2, next, second)
	later := deriveComparedPlan(t, d, tx, 3, next, third, whole.Held())
	if len(later.ids) != 0 || len(later.deleted) != 0 {
		t.Fatalf("the queued whole index was not taken: writes %v, deletes %v", later.ids, later.deleted)
	}
	if !later.Held().HasNode("added") || later.Held().HasNode("dropped") {
		t.Fatal("the queued whole index's node presence was lost")
	}
	writeDerivedPlans(t, tx, []BlockIndexing{whole, later}, []versionRecord{second, third})
	d.requireParentsProjected(t, "after a queued whole index")

	{
		first := deriveDocument(part{"kept", "paragraph", "Before."}, part{"untouched", "paragraph", "Untouched."})
		next := deriveDocument(part{"kept", "paragraph", "After."}, part{"untouched", "paragraph", "Untouched."})
		d := deriveFixture(t, first)
		var stamp *int
		if err := d.database.Pool.QueryRow(ctx, `
			select renderer_version from artifact_versions where artifact_id = $1 and number = 1
		`, d.artifact).Scan(&stamp); err != nil || stamp != nil {
			t.Fatalf("the legacy seed's renderer stamp = %v, %v; want none", stamp, err)
		}
		second := d.writeVersion(t, 2, next.markdown, model.Actor{Kind: "user", ID: "alice"})
		third := d.writeVersion(t, 3, first.markdown, model.Actor{Kind: "user", ID: "alice"})
		tx, err := d.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		index, err := ReadBlockIndex(ctx, tx, d.artifact)
		if err != nil {
			t.Fatal(err)
		}
		if index.respellable["kept"] != 1 || index.respellable["untouched"] != 1 {
			t.Fatalf("the legacy seed's respellable versions = %v, want both at version 1", index.respellable)
		}
		changed := derivePlan(t, d, tx, index, 2, next, second)
		if err := changed.KeepRespelled(ctx, tx); err != nil {
			t.Fatal(err)
		}
		overlaid, err := ReadBlockIndexOver(ctx, tx, d.artifact, changed.Held())
		if err != nil {
			t.Fatal(err)
		}
		if _, held := overlaid.respellable["kept"]; held {
			t.Error("the queued changed block retained the seed's respelling eligibility")
		}
		if overlaid.respellable["untouched"] != 1 {
			t.Errorf("the untouched block's respellable version = %d, want 1", overlaid.respellable["untouched"])
		}
		reversed := deriveComparedPlan(t, d, tx, 3, first, third, changed.Held())
		whole := derivePlan(t, d, tx, overlaid, 3, first, third)
		if err := reversed.KeepRespelled(ctx, tx); err != nil {
			t.Fatal(err)
		}
		if err := whole.KeepRespelled(ctx, tx); err != nil {
			t.Fatal(err)
		}
		for _, plan := range []BlockIndexing{reversed, whole} {
			if !slices.Equal(plan.ids, []string{"kept"}) || !slices.Equal(plan.textVersions, []int32{3}) {
				t.Errorf("the reversing plan writes %v at versions %v, want kept at version 3", plan.ids, plan.textVersions)
			}
			if len(plan.texts) != 1 || plan.texts[0] == nil || *plan.texts[0] != "Before." {
				t.Errorf("the reversing plan's texts = %v, want Before.", plan.texts)
			}
		}
		writeDerivedPlans(t, tx, []BlockIndexing{changed, whole}, []versionRecord{second, third})
		if version := d.changes(t)["kept"].version; version != 3 {
			t.Errorf("the reversing edit's changed version = %d, want 3", version)
		}
		rows, err := d.database.Pool.Query(ctx, `
			select version::text || ' ' || text from document_block_texts
			where artifact_id = $1 and block_id = 'kept' order by version
		`, d.artifact)
		if err != nil {
			t.Fatal(err)
		}
		history, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"1 Before.", "2 After.", "3 Before."}; !slices.Equal(history, want) {
			t.Errorf("the reversing edit's text history = %q, want %q", history, want)
		}
		d.requireParentsProjected(t, "after reversing a queued whole index")
	}
}

func TestADerivedIndexAnswersHasNodeForUntouchedBlocks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first := deriveDocument(part{"changed", "paragraph", "Before."}, part{"untouched", "paragraph", "Untouched."}, part{"nodeless", "paragraph", "Nodeless."})
	d := deriveFixture(t, first)
	if _, err := d.database.Pool.Exec(ctx, `update document_blocks set node_kind = null, node_address = null where artifact_id = $1 and block_id = 'nodeless'`, d.artifact); err != nil {
		t.Fatal(err)
	}
	next := deriveDocument(part{"changed", "paragraph", "After."}, part{"untouched", "paragraph", "Untouched."}, part{"nodeless", "paragraph", "Nodeless."}, part{"new", "paragraph", "New."})
	index, err := DeriveBlockIndex(ctx, d.database.Pool, d.artifact, next.markdown, next.blocks, BlockIndex{})
	if err != nil {
		t.Fatal(err)
	}
	if _, retained := index.blocks["untouched"]; retained {
		t.Fatal("the derived read retained an untouched row, so the partial-index branch is not tested")
	}
	for id, want := range map[string]bool{"untouched": true, "changed": true, "nodeless": false, "new": false, strings.Repeat("x", 3000): false} {
		if got := index.HasNode(id); got != want {
			t.Errorf("HasNode(%q) = %t, want %t", id, got, want)
		}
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
	ctx := context.Background()
	d := deriveFixture(t, moverUnderLeft())
	next := moverUnderRight()
	record := d.writeVersion(t, 2, next.markdown, model.Actor{Kind: "user", ID: "alice"})
	tx, err := d.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := &deriveScanCounter{Queryer: tx}
	index, err := DeriveBlockIndex(ctx, q, d.artifact, next.markdown, next.blocks, BlockIndex{})
	if err != nil {
		t.Fatal(err)
	}
	if q.scans != 1 {
		t.Fatalf("read the document's block rows %d times, want once", q.scans)
	}
	if _, moved := index.movedBlocks()["mover"]; !moved {
		t.Fatal("the one scan did not find the unchanged block's new parent")
	}
	plan := derivePlan(t, d, tx, index, 2, next, record)
	writeDerivedPlans(t, tx, []BlockIndexing{plan}, []versionRecord{record})
	if parent := d.currentParent(t, "mover"); parent.ToID != d.address("right") {
		t.Fatalf("mover's parent = %q, want right", parent.ToID)
	}
	d.requireParentsProjected(t, "after the one-scan move")
}

func TestADerivedIndexComparesParentsItsProjectionCannotProve(t *testing.T) {
	t.Parallel()
	storeVersion, latest := 1, 2
	for _, row := range []struct {
		name    string
		stand   blockStand
		asks    map[string]string
		changed []string
		want    bool
	}{
		{"unchanged current projection", blockStand{}, nil, nil, false},
		{"backfill mark", blockStand{owed: true}, nil, nil, true},
		{"another release indexed the document", blockStand{storeVersion: &storeVersion, latestIndexed: &latest}, nil, nil, true},
		// An edit elsewhere costs no comparison of an answered ask's untouched reading.
		{"reading in an unchanged answered ask", blockStand{}, map[string]string{"reading": "ask-id"}, []string{"elsewhere"}, false},
		{"reading in an answered ask the version changed", blockStand{}, map[string]string{"reading": "ask-id"}, []string{"ask-block"}, true},
		{"changed block that holds no reading of an answered ask", blockStand{}, nil, []string{"ask-block"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			derived := &derivation{blocks: map[string]struct{}{}}
			for _, id := range row.changed {
				derived.blocks[id] = struct{}{}
			}
			index := BlockIndex{stand: row.stand, derived: derived}
			plan := BlockIndexing{refKey: "CORE-1/spec"}
			if got := plan.placements(index, row.asks).places("reading", "ask-block", 1); got != row.want {
				t.Errorf("compare unchanged parent = %t, want %t", got, row.want)
			}
		})
	}
}

// The Held that the typed pass's ties leave (PlanDecisionNodes, planTies) and the Held that the
// opened asks' ties leave (PlanOpenedAskTies) are the block pass's Held with what those ties
// wrote: they keep the ids the block pass dropped, its overlay and its partial mark. So the next
// indexing of the document in the transaction writes afresh a block the first one dropped and the
// next version holds again with equal text, and the derived plan over that Held equals the whole
// one.
func TestAHeldThroughTheTypedTiesKeepsWhatTheBlockPassDropped(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, ties := range []string{"decision", "opened ask", "question citation"} {
		t.Run(ties, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			d := newParentDocument(t, parentDatabase(t), "HELD", "held-md")
			spec := "dispatch://" + d.issue + "/artifact/held-md#b-r1"
			typed := ":::requirement{#r1}\nA requirement.\n:::\n\n" +
				":::decision{#d1 shaped=\"" + spec + "\"}\nWe chose REST.\n:::\n\n" +
				":::ask{#a1 shaped=\"" + spec + "\"}\nWhich transport?\n:::\n"
			first := renderTypedVersion(t, typed+"\n:::requirement{#r9}\nRestored.\n:::\n")
			without := renderTypedVersion(t, typed)
			d.indexWhole(t, 1, first, alice)
			second := d.writeVersion(t, 2, without.markdown, alice)
			third := d.writeVersion(t, 3, first.markdown, alice)
			ask := answeredAsk(t, d, "a1", second.at)
			tx, err := d.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			drop := deriveComparedPlan(t, d, tx, 2, blockDoc{markdown: without.markdown, blocks: without.blocks}, second, BlockIndex{})
			if !slices.Contains(drop.deleted, "r9") {
				t.Fatal("the first plan dropped no restored block")
			}
			facts, err := versionFacts(ctx, tx, d.artifact, 2, without, writerSources(tx, d.artifact, alice))
			if err != nil {
				t.Fatal(err)
			}
			var held BlockIndex
			switch ties {
			case "decision":
				plan, err := PlanDecisionNodes(ctx, tx, drop.Held(), d.artifact, 2, second.at, facts, graphstore.Uncaused{})
				if err != nil {
					t.Fatal(err)
				}
				if plan.blocks.artifactID == "" {
					t.Fatal("the typed pass planned no ties, so nothing here is tested")
				}
				held = plan.Held()
			case "opened ask":
				plan, err := PlanOpenedAskTies(ctx, tx, drop.Held(), d.artifact, 2, second.at, facts, map[string]string{"a1": ask})
				if err != nil {
					t.Fatal(err)
				}
				if plan.blocks.artifactID == "" {
					t.Fatal("the opened ask planned no ties, so nothing here is tested")
				}
				held = plan.Held()
			case "question citation":
				record, err := ReadIndexedVersion(ctx, tx, d.artifact, 2)
				if err != nil {
					t.Fatal(err)
				}
				located := []text.Located{{
					Ref:    text.Ref{Kind: graphstore.KindAsk, ID: ask},
					Offset: without.blocks[0].From,
				}}
				plan, err := PlanQuestionCitations(ctx, tx, drop.Held(), d.artifact, record, 2, second.at, second.at,
					without.markdown, text.Origins{}, without.blocks, located, facts, []string{ask})
				if err != nil {
					t.Fatal(err)
				}
				if plan.blocks.scope == nil {
					t.Fatal("the question citation pass planned no links")
				}
				held = plan.Held()
				if !held.overlay || !held.partial || held.refKey != d.refKey || held.HasNode("r9") {
					t.Fatalf("the question citation lost its partial overlay or restored a dropped block: %+v", held)
				}
			}
			restore := deriveComparedPlan(t, d, tx, 3, blockDoc{markdown: first.markdown, blocks: first.blocks}, third, held)
			if !slices.Contains(restore.ids, "r9") {
				t.Fatalf("the plan after the %s ties did not write the restored row afresh (written %v)", ties, restore.ids)
			}
		})
	}
}

// NodeOf on the Held of a derived pass, which holds the rows of the blocks the pass touched alone
// (partial), answers for an untouched block the node its stored row names, as HasNode reads it,
// and no node for a block the pass dropped.
func TestNodeOfReadsAPartialHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first := deriveDocument(part{"kept", "paragraph", "Kept."}, part{"dropped", "paragraph", "Dropped."})
	without := deriveDocument(part{"kept", "paragraph", "Kept."})
	d := deriveFixture(t, first)
	second := d.writeVersion(t, 2, without.markdown, model.Actor{Kind: "user", ID: "alice"})
	tx, err := d.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	held := deriveComparedPlan(t, d, tx, 2, without, second, BlockIndex{}).Held()
	if _, rowHeld := held.blocks["kept"]; rowHeld || !held.partial {
		t.Fatal("the derived pass's Held holds the untouched block's row, so the partial branch is not tested")
	}
	if node, ok := held.NodeOf("kept"); !ok || node != blockNodeAddress(d.refKey, "kept") {
		t.Errorf("NodeOf(kept) = %q, %t; want %q, true", node, ok, blockNodeAddress(d.refKey, "kept"))
	}
	if node, ok := held.NodeOf("dropped"); ok {
		t.Errorf("NodeOf(dropped) = %q, true; want no node for a block the pass dropped", node)
	}
}

func (d parentDocument) blockPlaces(t *testing.T) map[string]string {
	t.Helper()
	rows, err := d.database.Pool.Query(context.Background(), `
		select block_id, coalesce(parent_block_id, 'top') || ' ' || coalesce(position::text, 'none')
		from document_blocks where artifact_id = $1
	`, d.artifact)
	if err != nil {
		t.Fatalf("read the places of the blocks of %s: %v", d.refKey, err)
	}
	defer rows.Close()
	places := map[string]string{}
	for rows.Next() {
		var id, place string
		if err := rows.Scan(&id, &place); err != nil {
			t.Fatalf("read the places of the blocks of %s: %v", d.refKey, err)
		}
		places[id] = place
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the places of the blocks of %s: %v", d.refKey, err)
	}
	return places
}

func placedIDsOf(plan BlockIndexing) []string {
	return slices.Sorted(slices.Values(plan.placedIDs))
}

func heldPair(first, firstID, second, secondID string) blockDoc {
	holder := first + "\n\n" + second
	markdown := holder + "\n\nTail."
	return blockDoc{markdown: markdown, blocks: []pmdoc.BlockOffset{
		{ID: "holder", Type: "paragraph", From: 0, To: len(holder)},
		{ID: firstID, Type: "paragraph", From: 0, To: len(first)},
		{ID: secondID, Type: "paragraph", From: len(first) + 2, To: len(holder)},
		{ID: "tail", Type: "paragraph", From: len(holder) + 2, To: len(markdown)},
	}}
}

var (
	alphaPart   = part{"a", "paragraph", "Alpha."}
	bravoPart   = part{"b", "paragraph", "Bravo."}
	charliePart = part{"c", "paragraph", "Charlie."}
)

// A derived pass gives every row the position and parent the version holds it at, and places no
// row that already stands there. A block's position is its index among the version's nodes, the
// first block of each id (uniqueBlocks), so a repeated id moves no block after it.
func TestADerivedIndexPlacesTheRowsWhosePlaceMoved(t *testing.T) {
	t.Parallel()
	database := parentDatabase(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, row := range []struct {
		name, project string
		first, next   blockDoc
		placed        []string
		want          map[string]string
	}{
		{
			name: "a sibling swap", project: "SWAP",
			first: deriveDocument(alphaPart, bravoPart, charliePart), next: deriveDocument(bravoPart, alphaPart, charliePart),
			placed: []string{"a", "b"},
			want:   map[string]string{"a": "top 1", "b": "top 0", "c": "top 2"},
		},
		{
			name: "an insert before unchanged siblings", project: "INSERT",
			first:  deriveDocument(alphaPart, bravoPart, charliePart),
			next:   deriveDocument(alphaPart, part{"n", "paragraph", "November."}, bravoPart, charliePart),
			placed: []string{"b", "c", "n"},
			want:   map[string]string{"a": "top 0", "n": "top 1", "b": "top 2", "c": "top 3"},
		},
		{
			name: "a move within its parent", project: "MOVE",
			first: heldPair("P.", "p", "Q.", "q"), next: heldPair("Q.", "q", "P.", "p"),
			placed: []string{"holder", "p", "q"},
			want:   map[string]string{"holder": "top 0", "q": "holder 1", "p": "holder 2", "tail": "top 3"},
		},
		{
			name: "a repeated id before other blocks", project: "REPEAT",
			first:  deriveDocument(alphaPart, bravoPart, charliePart),
			next:   deriveDocument(alphaPart, part{"a", "paragraph", "Alpha again."}, bravoPart, part{"c", "paragraph", "Charlie changed."}),
			placed: []string{"c"},
			want:   map[string]string{"a": "top 0", "b": "top 1", "c": "top 2"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			d := newParentDocument(t, database, row.project, "place-md")
			first := d.writeVersion(t, 1, row.first.markdown, alice)
			if won, _ := d.indexVersion(t, 1, row.first, first); !won {
				t.Fatal("the initial whole index lost its fence")
			}
			second := d.writeVersion(t, 2, row.next.markdown, alice)
			tx, err := d.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			plan := deriveComparedPlan(t, d, tx, 2, row.next, second, BlockIndex{})
			if placed := placedIDsOf(plan); !slices.Equal(placed, row.placed) {
				t.Errorf("the derived pass places %v, want %v", placed, row.placed)
			}
			writeDerivedPlans(t, tx, []BlockIndexing{plan}, []versionRecord{second})
			if places := d.blockPlaces(t); !maps.Equal(places, row.want) {
				t.Errorf("the rows stand at %v, want %v", places, row.want)
			}
			d.requireParentsProjected(t, row.name)
		})
	}
}

// A version that puts back the order an earlier indexing in the same transaction moved places
// the rows that indexing moved, though their stored positions already stand where this version
// holds them: that indexing's placements are queued and run first, so the comparison reads the
// positions it queued rather than the stored ones.
func TestADerivedIndexComparesThePositionsAnEarlierIndexingQueued(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	first := deriveDocument(alphaPart, bravoPart, charliePart)
	swapped := deriveDocument(bravoPart, alphaPart, charliePart)
	d := deriveFixture(t, first)
	second := d.writeVersion(t, 2, swapped.markdown, alice)
	third := d.writeVersion(t, 3, first.markdown, alice)
	tx, err := d.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	swap := deriveComparedPlan(t, d, tx, 2, swapped, second, BlockIndex{})
	back := deriveComparedPlan(t, d, tx, 3, first, third, swap.Held())
	if placed := placedIDsOf(back); !slices.Equal(placed, []string{"a", "b"}) {
		t.Errorf("the pass that puts the order back places %v, want [a b]", placed)
	}
	writeDerivedPlans(t, tx, []BlockIndexing{swap, back}, []versionRecord{second, third})
	if want := map[string]string{"a": "top 0", "b": "top 1", "c": "top 2"}; !maps.Equal(d.blockPlaces(t), want) {
		t.Errorf("the rows stand at %v, want %v", d.blockPlaces(t), want)
	}
}

// A row an earlier build wrote with no position, in a document marked owed as the position
// migration marks it, takes its position from the reconciliation of the version the index
// already stands at, in the pass whose stand clears the mark. Every other row stands where the
// version holds it, so the pass places that row alone.
func TestAReconciliationPlacesARowWithNoPositionAsItClearsTheMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doc := deriveDocument(alphaPart, bravoPart, charliePart)
	d := newParentDocument(t, parentDatabase(t), "OWED", "owed-md")
	record := d.writeVersion(t, 1, doc.markdown, model.Actor{Kind: "user", ID: "alice"})
	if won, _ := d.indexVersion(t, 1, doc, record); !won {
		t.Fatal("the initial whole index lost its fence")
	}
	if _, err := d.database.Pool.Exec(ctx, `
		update document_blocks set position = null where artifact_id = $1 and block_id = 'b'
	`, d.artifact); err != nil {
		t.Fatal(err)
	}
	if _, err := d.database.Pool.Exec(ctx, `
		insert into document_block_versions (artifact_id, store_owed_at, store_owed_rule) values ($1, now(), $2)
		on conflict (artifact_id) do update
		  set store_owed_at = coalesce(document_block_versions.store_owed_at, excluded.store_owed_at),
		      store_owed_rule = greatest(document_block_versions.store_owed_rule, excluded.store_owed_rule)
	`, d.artifact, BlockIndexMarkingRule); err != nil {
		t.Fatal(err)
	}
	owed := func() bool {
		t.Helper()
		var marked bool
		if err := d.database.Pool.QueryRow(ctx, `
			select store_owed_at is not null from document_block_versions where artifact_id = $1
		`, d.artifact).Scan(&marked); err != nil {
			t.Fatal(err)
		}
		return marked
	}
	if !owed() {
		t.Fatal("the fixture left the document unmarked")
	}
	tx, err := d.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	plan := deriveComparedPlan(t, d, tx, 1, doc, record, BlockIndex{})
	if placed := placedIDsOf(plan); !slices.Equal(placed, []string{"b"}) {
		t.Errorf("the reconciliation places %v, want [b]", placed)
	}
	writeDerivedPlans(t, tx, []BlockIndexing{plan}, []versionRecord{record})
	if want := map[string]string{"a": "top 0", "b": "top 1", "c": "top 2"}; !maps.Equal(d.blockPlaces(t), want) {
		t.Errorf("the rows stand at %v once the mark is paid, want %v", d.blockPlaces(t), want)
	}
	if owed() {
		t.Error("the reconciliation left the document marked")
	}
}

// An edit elsewhere places no reading of a named answered ask whose part_of already names the
// ask: the derived pass weighs the endpoint that part_of holds apart from the row's stored parent
// and position. Four versions are indexed in one transaction after a whole index of the first: an
// edit of r1 (the scan's comparison), the insert of r0 before every block (which moves the
// reading, so the pass places it), and another edit of r1 (the comparison with what that indexing
// queued).
func TestAnEditElsewherePlacesNoReadingOfAnAnsweredAsk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	d := newParentDocument(t, parentDatabase(t), "READS", "reads-md")
	tree, err := pmdoc.Parse(":::requirement{#r1}\nA requirement.\n:::\n\n" +
		"::::ask{#a1}\nWhich transport?\n\n:::reading{#g1}\nThe agent reads the answer as REST.\n:::\n::::\n")
	if err != nil {
		t.Fatalf("parse the first version: %v", err)
	}
	pmdoc.EnsureBlockIDs(tree)
	first := renderTypedTree(t, tree)
	firstRecord := d.writeVersion(t, 1, first.markdown, alice)
	ask := answeredAsk(t, d, "a1", firstRecord.at)
	indexWhole(t, d.database, d, 1, first, firstRecord)
	if parent := d.currentParent(t, "g1"); parent.ToKind != graphstore.KindAsk || parent.ToID != ask {
		t.Fatalf("the whole index left the reading part_of %s/%s, want the answered ask %s", parent.ToKind, parent.ToID, ask)
	}

	requirement := func(words string) {
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.Type == "text" && strings.HasPrefix(node.Text, "A requirement") {
				node.Text = words
			}
			return true
		})
	}
	requirement("A requirement, edited once.")
	second := renderTypedTree(t, tree)
	inserted, err := pmdoc.Parse(":::requirement{#r0}\nAn inserted requirement.\n:::\n")
	if err != nil {
		t.Fatalf("parse the inserted block: %v", err)
	}
	pmdoc.EnsureBlockIDs(inserted)
	tree.Children = append([]*pmdoc.Node{inserted.Children[0]}, tree.Children...)
	third := renderTypedTree(t, tree)
	requirement("A requirement, edited twice.")
	fourth := renderTypedTree(t, tree)
	versionsOf := []typedVersion{second, third, fourth}
	records := make([]versionRecord, len(versionsOf))
	for at, version := range versionsOf {
		records[at] = d.writeVersion(t, at+2, version.markdown, alice)
	}

	tx, err := d.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var queued BlockIndex
	for at, row := range []struct {
		change string
		places bool
	}{
		{"an edit of r1", false},
		{"r0 inserted before every block", true},
		{"another edit of r1", false},
	} {
		number, version := at+2, versionsOf[at]
		derived, err := DeriveBlockIndex(ctx, tx, d.artifact, version.markdown, version.blocks, queued)
		if err != nil {
			t.Fatal(err)
		}
		facts, err := versionFacts(ctx, tx, d.artifact, number, version, writerSources(tx, d.artifact, alice))
		if err != nil {
			t.Fatal(err)
		}
		if facts.askParents["g1"] != ask {
			t.Fatalf("version %d's facts hold the reading under %q, want the answered ask %s", number, facts.askParents["g1"], ask)
		}
		stored, err := ReadIndexedVersion(ctx, tx, d.artifact, number)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := PlanBlocks(ctx, tx, versions.HeadForm, derived, BlockIndexMarkingRule, records[at].at, VersionBlocks{
			ArtifactID: d.artifact, Record: stored, Number: number, At: records[at].at,
			Markdown: version.markdown, Blocks: version.blocks, Located: version.located, Pointers: version.pointers, Typed: facts,
		})
		if err != nil || !plan.Won() {
			t.Fatalf("plan version %d: won %t, %v", number, plan.Won(), err)
		}
		if placed := slices.Contains(plan.placedIDs, "g1"); placed != row.places {
			t.Errorf("after %s, the derived pass of version %d places the answered ask's reading = %t, want %t (placed %v)",
				row.change, number, placed, row.places, placedIDsOf(plan))
		}
		queued = plan.Held()
	}
}
