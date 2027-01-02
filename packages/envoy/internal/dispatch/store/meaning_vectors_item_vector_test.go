package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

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
			execFixture(t, ctx, db, "set the fill", `update meaning_vectors_fill set paused = false, requires_backup = false, `+test.fill)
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
	execFixture(t, ctx, db, "end the fill", `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`)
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

// TestABatchThatWaitsForTheItemVectorMigrationMovesNoFill: a batch that waits for the migration's lock goes on with
// the function of the release before. At the end of the asks that function takes the comments next, and the
// issues and messages would then count as copied. The test holds the migration's lock itself and runs the
// migration under it, so no time limit of the migration decides whether the batch waits.
func TestABatchThatWaitsForTheItemVectorMigrationMovesNoFill(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := openMigratedTestStore(t, meaningVectorsItemVectorVersion-1)
	execFixture(t, ctx, db, "set the fill to the end of the asks", `update meaning_vectors_fill set kind = 'ask_part', id = 'zzzz', done = false, paused = false, requires_backup = false`)
	migration, err := migrationFiles.ReadFile("migrations/20270101053000_meaning_vectors_item_vector.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	migrator, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer migrator.Close(ctx)
	migrating, err := migrator.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer migrating.Rollback(ctx)
	readerSQL(t, migrating, `lock table meaning_vectors_fill in access exclusive mode`)
	filler, batch := singleConnection(t, db)
	batched := make(chan error, 1)
	go func() {
		_, err := filler.FillMeaningVectorsBatch(ctx)
		batched <- err
	}()
	if err, early := awaitBlockedBy(t, db, migrator.PgConn().PID(), batch, batched); early {
		t.Fatalf("the batch ended with %v before it waited for the migration's lock", err)
	}
	readerSQL(t, migrating, string(migration))
	if err := migrating.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the batch", batched); !errors.Is(err, ErrMeaningVectorsFillPaused) {
		t.Errorf("the batch that waited ended with %v, want %v", err, ErrMeaningVectorsFillPaused)
	}
	if filled := kindsFilled(t, ctx, db); filled != "none" && filled != "ask_part" {
		t.Errorf("after the batch %s count as copied, want the asks at most", filled)
	}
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
	seedTextRepeats(t, seedLabelProject(t, db))
	execFixture(t, ctx, db, "set the fill to its start", `update meaning_vectors_fill set kind = '', id = '', done = false, paused = false, requires_backup = false`)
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
		batch, err := db.FillMeaningVectorsBatch(ctx)
		if errors.Is(err, ErrMeaningVectorsFillPaused) {
			execFixture(t, ctx, db, "resume the fill", `update meaning_vectors_fill set paused = false`)
		} else if err != nil {
			t.Fatalf("fill: %v", err)
		}
		done = batch.Done
	}
	if got := copies(); got != "9 of 9" {
		t.Errorf("after the fill %s vectors have their copy, want 9 of 9", got)
	}
	holder, err := connectForTest(t, ctx, db).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := LockOwner(ctx, holder, ProjectOwner("LABL")); err != nil {
		t.Fatal(err)
	}
	t.Logf("ITEM_GRAPH_HOLDER pid=%d", BackendPID(holder))
	built, graphErr := func() ([]string, error) {
		defer watchItemGraphOpening(t, ctx, db)()
		return db.BuildMeaningVectorIndexes(context.WithValue(ctx, itemGraphOpeningProbe{}, true), GraphBuildBudget{})
	}()
	if err := graphErr; err != nil || len(built) != len(MeaningGraphKinds) {
		t.Fatalf("the first graph pass built %q (%v), want LABL's graphs", built, err)
	}
	if got := repeats(t, ctx, db); len(got) != 3 {
		t.Errorf("the first graph pass marked %q, want the fixture's 3 repeats", got)
	}
	if got := repeatQueue(t, ctx, db); len(got) != 0 {
		t.Errorf("after the first graph pass the repeat queue holds %q, want nothing", got)
	}
}

