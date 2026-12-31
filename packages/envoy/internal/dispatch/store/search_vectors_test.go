package store

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const searchVectorsDiffer = `select count(*) from (
	select kind, id, model, embedded_at, project_key, covers, search_vectors_rounded(embedding) as embedding from embeddings
	where kind in ('issue', 'ask_part', 'message_block') and embedding is not null and model is not null and embedded_at is not null and vector_norm(embedding) > 0
) e full join search_vectors v using (kind, id)
where (e.model, e.embedded_at, e.project_key, e.covers, e.embedding) is distinct from (v.model, v.embedded_at, v.project_key, v.covers, v.embedding)`

func searchVectorSQL(first float64) string {
	return fmt.Sprintf(`(array[%g::real] || array_fill(0.01::real, array[1535]))::vector`, first)
}

func openSearchVectorsStore(t *testing.T) *Store {
	t.Helper()
	db := openLabelTestStore(t)
	execSearchVectors(t, db, `truncate embeddings;
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, project_key, covers)
		select kind, case kind when 'issue' then 'LABL-' || n else 'ask/' || n || '#block' end, 'text', 'hash', 'hash', 'model', `+searchVectorSQL(0.5)+`, now(), 'LABL', array['a']
		from unnest(array['issue', 'ask_part', 'message_block', 'comment_block', 'document_block']) kind, generate_series(1, 30) n`)
	return db
}

