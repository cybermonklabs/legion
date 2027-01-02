package refs

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows of before the triggers meet a batch that read a text and then waits, and a delete of that
// text's links that starts in between. Another transaction holds the first row that the batch writes,
// so the batch has read all of the text when it waits.
//
// Control: a fill that does not take the lock of the text's owner lets the delete commit first, and
// then writes the links that are gone. Control: a trigger that leaves out source_seq misses the stamp.
func TestTheFillAndTheSavesOfItsTextsLeaveNoDifference(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	comment := w.texts[4]
	w.withoutTriggers(t, func() {
		random := rand.New(rand.NewPCG(10504, 2))
		for range 300 {
			if err := w.writeRandomly(t.Context(), random); err != nil {
				t.Fatalf("write a link from before the triggers: %v", err)
			}
		}
		w.save(t, `delete from comment_block_refs where comment_id = $1`, comment.ID)
		w.save(t, `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id)
			select $1, 'b' || n, '', 'issue', 'LNK-' || n from generate_series(1, 5) n`, comment.ID)
		w.save(t, `insert into block_refs (artifact_id, block_id, from_node, kind, to_kind, to_id, created_version) values ($1, 'b1', '', 'needs', 'issue', 'LNK-9', 1)`, w.texts[0].ID)
	})
	if copied := w.lines(t, `select from_id::text from text_links`); len(copied) > 0 {
		t.Fatalf("before the fill text_links holds links of %q", copied)
	}

	blocker := w.begin(t)
	w.exec(t, blocker, writesAsACopy)
	w.exec(t, blocker, `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at) values ('comment', $1, 'b1', 'mentions', 'issue', 'LNK-1', now())`, comment.ID)
	filled := make(chan error, 1)
	go func() { filled <- w.steps.Run(t.Context()) }()
	w.waitBlocked(t, "the batch to wait for the row that another transaction holds", 1)
	deleted := make(chan error, 1)
	go func() {
		deleted <- func() error {
			tx, err := w.database.Pool.Begin(t.Context())
			if err != nil {
				return err
			}
			defer tx.Rollback(context.Background())
			if err := w.hold(t.Context(), tx, comment); err != nil {
				return err
			}
			if _, err := tx.Exec(t.Context(), `delete from comment_block_refs where comment_id = $1`, comment.ID); err != nil {
				return err
			}
			return tx.Commit(t.Context())
		}()
	}()
	w.waitBlockedOr(t, "the delete to wait for the batch, or to commit", 2, deleted)
	if err := blocker.Rollback(t.Context()); err != nil {
		t.Fatalf("let the batch go on: %v", err)
	}
	if err := testwait.Receive(t, "the delete", deleted); err != nil {
		t.Errorf("delete the links beside the batch: %v", err)
	}
	if err := testwait.Receive(t, "the fill", filled); err != nil {
		t.Errorf("fill text_links: %v", err)
	}
	w.mustRun(t)
	w.requireEqual(t, "after the fill and the delete")
	w.save(t, `update refs set source_seq = 5 where source_seq is null`)
	w.save(t, `update block_refs set source_seq = 5 where source_seq is null`)
	w.requireEqual(t, "after a stamp")
}

func TestTheFillGoesOnBesideRandomSavesAndTheSweepOfOrphans(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	const orphans = `insert into refs (from_kind, from_id, to_kind, to_id)
		select kind, gen_random_uuid()::text, 'issue', 'LNK-1' from generate_series(1, $1::int), unnest(array['comment', 'message']) kind`
	w.withoutTriggers(t, func() {
		random := rand.New(rand.NewPCG(10504, 3))
		for range 300 {
			if err := w.writeRandomly(t.Context(), random); err != nil {
				t.Fatalf("write a link from before the triggers: %v", err)
			}
		}
		w.save(t, orphans, 20)
	})
	var race raceOfWrites
	saved := make(chan error, 1)
	stop := make(chan struct{})
	go func() {
		random := rand.New(rand.NewPCG(10504, 4))
		for {
			select {
			case <-stop:
				saved <- nil
				return
			default:
			}
			if err := race.goesOn(w.writeRandomly(t.Context(), random)); err != nil {
				saved <- err
				return
			}
			if random.IntN(3) == 0 {
				_, err := w.database.Pool.Exec(t.Context(), orphans, 2)
				if err == nil {
					_, err = sweepOrphans(t.Context(), w.database.Pool)
				}
				if err := race.goesOn(err); err != nil {
					saved <- err
					return
				}
			}
		}
	}()
	for range 3 {
		w.links = NewTextLinks(slog.New(slog.DiscardHandler))
		w.beginFill(t)
		if err := againAfterDeadlocks(func() error { return w.steps.Run(t.Context()) }); err != nil {
			t.Fatalf("fill text_links beside the saves: %v", err)
		}
	}
	close(stop)
	if err := testwait.Receive(t, "the saves beside the fill", saved); err != nil {
		t.Errorf("save beside the fill: %v", err)
	}
	race.requireFewDeadlocks(t, "the saves and the sweeps")
	w.mustRun(t)
	if counts := w.requireEqual(t, "after three fills beside saves"); counts["links"] == 0 {
		t.Errorf("no link stood at the end")
	}
}

