package refs

import (
	"errors"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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

// carried gives the world's document a block, KEPT/doc#<block> of type blockType, live and seen by
// everyone, and the block_refs row that carries its tuple of kind to (toKind, toID): what a tuple
// from the block needs to count (liveNode, blockRefCarries, and block_pointer_targets' read of the
// block's type).
func (w *keptWorld) carried(block, blockType, kind, toKind, toID string) {
	w.t.Helper()
	w.replica(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('block', 'KEPT/doc#' || $2, $3, 'project', 'live', '{}', now(), '{}', 0);
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, 'KEPT/doc#' || $2, $3, 's', 'e', 1, now());
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			values ($1::uuid, $2, 'KEPT/doc#' || $2, $5, $6, $4, 1, 'block', 'KEPT/doc#' || $2)`,
		w.ids.artifact, block, blockType, kind, toKind, toID)
	w.settle()
}

// tupleWritten writes the tuple carried carries, from KEPT/doc#<block> of kind to (toKind, toID),
// then moves it to away and back, to a kind the count leaves out and back, and deletes it: each
// a change of the ask's count that the tuple's own mark of the ask catches.
func (w *keptWorld) tupleWritten(block, kind, toKind, toID, away string) {
	w.t.Helper()
	marks := keptChecks{noMarkCheck: true}
	from := "KEPT/doc#" + block
	w.change(marks, func() {
		w.write(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('block', $1, $2, $3, $4, now(), '{}', 0, true)`, from, kind, toKind, toID)
	})
	w.change(marks, func() { w.write(`update graph_tuples set to_id = $2 where from_id = $1`, from, away) })
	w.change(marks, func() { w.write(`update graph_tuples set to_id = $2 where from_id = $1`, from, toID) })
	w.change(marks, func() {
		w.write(`update graph_tuples set kind = $2 where from_id = $1`, from, AskBacklinkExclusions[0])
	})
	w.change(marks, func() { w.write(`update graph_tuples set kind = $2 where from_id = $1`, from, kind) })
	w.change(marks, func() { w.write(`delete from graph_tuples where from_id = $1`, from) })
}

// The count's own tables change only through the worker: a delete of a mark or a pending row, a
// lowered epoch, a count changed or deleted and a TRUNCATE of any of the four by anyone else are
// each refused, in either session role. With the guard of the marks disabled, a deleted mark
// leaves a stale count that a read not asking the storage identity answers.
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
		`truncate backlink_marks`,
		`truncate backlink_pending`,
		`truncate backlink_counts`,
		`truncate backlink_count_epochs`,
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

