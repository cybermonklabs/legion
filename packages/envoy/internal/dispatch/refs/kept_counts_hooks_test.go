//go:build testhooks

package refs

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestTheKeptAskCountAnswersAsTheLiveStatementAfterEachChange(t *testing.T) {
	t.Parallel()
	marks := keptChecks{noMarkCheck: true}
	pending := keptChecks{noPendingCheck: true}
	storage := keptChecks{noStorageCheck: true}
	cases := []struct {
		name string
		run  func(w *keptWorld)
	}{
		{"a comment's citation added, edited and removed", func(w *keptWorld) {
			c := w.ids.comment
			w.change(marks, func() {
				w.write(`insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
					values ($1::uuid, 'b1', 'comment/' || $1 || '#b1', 'ask', $2, 'cites')`, c, w.ids.ask)
			})
			w.change(marks, func() {
				w.write(`update comment_block_refs set kind = 'replies_to' where comment_id = $1::uuid and kind = 'cites'`, c)
			})
			w.change(marks, func() {
				w.write(`delete from comment_block_refs where comment_id = $1::uuid and to_id = $2 and kind = 'mentions'`, c, w.ids.ask)
			})
		}},
		{"a moved post's citation of a part added, edited and removed", func(w *keptWorld) {
			m, part := w.ids.message, "ask/"+w.ids.ask+"#p1"
			before := w.liveOfEach(w.ids.ask)
			w.change(marks, func() {
				w.write(`insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind)
					values ($1::uuid, 'b1', 'message/' || $1 || '#b1', 'ask_block', $2, 'mentions');
					insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
					values ($1::uuid, 'b1', 'comment/' || $1 || '#b1', 'ask_block', $2, 'mentions')`, m, part)
			})
			for i, count := range w.liveOfEach(w.ids.ask) {
				if count != before[i]+1 {
					w.t.Fatalf("after a moved post cites a part of the ask, %+v counts %d, want %d: its citation counted once", w.readers[i], count, before[i]+1)
				}
			}
			w.change(marks, func() {
				w.write(`update comment_block_refs set to_id = 'ask/' || $2 || '#p9' where comment_id = $1::uuid and to_id = $3`, m, w.ids.ask, part)
			})
			w.change(marks, func() { w.write(`delete from comment_block_refs where comment_id = $1::uuid`, m) })
		}},
		{"another ask's part citing the ask, added, edited and removed", func(w *keptWorld) {
			s := w.ids.source
			w.change(marks, func() {
				w.write(`insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id, kind)
					values ($1::uuid, 'b1', 'ask/' || $1 || '#b1', 'ask', $2, 'cites')`, s, w.ids.ask)
			})
			w.change(marks, func() {
				w.write(`update ask_block_refs set to_id = $2 where ask_id = $1::uuid and kind = 'cites'`, s, w.ids.other)
			})
			w.change(marks, func() { w.write(`delete from ask_block_refs where ask_id = $1::uuid`, s) })
		}},
		{"a document version's link and tuple added, edited and removed", func(w *keptWorld) {
			d, a := w.ids.artifact, w.ids.ask
			w.change(marks, func() {
				w.write(`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
					values ($1::uuid, 'b3', 'KEPT/doc#b3', 'ask', $2, 'mentions', 2)`, d, a)
			})
			w.change(marks, func() {
				w.write(`update block_refs set to_id = $2 where artifact_id = $1::uuid and block_id = 'b3'`, d, w.ids.other)
			})
			w.change(marks, func() {
				w.write(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
					values ('block', 'KEPT/doc#b2', 'mentions', 'ask', $1, now(), '{}', 0, false)`, a)
			})
			w.change(marks, func() { w.write(`delete from block_refs where artifact_id = $1::uuid and block_id = 'b1'`, d) })
		}},
		{"a document version's pointer tuple added, changed and removed", func(w *keptWorld) {
			w.pointer()
			w.carried("b7", "pointer-tag", "owner", "ask", w.ids.ask)
			w.tupleWritten("b7", "owner", "ask", w.ids.ask, w.ids.other)
		}},
		{"a deleted comment and a removed document, through their cascades", func(w *keptWorld) {
			w.replica(`insert into artifacts (id, slug, name, kind, created_by, ref_key, project_key) values ($1::uuid, 'gone', 'Gone', 'doc', '{}', 'KEPT/gone', 'KEPT');
				insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
					values ($1::uuid, 'b1', 'KEPT/gone#b1', 'ask', $2, 'mentions', 1)`, "00000000-0000-4000-8000-00000000000d", w.ids.ask)
			w.settle()
			w.change(keptChecks{noMarkCheck: true, noPendingCheck: true}, func() {
				w.write(`delete from refs where from_kind = 'comment' and from_id = $1; delete from comments where id = $1::uuid`, w.ids.comment)
			})
			w.change(keptChecks{noMarkCheck: true, noPendingCheck: true}, func() {
				w.write(`delete from artifacts where id = '00000000-0000-4000-8000-00000000000d'::uuid`)
			})
		}},
		{"a source ask deleted, its parts and their citations going with it", func(w *keptWorld) {
			w.change(keptChecks{noMarkCheck: true, noPendingCheck: true}, func() { w.write(`delete from asks where id = $1::uuid`, w.ids.source) })
		}},
		{"a citing comment's visibility changed, and its author", func(w *keptWorld) {
			p := w.ids.private
			w.change(pending, func() {
				w.write(`update graph_nodes set made_by = '{"kind":"user","id":"bob"}' where kind = 'comment' and id = $1`, p)
			})
			w.change(pending, func() { w.write(`update graph_nodes set visibility = 'project' where kind = 'comment' and id = $1`, p) })
			w.change(pending, func() { w.write(`update graph_nodes set visibility = 'author' where kind = 'comment' and id = $1`, p) })
		}},
		{"a write under session_replication_role = replica", func(w *keptWorld) {
			w.change(marks, func() {
				w.replica(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'replica-comment', 'ask', $1, 'mentions')`, w.ids.ask)
			})
			for _, event := range keptCountEvents {
				w.exec(`alter table refs enable trigger backlink_mark_refs_` + event)
			}
			w.replica(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'replica-comment-2', 'ask', $1, 'mentions')`, w.ids.ask)
			w.requireAsLive("after a replica write with the triggers in mode O")
			w.requireControlDiffers(storage, "after a replica write with the triggers in mode O")
		}},
		{"a delete under DISABLE TRIGGER", func(w *keptWorld) {
			w.change(storage, func() {
				w.exec(`alter table refs disable trigger backlink_mark_refs_delete`)
				w.write(`delete from refs where from_kind = 'comment' and from_id = $1 and to_id = $2`, w.ids.comment, w.ids.other)
				w.exec(`alter table refs enable always trigger backlink_mark_refs_delete`)
			})
		}},
		{"a data-only restore with --disable-triggers", func(w *keptWorld) {
			path := w.dump("--data-only", "--table=public.refs")
			w.write(`delete from refs where from_kind = 'comment' and from_id = $1`, w.ids.private)
			w.settle()
			w.requireStored(w.ids.ask, "after the delete the restore takes back")
			w.write(`delete from refs`)
			w.settle()
			w.restore(path, "--data-only", "--disable-triggers")
			w.requireAsLive("after the data-only restore")
			w.requireControlDiffers(storage, "after the data-only restore")
		}},
		{"pg_restore --clean of a dump that left the marks' rows out", func(w *keptWorld) {
			w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'before-the-dump', 'ask', $1, 'mentions')`, w.ids.ask)
			path := w.dump("--exclude-table-data=public.backlink_marks")
			w.restoreTolerant(path, "--clean", "--if-exists")
			w.reopen()
			w.requireAsLive("after the restore with --clean")
			w.requireControlDiffers(storage, "after the restore with --clean")
			w.settle()
			w.requireAsLive("after the workers count the restore")
			w.requireStored(w.ids.ask, "after the workers count the restore")
		}},
		{"TRUNCATE of a counted table and a subset reloaded with COPY", func(w *keptWorld) {
			w.change(keptChecks{noStorageCheck: true, noPendingCheck: true}, func() {
				w.truncateAndCopy("refs", "to_id <> "+store.QuoteLiteral(w.ids.other))
			})
			w.change(keptChecks{noStorageCheck: true, noPendingCheck: true}, func() {
				w.write(`truncate comment_blocks`)
			})
		}},
		{"the database's backends ended after a write no worker counted", func(w *keptWorld) {
			w.change(marks, func() {
				w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'before-the-end', 'ask', $1, 'mentions')`, w.ids.ask)
				w.exec(`select pg_terminate_backend(pid) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()`)
				w.reopen()
			})
		}},
		{"VACUUM FULL of a counted table between a write and its count", func(w *keptWorld) {
			w.change(keptChecks{noMarkCheck: true, noStorageCheck: true}, func() {
				w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'vacuumed', 'ask', $1, 'mentions')`, w.ids.ask)
				w.exec(`vacuum full refs`)
			})
		}},
		{"a cited block removed by an edit and restored", func(w *keptWorld) {
			c := w.ids.comment
			w.change(pending, func() {
				w.write(`update comment_blocks set position = null, removed_at = now() where comment_id = $1::uuid`, c)
			})
			w.change(pending, func() {
				w.write(`update comment_blocks set position = 1, removed_at = null where comment_id = $1::uuid`, c)
			})
			w.change(pending, func() { w.write(`delete from comment_blocks where comment_id = $1::uuid`, c) })
			w.change(pending, func() {
				w.write(`update ask_blocks set position = null, removed_at = now() where ask_id = $1::uuid`, w.ids.source)
			})
		}},
		{"a pointed block's node gone", func(w *keptWorld) {
			w.change(pending, func() { w.write(`update graph_nodes set state = 'gone' where kind = 'block' and id = 'KEPT/doc#b2'`) })
			w.change(pending, func() { w.write(`update graph_nodes set state = 'live' where kind = 'block' and id = 'KEPT/doc#b2'`) })
		}},
		{"a pointer's attribute, its supertag's block type and its targets changed", func(w *keptWorld) {
			w.pointer()
			w.change(pending, func() { w.write(`update document_blocks set type = 'other-tag' where node_id = $1`, w.ids.ask) })
			w.change(pending, func() { w.write(`update document_blocks set type = 'ask-tag' where node_id = $1`, w.ids.ask) })
			w.change(keptChecks{noPendingCheck: true, noStorageCheck: true}, func() {
				w.write(`update graph_nodes set attributes = '{"name": "owner", "targets": ["nothing"]}' where kind = 'attribute' and id = 'kept-owner'`)
			})
		}},
		{"an artifact row appearing under a link from it, and its ref_key changed", func(w *keptWorld) {
			private := "00000000-0000-4000-8000-0000000000a1"
			w.replica(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('artifact', $1, 'ask', $2, 'cites');
				insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
					values ('artifact', 'KEPT/private', 'doc', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0)`, private, w.ids.ask)
			w.settle()
			w.change(pending, func() {
				w.replica(`insert into artifacts (id, slug, name, kind, created_by, ref_key, project_key)
					values ($1::uuid, 'private', 'Private', 'doc', '{}', 'KEPT/private', 'KEPT')`, private)
			})
			w.change(pending, func() { w.replica(`update artifacts set ref_key = 'KEPT/moved' where id = $1::uuid`, private) })
		}},
		{"a marking trigger's function replaced", func(w *keptWorld) {
			w.exec(`create or replace function public.backlink_mark_refs() returns trigger language plpgsql as $$ begin return null; end $$`)
			w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'unmarked', 'ask', $1, 'mentions')`, w.ids.ask)
			w.requireAsLive("after a write the replaced function did not mark")
			w.requireControlDiffers(storage, "after a write the replaced function did not mark")
			w.settle()
			w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'unmarked-after', 'ask', $1, 'mentions')`, w.ids.ask)
			w.requireAsLive("after the workers ran and another unmarked write")
			var manifest string
			if err := w.pools[0].QueryRow(w.ctx, keptCountManifestSQL).Scan(&manifest); err != nil {
				t.Fatal(err)
			}
			w.workers[0].manifest, w.workers[1].manifest = manifest, manifest
			w.settle()
			w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'unmarked-last', 'ask', $1, 'mentions')`, w.ids.ask)
			w.requireControlDiffers(keptChecks{}, "after a worker that trusted the replaced trigger counted")
		}},
		{"a count stored under another build's definition", func(w *keptWorld) {
			w.asWorker(`update backlink_counts set definition = 'another build', count = count + 7 where target_id = $1`, w.ids.ask)
			w.requireAsLive("with the ask's count stored under another definition")
			w.requireControlDiffers(keptChecks{noDefinitionCheck: true}, "with the ask's count stored under another definition")
		}},
		{"the ask's own part cited, removed from the ask and restored", func(w *keptWorld) {
			a := w.ids.ask
			w.change(marks, func() {
				w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'part-citer', 'ask_block', 'ask/' || $1 || '#p1', 'mentions')`, a)
			})
			w.change(keptChecks{noMarkCheck: true, noPendingCheck: true}, func() {
				w.write(`update ask_blocks set position = null, removed_at = now() where ask_id = $1::uuid and block_id = 'p1'`, a)
			})
			w.change(keptChecks{noMarkCheck: true, noPendingCheck: true}, func() {
				w.write(`update ask_blocks set position = 1, removed_at = null where ask_id = $1::uuid and block_id = 'p1'`, a)
			})
			w.change(marks, func() { w.write(`delete from refs where from_id = 'part-citer'`) })
		}},
		{"a citing node's row inserted after its links and deleted", func(w *keptWorld) {
			d, a := w.ids.artifact, w.ids.ask
			w.replica(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
					values ('block', 'KEPT/doc#b5', 'mentions', 'ask', $2, now(), '{}', 0, true);
				insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
					values ($1::uuid, 'b5', 'KEPT/doc#b5', 'ask', $2, 'mentions', 1, 'block', 'KEPT/doc#b5');
				insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', '00000000-0000-4000-8000-000000001a7e', 'ask', $2, 'mentions')`, d, a)
			w.settle()
			w.change(pending, func() {
				w.write(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
					values ('block', 'KEPT/doc#b5', 'paragraph', 'project', 'live', '{}', now(), '{}', 0)`)
			})
			w.change(pending, func() { w.replica(`delete from graph_nodes where kind = 'block' and id = 'KEPT/doc#b5'`) })
			w.change(pending, func() {
				w.write(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
					values ('comment', '00000000-0000-4000-8000-000000001a7e', 'comment', 'author', 'live', '{}', now(), '{"kind":"user","id":"bob"}', 0)`)
			})
			w.change(pending, func() {
				w.write(`delete from graph_nodes where kind = 'comment' and id = '00000000-0000-4000-8000-000000001a7e'`)
			})
		}},
		{"a read in the transaction of its own write, before its commit", func(w *keptWorld) {
			tx, err := w.pools[0].Begin(w.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(w.ctx) }()
			if _, err := tx.Exec(w.ctx, keptSQL(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'in-the-write', 'ask', $1, 'mentions')`, w.ids.ask)); err != nil {
				t.Fatal(err)
			}
			for _, who := range w.readers {
				statement, args, err := keptAskCountStatement(w.ctx, who, []string{w.ids.ask})
				if err != nil {
					t.Fatal(err)
				}
				rows, err := tx.Query(w.ctx, statement, args...)
				if err != nil {
					t.Fatal(err)
				}
				kept := map[string]int{}
				if err := scanBacklinkCounts(rows, "ask", kept); err != nil {
					t.Fatal(err)
				}
				live, err := BacklinkCounts(w.ctx, tx, who, "ask", []string{w.ids.ask}, AskBacklinkExclusions)
				if err != nil {
					t.Fatal(err)
				}
				if kept[w.ids.ask] != live[w.ids.ask] {
					t.Fatalf("a read in the write's own transaction as %+v counts %d, want the live statement's %d", who, kept[w.ids.ask], live[w.ids.ask])
				}
			}
		}},
		{"a count of zero, stored and after its last link goes", func(w *keptWorld) {
			w.requireStored(w.ids.bare, "for an ask no link names")
			w.change(marks, func() {
				w.write(`delete from refs where from_kind = 'comment' and from_id = $1 and to_id = $2`, w.ids.comment, w.ids.other)
			})
			w.requireStored(w.ids.other, "after the other ask's last link went")
		}},
		{"the worker's backend ended before its unit commits", func(w *keptWorld) {
			w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'cut-short', 'ask', $1, 'mentions')`, w.ids.ask)
			w.workers[0].BeforeCommit = func([]string) {
				w.exec(`select pg_terminate_backend(pid) from pg_stat_activity
					where datname = current_database() and pid <> pg_backend_pid() and state = 'idle in transaction'
						and query like '%delete from backlink_marks%'`)
			}
			if _, err := w.workers[0].Pass(w.ctx); err == nil {
				t.Fatal("a unit whose backend ended before its commit answered no error")
			}
			w.workers[0].BeforeCommit = nil
			w.requireAsLive("after a unit that ended before its commit")
			w.requireControlDiffers(marks, "after a unit that ended before its commit")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.run(newKeptWorld(t))
		})
	}
}

