package refs

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestTheWindowPrewriteFindsOnlyHashChangingRowsHoldingVectors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "prewrite-md")
	before := []itemblocks.Window{
		{IDSuffix: "changed", Text: "Before the café 日本語 edit", Covers: []string{"old"}},
		{IDSuffix: "unchanged", Text: "Kept text", Covers: []string{"kept"}},
		{IDSuffix: "unembedded", Text: "Before without a vector", Covers: []string{"no-vector"}},
		{IDSuffix: "covers-only", Text: "Same text, other covers", Covers: []string{"old-cover"}},
		{IDSuffix: "obsolete", Text: "A window the last statement drops", Covers: []string{"gone"}},
	}
	if err := WriteChangedWindows(ctx, tx, DocumentWindowKind, artifact, before); err != nil {
		t.Fatal(err)
	}
	vector := "[" + strings.Repeat("0,", 1535) + "1]"
	if _, err := tx.Exec(ctx, `update embeddings set embedding = $2::vector, embedded_hash = content_hash
		where kind = 'document_block' and id = any($1::text[])`,
		[]string{artifact + "#changed", artifact + "#unchanged", artifact + "#covers-only"}, vector); err != nil {
		t.Fatal(err)
	}
	next := []itemblocks.Window{
		{IDSuffix: "new", Text: "A newly inserted window", Covers: []string{"new"}},
		{IDSuffix: "unembedded", Text: "After without a vector", Covers: []string{"no-vector"}},
		{IDSuffix: "changed", Text: "After the café 日本語 edit", Covers: []string{"after"}},
		{IDSuffix: "unchanged", Text: "Kept text", Covers: []string{"kept"}},
		{IDSuffix: "covers-only", Text: "Same text, other covers", Covers: []string{"new-cover"}},
	}
	changed, err := ChangedEmbeddedWindows(ctx, tx, DocumentWindowKind, artifact, next)
	if err != nil || len(changed) != 1 || changed[0].IDSuffix != "changed" {
		t.Fatalf("changed windows = %+v, %v; want only the changed vector", changed, err)
	}
	if err := WriteChangedWindows(ctx, tx, DocumentWindowKind, artifact, changed); err != nil {
		t.Fatal(err)
	}
	if remaining, err := ChangedEmbeddedWindows(ctx, tx, DocumentWindowKind, artifact, next); err != nil || len(remaining) != 0 {
		t.Fatalf("remaining embedded changes = %+v, %v; want none", remaining, err)
	}
	rows := windowRowsOf(t, tx, DocumentWindowKind, artifact)
	if len(rows) != len(before) || rows["changed"].text != next[2].Text || !slices.Equal(rows["changed"].covers, next[2].Covers) || rows["unembedded"].text != before[2].Text || rows["covers-only"].text != before[3].Text {
		t.Fatalf("prewrite changed another window or failed to write the whole changed row: %+v", rows)
	}
	var stamps int
	var heldVector bool
	if err := tx.QueryRow(ctx, `select (select count(*) from embedding_window_states where owner_key = $1),
		(select embedding is not null and embedded_hash is distinct from content_hash from embeddings where kind = 'document_block' and id = $1 || '#changed')`, artifact).Scan(&stamps, &heldVector); err != nil || stamps != 0 || !heldVector {
		t.Fatalf("prewrite stamps=%d retained stale vector=%t (%v), want no stamp and the old vector", stamps, heldVector, err)
	}
}

