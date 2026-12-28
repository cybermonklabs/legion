package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestALargeOwnersRepairFinishesInBatches holds an owner repair to copying at most 100 windows a
// call (meaning_vectors_repair_owner_batch, migration 20261222230001): a comment of 3,100 windows,
// moved with its issue from LABL into MVTO, whose partition has a graph, is repaired in steps of
// RepairMeaningVectorOwners, each copying at most 100 windows under the repair's statement bound (a
// step past it fails with PostgreSQL's statement timeout). The repair's first call deletes LABL's
// copies of the comment, though the repair stays queued for the batches that copy the comment into
// MVTO; then MVTO holds all 3,100 copies and LABL none. The control calls the function with no
// limit: its first call copies all 3,100 windows in one statement, which a graph large enough
// takes past the bound on every pass.
func TestALargeOwnersRepairFinishesInBatches(t *testing.T) {
	t.Parallel()
	const (
		comment = "56565656-5656-4565-8565-565656565656"
		windows = 3100
	)
	for _, control := range []bool{false, true} {
		name := "batched"
		if control {
			name = "control: no batch limit"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openProjectMoveTestStore(t)
			ctx := context.Background()
			exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
			exec("seed the destination", `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@d.example')`)
			exec("seed the comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`, comment)
			exec("embed the comment's windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
				select 'comment_block', 'comment/' || $1 || '#b' || g, 'text', 'h' || g, 'h' || g,
				       (select array_agg(case when d = 1 + g % 1000 then 0.8 when d = 1001 + g / 1000 then 0.6 else 0 end order by d)
				          from generate_series(1, 1536) d)::vector, 'model', now()
				  from generate_series(1, $2::int) g`, comment, windows)
			if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil {
				t.Fatal(err)
			}
			copies := func(project string) int {
				t.Helper()
				var n int
				if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = $1 and kind = 'comment_block' and owner_id = $2`,
					project, comment).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			if n := copies("LABL"); n != windows {
				t.Fatalf("before the move LABL holds %d of the comment's %d copies", n, windows)
			}
			var graphs int
			if err := db.Pool.QueryRow(ctx, `select count(*) from pg_index i
				where i.indexrelid in (to_regclass('public.' || $1), to_regclass('public.' || $2))
				  and i.indisvalid and i.indisready and i.indislive`,
				MeaningGraphName("meaning_vectors_p_labl", "comment"), MeaningGraphName("meaning_vectors_p_mvto", "comment")).Scan(&graphs); err != nil || graphs != 2 {
				t.Fatalf("LABL and MVTO have %d valid comment graphs (error %v), want 2", graphs, err)
			}
			exec("clear the fixture's repairs", `delete from meaning_vectors_owner_repairs`)
			exec("move the comment's issue to MVTO", `update issues set project_key = 'MVTO', number = 1000 where key = 'LABL-1'`)
			if queued := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`); queued == 0 {
				t.Fatal("the move queued no repair")
			}
			if control {
				exec("repair the comment once, with no limit", `select public.meaning_vectors_repair_owner_batch('comment_block', 'comment/' || $1, null)`, comment)
				if n := copies("MVTO"); n != windows {
					t.Errorf("control: one call without the limit copied %d windows into MVTO, want all %d at once", n, windows)
				}
				return
			}
			queued := func() int { return repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`) }
			steps := 0
			sweptWhileQueued := 0
			var slowest time.Duration
			for queued() > 0 {
				steps++
				if steps > 2*windows/100 {
					t.Fatalf("after %d steps %d repairs are still queued and MVTO holds %d copies", steps, queued(), copies("MVTO"))
				}
				before := copies("MVTO")
				started := time.Now()
				if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 1); err != nil {
					t.Fatalf("repair step %d: %v", steps, err)
				}
				took := time.Since(started)
				slowest = max(slowest, took)
				if added := copies("MVTO") - before; added > 100 {
					t.Errorf("repair step %d copied %d windows, want at most 100", steps, added)
				}
				if left, copied := copies("LABL"), copies("MVTO"); copied > 0 && left > 0 {
					t.Errorf("after repair step %d MVTO holds %d copies and LABL still %d of the comment's copies, want none in LABL once copying began", steps, copied, left)
				} else if left == 0 && queued() > 0 {
					sweptWhileQueued++
				}
			}
			if sweptWhileQueued == 0 {
				t.Error("no step left the repair queued after it deleted LABL's copies, so this reads nothing of the batches")
			}
			t.Logf("the repair took %d steps, the slowest %s", steps, slowest)
			if m, l := copies("MVTO"), copies("LABL"); m != windows || l != 0 {
				t.Errorf("after the repair MVTO holds %d copies and LABL %d, want %d and 0", m, l, windows)
			}
			if steps < windows/100 {
				t.Errorf("the repair took %d steps, want at least %d of at most 100 windows", steps, windows/100)
			}
			if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`); n != 0 {
				t.Errorf("after the repair %d repairs are still queued", n)
			}
		})
	}
}

// TestARepairThatKeepsFailingHoldsNoRepairBehindIt holds the repair worker to skipping a repair
// whose own work fails with an error other than 55P03, as it skips a busy one: comment A's repair is
// queued first and fails on every call (a trigger refuses A's copy, P0001), comment B's behind it
// succeeds. One pass repairs B, keeps A queued, and logs A's failure; once A was queued more than
// 10 minutes ago, its failure is logged as a warning. The control drops the trigger: the next pass
// repairs A too.
func TestARepairThatKeepsFailingHoldsNoRepairBehindIt(t *testing.T) {
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
	const (
		failing = "65656565-6565-4656-8656-656565656565"
		behind  = "66666666-6666-4666-8666-666666666666"
	)
	for _, comment := range []string{failing, behind} {
		exec("seed the comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`, comment)
	}
	exec("take away the windows the comments' triggers owed", `delete from embeddings where kind = 'comment_block'`)
	for _, comment := range []string{failing, behind} {
		exec("embed the comment", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
			values ('comment_block', 'comment/' || $1 || '#b1', 'text', 'h', 'h', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'model', now())`, comment)
	}
	exec("make the copies owed again", `delete from meaning_vectors where owner_id in ($1, $2)`, failing, behind)
	exec("forget the fixture's repairs", `delete from meaning_vectors_owner_repairs`)
	exec("refuse A's copy on every call", `create function refuse_meaning_vector_copy() returns trigger language plpgsql as $$
		begin
		  if new.owner_id = '`+failing+`' then raise exception 'the copy of A is refused'; end if;
		  return new;
		end $$;
		create trigger refuse_meaning_vector_copy before insert on meaning_vectors for each row execute function refuse_meaning_vector_copy()`)
	exec("queue A's repair, then B's", `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('comment_block', 'comment/' || $1), ('comment_block', 'comment/' || $2)`, failing, behind)
	queued := func(comment string) bool { return commentRepairQueued(t, db, comment) }
	copied := func(comment string) bool {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where owner_id = $1`, comment).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n != 0
	}
	logs := captureLogs(t)
	if _, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch); err != nil {
		t.Errorf("the pass with A's repair failing answered %v; want B repaired past it", err)
	}
	if queued(behind) || !copied(behind) {
		t.Errorf("after the pass B's repair is queued %t and B copied %t; want B repaired past A's failure", queued(behind), copied(behind))
	}
	if !queued(failing) || copied(failing) {
		t.Errorf("after the pass A's repair is queued %t and A copied %t; want A still queued", queued(failing), copied(failing))
	}
	logged := logs.String()
	if !strings.Contains(logged, meaningVectorRepairFailedLine) || !strings.Contains(logged, "comment/"+failing) || strings.Contains(logged, meaningVectorRepairFailingLine) {
		t.Errorf("the pass logged %q; want A's failure logged, not yet as overdue", logged)
	}
	exec("queue A's repair 11 minutes ago", `update meaning_vectors_owner_repairs set queued_at = queued_at - interval '11 minutes' where owner_id = 'comment/' || $1`, failing)
	if _, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch); err != nil {
		t.Fatal(err)
	}
	if logged := logs.String(); !strings.Contains(logged, meaningVectorRepairFailingLine) || !strings.Contains(logged, "level=WARN") {
		t.Errorf("after A failed again, queued 11 minutes ago, the pass logged %q; want the overdue warning", logged)
	}
	exec("stop refusing A's copy", `drop trigger refuse_meaning_vector_copy on meaning_vectors; drop function refuse_meaning_vector_copy()`)
	if _, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch); err != nil {
		t.Fatal(err)
	}
	if queued(failing) || !copied(failing) {
		t.Fatalf("control: once A's copy was no longer refused, A's repair is queued %t and A copied %t; want it repaired", queued(failing), copied(failing))
	}
}