// A unit that a bound ends switches the worker to one-ask units, and a one-ask recount that a
// bound ends leaves its ask marked and goes on with the marked asks after it, so one ask that
// cannot be counted within the bounds holds back no other. Each row holds the slower of two marked
// asks past one bound: its count's statement past the statement_timeout (57014), or the unit's
// client stalled before its commit past the transaction_timeout (25P04). Controls: with every unit
// counting a whole batch, the worker fails on the slow ask's batch on each pass and never counts
// the quick one; with keptCountTimedOut blind to a row's code, that row does the same.
func TestKeptCountsDoesNotLetOneTimedOutAskHoldBackTheOthers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		code string
		hold func(w *keptWorld, worker *KeptCounts, slow string)
	}{
		{"a statement past its statement_timeout", pgerrcode.QueryCanceled, func(w *keptWorld, _ *KeptCounts, slow string) {
			w.asWorker(`
				create table slow_kept_ask (id text);
				insert into slow_kept_ask values ($1);
				create function delay_kept_ask() returns trigger language plpgsql as $$
				begin
					if exists (select from slow_kept_ask where id = new.target_id) then
						perform pg_sleep(30);
					end if;
					return new;
				end $$;
				create trigger delay_kept_ask before insert on backlink_counts
					for each row execute function delay_kept_ask();
			`, slow)
		}},
		{"a client stall past its transaction_timeout", sqlstate.TransactionTimeout, func(w *keptWorld, worker *KeptCounts, slow string) {
			worker.BeforeCommit = func(asks []string) {
				if !slices.Contains(asks, slow) {
					return
				}
				// The unit holds the slow ask's advisory lock, so this returns once its transaction ends.
				ctx, cancel := context.WithTimeout(w.ctx, keptUnitGuard)
				defer cancel()
				if _, err := w.pools[1].Exec(ctx, `select pg_advisory_xact_lock(hashtext('backlink_counts'), hashtext($1))`, slow); err != nil {
					w.t.Errorf("the unit's transaction held the slow ask's advisory lock through its client's stall: %v", err)
				}
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newKeptWorld(t)
			slow, quick := min(w.ids.ask, w.ids.other), max(w.ids.ask, w.ids.other)
			w.asWorker(`insert into backlink_marks (target_kind, target_id) values ('ask', $1), ('ask', $2)`, slow, quick)
			worker := w.workers[0]
			row.hold(w, worker, slow)
			for _, unit := range []string{"the unit of both asks", "the one-ask unit of the slow ask"} {
				if _, err := worker.Pass(w.ctx); !store.ReadSQLState(err).Is(row.code) {
					t.Fatalf("%s answered %v, want its bound's %s", unit, err, row.code)
				}
			}
			if worked, err := worker.Pass(w.ctx); err != nil || !worked {
				t.Fatalf("the worker did not go on to the quick ask: worked=%t, error=%v", worked, err)
			}
			w.requireStored(quick, "after the slow ask's units ended at a bound")
			var owed bool
			if err := w.pools[0].QueryRow(w.ctx, `select exists (
				select from backlink_marks where target_kind = 'ask' and target_id = $1
			)`, slow).Scan(&owed); err != nil || !owed {
				t.Fatalf("the slow ask's mark was lost: owed=%t, error=%v", owed, err)
			}
		})
	}
}

