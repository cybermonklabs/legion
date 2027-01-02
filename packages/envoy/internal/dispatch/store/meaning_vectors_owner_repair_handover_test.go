package store

import (
	"context"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	removeDocument = `delete from artifacts where id = '` + repairedDocument + `'`
	moveDocument   = `update artifacts set project_key = 'MVTO' where id = '` + repairedDocument + `'`
	clearSource    = `update embeddings set embedded_hash = null, model = null, embedded_at = null where id = '` + repairedDocument + `#b1'`
	writeSource    = `insert into embeddings_given (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('document_block', '` + repairedDocument + `#b1', 'test', 'v1', 'v1', array_fill(0.5::real, array[1536])::vector, 'first', now())`
)

func makeDocument(project, author string) string {
	return `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ('` + repairedDocument + `', '` + project + `', 'doc', 'Document', 'doc', '{"kind":"` + author + `","id":"alice"}')`
}

func setSource(model string) string {
	return storedVectors("document_block", "0.5", model, repairedDocument+"#b1")
}

func heldCopies(t *testing.T, db *Store) string {
	t.Helper()
	var held string
	if err := db.Pool.QueryRow(context.Background(), `select coalesce(string_agg(concat_ws(' ', split_part(id, '#', 2), project_key, owner_id, author_kind, model, (embedding::real[])[1]), ', ' order by project_key, id), 'none')
		from meaning_vectors where kind = 'document_block'`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

const queuedForANewVector = "no hash, queued"

func stateOfTheText(t *testing.T, db *Store, id string) string {
	t.Helper()
	var state string
	if err := db.Pool.QueryRow(context.Background(), `select case when e.embedded_hash is null then 'no hash' else 'a hash' end || case when q.id is null then '' else ', queued' end
		from embeddings e left join embedding_queue q on q.kind = e.kind and q.id = e.id where e.id = $1`, id).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func queueTheDocument(t *testing.T, ctx context.Context, db *Store) {
	t.Helper()
	execFixture(t, ctx, db, "queue the document", `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('document_block', $1)`, repairedDocument)
}

func queuedEntries(t *testing.T, db *Store) []int64 {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), `select id from meaning_vectors_owner_repairs order by id`)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func holdsAny(entries, of []int64) bool {
	return slices.ContainsFunc(entries, func(entry int64) bool { return slices.Contains(of, entry) })
}

func leaveItsCopies(t *testing.T, ctx context.Context, db *Store, statements ...string) {
	t.Helper()
	execFixture(t, ctx, db, "let a delete leave the copies, as a repair of the release before can", `alter table artifacts disable trigger meaning_vectors_artifact_hidden_delete`)
	for _, statement := range statements {
		execFixture(t, ctx, db, "change the document before the read", statement)
	}
	execFixture(t, ctx, db, "let a delete take the copies again", `alter table artifacts enable trigger meaning_vectors_artifact_hidden_delete`)
	queueTheDocument(t, ctx, db)
}

func observeRepairs(t *testing.T, ctx context.Context, db *Store) {
	t.Helper()
	if err := observeMeaningVectorOwnerRepairs(ctx, db.Pool, 10); err != nil {
		t.Fatal(err)
	}
}

func TestAClaimLeavesTheEntriesSeenAfterATransactionBegan(t *testing.T) {
	t.Parallel()
	for _, open := range []struct {
		name     string
		inTheGap bool
	}{
		{"open when the claim looks", false},
		{"begun between the look and the choice", true},
	} {
		for _, older := range []bool{true, false} {
			t.Run(open.name+map[bool]string{true: ", with an older entry of the owner", false: ", with no older entry"}[older], func(t *testing.T) {
				t.Parallel()
				db := openLabelTestStore(t)
				ctx := testwait.Context(t)
				if older {
					queueTheDocument(t, ctx, db)
					observeRepairs(t, ctx, db)
				}
				claimable := queuedEntries(t, db)
				var creator pgx.Tx
				begun := func() {
					var err error
					if creator, err = db.Pool.Begin(ctx); err != nil {
						t.Fatal(err)
					}
					readerSQL(t, creator, makeDocument("LABL", "user"))
					execFixture(t, ctx, db, "write the source of the document that nobody sees yet", writeSource)
					queueTheDocument(t, ctx, db)
					observeRepairs(t, ctx, db)
				}
				pool := tracedPool(t, db, func(sql string) {
					if open.inTheGap && strings.Contains(sql, readOfPreparedTransactions) {
						begun()
					}
				})
				if !open.inTheGap {
					begun()
				}
				repair, _, err := meaningVectorOwnerRepairs{pool: pool, clock: clock.Real()}.claim(ctx, nil, time.Now().Add(time.Minute))
				if err != nil || creator == nil {
					t.Fatalf("the claim answers %v, with the document's transaction begun = %t", err, creator != nil)
				}
				defer func() { _ = creator.Rollback(context.WithoutCancel(ctx)) }()
				var ordered bool
				if err := db.Pool.QueryRow(ctx, `select bool_and((q.seen_at < a.xact_start) = (q.id = any($2))) and count(*) = cardinality($2) + 1
					from pg_stat_activity a cross join meaning_vectors_owner_repairs q where a.pid = $1`, int32(BackendPID(creator)), claimable).Scan(&ordered); err != nil || !ordered {
					t.Fatalf("control: one entry alone was seen after the transaction began = %t, %v", ordered, err)
				}
				var claimed []int64
				if repair != nil {
					claimed = repair.entries
				}
				if !slices.Equal(claimed, claimable) {
					t.Errorf("the claim takes the entries %d, want %d and not the one seen after the transaction began", claimed, claimable)
				}
				later := slices.DeleteFunc(queuedEntries(t, db), func(entry int64) bool { return slices.Contains(claimable, entry) })
				if repair != nil {
					finishTurn(t, ctx, db, repair)
				}
				if left := queuedEntries(t, db); !slices.Equal(left, later) {
					t.Errorf("after the turn the entries %d are left, want %d", left, later)
				}
				if err := creator.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				finishRepairs(t, ctx, db)
				if held, state := heldCopies(t, db), stateOfTheText(t, db, repairedDocument+"#b1"); held != "none" || state != queuedForANewVector {
					t.Errorf("once the queue is empty the copies are %s and the text has %s, want none and %s: its vector came before its document", held, state, queuedForANewVector)
				}
			})
		}
	}
}

func idleInsideADelivery(t *testing.T, ctx context.Context, db *Store) uint32 {
	t.Helper()
	const receiveBuffer, payload, moreThanTheSocketsHold = 4 << 10, 7900, 16 << 20
	config := db.Pool.Config().ConnConfig
	config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := new(net.Dialer).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return conn, conn.(interface{ SetReadBuffer(bytes int) error }).SetReadBuffer(receiveBuffer)
	}
	listener, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.PgConn().Conn().Close() })
	if _, err := listener.Exec(ctx, `listen repair_delivery`); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "send more than the sockets hold", `select pg_notify('repair_delivery', g || repeat('x', $1)) from generate_series(1, $2::int) g`, payload, moreThanTheSocketsHold/payload)
	pid := listener.PgConn().PID()
	testwait.Until(t, "PostgreSQL to stand in a delivery that the idle session's client does not read", func() (string, bool) {
		state, wait := stateOfItsTransaction(t, ctx, db, pid)
		return state + " " + wait, state == "idle" && wait == "ClientWrite"
	})
	return pid
}