// A TRUNCATE of the marks gives the table another file node. The guard refuses the TRUNCATE
// (TestTheKeptCountsOwnTablesChangeOnlyThroughTheWorker); here a session that sets the worker's
// setting runs it past the guard, after a write whose mark it removes and which a unit's older
// snapshot does not see. That snapshot names the file node the marks had, so the unit's storage
// identity is empty, it stores nothing, and every read stays live.
func TestATruncateOfTheMarksPastTheGuardLeavesAnOlderUnitNothingToStore(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	tx, err := w.workers[0].begin(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(w.ctx) }()
	if _, err := tx.Exec(w.ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'before-the-truncate', 'ask', $1, 'mentions')`, w.ids.ask)
	w.asWorker(`truncate backlink_marks`)
	if err := w.workers[0].count(w.ctx, tx, []string{w.ids.ask}); !errors.Is(err, errUnstored) {
		t.Fatalf("a count whose snapshot is older than a TRUNCATE of the marks answered %v, want %v", err, errUnstored)
	}
	_ = tx.Rollback(w.ctx)
	w.requireAsLive("after a TRUNCATE of the marks past the guard, beside an older snapshot")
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
// its triggers renamed, or a function the count calls replaced or given a setting, or
// backlink_mark_ask_blocks replaced by one that lets through a part row whose node id names
// another ask, or a counted relation or one of the count's own tables made unlogged, which a crash
// would empty with no mark: the storage identity is empty or changed, every read is live, and the
// workers store nothing, the identity being empty or the triggers and functions not this build's.
// A worker that deletes every count first finds none stored after its units.
func TestAChangedOrMissingTriggerOrFunctionChangesTheStorageIdentity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		change func(w *keptWorld)
		empty  bool
	}{
		{"the triggers of one relation missing", func(w *keptWorld) {
			for _, event := range keptCountEvents {
				w.exec(`drop trigger backlink_mark_block_refs_` + event + ` on block_refs`)
			}
			w.write(`delete from block_refs where block_id = 'b1'`)
		}, true},
		{"a trigger renamed", func(w *keptWorld) {
			w.exec(`alter trigger backlink_mark_block_refs_delete on block_refs rename to kept_renamed`)
			w.write(`delete from block_refs where block_id = 'b1'`)
		}, true},
		{"block_ref_listed replaced", func(w *keptWorld) {
			w.pointer()
			w.exec(`create or replace function public.block_ref_listed(to_types text[], to_id text) returns boolean language sql stable as $$ select $1 is null $$`)
		}, false},
		{"block_pointer_targets replaced", func(w *keptWorld) {
			w.pointer()
			w.exec(`create or replace function public.block_pointer_targets(from_node text, attribute_name text) returns text[] language sql stable as $$ select array['nothing'] $$`)
		}, false},
		{"block_pointer_targets given a setting", func(w *keptWorld) {
			w.pointer()
			w.asWorker(`update backlink_counts set count = count + 1 where target_id = $1`, w.ids.ask)
			w.exec(`alter function public.block_pointer_targets(text, text) set search_path = public`)
		}, false},
		{"backlink_mark_ask_blocks replaced by one that lets a misnamed part through", func(w *keptWorld) {
			misnamed := `insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
				values ($1::uuid, 'bz', 'ask/' || $2 || '#bz', 9, 'paragraph', 's', 'e', 1, now())`
			var pgErr *pgconn.PgError
			if _, err := w.pools[0].Exec(w.ctx, misnamed, w.ids.other, w.ids.ask); !errors.As(err, &pgErr) || pgErr.Code != "23514" {
				w.t.Fatalf("a part row whose node id names another ask was not refused by backlink_mark_ask_blocks: %v", err)
			}
			definition := w.functionDefinition("backlink_mark_ask_blocks()")
			lenient := strings.Replace(definition, "raise exception", "raise notice", 1)
			if lenient == definition {
				w.t.Fatalf("backlink_mark_ask_blocks raises no exception: %s", definition)
			}
			w.exec(lenient)
			w.write(misnamed, w.ids.other, w.ids.ask)
			w.settle()
			w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'cites-a-misnamed-part', 'ask_block', 'ask/' || $1 || '#bz', 'mentions')`, w.ids.ask)
		}, false},
		{"refs made unlogged", func(w *keptWorld) {
			w.exec(`alter table refs set unlogged`)
			w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'after-unlogged', 'ask', $1, 'mentions')`, w.ids.ask)
		}, true},
		{"backlink_marks made unlogged", func(w *keptWorld) {
			w.exec(`alter table backlink_marks set unlogged`)
			w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'after-unlogged', 'ask', $1, 'mentions')`, w.ids.ask)
		}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newKeptWorld(t)
			c.change(w)
			w.requireAsLive("after the change")
			w.requireControlDiffers(keptChecks{noStorageCheck: true, noMarkCheck: true}, "after the change")
			var storage string
			if err := w.pools[0].QueryRow(w.ctx, `select `+keptCountStorage).Scan(&storage); err != nil {
				t.Fatal(err)
			}
			if (storage == "") != c.empty {
				t.Fatalf("the storage identity after the change is %q; want it empty: %v", storage, c.empty)
			}
			w.asWorker(`delete from backlink_counts`)
			w.settle()
			var stored int
			if err := w.pools[0].QueryRow(w.ctx, `select count(*) from backlink_counts`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != 0 {
				t.Fatalf("the workers stored %d counts after the change: %s", stored, w.state())
			}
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

// A rewrite that is not MVCC-safe and changes no catalog row the other parts of the storage
// identity read (SET UNLOGGED here; SET LOGGED and SET ACCESS METHOD alike) commits between a
// unit's first statement and its count. The unit's snapshot reads the rewritten table empty, and
// names the file node the table had, so its identity is empty and it stores nothing; once refs is
// logged again, the next unit counts the table as it stands.
func TestARewriteAfterAUnitsSnapshotLeavesTheUnitNothingToStore(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	ask := w.ids.ask
	w.settle()
	w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'before-the-rewrite', 'ask', $1, 'mentions')`, ask)
	tx, err := w.workers[0].begin(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(w.ctx) }()
	if _, err := tx.Exec(w.ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	w.exec(`alter table refs set unlogged`)
	if err := w.workers[0].count(w.ctx, tx, []string{ask}); !errors.Is(err, errUnstored) {
		t.Fatalf("a count whose snapshot is older than the rewrite of refs answered %v, want %v", err, errUnstored)
	}
	_ = tx.Rollback(w.ctx)
	w.exec(`alter table refs set logged`)
	w.settle()
	w.requireAsLive("after the rewrite of refs")
	w.requireStored(ask, "after the rewrite of refs")
}

// A function the count calls is replaced between a unit's read of the storage identity and its
// count, and restored once the unit commits. The unit counted under the replaced body, and its
// stored count carries the identity it read before; the restored function has its old definition
// but another catalog row, so every read counts live. Its control hashes the definition alone: the
// identity is the old one again, and the read answers the replaced body's count.
func TestAFunctionReplacedAndRestoredAroundAUnitsCountLeavesItsCountUntrusted(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	w.pointer()
	w.settle()
	ask := w.ids.ask
	var restore string
	if err := w.pools[0].QueryRow(w.ctx, `select pg_get_functiondef('public.block_ref_listed(text[], text)'::regprocedure)`).Scan(&restore); err != nil {
		t.Fatal(err)
	}
	tx, err := w.workers[0].begin(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(w.ctx) }()
	storage, err := w.workers[0].trustedStorage(w.ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	w.exec(`create or replace function public.block_ref_listed(to_types text[], to_id text) returns boolean language sql stable as $$ select $1 is null $$`)
	statement, _ := backlinkCountSQL("ask", AskBacklinkExclusions, true)
	count, keys, deltas, err := keptAskParts(w.ctx, tx, statement, ask)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(w.ctx, `update backlink_counts set storage = $2, count = $3, keys = $4, deltas = $5, counted_at = now()
		where target_kind = 'ask' and target_id = $1`, ask, storage, count, keys, deltas); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(w.ctx); err != nil {
		t.Fatal(err)
	}
	w.exec(restore)
	live, err := BacklinkCounts(w.ctx, w.pools[0], model.Actor{}, "ask", []string{ask}, AskBacklinkExclusions)
	if err != nil {
		t.Fatal(err)
	}
	if int64(live[ask]) == count {
		t.Fatalf("the replaced body counts the ask %d, as the restored one does", count)
	}
	w.requireAsLive("after the function was replaced and restored around a unit's count")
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
// whatever shape of made_by graphstore's author rule reads (graphstore.AuthorKeySQL): a person at
// a browser or by her token's owner, a session the broker proved, an actor of another kind by its
// id, a workload by its own token or by a session its pod named, a record with no kind, a record
// with empty names beside its author, and the records that name nobody, a session recorded before
// the proven mark and an empty owner, whose links count for no reader. A link from an interaction
// counts for the credential that asked it alone, also for a reader who proves an author no source
// names; a reader whose author matches one node and whose credential matches another counts both.
// Its controls: the reader's keys built in Go from the actor's own fields rather than by
// graphstore's bound keys, which miss the author of some shape, and the first part stored alone.
func TestTheKeptCountsPartsServeEachReaderKey(t *testing.T) {
	t.Parallel()
	w := newKeptWorld(t)
	named := func(name string) *string { return &name }
	shapes := []struct {
		name, madeBy string
		reader       model.Actor
		counts       bool
	}{
		{"a person at a browser", `{"kind":"user","id":"Dana"}`, model.Actor{Kind: "user", ID: "dana"}, true},
		{"a person by her token's owner", `{"kind":"session","id":"ses-typed","owner":" ERIN "}`, model.Actor{Kind: "session", Owner: named("erin")}, true},
		{"a session the broker proved", `{"kind":"session","id":"kept-session","proven":true}`, model.Actor{Kind: "session", ID: "kept-session", Proven: true}, true},
		{"an actor of another kind, by its id", `{"kind":"system","id":"kept-convert"}`, model.Actor{Kind: "system", ID: "kept-convert"}, true},
		{"a workload by its own token", `{"kind":"","id":"","service":"kept-pod"}`, model.Actor{Service: named("kept-pod")}, true},
		{"a session its pod's body named, by the pod's workload", `{"kind":"session","id":"ses-named","service":"kept-workload"}`,
			model.Actor{Kind: "session", ID: "ses-other", Service: named("kept-workload")}, true},
		{"a record with no kind", `{"id":"kept-kindless"}`, model.Actor{ID: "kept-kindless"}, true},
		{"a person whose record names an empty owner and workload", `{"kind":"user","id":"fay","owner":"","service":""}`, model.Actor{Kind: "user", ID: "fay"}, true},
		{"a session recorded before the proven mark, with no owner and no workload", `{"kind":"session","id":"ses-legacy"}`,
			model.Actor{Kind: "session", ID: "ses-legacy", Proven: true}, false},
		{"a record naming an empty owner and nothing else", `{"kind":"session","owner":""}`, model.Actor{Kind: "session", Owner: named("")}, false},
	}
	owned := model.Actor{Kind: "session", ID: "kept-owned", Owner: named("alice")}
	run := model.Actor{Kind: "session", ID: "kept-run", Proven: true}
	nodes := []string{
		`('comment', 'by-owner', 'comment', 'author', 'live', '{}', now(), '{"kind":"session","id":"another","owner":" Alice "}', 0)`,
		`('interaction', 'asked-by-owned', 'interaction', 'author', 'live', '{}', now(), '{"kind":"session","id":"kept-owned","owner":"alice"}', 0)`,
		`('interaction', 'asked-by-run', 'interaction', 'author', 'live', '{}', now(), '{"kind":"session","id":"kept-run"}', 0)`,
	}
	links := []string{`('comment', 'by-owner', 'ask', $1, 'mentions')`, `('interaction', 'asked-by-owned', 'ask', $1, 'mentions')`,
		`('interaction', 'asked-by-run', 'ask', $1, 'mentions')`}
	keys := 3
	for i, shape := range shapes {
		id := store.QuoteLiteral("by-shape-" + strconv.Itoa(i))
		nodes = append(nodes, `('comment', `+id+`, 'comment', 'author', 'live', '{}', now(), `+store.QuoteLiteral(shape.madeBy)+`, 0)`)
		links = append(links, `('comment', `+id+`, 'ask', $1, 'mentions')`)
		w.readers = append(w.readers, shape.reader)
		if shape.counts {
			keys++
		}
	}
	w.readers = append(w.readers, owned, run)
	w.change(keptChecks{noPendingCheck: true, noMarkCheck: true}, func() {
		w.write(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values `+
			strings.Join(nodes, ", ")+`;
			insert into refs (from_kind, from_id, to_kind, to_id, kind) values `+strings.Join(links, ", "), w.ids.ask)
	})
	ask := []string{w.ids.ask}
	nobody := w.live(w.pools[0], model.Actor{}, ask)[w.ids.ask]
	for _, shape := range shapes {
		want := nobody
		if shape.counts {
			want++
		}
		if got := w.live(w.pools[0], shape.reader, ask)[w.ids.ask]; got != want {
			t.Errorf("with a link from a node whose author is %s, its author %+v counts %d, want %d", shape.name, shape.reader, got, want)
		}
	}
	if got := w.live(w.pools[0], run, ask)[w.ids.ask]; got != nobody+1 {
		t.Errorf("the credential that asked an interaction counts %d, want %d", got, nobody+1)
	}
	if got, author := w.live(w.pools[0], owned, ask)[w.ids.ask], w.live(w.pools[0], keptAlice, ask)[w.ids.ask]; author <= nobody || got != author+1 {
		t.Errorf("a reader whose author is alice and whose credential asked an interaction counts %d, with alice %d and nobody %d", got, author, nobody)
	}
	var stored []string
	if err := w.pools[0].QueryRow(w.ctx, `select keys from backlink_counts where target_id = $1`, w.ids.ask).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) != keys {
		t.Fatalf("the ask's parts hold the keys %v, want %d: one for each author whose link counts and each interaction's credential", stored, keys)
	}

	var missed []string
	for _, who := range w.readers {
		if !maps.Equal(w.keptGoKeyed(who, ask), w.live(w.pools[0], who, ask)) {
			missed = append(missed, who.Kind+"/"+who.ID)
		}
	}
	if len(missed) == 0 {
		t.Fatal("with the reader's keys built in Go from its own fields, every reader reads as the live statement: the case shows nothing graphstore's bound keys catch")
	}
	t.Logf("with the reader's keys built in Go from its own fields, these readers read another count than the live statement: %v", missed)
	w.asWorker(`update backlink_counts set keys = '{}', deltas = '{}' where target_id = $1`, w.ids.ask)
	w.requireControlDiffers(keptChecks{}, "with the first part stored alone")
}