// TestTheFillPausesOnceBeforeTheKindThatItsRowNames: the fill copies the three kinds of item_vector, and
// stops before the comments until somebody resumes it. Each kind counts as copied from the batch that
// leaves it. While it is paused a save still writes its copy and no graph is built.
func TestTheFillPausesOnceBeforeTheKindThatItsRowNames(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := openLabelTestStore(t)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	owners := seedAVectorOfEachKind(t, ctx, db)
	execFixture(t, ctx, db, "empty the copies", `truncate meaning_vectors`)
	execFixture(t, ctx, db, "start the fill", `update meaning_vectors_fill set kind = '', id = '', done = false, paused = false, requires_backup = false, pause_before = 'comment_block'`)
	var steps []string
	fill := func() error {
		t.Helper()
		for range 20 {
			batch, err := db.FillMeaningVectorsBatch(ctx)
			if now := kindsFilled(t, ctx, db); len(steps) == 0 || steps[len(steps)-1] != now {
				steps = append(steps, now)
			}
			if err != nil || batch.Done {
				return err
			}
		}
		return errors.New("the fill did not end in 20 batches")
	}
	copied := func() string {
		t.Helper()
		var kinds string
		if err := db.Pool.QueryRow(ctx, `select coalesce(string_agg(kind, ' ' order by array_position(meaning_vectors_fill_order(), kind)), 'none') from meaning_vectors`).Scan(&kinds); err != nil {
			t.Fatal(err)
		}
		return kinds
	}
	if err := fill(); !errors.Is(err, ErrMeaningVectorsFillPaused) {
		t.Fatalf("the fill ended with %v, want its pause", err)
	}
	if got, want := copied(), "ask_part issue message_block"; got != want {
		t.Fatalf("at the pause the copies are of %s, want %s", got, want)
	}
	if got, want := strings.Join(steps, ", "), "none, ask_part, ask_part issue, ask_part issue message_block"; got != want {
		t.Errorf("the kinds that count as copied went: %s; want %s", got, want)
	}
	if built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil || len(built) != 0 {
		t.Errorf("at the pause the graph pass built %v, error %v; want none", built, err)
	}
	execFixture(t, ctx, db, "save the message and the comment again", `update embeddings set embedding = ('[' || array_to_string(array_fill(-0.01::real, array[1536]), ',') || ']')::vector where kind in ('message_block', 'comment_block')`)
	saved := map[string]string{}
	rows, err := db.Pool.Query(ctx, `select v.kind, v.owner_id from meaning_vectors v join embeddings e using (kind, id)
		where v.embedding = e.embedding::halfvec(1536) and v.kind in ('message_block', 'comment_block')`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var kind, owner string
		if err := rows.Scan(&kind, &owner); err != nil {
			t.Fatal(err)
		}
		saved[kind] = owner
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"message_block": owners["message_block"], "comment_block": owners["comment_block"]}; !maps.Equal(saved, want) {
		t.Errorf("a save at the pause wrote the copies %v, want %v", saved, want)
	}
	if _, err := db.FillMeaningVectorsBatch(ctx); !errors.Is(err, ErrMeaningVectorsFillPaused) {
		t.Errorf("a batch before the resume: %v, want the pause", err)
	}
	execFixture(t, ctx, db, "resume the fill", `update meaning_vectors_fill set paused = false`)
	if err := fill(); err != nil {
		t.Fatalf("after the resume: %v", err)
	}
	if got, want := fmt.Sprint(copied(), "; ", kindsFilled(t, ctx, db)), "ask_part issue message_block comment_block document_block; ask_part issue message_block comment_block document_block"; got != want {
		t.Errorf("at the end the copies and the kinds that count as copied are %s; want %s", got, want)
	}
}

