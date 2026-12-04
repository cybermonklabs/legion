package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// refsUpdate is one row recorded by the clone-local after-update trigger on refs.
type refsUpdate struct {
	FromKind       string
	FromID         string
	ToKind         string
	ToID           string
	XID            string
	ChangedColumns []string
}

// installRefsUpdateTrigger installs in the test's own clone an after-update trigger on refs that
// records each updated row's primary key, transaction id (pg_current_xact_id) and the names of
// every column whose value changed (OLD is distinct from NEW). It verifies the columns of refs
// from pg_attribute first so a future migration adding a column cannot go unnoticed.
func installRefsUpdateTrigger(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select attname from pg_attribute
		where attrelid = 'refs'::regclass and attnum > 0 and not attisdropped
		order by attname
	`)
	if err != nil {
		t.Fatalf("read refs columns: %v", err)
	}
	var gotColumns []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("scan refs column: %v", err)
		}
		gotColumns = append(gotColumns, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate refs columns: %v", err)
	}
	wantColumns := []string{
		"created_at",
		"excerpt_block_id",
		"excerpt_text",
		"excerpt_version",
		"from_id",
		"from_kind",
		"kind",
		"source_seq",
		"to_id",
		"to_kind",
	}
	if !slices.Equal(gotColumns, wantColumns) {
		t.Fatalf("refs columns = %v, want %v; update installRefsUpdateTrigger", gotColumns, wantColumns)
	}

	if _, err := database.Pool.Exec(ctx, `
		create table test_refs_updates (
			seq bigserial primary key,
			from_kind text not null,
			from_id text not null,
			to_kind text not null,
			to_id text not null,
			xid xid8 not null,
			changed_columns text[] not null
		);
		create function test_record_refs_update() returns trigger language plpgsql as $$
		declare
			cols text[] := array[]::text[];
		begin
			if old.from_kind is distinct from new.from_kind then cols := array_append(cols, 'from_kind'); end if;
			if old.from_id is distinct from new.from_id then cols := array_append(cols, 'from_id'); end if;
			if old.to_kind is distinct from new.to_kind then cols := array_append(cols, 'to_kind'); end if;
			if old.to_id is distinct from new.to_id then cols := array_append(cols, 'to_id'); end if;
			if old.kind is distinct from new.kind then cols := array_append(cols, 'kind'); end if;
			if old.created_at is distinct from new.created_at then cols := array_append(cols, 'created_at'); end if;
			if old.source_seq is distinct from new.source_seq then cols := array_append(cols, 'source_seq'); end if;
			if old.excerpt_block_id is distinct from new.excerpt_block_id then cols := array_append(cols, 'excerpt_block_id'); end if;
			if old.excerpt_text is distinct from new.excerpt_text then cols := array_append(cols, 'excerpt_text'); end if;
			if old.excerpt_version is distinct from new.excerpt_version then cols := array_append(cols, 'excerpt_version'); end if;
			insert into test_refs_updates (from_kind, from_id, to_kind, to_id, xid, changed_columns)
			values (new.from_kind, new.from_id, new.to_kind, new.to_id, pg_current_xact_id(), cols);
			return null;
		end $$;
		create trigger test_record_refs_update
			after update on refs for each row
			execute function test_record_refs_update();
	`); err != nil {
		t.Fatalf("install refs update trigger: %v", err)
	}
}

func latestRefsUpdateSeq(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var seq int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(seq), 0) from test_refs_updates`).Scan(&seq); err != nil {
		t.Fatalf("read latest refs update seq: %v", err)
	}
	return seq
}