func TestTheFillLeavesATextToAnotherRoundWhereItCannotHoldIt(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	document, direct := w.texts[1], w.texts[7]
	w.withoutTriggers(t, func() {
		w.save(t, `insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id) values ($1, 'b1', '', 'issue', 'LNK-1')`, direct.ID)
		w.save(t, `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version) values ($1, 'gone', '', 'issue', 'LNK-1', 1)`, document.ID)
	})
	job := w.newJob()
	for range 2 {
		if _, err := job.Step(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	w.save(t, `insert into issues (key, project_key, number, title, created_by, rank) values ('LNK-0', 'LNK', 7, 'Earlier', '{"kind":"user","id":"alice"}', 'V')`)
	w.save(t, `update artifacts set issue_key = 'LNK-0' where id = $1`, document.ID)
	holder := w.begin(t)
	w.exec(t, holder, `delete from message_block_refs where message_id = $1`, direct.ID)
	for more := true; more; {
		var err error
		if more, err = job.Step(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"artifact " + document.ID + " to_build moved", "message " + direct.ID + " to_build locked"}
	if open := w.open(t); !slices.Equal(open, want) {
		t.Errorf("after the fill table_copy_open holds %q, want %q", open, want)
	}
	w.mustRun(t)
	if open := w.open(t); !slices.Equal(open, want[1:]) {
		t.Errorf("while the message is held table_copy_open holds %q, want %q", open, want[1:])
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.mustRun(t)
	w.requireEqual(t, "after both texts were copied again")
}

// A writer that holds neither a direct message nor one of its links, as no writer of the server is, has written a
// row of text_links that the job writes too, and its commit waits. The job then gives the message back, so that an
// edit of it goes on.
//
// Control: a job with no limit on its wait holds the message until the other writer ends.
func TestTheJobGivesAMessageBackThatAnotherWriterHoldsUp(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		prepare func(t *testing.T, w *linkWorld, id string)
	}{
		{"the fill", func(*testing.T, *linkWorld, string) {}},
		{"another try of an open text", func(t *testing.T, w *linkWorld, id string) {
			w.save(t, `update table_copies set copied_at = now(), compare_started_at = now(), place = jsonb_build_object('compare_ended_at', now()) where copy = $1`, TextLinksCopy)
			w.save(t, `insert into table_copy_open (copy, kind, id, why, detail) values ($1, 'message', $2, 'to_build', 'locked')`, TextLinksCopy, id)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			w := newLinkWorld(t)
			direct := w.texts[7]
			w.withoutTriggers(t, func() {
				w.save(t, `insert into refs (from_kind, from_id, to_kind, to_id) values ('message', $1, 'issue', 'LNK-1')`, direct.ID)
			})
			test.prepare(t, w, direct.ID)
			other := w.begin(t)
			w.exec(t, other, `insert into refs (from_kind, from_id, to_kind, to_id) values ('message', $1, 'issue', 'LNK-2')`, direct.ID)
			w.exec(t, other, `set constraints all immediate`)
			ended := make(chan error, 1)
			go func() { ended <- w.steps.Run(t.Context()) }()
			if err := testwait.Receive(t, "the job beside the other writer", ended); err != nil {
				t.Fatalf("the job beside the other writer: %v", err)
			}
			if open, want := w.open(t), []string{"message " + direct.ID + " to_build locked"}; !slices.Equal(open, want) {
				t.Errorf("beside the other writer table_copy_open holds %q, want %q", open, want)
			}
			w.commit(t, other)
			w.mustRun(t)
			w.requireEqual(t, "behind the other writer")
		})
	}
}

// A direct message has no owner whose lock orders its index and the fill. Its link stands for the whole
// text when a batch copies it, and then an index gives that link a block.
//
// Control: a fill that holds only the links that stand lets the index commit first, and then
// text_links has the link of the whole text beside that of the block.
func TestAnIndexOfADirectMessageWaitsForTheFillThatCopiesIt(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	direct := w.texts[7]
	w.withoutTriggers(t, func() {
		w.save(t, `insert into refs (from_kind, from_id, to_kind, to_id) values ('message', $1, 'issue', 'LNK-1')`, direct.ID)
	})
	batch := w.begin(t)
	if _, texts, _, err := w.links.Fill(t.Context(), batch, []byte(`{"walk": "texts", "kind": "message"}`)); err != nil || texts != 1 {
		t.Fatalf("the batch copied %d texts (%v), want the one message", texts, err)
	}
	indexed := make(chan error, 1)
	go func() {
		_, err := w.database.Pool.Exec(t.Context(), `insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id) values ($1, 'b1', '', 'issue', 'LNK-1')`, direct.ID)
		indexed <- err
	}()
	w.waitBlockedOr(t, "the index to wait for the batch, or to commit", 1, indexed)
	w.commit(t, batch)
	if err := testwait.Receive(t, "the index", indexed); err != nil {
		t.Fatalf("index the message beside the batch: %v", err)
	}
	w.requireEqual(t, "after the message got a block")
	if links := w.lines(t, `select block_id from text_links`); !slices.Equal(links, []string{"b1"}) {
		t.Errorf("text_links holds the link in the blocks %q, want b1 alone", links)
	}
}

func TestTheFillQueuesADocumentWhoseLinkNamesAGoneBlock(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	w.withoutTriggers(t, func() {
		for _, document := range w.texts[:2] {
			w.save(t, `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version) values ($1, $2, '', 'issue', 'LNK-1', 1)`,
				document.ID, map[string]string{w.texts[0].ID: "gone", w.texts[1].ID: "b1"}[document.ID])
		}
	})
	w.save(t, `delete from refs_forms_owed`)
	w.mustRun(t)
	if owed := w.lines(t, `select id::text from refs_forms_owed`); !slices.Equal(owed, []string{w.texts[0].ID}) {
		t.Errorf("the fill queued %q, want the document %s, whose link names a gone block", owed, w.texts[0].ID)
	}
	if counts := w.requireEqual(t, "after the fill"); counts["block_gone"] != 1 || counts["links"] != 2 {
		t.Errorf("the comparison counted %v, want 2 links and 1 gone block", counts)
	}
}

// The step holds the lock of the document, so a save waits for it. A table that the step cannot read stands for
// links that take too long to look through.
//
// Control: without the limit the step waits until the other transaction ends.
func TestTheFillLooksForGoneBlocksOnlyForAWhile(t *testing.T) {
	t.Parallel()
	w := newLinkWorld(t)
	document := w.texts[0]
	w.withoutTriggers(t, func() {
		w.save(t, `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version) values ($1, 'b1', '', 'issue', 'LNK-1', 1)`, document.ID)
	})
	w.save(t, `delete from refs_forms_owed`)
	holder := w.begin(t)
	w.exec(t, holder, `lock table document_blocks in access exclusive mode`)
	stepped := make(chan error, 1)
	go func() {
		_, err := w.newJob().Step(t.Context())
		stepped <- err
	}()
	if err := testwait.Receive(t, "a step that does not wait for the other transaction", stepped); err != nil {
		t.Fatal(err)
	}
	if owed := w.lines(t, `select id::text from refs_forms_owed`); !slices.Equal(owed, []string{document.ID}) {
		t.Errorf("the step queued %q, want the document %s", owed, document.ID)
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	w.mustRun(t)
	w.requireEqual(t, "after the fill")
}

func (w *linkWorld) waitBlocked(t *testing.T, what string, count int) {
	t.Helper()
	w.waitBlockedOr(t, what, count, nil)
}

func (w *linkWorld) waitBlockedOr(t *testing.T, what string, count int, ended chan error) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		if len(ended) > 0 {
			return true
		}
		var blocked int
		if err := w.database.Pool.QueryRow(t.Context(), `
			select count(*) from pg_stat_activity where datname = current_database() and cardinality(pg_blocking_pids(pid)) > 0`).Scan(&blocked); err != nil {
			t.Fatalf("read who waits: %v", err)
		}
		return blocked >= count
	})
}
