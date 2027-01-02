package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testwait"
)

func repairCount(t *testing.T, db *Store, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := db.Pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func repairRun(t *testing.T, db *Store, limit, want int) {
	t.Helper()
	n, err := RepairMeaningVectorOwners(context.Background(), db.Pool, limit)
	if err != nil || n != want {
		t.Fatalf("repair limit %d: got %d, %v; want %d", limit, n, err, want)
	}
}

// storedVectors stores one vector for each of the ids as a server does: it holds their rows of embeddings, and then
// the key of each owner, until its transaction ends.
func storedVectors(kind, value, model string, ids ...string) string {
	return fmt.Sprintf(`select from public.embeddings where kind = '%[1]s' and id = any(%[2]s) order by id for update;
		insert into public.embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
			select '%[1]s', item.id, coalesce(e.text_snapshot, 'test'), coalesce(e.content_hash, 'v1'), e.covers, e.project_key
			from unnest(%[2]s) item(id) left join public.embeddings e on e.kind = '%[1]s' and e.id = item.id
			on conflict (kind, id) do nothing;
		select from public.embeddings_store(array_fill('%[1]s'::text, array[%[5]d]), %[2]s,
			array_fill(array_fill(%[3]s::real, array[1536])::vector::text, array[%[5]d]), '%[4]s');
		delete from public.embedding_queue where kind = '%[1]s' and id = any(%[2]s)`,
		kind, "array['"+strings.Join(ids, "','")+"']::text[]", value, model, len(ids))
}

func TestMeaningVectorOwnerRepairObservesAfterEnqueueCommit(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	move, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer move.Rollback(ctx)
	if _, err := move.Exec(ctx, `insert into meaning_vectors_owner_repairs (kind,owner_id) values ('issue','LABL-1')`); err != nil {
		t.Fatal(err)
	}
	old, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Rollback(ctx)
	var started time.Time
	var xid string
	if err := old.QueryRow(ctx, `select pg_current_xact_id()::text, transaction_timestamp()`).Scan(&xid, &started); err != nil {
		t.Fatal(err)
	}
	var ordered bool
	if err := move.QueryRow(ctx, `select queued_at < $1 from meaning_vectors_owner_repairs`, started).Scan(&ordered); err != nil || !ordered {
		t.Fatalf("enqueue must precede source transaction: %v, %v", ordered, err)
	}
	if err := move.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	repairRun(t, db, 10, 0)
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where seen_at is not null`); n != 1 {
		t.Fatalf("observed rows = %d, want 1", n)
	}
	var markerAfterCopy bool
	if err := db.Pool.QueryRow(ctx, `select seen_at > $1 from meaning_vectors_owner_repairs`, started).Scan(&markerAfterCopy); err != nil || !markerAfterCopy {
		t.Fatalf("observation follows the in-flight copy xid=%s: %t, error %v", xid, markerAfterCopy, err)
	}
	if err := old.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	repairRun(t, db, 10, 1)
}

func TestMeaningVectorOwnerRepairSkipLockedAndLimit(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	execFixture(t, ctx, db, "seed eligible repairs", `insert into meaning_vectors_owner_repairs(kind,owner_id,seen_at)
		select 'issue', v, clock_timestamp()-interval '1 minute' from unnest(array['missing-1','missing-2','missing-3']) v`)
	lock, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `select id from meaning_vectors_owner_repairs where owner_id='missing-1' for update`); err != nil {
		t.Fatal(err)
	}
	repairRun(t, db, 1, 1)
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`); n != 2 {
		t.Fatalf("remaining queue = %d, want 2", n)
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	repairRun(t, db, 1, 1)
	repairRun(t, db, 1, 1)
	repairRun(t, db, 1, 0)
}

func TestMeaningVectorOwnerRepairPreparedTransaction(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	var maxPrepared int
	if err := db.Pool.QueryRow(ctx, `select current_setting('max_prepared_transactions')::integer`).Scan(&maxPrepared); err != nil {
		t.Fatal(err)
	}
	if maxPrepared == 0 {
		t.Skip("Postgres has prepared transactions disabled")
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	gid := fmt.Sprintf("meaning_owner_repair_%d", BackendPID(tx))
	if _, err := tx.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "enqueue repair", `insert into meaning_vectors_owner_repairs(kind,owner_id) values ('issue','missing')`)
	repairRun(t, db, 10, 0)
	if _, err := pgxConnOf(tx).Exec(ctx, `prepare transaction '`+gid+`'`); err != nil {
		t.Fatal(err)
	}
	prepared := true
	t.Cleanup(func() {
		if prepared {
			execScript(t, ctx, db, "roll back prepared transaction", `rollback prepared '`+gid+`'`)
		}
	})
	var preparedAfterObservation bool
	if err := db.Pool.QueryRow(ctx, `select p.prepared > q.seen_at from pg_prepared_xacts p
		cross join meaning_vectors_owner_repairs q where p.gid=$1`, gid).Scan(&preparedAfterObservation); err != nil || !preparedAfterObservation {
		t.Fatalf("prepared transaction must postdate observation: %t, %v", preparedAfterObservation, err)
	}
	repairRun(t, db, 10, 0)
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`); n != 1 {
		t.Fatalf("prepared transaction lost queue row: %d", n)
	}
	execScript(t, ctx, db, "commit prepared transaction", `commit prepared '`+gid+`'`)
	prepared = false
	repairRun(t, db, 10, 1)
}

func TestMeaningVectorOwnerObservationIsBoundedAndSkipsLocks(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	execFixture(t, ctx, db, "seed unobserved repairs", `insert into meaning_vectors_owner_repairs(kind,owner_id) values
		('issue','missing-1'), ('issue','missing-2'), ('issue','missing-3')`)
	lock, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `select id from meaning_vectors_owner_repairs where owner_id='missing-1' for update`); err != nil {
		t.Fatal(err)
	}
	repairRun(t, db, 1, 0)
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where seen_at is not null and owner_id='missing-2'`); n != 1 {
		t.Fatalf("unlocked observed rows = %d, want 1", n)
	}
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where seen_at is null`); n != 2 {
		t.Fatalf("unobserved rows = %d, want 2", n)
	}
}

func TestMeaningVectorOwnerRepairSkipsNewerPinnedHorizon(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	execFixture(t, ctx, db, "seed earlier repair", `insert into meaning_vectors_owner_repairs(kind,owner_id,seen_at)
		values ('issue','older',clock_timestamp()-interval '1 minute')`)
	old, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Rollback(ctx)
	if _, err := old.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "enqueue newer repair", `insert into meaning_vectors_owner_repairs(kind,owner_id) values ('issue','newer')`)
	repairRun(t, db, 1, 1)
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where owner_id='newer' and seen_at is not null`); n != 1 {
		t.Fatalf("newer pinned entry count = %d, want 1", n)
	}
	if err := old.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	repairRun(t, db, 1, 1)
}