func execSearchVectors(t *testing.T, db *Store, sql string) {
	t.Helper()
	if _, err := db.Pool.Exec(testwait.Context(t), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func readSearchVectors[T any](t *testing.T, db *Store, sql string) T {
	t.Helper()
	var value T
	if err := db.Pool.QueryRow(testwait.Context(t), sql).Scan(&value); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return value
}

func fillSearchVectors(t *testing.T, db *Store) (written int64) {
	t.Helper()
	if filling, err := StartSearchVectorsFill(testwait.Context(t), db.Pool); err != nil || !filling {
		t.Fatalf("start the fill: something to fill %t, %v", filling, err)
	}
	for {
		batch, err := FillSearchVectorsBatch(testwait.Context(t), db.Pool)
		if err != nil {
			t.Fatal(err)
		}
		if written += batch.Written; batch.Done {
			return written
		}
	}
}

func requireSearchVectors(t *testing.T, db *Store, after string, ready bool) {
	t.Helper()
	if differ, is := readSearchVectors[int](t, db, searchVectorsDiffer), readSearchVectors[bool](t, db, `select search_vectors_ready()`); is != ready || (differ == 0) != ready {
		t.Fatalf("after %s: %d copies differ and ready is %t, want ready %t and a copy that differs only where it is not ready", after, differ, is, ready)
	}
}

func TestSearchVectorsFollowEveryWriteOfEmbeddings(t *testing.T) {
	t.Parallel()
	db := openSearchVectorsStore(t)
	requireSearchVectors(t, db, "the migration", false)
	if written := fillSearchVectors(t, db); written != 90 {
		t.Fatalf("the fill wrote %d copies, want the 90 of the three kinds that a search compares", written)
	}
	requireSearchVectors(t, db, "the fill", true)
	for _, write := range []struct{ name, sql string }{
		{"a changed text that keeps its vector", `update embeddings set content_hash = 'new', covers = array['a', 'b'], project_key = null where id like '%1'`},
		{"a new vector", `update embeddings set embedding = ` + searchVectorSQL(0.7) + `, embedded_at = now() where id like '%2%'`},
		{"a new vector and nothing else", `update embeddings set embedding = ` + searchVectorSQL(0.8) + ` where id like '%3%'`},
		{"a vector of length 0", `update embeddings set embedding = array_fill(0::real, array[1536])::vector where id like '%3'`},
		{"a vector too short for the margin", `update embeddings set embedding = (array[0.0001::real] || array_fill(0::real, array[1535]))::vector where id like '%4'`},
		{"a vector too long for the margin", `update embeddings set embedding = (array[2000::real] || array_fill(0::real, array[1535]))::vector where id like '%3'`},
		{"another model", `update embeddings set model = 'other' where id like '%4%'`},
		{"a cleared vector", `update embeddings set embedding = null, model = null where id like '%5%'`},
		{"a cleared time", `update embeddings set embedded_at = null where id like '%6%'`},
		{"a vector again", `update embeddings set embedding = ` + searchVectorSQL(0.9) + `, model = 'model', embedded_at = now() where id like '%5%' or id like '%6%'`},
		{"another id", `update embeddings set id = id || 'moved' where id like '%7%'`},
		{"a kind that no copy holds", `update embeddings set kind = 'comment_block', id = 'out/' || id where kind = 'issue' and id like '%8%'`},
		{"a kind that the copy holds", `update embeddings set kind = 'message_block', id = 'in/' || id where kind = 'document_block'`},
		{"a delete", `delete from embeddings where id like '%9%'`},
		{"a delete and an insert in one statement", `with gone as (delete from embeddings where kind = 'issue' and id = 'LABL-10' returning *)
			insert into embeddings (kind, id, text_snapshot, content_hash, model, embedding, embedded_at) select kind, id || '-new', text_snapshot, content_hash, model, embedding, embedded_at from gone`},
		{"a write of a session in replica mode", `set session_replication_role = replica; update embeddings set covers = array['replica'] where id like '%1%'; reset session_replication_role`},
	} {
		execSearchVectors(t, db, write.sql)
		requireSearchVectors(t, db, write.name, true)
	}

	execSearchVectors(t, db, `create table copies_before as select kind, id, xmin::text as written from search_vectors`)
	execSearchVectors(t, db, `update embeddings set attempt_count = attempt_count + 1, next_attempt_at = now(), content_hash = 'newer', project_key = project_key, covers = covers`)
	if rewritten := readSearchVectors[int](t, db, `select count(*) from search_vectors v join copies_before b using (kind, id) where v.xmin::text <> b.written`); rewritten != 0 {
		t.Errorf("a write of the queue's own columns rewrote %d copies, want none", rewritten)
	}

	execSearchVectors(t, db, `begin; alter table embeddings disable trigger all;
		update embeddings set covers = array['past the triggers'] where id like '%1%';
		delete from embeddings where kind = 'issue' and id = 'LABL-20';
		insert into embeddings (kind, id, text_snapshot, content_hash, model, embedding, embedded_at) values ('issue', 'LABL-99', 'text', 'hash', 'model', `+searchVectorSQL(0.1)+`, now());
		alter table embeddings enable trigger all;
		alter table embeddings enable always trigger search_vectors_insert; alter table embeddings enable always trigger search_vectors_update;
		alter table embeddings enable always trigger search_vectors_delete; alter table embeddings enable always trigger search_vectors_truncate; commit`)
	requireSearchVectors(t, db, "a load past the triggers", false)
	fillSearchVectors(t, db)
	requireSearchVectors(t, db, "the fill that follows it", true)

	for _, change := range []struct{ name, sql string }{
		{"another build's function", `do $$ begin execute pg_get_functiondef('public.search_vectors_sync(text, text)'::regprocedure); end $$`},
		{"another build's trigger", `drop trigger search_vectors_update on embeddings;
			create trigger search_vectors_update after update of embedding on embeddings for each row execute function search_vectors_follow();
			alter table embeddings enable always trigger search_vectors_update; comment on trigger search_vectors_update on embeddings is 'definition of another build';
			update search_vectors_fill set triggers = search_vectors_triggers();
			update embeddings set covers = array['unseen'] where id like '%2%'`},
		{"a drift that somebody found", `delete from search_vectors where id like '%3%'; update search_vectors_fill set ready = false, triggers = null`},
	} {
		execSearchVectors(t, db, change.sql)
		if change.name != "another build's trigger" && readSearchVectors[bool](t, db, `select search_vectors_ready()`) {
			t.Errorf("%s leaves the copy ready", change.name)
		}
		fillSearchVectors(t, db)
		requireSearchVectors(t, db, "the fill after "+change.name, true)
		execSearchVectors(t, db, `update embeddings set covers = array['followed'] where id like '%2%'`)
		requireSearchVectors(t, db, "a write after "+change.name, true)
	}
	if filling, err := StartSearchVectorsFill(testwait.Context(t), db.Pool); err != nil || filling {
		t.Errorf("a whole copy is filled again: %t, %v", filling, err)
	}

	execSearchVectors(t, db, `update search_vectors_fill set ready = false, triggers = null, paused = true`)
	if filling, err := StartSearchVectorsFill(testwait.Context(t), db.Pool); err != nil || filling {
		t.Errorf("a fill that is switched off starts: %t, %v", filling, err)
	}
	execSearchVectors(t, db, `truncate embeddings`)
	if left := readSearchVectors[int](t, db, `select count(*) from search_vectors`); left != 0 {
		t.Errorf("a truncate of embeddings left %d copies", left)
	}
	applyMigrationFile(t, db, "20261230231500_search_vectors.down.sql")
	execSearchVectors(t, db, `insert into embeddings (kind, id, text_snapshot, content_hash, model, embedding, embedded_at) values ('issue', 'LABL-1', 'text', 'hash', 'model', `+searchVectorSQL(0.1)+`, now())`)
}

func TestSearchVectorsStayEqualThroughRandomWritesBesideTheFill(t *testing.T) {
	t.Parallel()
	for seed := range uint64(6) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			db := openSearchVectorsStore(t)
			random := rand.New(rand.NewPCG(seed, 7377))
			ctx := testwait.Context(t)
			writes := make([]string, 0, 160)
			for step := range cap(writes) {
				kind := []string{"issue", "ask_part", "message_block", "comment_block"}[random.IntN(4)]
				id := fmt.Sprintf("ask/%d#block", 1+random.IntN(40))
				if kind == "issue" {
					id = fmt.Sprintf("LABL-%d", 1+random.IntN(40))
				}
				one := fmt.Sprintf(` where kind = '%s' and id = '%s'`, kind, id)
				writes = append(writes, []string{
					fmt.Sprintf(`insert into embeddings (kind, id, text_snapshot, content_hash, model, embedding, embedded_at) values ('%s', '%s', 'text', 'hash', 'model', %s, now())
						on conflict (kind, id) do update set embedding = excluded.embedding, model = excluded.model, embedded_at = excluded.embedded_at`, kind, id, searchVectorSQL(random.Float64())),
					`delete from embeddings` + one,
					`update embeddings set embedding = null, model = null` + one,
					fmt.Sprintf(`update embeddings set covers = array['%d'], project_key = nullif('LABL', '%s')`, step, []string{"LABL", ""}[random.IntN(2)]) + one,
					fmt.Sprintf(`update embeddings set id = id || 'x'%s and not exists (select from embeddings e where e.kind = embeddings.kind and e.id = embeddings.id || 'x')`, one),
				}[random.IntN(5)])
			}
			began := random.IntN(len(writes) / 2)
			for at, write := range writes {
				if at == began {
					if _, err := StartSearchVectorsFill(ctx, db.Pool); err != nil {
						t.Fatal(err)
					}
				}
				if at >= began && random.IntN(3) == 0 {
					execSearchVectors(t, db, `select * from search_vectors_fill_batch(7)`)
				}
				execSearchVectors(t, db, write)
			}
			if !readSearchVectors[bool](t, db, `select search_vectors_ready()`) {
				fillSearchVectors(t, db)
			}
			requireSearchVectors(t, db, "the writes:\n"+strings.Join(writes, "\n"), true)
		})
	}
}

