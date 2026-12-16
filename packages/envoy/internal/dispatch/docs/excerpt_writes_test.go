package docs

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

// baseGrammar is the grammar of the unstamped versions these tests write.
const baseGrammar = false

// refsUpdate is one row recorded by the clone-local after-update trigger on refs.
type refsUpdate struct {
	FromKind       string
	FromID         string
	ToKind         string
	ToID           string
	ChangedColumns []string
}

// installRefsUpdateTrigger installs in the test's own clone an after-update trigger on refs that
// records each updated row's primary key and the names of every column whose value changed (OLD is
// distinct from NEW). It verifies the columns of refs from pg_attribute first so a future
// migration adding a column cannot go unnoticed.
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
			insert into test_refs_updates (from_kind, from_id, to_kind, to_id, changed_columns)
			values (new.from_kind, new.from_id, new.to_kind, new.to_id, cols);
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
		select seq, from_kind, from_id, to_kind, to_id, changed_columns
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
		if err := rows.Scan(&seq, &u.FromKind, &u.FromID, &u.ToKind, &u.ToID, &u.ChangedColumns); err != nil {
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
	markdown, blocks, _, err := service.TextWithBlocks(ctx, artifactID)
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
	var publication *int64
	if err := database.Pool.QueryRow(ctx, `
		select min(id) from events
		where type = 'references.published' and payload->>'artifact_id' = $1
	`, artifactID).Scan(&publication); err != nil {
		t.Fatalf("read the first late publication of %s: %v", artifactID, err)
	}
	for target := range want {
		if _, ok := got[target]; !ok {
			t.Fatalf("document %s has no refs row for %v, which MentionExcerpts cuts an excerpt for", artifactID, target)
		}
	}
	for target, row := range got {
		if row.ExcerptVersion == nil {
			t.Fatalf("document %s target %v is still owed (excerpt_version null)", artifactID, target)
		}
		if requireStamp > 0 && *row.ExcerptVersion != requireStamp {
			t.Fatalf("document %s target %v excerpt_version = %d, want %d", artifactID, target, *row.ExcerptVersion, requireStamp)
		}
		if (row.SourceSeq == nil) != (publication == nil) ||
			row.SourceSeq != nil && *row.SourceSeq != *publication {
			t.Fatalf("document %s target %v source_seq = %v, want its first late publication %v (nil before a drain)", artifactID, target, row.SourceSeq, publication)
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

// A rendered version write touches only the mention rows whose excerpt changed. A large version,
// with no process of the release before in the fleet, owes its document in one row
// (refs.OweExcerpts) and writes no mention row in the upload request; its drains, in either order,
// write the row whose excerpt changed and the new edge once each and the unchanged row not at all,
// with zero writes on a forms replay. An unrendered identical upload writes no mention row, and
// neither do its drains: every cut is the one each row holds. Each owed row is gone once the
// drains record the version. TestALargeVersionWritesNoMentionRowAndItsDrainsOnlyTheChangedOnes
// holds large versions of its own beside a process of the release before, which also sets every
// row null.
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
	seq := latestRefsUpdateSeq(t, database)
	fiftyDoc := writeIndexedDocument(t, database, service, "fifty", buildFifty("Uncited paragraph one.", 0, ""))
	settle(t, database, fiftyDoc)
	creationUpdates, seq := refsUpdatesSince(t, database, seq)
	if len(creationUpdates) != 0 {
		t.Fatalf("ready creation updated %d refs rows, want 0: computed excerpts belong in the insert: %+v", len(creationUpdates), creationUpdates)
	}
	assertStoredExcerptsEqualCut(t, database, service, fiftyDoc, 1, 1)
	if freshness := excerptFreshnessOf(t, database, fiftyDoc); freshness == nil || *freshness != 1 {
		t.Fatalf("ready creation freshness = %v, want 1", freshness)
	}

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
	updates, _ = refsUpdatesSince(t, database, seq)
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
		largeListSuffix(deferBlockIndexBlocks)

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
		if len(uploadUpdates) != 0 {
			t.Fatalf("%s: large upload updated %d rows, want none: it owes the document in one row: %+v", order.name, len(uploadUpdates), uploadUpdates)
		}
		if owed := owedVersionOfDocument(t, database, doc); owed != 2 {
			t.Fatalf("%s: large upload left the owed row at %d, want 2", order.name, owed)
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
		// These fixtures append no version event. The drain publishes all three surviving
		// mentions, changing source_seq alone, separately from each changed excerpt's update.
		var excerptUpdates []refsUpdate
		published := map[string]bool{}
		for _, update := range drainUpdates {
			if slices.Equal(update.ChangedColumns, []string{"source_seq"}) {
				if update.FromKind != "artifact" || update.FromID != doc ||
					update.ToKind != "issue" || published[update.ToID] {
					t.Fatalf("%s: unexpected publication update %+v", order.name, update)
				}
				published[update.ToID] = true
			} else {
				excerptUpdates = append(excerptUpdates, update)
			}
		}
		for _, target := range []string{"CORE-101", "CORE-102", "CORE-104"} {
			if !published[target] {
				t.Fatalf("%s: drain did not publish %s: %v", order.name, target, published)
			}
		}
		if len(published) != 3 {
			t.Fatalf("%s: published targets = %v, want exactly three", order.name, published)
		}
		drainUpdates = excerptUpdates
		byTarget := map[string][]refsUpdate{}
		for _, upd := range drainUpdates {
			if upd.FromKind != "artifact" || upd.FromID != doc || upd.ToKind != "issue" {
				t.Fatalf("%s: unexpected drain update %+v", order.name, upd)
			}
			byTarget[upd.ToID] = append(byTarget[upd.ToID], upd)
		}
		// The changed target (CORE-102) and the new one (CORE-104) each get exactly one update
		// across both drains; the unchanged one (CORE-101) none, and the removed one (CORE-103) was
		// deleted on upload.
		if len(byTarget) != 2 {
			t.Fatalf("%s: drains updated targets %v, want CORE-102 and CORE-104", order.name, byTarget)
		}
		for _, id := range []string{"CORE-102", "CORE-104"} {
			if len(byTarget[id]) != 1 {
				t.Fatalf("%s: target %s updated %d times across both drains, want 1: %+v", order.name, id, len(byTarget[id]), byTarget[id])
			}
		}
		assertOnlyExcerptColumnsChanged(t, order.name+" CORE-102 (changed)", byTarget["CORE-102"][0].ChangedColumns, true)
		assertOnlyExcerptColumnsChanged(t, order.name+" CORE-104 (new)", byTarget["CORE-104"][0].ChangedColumns, true)
		assertStoredExcerptsEqualCut(t, database, service, doc, 2, 0)
		if row := readStoredRefs(t, database, doc)[refs.Target{Kind: "issue", ID: "CORE-101"}]; row.ExcerptVersion == nil || *row.ExcerptVersion != 1 {
			t.Fatalf("%s: the unchanged CORE-101 is stamped %v after the drains, want 1, the version that wrote it", order.name, row.ExcerptVersion)
		}
		if freshness := excerptFreshnessOf(t, database, doc); freshness == nil || *freshness != 2 {
			t.Fatalf("%s: freshness after drains = %v, want 2", order.name, freshness)
		}
		if owed := owedVersionOfDocument(t, database, doc); owed != 0 {
			t.Fatalf("%s: owed row after drains = %d, want none", order.name, owed)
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
		replayUpdates, _ := refsUpdatesSince(t, database, seq)
		if len(replayUpdates) != 0 {
			t.Fatalf("%s: forms replay updated %d refs rows, want 0: %+v", order.name, len(replayUpdates), replayUpdates)
		}
		assertStoredExcerptsEqualCut(t, database, service, doc, 2, 0)
	}

	// 3. An unrendered upload with identical markdown owes the document in one row and writes
	// no mention row. Its drains keep every cut and publish each still-unlisted source_seq.
	unrenderedV1 := "Alpha cites dispatch://CORE-201.\n\nBeta cites dispatch://CORE-202.\n\nGamma cites dispatch://CORE-203.\n"
	unrenderedDoc := writeIndexedDocument(t, database, service, "unrendered", unrenderedV1)
	settle(t, database, unrenderedDoc)
	storedV1 := storedVersionMarkdown(t, database, unrenderedDoc, 1)
	seq = latestRefsUpdateSeq(t, database)

	uploadDocumentVersion(t, database, service, unrenderedDoc, storedV1)
	if version := blockIndexAt(t, database, unrenderedDoc); version != nil {
		t.Fatalf("unrendered upload block index = %d, want nil", *version)
	}
	oweUpdates, seq := refsUpdatesSince(t, database, seq)
	if len(oweUpdates) != 0 {
		t.Fatalf("unrendered upload updated %d rows, want none: it owes the document in one row: %+v", len(oweUpdates), oweUpdates)
	}
	if owed := owedVersionOfDocument(t, database, unrenderedDoc); owed != 2 {
		t.Fatalf("unrendered upload left the owed row at %d, want 2", owed)
	}
	for _, target := range []string{"CORE-201", "CORE-202", "CORE-203"} {
		stored, err := refs.StoredExcerpts(ctx, database.Pool, model.Actor{}, "issue", target)
		if err != nil {
			t.Fatalf("read the stored excerpts of %s: %v", target, err)
		}
		if excerpt, ok := stored[unrenderedDoc]; ok {
			t.Fatalf("while the unrendered upload is owed %s is served %+v, want the document's name", target, excerpt)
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
	if len(recordUpdates) != 3 {
		t.Fatalf("the unrendered upload's drains updated %d rows, want three publications: %+v", len(recordUpdates), recordUpdates)
	}
	publishedTargets := make([]string, 0, len(recordUpdates))
	for _, update := range recordUpdates {
		if update.FromKind != "artifact" || update.FromID != unrenderedDoc || update.ToKind != "issue" ||
			!slices.Equal(update.ChangedColumns, []string{"source_seq"}) {
			t.Fatalf("unrendered drain changed more than a mention's publication position: %+v", update)
		}
		publishedTargets = append(publishedTargets, update.ToID)
	}
	slices.Sort(publishedTargets)
	if !slices.Equal(publishedTargets, []string{"CORE-201", "CORE-202", "CORE-203"}) {
		t.Fatalf("unrendered drain published targets %v, want CORE-201, CORE-202 and CORE-203", publishedTargets)
	}
	assertStoredExcerptsEqualCut(t, database, service, unrenderedDoc, 2, 1)
	if freshness := excerptFreshnessOf(t, database, unrenderedDoc); freshness == nil || *freshness != 2 {
		t.Fatalf("unrendered doc freshness after drains = %v, want 2", freshness)
	}
	if owed := owedVersionOfDocument(t, database, unrenderedDoc); owed != 0 {
		t.Fatalf("unrendered doc owed row after drains = %d, want none", owed)
	}
}

// owedVersionOfDocument is the version reference_excerpt_owed holds for document, 0 where it holds
// no row.
func owedVersionOfDocument(t *testing.T, database *store.Store, document string) int {
	t.Helper()
	var version int
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(max(version), 0) from reference_excerpt_owed where artifact_id = $1::uuid
	`, document).Scan(&version); err != nil {
		t.Fatalf("read the owed row of %s: %v", document, err)
	}
	return version
}

// signingKeyFingerprints parses the key shared by registerProcess and the earlier-build fixtures:
// processestest.MainProcessSigningKey, which the upgraded fixture's process holds too, so
// processes.Register admits these processes beside one another.
func signingKeyFingerprints(t *testing.T) []string {
	t.Helper()
	keys, err := auth.ParseSigningKeys(processestest.MainProcessSigningKey)
	if err != nil {
		t.Fatalf("parse signing key %q: %v", processestest.MainProcessSigningKey, err)
	}
	return keys.Fingerprints()
}

// registerProcessOwingExcerptsByRow writes the registry row of a live server process of an earlier
// build: it writes no row in server_process_excerpts_owed_by_document (processes.ExcerptsOwedByRow).
// It holds the commit, signing keys, document schema, owner lock protocol and Legion state intake
// of the test's own process (blockIndexProcess, an unstamped build), so it changes nothing else a
// write reads, and its heartbeat lies an hour ahead, so it stays live for the test.
func registerProcessOwingExcerptsByRow(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into server_processes (instance, commit, signing_keys, schema_version, schema_creatable, owner_lock_protocol, legion_state_intake, heartbeat_at)
		values (gen_random_uuid(), '', $1, $2, $3, $4, $5, now() + interval '1 hour')`,
		signingKeyFingerprints(t), pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol, processes.LegionStateIntake); err != nil {
		t.Fatalf("register a process of the release before the owed row: %v", err)
	}
}

// The check that a version too large to cut writes no mention row and its drains write only the
// rows whose excerpt changed (dispatch://INFRA-7808/artifact/verification-md#b-cf-large-once, in
// docs), on both a fresh head database (absent server_processes.excerpts_owed_by_document) and a
// database upgraded from main 8684184e's original 20261205112557 migration where main's code
// registered a process before the head's carry migration ran. On each schema, one database is
// served by a real registered head process alone; the other holds a live earlier build beside it:
// on the fresh schema a process that registers no server_process_excerpts_owed_by_document row,
// on the upgraded schema main's pre-upgrade process, whose old column is true and which has no
// registration-table row. On each, a document of 2,052 blocks, 50 of them each citing one issue,
// is written through the upload path (writeIndexedDocument) and drained, then two more versions of
// more than 2,000 blocks are uploaded (uploadDocumentVersion), each followed by both drains:
// version 2 changes no excerpt, its drains the reconciliation and then the block-index pass;
// version 3 rewrites the paragraph citing CORE-107, its drains in the other order. The updates of
// refs are the rows a clone-local trigger records (installRefsUpdateTrigger).
//
// Alone, each upload updates no row of refs and holds the document's owed row at its version;
// version 2's drains update none, and version 3's update the one row, once, with its excerpt.
// Beside an earlier build (or main's column-only registration), each upload sets the 50 rows null,
// as that release's does, and the drains write them again. On every side, every target is answered
// alike (refs.StoredExcerpts, the read of the references routes), by its text: the document's name
// between an upload and its drains, and the cut of the version once they ran, every row holding it
// (assertStoredExcerptsEqualCut), the freshness at the version and the owed row gone.
//
// Negative control: with admit writing no server_process_excerpts_owed_by_document row, the head
// process's registration fails on that missing row (registerProcess) before any upload, and
// without that check the check of fleetOwesExcerptsByRow fails on the database served alone, also
// before any upload; with replaceVersionRefs queuing refs.ClearExcerpts whatever
// fleetOwesExcerptsByRow answers, the uploads on the database served alone update 50 rows each;
// with it never queuing refs.ClearExcerpts, the uploads beside an earlier build update none and
// leave every row stamped.
func TestALargeVersionWritesNoMentionRowAndItsDrainsOnlyTheChangedOnes(t *testing.T) {
	t.Parallel()
	for _, schema := range []struct {
		name  string
		open  func(t testing.TB) *store.Store
		sides []*largeVersionSide
	}{
		{
			name: "fresh head schema",
			open: storetest.Open,
			sides: []*largeVersionSide{
				{name: "served by this build alone", stage: func(t *testing.T, database *store.Store) {
					registerProcess(t, database, "")
				}},
				{name: "beside a process of the release before", byRow: true, stage: func(t *testing.T, database *store.Store) {
					registerProcess(t, database, "")
					registerProcessOwingExcerptsByRow(t, database)
				}},
			},
		},
		{
			name: "upgraded from original 20261205112557",
			open: func(t testing.TB) *store.Store {
				t.Helper()
				return storetest.OpenFrom(t, processestest.UpgradedFromMain8684184eKey, processestest.MigrateUpgradedFromMain8684184e)
			},
			sides: []*largeVersionSide{
				{name: "served by this build alone", stage: func(t *testing.T, database *store.Store) {
					processestest.DeregisterMainProcess(t, database)
					registerProcess(t, database, "")
				}},
				{name: "beside main's column-only registered process", byRow: true, stage: func(t *testing.T, database *store.Store) {
					processestest.SetMainProcessHeartbeat(t, database, time.Hour)
					registerProcess(t, database, "")
				}},
			},
		},
	} {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			largeVersionsOnEachSide(t, schema.open, schema.sides)
		})
	}
}

// largeVersionSide is one database of TestALargeVersionWritesNoMentionRowAndItsDrainsOnlyTheChangedOnes:
// stage registers its fleet, byRow is whether that fleet owes excerpts by row
// (fleetOwesExcerptsByRow), and the other fields are what the test writes there.
type largeVersionSide struct {
	name     string
	byRow    bool
	stage    func(t *testing.T, database *store.Store)
	database *store.Store
	service  *Service
	doc      string
	seq      int64
}

// largeVersionsOnEachSide is TestALargeVersionWritesNoMentionRowAndItsDrainsOnlyTheChangedOnes on
// one schema: on a database of open for each side, which the side stages, it writes the three
// versions and runs their drains, and checks each side's writes and that the sides answer alike.
func largeVersionsOnEachSide(t *testing.T, open func(t testing.TB) *store.Store, sides []*largeVersionSide) {
	ctx := context.Background()
	const mentions = 50
	targets := make([]string, mentions)
	for i := range targets {
		targets[i] = fmt.Sprintf("CORE-%d", 101+i)
	}
	build := func(uncited string, rewritten string) string {
		var b strings.Builder
		b.WriteString(uncited + "\n\n")
		for _, target := range targets {
			if target == rewritten {
				fmt.Fprintf(&b, "Rewritten paragraph now cites dispatch://%s.\n\n", target)
			} else {
				fmt.Fprintf(&b, "Paragraph cites dispatch://%s.\n\n", target)
			}
		}
		return b.String() + largeListSuffix(deferBlockIndexBlocks)
	}
	v1 := build("Uncited paragraph one.", "")
	alone := sides[0]

	// answers is what the references routes serve of each target for the side's document: its
	// excerpt's text, "" for the document's name. Block ids are drawn per document, so sides are
	// compared by text.
	answers := func(s *largeVersionSide) map[string]string {
		t.Helper()
		served := make(map[string]string, len(targets))
		for _, target := range targets {
			stored, err := refs.StoredExcerpts(ctx, s.database.Pool, model.Actor{}, "issue", target)
			if err != nil {
				t.Fatalf("%s: read the stored excerpts of %s: %v", s.name, target, err)
			}
			served[target] = stored[s.doc].Text
		}
		return served
	}
	answersAlike := func(step string) map[string]string {
		t.Helper()
		ours := answers(alone)
		for _, other := range sides[1:] {
			if got := answers(other); !maps.Equal(ours, got) {
				t.Errorf("after %s the databases answer apart: %s %v, %s %v", step, alone.name, ours, other.name, got)
			}
		}
		return ours
	}
	drain := func(s *largeVersionSide, blockFirst bool) {
		t.Helper()
		reconcile := func() {
			if _, _, err := s.service.ReconcileReferenceExcerpts(ctx); err != nil {
				t.Fatalf("%s: reconcile the excerpts: %v", s.name, err)
			}
		}
		index := func() {
			if tick := reconcileBlockIndex(t, s.service, ""); tick.Documents != 1 {
				t.Fatalf("%s: the block-index pass indexed %d documents, want 1", s.name, tick.Documents)
			}
		}
		if blockFirst {
			index()
			reconcile()
		} else {
			reconcile()
			index()
		}
	}

	for _, s := range sides {
		s.database = open(t)
		s.service = blockIndexServiceOn(t, s.database)
		installRefsUpdateTrigger(t, s.database)
		s.stage(t, s.database)
		if got, err := fleetOwesExcerptsByRow(ctx, s.database.Pool); err != nil || got != s.byRow {
			t.Fatalf("%s: fleetOwesExcerptsByRow = %t (%v), want %t", s.name, got, err, s.byRow)
		}
		s.doc = writeIndexedDocument(t, s.database, s.service, "large-fifty", v1)
		settle(t, s.database, s.doc)
		if version := blockIndexAt(t, s.database, s.doc); version != nil {
			t.Fatalf("%s: version 1's block index = %d, want nil (deferred past %d blocks)", s.name, *version, deferBlockIndexBlocks)
		}
		drain(s, false)
		assertStoredExcerptsEqualCut(t, s.database, s.service, s.doc, 1, 1)
	}
	for target, answer := range answersAlike("version 1's drains") {
		if answer == "" {
			t.Fatalf("after version 1's drains %s is answered with the document's name, want its paragraph", target)
		}
	}

	for _, step := range []struct {
		name       string
		number     int
		markdown   string
		changed    []string
		blockFirst bool
	}{
		{"version 2, which changes no excerpt", 2, build("Uncited paragraph two.", ""), nil, false},
		{"version 3, which rewrites the paragraph citing CORE-107", 3, build("Uncited paragraph two.", "CORE-107"), []string{"CORE-107"}, true},
	} {
		for _, s := range sides {
			s.seq = latestRefsUpdateSeq(t, s.database)
			uploadDocumentVersion(t, s.database, s.service, s.doc, step.markdown)
			if version := blockIndexAt(t, s.database, s.doc); version != nil {
				t.Fatalf("%s: %s's block index = %d, want nil (deferred past %d blocks)", s.name, step.name, *version, deferBlockIndexBlocks)
			}
			var updates []refsUpdate
			updates, s.seq = refsUpdatesSince(t, s.database, s.seq)
			if owed := owedVersionOfDocument(t, s.database, s.doc); owed != step.number {
				t.Errorf("%s: after %s the owed row holds %d, want %d", s.name, step.name, owed, step.number)
			}
			if !s.byRow {
				if len(updates) != 0 {
					t.Errorf("%s: %s updated %d rows of refs, want none: it owes the document in one row: %+v", s.name, step.name, len(updates), updates)
				}
				continue
			}
			if len(updates) != mentions {
				t.Errorf("%s: %s updated %d rows of refs, want each of its %d mentions set null, as the release before does", s.name, step.name, len(updates), mentions)
			}
			for target, row := range readStoredRefs(t, s.database, s.doc) {
				if row.ExcerptVersion != nil {
					t.Errorf("%s: after %s the mention of %v is stamped %d, want it owed", s.name, step.name, target, *row.ExcerptVersion)
				}
			}
		}
		for target, answer := range answersAlike(step.name + ", before its drains") {
			if answer != "" {
				t.Errorf("after %s, before its drains, %s is answered with %q, want the document's name", step.name, target, answer)
			}
		}

		for _, s := range sides {
			drain(s, step.blockFirst)
			updates, next := refsUpdatesSince(t, s.database, s.seq)
			s.seq = next
			want := len(step.changed)
			if s.byRow {
				want = mentions
			}
			if len(updates) != want {
				t.Errorf("%s: the drains of %s updated %d rows of refs, want %d: %+v", s.name, step.name, len(updates), want, updates)
			}
			if !s.byRow {
				for _, update := range updates {
					if !slices.Contains(step.changed, update.ToID) {
						t.Errorf("%s: the drains of %s wrote the mention of %s, whose excerpt did not change", s.name, step.name, update.ToID)
						continue
					}
					assertOnlyExcerptColumnsChanged(t, s.name+" "+update.ToID, update.ChangedColumns, true)
				}
			}
			assertStoredExcerptsEqualCut(t, s.database, s.service, s.doc, step.number, 0)
			if freshness := excerptFreshnessOf(t, s.database, s.doc); freshness == nil || *freshness != step.number {
				t.Errorf("%s: after the drains of %s the freshness is %v, want %d", s.name, step.name, freshness, step.number)
			}
			if owed := owedVersionOfDocument(t, s.database, s.doc); owed != 0 {
				t.Errorf("%s: after the drains of %s the owed row holds %d, want none", s.name, step.name, owed)
			}
		}
		for target, answer := range answersAlike("the drains of " + step.name) {
			if answer == "" {
				t.Errorf("after the drains of %s %s is answered with the document's name, want its paragraph", step.name, target)
			}
		}
	}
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
		err       error
	}
	reconcileDone := make(chan reconcileResult, 1)
	go func() {
		docs, _, err := service.ReconcileReferenceExcerpts(ctx)
		reconcileDone <- reconcileResult{documents: docs, err: err}
	}()

	testwait.Receive(t, "the reconciliation to reach afterExcerptRead", readPaused)

	// Commit a newer version of > 2,000 blocks so its mention stays owed at version 2.
	doc1V2 := "Version two updated text mentions dispatch://CORE-10.\n\n" + largeListSuffix(deferBlockIndexBlocks)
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
		docs, _, err := service.ReconcileReferenceExcerpts(ctx)
		reconcile2Done <- reconcileResult{documents: docs, err: err}
	}()

	testwait.Receive(t, "the reconciliation to reach afterExcerptLock, holding the owner lock", lockHeld)

	writeDone := make(chan error, 1)
	go func() {
		writeDone <- uploadDocumentVersionErr(service, doc2, "Version two cites dispatch://CORE-20.\n")
	}()

	waitForHeldOwnerLock(t, service, store.IssueOwner("CORE-1"), writeDone)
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

// Reconciliation cuts live text but stamps each excerpt at the stored version. A newer math
// writer's literal dollars re-render bare here, so that cut is omitted rather than served as a
// formula. A dollar-free mention is still served, and neither mention remains owed.
func TestExcerptReconciliationOmitsCutsThatReadApartFromTheirVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	const live = "Costs $x$; see dispatch://CORE-1.\n\nPlain cites dispatch://CORE-2.\n"
	const stored = "Costs \\$x\\$; see dispatch://CORE-1.\n\nPlain cites dispatch://CORE-2.\n"
	document := createOwedDocument(t, database, service, "CORE-1", "", "literal-dollar-excerpts", live, stored)
	settle(t, database, document)
	citeCoreIssuesAtStamp(t, database, document, pmdoc.MathRendererVersion+1)
	if markdown, _, math, err := service.TextWithBlocks(ctx, document); err != nil || math || markdown != live {
		t.Fatalf("the live tree serves %q in math %t (%v), want literal dollars in the base grammar", markdown, math, err)
	}
	requireDollarCutLeftOutAtVersionOne(t, database, service, document)
}