func beginWithoutAStart(t *testing.T, ctx context.Context, session interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}) pgx.Tx {
	t.Helper()
	tx, err := session.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
	if _, err := tx.Exec(ctx, `set local track_activities = off`); err != nil {
		t.Skipf("cannot hide the start of a transaction: %v", err)
	}
	return tx
}

func TestAClaimLooksAgainAtATransactionWithoutAStart(t *testing.T) {
	t.Parallel()
	beforeTheSecondLook := func(t *testing.T, db *Store, act func()) *Pool {
		looks := 0
		return tracedPool(t, db, func(sql string) {
			if sql != `select pg_stat_clear_snapshot()` {
				return
			}
			if looks++; looks == 2 {
				act()
			}
		})
	}
	t.Run("and goes on once it hides none", func(t *testing.T) {
		t.Parallel()
		db := openLabelTestStore(t)
		ctx := testwait.Context(t)
		beginning := beginWithoutAStart(t, ctx, db.Pool)
		seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
		pool := beforeTheSecondLook(t, db, func() { endFixture(t, ctx, beginning) })
		if repaired, err := RepairMeaningVectorOwners(ctx, pool, 10); err != nil || repaired != 1 {
			t.Errorf("beside a transaction without a start in the first look alone the pass repaired %d owners, %v; want 1", repaired, err)
		}
	})
	for _, session := range []struct {
		name string
		same bool
	}{{"another session", false}, {"the same session", true}} {
		t.Run("and takes no entry that was seen since, beside a later transaction of "+session.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			first, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = first.Close(context.WithoutCancel(ctx)) })
			beginning := beginWithoutAStart(t, ctx, first)
			var later pgx.Tx
			pool := beforeTheSecondLook(t, db, func() {
				endFixture(t, ctx, beginning)
				if session.same {
					later = beginWithoutAStart(t, ctx, first)
				} else {
					later = beginWithoutAStart(t, ctx, db.Pool)
				}
				seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
			})
			if repaired, err := RepairMeaningVectorOwners(ctx, pool, 10); err != nil || repaired != 0 {
				t.Errorf("beside a transaction without a start that began after the first look the pass repaired %d owners, %v; want none and no error", repaired, err)
			}
			if later == nil {
				t.Fatal("control: the claim looked only once")
			}
			if queued := queuedOwners(t, ctx, db); !slices.Equal(queued, []string{repairedDocument}) {
				t.Errorf("after that pass the queue is %q, want the owner that was seen after the first look", queued)
			}
			endFixture(t, ctx, later)
			repairRun(t, db, 10, 1)
		})
	}
}