const (
	searchVectorsWriterKey = `perform pg_advisory_xact_lock_shared(hashtextextended('search_vectors:' || p_kind || '/' || split_part(p_id, '#', 1), 0));`
	searchVectorsGuard     = `if current_setting('transaction_isolation') <> 'read committed' then`
)

func withoutSearchVectorsRule(t *testing.T, db *Store, rule, instead string) {
	t.Helper()
	definition := readSearchVectors[string](t, db, `select pg_get_functiondef('public.search_vectors_sync(text, text)'::regprocedure)`)
	if strings.Count(definition, rule) != 1 {
		t.Fatalf("search_vectors_sync holds %q %d times, want once:\n%s", rule, strings.Count(definition, rule), definition)
	}
	execSearchVectors(t, db, strings.Replace(definition, rule, instead, 1))
}

func TestARemovalBesideTheFillLeavesNoSearchVector(t *testing.T) {
	t.Parallel()
	for name, removal := range map[string]string{
		"delete": `delete from embeddings where kind = 'issue' and id = 'LABL-1'`,
		"clear":  `update embeddings set embedding = null, model = null where kind = 'issue' and id = 'LABL-1'`,
	} {
		for _, control := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, control %t", name, control), func(t *testing.T) {
				t.Parallel()
				db := openSearchVectorsStore(t)
				ctx := testwait.Context(t)
				if _, err := StartSearchVectorsFill(ctx, db.Pool); err != nil {
					t.Fatal(err)
				}
				execSearchVectors(t, db, `update search_vectors_fill set kind = 'issue'`)
				if control {
					withoutSearchVectorsRule(t, db, searchVectorsWriterKey, "")
				}
				fill, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = fill.Rollback(context.Background()) }()
				if _, err := fill.Exec(ctx, `select * from search_vectors_fill_batch(200)`); err != nil {
					t.Fatal(err)
				}
				writer, writerPID := singleConnection(t, db)
				removed := make(chan error, 1)
				go func() {
					_, err := writer.Pool.Exec(context.Background(), removal)
					removed <- err
				}()
				if control {
					if err := testwait.Receive(t, "the removal beside the uncommitted copy", removed); err != nil {
						t.Fatal(err)
					}
				} else {
					testwait.Eventually(t, "the removal to wait for the fill's hold of its owner", func() bool {
						return readSearchVectors[bool](t, db, fmt.Sprintf(`select exists (select from pg_stat_activity where pid = %d and %s)`, writerPID, lockwaittest.WaitingOn("advisory")))
					})
				}
				if err := fill.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if !control {
					if err := testwait.Receive(t, "the removal once the fill committed", removed); err != nil {
						t.Fatal(err)
					}
				}
				if left := readSearchVectors[bool](t, db, `select exists (select from search_vectors where kind = 'issue' and id = 'LABL-1')`); left != control {
					t.Errorf("a copy of the removed text is left: %t, want %t", left, control)
				}
			})
		}
	}
}