func idleInItsTransaction(t *testing.T, ctx context.Context, db *Store) uint32 {
	t.Helper()
	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
	readerSQL(t, tx, `select count(*) from artifacts`)
	return BackendPID(tx)
}

func stateOfItsTransaction(t *testing.T, ctx context.Context, db *Store, pid uint32) (state, wait string) {
	t.Helper()
	if err := db.Pool.QueryRow(ctx, `select coalesce(max(state), 'none'), coalesce(max(wait_event), 'none') from pg_stat_activity where pid = $1 and xact_start is not null`, int32(pid)).Scan(&state, &wait); err != nil {
		t.Fatal(err)
	}
	return state, wait
}

func TestOnlyAClientsTransactionHoldsAClaimBack(t *testing.T) {
	t.Parallel()
	for _, session := range []struct {
		name, state string
		open        func(*testing.T, context.Context, *Store) uint32
		repaired    int
	}{
		{"an idle session in which PostgreSQL delivers notifications", "idle", idleInsideADelivery, 1},
		{"a session that is idle in its transaction", "idle in transaction", idleInItsTransaction, 0},
	} {
		t.Run(session.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			pid := session.open(t, ctx, db)
			seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
			if repaired, err := RepairMeaningVectorOwners(ctx, db.Pool, 10); err != nil || repaired != session.repaired {
				t.Errorf("the pass repaired %d owners, %v; want %d", repaired, err, session.repaired)
			}
			if state, _ := stateOfItsTransaction(t, ctx, db, pid); state != session.state {
				t.Errorf("control: after the pass the session with an older transaction is %q, want %q", state, session.state)
			}
		})
	}
}