// TestARepairEndedByItsStatementBoundGoesBehindTheOthers holds a repair that a statement's bound ends
// to going behind the repairs queued after it: the attempt leaves its pass too little time for
// another repair, so one that kept its place would be the only one of every pass. A's repair is
// slow, and B's stands behind it. In one case A's copy sleeps far past the bound. In the other the
// check of the copy does, after an observation and a copy that each end within their own bounds, so
// that all three take more than two bounds of the pass. B is repaired before A's third attempt, while
// A stays queued with the times of its queueing and of its first observation, from which its failure
// is warned of as overdue. Control: once nothing sleeps, a pass repairs A.
func TestARepairEndedByItsStatementBoundGoesBehindTheOthers(t *testing.T) {
	t.Parallel()
	const (
		slow      = "6c6c6c6c-6c6c-46c6-86c6-6c6c6c6c6c6c"
		behind    = "6d6d6d6d-6d6d-46d6-86d6-6d6d6d6d6d6d"
		statement = 500 * time.Millisecond
	)
	for _, row := range []struct {
		name                     string
		observation, copy, check time.Duration
	}{
		{name: "its copy", copy: time.Minute},
		{name: "its check, after an observation and a copy within their bounds", observation: 200 * time.Millisecond, copy: 400 * time.Millisecond, check: time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := openProjectMoveTestStore(t)
			ctx := context.Background()
			exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
			copies := commentsOwedToMVTO(t, db, []string{slow, behind}, []int{1, 1})
			exec("let A's repair be slow", `create sequence public.slow_copy_attempts;
				create table public.slow_repair (observation double precision, copy double precision, checked double precision);
				insert into public.slow_repair values (0, 0, 0);
				create function sleep_in_observation() returns trigger language plpgsql as $$
				begin
				  perform pg_sleep((select observation from public.slow_repair));
				  return null;
				end $$;
				create trigger sleep_in_observation before update of seen_at on meaning_vectors_owner_repairs
				  for each statement execute function sleep_in_observation();
				create function sleep_in_meaning_vector_copy() returns trigger language plpgsql as $$
				begin
				  if new.owner_id = '`+slow+`' then
				    perform nextval('public.slow_copy_attempts');
				    perform pg_sleep((select copy from public.slow_repair));
				  end if;
				  return new;
				end $$;
				create trigger sleep_in_meaning_vector_copy before insert on meaning_vectors
				  for each row execute function sleep_in_meaning_vector_copy();
				alter function public.meaning_vectors_owner_copied(text, text) rename to meaning_vectors_owner_copied_at_once;
				create function public.meaning_vectors_owner_copied(p_kind text, p_owner text) returns boolean language plpgsql as $$
				begin
				  if p_owner = 'comment/`+slow+`' then
				    perform pg_sleep((select checked from public.slow_repair));
				  end if;
				  return public.meaning_vectors_owner_copied_at_once(p_kind, p_owner);
				end $$`)
			for _, comment := range []string{slow, behind} {
				exec("queue the comment's repair", `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('comment_block', 'comment/' || $1)`, comment)
			}
			exec("observe A's repair, then B's", `update meaning_vectors_owner_repairs
				set seen_at = clock_timestamp() - case when owner_id = 'comment/' || $1 then interval '2 seconds' else interval '1 second' end`, slow)
			exec("slow A's repair", `update public.slow_repair set observation = $1, copy = $2, checked = $3`,
				row.observation.Seconds(), row.copy.Seconds(), row.check.Seconds())
			times := func() (queuedAt, seenAt time.Time) {
				t.Helper()
				if err := db.Pool.QueryRow(ctx, `select queued_at, seen_at from meaning_vectors_owner_repairs where owner_id = 'comment/' || $1`, slow).Scan(&queuedAt, &seenAt); err != nil {
					t.Fatalf("read when A's repair was queued and observed: %v", err)
				}
				return queuedAt, seenAt
			}
			queuedAt, seenAt := times()
			attempts := func() int {
				return repairCount(t, db, `select case when is_called then last_value else 0 end from public.slow_copy_attempts`)
			}
			var ended error
			for passes := 0; commentRepairQueued(t, db, behind); passes++ {
				if tried := attempts(); tried >= 3 {
					t.Fatalf("A's repair was tried %d times while B's, queued behind it, still waits, the last pass's error %v", tried, ended)
				}
				if passes == 20 {
					t.Fatalf("after %d passes B's repair still waits, the last pass's error %v", passes, ended)
				}
				_, ended = repairMeaningVectorOwnersWithin(ctx, db.Pool, MeaningVectorOwnerRepairBatch, statement)
			}
			if attempts() == 0 || copies("MVTO", behind) != 1 {
				t.Fatalf("A's repair was tried %d times and MVTO holds %d of B's copies, want A tried first and B repaired", attempts(), copies("MVTO", behind))
			}
			if queued, seen := times(); !queued.Equal(queuedAt) || !seen.Equal(seenAt) || copies("MVTO", slow) != 0 {
				t.Errorf("after its attempts A's repair is queued since %s and observed since %s, want %s and %s, and no copy", queued, seen, queuedAt, seenAt)
			}
			exec("let A's repair go on", `update public.slow_repair set observation = 0, copy = 0, checked = 0`)
			if _, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch); err != nil {
				t.Fatal(err)
			}
			if commentRepairQueued(t, db, slow) || copies("MVTO", slow) != 1 {
				t.Errorf("control: once A's repair no longer sleeps A is queued %t with %d copies, want it repaired", commentRepairQueued(t, db, slow), copies("MVTO", slow))
			}
		})
	}
}

