package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// readableCopiesVector is the vector every window of these tests holds.
const readableCopiesVector = `('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector`

// TestAHidingWriteDeletesItsOwnersCopiesInItsOwnTransaction holds every write that hides an owner
// from the readers of its project's partition of meaning_vectors, each soft and hard delete and a
// document's deleted mark (migration 20261221014941), to deleting the owner's copies in its own
// transaction, at its commit, and queueing no repair for them:
//   - inside the write's transaction, after its statement, the copies still stand (the delete is
//     deferred to the commit, after the write's own delete of the post's windows);
//   - a repeatable-read snapshot taken before the commit sees the owner and its copies, and one
//     taken after sees neither: the copies leave the partition with the owner, so no snapshot holds
//     a copy of an owner it may not read;
//   - no owner repair is queued for the hide.
//
// Each case's control runs the same write with its hiding trigger disabled: the copies stay.
func TestAHidingWriteDeletesItsOwnersCopiesInItsOwnTransaction(t *testing.T) {
	t.Parallel()
	const (
		document = "51515151-5151-4515-8515-515151515151"
		comment  = "52525252-5252-4525-8525-525252525252"
		message  = "53535353-5353-4535-8535-535353535353"
		ask      = "54545454-5454-4545-8545-545454545454"
	)
	cases := []struct {
		name     string
		kind, id string
		windows  int
		owner    string
		hidden   string
		table    string
		trigger  string
		write    string
	}{
		{"a comment soft-deleted", "comment_block", "comment/" + comment + "#b1", 2, comment,
			`select count(*) from comments where id = '` + comment + `' and deleted_at is null`, "comments", "meaning_vectors_comment_hidden",
			`update comments set deleted_at = now() where id = '` + comment + `'`},
		{"a comment deleted", "comment_block", "comment/" + comment + "#b1", 2, comment,
			`select count(*) from comments where id = '` + comment + `'`, "comments", "meaning_vectors_comment_hidden_delete",
			`delete from comments where id = '` + comment + `'`},
		{"a message soft-deleted", "message_block", "message/" + message + "#b1", 2, message,
			`select count(*) from messages where id = '` + message + `' and deleted_at is null`, "messages", "meaning_vectors_message_hidden",
			`update messages set deleted_at = now() where id = '` + message + `'`},
		{"a message deleted", "message_block", "message/" + message + "#b1", 2, message,
			`select count(*) from messages where id = '` + message + `'`, "messages", "meaning_vectors_message_hidden_delete",
			`delete from messages where id = '` + message + `'`},
		{"an ask deleted", "ask_part", "ask/" + ask + "#q", 2, ask,
			`select count(*) from asks where id = '` + ask + `'`, "asks", "meaning_vectors_ask_hidden_delete",
			`delete from asks where id = '` + ask + `'`},
		{"a document deleted", "document_block", document + "#b1", 2, document,
			`select count(*) from artifacts where id = '` + document + `'`, "artifacts", "meaning_vectors_artifact_hidden_delete",
			`delete from artifacts where id = '` + document + `'`},
		{"a document marked deleted", "document_block", document + "#b1", 2, document,
			`select count(*) from artifacts a where a.id = '` + document + `' and not exists (select from artifact_deletions d where d.artifact_id = a.id)`,
			"artifact_deletions", "meaning_vectors_document_marked",
			`insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ('` + document + `', now(), '{"kind":"user","id":"alice"}')`},
		{"an issue deleted", "issue", "LABL-9", 1, "LABL-9",
			`select count(*) from issues where key = 'LABL-9'`, "issues", "meaning_vectors_issue_hidden_delete",
			`delete from issues where key = 'LABL-9'`},
	}
	for _, tc := range cases {
		for _, control := range []bool{false, true} {
			name := tc.name
			if control {
				name += ", control: " + tc.trigger + " disabled"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				db := openLabelTestStore(t)
				ctx := context.Background()
				exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
				exec("seed the document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
					values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, document)
				exec("seed the comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`, comment)
				exec("seed the message", `insert into messages (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Message')`, message)
				exec("seed the ask", `insert into asks (id, issue_key, author, question) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Question?')`, ask)
				exec("seed the issue", `insert into issues (key, project_key, number, title, created_by, rank)
					values ('LABL-9', 'LABL', 9, 'An issue', '{"kind":"user","id":"alice"}', '00000009')`)
				exec("take away the windows the owners' triggers wrote", `delete from embeddings where kind = $1`, tc.kind)
				exec("embed the owner's windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
					select $1, case when g = 1 then $2 else $2 || g end, 'text', 'h', 'h', `+readableCopiesVector+`, 'model', now()
					  from generate_series(1, $3::int) g`, tc.kind, tc.id, tc.windows)
				copiesOn := func(q Queryer) int {
					t.Helper()
					var n int
					if err := q.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'LABL' and kind = $1 and owner_id = $2`,
						tc.kind, tc.owner).Scan(&n); err != nil {
						t.Fatal(err)
					}
					return n
				}
				if n := copiesOn(db.Pool); n != tc.windows {
					t.Fatalf("before the write LABL holds %d copies of %s, want %d", n, tc.owner, tc.windows)
				}
				exec("forget the fixture's repairs", `delete from meaning_vectors_owner_repairs`)
				if control {
					exec("disable "+tc.trigger, `alter table `+tc.table+` disable trigger `+tc.trigger)
				}
				before, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = before.Rollback(ctx) }()
				var visible int
				if err := before.QueryRow(ctx, tc.hidden).Scan(&visible); err != nil || visible != 1 {
					t.Fatalf("the snapshot before the write sees the owner %d times (%v), want once", visible, err)
				}
				write, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = write.Rollback(ctx) }()
				if _, err := write.Exec(ctx, tc.write); err != nil {
					t.Fatalf("%s: %v", tc.name, err)
				}
				if n := copiesOn(write); n != tc.windows {
					t.Errorf("inside the write's transaction, before its commit, LABL holds %d copies of %s, want %d: the delete runs at the commit", n, tc.owner, tc.windows)
				}
				if err := write.Commit(ctx); err != nil {
					t.Fatalf("commit %s: %v", tc.name, err)
				}
				if n := copiesOn(before); n != tc.windows {
					t.Errorf("the snapshot taken before the commit sees %d copies of %s, want %d beside the owner it still sees", n, tc.owner, tc.windows)
				}
				after := copiesOn(db.Pool)
				if control {
					if after != tc.windows {
						t.Errorf("control: with %s disabled LABL holds %d copies of %s after the write, want %d", tc.trigger, after, tc.owner, tc.windows)
					}
					return
				}
				if after != 0 {
					t.Errorf("after the write's commit LABL holds %d copies of %s, want none", after, tc.owner)
				}
				var queued int
				if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs`).Scan(&queued); err != nil {
					t.Fatal(err)
				}
				if queued != 0 {
					t.Errorf("the hide queued %d owner repairs, want none: its own transaction deleted the copies", queued)
				}
			})
		}
	}
}

// A deleted direct message, a message of no issue, has no copy in any partition, so its hiding
// trigger (meaning_vectors_owner_hidden's messages branch) deletes from none: inside the deleting
// transaction, the deferred trigger fired (set constraints all immediate), the transaction holds a
// lock on no partition of meaning_vectors. The control is a message deleted with its issue in one
// transaction: its project can no longer be read, so the trigger deletes from every partition and
// holds a lock on each, which shows the probe sees a delete across the partitions.
func TestADeletedDirectMessageDeletesFromNoPartition(t *testing.T) {
	t.Parallel()
	const message = "55555555-5555-4555-8555-555555555555"
	for _, row := range []struct {
		name, seed, write string
		everyPartition    bool
	}{
		{"a direct message deleted",
			`insert into messages (id, author, body, target) values ('` + message + `', '{"kind":"user","id":"alice"}', 'Direct', 'session:s1')`,
			`delete from messages where id = '` + message + `'`, false},
		{"the control: a message deleted with its issue",
			`insert into issues (key, project_key, number, title, created_by, rank)
				values ('LABL-9', 'LABL', 9, 'An issue', '{"kind":"user","id":"alice"}', '00000009');
			 insert into messages (id, issue_key, author, body) values ('` + message + `', 'LABL-9', '{"kind":"user","id":"alice"}', 'Message')`,
			`delete from messages where id = '` + message + `'; delete from issues where key = 'LABL-9'`, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			execFixture(t, ctx, db, "seed the message", row.seed)
			execFixture(t, ctx, db, "seed a second project", `insert into projects (key, name, default_assignee) values ('MSGP', 'Second', 'alice@d.example')`)
			if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			var partitions int
			if err := db.Pool.QueryRow(ctx, `select count(*) from pg_inherits where inhparent = 'public.meaning_vectors'::regclass`).Scan(&partitions); err != nil || partitions < 3 {
				t.Fatalf("meaning_vectors has %d partitions (%v), want LABL's, MSGP's and the default, so a delete across them differs from one in a partition", partitions, err)
			}
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, row.write+"; set constraints all immediate"); err != nil {
				t.Fatalf("%s: %v", row.name, err)
			}
			var locked int
			if err := tx.QueryRow(ctx, `select count(distinct l.relation) from pg_locks l
				join pg_inherits h on h.inhrelid = l.relation and h.inhparent = 'public.meaning_vectors'::regclass
				where l.pid = pg_backend_pid()`).Scan(&locked); err != nil {
				t.Fatal(err)
			}
			if row.everyPartition && locked != partitions {
				t.Errorf("control: the message deleted with its issue left its transaction holding locks on %d of %d partitions, want every one", locked, partitions)
			}
			if !row.everyPartition && locked != 0 {
				t.Errorf("the deleted direct message left its transaction holding locks on %d of %d partitions, want none: it has no copy", locked, partitions)
			}
		})
	}
}

// TestAnUndeleteQueuesTheRepairThatCopiesThePostAgain holds the one owner write after a hide that
// still queues a repair: a comment's undelete hides nothing, and its repair copies the comment's
// window into its partition again. It is also the control of
// TestAHidingWriteDeletesItsOwnersCopiesInItsOwnTransaction's check that a hide queues none: the
// same read of the queue finds this write's repair.
func TestAnUndeleteQueuesTheRepairThatCopiesThePostAgain(t *testing.T) {
	t.Parallel()
	const comment = "55555555-5252-4525-8525-525252525252"
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
	exec("seed the comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`, comment)
	exec("embed the comment", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('comment_block', 'comment/' || $1 || '#b1', 'text', 'h', 'h', `+readableCopiesVector+`, 'model', now())`, comment)
	copies := func() int {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'LABL' and owner_id = $1`, comment).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	exec("soft-delete the comment", `update comments set deleted_at = now() where id = $1::uuid`, comment)
	if n := copies(); n != 0 {
		t.Fatalf("after the soft delete LABL holds %d copies of the comment, want none", n)
	}
	exec("forget the fixture's repairs", `delete from meaning_vectors_owner_repairs`)
	exec("undelete the comment", `update comments set deleted_at = null where id = $1::uuid`, comment)
	var queued int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs where owner_id = 'comment/' || $1`, comment).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 1 {
		t.Fatalf("the undelete queued %d repairs of the comment, want 1", queued)
	}
	if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
		t.Fatal(err)
	}
	if n := copies(); n != 1 {
		t.Errorf("after the undelete's repair LABL holds %d copies of the comment, want 1", n)
	}
}

// TestAClearedMarkCopiesTheDocumentAgain holds a document's deleted mark to deleting its copy at
// the mark's commit, with no repair, and the mark's clear to queueing the repair that copies its
// window into its partition again. The control is the document while marked: no repair brings its
// copy back.
func TestAClearedMarkCopiesTheDocumentAgain(t *testing.T) {
	t.Parallel()
	const document = "55555555-5151-4515-8515-515151515151"
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
	exec("seed the document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, document)
	exec("embed the document", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('document_block', $1 || '#b1', 'text', 'h', 'h', `+readableCopiesVector+`, 'model', now())`, document)
	copies := func() int {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'LABL' and kind = 'document_block' and id = $1 || '#b1'`,
			document).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	repair := func() {
		t.Helper()
		if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
			t.Fatal(err)
		}
	}
	exec("mark the document deleted", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1::uuid, now(), '{"kind":"user","id":"alice"}')`, document)
	if n := copies(); n != 0 {
		t.Fatalf("after its mark's commit the marked document holds %d copies, want none", n)
	}
	repair()
	if n := copies(); n != 0 {
		t.Fatalf("control: after a repair the marked document holds %d copies, want none", n)
	}
	exec("clear the mark", `update artifact_deletions set deleted_at = null, deleted_by = null where artifact_id = $1::uuid`, document)
	repair()
	if n := copies(); n != 1 {
		t.Errorf("after the mark's clear and its repair the document holds %d copies, want 1", n)
	}
}