// The excerpt reconciliation records a read holding the listed version's own bytes although the
// version's stamp reads them in the other grammar, and leaves out each cut that reads apart in
// the version's grammar. The room was written on a build that creates no math, so its text
// `Costs $x$` is text in the base grammar, and version 1 stores the same bytes, stamped this
// build's math renderer, where `$x$` is a formula. The read is the version's text by its bytes
// (readsListedVersion), so the document is recorded at version 1 rather than deferred; the cut of
// CORE-1's mention holds `$x$`, which reads apart in the two grammars, so it is left out
// (dropExcerptsReadingApart), and CORE-2's dollar-free cut is recorded.
//
// With the gate in recordReconciledExcerpts reverted to holdsRendering, the stored bytes read by
// their math stamp are the formula x and the cut in the base grammar is text, so holdsRendering
// answers false (readsAs renders the two in two grammars), the record answers excerptReadMismatch
// and the pass defers the document: it records no document, the first thing
// requireDollarCutLeftOutAtVersionOne refuses.
func TestExcerptReconciliationRecordsAReadOfItsVersionsBytesInTheOtherGrammar(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	const live = "Costs $x$; see dispatch://CORE-1.\n\nPlain cites dispatch://CORE-2.\n"
	document := createOwedDocument(t, database, service, "CORE-1", "", "equal-dollar-excerpts", live, live)
	settle(t, database, document)
	stamp := pmdoc.MathRendererVersion
	citeCoreIssuesAtStamp(t, database, document, stamp)
	markdown, _, math, err := service.TextWithBlocks(ctx, document)
	if err != nil || math || markdown != live || !pmdoc.ReadsApart(markdown, math, pmdoc.StampReadsMath(&stamp)) {
		t.Fatalf("the live tree serves %q in math %t (%v), want version 1's bytes in the base grammar, which its math stamp reads apart", markdown, math, err)
	}
	requireDollarCutLeftOutAtVersionOne(t, database, service, document)
}