func endFixture(t *testing.T, ctx context.Context, tx pgx.Tx) {
	t.Helper()
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestMeaningVectorOwnerRepairRejectsUnknownActivity(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	execFixture(t, ctx, db, "seed repair", `insert into meaning_vectors_owner_repairs(kind,owner_id,seen_at)
		values ('issue','missing',clock_timestamp()-interval '1 minute')`)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local track_activities = off`); err != nil {
		t.Skipf("cannot disable tracking for control: %v", err)
	}
	if _, err := tx.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	n, err := RepairMeaningVectorOwners(ctx, db.Pool, 10)
	if n != 0 || !errors.Is(err, ErrMeaningVectorOwnerRepairStatisticsUnavailable) {
		t.Fatalf("unknown activity: got %d, %v; want statistics sentinel", n, err)
	}
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`); n != 1 {
		t.Fatalf("unknown activity lost queue row: %d", n)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	repairRun(t, db, 10, 1)
}

func TestMeaningVectorOwnerRepairIgnoresOtherDatabaseTransactions(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	other := openLabelTestStore(t)
	ctx := context.Background()
	old, err := other.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Rollback(ctx)
	var pid int
	if err := old.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "seed repair", `insert into meaning_vectors_owner_repairs(kind,owner_id,seen_at)
		values ('issue','missing',clock_timestamp())`)
	var wouldBlockWithoutDatabaseFilter bool
	if err := db.Pool.QueryRow(ctx, `select exists (
		select 1 from pg_stat_activity a, meaning_vectors_owner_repairs q
		 where a.pid=$1 and a.xact_start < q.seen_at
	)`, pid).Scan(&wouldBlockWithoutDatabaseFilter); err != nil || !wouldBlockWithoutDatabaseFilter {
		t.Fatalf("control: unscoped activity would block=%t, error=%v", wouldBlockWithoutDatabaseFilter, err)
	}
	repairRun(t, db, 10, 1)
}

