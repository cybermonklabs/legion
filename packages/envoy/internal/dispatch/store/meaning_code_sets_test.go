package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// embeddingSetRowsStandIn is the table of a vector set's rows as the vector sets' migration
// creates it (embedding_set_rows: no model column, the set named by set_id, a vector of no fixed
// dimension), with the columns the meaning codes read; the rest of that migration is not this
// package's to hold.
const embeddingSetRowsStandIn = `
	create table public.embedding_set_rows (
	  set_id integer not null,
	  kind text not null,
	  id text not null,
	  text_snapshot text not null,
	  content_hash text not null,
	  embedded_hash text,
	  embedding vector,
	  embedded_at timestamptz,
	  covers text[],
	  project_key text,
	  primary key (kind, id, set_id)
	)`

// A vector set of another store has codes of its own: meaning_codes_create_set makes its tables,
// at its dimension, and triggers that name that store's columns alone and its own set's rows, and
// registers it at the fill where its rows were stored before; the fill codes it from those rows
// under the set's identity, MeaningCodeSetFor names it by its set id, a write of one of its rows
// moves its code, a row of another set codes nothing, and meaning_codes_drop_set leaves no table,
// function, trigger or registry row of it.
//
// Negative control: a trigger on embedding_set_rows that names the column model, as the current
// set's do on embeddings, is refused with 42703, so a set's triggers must be the store's own.
func TestASetOfAnotherStoreIsCodedFromItsOwnRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	seeded := seedMeaningWindows(t, database, "SETS", 6, 4)
	execMeaning(t, database.Pool, embeddingSetRowsStandIn)
	execMeaning(t, database.Pool, `
		insert into embedding_set_rows (set_id, kind, id, text_snapshot, content_hash, embedding, embedded_at, covers)
		select s, e.kind, e.id, e.text_snapshot, e.content_hash,
		       (select array_agg(sin(length(e.id) * s + i)::real order by i) from generate_series(1, 256) i)::vector(256), now(), e.covers
		  from embeddings e, (values (7), (8)) v (s)
		 where e.kind in ('comment_block', 'document_block')`)
	execMeaning(t, database.Pool, `select meaning_codes_create_set('_s7', 7, 'embedding_set_rows', 'azure:example/embed-v4@256', 256)`)
	setID := int64(7)
	set, err := database.MeaningCodeSetFor(ctx, &setID)
	if err != nil {
		t.Fatal(err)
	}
	want := MeaningCodeSet{Suffix: "_s7", SetID: &setID, Store: MeaningCodeStoreSetRows, Identity: "azure:example/embed-v4@256", Dimension: 256}
	if set.Suffix != want.Suffix || set.SetID == nil || *set.SetID != 7 || set.Store != want.Store || set.Identity != want.Identity || set.Dimension != 256 {
		t.Fatalf("MeaningCodeSetFor(7) = %+v; want %+v", set, want)
	}
	var phase string
	var paused bool
	if err := database.Pool.QueryRow(ctx, `select phase, paused from meaning_codes_sets where suffix = '_s7'`).Scan(&phase, &paused); err != nil || phase != MeaningCodesPhaseFill || paused {
		t.Fatalf("the set's row = (%s, paused %v), %v; want the fill, unpaused", phase, paused, err)
	}
	fillMeaningCodesToDone(t, database, set)
	requireMeaningCodesTrue(t, database, set, "after the set's fill")
	if coded := countMeaningRows(t, database, `select count(*) from meaning_halfvecs_s7`); coded != int64(len(seeded.commentWindows)+len(seeded.documentWindows)) {
		t.Errorf("set _s7 holds %d half-precision rows; want one for each of its windows", coded)
	}
	if model := countMeaningRows(t, database, `select count(*) from meaning_codes_comment_s7 where model <> 'azure:example/embed-v4@256'`); model != 0 {
		t.Errorf("%d of the set's codes carry another model than its identity", model)
	}

	execMeaning(t, database.Pool, `update embedding_set_rows set embedding = (select array_agg((-1)::real) from generate_series(1, 256))::vector(256)
		where set_id = 7 and id = $1`, seeded.commentWindows[0])
	execMeaning(t, database.Pool, `update embedding_set_rows set embedding = null where set_id = 8 and id = $1`, seeded.commentWindows[1])
	requireMeaningCodesTrue(t, database, set, "after a write of one of the set's rows and of another set's")
	if zeros := countMeaningRows(t, database, `select count(*) from meaning_codes_comment_s7 where id = $1 and bits = repeat('0', 256)::bit(256)`, seeded.commentWindows[0]); zeros != 1 {
		t.Errorf("the rewritten row's code is not its new key")
	}

	// A removal of the document takes its windows out of both stores, every set's rows of them
	// (meaning_owner_removed), and their codes with them.
	execMeaning(t, database.Pool, `delete from artifacts where id = $1::uuid`, seeded.document)
	if left := countMeaningRows(t, database, `select count(*) from embedding_set_rows where split_part(id, '#', 1) = $1`, seeded.document); left != 0 {
		t.Errorf("the removed document leaves %d rows in embedding_set_rows; want none", left)
	}
	if left := countMeaningRows(t, database, `select count(*) from meaning_codes_document_s7`); left != 0 {
		t.Errorf("the removed document leaves %d codes in set _s7; want none", left)
	}
	requireMeaningCodesTrue(t, database, set, "after the document's removal")

	_, err = database.Pool.Exec(ctx, `create trigger named_model after update of embedding, model on public.embedding_set_rows
		for each row execute function public.meaning_codes_s7_updated()`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42703" {
		t.Errorf("control: a trigger naming model on embedding_set_rows answered %v; want 42703", err)
	} else {
		t.Logf("control: a trigger naming model on embedding_set_rows is refused: %v", err)
	}

	execMeaning(t, database.Pool, `select meaning_codes_drop_set('_s7')`)
	if left := meaningCodeSetCatalog(t, database, "_s7"); len(left) > 0 {
		t.Errorf("meaning_codes_drop_set('_s7') left:\n%s", strings.Join(left, "\n"))
	}
	if rows := countMeaningRows(t, database, `select count(*) from meaning_codes_sets where suffix = '_s7'`); rows != 0 {
		t.Error("meaning_codes_drop_set('_s7') left the set's registry row")
	}
	if _, err := database.MeaningCodeSetFor(ctx, &setID); !errors.Is(err, ErrMeaningCodeSetUnknown) {
		t.Errorf("MeaningCodeSetFor(7) after the drop answered %v; want ErrMeaningCodeSetUnknown", err)
	}
	requireMeaningCodesTrue(t, database, currentMeaningCodeSet, "after the other set's drop, of the current set")
}