// keptGoKeyed is the kept read of ids for who, on the first process, with the reader's keys built
// in Go from the actor's own fields, its kind and id for the author key and its four credential
// fields for the credential key, in place of graphstore's bound keys (keptReaderCount).
func (w *keptWorld) keptGoKeyed(who model.Actor, ids []string) map[string]int {
	w.t.Helper()
	statement, args, err := keptAskCountStatementWith(w.ctx, who, ids, keptChecks{})
	if err != nil {
		w.t.Fatalf("build the kept read: %v", err)
	}
	name := func(value *string) string {
		if value == nil {
			return `null::jsonb`
		}
		return `to_jsonb(` + store.QuoteLiteral(*value) + `::text)`
	}
	part := func(key string) string { return `coalesce(c.deltas[array_position(c.keys, ` + key + `)], 0)` }
	kind, id := store.QuoteLiteral(who.Kind)+`::text`, store.QuoteLiteral(who.ID)+`::text`
	author := `'a' || jsonb_build_object('kind', ` + kind + `, 'id', ` + id + `)::text`
	credential := `'c' || jsonb_build_object('kind', ` + kind + `, 'id', ` + id + `, 'owner', ` + name(who.Owner) + `, 'service', ` + name(who.Service) + `)::text`
	keyed := strings.Replace(statement, keptReaderCount("c"), `c.count + `+part(author)+` + `+part(credential), 1)
	if keyed == statement {
		w.t.Fatal("the kept read holds no reader count (keptReaderCount) to build in Go")
	}
	rows, err := w.pools[0].Query(w.ctx, keyed, args...)
	if err != nil {
		w.t.Fatalf("the kept read with the keys built in Go: %v", err)
	}
	defer rows.Close()
	counts := map[string]int{}
	if err := scanBacklinkCounts(rows, "ask", counts); err != nil {
		w.t.Fatalf("the kept read with the keys built in Go: %v", err)
	}
	return counts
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

// A read expands at most keptPendingReadLimit pending rows itself; past them, or beside a pending
// row of everything, it counts every ask live, even one none of the rows reaches. Each ask's stored
// count stands 100 too high with no mark, which the read without the pending check answers; with
// the limit's own number of rows, none reaching an ask, the read answers those stored counts.
func TestAReadCountsLivePastThePendingRowsItExpands(t *testing.T) {
	t.Parallel()
	unreached := func(n int) string {
		return `select 'graph_node', 'comment:no-such-node-' || g from generate_series(1, ` + strconv.Itoa(n) + `) g`
	}
	for _, c := range []struct {
		name, rows string
		live       bool
	}{
		{"one past the limit, reaching no ask", unreached(keptPendingReadLimit + 1), true},
		{"everything", `values ('everything', '')`, true},
		{"the limit, reaching no ask", unreached(keptPendingReadLimit), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newKeptWorld(t)
			w.exec(`insert into backlink_pending (kind, key) ` + c.rows)
			w.asWorker(`update backlink_counts set count = count + 100`)
			if !c.live {
				w.requireControlDiffers(keptChecks{}, "with "+c.name+" pending")
				return
			}
			w.requireAsLive("with " + c.name + " pending")
			w.requireControlDiffers(keptChecks{noPendingCheck: true}, "with "+c.name+" pending")
		})
	}
}