// TestAHideBesideAnInFlightVectorWriteOfItsPostDoesNotDeadlock holds the hide's delete to the lock
// order the embed worker takes: a window's embeddings row, then its copy. The worker writes a new
// vector to the comment's window and holds the row; the hide soft-deletes the comment, then
// deletes the comment's windows (as refs.TombstoneItem does), which waits for the worker; the
// worker commits and the hide commits after it, the comment's copies gone. The control runs the
// hide's trigger at its statement (SET CONSTRAINTS ... IMMEDIATE) instead of at its commit: the
// hide then takes the owner's key and the copy before the window's row, the worker waits on the
// key while holding the row, and PostgreSQL ends one of them with a deadlock (40P01).
func TestAHideBesideAnInFlightVectorWriteOfItsPostDoesNotDeadlock(t *testing.T) {
	t.Parallel()
	const comment = "56565656-5252-4525-8525-525252525252"
	for _, control := range []bool{false, true} {
		name := "the hide at its commit"
		if control {
			name = "control: the hide at its statement"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
			exec("seed the comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`, comment)
			exec("embed the comment", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
				values ('comment_block', 'comment/' || $1 || '#b1', 'text', 'h', 'h', `+readableCopiesVector+`, 'model', now())`, comment)
			hide, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = hide.Rollback(ctx) }()
			if control {
				if _, err := hide.Exec(ctx, `set constraints meaning_vectors_comment_hidden immediate`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := hide.Exec(ctx, `update comments set deleted_at = now() where id = $1::uuid`, comment); err != nil {
				t.Fatalf("soft-delete the comment: %v", err)
			}
			worker, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = worker.Rollback(ctx) }()
			wrote := make(chan error, 1)
			go func() {
				_, err := worker.Exec(ctx, `update embeddings set embedding = ('[' || array_to_string(array_fill(0.02::real, array[1536]), ',') || ']')::vector
					where kind = 'comment_block' and id = 'comment/' || $1 || '#b1'`, comment)
				if err == nil {
					err = worker.Commit(ctx)
				}
				wrote <- err
			}()
			if !control {
				// The worker holds the row and commits; the hide's delete of the windows waits for it.
				if err := <-wrote; err != nil {
					t.Fatalf("the worker's vector write: %v", err)
				}
			} else {
				// The worker waits on the owner's key the hide took at its statement.
				workerPID := worker.Conn().PgConn().PID()
				testwait.Until(t, "the worker's vector write to wait on a lock the hide holds", func() (string, bool) {
					var wait string
					if err := db.Pool.QueryRow(ctx, `select coalesce(wait_event_type, '') from pg_stat_activity where pid = $1`, workerPID).Scan(&wait); err != nil {
						return err.Error(), false
					}
					return wait, wait == "Lock"
				})
			}
			_, deleted := hide.Exec(ctx, `delete from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1`, comment)
			if deleted == nil {
				deleted = hide.Commit(ctx)
			}
			var workerErr error
			if control {
				workerErr = <-wrote
			}
			deadlocked := func(err error) bool {
				var pgErr *pgconn.PgError
				return errors.As(err, &pgErr) && pgErr.Code == "40P01"
			}
			if control {
				if !deadlocked(deleted) && !deadlocked(workerErr) {
					t.Fatalf("control: the hide at its statement ended %v and the worker %v, want one of them ended by a deadlock (40P01)", deleted, workerErr)
				}
				return
			}
			if deleted != nil {
				t.Fatalf("the hide beside the worker's write: %v", deleted)
			}
			var n int
			if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where owner_id = $1`, comment).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 0 {
				t.Errorf("after both committed the partitions hold %d copies of the deleted comment, want none", n)
			}
		})
	}
}