func refsUpdatesSince(t *testing.T, database *store.Store, afterSeq int64) ([]refsUpdate, int64) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select seq, from_kind, from_id, to_kind, to_id, xid::text, changed_columns
		from test_refs_updates
		where seq > $1
		order by seq
	`, afterSeq)
	if err != nil {
		t.Fatalf("read refs updates after %d: %v", afterSeq, err)
	}
	defer rows.Close()
	last := afterSeq
	var updates []refsUpdate
	for rows.Next() {
		var seq int64
		var u refsUpdate
		if err := rows.Scan(&seq, &u.FromKind, &u.FromID, &u.ToKind, &u.ToID, &u.XID, &u.ChangedColumns); err != nil {
			t.Fatalf("scan refs update: %v", err)
		}
		last = seq
		updates = append(updates, u)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate refs updates: %v", err)
	}
	return updates, last
}

type storedRefRow struct {
	ExcerptBlockID *string
	ExcerptText    *string
	ExcerptVersion *int
	SourceSeq      *int64
}

func readStoredRefs(t *testing.T, database *store.Store, artifactID string) map[refs.Target]storedRefRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select to_kind, to_id, excerpt_block_id, excerpt_text, excerpt_version, source_seq
		from refs
		where from_kind = 'artifact' and from_id = $1
	`, artifactID)
	if err != nil {
		t.Fatalf("read refs of %s: %v", artifactID, err)
	}
	defer rows.Close()
	out := map[refs.Target]storedRefRow{}
	for rows.Next() {
		var target refs.Target
		var row storedRefRow
		if err := rows.Scan(&target.Kind, &target.ID, &row.ExcerptBlockID, &row.ExcerptText, &row.ExcerptVersion, &row.SourceSeq); err != nil {
			t.Fatalf("scan ref of %s: %v", artifactID, err)
		}
		out[target] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate refs of %s: %v", artifactID, err)
	}
	return out
}

func assertStoredExcerptsEqualCut(t *testing.T, database *store.Store, service *Service, artifactID string, version int, requireStamp int) {
	t.Helper()
	ctx := context.Background()
	markdown, blocks, err := service.TextWithBlocks(ctx, artifactID)
	if err != nil {
		t.Fatalf("read document %s: %v", artifactID, err)
	}
	record, err := refs.ReadIndexedVersion(ctx, database.Pool, artifactID, version)
	if err != nil {
		t.Fatalf("read indexed version %d of %s: %v", version, artifactID, err)
	}
	reader := refs.NewReader(ctx, database.Pool, record.Writer, "artifact", artifactID, service.origins)
	want := refs.MentionExcerpts(markdown, blocks, reader.Mentions(markdown), service.origins)
	got := readStoredRefs(t, database, artifactID)
	if len(got) != len(want) {
		t.Fatalf("document %s has %d refs rows, want %d from MentionExcerpts", artifactID, len(got), len(want))
	}
	for target, row := range got {
		if row.ExcerptVersion == nil {
			t.Fatalf("document %s target %v is still owed (excerpt_version null)", artifactID, target)
		}
		if requireStamp > 0 && *row.ExcerptVersion != requireStamp {
			t.Fatalf("document %s target %v excerpt_version = %d, want %d", artifactID, target, *row.ExcerptVersion, requireStamp)
		}
		if row.SourceSeq != nil {
			t.Fatalf("document %s target %v source_seq = %d, want nil (uploadDocumentVersion appends no event)", artifactID, target, *row.SourceSeq)
		}
		expected, ok := want[target]
		if !ok {
			if row.ExcerptBlockID != nil || row.ExcerptText != nil {
				t.Fatalf("document %s target %v stored (%v, %v), want no excerpt", artifactID, target, row.ExcerptBlockID, row.ExcerptText)
			}
			continue
		}
		if row.ExcerptBlockID == nil || *row.ExcerptBlockID != expected.BlockID {
			t.Fatalf("document %s target %v excerpt_block_id = %v, want %q", artifactID, target, row.ExcerptBlockID, expected.BlockID)
		}
		if row.ExcerptText == nil || *row.ExcerptText != expected.Text {
			t.Fatalf("document %s target %v excerpt_text = %v, want %q", artifactID, target, row.ExcerptText, expected.Text)
		}
	}
}