// Each of the worker's transactions starts with keptCountSettings, so a unit something holds ends at a
// bound, leaves the ask's mark, and the worker's next unit counts the ask once nothing holds it.
// In the first row a transaction of the test locks the ask's stored count, and the unit that counts
// the ask again waits on that lock in its write of the count until its statement_timeout ends the
// statement (57014). In the second the unit's client stalls in BeforeCommit, between two of its
// statements, where no statement's timer runs, until a session of the test is granted the advisory
// lock the unit took on the ask: only the end of the unit's transaction frees it, which its
// transaction_timeout brings while the client stalls (25P04). Control: with no bound the first
// row's unit waits on the lock and the second row's lock stays held, each until keptUnitGuard, and
// each row fails on its own line.
func TestAUnitHeldPastItsBoundEndsThereAndTheNextUnitCountsTheAsk(t *testing.T) {
	t.Parallel()
	t.Run("a statement past its statement_timeout", func(t *testing.T) {
		w := newKeptWorld(t)
		w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'a-held-writer', 'ask', $1, 'mentions')`, w.ids.ask)
		holder, err := w.pools[1].Begin(w.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		if _, err := holder.Exec(w.ctx, `select from backlink_counts where target_kind = 'ask' and target_id = $1 for update`, w.ids.ask); err != nil {
			t.Fatalf("lock the ask's stored count: %v", err)
		}
		worker := &KeptCounts{Pool: w.pools[0]}
		took, err := passUntilHeld(t, w, worker, func() bool { return false })
		if state := store.ReadSQLState(err); !state.Is(pgerrcode.QueryCanceled) || !strings.Contains(state.PgError().Message, "statement timeout") {
			t.Fatalf("the unit that waited on the count's lock ended after %s with %v, want its statement_timeout (%s) at %s", took, err, pgerrcode.QueryCanceled, keptCountStatementBound)
		}
		t.Logf("the unit that waited on the count's lock ended after %s at its statement_timeout", took)
		w.requireMarked("after the unit its statement_timeout ended")
		if err := holder.Rollback(w.ctx); err != nil {
			t.Fatal(err)
		}
		w.countOnward(worker, "once the count's lock was free")
	})
	t.Run("a client stall past its transaction_timeout", func(t *testing.T) {
		w := newKeptWorld(t)
		w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'a-stalled-writer', 'ask', $1, 'mentions')`, w.ids.ask)
		worker := &KeptCounts{Pool: w.pools[0]}
		var stalled bool
		var stall time.Duration
		var waited error
		worker.BeforeCommit = func(asks []string) {
			stalled = true
			ctx, cancel := context.WithTimeout(w.ctx, keptUnitGuard)
			defer cancel()
			began := time.Now()
			_, waited = w.pools[1].Exec(ctx, `select pg_advisory_xact_lock(hashtext('backlink_counts'), hashtext($1))`, asks[0])
			stall = time.Since(began)
		}
		took, err := passUntilHeld(t, w, worker, func() bool { return stalled })
		if waited != nil {
			t.Fatalf("the unit's transaction held the ask's advisory lock through %s of its client's stall: the test's wait for it ended with %v", stall, waited)
		}
		if !store.ReadSQLState(err).Is(sqlstate.TransactionTimeout) {
			t.Fatalf("the unit whose transaction ended %s into its client's stall answered %v, want its transaction_timeout (%s)", stall, err, sqlstate.TransactionTimeout)
		}
		t.Logf("the unit's transaction ended %s into its client's stall, and the unit answered after %s: %v", stall, took, err)
		w.requireMarked("after the unit its transaction_timeout ended")
		worker.BeforeCommit = nil
		w.countOnward(worker, "once its client no longer stalled")
	})
}