// Every relation the count reads carries the four marking triggers in mode A, and every function
// it calls is one the storage identity hashes by its definition. Both are read from Postgres's
// dependencies of a view of the statement itself and, since pg_depend records nothing a function's
// body reads, of a view of each called function's body with its parameters bound to nulls of their
// types, and so on for each function those call: an arm over another relation, or a function body
// that reads one, fails here until that relation is marked. A called function in a language other
// than SQL, whose body no view can hold, fails here too.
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
	relations, called := keptViewReads(t, tx, "kept_count_reads", view)
	// called grows as each body names the functions it calls, so a range over it would miss those.
	for i := 0; i < len(called); i++ {
		read, calls := keptViewReads(t, tx, "kept_count_reads_"+strconv.Itoa(i), keptFunctionBody(t, tx, called[i]))
		relations = append(relations, read...)
		for _, call := range calls {
			if !slices.Contains(called, call) {
				called = append(called, call)
			}
		}
	}
	slices.Sort(relations)
	if relations = slices.Compact(relations); !slices.Equal(relations, keptCountedRelations) {
		t.Fatalf("the count reads %v, and the kept count marks %v", relations, keptCountedRelations)
	}
	if slices.Sort(called); !slices.Equal(called, keptCountCalled) {
		t.Fatalf("the count calls %v, and the storage identity hashes %v", called, keptCountCalled)
	}
	rows, err := tx.Query(ctx, `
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

// keptViewReads is the relations, and the functions outside pg_catalog, that Postgres records a
// temporary view named name of body as depending on.
func keptViewReads(t *testing.T, tx pgx.Tx, name, body string) (relations, functions []string) {
	t.Helper()
	ctx := t.Context()
	if _, err := tx.Exec(ctx, `create temporary view `+name+` as `+body); err != nil {
		t.Fatalf("make a view of %s: %v", body, err)
	}
	rows, err := tx.Query(ctx, `
		select distinct d.refobjid::regclass::text from pg_depend d join pg_rewrite r on r.oid = d.objid
		where r.ev_class = to_regclass($1) and d.classid = 'pg_rewrite'::regclass
			and d.refclassid = 'pg_class'::regclass and d.refobjid <> r.ev_class`, name)
	if err != nil {
		t.Fatal(err)
	}
	if relations, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	rows, err = tx.Query(ctx, `
		select distinct replace(d.refobjid::regprocedure::text, ',', ', ') from pg_depend d join pg_rewrite r on r.oid = d.objid
		join pg_proc p on p.oid = d.refobjid
		where r.ev_class = to_regclass($1) and d.refclassid = 'pg_proc'::regclass
			and p.pronamespace <> 'pg_catalog'::regnamespace`, name)
	if err != nil {
		t.Fatal(err)
	}
	if functions, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	return relations, functions
}

// keptFunctionBody is the body of the SQL function signature names as one statement a view can
// hold, each of its parameters, by number or by name, bound to a null of its type.
func keptFunctionBody(t *testing.T, tx pgx.Tx, signature string) string {
	t.Helper()
	var body, language string
	var names, types []string
	if err := tx.QueryRow(t.Context(), `
		select p.prosrc, l.lanname, coalesce(p.proargnames, '{}'),
			array(select format_type(a.type, null) from unnest(p.proargtypes::oid[]) with ordinality a (type, n) order by a.n)
		from pg_proc p join pg_language l on l.oid = p.prolang where p.oid = to_regprocedure($1)`, signature).Scan(&body, &language, &names, &types); err != nil {
		t.Fatalf("read the function %s: %v", signature, err)
	}
	if language != "sql" {
		t.Fatalf("the count calls %s, a function in %s, and no view can hold its body to show what it reads", signature, language)
	}
	for n := len(types); n >= 1; n-- {
		body = strings.ReplaceAll(body, "$"+strconv.Itoa(n), "null::"+types[n-1])
	}
	for i, name := range names {
		if name != "" && i < len(types) {
			body = regexp.MustCompile(`(^|[^.\w])`+regexp.QuoteMeta(name)+`\b`).ReplaceAllString(body, "${1}null::"+types[i])
		}
	}
	return strings.TrimSuffix(strings.TrimSpace(body), ";")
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

func TestTheFillRecountsAnAskAfterCanonicalLoginChanges(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const ask = "00000000-0000-4000-8000-000000000001"
	w := &keptWorld{
		t: t, ctx: t.Context(), database: database,
		pools: [2]*store.Pool{database.Pool, database.Pool},
		ids:   keptIDs{ask: ask},
	}
	// The earlier definition did not trim non-breaking spaces around the source's author.
	w.exec(`create or replace function public.user_threads_login(p_author_id text) returns text
		language sql immutable as $$ select lower(btrim(p_author_id, E' \t\n\x0b\f\r')) $$`)
	var oldManifest string
	if err := database.Pool.QueryRow(w.ctx, keptCountManifestSQL).Scan(&oldManifest); err != nil {
		t.Fatal(err)
	}
	w.workers = [2]*KeptCounts{
		{Pool: database.Pool, manifest: oldManifest},
		{Pool: database.Pool, manifest: oldManifest},
	}
	w.replica(`
		insert into asks (id, issue_key, author, question)
			values ($1::uuid, 'KEPT-1', '{"kind":"user","id":"alice"}', 'Which way?');
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('comment', 'private-citer', 'comment', 'author', 'live', '{}', now(), $2::jsonb, 0);
		insert into refs (from_kind, from_id, to_kind, to_id, kind)
			values ('comment', 'private-citer', 'ask', $1, 'mentions')`,
		ask, "{\"kind\":\"user\",\"id\":\"\u00a0alice\u00a0\"}")
	w.settle()
	w.requireStored(ask, "under the old normalization")
	read := func(checks keptChecks) int {
		return w.kept(database.Pool, keptAlice, []string{ask}, checks)[ask]
	}
	if got := read(keptChecks{}); got != 0 {
		t.Fatalf("the old stored count for Alice was %d, want 0", got)
	}
	migration, err := store.MigrationText(20261217170928)
	if err != nil {
		t.Fatal(err)
	}
	w.exec(migration)
	if got := read(keptChecks{}); got != 1 {
		t.Fatalf("after the login migration and before the fill, Alice's live count = %d, want 1", got)
	}
	if got := read(keptChecks{noStorageCheck: true}); got != 0 {
		t.Fatalf("without the storage identity check, Alice's stale count = %d, want 0", got)
	}
	for _, worker := range w.workers {
		worker.manifest = ""
	}
	// Run the next scheduled scans now. No write marked the ask when the function changed.
	w.settle()
	w.requireStored(ask, "after filling counts under the new normalization")
	if got := read(keptChecks{}); got != 1 {
		t.Fatalf("after the fill, Alice's stored count = %d, want 1", got)
	}
}

// The marking triggers of graph_nodes and graph_tuples fire only for the rows their WHEN filters
// let through (migrations 20261221015408 and 20261221015409). Each column of graph_nodes the count
// reads changed alone - a node's visibility, its author and each field of it, a block's state, and
// an attribute node's attributes and state - and a graph_tuples row of each kind the arms read -
// mentions to the ask and to a part of it, a kind no attribute names, and an attribute_of to a
// supertag - written, moved to another target and back, to a kind the count leaves out and back,
// and deleted, one at a time: each leaves a mark or a pending row, and a read without that check
// answers a stale count. (A node's kind and id are TestAWriteMarksTheAskWhereverItChangesItsCount's
// cases, and a pointer kind whose attribute lists the ask's type is the case "a document version's
// pointer tuple added, changed and removed".) A change of a column or a kind the count does not
// read leaves neither, and the stored parts stay in use. Each control narrows one filter by one
// column or one kind, has the workers fill under it, and makes the change it misses: every read
// then answers a stale count.
func TestTheGraphTriggersMarkEachColumnAndKindTheCountReads(t *testing.T) {
	t.Parallel()
	pending := keptChecks{noPendingCheck: true}
	cases := []struct {
		name string
		run  func(w *keptWorld)
	}{
		{"each column of graph_nodes the count reads, changed alone", func(w *keptWorld) {
			w.pointer()
			pod := "kept-pod"
			w.readers = append(w.readers, model.Actor{Kind: "session", ID: "kept-s", Proven: true}, model.Actor{Kind: "user", ID: "carol"},
				model.Actor{Service: &pod})
			p := w.ids.private
			node := func(kind, id, set string) func() {
				return func() { w.write(`update graph_nodes set `+set+` where kind = $1 and id = $2`, kind, id) }
			}
			w.change(pending, node("comment", p, `visibility = 'project'`))
			w.change(pending, node("comment", p, `visibility = 'author'`))
			for _, author := range []string{
				`{"kind":"user","id":"bob"}`, `{"kind":"session","id":"kept-s","proven":true}`, `{"kind":"session","id":"kept-s"}`,
				`{"kind":"session","id":"kept-s","owner":"Carol"}`, `{"kind":"session","id":"kept-s","service":"kept-pod"}`,
			} {
				w.change(pending, node("comment", p, `made_by = `+store.QuoteLiteral(author)))
			}
			w.change(pending, node("block", "KEPT/doc#b2", `state = 'gone'`))
			w.change(pending, node("block", "KEPT/doc#b2", `state = 'live'`))
			w.change(pending, node("attribute", "kept-owner", `attributes = '{"name": "owner", "targets": ["nothing"]}'`))
			w.change(pending, node("attribute", "kept-owner", `state = 'gone'`))
			w.change(pending, node("attribute", "kept-owner", `state = 'live'`))
		}},
		{"a mentions tuple to the ask", func(w *keptWorld) {
			w.carried("t1", "paragraph", "mentions", "ask", w.ids.ask)
			w.tupleWritten("t1", "mentions", "ask", w.ids.ask, w.ids.other)
		}},
		{"a mentions tuple to a part of the ask", func(w *keptWorld) {
			part := "ask/" + w.ids.ask + "#p1"
			w.carried("t1", "paragraph", "mentions", "ask_block", part)
			w.tupleWritten("t1", "mentions", "ask_block", part, "ask/"+w.ids.other+"#p1")
		}},
		{"a tuple of a kind no attribute names", func(w *keptWorld) {
			w.carried("t1", "paragraph", "cites", "ask", w.ids.ask)
			w.tupleWritten("t1", "cites", "ask", w.ids.ask, w.ids.other)
		}},
		{"an attribute_of tuple to a supertag", func(w *keptWorld) {
			w.pointer()
			w.replica(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				values ('attribute', 'kept-narrow', 'attribute', 'project', 'live', '{"name": "owner", "targets": ["nothing"]}', now(), '{}', 0)`)
			w.settle()
			w.change(pending, func() {
				w.write(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
					values ('attribute', 'kept-narrow', 'attribute_of', 'supertag', 'pointer-tag', now(), '{}', 0, true)`)
			})
			w.change(pending, func() { w.write(`update graph_tuples set to_id = 'other-tag' where from_id = 'kept-narrow'`) })
			w.change(pending, func() { w.write(`update graph_tuples set to_id = 'pointer-tag' where from_id = 'kept-narrow'`) })
			w.change(pending, func() { w.write(`delete from graph_tuples where from_id = 'kept-narrow'`) })
		}},
		{"a column or a kind the count does not read", func(w *keptWorld) {
			p := w.ids.private
			for _, set := range []string{
				`supertag = 'note'`, `made_at = made_at - interval '1 day'`, `source_event = source_event + 1`, `project_key = 'KEPT'`,
				`parties = array['alice']`, `attributes = '{"title": "kept"}'`,
			} {
				w.unchanged("the citing comment's "+set, func() { w.write(`update graph_nodes set `+set+` where kind = 'comment' and id = $1`, p) })
			}
			// A block's state from live to proposed leaves it present, which is all the count reads of it.
			for _, set := range []string{`supertag = 'heading'`, `attributes = '{"level": 2}'`, `made_by = '{"kind":"user","id":"bob"}'`, `state = 'proposed'`} {
				w.unchanged("the pointing block's "+set, func() { w.write(`update graph_nodes set ` + set + ` where kind = 'block' and id = 'KEPT/doc#b2'`) })
			}
			w.unchanged("a person's node written", func() {
				w.write(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
					values ('person', 'kept-person', 'person', 'project', 'live', '{}', now(), '{}', 0)`)
			})
			w.unchanged("a person's node gone and given an author", func() {
				w.write(`update graph_nodes set state = 'gone', made_by = '{"kind":"user","id":"bob"}' where kind = 'person' and id = 'kept-person'`)
			})
			w.unchanged("a person's node deleted", func() { w.write(`delete from graph_nodes where kind = 'person' and id = 'kept-person'`) })
			for _, set := range []string{`at = at - interval '1 day'`, `who = '{"kind":"user","id":"bob"}'`, `source_event = source_event + 1`, `legacy_source_seq = 7`} {
				w.unchanged("the block's tuple's "+set, func() {
					w.write(`update graph_tuples set `+set+` where from_id = 'KEPT/doc#b2' and to_id = $1`, w.ids.ask)
				})
			}
			w.unchanged("a tuple to an issue written", func() {
				w.write(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
					values ('block', 'KEPT/doc#b2', 'mentions', 'issue', 'KEPT-1', now(), '{}', 0, true)`)
			})
			w.unchanged("a tuple to an issue moved", func() { w.write(`update graph_tuples set to_id = 'KEPT-2' where to_kind = 'issue'`) })
			w.unchanged("a tuple to an issue deleted", func() { w.write(`delete from graph_tuples where to_kind = 'issue'`) })
			w.requireAsLive("after the changes the count does not read")
		}},
		{"the control: graph_nodes' filter narrowed by made_by", func(w *keptWorld) {
			w.narrowTrigger("graph_nodes", "backlink_mark_graph_nodes_update", func(definition string) string {
				return strings.Replace(definition, "(old.made_by IS DISTINCT FROM new.made_by)", "false", 1)
			})
			w.settle()
			w.requireStored(w.ids.ask, "after the workers filled under the narrowed filter")
			w.write(`update graph_nodes set made_by = '{"kind":"user","id":"bob"}' where kind = 'comment' and id = $1`, w.ids.private)
			w.requireControlDiffers(keptChecks{}, "after an author change the narrowed filter misses")
		}},
		{"the control: graph_tuples' filter narrowed by mentions", func(w *keptWorld) {
			w.narrowTrigger("graph_tuples", "backlink_mark_graph_tuples_insert", func(definition string) string {
				narrowed := strings.Replace(definition, " WHEN (", " WHEN (new.kind <> 'mentions' AND (", 1)
				return strings.Replace(narrowed, ") EXECUTE FUNCTION", ")) EXECUTE FUNCTION", 1)
			})
			w.settle()
			w.requireStored(w.ids.ask, "after the workers filled under the narrowed filter")
			w.write(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				values ('block', 'KEPT/doc#b2', 'mentions', 'ask', $1, now(), '{}', 0, false)`, w.ids.ask)
			w.requireControlDiffers(keptChecks{}, "after a mentions tuple the narrowed filter misses")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.run(newKeptWorld(t))
		})
	}
}

