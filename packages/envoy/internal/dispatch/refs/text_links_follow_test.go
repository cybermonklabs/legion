package refs

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestTextLinksFollow(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	comment, direct := w.texts[4], w.texts[7]

	t.Run("a link counts again after the first follow of its transaction", func(t *testing.T) {
		tx := w.begin(t)
		w.exec(t, tx, `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'issue', 'LNK-1')`, comment.ID)
		w.exec(t, tx, `set constraints all immediate`)
		w.exec(t, tx, `set constraints all deferred`)
		w.exec(t, tx, `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) values ($1, 'b1', '', 'issue', 'LNK-1')`, comment.ID)
		w.commit(t, tx)
		w.requireEqual(t, "after a link that stood for the whole text got a block")
	})

	for name, first := range map[string][]string{
		"a link after a savepoint whose link was rolled back":            nil,
		"a link after a savepoint whose link was followed in the middle": {`set constraints all immediate`, `set constraints all deferred`},
	} {
		t.Run(name, func(t *testing.T) {
			tx := w.begin(t)
			savepoint, err := tx.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			w.exec(t, savepoint, `insert into refs (from_kind, from_id, to_kind, to_id) values ('message', $1, 'issue', 'LNK-1')`, direct.ID)
			for _, statement := range first {
				w.exec(t, savepoint, statement)
			}
			if err := savepoint.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			w.exec(t, tx, `insert into refs (from_kind, from_id, to_kind, to_id) values ('message', $1, 'issue', 'LNK-2')`, direct.ID)
			w.commit(t, tx)
			w.requireEqual(t, "after a commit that kept the second link alone")
			w.save(t, `delete from refs where from_id = $1`, direct.ID)
		})
	}

	t.Run("a message and a comment with one id", func(t *testing.T) {
		w.save(t, `insert into messages (id, issue_key, author, body) values ($1, 'LNK-1', '{"kind":"user","id":"alice"}', 'cites')`, comment.ID)
		w.save(t, `insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id) values ($1, 'b1', '', 'issue', 'LNK-1')`, comment.ID)
		w.requireEqual(t, "with the same link in a comment and in a message of one id")
		w.save(t, `delete from message_block_refs where message_id = $1`, comment.ID)
		w.requireEqual(t, "after the message lost its link")
		if left := w.lines(t, `select from_kind from text_links where from_id = $1`, comment.ID); !slices.Equal(left, []string{"comment"}) {
			t.Errorf("text_links holds the link of %q, want that of the comment", left)
		}
	})

	t.Run("a row that moves to another text", func(t *testing.T) {
		w.save(t, `update refs set from_kind = 'message', from_id = $2 where from_kind = 'comment' and from_id = $1`, comment.ID, direct.ID)
		w.requireEqual(t, "after a mention moved from a comment to a message")
		w.save(t, `delete from refs where from_id = $1`, direct.ID)
	})

	t.Run("a row that moves out of a text or into one that the commit already follows", func(t *testing.T) {
		for _, source := range textLinkSources {
			var texts []string
			for _, text := range w.texts {
				if text.Kind == source.kind {
					texts = append(texts, text.ID)
				}
			}
			from, to := texts[0], texts[1]
			for _, table := range []struct{ name, item, more, values, is string }{
				{"refs", "from_id", "from_kind", "'" + source.kind + "'", "from_kind = '" + source.kind + "' and from_id"},
				{source.links, source.item, "block_id, from_node" + map[bool]string{true: ", created_version"}[source.kind == "artifact"], "'b1', ''" + map[bool]string{true: ", 1"}[source.kind == "artifact"], source.item},
			} {
				for _, followed := range []string{from, to} {
					for index, text := range []string{from, to} {
						w.save(t, `insert into `+table.name+` (`+table.item+`, to_kind, to_id, `+table.more+`) select $1, 'issue', 'MOV-' || n || '-' || $2::int, `+table.values+` from generate_series(1, 2) n`, text, index)
					}
					tx := w.begin(t)
					w.exec(t, tx, `update `+table.name+` set created_at = '2026-10-02Z' where `+table.is+` = $1 and to_id like 'MOV-1-%'`, followed)
					w.exec(t, tx, `update `+table.name+` set `+table.item+` = $2 where `+table.is+` = $1 and to_id like 'MOV-2-%'`, from, to)
					w.commit(t, tx)
					w.requireEqual(t, fmt.Sprintf("after a row of %s moved from one %s to another, and the commit had followed the new one: %t", table.name, source.kind, followed == to))
					w.save(t, `delete from `+table.name+` where to_id like 'MOV-%'`)
				}
			}
		}
	})

	t.Run("each column of a row is followed", func(t *testing.T) {
		for _, row := range w.followedRows() {
			for _, change := range row.changes {
				w.plant(t, row)
				w.save(t, `update `+row.table+` set `+change+` where `+row.item+` = $1`, row.id)
				w.requireEqual(t, "after an update of "+row.name+" that set "+change)
			}
		}
	})

	t.Run("a write of the keys alone follows nothing", func(t *testing.T) {
		w.spoil(t, `update text_links set created_at = '2020-01-01Z' where from_kind = 'comment' and from_id = $1`, comment.ID)
		w.save(t, `update comment_block_refs set project_key = 'LNK', from_node = 'x' where comment_id = $1`, comment.ID)
		w.requireDiffers(t, "after a write of the key and of the node's name", "comment "+comment.ID+" differs created_at")
		w.save(t, `update comment_block_refs set created_at = created_at where comment_id = $1`, comment.ID)
		w.requireEqual(t, "after a write of a column that text_links has")
	})

	t.Run("a follow that fails refuses no save", func(t *testing.T) {
		w.save(t, `alter table text_links add constraint no_secret check (to_id <> 'secret words')`)
		w.save(t, `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) values ($1, 'b2', '', 'artifact', 'secret words')`, comment.ID)
		if open, want := w.open(t), []string{"comment " + comment.ID + " failed 23514 no_secret"}; !slices.Equal(open, want) {
			t.Errorf("after the save table_copy_open holds %q, want %q", open, want)
		}
		w.save(t, `alter table text_links drop constraint no_secret`)
		w.mustRun(t)
		w.requireEqual(t, "after the job copied the text again")
	})

	t.Run("a mention out of something that is no text", func(t *testing.T) {
		w.save(t, `insert into refs (from_kind, from_id, to_kind, to_id) values ('issue', 'ACME-2', 'issue', 'LNK-1'), ('comment', 'no-uuid', 'issue', 'LNK-1')`)
		if counts := w.requireEqual(t, "with two rows of an unknown text"); counts["unknown_text"] != 2 {
			t.Errorf("the comparison counted %d rows of an unknown text, want 2", counts["unknown_text"])
		}
	})

	t.Run("a text whose name ends another name", func(t *testing.T) {
		ask := w.texts[2].ID
		w.save(t, `insert into refs (from_kind, from_id, to_kind, to_id) select kind, $1, 'issue', 'LNK-1' from (values (1, 'task'), (2, 'ask')) text (n, kind) order by n`, ask)
		w.requireEqual(t, "after a commit that changed a task and a question of one id")
		w.save(t, `delete from refs where from_id = $1`, ask)
	})

	t.Run("a document that is removed", func(t *testing.T) {
		document := w.texts[0].ID
		w.save(t, `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version) values ($1, 'b1', '', 'issue', 'LNK-1', 1) on conflict do nothing`, document)
		w.save(t, `insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'page', 'an attribute') on conflict do nothing`, document)
		w.requireEqual(t, "before the document is removed")
		tx := w.begin(t)
		if err := ForgetDocument(t.Context(), tx, document); err != nil {
			t.Fatal(err)
		}
		w.exec(t, tx, `delete from artifacts where id = $1`, document)
		w.commit(t, tx)
		w.requireEqual(t, "after the document is removed")
		if left := w.lines(t, `select block_id || ' ' || to_id from text_links where from_kind = 'artifact' and from_id = $1`, document); len(left) > 0 {
			t.Errorf("text_links holds the links %q of a document that is removed", left)
		}
	})

	t.Run("a follow that waits too long refuses the save", func(t *testing.T) {
		holds, waits := w.begin(t), w.begin(t)
		w.exec(t, holds, `select from text_links where from_kind = 'comment' and from_id = $1 for update`, comment.ID)
		w.exec(t, waits, `set local lock_timeout = '50ms'`)
		w.exec(t, waits, `update comment_block_refs set created_at = '2026-11-01Z' where comment_id = $1`, comment.ID)
		if err := waits.Commit(t.Context()); !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			t.Errorf("the save ended with %v, want %s", err, pgerrcode.LockNotAvailable)
		}
		if err := holds.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		if open := w.open(t); len(open) > 0 {
			t.Errorf("after the refused save table_copy_open holds %q", open)
		}
		w.requireEqual(t, "after a save that was refused")
	})

	t.Run("a session that replays a dump", func(t *testing.T) {
		for _, row := range []struct{ table, item, id, insert string }{
			{"refs", "from_id", w.texts[1].ID, `insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'page', 'replayed')`},
			{"block_refs", "artifact_id", w.texts[1].ID, `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version) values ($1, 'b7', '', 'page', 'replayed', 1)`},
			{"ask_block_refs", "ask_id", w.texts[2].ID, `insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id) values ($1, 'b7', '', 'page', 'replayed')`},
			{"comment_block_refs", "comment_id", w.texts[4].ID, `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) values ($1, 'b7', '', 'page', 'replayed')`},
			{"message_block_refs", "message_id", w.texts[7].ID, `insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id) values ($1, 'b7', '', 'page', 'replayed')`},
		} {
			for _, write := range []string{
				row.insert,
				`update ` + row.table + ` set created_at = '2026-10-02Z' where ` + row.item + ` = $1 and to_id = 'replayed'`,
				`delete from ` + row.table + ` where ` + row.item + ` = $1 and to_id = 'replayed'`,
			} {
				tx := w.begin(t)
				w.exec(t, tx, `set local session_replication_role = replica`)
				w.exec(t, tx, write, row.id)
				w.commit(t, tx)
				w.requireEqual(t, "with session_replication_role = replica, after "+write)
			}
		}
	})
}

