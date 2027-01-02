package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

var itemVectorKinds = []string{"ask_part", "issue", "message_block"}

// TestTheVectorOfAnItemStandsInItsRow: a read of every message, part of an ask or issue of a project
// takes their vectors from the pages of their rows, two to a page, with the texts that it joins by,
// also in a partition made after the migration. A document or comment window has no such vector and keeps
// its narrow row. Each control takes one storage setting away before the rows are written.
func TestTheVectorOfAnItemStandsInItsRow(t *testing.T) {
	t.Parallel()
	const perKind = 60
	for _, test := range []struct {
		name, setting          string
		textsInRow, vectorsToo bool
	}{
		{"as migrated", "", true, true},
		{"control: the texts with their storage before", `alter column id set storage extended, alter column owner_id set storage extended, alter column model set storage extended`, false, true},
		{"control: the vector with its type's storage", `alter column item_vector set storage external`, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			db := openLabelTestStore(t)
			if test.setting != "" {
				execFixture(t, ctx, db, "take the setting away", `alter table meaning_vectors `+test.setting)
			}
			execFixture(t, ctx, db, "make a second project", `insert into projects (key, name, default_assignee) values ('MVLATE', 'Later', 'alice')`)
			if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			execFixture(t, ctx, db, "write the vectors", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
				select p, k, 'message/00000000-0000-4000-8000-' || lpad(n::text, 12, '0') || '#b1', '00000000-0000-4000-8000-' || lpad(n::text, 12, '0'), 'user', 'a model of more than 24 bytes',
				       (select array_agg(sin(g * n)::real order by g) from generate_series(1, 1536) g)::halfvec(1536)
				  from unnest(array['LABL', 'MVLATE']) p, unnest(array['ask_part', 'issue', 'message_block', 'comment_block', 'document_block']) k, generate_series(1, $1) n
				 order by p, k, n`, perKind)
			rows, err := db.Pool.Query(ctx, `select tableoid::regclass::text, kind, count(*), count(item_vector), count(*) filter (where item_vector = embedding),
					count(pg_column_toast_chunk_id(item_vector)), count(pg_column_toast_chunk_id(embedding)),
					count(coalesce(pg_column_toast_chunk_id(id), pg_column_toast_chunk_id(owner_id), pg_column_toast_chunk_id(model))),
					count(*)::float8 / count(distinct (ctid::text::point)[0])
				from meaning_vectors group by 1, 2 order by 1, 2`)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			read := 0
			for rows.Next() {
				var partition, kind string
				var all, vectors, right, vectorsOut, embeddingsOut, textsOut int
				var onAPage float64
				if err := rows.Scan(&partition, &kind, &all, &vectors, &right, &vectorsOut, &embeddingsOut, &textsOut, &onAPage); err != nil {
					t.Fatal(err)
				}
				read++
				item := slices.Contains(itemVectorKinds, kind)
				wantVectors, wantVectorsOut, wantTextsOut := 0, 0, 0
				if item {
					wantVectors = perKind
					if !test.vectorsToo {
						wantVectorsOut = perKind
					}
					if !test.textsInRow {
						wantTextsOut = perKind
					}
				}
				if all != perKind || vectors != wantVectors || right != wantVectors || vectorsOut != wantVectorsOut || embeddingsOut != perKind || textsOut != wantTextsOut {
					t.Errorf("%s, %s: of %d rows %d have item_vector, %d of them equal to embedding; outside the row stand %d of item_vector, %d of embedding, %d with one of the texts; want %d rows, %d and %d, outside %d, %d, %d",
						partition, kind, all, vectors, right, vectorsOut, embeddingsOut, textsOut, perKind, wantVectors, wantVectors, wantVectorsOut, perKind, wantTextsOut)
				}
				if inRow := item && test.vectorsToo; inRow != (onAPage <= 2) || onAPage < 1.5 {
					t.Errorf("%s, %s: %.2f rows a page; two vectors fill a page: %t", partition, kind, onAPage, inRow)
				}
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if read != 10 {
				t.Errorf("read %d kinds of two partitions, want 10", read)
			}
			if test.setting != "" {
				return
			}
			fromTheRow, fromOutside := blocksOfVectors(t, ctx, db, "item_vector"), blocksOfVectors(t, ctx, db, "embedding")
			if fromTheRow*3 > fromOutside {
				t.Errorf("a read of a project's messages takes %d blocks for item_vector and %d for embedding, want a third or less", fromTheRow, fromOutside)
			}
		})
	}
}

// TestAnItemVectorIsOfAUsualLength: half precision rounds a very short or very long vector worse than a search
// allows for, so such an item has no vector in its row.
func TestAnItemVectorIsOfAUsualLength(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := openLabelTestStore(t)
	execFixture(t, ctx, db, "write vectors of several lengths", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select 'LABL', 'issue', length, length, 'user', 'test', array_fill((length::float8 / sqrt(1536))::real, array[1536])::vector(1536)::halfvec(1536)
		  from unnest(array['0.01', '0.09', '0.11', '1', '990', '1010']) length`)
	var held string
	if err := db.Pool.QueryRow(ctx, `select string_agg(id, ' ' order by id::float8) filter (where item_vector = embedding) || ', none: ' || string_agg(id, ' ' order by id::float8) filter (where item_vector is null)
		from meaning_vectors`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if want := "0.11 1 990, none: 0.01 0.09 1010"; held != want {
		t.Errorf("the vectors of these lengths stand in their rows: %s; want %s", held, want)
	}
}

func blocksOfVectors(t *testing.T, ctx context.Context, db *Store, column string) int {
	t.Helper()
	var text []byte
	if err := db.Pool.QueryRow(ctx, `explain (analyze, buffers, format json) select sum(l2_norm(`+column+`)) from meaning_vectors
		where project_key = 'LABL' and kind = 'message_block'`).Scan(&text); err != nil {
		t.Fatal(err)
	}
	var plans []struct {
		Plan struct {
			Hit  int `json:"Shared Hit Blocks"`
			Read int `json:"Shared Read Blocks"`
		}
	}
	if err := json.Unmarshal(text, &plans); err != nil {
		t.Fatal(err)
	}
	return plans[0].Plan.Hit + plans[0].Plan.Read
}

// giveOlderEmbeddings lets the fixtures that write to embeddings_given run on a schema whose embeddings hold
// the vectors themselves.
func giveOlderEmbeddings(t *testing.T, ctx context.Context, db *Store) {
	t.Helper()
	execFixture(t, ctx, db, "name embeddings as the fixtures do", `create view embeddings_given as select * from embeddings`)
}

func kindsFilled(t *testing.T, ctx context.Context, db *Store) string {
	t.Helper()
	var filled string
	if err := db.Pool.QueryRow(ctx, `select coalesce(string_agg(k, ' ' order by n) filter (where meaning_vectors_kind_filled(k)), 'none')
		from unnest(meaning_vectors_fill_order()) with ordinality o(k, n)`).Scan(&filled); err != nil {
		t.Fatal(err)
	}
	return filled
}

// TestTheItemVectorMigrationSetsTheFillInItsNewOrder: a fill that stood at the comments or the documents had
// copied no issue and no message, so it goes back to the issues and no kind counts as copied too early.
// A fill that is not done waits for somebody to resume it.
func TestTheItemVectorMigrationSetsTheFillInItsNewOrder(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, fill, want, filled string }{
		{"never run", `kind = '', id = '', done = false`, "|, paused, pauses before comment_block", "none"},
		{"in the asks", `kind = 'ask_part', id = 'ask/a#p1', done = false`, "ask_part|ask/a#p1, paused, pauses before comment_block", "none"},
		{"in the comments", `kind = 'comment_block', id = 'comment/c#b1', done = false`, "issue|, paused, pauses before comment_block", "ask_part"},
		{"in the documents", `kind = 'document_block', id = 'd#b1', done = false`, "issue|, paused, pauses before comment_block", "ask_part"},
		{"in the issues", `kind = 'issue', id = 'LABL-1', done = false`, "issue|LABL-1, paused, pauses before comment_block", "ask_part"},
		{"in the messages", `kind = 'message_block', id = 'message/m#b1', done = false`, "message_block|message/m#b1, paused, pauses before comment_block", "ask_part issue"},
		{"done", `kind = 'message_block', id = 'message/m#b1', done = true`, "message_block|message/m#b1, not paused, pauses before no kind", "ask_part issue message_block comment_block document_block"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			db := openMigratedTestStore(t, meaningVectorsItemVectorVersion-1)
			execFixture(t, ctx, db, "set the fill", `update meaning_vectors_fill set paused = false, `+test.fill)
			if err := db.migrate(ctx, migrationsThrough(t, meaningVectorsItemVectorVersion)); err != nil {
				t.Fatalf("migrate: %v", err)
			}
			var got string
			if err := db.Pool.QueryRow(ctx, `select kind || '|' || id || case when paused then ', paused' else ', not paused' end || ', pauses before ' || coalesce(pause_before, 'no kind') from meaning_vectors_fill`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Errorf("the fill stands at %q, want %q", got, test.want)
			}
			if got := kindsFilled(t, ctx, db); got != test.filled {
				t.Errorf("kinds that count as copied: %s; want %s", got, test.filled)
			}
		})
	}
}

// TestTheItemVectorMigrationChangesEachTableOfAProject: the migration finds one project's table attached and
// another's apart from meaning_vectors, where the server left it between two steps of its move. The server
// attaches that one afterwards, which PostgreSQL refuses where the columns differ.
func TestTheItemVectorMigrationChangesEachTableOfAProject(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := openMigratedTestStore(t, meaningVectorsItemVectorVersion-1)
	giveOlderEmbeddings(t, ctx, db)
	execFixture(t, ctx, db, "end the fill", `update meaning_vectors_fill set done = true, paused = false`)
	attached := seedPartitionedProject(t, db, "MVATTACHED", 3)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "leave the check of its vectors open", `create table public.`+attached.partition+meaningVectorUncheckedSuffix+` as select ''::text as kind, ''::text as id`)
	apart := seedPartitionedProject(t, db, "MVAPART", 3)
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		next, err := attachMeaningVectorPartitionAtOnce(ctx, tx, apart.key, 1)
		if err == nil && next != fillMeaningVectors {
			t.Errorf("with more vectors than a batch the next step is %d, want %d, and the table apart", next, fillMeaningVectors)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(ctx, migrationsThrough(t, meaningVectorsItemVectorVersion)); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, table := range []string{"meaning_vectors", "meaning_vectors_default", attached.partition, apart.partition} {
		var storage string
		if err := db.Pool.QueryRow(ctx, `select coalesce(string_agg(attname || ' ' || attstorage::text, ', ' order by attname), 'none') from pg_attribute
			where attrelid = to_regclass('public.' || $1) and attname in ('id', 'owner_id', 'model', 'item_vector')`, table).Scan(&storage); err != nil {
			t.Fatal(err)
		}
		if want := "id m, item_vector p, model m, owner_id m"; storage != want {
			t.Errorf("after the migration the columns of %s are stored as %s; want %s", table, storage, want)
		}
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	attached.requireVectors(t, "after the migration", attached.partition, "", "")
	apart.requireVectors(t, "after the attach that comes next", apart.partition, "", "")
}

// TestTheItemVectorMigrationLosesNoSaveAndNoRepeat: a fill that has never run writes every copy, so the
// migration empties the table. A save that is open while the migration waits loses its copy with the
// others, and the fill makes it. The repeat queue names owners and no copy, so its rows stay, and the
// first graph build marks the repeats among the copies that the fill made.
func TestTheItemVectorMigrationLosesNoSaveAndNoRepeat(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := openMigratedTestStore(t, meaningVectorsItemVectorVersion-1)
	facts.LoadHandWrittenRows(t, db.Pool)
	giveOlderEmbeddings(t, ctx, db)
	seedTextRepeats(t, seedLabelProject(t, db))
	execFixture(t, ctx, db, "set the fill to its start", `update meaning_vectors_fill set kind = '', id = '', done = false, paused = false`)
	queued := repeatQueue(t, ctx, db)
	if len(queued) == 0 {
		t.Fatal("the repeat queue is empty before the migration")
	}
	save, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the save: %v", err)
	}
	defer save.Rollback(ctx)
	if _, err := save.Exec(ctx, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('issue', 'LABL-1', 'text', 'saved', 'saved', `+readableCopiesVector+`, 'model', now())`); err != nil {
		t.Fatalf("save the issue's vector: %v", err)
	}
	migrated := make(chan error, 1)
	go func() { migrated <- db.migrate(ctx, migrationsThrough(t, meaningVectorsItemVectorVersion)) }()
	awaitMigrationLockWait(t, db, BackendPID(save))
	if err := save.Commit(ctx); err != nil {
		t.Fatalf("commit the save: %v", err)
	}
	if err := testwait.Receive(t, "the migration", migrated); err != nil {
		t.Fatalf("migrate beside the save: %v", err)
	}
	copies := func() string {
		t.Helper()
		var counted string
		if err := db.Pool.QueryRow(ctx, `select count(v.id) || ' of ' || count(*) from embeddings e left join meaning_vectors v
			on v.kind = e.kind and v.id = e.id and v.model = e.model and v.embedding = e.embedding::halfvec(1536) where e.embedding is not null`).Scan(&counted); err != nil {
			t.Fatal(err)
		}
		return counted
	}
	if got := copies(); got != "0 of 9" {
		t.Errorf("after the migration %s vectors have their copy, want 0 of 9", got)
	}
	if got := repeatQueue(t, ctx, db); !slices.Equal(got, queued) {
		t.Errorf("after the migration the repeat queue holds %q, want the %q from before", got, queued)
	}
	for done := false; !done; {
		var paused bool
		if err := db.Pool.QueryRow(ctx, `select done, paused from meaning_vectors_fill_batch(200)`).Scan(&done, &paused); err != nil {
			t.Fatalf("fill: %v", err)
		}
		if paused && !done {
			execFixture(t, ctx, db, "resume the fill", `update meaning_vectors_fill set paused = false`)
		}
	}
	if got := copies(); got != "9 of 9" {
		t.Errorf("after the fill %s vectors have their copy, want 9 of 9", got)
	}
	if built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil || len(built) != len(MeaningGraphKinds) {
		t.Fatalf("the first graph pass built %q (%v), want LABL's graphs", built, err)
	}
	if got := repeats(t, ctx, db); len(got) != 3 {
		t.Errorf("the first graph pass marked %q, want the fixture's 3 repeats", got)
	}
	if got := repeatQueue(t, ctx, db); len(got) != 0 {
		t.Errorf("after the first graph pass the repeat queue holds %q, want nothing", got)
	}
}

// TestASearchByTheCopiesAsARequestReadsNoTextThatEmbeddingsHides calls search_texts_copied as dispatch_app, the role
// of a request. It answers the texts of the open project by their copies, nearest first, and no text of the hidden
// project, though dispatch_app may read every copy. Texts 3 and 4 have no copy, so it leaves them out. One rule takes the
// place of the rules of embeddings, so each control fails by its answer and not by an error: the first runs the
// function with its owner's rights, the second keeps a text without a copy.
func TestASearchByTheCopiesAsARequestReadsNoTextThatEmbeddingsHides(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	changeRow(t, db, `insert into projects (key, name, default_assignee) values ('HIDDEN', 'Hidden', 'alice')`)
	changeRow(t, db, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedded_at, covers, project_key)
		select 'message_block', 'message/00000000-0000-4000-8000-' || lpad(n::text, 12, '0') || '#b1', 'text ' || n, 'h', 'h', 'm',
		       now() - interval '1 hour', '{b1}', case n % 2 when 0 then 'HIDDEN' else 'LABL' end
		  from generate_series(1, 8) n`)
	changeRow(t, db, `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select project_key, kind, id, split_part(split_part(id, '#', 1), '/', 2), 'user', model,
		       ('[' || s || ',' || sqrt(1 - s * s) || repeat(',0', 1534) || ']')::halfvec(1536)
		  from embeddings cross join lateral (select 1 - 0.1 * right(text_snapshot, 1)::int as s) near
		 where model = 'm' and text_snapshot not in ('text 3', 'text 4')`)
	const near = `select coalesce(array_agg((right(split_part(n.id, '#', 1), 1))::int order by n.distance, n.id), '{}') from `
	const arguments = `('message_block', 'm', now(), null, ('[1' || repeat(',0', 1535) || ']')::vector, 100)`
	var function string
	if err := db.Pool.QueryRow(t.Context(), `select pg_get_functiondef('public.search_texts_copied(text, text, timestamptz, text, vector, bigint)'::regprocedure)`).Scan(&function); err != nil {
		t.Fatal(err)
	}
	const leftOut = `where compared.distance < 'NaN'`
	if strings.Count(function, leftOut) != 1 {
		t.Fatalf("search_texts_copied holds %q %d times, want once", leftOut, strings.Count(function, leftOut))
	}
	for _, test := range []struct {
		name, change string
		want         []int
	}{
		{"with the caller's rights", ``, []int{1, 5, 7}},
		{"control: with the owner's rights", `alter function public.search_texts_copied(text, text, timestamptz, text, vector, bigint) security definer`, []int{1, 2, 5, 6, 7, 8}},
		{"control: a text without a copy kept", strings.Replace(function, leftOut, "where true", 1), []int{1, 5, 7, 3}},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx, err := db.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			for _, statement := range []string{
				`drop policy dispatch_row_security on public.embeddings`,
				`create policy one_project_alone on public.embeddings for select to dispatch_app using (project_key = 'LABL')`,
				test.change,
				`set local role dispatch_app`,
			} {
				if statement == "" {
					continue
				}
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			var copies int
			var byCopies []int
			if err := tx.QueryRow(t.Context(), `select (select count(item_vector) from public.meaning_vectors),
				(`+near+`public.search_texts_copied`+arguments+` n)`).Scan(&copies, &byCopies); err != nil {
				t.Fatal(err)
			}
			if copies != 6 {
				t.Errorf("dispatch_app reads %d copies, want all 6", copies)
			}
			if !slices.Equal(byCopies, test.want) {
				t.Errorf("search_texts_copied answers the texts %v, want %v", byCopies, test.want)
			}
		})
	}
}