func TestTheWindowHNSWWeightsNameEveryIndexTheirVectorsEnter(t *testing.T) {
	t.Parallel()
	tx := windowFixture(t)
	rows, err := tx.Query(context.Background(), `select coalesce(pg_get_expr(i.indpred, i.indrelid), '')
		from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am a on a.oid = c.relam
		where i.indrelid = 'embeddings'::regclass and a.amname = 'hnsw'`)
	if err != nil {
		t.Fatal(err)
	}
	var predicates []string
	for rows.Next() {
		var predicate string
		if err := rows.Scan(&predicate); err != nil {
			t.Fatal(err)
		}
		predicates = append(predicates, predicate)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{DocumentWindowKind, ItemComment.WindowKind(), ItemMessage.WindowKind(), ItemAsk.WindowKind()} {
		inserts := 0
		for _, predicate := range predicates {
			var admits bool
			if err := tx.QueryRow(context.Background(), `select `+predicate+` from (select $1::text as kind, '[1]'::vector as embedding) e`, kind).Scan(&admits); err != nil {
				t.Fatal(err)
			}
			if admits {
				inserts++
			}
		}
		// The vector trigger copies a vector of a kind it names into its project's meaning vector
		// partition, whose graph holds it once the fill is done.
		var copied bool
		if err := tx.QueryRow(context.Background(), `select position(quote_literal($1::text) in pg_get_triggerdef(oid)) > 0
			from pg_trigger where tgname = 'meaning_vectors_insert'`, kind).Scan(&copied); err != nil {
			t.Fatal(err)
		}
		if copied {
			inserts++
		}
		// A database this release serves holds embeddings_cosine, the graph of every kind's
		// vectors, until a process of the release retires it (store.RetireIndexes), which the
		// template has done already: a vector enters it until then.
		if store.IndexRetired("public.embeddings_cosine") {
			inserts++
		}
		if got := WindowHNSWInserts(kind); got != inserts {
			t.Errorf("%s weighs %d HNSW inserts, but its vector enters %d indexes", kind, got, inserts)
		}
	}
}

func TestAnOwnerlessItemsFinalWindowStatementKeepsAConcurrentBlockRepairsDebt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Rollback(ctx)
	id := insertScopeRow(t, seed, "a direct message", `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', 'An immutable direct message.', 'session:s1')
		returning id::text`)
	kind := ItemMessage
	if _, err := IndexItem(ctx, seed, kind, id, "An immutable direct message.", text.Origins{}, time.Now(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteItemWindows(ctx, seed, kind, id); err != nil {
		t.Fatal(err)
	}
	// Leave one stale window to enqueue and one obsolete window to drop. A guard on the state
	// update alone would still let either independent effect through; both must be refused.
	if _, err := seed.Exec(ctx, `update embeddings set text_snapshot = 'An older rendering', content_hash = 'older-rendering'
		where kind = 'message_block' and split_part(id, '#', 1) = $1`, kind.WindowOwnerKey(id)); err != nil {
		t.Fatal(err)
	}
	if err := WriteChangedWindows(ctx, seed, kind.WindowKind(), kind.WindowOwnerKey(id), []itemblocks.Window{
		{IDSuffix: "obsolete", Text: "An obsolete window", Covers: []string{"obsolete"}},
	}); err != nil {
		t.Fatal(err)
	}
	// A rebuild can owe this immutable message a block repair, which a serving reply may run.
	if _, err := seed.Exec(ctx, `update message_block_state set owed_at = now(), windows_owed_at = now() where message_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	source, found, err := ReadItemWindowSource(ctx, database.Pool, kind, id)
	if err != nil || !found {
		t.Fatalf("read source = %t, %v", found, err)
	}
	windows, found, aligned, err := ReadItemWindows(ctx, database.Pool, kind, id)
	if err != nil || !found || !aligned {
		t.Fatalf("prepare windows = found %t aligned %t, %v", found, aligned, err)
	}
	final, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer final.Rollback(ctx)
	if found, err := LockItemOwner(ctx, final, kind, id); err != nil || !found {
		t.Fatalf("lock the window owner = %t, %v", found, err)
	}
	if stood, err := CheckItemWindowSource(ctx, final, kind, id, source); err != nil || !stood {
		t.Fatalf("check source before repair = %t, %v", stood, err)
	}
	if free, err := TryLockOwnerWindows(ctx, final, kind.WindowKind(), kind.WindowOwnerKey(id)); err != nil || !free {
		t.Fatalf("try the window rows = %t, %v", free, err)
	}
	// There is no owner lock on this message. A different transaction can repair its blocks
	// after the window arm's checks returned, exactly as a delivery reply's parentIndex.Write does.
	repair, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer repair.Rollback(ctx)
	if indexed, err := IndexItemIfOwed(ctx, repair, kind, id, text.Origins{}); err != nil || !indexed {
		t.Fatalf("concurrent block repair = %t, %v", indexed, err)
	}
	if err := repair.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// stateAndStamp reads the message's block state row and its window stamp, each by its xmin,
	// and whether the state still owes the message its windows.
	stateAndStamp := func() (state, stamp string, owed bool) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select s.xmin::text, w.xmin::text, s.windows_owed_at is not null
			from message_block_state s join embedding_window_states w on w.kind = 'message_block' and w.owner_key = $2
			where s.message_id = $1`, id, kind.WindowOwnerKey(id)).Scan(&state, &stamp, &owed); err != nil {
			t.Fatal(err)
		}
		return state, stamp, owed
	}
	repairedRow, stampRow, _ := stateAndStamp()
	before := windowRowsOf(t, final, kind.WindowKind(), kind.WindowOwnerKey(id))
	if len(before) != 2 {
		t.Fatalf("race fixture has %d windows, want one stale and one obsolete", len(before))
	}
	if written, err := WriteItemWindowSet(ctx, final, kind, id, windows, source); err != nil || written {
		t.Fatalf("final statement after repair = %t, %v; want refused", written, err)
	}
	after := windowRowsOf(t, final, kind.WindowKind(), kind.WindowOwnerKey(id))
	if len(after) != len(before) {
		t.Errorf("refused statement deleted a window: before=%+v after=%+v", before, after)
	}
	for suffix, row := range before {
		if held, ok := after[suffix]; !ok || !row.untouched(held) {
			t.Errorf("refused statement enqueued or deleted %s: before=%+v after=%+v", suffix, row, held)
		}
	}
	if err := final.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	heldRow, heldStamp, owed := stateAndStamp()
	if heldRow != repairedRow || heldStamp != stampRow || !owed {
		t.Fatalf("refused final statement changed state=%s->%s stamp=%s->%s owed=%t", repairedRow, heldRow, stampRow, heldStamp, owed)
	}
}