// citeCoreIssuesAtStamp stamps version 1 of document renderer and gives the document its two
// mentions, of CORE-1 and CORE-2, owed their excerpts.
func citeCoreIssuesAtStamp(t *testing.T, database *store.Store, document string, renderer int) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		update artifact_versions set renderer_version = $2 where artifact_id = $1 and number = 1
	`, document, renderer); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id)
		values ('artifact', $1, 'issue', 'CORE-1'), ('artifact', $1, 'issue', 'CORE-2')
	`, document); err != nil {
		t.Fatal(err)
	}
}

// requireDollarCutLeftOutAtVersionOne runs one excerpt reconciliation pass over document, whose
// version 1 is stamped in the math grammar and whose live text, in the base grammar, holds a
// paragraph that costs `$x$` and mentions the first issue and a plain paragraph that mentions the
// second, and fails unless the pass recorded the document at version 1, not deferred: the first
// issue's mention with no excerpt, its literal dollars being a formula under the math stamp, and
// the second's with its cut, served in the base grammar, since a text holding no `$`, not the word
// math and no `}` draws alike in either grammar, with neither mention owed, listed again or backed
// off.
func requireDollarCutLeftOutAtVersionOne(t *testing.T, database *store.Store, service *Service, document string) {
	t.Helper()
	ctx := context.Background()
	if documents, _, err := service.ReconcileReferenceExcerpts(ctx); err != nil || documents != 1 {
		t.Fatalf("reconcile the two mentions: documents %d, %v; want 1", documents, err)
	}
	rows := readStoredRefs(t, database, document)
	if len(rows) != 2 {
		t.Fatalf("stored %d mentions, want both retained", len(rows))
	}
	for _, target := range []refs.Target{{Kind: "issue", ID: "CORE-1"}, {Kind: "issue", ID: "CORE-2"}} {
		row := rows[target]
		if row.ExcerptVersion == nil || *row.ExcerptVersion != 1 {
			t.Fatalf("%v stays owed or dates elsewhere: %+v; want recorded at version 1", target, row)
		}
		served, err := refs.StoredExcerpts(ctx, database.Pool, model.Actor{}, target.Kind, target.ID)
		if err != nil {
			t.Fatal(err)
		}
		excerpt, held := served[document]
		if target.ID == "CORE-1" {
			if row.ExcerptText != nil || row.ExcerptBlockID != nil || held {
				t.Fatalf("literal dollars are stored or served under the math stamp: row %+v, excerpt %+v, held %t", row, excerpt, held)
			}
		} else if !held || excerpt.Text != "Plain cites dispatch://CORE-2." || excerpt.TextMath || row.ExcerptText == nil || *row.ExcerptText != excerpt.Text {
			t.Fatalf("the dollar-free mention serves %+v (held %t), row %+v; want its text in the base grammar", excerpt, held, row)
		}
	}
	if isOwed(t, database, document) || owedVersionOfDocument(t, database, document) != 0 {
		t.Fatal("a grammar-mismatched cut left the document owed")
	}
	if drifted, err := refs.DriftedExcerptsAt(ctx, database.Pool, referenceExcerptBatch, nil); err != nil || len(drifted) != 0 {
		t.Fatalf("the next pass lists %+v (%v), want no owed work", drifted, err)
	}
	if version, attempts := backoffAttempts(t, database, document); version != 0 || attempts != 0 {
		t.Fatalf("the grammar difference was deferred at version %d with %d attempts, want no retry", version, attempts)
	}
}