// TestASearchByTheCopiesReadsNoCopyOfAPartitionThatItsSnapshotDoesNotShow: a project goes private and back, and a
// writer leaves an old copy of its nearest text in the detached partition. The partition is attached after the search
// took its snapshot, so PostgreSQL plans with it, while the newer copies stand where the plan of the project no longer
// looks. So of the project the search finds no copy, and the read of a move answers that the project moves, which marks
// a search at a past time. Of every project it finds the newer copies. The control counts a copy of every partition, and
// finds the old copy.
func TestASearchByTheCopiesReadsNoCopyOfAPartitionThatItsSnapshotDoesNotShow(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	p := seedPartitionedProject(t, db, "MVSNAP", 5)
	execFixture(t, ctx, db, "queue the texts", `insert into embedding_queue (kind, id, text_snapshot, content_hash, project_key)
		select kind, id, text_snapshot, content_hash, project_key from embeddings where project_key = $1 on conflict do nothing`, p.key)
	const turned = `select from embeddings_store(array['issue'], array[$1::text], array['[' || $2::float8 || ',' || sqrt(1 - $2::float8 * $2::float8) || repeat(',0', 1534) || ']'], 'test')`
	for n := 1; n <= 5; n++ {
		execFixture(t, ctx, db, "turn a text from the query", turned, fmt.Sprintf("MVSNAP-%d", n), 0.1*float64(n))
	}
	p.attach(t)
	p.record(t, "private", 1, "committed")
	p.step(t)
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := writer.Exec(ctx, turned, "MVSNAP-1", 0.9); err != nil {
		t.Fatal(err)
	}
	p.runPass(t, 5)
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if older, newer := p.rowsIn(t, p.partition), p.rowsIn(t, "meaning_vectors_default"); older != 1 || newer != 5 {
		t.Fatalf("before the switch back the detached partition holds %d vectors and the default partition %d, want the older one and all 5", older, newer)
	}
	search, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = search.Rollback(context.WithoutCancel(ctx)) }()
	var snapshot string
	if err := search.QueryRow(ctx, `select pg_current_snapshot()::text`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	const nearest = `select coalesce(array_agg(n.id order by n.distance, n.id), '{}') from public.search_texts_copied`
	const arguments = `('issue', 'test', now() + interval '1 hour', $1, ('[1' || repeat(',0', 1535) || ']')::vector, 3) n`
	answers := func(reader Queryer, project *string) (byCopies []string) {
		t.Helper()
		if err := reader.QueryRow(ctx, nearest+arguments, project).Scan(&byCopies); err != nil {
			t.Fatal(err)
		}
		return byCopies
	}
	want := []string{"MVSNAP-1", "MVSNAP-5", "MVSNAP-4"}
	if byCopies := answers(db.Pool, &p.key); !slices.Equal(byCopies, want) {
		t.Fatalf("before the partition is attached the nearest texts by the copies are %q, want %q", byCopies, want)
	}
	p.record(t, "public", 2, "cancelled")
	p.runPass(t, 2)
	if !p.attached(t) {
		t.Fatal("the partition is not attached, so the search meets nothing new")
	}
	for _, of := range []struct {
		project *string
		want    []string
	}{{&p.key, nil}, {nil, want}} {
		if byCopies := answers(search, of.project); !slices.Equal(byCopies, of.want) {
			t.Errorf("of the project %v the nearest texts by the copies are %q, want %q", of.project, byCopies, of.want)
		}
	}
	var moved bool
	if err := search.QueryRow(ctx, MeaningVectorsMovedSQL, []string{p.key}).Scan(&moved); err != nil || !moved {
		t.Errorf("the read of a move answers %t (%v) for the project, want true, so that a search marks the copies that it did not find", moved, err)
	}
	if err := db.Pool.QueryRow(ctx, MeaningVectorsMovedSQL, []string{p.key}).Scan(&moved); err != nil || moved {
		t.Errorf("control: in a snapshot after the attach the read of a move answers %t (%v), want false", moved, err)
	}
	var function string
	if err := search.QueryRow(ctx, `select pg_get_functiondef('public.search_texts_copied(text, text, timestamptz, text, vector, bigint)'::regprocedure)`).Scan(&function); err != nil {
		t.Fatal(err)
	}
	const condition = `c.tableoid = any (v_partitions)`
	if strings.Count(function, condition) != 1 {
		t.Fatalf("the function holds %q %d times, want once", condition, strings.Count(function, condition))
	}
	if _, err := search.Exec(ctx, strings.Replace(function, condition, "true", 1)); err != nil {
		t.Fatal(err)
	}
	if byCopies := answers(search, &p.key); !slices.Equal(byCopies, []string{"MVSNAP-1"}) {
		t.Errorf("the control, which counts the copies of every partition, answers %q, want the old copy of MVSNAP-1 alone", byCopies)
	}
}
