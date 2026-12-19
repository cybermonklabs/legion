package refs

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each case changes what the count reads in one of the ways a stored count could stop matching
// the statement, and holds every read of both processes, by readers who prove no author, alice and
// bob, to the live statement's answer before the workers count the change and after. Its control
// leaves out the one check that catches it, and a read then answers otherwise.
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
		{"a message's citation of a part added, edited and removed", func(w *keptWorld) {
			m, part := w.ids.message, "ask/"+w.ids.ask+"#p1"
			w.change(marks, func() {
				w.write(`insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind)
					values ($1::uuid, 'b1', 'message/' || $1 || '#b1', 'ask_block', $2, 'mentions')`, m, part)
			})
			w.change(marks, func() {
				w.write(`update message_block_refs set to_id = 'ask/' || $2 || '#p9' where message_id = $1::uuid and to_id = $3`, m, w.ids.ask, part)
			})
			w.change(marks, func() { w.write(`delete from message_block_refs where message_id = $1::uuid`, m) })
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
				w.replica(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'replica-message', 'ask', $1, 'mentions')`, w.ids.ask)
			})
			// Without ENABLE ALWAYS the write passes the triggers: in mode O, a read that does not
			// ask the storage identity answers the count stored before it.
			for _, event := range keptCountEvents {
				w.exec(`alter table refs enable trigger backlink_mark_refs_` + event)
			}
			w.replica(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'replica-message-2', 'ask', $1, 'mentions')`, w.ids.ask)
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
			w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'before-the-dump', 'ask', $1, 'mentions')`, w.ids.ask)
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
				w.write(`truncate messages cascade`)
			})
		}},
		{"the database's backends ended after a write no worker counted", func(w *keptWorld) {
			w.change(marks, func() {
				w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'before-the-end', 'ask', $1, 'mentions')`, w.ids.ask)
				w.exec(`select pg_terminate_backend(pid) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()`)
				w.reopen()
			})
		}},
		{"VACUUM FULL of a counted table between a write and its count", func(w *keptWorld) {
			w.change(keptChecks{noMarkCheck: true, noStorageCheck: true}, func() {
				w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'vacuumed', 'ask', $1, 'mentions')`, w.ids.ask)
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
			// The link's source is read by its artifact's ref_key, so the artifact's row decides whose
			// count it is.
			w.change(pending, func() {
				w.replica(`insert into artifacts (id, slug, name, kind, created_by, ref_key, project_key)
					values ($1::uuid, 'private', 'Private', 'doc', '{}', 'KEPT/private', 'KEPT')`, private)
			})
			w.change(pending, func() { w.replica(`update artifacts set ref_key = 'KEPT/moved' where id = $1::uuid`, private) })
		}},
		{"a marking trigger's function replaced", func(w *keptWorld) {
			w.exec(`create or replace function public.backlink_mark_refs() returns trigger language plpgsql as $$ begin return null; end $$`)
			w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'unmarked', 'ask', $1, 'mentions')`, w.ids.ask)
			w.requireAsLive("after a write the replaced function did not mark")
			w.requireControlDiffers(storage, "after a write the replaced function did not mark")
			// The workers count nothing under triggers that are not this build's, so a write the
			// replaced function misses after their units still reads live.
			w.settle()
			w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'unmarked-after', 'ask', $1, 'mentions')`, w.ids.ask)
			w.requireAsLive("after the workers ran and another unmarked write")
			// A worker that trusted whatever triggers stand would count under the replaced one, and
			// the next write it misses leaves a stale count every read answers.
			var manifest string
			if err := w.pools[0].QueryRow(w.ctx, keptCountManifestSQL).Scan(&manifest); err != nil {
				t.Fatal(err)
			}
			w.workers[0].manifest, w.workers[1].manifest = manifest, manifest
			w.settle()
			w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'unmarked-last', 'ask', $1, 'mentions')`, w.ids.ask)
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
				w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'part-citer', 'ask_block', 'ask/' || $1 || '#p1', 'mentions')`, a)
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
				insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'kept-late', 'ask', $2, 'mentions')`, d, a)
			w.settle()
			w.change(pending, func() {
				w.write(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
					values ('block', 'KEPT/doc#b5', 'paragraph', 'project', 'live', '{}', now(), '{}', 0)`)
			})
			// block_refs' foreign key to graph_nodes holds an ordinary write back, and a replica one
			// passes it.
			w.change(pending, func() { w.replica(`delete from graph_nodes where kind = 'block' and id = 'KEPT/doc#b5'`) })
			w.change(pending, func() {
				w.write(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
					values ('comment', 'kept-late', 'comment', 'author', 'live', '{}', now(), '{"kind":"user","id":"bob"}', 0)`)
			})
			w.change(pending, func() { w.write(`delete from graph_nodes where kind = 'comment' and id = 'kept-late'`) })
		}},
		{"a read in the transaction of its own write, before its commit", func(w *keptWorld) {
			tx, err := w.pools[0].Begin(w.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(w.ctx) }()
			if _, err := tx.Exec(w.ctx, keptSQL(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'in-the-write', 'ask', $1, 'mentions')`, w.ids.ask)); err != nil {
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
			w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'cut-short', 'ask', $1, 'mentions')`, w.ids.ask)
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

// pointer gives the world's ask a tuple whose kind is an attribute that points: block
// KEPT/doc#b3, of supertag pointer-tag, points at the ask under the attribute owner, whose targets
// are ask-tag; and a document block whose node is the ask's own id, of type ask-tag, so the target
// test (block_ref_listed) reads it. The tuple counts while that block's type is one of the targets.
func (w *keptWorld) pointer() {
	w.t.Helper()
	w.replica(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values
			('attribute', 'kept-owner', 'attribute', 'project', 'live', '{"name": "owner", "targets": ["ask-tag"]}', now(), '{}', 0),
			('block', 'KEPT/doc#b3', 'pointer-tag', 'project', 'live', '{}', now(), '{}', 0);
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			('attribute', 'kept-owner', 'attribute_of', 'supertag', 'pointer-tag', now(), '{}', 0, true),
			('block', 'KEPT/doc#b3', 'owner', 'ask', $2, now(), '{}', 0, true);
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			values ($1::uuid, 'b3', 'KEPT/doc#b3', 'ask', $2, 'owner', 1, 'block', 'KEPT/doc#b3');
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at) values
			($1::uuid, 'b3', 'KEPT/doc#b3', 'pointer-tag', 's', 'e', 1, now()),
			($1::uuid, 'b4', $2, 'ask-tag', 's', 'e', 1, now())`, w.ids.artifact, w.ids.ask)
	w.settle()
	w.requireAsLive("after the pointer's rows")
}

// The count's own tables change only through the worker: a delete of a mark or a pending row, a
// lowered epoch and a count changed or deleted by anyone else are each refused, in either session
// role. With the guard of the marks disabled, a deleted mark leaves a stale
// count that a read not asking the storage identity answers.
func TestTheKeptCountsOwnTablesChangeOnlyThroughTheWorker(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'guarded', 'ask', $1, 'mentions')`, w.ids.ask)
	w.write(`update graph_nodes set made_by = '{"kind":"user","id":"bob"}' where kind = 'comment' and id = $1`, w.ids.private)
	w.refused(
		`delete from backlink_marks`,
		`delete from backlink_pending`,
		`update backlink_count_epochs set epoch = epoch - 1`,
		`delete from backlink_counts`,
		`update backlink_counts set count = 0`,
	)
	tx, err := w.workers[0].begin(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(w.ctx, `update backlink_count_epochs set epoch = epoch - 1`); err == nil || !strings.Contains(err.Error(), "only rises") {
		t.Fatalf("the worker lowered the epoch: %v", err)
	}
	_ = tx.Rollback(w.ctx)
	w.requireAsLive("after the refused writes")

	w.exec(`alter table backlink_marks disable trigger backlink_marks_guard`)
	w.exec(`alter table backlink_pending disable trigger backlink_pending_guard`)
	w.exec(`delete from backlink_marks`)
	w.exec(`delete from backlink_pending`)
	w.requireAsLive("after marks deleted with the guard disabled")
	w.requireControlDiffers(keptChecks{noStorageCheck: true}, "after marks deleted with the guard disabled")
}

// A data-only restore of the count's own tables with --disable-triggers leaves their guards in
// mode O, so the storage identity is empty and every read is live until the guards are in mode A
// again; the workers then count every ask once more.
func TestADataOnlyRestoreOfTheKeptCountsOwnTablesEmptiesTheStorageIdentity(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	path := w.dump("--data-only", "--table=public.backlink_counts")
	w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'after-the-dump', 'ask', $1, 'mentions')`, w.ids.ask)
	w.settle()
	w.asWorker(`delete from backlink_counts`)
	w.restore(path, "--data-only", "--disable-triggers")
	var storage string
	if err := w.pools[0].QueryRow(w.ctx, `select `+keptCountStorage).Scan(&storage); err != nil {
		t.Fatal(err)
	}
	if storage != "" {
		t.Fatalf("the storage identity after a data-only restore with --disable-triggers is %q, want empty", storage)
	}
	w.requireAsLive("after the restore of the counts")
	w.requireControlDiffers(keptChecks{noStorageCheck: true}, "after the restore of the counts")
	w.settle()
	w.exec(`alter table backlink_counts enable always trigger backlink_counts_guard`)
	w.settle()
	w.requireAsLive("after the guard is in mode A again")
	w.requireStored(w.ids.ask, "after the guard is in mode A again")
}

// A counted relation with no marking triggers, as between two of the trigger migrations, or one of
// its triggers renamed, or a function the count calls replaced or given a setting: the storage
// identity is empty or changed, every read is live, and the workers store nothing while it is
// empty.
func TestAChangedOrMissingTriggerOrFunctionChangesTheStorageIdentity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		change func(w *keptWorld)
	}{
		{"the triggers of one relation missing", func(w *keptWorld) {
			for _, event := range keptCountEvents {
				w.exec(`drop trigger backlink_mark_block_refs_` + event + ` on block_refs`)
			}
			w.write(`delete from block_refs where block_id = 'b1'`)
		}},
		{"a trigger renamed", func(w *keptWorld) {
			w.exec(`alter trigger backlink_mark_block_refs_delete on block_refs rename to kept_renamed`)
			w.write(`delete from block_refs where block_id = 'b1'`)
		}},
		{"block_ref_listed replaced", func(w *keptWorld) {
			w.pointer()
			w.exec(`create or replace function public.block_ref_listed(to_types text[], to_id text) returns boolean language sql stable as $$ select $1 is null $$`)
		}},
		{"block_pointer_targets given a setting", func(w *keptWorld) {
			w.pointer()
			w.asWorker(`update backlink_counts set count = count + 1 where target_id = $1`, w.ids.ask)
			w.exec(`alter function public.block_pointer_targets(text, text) set search_path = public`)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newKeptWorld(t)
			c.change(w)
			w.requireAsLive("after the change")
			w.requireControlDiffers(keptChecks{noStorageCheck: true, noMarkCheck: true}, "after the change")
			w.settle()
			w.requireAsLive("after the workers ran")
		})
	}
}

// A worker counts the ask from a snapshot taken before a second write, and another worker counts
// it after that write and commits first: the first worker's write of the ask's row is refused
// (40001), so the newer count stands and the read answers it. Its control writes the older
// snapshot's parts in a transaction of their own, as a worker that counted and wrote apart would:
// the second write's mark is gone and the stored count lacks it.
func TestACountFromAnOlderSnapshotNeverReplacesANewerOne(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	ask := w.ids.ask
	older := func() pgx.Tx {
		t.Helper()
		tx, err := w.workers[0].begin(w.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(w.ctx, `select 1`); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'first-writer', 'ask', $1, 'mentions')`, ask)
	tx := older()
	w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'second-writer', 'ask', $1, 'mentions')`, ask)
	if worked, err := w.workers[1].Pass(w.ctx); err != nil || !worked {
		t.Fatalf("the second worker's unit: worked %v, %v", worked, err)
	}
	if err := w.workers[0].count(w.ctx, tx, []string{ask}); !keptRetryable(err) {
		t.Fatalf("the older snapshot's count of the ask answered %v, want a refusal of its commit (40001)", err)
	}
	_ = tx.Rollback(w.ctx)
	w.requireAsLive("after the older snapshot's count was refused")
	w.requireStored(ask, "after the older snapshot's count was refused")

	tx = older()
	w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'third-writer', 'ask', $1, 'mentions')`, ask)
	statement, _ := backlinkCountSQL("ask", AskBacklinkExclusions, true)
	count, keys, deltas, err := keptAskParts(w.ctx, tx, statement, ask)
	if err != nil {
		t.Fatal(err)
	}
	_ = tx.Rollback(w.ctx)
	if _, err := w.pools[0].Exec(w.ctx, `begin; set local dispatch.backlink_counts_worker = 'on';
		update backlink_counts set count = `+strconv.FormatInt(count, 10)+`, keys = `+keptTextArray(keys)+`, deltas = `+keptBigintArray(deltas)+` where target_id = `+store.QuoteLiteral(ask)+`;
		delete from backlink_marks where target_id = `+store.QuoteLiteral(ask)+`; commit`); err != nil {
		t.Fatal(err)
	}
	w.requireControlDiffers(keptChecks{}, "after the older snapshot's parts were written apart from it")
}