// A save of a document can change hundreds of thousands of links, and each call that waits for the commit
// makes the save longer.
func TestACommitFollowsEachTextInOneCall(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	document, comment := w.texts[0], w.texts[4]
	var follow string
	if err := w.database.Pool.QueryRow(t.Context(), `select pg_get_functiondef('public.text_links_follow_row()'::regprocedure)`).Scan(&follow); err != nil {
		t.Fatal(err)
	}
	counted := strings.Replace(follow, "\nbegin\n", "\nbegin\n  perform nextval('public.follow_calls');\n", 1)
	if counted == follow {
		t.Fatalf("text_links_follow_row has no line for the count:\n%s", follow)
	}
	w.save(t, `create sequence follow_calls`)
	w.save(t, counted)
	calls := func(when string, want int, save func()) {
		t.Helper()
		var before, after int
		read := func(at *int) {
			if err := w.database.Pool.QueryRow(t.Context(), `select case when is_called then last_value else 0 end from follow_calls`).Scan(at); err != nil {
				t.Fatal(err)
			}
		}
		read(&before)
		save()
		read(&after)
		if after-before != want {
			t.Errorf("%s: %d calls waited for the commit, want %d", when, after-before, want)
		}
		w.requireEqual(t, when)
	}
	calls("a save that adds 50 links by block and 50 for the whole text", 1, func() {
		tx := w.begin(t)
		w.exec(t, tx, `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version) select $1, 'b' || n, '', 'issue', 'MANY-' || n, 1 from generate_series(1, 50) n`, document.ID)
		w.exec(t, tx, `insert into refs (from_kind, from_id, to_kind, to_id) select 'artifact', $1, 'issue', 'MANY-' || n from generate_series(1, 50) n`, document.ID)
		w.commit(t, tx)
	})
	calls("a save that stamps and deletes them", 1, func() {
		tx := w.begin(t)
		w.exec(t, tx, `update block_refs set source_seq = 7 where artifact_id = $1`, document.ID)
		w.exec(t, tx, `delete from block_refs where artifact_id = $1 and to_id like 'MANY-%'`, document.ID)
		w.exec(t, tx, `delete from refs where from_id = $1 and to_id like 'MANY-%'`, document.ID)
		w.commit(t, tx)
	})
	calls("a save of two texts", 2, func() {
		w.save(t, `insert into refs (from_kind, from_id, to_kind, to_id) select kind, id, 'issue', 'MANY-' || n from generate_series(1, 50) n, (values ('artifact', $1), ('comment', $2)) text (kind, id)`, document.ID, comment.ID)
	})
}