// A write marks the ask wherever it changes the ask's count, and a read before the workers expand
// it answers as the live statement: a mark of the ask stands, or the pending rows reach the ask as
// the read expands them itself in its own snapshot (requireReached). A refs and a graph_tuples row
// of a kind the count reads (mentions, cites) mark the ask when written and when deleted, and one
// of a kind it leaves out (AskBacklinkExclusions, and a block's in_document for a tuple) marks
// nothing and leaves the stored parts in use. A refs, a graph_tuples and a comment_block_refs row
// whose kind an update moves into a kind the count leaves out and back changes the count each way,
// and each update marks the ask: from its old image, then from its new one. A citing node whose
// kind or id changes while its refs, its tuples or its block_refs still name its old key leaves a
// pending row that reaches the ask through that old key; so does a cited block removed from its
// comment, a pointing block gone, an author-only node's author changed and an artifact's ref_key
// changed, each expanded in the snapshot after the change. Each control leaves out the mark check,
// or the pending check for a change only a pending row reaches.
func TestAWriteMarksTheAskWhereverItChangesItsCount(t *testing.T) {
	t.Parallel()
	marks := keptChecks{noMarkCheck: true}
	pending := keptChecks{noPendingCheck: true}
	counted := []string{"mentions", "cites"}
	cases := []struct {
		name string
		run  func(w *keptWorld)
	}{
		{"a refs and a graph_tuples row of each kind, written and deleted", func(w *keptWorld) {
			a := w.ids.ask
			tupleKinds := slices.Concat(counted, AskBacklinkExclusions, []string{TupleInDocument})
			for _, kind := range tupleKinds {
				w.carried("k-"+kind, "paragraph", kind, "ask", a)
			}
			type row struct{ name, insert, remove, kind string }
			var rows []row
			for _, kind := range slices.Concat(counted, AskBacklinkExclusions) {
				rows = append(rows, row{"a refs row of kind " + kind,
					keptSQL(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'by-kind-' || $1, 'ask', $2, $1)`, kind, a),
					keptSQL(`delete from refs where from_id = 'by-kind-' || $1`, kind), kind})
			}
			for _, kind := range tupleKinds {
				rows = append(rows, row{"a graph_tuples row of kind " + kind,
					keptSQL(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
						values ('block', 'KEPT/doc#k-' || $1, $1, 'ask', $2, now(), '{}', 0, true)`, kind, a),
					keptSQL(`delete from graph_tuples where from_id = 'KEPT/doc#k-' || $1`, kind), kind})
			}
			for _, r := range rows {
				for _, write := range []struct{ name, statement string }{{r.name + " written", r.insert}, {r.name + " deleted", r.remove}} {
					if slices.Contains(counted, r.kind) {
						w.change(marks, func() {
							w.write(write.statement)
							w.requireReached(a, "after "+write.name)
						})
						continue
					}
					before := w.liveOfEach(a)
					w.unchanged(write.name, func() { w.write(write.statement) })
					if after := w.liveOfEach(a); !slices.Equal(before, after) {
						t.Fatalf("%s changes the ask's live count from %v to %v", write.name, before, after)
					}
				}
			}
		}},
		{"a row's kind updated into a kind the count leaves out and back", func(w *keptWorld) {
			a, c := w.ids.ask, w.ids.comment
			w.carried("k-moved", "paragraph", "mentions", "ask", a)
			w.write(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('message', 'kind-moved', 'ask', $1, 'cites');
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
					values ('block', 'KEPT/doc#k-moved', 'mentions', 'ask', $1, now(), '{}', 0, true);
				insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
					values ($2::uuid, 'b1', 'comment/' || $2 || '#b1', 'ask', $1, 'cites')`, a, c)
			w.settle()
			for _, moved := range []struct{ table, where, kind, out string }{
				{"refs", `from_id = 'kind-moved'`, "cites", "replies_to"},
				{"graph_tuples", `from_id = 'KEPT/doc#k-moved'`, "mentions", "part_of"},
				{"comment_block_refs", `comment_id = ` + store.QuoteLiteral(c) + `::uuid and kind <> 'mentions'`, "cites", "replies_to"},
			} {
				for _, kind := range []string{moved.out, moved.kind} {
					w.change(marks, func() {
						w.write(`update ` + moved.table + ` set kind = ` + store.QuoteLiteral(kind) + ` where ` + moved.where)
						w.requireReached(a, "after the kind of the "+moved.table+" row set to "+kind)
					})
				}
			}
		}},
		{"a citing node's kind or id changed under links that name its old key", func(w *keptWorld) {
			p := w.ids.private
			w.replica(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				values ('block', 'KEPT/doc#b1', 'paragraph', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0)`)
			w.settle()
			// block_refs' foreign key to a block's node holds an ordinary write of the node's key
			// back, and a replica one passes it.
			type key struct{ kind, id string }
			for _, move := range []struct{ from, to key }{
				{key{"comment", p}, key{"comment", p + "-moved"}},
				{key{"comment", p}, key{"message", p}},
				{key{"block", "KEPT/doc#b2"}, key{"block", "KEPT/doc#b2-moved"}},
				{key{"block", "KEPT/doc#b2"}, key{"page", "KEPT/doc#b2"}},
				{key{"block", "KEPT/doc#b1"}, key{"block", "KEPT/doc#b1-moved"}},
			} {
				for _, step := range [][2]key{{move.from, move.to}, {move.to, move.from}} {
					w.change(pending, func() {
						w.replica(`update graph_nodes set kind = $3, id = $4 where kind = $1 and id = $2`, step[0].kind, step[0].id, step[1].kind, step[1].id)
						w.requireReached(w.ids.ask, "after the node "+step[0].kind+":"+step[0].id+" became "+step[1].kind+":"+step[1].id)
					})
				}
			}
		}},
		{"a change found only through other rows, expanded in the snapshot after it", func(w *keptWorld) {
			private := "00000000-0000-4000-8000-0000000000a1"
			w.replica(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('artifact', $1, 'ask', $2, 'cites');
				insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
					values ('artifact', 'KEPT/private', 'doc', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0);
				insert into artifacts (id, slug, name, kind, created_by, ref_key, project_key)
					values ($1::uuid, 'private', 'Private', 'doc', '{}', 'KEPT/private', 'KEPT')`, private, w.ids.ask)
			w.settle()
			for _, found := range []struct{ name, statement string }{
				{"a cited block removed from its comment", keptSQL(`update comment_blocks set position = null, removed_at = now() where comment_id = $1::uuid`, w.ids.comment)},
				{"a pointing block gone", `update graph_nodes set state = 'gone' where kind = 'block' and id = 'KEPT/doc#b2'`},
				{"an author-only node's author changed", keptSQL(`update graph_nodes set made_by = '{"kind":"user","id":"bob"}' where kind = 'comment' and id = $1`, w.ids.private)},
				{"an artifact's ref_key changed by a new slug", keptSQL(`update artifacts set slug = 'moved' where id = $1::uuid`, private)},
			} {
				w.change(pending, func() {
					w.write(found.statement)
					w.requireReached(w.ids.ask, "after "+found.name)
				})
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.run(newKeptWorld(t))
		})
	}
}