func assertOnlyExcerptColumnsChanged(t *testing.T, contextLabel string, cols []string, wantCutChange bool) {
	t.Helper()
	if !slices.Contains(cols, "excerpt_version") {
		t.Fatalf("%s: changed_columns = %v; want excerpt_version included", contextLabel, cols)
	}
	cutChanged := false
	for _, col := range cols {
		switch col {
		case "excerpt_version":
		case "excerpt_block_id", "excerpt_text":
			cutChanged = true
		default:
			t.Fatalf("%s: unexpected non-excerpt column %q changed (changed_columns = %v)", contextLabel, col, cols)
		}
	}
	if wantCutChange && !cutChanged {
		t.Fatalf("%s: changed_columns = %v; want excerpt_block_id or excerpt_text changed too", contextLabel, cols)
	}
	if !wantCutChange && cutChanged {
		t.Fatalf("%s: changed_columns = %v; want only excerpt_version changed (cut did not change)", contextLabel, cols)
	}
}

func largeListSuffix(items int) string {
	var b strings.Builder
	for i := 1; i <= items; i++ {
		fmt.Fprintf(&b, "- item %d\n", i)
	}
	return b.String()
}

// uploadDocumentVersionErr writes markdown as the document's next version as uploadDocumentVersion
// does, returning any error instead of calling t.Fatalf so a goroutine may call it safely.
func uploadDocumentVersionErr(ctx context.Context, service *Service, artifactID, markdown string) error {
	alice := model.Actor{Kind: "user", ID: "alice"}
	return joinedWrite(service, func(ctx context.Context) error {
		precondition, err := replacementPrecondition(ctx, service, artifactID)
		if err != nil {
			return err
		}
		written, err := service.ReplaceText(ctx, artifactID, markdown, alice, precondition)
		if err != nil {
			return err
		}
		tx, _ := txFromContext(ctx)
		var number int
		if err := tx.QueryRow(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select $1, max(number) + 1, $2, '[{"kind":"user","id":"alice"}]' from artifact_versions where artifact_id = $1
			returning number
		`, artifactID, written).Scan(&number); err != nil {
			return err
		}
		_, write, err := service.IndexDocumentReferences(ctx, artifactID, number, written)
		if err != nil {
			return err
		}
		return causeInWritePhase(ctx, tx, write, graphstore.NoEvent)
	})
}

// A rendered version write touches only the mention rows whose excerpt changed; a large version
// owes each kept row once in the upload request and records it once across both drains in either
// order, with zero writes on a forms replay; an unrendered identical upload owes once and records
// at most once per row across drains.
func TestAVersionAndItsDrainsWriteOnlyTheMentionRowsWhoseExcerptChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	installRefsUpdateTrigger(t, database)

	// 1. Fifty mentions in separate blocks plus an uncited block.
	buildFifty := func(uncited string, editedIdx int, editedBody string) string {
		var b strings.Builder
		b.WriteString(uncited)
		b.WriteString("\n\n")
		for i := 1; i <= 50; i++ {
			if i == editedIdx {
				fmt.Fprintf(&b, "%s dispatch://CORE-%d.\n\n", editedBody, i)
			} else {
				fmt.Fprintf(&b, "Paragraph %d mentions dispatch://CORE-%d.\n\n", i, i)
			}
		}
		return b.String()
	}
	fiftyDoc := writeIndexedDocument(t, database, service, "fifty", buildFifty("Uncited paragraph one.", 0, ""))
	settle(t, database, fiftyDoc)
	seq := latestRefsUpdateSeq(t, database)

	// Version 2: edits only the uncited block (rendered, keys unchanged, no edge moves).
	uploadDocumentVersion(t, database, service, fiftyDoc, buildFifty("Uncited paragraph two.", 0, ""))
	if version := blockIndexAt(t, database, fiftyDoc); version == nil || *version != 2 {
		t.Fatalf("version 2 block index = %v, want rendered at 2", version)
	}
	updates, seq := refsUpdatesSince(t, database, seq)
	if len(updates) != 0 {
		t.Fatalf("version 2 (uncited edit) updated %d refs rows, want 0: %+v", len(updates), updates)
	}
	if freshness := excerptFreshnessOf(t, database, fiftyDoc); freshness == nil || *freshness != 2 {
		t.Fatalf("version 2 freshness = %v, want 2", freshness)
	}

	// Version 3: edits one cited block (CORE-25).
	uploadDocumentVersion(t, database, service, fiftyDoc, buildFifty("Uncited paragraph two.", 25, "Edited paragraph 25 now cites"))
	updates, seq = refsUpdatesSince(t, database, seq)
	if len(updates) != 1 {
		t.Fatalf("version 3 (one cited block edited) updated %d refs rows, want 1: %+v", len(updates), updates)
	}
	u := updates[0]
	if u.FromKind != "artifact" || u.FromID != fiftyDoc || u.ToKind != "issue" || u.ToID != "CORE-25" {
		t.Fatalf("version 3 updated (%s, %s, %s, %s), want (artifact, %s, issue, CORE-25)", u.FromKind, u.FromID, u.ToKind, u.ToID, fiftyDoc)
	}
	assertOnlyExcerptColumnsChanged(t, "version 3 cited edit", u.ChangedColumns, true)
	storedFifty := readStoredRefs(t, database, fiftyDoc)
	for i := 1; i <= 50; i++ {
		target := refs.Target{Kind: "issue", ID: fmt.Sprintf("CORE-%d", i)}
		row, ok := storedFifty[target]
		if !ok {
			t.Fatalf("fiftyDoc missing target %v", target)
		}
		wantStamp := 1
		if i == 25 {
			wantStamp = 3
		}
		if row.ExcerptVersion == nil || *row.ExcerptVersion != wantStamp {
			t.Fatalf("fiftyDoc target %v excerpt_version = %v, want %d", target, row.ExcerptVersion, wantStamp)
		}
	}
	assertStoredExcerptsEqualCut(t, database, service, fiftyDoc, 3, 0)
	if freshness := excerptFreshnessOf(t, database, fiftyDoc); freshness == nil || *freshness != 3 {
		t.Fatalf("version 3 freshness = %v, want 3", freshness)
	}

	// 2. Large version (> 2,000 blocks) with unchanged, changed, new and removed targets, run in
	// both drain orders on twin documents, followed by a forms-queue replay on each.
	largeV1 := "Unchanged block cites dispatch://CORE-101.\n\n" +
		"Original block cites dispatch://CORE-102.\n\n" +
		"Removed block cites dispatch://CORE-103.\n"
	largeV2 := "Unchanged block cites dispatch://CORE-101.\n\n" +
		"Updated block now cites dispatch://CORE-102.\n\n" +
		"Brand new block cites dispatch://CORE-104.\n\n" +
		largeListSuffix(2000)

	type drainOrder struct {
		name      string
		slug      string
		blockPass bool // true: block-index first (Order B); false: excerpt reconciliation first (Order A)
	}
	for _, order := range []drainOrder{
		{name: "Order A (reconcile excerpts then block index)", slug: "large-a", blockPass: false},
		{name: "Order B (block index then reconcile excerpts)", slug: "large-b", blockPass: true},
	} {
		doc := writeIndexedDocument(t, database, service, order.slug, largeV1)
		settle(t, database, doc)
		seq = latestRefsUpdateSeq(t, database)

		// Upload > 2,000-block version 2.
		uploadDocumentVersion(t, database, service, doc, largeV2)
		if version := blockIndexAt(t, database, doc); version != nil {
			t.Fatalf("%s: large version block index = %d, want nil (deferred past %d blocks)", order.name, *version, deferBlockIndexBlocks)
		}
		uploadUpdates, nextSeq := refsUpdatesSince(t, database, seq)
		seq = nextSeq
		kept := []string{"CORE-101", "CORE-102"}
		if len(uploadUpdates) != len(kept) {
			t.Fatalf("%s: large upload updated %d rows, want %d (kept rows only): %+v", order.name, len(uploadUpdates), len(kept), uploadUpdates)
		}
		seenUpload := map[string]int{}
		for _, upd := range uploadUpdates {
			if upd.FromKind != "artifact" || upd.FromID != doc || upd.ToKind != "issue" {
				t.Fatalf("%s: unexpected upload update target %+v", order.name, upd)
			}
			if !slices.Equal(upd.ChangedColumns, []string{"excerpt_version"}) {
				t.Fatalf("%s: upload update for %s changed %v, want only [excerpt_version]", order.name, upd.ToID, upd.ChangedColumns)
			}
			seenUpload[upd.ToID]++
		}
		for _, target := range kept {
			if seenUpload[target] != 1 {
				t.Fatalf("%s: kept target %s updated %d times in upload, want 1", order.name, target, seenUpload[target])
			}
		}

		// Run both drains in the specified order.
		if order.blockPass {
			tick := reconcileBlockIndex(t, service, "")
			if tick.Documents != 1 {
				t.Fatalf("%s: block-index pass indexed %d documents, want 1", order.name, tick.Documents)
			}
			docsRec, _, err := service.ReconcileReferenceExcerpts(ctx)
			if err != nil {
				t.Fatalf("%s: excerpt reconciliation after block index: %v", order.name, err)
			}
			if docsRec != 0 {
				t.Fatalf("%s: excerpt reconciliation recorded %d documents after block index already recorded it, want 0", order.name, docsRec)
			}
		} else {
			docsRec, _, err := service.ReconcileReferenceExcerpts(ctx)
			if err != nil {
				t.Fatalf("%s: excerpt reconciliation: %v", order.name, err)
			}
			if docsRec != 1 {
				t.Fatalf("%s: excerpt reconciliation recorded %d documents, want 1", order.name, docsRec)
			}
			tick := reconcileBlockIndex(t, service, "")
			if tick.Documents != 1 {
				t.Fatalf("%s: block-index pass indexed %d documents, want 1", order.name, tick.Documents)
			}
		}

		drainUpdates, nextSeq := refsUpdatesSince(t, database, seq)
		seq = nextSeq
		byTarget := map[string][]refsUpdate{}
		for _, upd := range drainUpdates {
			if upd.FromKind != "artifact" || upd.FromID != doc || upd.ToKind != "issue" {
				t.Fatalf("%s: unexpected drain update %+v", order.name, upd)
			}
			byTarget[upd.ToID] = append(byTarget[upd.ToID], upd)
		}
		// Kept targets (CORE-101 unchanged, CORE-102 changed) and new target (CORE-104) each get
		// exactly one update across both drains; removed target (CORE-103) was deleted on upload.
		if len(byTarget) != 3 {
			t.Fatalf("%s: drains updated targets %v, want CORE-101, CORE-102, CORE-104", order.name, byTarget)
		}
		for _, id := range []string{"CORE-101", "CORE-102", "CORE-104"} {
			if len(byTarget[id]) != 1 {
				t.Fatalf("%s: target %s updated %d times across both drains, want 1: %+v", order.name, id, len(byTarget[id]), byTarget[id])
			}
		}
		assertOnlyExcerptColumnsChanged(t, order.name+" CORE-101 (unchanged)", byTarget["CORE-101"][0].ChangedColumns, false)
		assertOnlyExcerptColumnsChanged(t, order.name+" CORE-102 (changed)", byTarget["CORE-102"][0].ChangedColumns, true)
		assertOnlyExcerptColumnsChanged(t, order.name+" CORE-104 (new)", byTarget["CORE-104"][0].ChangedColumns, true)
		assertStoredExcerptsEqualCut(t, database, service, doc, 2, 2)
		if freshness := excerptFreshnessOf(t, database, doc); freshness == nil || *freshness != 2 {
			t.Fatalf("%s: freshness after drains = %v, want 2", order.name, freshness)
		}

		// Owe the document to the forms queue again with no version write and replay through the
		// forms drain. Assert the drain actually indexed the document before checking updates.
		if _, err := database.Pool.Exec(ctx, `
			insert into refs_forms_owed (kind, id) values ('artifact', $1::uuid)
			on conflict (kind, id) do update set enqueued_at = now()
		`, doc); err != nil {
			t.Fatalf("%s: owe document to forms queue: %v", order.name, err)
		}
		formsTick := reconcileRefsForms(t, service)
		if formsTick.Documents < 1 {
			t.Fatalf("%s: forms drain indexed %d documents, want >= 1", order.name, formsTick.Documents)
		}
		if _, stillOwed := formsOwedRows(t, database)["artifact "+doc]; stillOwed {
			t.Fatalf("%s: document %s still in refs_forms_owed after forms drain", order.name, doc)
		}
		replayUpdates, nextSeq := refsUpdatesSince(t, database, seq)
		seq = nextSeq
		if len(replayUpdates) != 0 {
			t.Fatalf("%s: forms replay updated %d refs rows, want 0: %+v", order.name, len(replayUpdates), replayUpdates)
		}
		assertStoredExcerptsEqualCut(t, database, service, doc, 2, 2)
	}

	// 3. Unrendered upload (identical markdown replacement): one owe per kept row and at most one
	// record of each row across drains.
	unrenderedV1 := "Alpha cites dispatch://CORE-201.\n\nBeta cites dispatch://CORE-202.\n\nGamma cites dispatch://CORE-203.\n"
	unrenderedDoc := writeIndexedDocument(t, database, service, "unrendered", unrenderedV1)
	settle(t, database, unrenderedDoc)
	var storedV1 string
	if err := database.Pool.QueryRow(ctx, `
		select markdown from artifact_versions where artifact_id = $1 and number = 1
	`, unrenderedDoc).Scan(&storedV1); err != nil {
		t.Fatalf("read stored v1 markdown: %v", err)
	}
	seq = latestRefsUpdateSeq(t, database)

	uploadDocumentVersion(t, database, service, unrenderedDoc, storedV1)
	if version := blockIndexAt(t, database, unrenderedDoc); version != nil {
		t.Fatalf("unrendered upload block index = %d, want nil", *version)
	}
	oweUpdates, seq := refsUpdatesSince(t, database, seq)
	unrenderedTargets := []string{"CORE-201", "CORE-202", "CORE-203"}
	if len(oweUpdates) != len(unrenderedTargets) {
		t.Fatalf("unrendered upload updated %d rows, want %d: %+v", len(oweUpdates), len(unrenderedTargets), oweUpdates)
	}
	seenOwe := map[string]int{}
	for _, upd := range oweUpdates {
		if upd.FromID != unrenderedDoc || !slices.Equal(upd.ChangedColumns, []string{"excerpt_version"}) {
			t.Fatalf("unrendered upload update = %+v, want only excerpt_version on %s", upd, unrenderedDoc)
		}
		seenOwe[upd.ToID]++
	}
	for _, target := range unrenderedTargets {
		if seenOwe[target] != 1 {
			t.Fatalf("unrendered upload owed target %s %d times, want 1", target, seenOwe[target])
		}
	}

	docsRec, _, err := service.ReconcileReferenceExcerpts(ctx)
	if err != nil {
		t.Fatalf("reconcile unrendered doc excerpts: %v", err)
	}
	if docsRec != 1 {
		t.Fatalf("reconcile unrendered doc recorded %d documents, want 1", docsRec)
	}
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
		t.Fatalf("block-index pass for unrendered doc indexed %d documents, want 1", tick.Documents)
	}
	recordUpdates, _ := refsUpdatesSince(t, database, seq)
	seenRecord := map[string]int{}
	for _, upd := range recordUpdates {
		if upd.FromID != unrenderedDoc {
			t.Fatalf("unexpected drain update for %s during unrendered drain: %+v", upd.FromID, upd)
		}
		assertOnlyExcerptColumnsChanged(t, "unrendered drain "+upd.ToID, upd.ChangedColumns, false)
		seenRecord[upd.ToID]++
	}
	for _, target := range unrenderedTargets {
		if seenRecord[target] > 1 || seenRecord[target] != 1 {
			t.Fatalf("unrendered drain recorded target %s %d times, want 1", target, seenRecord[target])
		}
	}
	assertStoredExcerptsEqualCut(t, database, service, unrenderedDoc, 2, 2)
}

// ReconcileReferenceExcerpts records under the document owner's lock and enforces rule 1:
//   - Order 1: a newer large version (> 2,000 blocks) commits after the reconciliation reads the
//     document and before it acquires the owner lock -> rule 1 skips writing anything, leaving
//     excerpt_version null and no freshness row for the older version, and the document is listed
//     again at the newer version for the next pass to record.
//   - Order 2: the reconciliation holds the owner lock inside its recording transaction while a
//     concurrent version write starts -> the version write waits on the owner lock until the
//     reconciliation commits, then writes the newer version's cut and freshness.
func TestTheExcerptReconciliationRecordsUnderTheOwnersLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)

	// Order 1: pause after read, commit a newer > 2,000-block version, release reconciliation.
	doc1 := createOwedDocument(t, database, service, "CORE-1", "", "lock-order-1", "Version one mentions dispatch://CORE-10.\n", "")
	settle(t, database, doc1)
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', 'CORE-10')
	`, doc1); err != nil {
		t.Fatalf("insert owed mention for doc1: %v", err)
	}

	readPaused := make(chan struct{})
	releaseRead := make(chan struct{})
	var pauseReadOnce sync.Once
	service.afterExcerptRead = func(artifactID string) {
		if artifactID != doc1 {
			return
		}
		pauseReadOnce.Do(func() {
			close(readPaused)
			<-releaseRead
		})
	}

	type reconcileResult struct {
		documents int
		full      bool
		err       error
	}
	reconcileDone := make(chan reconcileResult, 1)
	go func() {
		docs, full, err := service.ReconcileReferenceExcerpts(ctx)
		reconcileDone <- reconcileResult{documents: docs, full: full, err: err}
	}()

	select {
	case <-readPaused:
	case <-time.After(15 * time.Second):
		t.Fatal("reconciliation did not reach afterExcerptRead within 15s")
	}

	// Commit a newer version of > 2,000 blocks so its mention stays owed at version 2.
	doc1V2 := "Version two updated text mentions dispatch://CORE-10.\n\n" + largeListSuffix(2000)
	uploadDocumentVersion(t, database, service, doc1, doc1V2)
	if version := blockIndexAt(t, database, doc1); version != nil {
		t.Fatalf("doc1 version 2 block index = %d, want nil (large deferred version)", *version)
	}

	close(releaseRead)
	res1 := <-reconcileDone
	service.afterExcerptRead = nil

	if res1.err != nil {
		t.Fatalf("Order 1 reconciliation failed: %v", res1.err)
	}
	if res1.documents != 0 {
		t.Fatalf("Order 1 reconciliation recorded %d documents, want 0 (rule 1 skipped stale read)", res1.documents)
	}
	if version := excerptVersionOf(t, database, doc1); version != nil {
		t.Fatalf("Order 1 excerpt_version = %d, want nil (still owed)", *version)
	}
	if freshness := excerptFreshnessOf(t, database, doc1); freshness != nil {
		t.Fatalf("Order 1 freshness = %d, want nil (no freshness row for older version)", *freshness)
	}
	drifted, err := refs.DriftedExcerptsAt(ctx, database.Pool, 20, nil)
	if err != nil {
		t.Fatalf("list drifted excerpts after Order 1: %v", err)
	}
	if len(drifted) != 1 || drifted[0].FromID != doc1 || drifted[0].Version != 2 {
		t.Fatalf("DriftedExcerptsAt = %+v, want [{FromID:%s Version:2}]", drifted, doc1)
	}

	// Subsequent pass records version 2's cut.
	docsAfter, _, err := service.ReconcileReferenceExcerpts(ctx)
	if err != nil {
		t.Fatalf("subsequent reconciliation after Order 1: %v", err)
	}
	if docsAfter != 1 {
		t.Fatalf("subsequent reconciliation recorded %d documents, want 1", docsAfter)
	}
	assertStoredExcerptsEqualCut(t, database, service, doc1, 2, 2)
	if freshness := excerptFreshnessOf(t, database, doc1); freshness == nil || *freshness != 2 {
		t.Fatalf("doc1 freshness after subsequent pass = %v, want 2", freshness)
	}

	// Order 2: pause inside recording transaction after lockArtifactOwner, launch concurrent
	// version write, verify it waits on the owner lock, then release reconciliation.
	doc2 := createOwedDocument(t, database, service, "CORE-1", "", "lock-order-2", "Version one cites dispatch://CORE-20.\n", "")
	settle(t, database, doc2)
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', 'CORE-20')
	`, doc2); err != nil {
		t.Fatalf("insert owed mention for doc2: %v", err)
	}

	lockHeld := make(chan struct{})
	releaseLock := make(chan struct{})
	var pauseLockOnce sync.Once
	service.afterExcerptLock = func(artifactID string) {
		if artifactID != doc2 {
			return
		}
		pauseLockOnce.Do(func() {
			close(lockHeld)
			<-releaseLock
		})
	}

	reconcile2Done := make(chan reconcileResult, 1)
	go func() {
		docs, full, err := service.ReconcileReferenceExcerpts(ctx)
		reconcile2Done <- reconcileResult{documents: docs, full: full, err: err}
	}()

	select {
	case <-lockHeld:
	case <-time.After(15 * time.Second):
		t.Fatal("reconciliation did not reach afterExcerptLock within 15s")
	}

	writeDone := make(chan error, 1)
	go func() {
		writeDone <- uploadDocumentVersionErr(ctx, service, doc2, "Version two cites dispatch://CORE-20.\n")
	}()

	owner := store.IssueOwner("CORE-1")
	testwait.Until(t, "the concurrent version write to wait on CORE-1's owner lock", func() (int, bool) {
		select {
		case err := <-writeDone:
			t.Fatalf("the version write returned (%v) before waiting on %s %s's owner lock", err, owner.Kind, owner.Key)
		default:
		}
		var waiting int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from pg_locks
			where locktype = 'advisory' and not granted and objsubid = 2
				and database = (select oid from pg_database where datname = current_database())
				and classid = ($2::bigint & 4294967295)::oid
				and objid = (hashtext($1)::bigint & 4294967295)::oid
		`, owner.LockKey(), int64(store.OwnerLockNamespace)).Scan(&waiting); err != nil {
			t.Fatalf("read waiters on %s %s's owner lock: %v", owner.Kind, owner.Key, err)
		}
		return waiting, waiting > 0
	})
	select {
	case err := <-writeDone:
		t.Fatalf("the version write completed (%v) while afterExcerptLock still held the owner lock", err)
	default:
	}

	close(releaseLock)
	res2 := <-reconcile2Done
	service.afterExcerptLock = nil
	if res2.err != nil {
		t.Fatalf("Order 2 reconciliation failed: %v", res2.err)
	}
	if res2.documents != 1 {
		t.Fatalf("Order 2 reconciliation recorded %d documents, want 1 (committed before version write)", res2.documents)
	}
	if err := <-writeDone; err != nil {
		t.Fatalf("Order 2 concurrent version write failed: %v", err)
	}
	settle(t, database, doc2)

	assertStoredExcerptsEqualCut(t, database, service, doc2, 2, 2)
	if freshness := excerptFreshnessOf(t, database, doc2); freshness == nil || *freshness != 2 {
		t.Fatalf("doc2 freshness after Order 2 = %v, want 2", freshness)
	}
}