// A version write records each mention's cut in the grammar of the version's renderer stamp, which
// replaceVersionRefs reads with the version's writer and hands to both halves of the record. Version
// 1, stamped in the math grammar, records the cut of a block holding `$x$`; version 2, stamped in
// the base grammar, stores the same bytes, and its write stamps the mention at version 2, so the
// route serves the cut in the grammar version 2 reads it in rather than serving version 2's text
// dollars as a formula. The control, a document whose cited block holds no `$`, reads alike in both
// grammars, and its mention keeps version 1's stamp; its cut is served in the base grammar even at
// the math-stamped version 1, since a cut holding no `$`, the word math or a `}` draws alike in
// either (refs.StoredExcerpts). Each version is indexed as the block-index pass indexes it, from the
// document's live text (indexRenderedVersion).
func TestAVersionWriteStampsAMentionAtItsVersionWhereTheTwoGrammarsReadTheCutApart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	core2 := refs.Target{Kind: "issue", ID: "CORE-2"}
	stamp := func(t *testing.T, document string, version, renderer int) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `
			update artifact_versions set renderer_version = $3 where artifact_id = $1 and number = $2
		`, document, version, renderer); err != nil {
			t.Fatalf("stamp version %d of %s: %v", version, document, err)
		}
	}
	index := func(t *testing.T, document string, version int) {
		t.Helper()
		live, blocks, liveMath, err := service.TextWithBlocks(ctx, document)
		if err != nil {
			t.Fatalf("read the document: %v", err)
		}
		var versionAt time.Time
		if err := database.Pool.QueryRow(ctx, `
			select created_at from artifact_versions where artifact_id = $1 and number = $2
		`, document, version).Scan(&versionAt); err != nil {
			t.Fatalf("read version %d: %v", version, err)
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the index of version %d: %v", version, err)
		}
		defer tx.Rollback(ctx)
		if _, _, err := service.indexRenderedVersion(ctx, tx, document, version, versionAt, live, blocks, versionTree(service.logger, document, live, liveMath, blocks), nil, nil); err != nil {
			t.Fatalf("index version %d: %v", version, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the index of version %d: %v", version, err)
		}
	}
	served := func(t *testing.T, document string) model.GraphExcerpt {
		t.Helper()
		stored, err := refs.StoredExcerpts(ctx, database.Pool, model.Actor{}, core2.Kind, core2.ID)
		if err != nil {
			t.Fatalf("read the stored excerpts of CORE-2: %v", err)
		}
		excerpt, held := stored[document]
		if !held {
			t.Fatalf("the route serves no excerpt of %s for CORE-2; want its cut", document)
		}
		return excerpt
	}
	for _, row := range []struct {
		slug, markdown string
		// restamped is whether version 2's write stamps the mention again, and the cut holds a
		// `$`, so version 1 serves it in the math grammar.
		restamped bool
	}{
		{"dollar-cut", "Costs $x$; see dispatch://CORE-2.\n", true},
		{"plain-cut", "Costs x; see dispatch://CORE-2.\n", false},
	} {
		t.Run(row.slug, func(t *testing.T) {
			document := createOwedDocument(t, database, service, "CORE-1", "", row.slug, row.markdown, "")
			settle(t, database, document)
			stamp(t, document, 1, pmdoc.MathRendererVersion)
			index(t, document, 1)
			if first := served(t, document); first.TextMath != row.restamped {
				t.Fatalf("version 1, stamped in the math grammar, serves %+v; want its cut in the math grammar: %t", first, row.restamped)
			}
			live, _, _, err := service.TextWithBlocks(ctx, document)
			if err != nil {
				t.Fatalf("read the document: %v", err)
			}
			second := nextVersionRow(t, database, document, live)
			stamp(t, document, second, pmdoc.RendererVersion)
			index(t, document, second)
			want := 1
			if row.restamped {
				want = second
			}
			stored := readStoredRefs(t, database, document)[core2]
			excerpt := served(t, document)
			version, text := 0, ""
			if stored.ExcerptVersion != nil {
				version = *stored.ExcerptVersion
			}
			if stored.ExcerptText != nil {
				text = *stored.ExcerptText
			}
			if version != want || text != excerpt.Text {
				t.Errorf("after version %d the mention of CORE-2 is stamped %d holding %q and serves %q; want it stamped at version %d", second, version, text, excerpt.Text, want)
			}
			if pmdoc.ReadsApart(excerpt.Text, excerpt.TextMath, false) {
				t.Errorf("after version %d CORE-2 is served %q in the math grammar, which version %d, in the base grammar, reads otherwise", second, excerpt.Text, second)
			}
		})
	}
}