func TestTheFillOfTheSearchVectorsGivesWayToAWriter(t *testing.T) {
	t.Parallel()
	db := openSearchVectorsStore(t)
	ctx := testwait.Context(t)
	if _, err := StartSearchVectorsFill(ctx, db.Pool); err != nil {
		t.Fatal(err)
	}
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	if _, err := writer.Exec(ctx, `update embeddings set embedding = `+searchVectorSQL(0.9)+` where kind = 'ask_part' and id = 'ask/7#block'`); err != nil {
		t.Fatal(err)
	}
	if _, err := FillSearchVectorsBatch(ctx, db.Pool); !errors.Is(err, ErrSearchVectorsFillHeld) {
		t.Fatalf("a batch over a row that a writer holds answers %v, want ErrSearchVectorsFillHeld", err)
	}
	if copies := readSearchVectors[int](t, db, `select count(*) from search_vectors`); copies != 0 {
		t.Errorf("the batch that gave way left %d copies", copies)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	fillSearchVectors(t, db)
	requireSearchVectors(t, db, "the writer and the fill", true)
}

func TestARemovalInAFixedSnapshotLeavesNoSearchVector(t *testing.T) {
	t.Parallel()
	const removal = `update embeddings set embedded_at = null where kind = 'issue' and id = 'LABL-1'`
	for _, control := range []bool{false, true} {
		t.Run(fmt.Sprintf("control %t", control), func(t *testing.T) {
			t.Parallel()
			db := openSearchVectorsStore(t)
			ctx := testwait.Context(t)
			if _, err := StartSearchVectorsFill(ctx, db.Pool); err != nil {
				t.Fatal(err)
			}
			if control {
				withoutSearchVectorsRule(t, db, searchVectorsGuard, "if false then")
			}
			writer, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Rollback(context.Background()) }()
			if _, err := writer.Exec(ctx, `select count(*) from embeddings`); err != nil {
				t.Fatal(err)
			}
			fillSearchVectors(t, db)
			_, err = writer.Exec(ctx, removal)
			if !control {
				if !ReadSQLState(err).Is(pgerrcode.ActiveSQLTransaction) {
					t.Fatalf("a removal whose snapshot is older than the copy answers %v, want SQLSTATE %s", err, pgerrcode.ActiveSQLTransaction)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if differ := readSearchVectors[int](t, db, searchVectorsDiffer); differ != 1 {
				t.Errorf("without the guard %d copies differ, want the removed text's", differ)
			}
		})
	}
}

func TestAChangedTextInAFixedSnapshotKeepsItsSearchVectorEqual(t *testing.T) {
	t.Parallel()
	db := openSearchVectorsStore(t)
	fillSearchVectors(t, db)
	if err := pgx.BeginTxFunc(testwait.Context(t), db.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		_, err := tx.Exec(testwait.Context(t), `update embeddings set covers = array['fixed'] where kind = 'issue'`)
		return err
	}); err != nil {
		t.Fatalf("a write that embeddings took before it had a copy is refused: %v", err)
	}
	requireSearchVectors(t, db, "the write", true)
}

func TestTheSearchVectorsTriggersWaitShortlyForALockOnEmbeddings(t *testing.T) {
	t.Parallel()
	db := openSearchVectorsStore(t)
	ctx := testwait.Context(t)
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `lock table embeddings in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	if _, err := StartSearchVectorsFill(ctx, db.Pool); !errors.Is(err, ErrSearchVectorsFillHeld) {
		t.Fatalf("an install beside a vacuum's lock answers %v after %s, want ErrSearchVectorsFillHeld", err, time.Since(began))
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	fillSearchVectors(t, db)
	requireSearchVectors(t, db, "the install that follows", true)
}