// TestEachHidingTriggerMigrationLocksItsOwnerTableAlone holds each hiding trigger migration
// (20261221014942 to 20261221014947), applied to a database at the version before it in a
// transaction left open, to SHARE ROW EXCLUSIVE on its one owner table, which every write to it
// waits for, and on no other owner table. The control applies 20261221014941, the functions' and the
// repair queue's migration, the same way: it holds SHARE ROW EXCLUSIVE on no owner table, so the
// read can tell a migration that locks one from one that locks none.
func TestEachHidingTriggerMigrationLocksItsOwnerTableAlone(t *testing.T) {
	t.Parallel()
	owners := []string{"artifact_deletions", "artifacts", "asks", "comments", "issues", "messages"}
	migrations := shippedMigrations(t)
	// locks applies migration to a database at the version before it, in a transaction left open,
	// and answers the modes its backend then holds on each table of the public schema.
	locks := func(t *testing.T, at int) map[string][]string {
		t.Helper()
		db := openMigratedTestStore(t, migrations[at-1].Version)
		ctx := context.Background()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, migrations[at].SQL); err != nil {
			t.Fatalf("apply %s: %v", migrations[at].Name, err)
		}
		rows, err := tx.Query(ctx, `select c.relname::text, l.mode from pg_locks l join pg_class c on c.oid = l.relation
			where l.pid = pg_backend_pid() and l.locktype = 'relation' and c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')
			order by 1, 2`)
		if err != nil {
			t.Fatal(err)
		}
		held := map[string][]string{}
		for rows.Next() {
			var table, mode string
			if err := rows.Scan(&table, &mode); err != nil {
				t.Fatal(err)
			}
			held[table] = append(held[table], mode)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return held
	}
	t.Run("control: 20261221014941", func(t *testing.T) {
		t.Parallel()
		at := slices.IndexFunc(migrations, func(migration pgmigrate.Migration) bool { return migration.Version == 20261221014941 })
		if at <= 0 {
			t.Fatal("no migration 20261221014941 after another")
		}
		held := locks(t, at)
		if len(held) == 0 {
			t.Fatal("20261221014941 held no lock on any table, so this reads nothing")
		}
		for _, owner := range owners {
			if slices.Contains(held[owner], "ShareRowExclusiveLock") {
				t.Errorf("control: 20261221014941 holds SHARE ROW EXCLUSIVE on %s", owner)
			}
		}
	})
	for version, table := range map[int]string{
		20261221014942: "issues", 20261221014943: "artifacts", 20261221014944: "comments",
		20261221014945: "messages", 20261221014946: "asks", 20261221014947: "artifact_deletions",
	} {
		t.Run(fmt.Sprintf("%d", version), func(t *testing.T) {
			t.Parallel()
			at := slices.IndexFunc(migrations, func(migration pgmigrate.Migration) bool { return migration.Version == version })
			if at <= 0 {
				t.Fatalf("no migration %d after another", version)
			}
			held := locks(t, at)
			for _, owner := range owners {
				locked := slices.Contains(held[owner], "ShareRowExclusiveLock")
				if locked != (owner == table) {
					t.Errorf("%d holds %v on %s; want SHARE ROW EXCLUSIVE on %s alone", version, held[owner], owner, table)
				}
			}
		})
	}
}