// The generic twin deliberately uses the existing owed insert and the recorder separately.
// Only the candidate goes through replaceVersionRefs, so comparing their committed rows does
// not use the initialized insert as its own oracle.
func TestComputedMentionInsertionPreservesRecordingSemantics(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first := refs.Target{Kind: "issue", ID: "CORE-1"}
	second := refs.Target{Kind: "issue", ID: "CORE-2"}
	extra := refs.Target{Kind: "issue", ID: "CORE-999"}
	unknown := refs.Target{Kind: "future-node", ID: "held-by-newer-build"}
	cut := model.GraphExcerpt{BlockID: "first-block", Text: "First cut."}
	changed := model.GraphExcerpt{BlockID: "changed-block", Text: "Changed cut."}
	known := map[refs.Target]model.GraphExcerpt{first: cut}
	number := func(v int) *int { return &v }
	type seedRow struct {
		target refs.Target
		stamp  *int
		cut    *model.GraphExcerpt
	}
	type insertionCase struct {
		name          string
		found         []text.Ref
		excerpts      map[refs.Target]model.GraphExcerpt
		seed          []seedRow
		freshness     int
		debt          int
		byRow         bool
		updates       int
		cutChanges    bool // each update also changes excerpt_block_id or excerpt_text
		preserved     bool
		wantFresh     int
		wantDebt      int
		wantOwed      bool
		nextUnchanged bool
	}
	citation := text.Ref{Kind: "issue", ID: first.ID}
	cases := []insertionCase{
		{name: "M1 ready cut", found: []text.Ref{citation}, excerpts: known, wantFresh: 2},
		{name: "M2 known empty map", found: []text.Ref{citation}, excerpts: map[refs.Target]model.GraphExcerpt{}, wantFresh: 2},
		{name: "M3 missing and extra keys", found: []text.Ref{citation, {Kind: "issue", ID: second.ID}},
			excerpts: map[refs.Target]model.GraphExcerpt{first: cut, extra: changed}, wantFresh: 2},
		{name: "M4 duplicates parties URLs and unknown survivor",
			found:    []text.Ref{citation, citation, {Kind: "url", ID: "https://example.com"}, {Kind: "person", ID: "alice"}, {Kind: "session", ID: "session"}, {Kind: "role", ID: "reviewer"}},
			excerpts: known, seed: []seedRow{{target: unknown, stamp: number(2)}}, wantFresh: 2},
		{name: "M5 deferred whole document", found: []text.Ref{citation}, wantDebt: 2, wantOwed: true},
		{name: "M5 deferred beside by-row build", found: []text.Ref{citation}, byRow: true, wantDebt: 2, wantOwed: true},
		{name: "M5 by-row build still clears an existing survivor", found: []text.Ref{citation, {Kind: "issue", ID: second.ID}},
			seed: []seedRow{{target: first, stamp: number(1), cut: &cut}}, byRow: true, updates: 1, wantDebt: 2, wantOwed: true},
		{name: "M6 older unchanged survivor", found: []text.Ref{citation}, excerpts: known,
			seed: []seedRow{{target: first, stamp: number(1), cut: &cut}}, preserved: true, wantFresh: 2},
		{name: "M6 current unchanged survivor", found: []text.Ref{citation}, excerpts: known,
			seed: []seedRow{{target: first, stamp: number(2), cut: &cut}}, preserved: true, wantFresh: 2},
		{name: "M7 changed block and text", found: []text.Ref{citation}, excerpts: known,
			seed: []seedRow{{target: first, stamp: number(1), cut: &changed}}, updates: 1, cutChanges: true, wantFresh: 2},
		{name: "M7 changed block alone", found: []text.Ref{citation}, excerpts: known,
			seed: []seedRow{{target: first, stamp: number(1), cut: &model.GraphExcerpt{BlockID: "old-block", Text: cut.Text}}}, updates: 1, cutChanges: true, wantFresh: 2},
		{name: "M7 changed text alone", found: []text.Ref{citation}, excerpts: known,
			seed: []seedRow{{target: first, stamp: number(1), cut: &model.GraphExcerpt{BlockID: cut.BlockID, Text: "Old text."}}}, updates: 1, cutChanges: true, wantFresh: 2},
		{name: "M8 owed survivor", found: []text.Ref{citation}, excerpts: known,
			seed: []seedRow{{target: first}}, updates: 1, cutChanges: true, wantFresh: 2},
		{name: "M8 owed known absence", found: []text.Ref{citation}, excerpts: map[refs.Target]model.GraphExcerpt{},
			seed: []seedRow{{target: first}}, updates: 1, wantFresh: 2},
		{name: "M9 current replay keeps stored cut", found: []text.Ref{citation}, excerpts: known,
			seed: []seedRow{{target: first, stamp: number(2), cut: &changed}}, freshness: 2, preserved: true, wantFresh: 2},
		{name: "M9 future row keeps stored cut", found: []text.Ref{citation}, excerpts: known,
			seed: []seedRow{{target: first, stamp: number(3), cut: &changed}}, preserved: true, wantFresh: 2},
		{name: "M9 checked replay keeps older row", found: []text.Ref{citation}, excerpts: known,
			seed: []seedRow{{target: first, stamp: number(1), cut: &changed}}, freshness: 2, preserved: true, wantFresh: 2},
		{name: "M10 zero-update recorder settles debt", found: []text.Ref{citation}, excerpts: known, debt: 2, wantFresh: 2, nextUnchanged: true},
		{name: "M11 newer debt survives", found: []text.Ref{citation}, excerpts: known, freshness: 3, debt: 4, wantFresh: 3, wantDebt: 4, wantOwed: true},
		{name: "M14 present empty strings", found: []text.Ref{citation}, excerpts: map[refs.Target]model.GraphExcerpt{first: {}}, wantFresh: 2},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			database, service := blockIndexService(t)
			if test.byRow {
				registerProcessOwingExcerptsByRow(t, database)
			}
			candidate := writeIndexedDocument(t, database, service, "candidate", "No citations.\n")
			twin := writeIndexedDocument(t, database, service, "twin", "No citations.\n")
			at := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
			for _, document := range []string{candidate, twin} {
				if _, err := database.Pool.Exec(ctx, `delete from reference_excerpt_freshness where artifact_id = $1`, document); err != nil {
					t.Fatal(err)
				}
				if test.freshness > 0 {
					if _, err := database.Pool.Exec(ctx, `insert into reference_excerpt_freshness (artifact_id, version) values ($1, $2)`, document, test.freshness); err != nil {
						t.Fatal(err)
					}
				}
				if test.debt > 0 {
					if _, err := database.Pool.Exec(ctx, `insert into reference_excerpt_owed (artifact_id, version) values ($1, $2)`, document, test.debt); err != nil {
						t.Fatal(err)
					}
				}
				for _, seed := range test.seed {
					var block, body *string
					if seed.cut != nil {
						block, body = &seed.cut.BlockID, &seed.cut.Text
					}
					if _, err := database.Pool.Exec(ctx, `
						insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at, source_seq, excerpt_version, excerpt_block_id, excerpt_text)
						values ('artifact', $1, $2, $3, 'mentions', $4, 41, $5, $6, $7)
					`, document, seed.target.Kind, seed.target.ID, at.Add(-time.Hour), seed.stamp, block, body); err != nil {
						t.Fatalf("seed survivor: %v", err)
					}
				}
			}
			installRefsUpdateTrigger(t, database)
			// A statement trigger sees the conflict survivors after the INSERT and before the
			// following recorder. This distinguishes DO NOTHING from a survivor upsert that
			// would happen to reach the same final cut with the same total update count.
			if _, err := database.Pool.Exec(ctx, `
				create table test_mentions_after_insert (
					from_id text, to_kind text, to_id text, columns text, row_xmin text
				);
				create function test_snapshot_mentions_after_insert() returns trigger language plpgsql as $$
				begin
					insert into test_mentions_after_insert
					select r.from_id, r.to_kind, r.to_id, (to_jsonb(r) - 'from_id')::text, r.xmin::text
					from refs r where r.from_kind = 'artifact';
					return null;
				end $$;
				create trigger test_snapshot_mentions_after_insert after insert on refs
					for each statement execute function test_snapshot_mentions_after_insert();
			`); err != nil {
				t.Fatalf("install conflict survivor snapshot: %v", err)
			}
			before := readComputedMentionState(t, database, candidate)
			located := make([]text.Located, len(test.found))
			for i, ref := range test.found {
				located[i] = text.Located{Ref: ref}
			}
			if err := joinedWrite(service, func(ctx context.Context) error {
				tx, _ := txFromContext(ctx)
				if err := write(ctx, tx, execStep("queue fixture version", `
					insert into artifact_versions (artifact_id, number, markdown, authors)
					values ($1, 2, 'Fixture.', '[{"kind":"user","id":"alice"}]')
				`, candidate)); err != nil {
					return err
				}
				_, err := replaceVersionRefs(ctx, tx, candidate, 2, baseGrammar, at, located, nil, test.excerpts, true)
				return err
			}); err != nil {
				t.Fatalf("joined computed replacement: %v", err)
			}
			updates, _ := refsUpdatesSince(t, database, 0)
			if len(updates) != test.updates {
				t.Errorf("computed replacement updated %d refs rows, want %d (including no-value UPDATEs): %+v", len(updates), test.updates, updates)
			}
			if test.updates > 0 {
				for _, update := range updates {
					if update.FromKind != "artifact" || update.FromID != candidate || update.ToKind != first.Kind || update.ToID != first.ID {
						t.Fatalf("unexpected survivor update: %+v", update)
					}
					assertOnlyExcerptColumnsChanged(t, test.name, update.ChangedColumns, test.cutChanges)
				}
			}
			after := readComputedMentionState(t, database, candidate)
			if test.preserved && !reflect.DeepEqual(before, after) {
				t.Fatalf("conflict survivor changed a column or xmin:\nbefore=%+v\nafter=%+v", before, after)
			}
			if row, existed := before[unknown]; existed && row != after[unknown] {
				t.Fatalf("replacement changed an unknown-kind survivor: before=%+v after=%+v", row, after[unknown])
			}
			for target, original := range before {
				var inserted computedMentionState
				if err := database.Pool.QueryRow(ctx, `
					select columns, row_xmin from test_mentions_after_insert
					where from_id = $1 and to_kind = $2 and to_id = $3
				`, candidate, target.Kind, target.ID).Scan(&inserted.Columns, &inserted.Xmin); err != nil {
					t.Fatalf("read survivor after INSERT: %v", err)
				}
				if inserted != original {
					t.Fatalf("INSERT changed conflict survivor %v before recording: before=%+v after=%+v", target, original, inserted)
				}
			}
			// Build the expected state with the old generic insert followed by the recorder,
			// independently of replaceVersionRefs and any new insertion API.
			if err := joinedWrite(service, func(ctx context.Context) error {
				tx, _ := txFromContext(ctx)
				if err := write(ctx, tx, execStep("queue twin version", `
					insert into artifact_versions (artifact_id, number, markdown, authors)
					values ($1, 2, 'Fixture.', '[{"kind":"user","id":"alice"}]')
				`, twin)); err != nil {
					return err
				}
				replacement, err := refs.PlanReplace(ctx, tx, "artifact", twin, test.found, &at)
				if err != nil {
					return err
				}
				return write(ctx, tx, func(b *store.WriteBatch) error {
					replacement.SettlingForms().Queue(b)
					if test.excerpts != nil {
						refs.QueueRecordExcerpts(b, twin, 2, baseGrammar, test.excerpts)
					} else {
						refs.OweExcerpts(b, twin, 2)
						if test.byRow {
							refs.ClearExcerpts(b, twin)
						}
					}
					return nil
				})
			}); err != nil {
				t.Fatalf("generic insert and record twin: %v", err)
			}
			want := readComputedMentionState(t, database, twin)
			if len(after) != len(want) {
				t.Fatalf("computed rows=%+v, generic twin=%+v", after, want)
			}
			for target, row := range after {
				expected, ok := want[target]
				if !ok || row.Columns != expected.Columns {
					t.Fatalf("target %v committed columns=%s, generic twin=%s (present=%t)", target, row.Columns, expected.Columns, ok)
				}
			}
			for _, document := range []string{candidate, twin} {
				fresh := excerptFreshnessOf(t, database, document)
				if (fresh == nil) != (test.wantFresh == 0) || (fresh != nil && *fresh != test.wantFresh) {
					t.Fatalf("freshness=%v, want %d", fresh, test.wantFresh)
				}
				if debt := owedVersionOfDocument(t, database, document); debt != test.wantDebt {
					t.Fatalf("debt=%d, want %d", debt, test.wantDebt)
				}
			}
			stored := readStoredRefs(t, database, candidate)
			for _, target := range []refs.Target{first, second} {
				row, exists := stored[target]
				if !exists {
					continue
				}
				isSeed := slices.ContainsFunc(test.seed, func(seed seedRow) bool { return seed.target == target })
				if !isSeed {
					if row.SourceSeq != nil {
						t.Fatalf("new no-event mention %v has provenance %v", target, row.SourceSeq)
					}
					if test.excerpts == nil {
						if row.ExcerptVersion != nil {
							t.Fatalf("deferred insertion stamped %v", row.ExcerptVersion)
						}
					} else if row.ExcerptVersion == nil || *row.ExcerptVersion != 2 {
						t.Fatalf("known insertion stamp=%v, want 2", row.ExcerptVersion)
					} else if value, present := test.excerpts[target]; present {
						if row.ExcerptBlockID == nil || *row.ExcerptBlockID != value.BlockID || row.ExcerptText == nil || *row.ExcerptText != value.Text {
							t.Fatalf("known insertion %v=%+v, want exact cut %+v", target, row, value)
						}
					} else if row.ExcerptBlockID != nil || row.ExcerptText != nil {
						t.Fatalf("missing cut %v=%+v, want SQL NULL block and text", target, row)
					}
				}
				gotRead, err := refs.StoredExcerpts(ctx, database.Pool, model.Actor{}, target.Kind, target.ID)
				if err != nil {
					t.Fatal(err)
				}
				gotCut, gotPresent := gotRead[candidate]
				wantCut, wantPresent := gotRead[twin]
				if gotPresent != wantPresent || gotCut != wantCut {
					t.Fatalf("stored reader differs from generic twin: candidate=%+v/%t twin=%+v/%t", gotCut, gotPresent, wantCut, wantPresent)
				}
				if test.wantOwed {
					drift, err := refs.DriftedExcerptsAt(ctx, database.Pool, 100, nil)
					if err != nil || !slices.ContainsFunc(drift, func(row refs.ExcerptDrift) bool { return row.FromID == candidate }) {
						t.Fatalf("owed insertion absent from drift: %+v (%v)", drift, err)
					}
				}
			}
			if _, ok := stored[extra]; ok {
				t.Fatal("an extra excerpt-map key created a reference")
			}
			if test.nextUnchanged {
				seq := latestRefsUpdateSeq(t, database)
				if err := joinedWrite(service, func(ctx context.Context) error {
					tx, _ := txFromContext(ctx)
					if err := write(ctx, tx, execStep("queue next unchanged version", `
						insert into artifact_versions (artifact_id, number, markdown, authors)
						values ($1, 3, 'Unchanged fixture.', '[{"kind":"user","id":"alice"}]')
					`, candidate)); err != nil {
						return err
					}
					_, err := replaceVersionRefs(ctx, tx, candidate, 3, baseGrammar, at, located, nil, test.excerpts, true)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if updates, _ := refsUpdatesSince(t, database, seq); len(updates) != 0 {
					t.Fatalf("unchanged version after zero-row settlement updated refs: %+v", updates)
				}
				if fresh := excerptFreshnessOf(t, database, candidate); fresh == nil || *fresh != 3 {
					t.Fatalf("later unchanged version freshness=%v, want 3", fresh)
				}
			}
		})
	}
	t.Run("M12 ready-ready queued versions", func(t *testing.T) { testQueuedComputedMentions(t, false) })
	t.Run("M12 deferred-ready queued versions", func(t *testing.T) { testQueuedComputedMentions(t, true) })
	t.Run("M13 generic rebuild remains owed and wakes", func(t *testing.T) {
		database, service := blockIndexService(t)
		document := writeIndexedDocument(t, database, service, "rebuilt", "Cites dispatch://CORE-2.\n")
		settle(t, database, document)
		if _, err := database.Pool.Exec(ctx, `delete from refs where from_kind = 'artifact' and from_id = $1`, document); err != nil {
			t.Fatal(err)
		}
		listener, err := database.Pool.Listener(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close(context.Background())
		for _, channel := range []string{"dispatch_excerpts_owed", "test_computed_excerpt_probe"} {
			if _, err := listener.Exec(ctx, "listen "+channel); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := refs.RebuildAll(ctx, database.Pool, service.origins); err != nil {
			t.Fatal(err)
		}
		rebuilt, ok := readStoredRefs(t, database, document)[second]
		if !ok || rebuilt.ExcerptVersion != nil || rebuilt.SourceSeq != nil {
			t.Fatalf("generic rebuild row=%+v (present=%t), want owed and no provenance", rebuilt, ok)
		}
		if _, err := database.Pool.Exec(ctx, `select pg_notify('test_computed_excerpt_probe', '')`); err != nil {
			t.Fatal(err)
		}
		awoke := false
		for {
			notification, err := listener.WaitForNotification(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			if notification.Channel == "test_computed_excerpt_probe" {
				break
			}
			if notification.Channel != "dispatch_excerpts_owed" {
				t.Fatalf("unexpected notification: %+v", notification)
			}
			awoke = true
		}
		if !awoke {
			t.Fatal("generic rebuild sent no owed wake before the ordered probe")
		}
		if count, _, err := service.ReconcileReferenceExcerpts(ctx); err != nil || count != 1 {
			t.Fatalf("record rebuilt mention=%d, %v; want one document", count, err)
		}
		assertStoredExcerptsEqualCut(t, database, service, document, 1, 1)
	})
}

type computedMentionState struct {
	Columns string
	Xmin    string
}

// JSON includes every persisted column, including nulls, kind, created_at and provenance.
// Only the source UUID differs between independent twin documents; xmin is compared only
// before/after the same survivor, never across transactions on the twins.
func readComputedMentionState(t *testing.T, database *store.Store, document string) map[refs.Target]computedMentionState {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select to_kind, to_id, (to_jsonb(r) - 'from_id')::text, xmin::text
		from refs r where from_kind = 'artifact' and from_id = $1
	`, document)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	result := map[refs.Target]computedMentionState{}
	for rows.Next() {
		var target refs.Target
		var row computedMentionState
		if err := rows.Scan(&target.Kind, &target.ID, &row.Columns, &row.Xmin); err != nil {
			t.Fatal(err)
		}
		result[target] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func testQueuedComputedMentions(t *testing.T, deferred bool) {
	t.Helper()
	ctx := context.Background()
	database, service := blockIndexService(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-3', 'CORE', 3, 'Three', '{"kind":"user","id":"alice"}', 'W')
	`); err != nil {
		t.Fatal(err)
	}
	candidate := writeIndexedDocument(t, database, service, "queued-candidate", "No citations.\n")
	twin := writeIndexedDocument(t, database, service, "queued-twin", "No citations.\n")
	installRefsUpdateTrigger(t, database)
	at := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	target := func(key string) refs.Target { return refs.Target{Kind: "issue", ID: key} }
	found := [][]text.Ref{
		{{Kind: "issue", ID: "CORE-1"}, {Kind: "issue", ID: "CORE-2"}},
		{{Kind: "issue", ID: "CORE-2"}, {Kind: "issue", ID: "CORE-3"}},
	}
	cuts := []map[refs.Target]model.GraphExcerpt{
		{target("CORE-1"): {BlockID: "one", Text: "One."}, target("CORE-2"): {BlockID: "two", Text: "Two before."}},
		{target("CORE-2"): {BlockID: "two", Text: "Two after."}, target("CORE-3"): {BlockID: "three", Text: "Three."}},
	}
	if deferred {
		cuts[0] = nil
	}
	var candidateChanges, twinChanges []model.ReferenceChanges
	for _, document := range []string{candidate, twin} {
		if err := joinedWrite(service, func(ctx context.Context) error {
			tx, _ := txFromContext(ctx)
			var held []refs.Target
			for i, citations := range found {
				version := i + 2
				if err := write(ctx, tx, execStep("queue fixture version", `
					insert into artifact_versions (artifact_id, number, markdown, authors)
					values ($1, $2, 'Queued fixture.', '[{"kind":"user","id":"alice"}]')
				`, document, version)); err != nil {
					return err
				}
				if document == candidate {
					located := make([]text.Located, len(citations))
					for j, ref := range citations {
						located[j] = text.Located{Ref: ref}
					}
					change, err := replaceVersionRefs(ctx, tx, document, version, baseGrammar, at, located, nil, cuts[i], true)
					if err != nil {
						return err
					}
					candidateChanges = append(candidateChanges, change)
				} else {
					replacement := refs.PlanReplaceFrom(held, "artifact", document, citations, &at)
					counted := slices.Clone(replacement.Changed())
					if cuts[i] != nil {
						moved, err := refs.ExcerptsMoved(ctx, tx, document, version, baseGrammar, replacement.Held(), cuts[i])
						if err != nil {
							return err
						}
						counted = append(counted, moved...)
					}
					change, err := refs.CountedChanges(ctx, tx, counted)
					if err != nil {
						return err
					}
					twinChanges = append(twinChanges, change)
					held = replacement.Held()
					excerpts := cuts[i]
					if err := write(ctx, tx, func(b *store.WriteBatch) error {
						replacement.SettlingForms().Queue(b)
						if excerpts == nil {
							refs.OweExcerpts(b, document, version)
						} else {
							refs.QueueRecordExcerpts(b, document, version, baseGrammar, excerpts)
						}
						return nil
					}); err != nil {
						return err
					}
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("queue two versions: %v", err)
		}
	}
	if !reflect.DeepEqual(candidateChanges, twinChanges) {
		t.Fatalf("queued event targets differ: computed=%+v generic=%+v", candidateChanges, twinChanges)
	}
	for i, changes := range candidateChanges {
		keys := make([]string, 0, len(changes.Targets))
		for _, changed := range changes.Targets {
			if changed.Kind == "issue" {
				keys = append(keys, changed.ID)
			}
		}
		slices.Sort(keys)
		expected := []string{"CORE-1", "CORE-2"}
		if i == 1 {
			expected = append(expected, "CORE-3")
		}
		if !slices.Equal(keys, expected) {
			t.Fatalf("queued v%d counted targets=%v, want %v", i+2, keys, expected)
		}
	}
	got, want := readComputedMentionState(t, database, candidate), readComputedMentionState(t, database, twin)
	if len(got) != 2 || len(want) != 2 {
		t.Fatalf("queued membership: computed=%+v generic=%+v, want CORE-2 and CORE-3", got, want)
	}
	for _, key := range []string{"CORE-2", "CORE-3"} {
		row, exists := got[target(key)]
		if !exists || row.Columns != want[target(key)].Columns {
			t.Fatalf("queued %s committed state differs: computed=%+v generic=%+v", key, row, want[target(key)])
		}
	}
	updates, _ := refsUpdatesSince(t, database, 0)
	var candidateUpdates []refsUpdate
	for _, update := range updates {
		if update.FromID == candidate {
			candidateUpdates = append(candidateUpdates, update)
		}
	}
	if len(candidateUpdates) != 1 || candidateUpdates[0].ToID != "CORE-2" {
		t.Fatalf("two queued versions updated %+v, want the changed/owed survivor CORE-2 once", candidateUpdates)
	}
	for _, document := range []string{candidate, twin} {
		if fresh := excerptFreshnessOf(t, database, document); fresh == nil || *fresh != 3 {
			t.Fatalf("queued freshness=%v, want 3", fresh)
		}
		if owed := owedVersionOfDocument(t, database, document); owed != 0 {
			t.Fatalf("queued debt=%d, want settled", owed)
		}
	}
}