// A row moved from one set into another under another key takes no code of the row the
// destination set holds at the old key: each set's update trigger reads only its own rows of the
// statement's old and new rows, so the destination forgets a key only where its own old row left
// it. Sets 7 and 8 each hold a window at key K; set 7's row moves to set 8 at key K2. Both sets'
// codes then equal their rows: set 7 holds none of it, set 8 holds K and K2.
//
// Negative control: set 8's update function with its old rows read whatever their set, as the
// review of c49b480eedf7 found the row trigger's forget, forgets set 8's own code at K on the same
// move, which set 8's comparison reports as missing.
func TestAMoveBetweenSetsForgetsNoCodeOfTheDestinationsRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)
	seeded := seedMeaningWindows(t, database, "MOVE", 1, 2)
	execMeaning(t, database.Pool, embeddingSetRowsStandIn)
	execMeaning(t, database.Pool, `select meaning_codes_create_set('_s7', 7, 'embedding_set_rows', 'set-seven', 256),
		meaning_codes_create_set('_s8', 8, 'embedding_set_rows', 'set-eight', 256)`)
	sets := map[int64]MeaningCodeSet{}
	for _, id := range []int64{7, 8} {
		set, err := database.MeaningCodeSetFor(ctx, &id)
		if err != nil {
			t.Fatal(err)
		}
		sets[id] = set
	}
	moveInto8 := func(window string) {
		t.Helper()
		execMeaning(t, database.Pool, `
			insert into embedding_set_rows (set_id, kind, id, text_snapshot, content_hash, embedding, embedded_at, covers)
			select s, 'document_block', $1, 'text', 'hash', (select array_agg(sin(s * i)::real order by i) from generate_series(1, 256) i)::vector,
			       now(), array['b1']
			  from (values (7), (8)) v (s)`, window)
		execMeaning(t, database.Pool, `update embedding_set_rows set set_id = 8, id = id || '-moved' where set_id = 7 and id = $1`, window)
	}
	differencesOf := func(id int64) []string {
		t.Helper()
		differences, err := database.MeaningCodesDifferences(ctx, sets[id])
		if err != nil {
			t.Fatal(err)
		}
		return differences
	}
	moveInto8(seeded.documentWindows[0])
	for _, id := range []int64{7, 8} {
		if differences := differencesOf(id); len(differences) > 0 {
			t.Errorf("after set 7's row moved into set 8 under another key, set %d's codes differ from its rows: %v", id, differences)
		}
	}
	if codes := countMeaningRows(t, database, `select count(*) from meaning_codes_document_s8`); codes != 2 {
		t.Errorf("set 8 holds %d codes after the move; want 2, its own row's and the moved row's", codes)
	}

	// The original unsafe control forgot keys from every set. Restoring both
	// that forget and the missing set filter demonstrates the former defect.
	updated := meaningCodesFunctionDef(t, database, "meaning_codes_s8_updated")
	if !strings.Contains(updated, "o.set_id = 8 and ") {
		t.Fatal("set 8's update function reads no set of its old rows for the control to take out")
	}
	unguarded := strings.Replace(updated, "o.set_id = 8 and ", "", 1)
	installOldForgetForControl(t, database, sets[8])
	unguarded = strings.Replace(unguarded, "perform public.meaning_codes_s8_write(v_kinds, v_ids);", "perform public.test_meaning_forget(v_kinds, v_ids);", 1)
	execMeaning(t, database.Pool, unguarded)
	moveInto8(seeded.documentWindows[1])
	differences := differencesOf(8)
	if len(differences) != 1 || !strings.HasSuffix(differences[0], ": missing") {
		t.Errorf("control: with the guard taken out set 8's comparison reports %v; want its own row's code missing", differences)
	} else {
		t.Logf("control: with the guard taken out set 8's comparison reports %v", differences)
	}
}