func commentsOwedToMVTO(t *testing.T, db *Store, comments []string, windows []int) (copies func(project, comment string) int) {
	t.Helper()
	ctx := context.Background()
	exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
	exec("seed the destination", `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@d.example')`)
	for i, comment := range comments {
		exec("seed the comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`, comment)
		exec("embed the comment's windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
			select 'comment_block', 'comment/' || $1 || '#b' || g, 'text', 'h' || g, 'h' || g,
			       (select array_agg(case when d = 1 + g % 1000 then 0.8 when d = 1001 + g / 1000 then 0.6 else 0 end order by d)
			          from generate_series(1, 1536) d)::vector, 'model', now()
			  from generate_series(1, $2::int) g`, comment, windows[i])
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	exec("move the comments' issue to MVTO", `update issues set project_key = 'MVTO', number = 1000 where key = 'LABL-1'`)
	exec("forget the move's repairs", `delete from meaning_vectors_owner_repairs`)
	return func(project, comment string) int {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = $1 and kind = 'comment_block' and owner_id = $2`,
			project, comment).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
}

// TestTheReleaseBeforesRepairCallStillCopiesALargeOwnerWhole holds meaning_vectors_repair_owner to
// copying every window of an owner in one call: the release before this one (its maintenance worker
// at 31c43bc4) calls it and then deletes the queue row, whatever was copied, during a rolling deploy
// or after a rollback that keeps this schema. A comment of 250 windows moved from LABL into MVTO,
// repaired in that pattern, is in MVTO whole and in LABL not at all. The control repairs it in the
// same pattern through this release's batched call (meaning_vectors_repair_owner_batch with 100):
// MVTO then holds 100 of the 250, and with the queue row gone no repair copies the rest.
func TestTheReleaseBeforesRepairCallStillCopiesALargeOwnerWhole(t *testing.T) {
	t.Parallel()
	const (
		comment = "67676767-6767-4676-8676-676767676767"
		windows = 250
	)
	for _, call := range []string{
		`select public.meaning_vectors_repair_owner($1, $2)`,
		`select public.meaning_vectors_repair_owner_batch($1, $2, 100)`,
	} {
		control := strings.Contains(call, "_batch")
		name := "the release before's call"
		if control {
			name = "control: this release's batched call"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openProjectMoveTestStore(t)
			ctx := context.Background()
			copies := commentsOwedToMVTO(t, db, []string{comment}, []int{windows})
			execFixture(t, ctx, db, "queue the comment's repair", `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('comment_block', 'comment/' || $1)`, comment)
			var id int64
			var kind, owner string
			if err := db.Pool.QueryRow(ctx, `select id, kind, owner_id from meaning_vectors_owner_repairs`).Scan(&id, &kind, &owner); err != nil {
				t.Fatal(err)
			}
			execFixture(t, ctx, db, "repair the comment once", call, kind, owner)
			execFixture(t, ctx, db, "delete the queue row, as the release before's worker does", `delete from meaning_vectors_owner_repairs where id = $1`, id)
			moved, left := copies("MVTO", comment), copies("LABL", comment)
			if control {
				if moved != 100 || left != 0 {
					t.Errorf("control: the batched call left MVTO holding %d of the comment's copies and LABL %d, want 100 and 0", moved, left)
				}
				return
			}
			if moved != windows || left != 0 {
				t.Errorf("after one call and the queue row's delete MVTO holds %d of the comment's %d copies and LABL %d; want them all in MVTO", moved, windows, left)
			}
		})
	}
}

// TestALargeRepairGoesBehindTheRepairsQueuedAfterIt holds the repair worker to moving a repair that
// leaves windows to copy behind the queue (seen_at) after each batch: comment A has 250 windows and
// B one, both moved from LABL into MVTO, and A's repair is queued and observed before B's. Each pass
// here repairs one owner. The first pass copies A's first 100 windows and leaves B queued, the
// control that B is behind A; the second repairs B, ahead of A's next batch; later passes finish A.
func TestALargeRepairGoesBehindTheRepairsQueuedAfterIt(t *testing.T) {
	t.Parallel()
	const (
		large = "68686868-6868-4686-8686-686868686868"
		small = "69696969-6969-4696-8696-696969696969"
	)
	db := openProjectMoveTestStore(t)
	ctx := context.Background()
	copies := commentsOwedToMVTO(t, db, []string{large, small}, []int{250, 1})
	execFixture(t, ctx, db, "queue A's repair", `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('comment_block', 'comment/' || $1)`, large)
	execFixture(t, ctx, db, "queue B's repair", `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('comment_block', 'comment/' || $1)`, small)
	execFixture(t, ctx, db, "observe A's repair, then B's", `update meaning_vectors_owner_repairs
		set seen_at = clock_timestamp() - case when owner_id = 'comment/' || $1 then interval '2 seconds' else interval '1 second' end`, large)
	queued := func(comment string) bool { return commentRepairQueued(t, db, comment) }
	pass := func() {
		t.Helper()
		if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 1); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	if a, b := copies("MVTO", large), copies("MVTO", small); a != 100 || b != 0 || !queued(large) || !queued(small) {
		t.Fatalf("control: after the first pass MVTO holds %d of A's copies and %d of B's, A queued %t and B queued %t; want A's first batch alone, both still queued",
			a, b, queued(large), queued(small))
	}
	pass()
	if b := copies("MVTO", small); b != 1 || queued(small) {
		t.Errorf("after the second pass MVTO holds %d of B's copies and B is queued %t; want B repaired before A's next batch", b, queued(small))
	}
	if a := copies("MVTO", large); a != 100 {
		t.Errorf("after the second pass MVTO holds %d of A's copies, want still 100", a)
	}
	for passes := 0; queued(large); passes++ {
		if passes > 5 {
			t.Fatalf("after %d more passes A's repair is still queued with %d copies in MVTO", passes, copies("MVTO", large))
		}
		pass()
	}
	if a := copies("MVTO", large); a != 250 {
		t.Errorf("after A's repair MVTO holds %d of its 250 copies", a)
	}
}

// TestALargeRepairKeepsItsFirstObservation holds the queue's rotation (order_at) apart from the
// repair's first observation (seen_at), which the wait for older transactions of the dispatch login
// and the stall warning read: comment A has 250 windows and B one, both moved from LABL into MVTO,
// queued 11 minutes ago and observed, A first. An ordinary transaction of the dispatch login then
// begins and stays open, newer than both observations and older than every batch. One owner a pass:
// the first pass copies A's first 100 windows; the second repairs B, the control that A went behind
// it; the third copies A's next 100, so the open transaction did not make A unclaimable, and no pass
// logged the repair as stalled.
func TestALargeRepairKeepsItsFirstObservation(t *testing.T) {
	const (
		large = "6a6a6a6a-6a6a-46a6-86a6-6a6a6a6a6a6a"
		small = "6b6b6b6b-6b6b-46b6-86b6-6b6b6b6b6b6b"
	)
	db := openProjectMoveTestStore(t)
	ctx := context.Background()
	copies := commentsOwedToMVTO(t, db, []string{large, small}, []int{250, 1})
	for _, comment := range []string{large, small} {
		execFixture(t, ctx, db, "queue the comment's repair", `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('comment_block', 'comment/' || $1)`, comment)
	}
	execFixture(t, ctx, db, "queue both 11 minutes ago and observe A's repair, then B's", `update meaning_vectors_owner_repairs
		set queued_at = clock_timestamp() - interval '11 minutes',
		    seen_at = clock_timestamp() - case when owner_id = 'comment/' || $1 then interval '2 seconds' else interval '1 second' end`, large)
	open, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = open.Rollback(ctx) }()
	if _, err := open.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	queued := func(comment string) bool { return commentRepairQueued(t, db, comment) }
	logs := captureLogs(t)
	pass := func() {
		t.Helper()
		if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 1); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	if a := copies("MVTO", large); a != 100 || !queued(large) {
		t.Fatalf("after the first pass MVTO holds %d of A's copies and A is queued %t; want its first batch", a, queued(large))
	}
	pass()
	if b := copies("MVTO", small); b != 1 || queued(small) || copies("MVTO", large) != 100 {
		t.Fatalf("control: after the second pass MVTO holds %d of B's copies, B queued %t, and %d of A's; want B repaired before A's next batch",
			b, queued(small), copies("MVTO", large))
	}
	pass()
	if a := copies("MVTO", large); a != 200 {
		t.Errorf("after the third pass, with a transaction open since after A's first observation, MVTO holds %d of A's copies; want its second batch", a)
	}
	if logged := logs.String(); strings.Contains(logged, "meaning vector owner repair stalled") {
		t.Errorf("a pass warned of a stalled repair while A's repair went on: %q", logged)
	}
	if err := open.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
}