type followedRow struct {
	name, table, item, id string
	changes               []string
}

func (w *linkWorld) followedRows() []followedRow {
	link := []string{"block_id = 'b9'", "kind = 'needs'", "to_id = 'LNK-2'", "to_kind = 'page'"}
	own := []string{"created_at = '2026-10-01Z'", "source_seq = 5"}
	document, node := w.texts[0].ID, w.refKeys[w.texts[0].ID]
	return []followedRow{
		{"refs", "refs", "from_id", document, slices.Concat(own, link[2:])},
		{"block_refs with a node", "block_refs", "artifact_id", document, append([]string{"created_version = 9", "node_kind = null", "node_address = '" + node + "#b2'"}, link...)},
		{"block_refs without a node", "block_refs", "artifact_id", document, slices.Concat(own, link, []string{"created_version = 9", "node_kind = 'block'"})},
		{"ask_block_refs", "ask_block_refs", "ask_id", w.texts[2].ID, slices.Concat(own, link)},
		{"comment_block_refs", "comment_block_refs", "comment_id", w.texts[4].ID, slices.Concat(own, link)},
		{"message_block_refs", "message_block_refs", "message_id", w.texts[7].ID, slices.Concat(own, link)},
	}
}

func (w *linkWorld) plant(t *testing.T, row followedRow) {
	t.Helper()
	w.save(t, `delete from refs where from_id = $1`, row.id)
	if row.table == "refs" {
		w.save(t, `delete from block_refs where artifact_id = $1`, row.id)
		w.save(t, `insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', 'LNK-1')`, row.id)
		return
	}
	w.save(t, `delete from `+row.table+` where `+row.item+` = $1`, row.id)
	if row.table != "block_refs" {
		w.save(t, `insert into `+row.table+` (`+row.item+`, block_id, from_node, to_kind, to_id) values ($1, 'b1', '', 'issue', 'LNK-1')`, row.id)
		return
	}
	for block, at := range map[string]string{"#b1": "2026-09-09Z", "#b2": "2026-09-10Z"} {
		w.save(t, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('block', $1, 'mentions', 'issue', 'LNK-1', $2::text::timestamptz, '{"kind":"user","id":"alice"}', 3) on conflict do nothing`, w.refKeys[row.id]+block, at)
	}
	kind := "'block'"
	if row.name == "block_refs without a node" {
		kind = "null"
	}
	w.save(t, `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version, node_kind, node_address)
		values ($1, 'b1', '', 'issue', 'LNK-1', 1, `+kind+`, $2)`, row.id, w.refKeys[row.id]+"#b1")
}

// Every save takes the lock of its owner, as the server's do, and some fire the triggers before the
// end of their transaction.
func TestTextLinksFollowRandomSaves(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	random := rand.New(rand.NewPCG(10504, 1))
	for save := range 500 {
		if err := w.writeRandomly(t.Context(), random); err != nil {
			t.Fatalf("save %d: %v", save, err)
		}
		if save%100 == 99 {
			if counts := w.requireEqual(t, "after random saves"); counts["links"] == 0 {
				t.Errorf("after %d saves no link stood", save+1)
			}
		}
		if t.Failed() {
			return
		}
	}
}

// The writers of the index, each in a transaction of its own as the server runs them.
func TestTextLinksFollowTheWritersOfTheIndex(t *testing.T) {
	t.Parallel()
	seed := seedHeldShaped(t)
	w := linkWorldOn(t, seed.database)
	ctx := context.Background()
	w.requireEqual(t, "after version 1 with an answered question that shaped a requirement")
	commit := func(what string, write func(pgx.Tx) error) {
		t.Helper()
		tx := w.begin(t)
		if err := write(tx); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		w.commit(t, tx)
		w.requireEqual(t, "after "+what)
	}
	markdown := "See [[REC-9]], dispatch://BLKREC-1 and dispatch://BLKREC-1/artifact/spec-md#b-r1."
	commit("the references of version 1 and their stamp", func(tx pgx.Tx) error {
		replacement, err := PlanReplace(ctx, tx, "artifact", seed.spec.artifact, text.Refs(text.ExtractAt(markdown, text.Origins{})), nil)
		if err != nil {
			return err
		}
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error { replacement.Queue(b); return nil }); err != nil {
			return err
		}
		var event int64
		if err := tx.QueryRow(ctx, `select max(id) from events`).Scan(&event); err != nil {
			return err
		}
		return Stamp(ctx, tx, "artifact", seed.spec.artifact, event)
	})
	retyped := renderTypedVersion(t, ":::requirement{#r1}\nThe requirement, which cites dispatch://BLKREC-1.\n:::\n\n"+
		":::decision{#a1 shaped=\"dispatch://"+seed.spec.issue+"/artifact/spec-md#b-r1\"}\nThe transport.\n:::\n")
	record := seed.spec.writeVersion(t, 2, retyped.markdown, heldSeedWriter)
	indexWhole(t, seed.database, seed.spec, 2, retyped, record)
	w.requireEqual(t, "after version 2, which moved the link of the question to the node of a decision")
	late := renderTypedVersion(t, "Cites dispatch://BLKREC-1 and dispatch://BLKPRIV-1.\n")
	record = seed.spec.writeVersion(t, 3, late.markdown, heldSeedWriter)
	commit("version 3, which was published before its index", func(tx pgx.Tx) error {
		publication := graphstore.LatestEvent
		found, err := ReadBlockIndex(ctx, tx, seed.spec.artifact)
		if err != nil {
			return err
		}
		planned, err := PlanBlocks(ctx, tx, versions.HeadForm, found, BlockIndexMarkingRule, record.at, VersionBlocks{
			ArtifactID: seed.spec.artifact, Record: IndexedVersion{RefKey: seed.spec.refKey, Writer: record.writer}, Number: 3, At: record.at,
			Markdown: late.markdown, Blocks: late.blocks, Located: late.located, PublicationSeq: &publication,
		})
		if err != nil {
			return err
		}
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error { planned.Queue(b); return nil }); err != nil {
			return err
		}
		if err := Stamp(ctx, tx, "artifact", seed.spec.artifact, record.event); err != nil {
			return err
		}
		return graphstore.Caused(ctx, tx, planned.Stated(), record.event)
	})
	for _, kind := range []ItemKind{ItemComment, ItemMessage} {
		id := map[ItemKind]string{ItemComment: "55555555-0000-4000-8000-000000000001", ItemMessage: "55555555-0000-4000-8000-000000000002"}[kind]
		commit("a new "+string(kind), func(tx pgx.Tx) error {
			insertItemWithID(t, tx, kind, id, seed.spec.issue)
			indexItemAsAWriteDoes(t, tx, kind, id, markdown, text.Origins{}, record.at)
			return Stamp(ctx, tx, string(kind), id, record.event)
		})
		commit("an edit of that "+string(kind), func(tx pgx.Tx) error {
			indexItemAsAWriteDoes(t, tx, kind, id, "Only dispatch://BLKREC-1.", text.Origins{}, record.at)
			return nil
		})
	}
	commit("the question's parts and its answer", func(tx pgx.Tx) error {
		ask := insertAsk(t, tx, seed.spec.issue, "Cites dispatch://BLKREC-1?", model.AskOption{Label: "Yes, as dispatch://BLKREC-1/artifact/spec-md says"})
		indexAskPartsAt(t, tx, ask, 0)
		writeAskAnswer(t, tx, &ask, "bob", nil, "No, see dispatch://BLKPRIV-1.")
		indexAskPartsAt(t, tx, ask, 1)
		return nil
	})
	commit("the deletion of the document's blocks and references", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from block_refs where artifact_id = $1`, seed.spec.artifact); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `delete from refs where from_kind = 'artifact' and from_id = $1`, seed.spec.artifact)
		return err
	})
}