// keptTextArray and keptBigintArray are SQL literals of an array.
func keptTextArray(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = store.QuoteLiteral(value)
	}
	return `array[` + strings.Join(quoted, ", ") + `]::text[]`
}

func keptBigintArray(values []int64) string {
	text := make([]string, len(values))
	for i, value := range values {
		text[i] = strconv.FormatInt(value, 10)
	}
	return `array[` + strings.Join(text, ", ") + `]::bigint[]`
}

// The reader keys: a link from a node reserved for its author counts for that author alone,
// whatever shape the node's author takes, and a link from an interaction counts for the credential
// that asked it alone; a reader whose author matches one node and whose credential matches
// another counts both. Its control stores the first part alone.
func TestTheKeptCountsPartsServeEachReaderKey(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	alice, s1, svc := "alice", "kept-session", "kept-service"
	owned := model.Actor{Kind: "session", ID: "kept-owned", Owner: &alice}
	proven := model.Actor{Kind: "session", ID: s1, Proven: true}
	service := model.Actor{Kind: "workload", ID: "", Service: &svc}
	w.readers = append(w.readers, owned, proven, service)
	w.change(keptChecks{noPendingCheck: true, noMarkCheck: true}, func() {
		w.write(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values
				('comment', 'by-owner', 'comment', 'author', 'live', '{}', now(), '{"kind":"session","id":"another","owner":" Alice "}', 0),
				('comment', 'by-session', 'comment', 'author', 'live', '{}', now(), '{"kind":"session","id":"kept-session","proven":true}', 0),
				('comment', 'by-service', 'comment', 'author', 'live', '{}', now(), '{"kind":"workload","service":"kept-service"}', 0),
				('interaction', 'asked-by-owned', 'interaction', 'author', 'live', '{}', now(), '{"kind":"session","id":"kept-owned","owner":"alice"}', 0);
			insert into refs (from_kind, from_id, to_kind, to_id, kind) values
				('comment', 'by-owner', 'ask', $1, 'mentions'), ('comment', 'by-session', 'ask', $1, 'mentions'),
				('comment', 'by-service', 'ask', $1, 'mentions'), ('interaction', 'asked-by-owned', 'ask', $1, 'mentions')`, w.ids.ask)
	})
	var keys []string
	if err := w.pools[0].QueryRow(w.ctx, `select keys from backlink_counts where target_id = $1`, w.ids.ask).Scan(&keys); err != nil {
		t.Fatal(err)
	}
	if len(keys) < 4 {
		t.Fatalf("the ask's parts hold the keys %v, want one for each author and the interaction's credential", keys)
	}
	w.asWorker(`update backlink_counts set keys = '{}', deltas = '{}' where target_id = $1`, w.ids.ask)
	w.requireControlDiffers(keptChecks{}, "with the first part stored alone")
}

// A list holds a stored ask, a marked one, one not yet counted and one stored under another
// definition, and answers each as the live statement does; the list read without the mark check
// answers the marked ask's stored count.
func TestAKeptCountListMixesStoredMarkedUnfilledAndOtherDefinitionAsks(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	unfilled := "00000000-0000-4000-8000-0000000000aa"
	w.replica(`insert into asks (id, issue_key, author, question) values ($1::uuid, 'KEPT-1', '{"kind":"user","id":"alice"}', 'Unfilled?');
		insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', 'unfilled-citer', 'ask', $1, 'mentions')`, unfilled)
	w.asWorker(`delete from backlink_marks where target_id = $1;
		update backlink_counts set definition = 'another build', count = count + 3 where target_id = $2`, unfilled, w.ids.other)
	w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'marks-the-ask', 'ask', $1, 'mentions')`, w.ids.ask)
	list := []string{w.ids.ask, w.ids.other, unfilled, w.ids.source}
	for _, pool := range w.pools {
		for _, who := range w.readers {
			kept, live := w.kept(pool, who, list, keptChecks{}), w.live(pool, who, list)
			for _, id := range list {
				if kept[id] != live[id] {
					t.Fatalf("the list read as %+v counts %s as %d, want the live statement's %d", who, id, kept[id], live[id])
				}
			}
		}
	}
	if kept, live := w.kept(w.pools[0], model.Actor{}, list, keptChecks{noMarkCheck: true}), w.live(w.pools[0], model.Actor{}, list); kept[w.ids.ask] == live[w.ids.ask] {
		t.Fatalf("the list read without the mark check counts the marked ask as the live statement does (%d): the case shows nothing", live[w.ids.ask])
	}
}

// Every relation the count reads carries the four marking triggers in mode A, and every function
// its statement calls is one the storage identity hashes by its definition: the relations and
// functions are read from Postgres's dependencies of the statement itself, so an arm over another
// relation fails here until that relation is marked. The two SQL functions the statement calls
// read relations in their bodies, which pg_depend does not record, so those are named here.
func TestTheKeptAskCountMarksEveryRelationItReads(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	statement, _ := backlinkCountSQL("ask", AskBacklinkExclusions, true)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	view := strings.NewReplacer("$1", "'x'::text", "$2", "'{}'::text[]", "$3", "null::jsonb", "$4", "'{}'::text[]").Replace(statement)
	if _, err := tx.Exec(ctx, `create temporary view kept_count_reads as `+view); err != nil {
		t.Fatalf("make a view of the count's statement: %v", err)
	}
	rows, err := tx.Query(ctx, `
		select distinct d.refobjid::regclass::text from pg_depend d join pg_rewrite r on r.oid = d.objid
		where r.ev_class = 'kept_count_reads'::regclass and d.classid = 'pg_rewrite'::regclass
			and d.refclassid = 'pg_class'::regclass and d.refobjid <> r.ev_class`)
	if err != nil {
		t.Fatal(err)
	}
	relations, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	relations = append(relations, "document_blocks", "graph_nodes", "graph_tuples")
	slices.Sort(relations)
	if relations = slices.Compact(relations); !slices.Equal(relations, keptCountedRelations) {
		t.Fatalf("the count reads %v, and the kept count marks %v", relations, keptCountedRelations)
	}
	rows, err = tx.Query(ctx, `
		select distinct replace(d.refobjid::regprocedure::text, ',', ', ') from pg_depend d join pg_rewrite r on r.oid = d.objid
		join pg_proc p on p.oid = d.refobjid
		where r.ev_class = 'kept_count_reads'::regclass and d.refclassid = 'pg_proc'::regclass
			and p.pronamespace <> 'pg_catalog'::regnamespace
		order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	called, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(called, keptCountCalled) {
		t.Fatalf("the count calls %v, and the storage identity hashes %v", called, keptCountCalled)
	}
	rows, err = tx.Query(ctx, `
		select t.tgrelid::regclass::text || ' ' || t.tgname from pg_trigger t
		where t.tgname like 'backlink\_mark\_%' and t.tgenabled = 'A' order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	marking, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, relation := range keptCountedRelations {
		for _, event := range keptCountEvents {
			want = append(want, relation+" backlink_mark_"+relation+"_"+event)
		}
	}
	slices.Sort(want)
	if !slices.Equal(marking, want) {
		t.Fatalf("the marking triggers in mode A are %v, want %v", marking, want)
	}
}

// keptCountManifest is the definitions a database the build migrated holds.
func TestTheKeptCountsManifestIsTheMigrations(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var manifest string
	if err := database.Pool.QueryRow(t.Context(), keptCountManifestSQL).Scan(&manifest); err != nil {
		t.Fatal(err)
	}
	if manifest != keptCountManifest {
		t.Fatalf("a database this build migrated holds the kept count's triggers and functions as manifest %q, and keptCountManifest is %q: "+
			"a migration changed one, so set keptCountManifest to the database's once its marks are reviewed", manifest, keptCountManifest)
	}
}