func TestTheBoundOfAClaimIsNoLaterThanItsLook(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "list each other session as in a transaction that began after the look", `create view public.pg_stat_activity as
		select datid, datname, pid, leader_pid, usesysid, usename, application_name, backend_xid, 'active'::text as state, clock_timestamp() + interval '2 minutes' as xact_start from pg_catalog.pg_stat_activity`)
	execFixture(t, ctx, db, "queue an entry that is seen between the two", `insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at) values ('document_block', $1, clock_timestamp() + interval '1 minute')`, repairedDocument)
	config := db.Pool.Config()
	config.ConnConfig.RuntimeParams["search_path"] = "public, pg_catalog"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if repair, _, err := (meaningVectorOwnerRepairs{pool: NewPool(pool), clock: clock.Real()}).claim(ctx, nil, time.Now().Add(time.Minute)); err != nil || repair != nil {
		t.Errorf("the claim takes %v, %v; want nothing that was seen after its look", repair, err)
	}
}

func TestASourceRestoredAfterTheReadGetsACopyOfItsOwner(t *testing.T) {
	t.Parallel()
	for _, owner := range []struct {
		name          string
		before, after []string
		at, change    string
		writes, left  int
		want          string
		queued        bool
	}{
		{
			name: "made again by another author", before: []string{removeDocument, clearSource, makeDocument("LABL", "session")},
			after: []string{setSource("first")}, want: "b1 LABL " + repairedDocument + " session first 0.5",
		},
		{
			name: "away at the read", before: []string{removeDocument, clearSource},
			after: []string{makeDocument("LABL", "session"), setSource("first")}, want: "b1 LABL " + repairedDocument + " session first 0.5",
		},
		{
			name: "with a copy in each of two projects", before: []string{moveDocument, setSource("second"), removeDocument, clearSource, makeDocument("MVTO", "session")},
			after: []string{setSource("second")}, want: "b1 MVTO " + repairedDocument + " session second 0.5",
		},
		{
			name: "moved, with its copy on both lists", before: []string{moveDocument},
			after: []string{removeDocument, clearSource, makeDocument("MVTO", "session"), setSource("first")}, writes: 1, want: "b1 MVTO " + repairedDocument + " session first 0.5",
		},
		{name: "gone, with its source left", before: []string{removeDocument}, want: "none"},
		{
			name: "still away when its source is back", before: []string{removeDocument, clearSource},
			after: []string{setSource("first")}, want: "none",
		},
		{
			name: "back just before the batch asks for it", before: []string{removeDocument},
			at: questionForSources, change: makeDocument("LABL", "session"), writes: 1, left: 1, want: "none", queued: true,
		},
	} {
		t.Run(owner.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			execFixture(t, ctx, db, "create the other project", `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@example.test')`)
			execFixture(t, ctx, db, "make the document", makeDocument("LABL", "user"))
			execFixture(t, ctx, db, "write its source", writeSource)
			execFixture(t, ctx, db, "let the source name no project", `update embeddings set project_key = null where id = $1`, repairedDocument+"#b1")
			finishRepairs(t, ctx, db)
			if held, want := heldCopies(t, db), "b1 LABL "+repairedDocument+" user first 0.5"; held != want {
				t.Fatalf("control: at first the copies are %s, want %s", held, want)
			}
			leaveItsCopies(t, ctx, db, owner.before...)
			observeRepairs(t, ctx, db)
			repair := foundRepair(t, ctx, db)
			for _, statement := range owner.after {
				execFixture(t, ctx, db, "change the document after the read", statement)
			}
			writes := 0
			pool := tracedPool(t, db, func(sql string) {
				if strings.Contains(sql, writeOfACopy) {
					writes++
				}
				if owner.at != "" && strings.Contains(sql, owner.at) {
					execFixture(t, ctx, db, "change the document in the batch", owner.change)
				}
			})
			repairs := meaningVectorOwnerRepairs{pool: pool, clock: clock.Real(), turn: time.Minute}
			if done, err := repairs.takeTurn(ctx, repair, time.Now().Add(time.Minute)); err != nil || !done {
				t.Fatalf("the turn ends with done = %t, %v; want it done", done, err)
			}
			if held := heldCopies(t, db); held != owner.want {
				t.Errorf("after the turn the copies are %s, want %s", held, owner.want)
			}
			if left := queuedEntries(t, db); writes != owner.writes || len(left) != owner.left || holdsAny(left, repair.entries) {
				t.Errorf("the turn wrote %d times and left the entries %d, want %d writes and %d entries that are none of %d", writes, left, owner.writes, owner.left, repair.entries)
			}
			finishRepairs(t, ctx, db)
			if held := heldCopies(t, db); held != owner.want {
				t.Errorf("once the queue is empty the copies are %s, want %s", held, owner.want)
			}
			if state := stateOfTheText(t, db, repairedDocument+"#b1"); (state == queuedForANewVector) != owner.queued {
				t.Errorf("once the queue is empty the text has %s, want it queued for a new vector = %t", state, owner.queued)
			}
		})
	}
}