// TestASearchByTheCopiesAsARequestReadsNoTextThatEmbeddingsHides calls search_texts_copied as dispatch_app, the role
// of a request. It answers the texts that search_texts_nearest answers the same reader, in the same order, and no text
// of the hidden project, though dispatch_app may read every copy. The copy of text 5 is wrong and its owner waits for a
// repair, so the text comes in its right place only where the queue is read with its owner's rights. One rule takes the
// place of the rules of embeddings, and dispatch_app may read the queue, which its policy shows as empty, so each
// control fails by its answer and not by an error.
func TestASearchByTheCopiesAsARequestReadsNoTextThatEmbeddingsHides(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	changeRow(t, db, `insert into projects (key, name, default_assignee) values ('HIDDEN', 'Hidden', 'alice')`)
	changeRow(t, db, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		select 'message_block', 'message/00000000-0000-4000-8000-' || lpad(n::text, 12, '0') || '#b1', 'text ' || n, 'h', 'h', 'm',
		       ('[' || s || ',' || sqrt(1 - s * s) || repeat(',0', 1534) || ']')::vector, now() - interval '1 hour', '{b1}', case n % 2 when 0 then 'HIDDEN' else 'LABL' end
		  from (select n, 1 - 0.1 * n as s from generate_series(1, 8) n) texts`)
	changeRow(t, db, `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select project_key, kind, id, split_part(split_part(id, '#', 1), '/', 2), 'user', model,
		       case text_snapshot when 'text 5' then ('[-1' || repeat(',0', 1535) || ']')::halfvec(1536) else embedding::halfvec(1536) end
		  from embeddings where model = 'm' and text_snapshot not in ('text 3', 'text 4')`)
	changeRow(t, db, `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('message_block', 'message/00000000-0000-4000-8000-000000000005')`)
	const near = `select coalesce(array_agg((right(split_part(n.id, '#', 1), 1))::int order by n.distance, n.id), '{}') from `
	const arguments = `('message_block', 'm', now(), null, ('[1' || repeat(',0', 1535) || ']')::vector`
	for _, test := range []struct {
		name, change string
		want         []int
	}{
		{"with the caller's rights", ``, []int{1, 3, 5, 7}},
		{"control: with the owner's rights", `alter function public.search_texts_copied(text, text, timestamptz, text, vector, bigint) security definer`, []int{1, 2, 3, 4, 5, 6, 7, 8}},
		{"control: the queue read with the caller's rights", `alter function public.dispatch_meaning_owners_queued(text) security invoker`, []int{1, 3, 7, 5}},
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
				`grant select on public.meaning_vectors_owner_repairs to dispatch_app`,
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
			var copies, queued int
			var byCopies, byVectors []int
			if err := tx.QueryRow(t.Context(), `select (select count(item_vector) from public.meaning_vectors), (select count(*) from public.meaning_vectors_owner_repairs),
				(`+near+`public.search_texts_copied`+arguments+`, 100) n), (`+near+`public.search_texts_nearest`+arguments+`) n)`).Scan(&copies, &queued, &byCopies, &byVectors); err != nil {
				t.Fatal(err)
			}
			if copies != 6 || queued != 0 {
				t.Errorf("dispatch_app reads %d copies and %d rows of the queue, want all 6 copies and no row", copies, queued)
			}
			if !slices.Equal(byVectors, []int{1, 3, 5, 7}) {
				t.Errorf("search_texts_nearest answers the texts %v, want those of the open project", byVectors)
			}
			if !slices.Equal(byCopies, test.want) {
				t.Errorf("search_texts_copied answers the texts %v, want %v", byCopies, test.want)
			}
		})
	}
}

// TestASearchByTheCopiesReadsNoCopyOfAPartitionThatItsSnapshotDoesNotShow: a project goes private and back, and a
// writer leaves an old copy of its nearest text in the detached partition. The partition is attached after the search
// took its snapshot, so PostgreSQL plans with it, while the newer copy stands where the plan no longer looks. The
// control counts a copy of every partition.
func TestASearchByTheCopiesReadsNoCopyOfAPartitionThatItsSnapshotDoesNotShow(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	p := seedPartitionedProject(t, db, "MVSNAP", 5)
	const turned = `update embeddings set embedded_at = now(), embedding = ('[' || $2::float8 || ',' || sqrt(1 - $2::float8 * $2::float8) || repeat(',0', 1534) || ']')::vector where kind = 'issue' and id = $1`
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
	const nearest = `select coalesce(array_agg(n.id order by n.distance, n.id), '{}') from (select * from `
	const arguments = `('issue', 'test', now() + interval '1 hour', $1, ('[1' || repeat(',0', 1535) || ']')::vector`
	answers := func(reader Queryer, project *string) (byCopies, byVectors []string) {
		t.Helper()
		if err := reader.QueryRow(ctx, `select (`+nearest+`public.search_texts_copied`+arguments+`, 3)) n), (`+nearest+`public.search_texts_nearest`+arguments+`) limit 3) n)`, project).Scan(&byCopies, &byVectors); err != nil {
			t.Fatal(err)
		}
		return byCopies, byVectors
	}
	want := []string{"MVSNAP-1", "MVSNAP-5", "MVSNAP-4"}
	if byCopies, byVectors := answers(db.Pool, &p.key); !slices.Equal(byCopies, want) || !slices.Equal(byVectors, want) {
		t.Fatalf("before the partition is attached the nearest texts are %q by the copies and %q by every vector, want %q", byCopies, byVectors, want)
	}
	p.record(t, "public", 2, "cancelled")
	p.runPass(t, 2)
	if !p.attached(t) {
		t.Fatal("the partition is not attached, so the search meets nothing new")
	}
	for _, project := range []*string{&p.key, nil} {
		if byCopies, byVectors := answers(search, project); !slices.Equal(byCopies, want) || !slices.Equal(byVectors, want) {
			t.Errorf("of the project %v the nearest texts are %q by the copies and %q by every vector, want %q", project, byCopies, byVectors, want)
		}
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
	if byCopies, _ := answers(search, &p.key); slices.Equal(byCopies, want) {
		t.Errorf("the control, which counts the copies of every partition, answers %q too, so the old copy shows nothing", byCopies)
	}
}

func watchItemGraphOpening(t *testing.T, ctx context.Context, db *Store) func() {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("open the item graph lock observer: %v", err)
	}
	watching, stop := context.WithCancel(ctx)
	done := make(chan []string, 1)
	go func() {
		var samples []string
		defer func() { done <- samples }()
		defer conn.Close(context.Background())
		const snapshot = `select
			coalesce((select array_agg(l.pid order by l.pid) from pg_locks l
				where l.locktype = 'advisory' and l.granted and l.objsubid = 2
				and l.database = (select oid from pg_database where datname = current_database())
				and l.classid = $1::int4::oid and l.objid = hashtext($2::text)::oid), '{}'::int[]),
			coalesce(jsonb_agg(jsonb_build_object('pid', a.pid, 'state', a.state, 'wait', concat_ws(':', a.wait_event_type, a.wait_event),
				'blockers', case when a.wait_event_type = 'Lock' then pg_blocking_pids(a.pid) else '{}'::int[] end,
				'query', left(a.query, 180)) order by a.pid), '[]'::jsonb)::text
			from pg_stat_activity a where a.datname = current_database() and a.pid <> pg_backend_pid() and a.state <> 'idle'`
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for watching.Err() == nil {
			started := time.Now()
			var holders []int32
			var activity string
			err := conn.QueryRow(watching, snapshot, OwnerLockNamespace, ProjectOwner("LABL").LockKey()).Scan(&holders, &activity)
			if err == nil || watching.Err() == nil {
				samples = append(samples, fmt.Sprintf("at=%s took=%s holders=%v activity=%s error=%v", started.UTC().Format(time.RFC3339Nano), time.Since(started), holders, activity, err))
			}
			select {
			case <-watching.Done():
			case <-ticker.C:
			}
		}
	}()
	return func() {
		stop()
		samples := testwait.Receive(t, "the item graph lock observer", done)
		t.Logf("ITEM_GRAPH_SAMPLE_COUNT count=%d", len(samples))
		for _, sample := range samples {
			t.Logf("ITEM_GRAPH_SAMPLE %s", sample)
		}
	}
}