func (w *keptWorld) restoreTolerant(path string, args ...string) {
	w.t.Helper()
	if _, err := exec.LookPath("pg_restore"); err != nil {
		testdb.SkipOutsideCI(w.t, "pg_restore is not on PATH, and this case restores the database with it: install PostgreSQL 18's client (postgresql-client-18)")
	}
	_, err := dbcompare.Client(w.t.Context(), dbcompare.Command{
		Program:     "pg_restore",
		Shown:       strings.Join(args, " "),
		DatabaseURL: w.pools[0].Config().ConnString(),
		Args:        append(slices.Clone(args), path),
	})
	w.t.Logf("pg_restore %v: %v", args, err)
}

func (w *keptWorld) truncateAndCopy(table, keeps string) {
	w.t.Helper()
	tx, err := w.pools[0].Begin(w.ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(w.ctx) }()
	rows, err := tx.Query(w.ctx, `select * from `+table+` where `+keeps)
	if err != nil {
		w.t.Fatal(err)
	}
	var columns []string
	for _, field := range rows.FieldDescriptions() {
		columns = append(columns, field.Name)
	}
	var kept [][]any
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			w.t.Fatal(err)
		}
		kept = append(kept, values)
	}
	if err := rows.Err(); err != nil {
		w.t.Fatal(err)
	}
	if _, err := tx.Exec(w.ctx, `truncate `+table); err != nil {
		w.t.Fatal(err)
	}
	if _, err := tx.CopyFrom(w.ctx, pgx.Identifier{table}, columns, pgx.CopyFromRows(kept)); err != nil {
		w.t.Fatalf("copy %d rows back into %s: %v", len(kept), table, err)
	}
	if err := tx.Commit(w.ctx); err != nil {
		w.t.Fatal(err)
	}
}

func (w *keptWorld) reopen() {
	w.t.Helper()
	for process := range w.pools {
		reopened, err := store.Open(w.ctx, w.database.Pool.Config().ConnString())
		if err != nil {
			w.t.Fatalf("reopen process %d's pool: %v", process+1, err)
		}
		w.t.Cleanup(reopened.Pool.Close)
		w.pools[process] = reopened.Pool
		w.workers[process] = &KeptCounts{Pool: reopened.Pool}
	}
}

// passUntilHeld runs worker's units, each under keptUnitGuard, until one answers an error or held
// says the unit the test holds ran, and answers how long that unit took and its error. A worker
// that runs out of work first fails t.
func passUntilHeld(t *testing.T, w *keptWorld, worker *KeptCounts, held func() bool) (time.Duration, error) {
	t.Helper()
	for range 10 {
		ctx, cancel := context.WithTimeout(w.ctx, keptUnitGuard)
		began := time.Now()
		worked, err := worker.Pass(ctx)
		cancel()
		if err != nil || held() {
			return time.Since(began), err
		}
		if !worked {
			t.Fatal("the worker ran out of work before the unit the test holds")
		}
	}
	t.Fatal("the worker ran 10 units, and none was the unit the test holds")
	return 0, nil
}