func TestAnOwnerThatIsBackAfterTheBatchAskedForItIsRepairedByItsOwnEntry(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "make the document", makeDocument("LABL", "user"))
	execFixture(t, ctx, db, "write its source", writeSource)
	finishRepairs(t, ctx, db)
	leaveItsCopies(t, ctx, db, removeDocument)
	observeRepairs(t, ctx, db)
	repair := foundRepair(t, ctx, db)
	var statements []string
	pool := tracedPool(t, db, func(sql string) {
		for _, statement := range []string{questionForSources, writeOfACopy, endOfARepair} {
			if strings.Contains(sql, statement) {
				statements = append(statements, statement)
			}
		}
		if strings.Contains(sql, endOfARepair) {
			execFixture(t, ctx, db, "make the document again", makeDocument("LABL", "session"))
		}
	})
	if done, err := (meaningVectorOwnerRepairs{pool: pool, clock: clock.Real(), turn: time.Minute}).takeTurn(ctx, repair, time.Now().Add(time.Minute)); err != nil || !done {
		t.Fatalf("the turn ends with done = %t, %v; want it done", done, err)
	}
	if want := []string{questionForSources, endOfARepair}; !slices.Equal(statements, want) {
		t.Errorf("the turn sent %q, want %q and no write", statements, want)
	}
	if left := queuedEntries(t, db); len(left) != 1 || holdsAny(left, repair.entries) || heldCopies(t, db) != "none" {
		t.Errorf("after the turn the entries %d and the copies %s are left, want one entry that is none of %d, and no copy", left, heldCopies(t, db), repair.entries)
	}
	finishRepairs(t, ctx, db)
	if held, state := heldCopies(t, db), stateOfTheText(t, db, repairedDocument+"#b1"); held != "none" || state != queuedForANewVector {
		t.Errorf("once the queue is empty the copies are %s and the text has %s, want none and %s", held, state, queuedForANewVector)
	}
}

