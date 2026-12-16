package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestALargeOwnersRepairFinishesInBatches holds an owner repair to copying at most 100 windows a
// call (migration 20261215200438): a comment of 3,100 windows, moved with its issue from LABL
// into MVTO, whose partition has a graph, is repaired in steps of RepairMeaningVectorOwners, each
// copying at most 100 windows under the repair's statement bound (a step past it fails with
// PostgreSQL's statement timeout). LABL's partition is dirty and waits on the repair while LABL
// still holds the comment's copies, and no longer once the repair's first call has swept them
// (swept_at), though the repair stays queued for the batches that copy the comment into MVTO; then
// MVTO holds all 3,100 copies and LABL none, and LABL waits on no repair. The control takes the batch's limit out of the
// function: its first call copies all 3,100 windows in one statement, as the repair before this
// one did, which a graph large enough takes past the bound on every pass.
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
			db := openLabelTestStore(t)
			ctx := context.Background()
			exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
			exec("seed the destination", `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@d.example')`)
			exec("seed the comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`, comment)
			// No two windows are equal: each leans on a pair of axes of its own.
			exec("embed the comment's windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
				select 'comment_block', 'comment/' || $1 || '#b' || g, 'text', 'h' || g, 'h' || g,
				       (select array_agg(case when d = 1 + g % 1000 then 0.8 when d = 1001 + g / 1000 then 0.6 else 0 end order by d)
				          from generate_series(1, 1536) d)::vector, 'model', now()
				  from generate_series(1, $2::int) g`, comment, windows)
			if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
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
				where i.indexrelid in (to_regclass('public.meaning_vectors_p_labl_hnsw'), to_regclass('public.meaning_vectors_p_mvto_hnsw'))
				  and i.indisvalid and i.indisready and i.indislive`).Scan(&graphs); err != nil || graphs != 2 {
				t.Fatalf("LABL and MVTO have %d valid graphs (error %v), want 2", graphs, err)
			}
			exec("clear the fixture's repairs", `delete from meaning_vectors_owner_repairs`)
			exec("move the comment's issue to MVTO", `update issues set project_key = 'MVTO', number = 1000 where key = 'LABL-1'`)
			labl := func() MeaningVectorIndex {
				t.Helper()
				read, err := ReadMeaningVectorIndexes(ctx, db.Pool, []string{"LABL"})
				if err != nil || len(read) != 1 {
					t.Fatalf("read LABL's graph: %v, %v", read, err)
				}
				return read[0]
			}
			if index := labl(); len(index.Dirty) == 0 || !index.RepairsPending {
				t.Fatalf("after the move LABL has dirty rows %v and a repair pending: %t, want both", index.Dirty, index.RepairsPending)
			}
			if control {
				var definition string
				if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.meaning_vectors_repair_owner(text,text)'::regprocedure)`).Scan(&definition); err != nil {
					t.Fatal(err)
				}
				const limited = "order by e.kind, e.id limit 100\n"
				if strings.Count(definition, limited) != 1 {
					t.Fatalf("the repair's batch limit %q is missing or repeated", limited)
				}
				exec("take the batch limit out", strings.Replace(definition, limited, "order by e.kind, e.id\n", 1))
				exec("repair the comment once", `select public.meaning_vectors_repair_owner('comment_block', 'comment/' || $1)`, comment)
				if n := copies("MVTO"); n != windows {
					t.Errorf("control: one call without the limit copied %d windows into MVTO, want all %d at once", n, windows)
				}
				return
			}
			queued := func() int {
				t.Helper()
				var n int
				if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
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
				left, pending := copies("LABL"), labl().RepairsPending
				switch {
				case left > 0 && !pending:
					t.Errorf("after repair step %d LABL still holds %d of the comment's copies but waits on no repair", steps, left)
				case left == 0 && queued() > 0 && pending:
					t.Errorf("after repair step %d the repair has swept LABL and is still copying into MVTO, and LABL waits on it", steps)
				case left == 0 && queued() > 0:
					sweptWhileQueued++
				}
			}
			if sweptWhileQueued == 0 {
				t.Error("no step left the repair queued after it swept LABL, so this reads nothing of the wait")
			}
			t.Logf("the repair took %d steps, the slowest %s", steps, slowest)
			if m, l := copies("MVTO"), copies("LABL"); m != windows || l != 0 {
				t.Errorf("after the repair MVTO holds %d copies and LABL %d, want %d and 0", m, l, windows)
			}
			if steps < windows/100 {
				t.Errorf("the repair took %d steps, want at least %d of at most 100 windows", steps, windows/100)
			}
			if labl().RepairsPending {
				t.Error("after the repair LABL still waits on a repair")
			}
		})
	}
}

// TestARepairThatKeepsFailingHoldsNoRepairBehindIt holds the repair worker to skipping a repair
// whose own work fails with an error other than 55P03, as it skips a busy one: comment A's repair is
// queued first and fails on every call (a trigger refuses A's copy, P0001), comment B's behind it
// succeeds. One pass repairs B, keeps A queued, and logs A's failure; once A was queued more than
// 10 minutes ago, its failure is logged as a warning. The control drops the trigger: the next pass
// repairs A too. Before the change the worker returned A's error and B stayed queued.
func TestARepairThatKeepsFailingHoldsNoRepairBehindIt(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLogs, logtest.SetDefault) to read the lines
	// the worker logs for A.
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
	queued := func(comment string) bool {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs where owner_id = 'comment/' || $1`, comment).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n != 0
	}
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