func TestMeaningVectorRepairSkipsLockedSourceAndRetries(t *testing.T) {
	t.Parallel()
	db := openProjectMoveTestStore(t)
	ctx := context.Background()
	execFixture(t, ctx, db, "create destination", `insert into projects(key,name,default_assignee) values ('MVTO','Destination','alice@example.test')`)
	execFixture(t, ctx, db, "seed source", `insert into embeddings_given (kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
		values ('issue','LABL-1','test','v1','v1',('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'first',now())`)
	execFixture(t, ctx, db, "clear bootstrap repairs", `delete from meaning_vectors_owner_repairs`)
	execFixture(t, ctx, db, "move owner", `update issues set project_key='MVTO' where key='LABL-1'`)
	if err := observeMeaningVectorOwnerRepairs(ctx, db.Pool, 20); err != nil {
		t.Fatal(err)
	}
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	var writerPID int
	if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(ctx, storedVectors("issue", "0.5", "second", "LABL-1")); err != nil {
		t.Fatal(err)
	}
	var eligible bool
	if err := db.Pool.QueryRow(ctx, `select a.xact_start > q.seen_at from pg_stat_activity a
		cross join meaning_vectors_owner_repairs q where a.pid=$1 and q.kind='issue' and q.owner_id='LABL-1'`, writerPID).Scan(&eligible); err != nil || !eligible {
		t.Fatalf("control: writer starts after observation=%t error=%v", eligible, err)
	}
	_, err = db.Pool.Exec(ctx, `select 1 from embeddings where kind='issue' and id='LABL-1' for share nowait`)
	if !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("control: source row is not locked: %v", err)
	}
	if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil || n != 0 {
		t.Fatalf("locked source: processed=%d error=%v; want a deferred entry", n, err)
	}
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where kind='issue' and owner_id='LABL-1'`); n != 1 {
		t.Fatalf("locked source lost its queue entry: %d", n)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil || n != 1 {
		t.Fatalf("unlocked source: processed=%d error=%v; want one repair", n, err)
	}
	if held, want := vectorsOfAMovedIssue(t, db), "MVTO LABL-1 0.5"; held != want {
		t.Fatalf("after the repair the vectors are %s, want the writer's alone: %s", held, want)
	}
}

func TestMeaningVectorRepairRemovesMissingSource(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	execFixture(t, ctx, db, "clear bootstrap repairs", `delete from meaning_vectors_owner_repairs`)
	execFixture(t, ctx, db, "seed stale vector", `insert into meaning_vectors(project_key,kind,id,owner_id,author_kind,model,embedding)
		values('LABL','issue','LABL-1','LABL-1','user','old',
		('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536))`)
	execFixture(t, ctx, db, "enqueue owner repair", `select meaning_vectors_sync_owner('issue','LABL-1')`)
	if n := repairCount(t, db, `select count(*) from meaning_vectors where kind='issue' and id='LABL-1'`); n != 1 {
		t.Fatalf("control: missing source has %d vector rows before repair", n)
	}
	if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil || n != 1 {
		t.Fatalf("repair missing source: count=%d error=%v", n, err)
	}
	if n := repairCount(t, db, `select count(*) from meaning_vectors where kind='issue' and id='LABL-1'`); n != 0 {
		t.Fatalf("repair left %d rows without a source", n)
	}
}

func vectorsOfAMovedIssue(t *testing.T, db *Store) string {
	t.Helper()
	var held string
	if err := db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(concat_ws(' ', project_key, id, (embedding::real[])[1]), ', ' order by id collate "C", project_key), 'none')
		from meaning_vectors`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

// Nothing but the copy of a move holds a vector while the vector goes from one project to the other, so each case
// counts every vector, and every text that is embedded again.
func TestAMovedIssueKeepsItsVectorsAndEmbedsAgainOnlyATextWithoutOne(t *testing.T) {
	t.Parallel()
	const item = repairedDocument
	const moved = "comment/" + item + "#b2"
	for _, text := range []struct {
		name       string
		gone, held bool
	}{
		{name: "with every vector"},
		{name: "with every vector, while another transaction holds the row of a text", held: true},
		{name: "with the vector of a text gone", gone: true},
		{name: "with the vector of a text gone, while another transaction holds its row", gone: true, held: true},
	} {
		t.Run(text.name, func(t *testing.T) {
			t.Parallel()
			db := openProjectMoveTestStore(t)
			ctx := testwait.Context(t)
			execFixture(t, ctx, db, "create the other project", `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@example.test')`)
			execFixture(t, ctx, db, "write a comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`, item)
			execFixture(t, ctx, db, "write a message", `insert into messages (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Message')`, item)
			execFixture(t, ctx, db, "write an ask", `insert into asks (id, issue_key, author, question) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Question?')`, item)
			var before, after []string
			for _, each := range []struct{ kind, id, value string }{
				{"issue", "LABL-1", "0.5"},
				{"ask_part", "ask/" + item + "#b1", "0.25"},
				{"comment_block", "comment/" + item + "#b1", "0.125"},
				{"comment_block", moved, "0.0625"},
				{"message_block", "message/" + item + "#b1", "0.03125"},
			} {
				execFixture(t, ctx, db, "embed "+each.id, storedVectors(each.kind, each.value, "test", each.id))
				if each.id != moved || !text.gone {
					before, after = append(before, "LABL "+each.id+" "+each.value), append(after, "MVTO "+each.id+" "+each.value)
				}
			}
			finishRepairs(t, ctx, db)
			execFixture(t, ctx, db, "leave no text to embed", `delete from embedding_queue`)
			if text.gone {
				execFixture(t, ctx, db, "lose the vector of a text", `delete from meaning_vectors where id = $1`, moved)
			}
			if held, want := vectorsOfAMovedIssue(t, db), strings.Join(before, ", "); held != want {
				t.Fatalf("control: before the move the vectors are %s, want %s", held, want)
			}
			require := func(when, state string, vectors []string) {
				t.Helper()
				var texts string
				if err := db.Pool.QueryRow(ctx, `select concat_ws(', ',
						(select string_agg(id || ' has no hash', ', ') from embeddings where num_nulls(embedded_hash, model, embedded_at) = 3),
						(select string_agg(id || ' is queued', ', ') from embedding_queue))`).Scan(&texts); err != nil {
					t.Fatal(err)
				}
				if texts != state {
					t.Errorf("%s the texts to embed are %q, want %q", when, texts, state)
				}
				if held, want := vectorsOfAMovedIssue(t, db), strings.Join(vectors, ", "); held != want {
					t.Errorf("%s the vectors are %s, want %s", when, held, want)
				}
			}
			execFixture(t, ctx, db, "move the issue", `update issues set project_key = 'MVTO' where key = 'LABL-1'`)
			observeRepairs(t, ctx, db)
			if text.held {
				holder, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
				readerSQL(t, holder, `select id from embeddings where id = '`+moved+`' for update`)
				if text.gone {
					if _, err := (meaningVectorOwnerRepairs{pool: db.Pool, clock: clock.Real(), hold: 150 * time.Millisecond, turn: 100 * time.Millisecond, pass: 2 * time.Second}).run(ctx, 10); err != nil {
						t.Fatal(err)
					}
					if queued := queuedOwners(t, ctx, db); !slices.Equal(queued, []string{"comment/" + item}) {
						t.Errorf("while the row is held the owners %q are queued, want the comment alone", queued)
					}
					var whole bool
					if err := db.Pool.QueryRow(ctx, `select embedded_hash is not null and not exists (select from embedding_queue) from embeddings where id = $1`, moved).Scan(&whole); err != nil || !whole {
						t.Errorf("while the row is held its text stays as it was = %t, %v; want true", whole, err)
					}
				} else {
					repairRun(t, db, 10, 4)
					require("while another transaction holds the row", "", after)
				}
				if err := holder.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
			finishRepairs(t, ctx, db)
			if text.gone {
				require("after the move", moved+" has no hash, "+moved+" is queued", after)
			} else {
				require("after the move", "", after)
			}
		})
	}
}