func commitOnceTheBatchHasWritten(t *testing.T, ctx context.Context, db *Store, repair *meaningVectorOwnerRepair, remover pgx.Tx) {
	t.Helper()
	wrong, writes := len(repair.differ), 0
	removerPID := BackendPID(remover)
	readerSQL(t, remover, `set local lock_timeout = '0'`)
	var repairPID uint32
	removed := make(chan error, 1)
	pool := tracedPool(t, db, func(sql string) {
		if strings.Contains(sql, writeOfACopy) {
			writes++
		}
		if !strings.Contains(sql, endOfARepair) {
			return
		}
		go func() { removed <- remover.Commit(ctx) }()
		if err, early := awaitBlockedBy(t, db, repairPID, removerPID, removed); early {
			t.Errorf("the removal committed while the batch held the owner's key, want it to wait for the batch")
			removed <- err
		}
	})
	if err := pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&repairPID); err != nil {
		t.Fatal(err)
	}
	repairs := meaningVectorOwnerRepairs{pool: pool, clock: clock.Real(), hold: time.Minute, turn: time.Minute}
	if done, err := repairs.takeTurn(ctx, repair, time.Now().Add(time.Minute)); err != nil || !done {
		t.Fatalf("the turn ends with done = %t, %v; want it done", done, err)
	}
	if writes != wrong {
		t.Fatalf("control: the batch wrote %d copies before the removal committed, want all %d", writes, wrong)
	}
	if err := testwait.Receive(t, "the removal beside the batch", removed); err != nil {
		t.Fatal(err)
	}
}

func TestAnOwnerDeletedAfterTheReadGetsNoCopyBack(t *testing.T) {
	t.Parallel()
	const beforeTheBatch, afterTheBatch, onceItHasWritten = "committed before the batch", "open during the batch", "committed once the batch has written"
	const comment = `insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`
	const message = `insert into messages (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Message')`
	for _, owner := range []struct{ name, kind, key, make, remove string }{
		{"a document", "document_block", repairedDocument, `insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, `delete from artifacts where id = '` + repairedDocument + `'`},
		{"a comment", "comment_block", "comment/" + repairedDocument, comment, `delete from comments where id = '` + repairedDocument + `'`},
		{"a comment marked as deleted", "comment_block", "comment/" + repairedDocument, comment, `update comments set deleted_at = now() where id = '` + repairedDocument + `'`},
		{"a document marked as deleted", "document_block", repairedDocument, `insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, `insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ('` + repairedDocument + `', now(), '{"kind":"user","id":"alice"}')`},
		{"a message", "message_block", "message/" + repairedDocument, message, `delete from messages where id = '` + repairedDocument + `'`},
		{"a message marked as deleted", "message_block", "message/" + repairedDocument, message, `update messages set deleted_at = now() where id = '` + repairedDocument + `'`},
		{"an ask", "ask_part", "ask/" + repairedDocument, `insert into asks (id, issue_key, author, question) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Question?')`, `delete from asks where id = '` + repairedDocument + `'`},
		{"an issue", "issue", "LABL-9", `insert into issues (key, project_key, number, title, created_by, rank) select 'LABL-9', 'LABL', 9, 'Issue ' || $1::text, '{"kind":"user","id":"alice"}', '00000009'`, `delete from issues where key = 'LABL-9'`},
	} {
		for _, order := range []string{beforeTheBatch, afterTheBatch, onceItHasWritten} {
			t.Run(owner.name+", "+order, func(t *testing.T) {
				t.Parallel()
				db := openLabelTestStore(t)
				ctx := testwait.Context(t)
				execFixture(t, ctx, db, "make the owner", owner.make, repairedDocument)
				windows := []string{owner.key + "#b1", owner.key + "#b2", owner.key + "#b3"}
				if owner.kind == "issue" {
					windows = []string{owner.key}
				}
				execFixture(t, ctx, db, "forget the kind's other sources", `delete from embeddings where kind = $1`, owner.kind)
				execFixture(t, ctx, db, "write its sources", `insert into embeddings_given (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
					select $1, id, 'test', 'v1', 'v1', array_fill(0.01::real, array[1536])::vector, 'first', now() from unnest($2::text[]) id`, owner.kind, windows)
				finishRepairs(t, ctx, db)
				execFixture(t, ctx, db, "make its copies wrong", `update meaning_vectors set author_kind = 'session' where kind = $1`, owner.kind)
				execFixture(t, ctx, db, "queue it", `insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at) values ($1, $2, clock_timestamp())`, owner.kind, owner.key)
				repair := foundRepair(t, ctx, db)
				if len(repair.differ) != len(windows) {
					t.Fatalf("the read found %d wrong copies, want %d", len(repair.differ), len(windows))
				}
				remover, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = remover.Rollback(context.WithoutCancel(ctx)) }()
				readerSQL(t, remover, owner.remove)
				copies := func() int {
					return repairCount(t, db, `select count(*) from meaning_vectors where kind = $1`, owner.kind)
				}
				switch order {
				case beforeTheBatch:
					if err := remover.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					finishTurn(t, ctx, db, repair)
					if back := copies(); back != 0 {
						t.Errorf("after the turn the deleted owner has %d copies, want none", back)
					}
				case afterTheBatch:
					finishTurn(t, ctx, db, repair)
					if err := remover.Commit(ctx); err != nil {
						t.Fatal(err)
					}
				case onceItHasWritten:
					commitOnceTheBatchHasWritten(t, ctx, db, repair, remover)
				}
				if sources := repairCount(t, db, `select count(*) from embeddings where kind = $1`, owner.kind); sources != len(windows) {
					t.Fatalf("control: the deletion leaves %d sources, want all %d, from which a copy could come back", sources, len(windows))
				}
				finishRepairs(t, ctx, db)
				if left := copies(); left != 0 {
					t.Errorf("after the repairs the deleted owner has %d copies, want none", left)
				}
			})
		}
	}
}

// The attach takes the rows of the default partition away under the write. PostgreSQL then refuses the write, and the
// repair tries again, or the write finds no vector and queues the text. A hash without a vector would lose the text.
func TestARepairWhoseWriteMeetsAnAttachLeavesNoHashWithoutAVector(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
	attach, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = attach.Rollback(context.WithoutCancel(ctx)) }()
	attached := false
	var refusals []string
	pool := tracedBy(t, db, repairTracer{
		before: func(ctx context.Context, conn *pgx.Conn, sql string) {
			if attached || !strings.Contains(sql, writeOfACopy) {
				return
			}
			attached = true
			withoutLimits(ctx, conn, sql)
			if _, err := attachMeaningVectorPartitionAtOnce(ctx, attach, "LABL", 10); err != nil {
				t.Errorf("attach the partition before the write: %v", err)
			}
		},
		after: func(err error) {
			if refusal := ReadSQLState(err).PgError(); refusal != nil {
				refusals = append(refusals, refusal.Code)
			}
		},
	}, nil)
	pid := pidOfPool(t, pool)
	type result struct {
		repaired int
		err      error
	}
	ended := make(chan result, 1)
	go func() {
		repaired, err := meaningVectorOwnerRepairs{pool: pool, clock: clock.Real(), hold: time.Minute, turn: time.Minute, pass: time.Minute}.run(ctx, 1)
		ended <- result{repaired, err}
	}()
	if pass, early := awaitBlockedBy(t, db, BackendPID(attach), pid, ended); early {
		t.Fatalf("the pass ends with %d owners, %v, before its write waits for the attach", pass.repaired, pass.err)
	}
	if err := attach.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if pass := testwait.Receive(t, "the pass beside the attach", ended); pass.err != nil || pass.repaired != 1 {
		t.Errorf("the pass beside the attach ends with %d owners repaired, %v; want 1 and no error", pass.repaired, pass.err)
	}
	if slices.ContainsFunc(refusals, func(code string) bool { return code != pgerrcode.CheckViolation }) {
		t.Errorf("PostgreSQL refused statements of the pass with %q, want no refusal but by the default partition's constraint", refusals)
	}
	copies, state := repairCount(t, db, `select count(*) from public.meaning_vectors_p_labl where owner_id = $1 and model = 'second' and author_kind = 'user'`, repairedDocument), stateOfTheText(t, db, repairedDocument+"#b01")
	if t.Logf("the refusals are %q, and after the pass the new partition holds %d right copies and the text has %s", refusals, copies, state); !(copies == 1 && state == "a hash" || copies == 0 && state == queuedForANewVector) {
		t.Errorf("after the pass the new partition holds %d right copies and the text has %s, want a copy and a hash, or neither and the text queued", copies, state)
	}
}
