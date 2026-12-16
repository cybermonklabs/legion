package store

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// orderedVectorWrite gives MVORD-1 and MVORD-2 their vectors. Their project, MVORD, has no
// partition of its own until the test attaches one.
const orderedVectorWrite = `update embeddings set embedding = ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector,
	model = 'test', embedded_at = now() where kind = 'issue' and id in ('MVORD-1', 'MVORD-2')`

// requireOrderedCopies fails unless MVORD-1 and MVORD-2 each have want copies in meaning_vectors,
// one or none, each in MVORD's partition where it has one, and the default partition holds no
// row of MVORD.
func requireOrderedCopies(t *testing.T, ctx context.Context, db *Store, want int, when string) {
	t.Helper()
	var total, inPartition, distinct, inDefault int
	if err := db.Pool.QueryRow(ctx, `select count(*),
		count(*) filter (where tableoid = to_regclass('public.meaning_vectors_p_mvord')), count(distinct id),
		(select count(*) from only public.meaning_vectors_default where project_key = 'MVORD')
		from meaning_vectors where kind = 'issue' and id in ('MVORD-1', 'MVORD-2')`).Scan(&total, &inPartition, &distinct, &inDefault); err != nil {
		t.Fatal(err)
	}
	if total != 2*want || inPartition != 2*want || distinct != 2*want || inDefault != 0 {
		t.Fatalf("%s: the two vectors have %d copies, %d in MVORD's partition, %d distinct, and the default partition %d rows of MVORD; want %d of each in the partition, once, and none in the default partition",
			when, total, inPartition, distinct, inDefault, want)
	}
}

// A write decides between copying a vector and queuing an owner repair, and an attach of its
// project's partition commits; in every order of the two, each vector ends in meaning_vectors once,
// in the partition, once the repair has run, and none ever enters the default partition:
//   - before: the write commits before the attach begins, so it queues its owners, and a repair
//     before the attach takes neither entry;
//   - across: the write decides before the attach begins and commits after the attach committed,
//     which it does not hold up;
//   - during: the write decides and commits while the attach, held at a gate after its move, holds
//     the default partition ACCESS EXCLUSIVE, and it waits for none of it;
//   - after: the write copies its vectors itself;
//   - fill: a fill batch queues the issues, whose project has no partition, in one statement, and
//     the attach commits while the batch is held in its next statement, its copy of LABL-1, so the
//     copy statement, whose snapshot predates the attach, copies neither.
//
// The control discards each queued repair, and the vectors written in the window, before the attach
// commits, are lost. The fill order's control is the fill that copies before it queues (control
// cF), whose queue statement then sees the partition and queues neither.
func TestEveryVectorWrittenAroundAnAttachEndsInMeaningVectorsOnceTheRepairRuns(t *testing.T) {
	// Not parallel: it lifts the attach's bounds (liftMeaningVectorAttachBounds) while its gate
	// holds the attach; its subtests run in parallel with one another.
	liftMeaningVectorAttachBounds(t)
	for _, order := range []string{"before", "across", "during", "after", "fill"} {
		for _, control := range []bool{false, true} {
			if control && (order == "after" || order == "fill") {
				continue
			}
			name := order
			if control {
				name += "/without the queued repair"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				db := openLabelTestStore(t)
				ctx := testwait.Context(t)
				execFixture(t, ctx, db, "seed a project with no partition and two issues", `
					insert into projects (key, name, default_assignee) values ('MVORD', 'Ordered', 'alice@d.example');
					insert into issues (key, project_key, number, title, created_by, rank)
					select 'MVORD-' || n, 'MVORD', n, 'Ordered ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
					from generate_series(1, 2) n`)
				if control {
					execFixture(t, ctx, db, "discard every queued repair", `create function public.test_discard_repair() returns trigger language plpgsql as $$ begin return null; end $$;
						create trigger test_discard_repair before insert on public.meaning_vectors_owner_repairs
						for each row execute function public.test_discard_repair()`)
				}
				attach := func() {
					t.Helper()
					if err := db.attachMeaningVectorPartition(ctx, "MVORD", "meaning_vectors_p_mvord"); err != nil {
						t.Fatalf("attach MVORD's partition: %v", err)
					}
				}
				repaired := 2
				switch order {
				case "before":
					execFixture(t, ctx, db, "write the vectors", orderedVectorWrite)
					repairRun(t, db, 10, 0)
					requireOrderedCopies(t, ctx, db, 0, "before the attach, after a repair pass")
					attach()
				case "across":
					tx, err := db.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(context.Background())
					if _, err := tx.Exec(ctx, orderedVectorWrite); err != nil {
						t.Fatal(err)
					}
					attach()
					if err := tx.Commit(ctx); err != nil {
						t.Fatal(err)
					}
				case "during":
					waitAtGate, open := gateMeaningVectorAttach(t, db)
					attached := make(chan error, 1)
					go func() {
						attached <- db.attachMeaningVectorPartition(ctx, "MVORD", "meaning_vectors_p_mvord")
					}()
					waitAtGate()
					started := time.Now()
					execFixture(t, ctx, db, "write the vectors while the attach holds the default partition", orderedVectorWrite)
					if took := time.Since(started); took > 2*time.Second {
						t.Errorf("the write took %s while the attach held the default partition, want no wait", took)
					}
					open()
					if err := testwait.Receive(t, "the attach to commit once the gate opens", attached); err != nil {
						t.Fatal(err)
					}
				case "after":
					attach()
					execFixture(t, ctx, db, "write the vectors", orderedVectorWrite)
					requireOrderedCopies(t, ctx, db, 1, "after the attach, before any repair")
					repaired = 0
				case "fill":
					execFixture(t, ctx, db, "give the fill LABL-1 and the issues to copy, and hold its copy of LABL-1", orderedVectorWrite+`;
						insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
						values ('issue', 'LABL-1', 'test', 'v1', 'v1', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now());
						truncate meaning_vectors;
						delete from meaning_vectors_owner_repairs;
						update meaning_vectors_fill set kind = 'issue', id = '', done = false, paused = false, requires_backup = false;
						create function public.test_hold_labl_copy() returns trigger language plpgsql as $$
						begin
						  perform set_config('lock_timeout', '0', true);
						  perform pg_advisory_xact_lock(672253568);
						  return new;
						end $$;
						create trigger test_hold_labl_copy before insert on public.meaning_vectors_p_labl
						for each row execute function public.test_hold_labl_copy()`)
					gate, err := db.Pool.Acquire(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer gate.Release()
					if _, err := gate.Exec(ctx, `select pg_advisory_lock(672253568)`); err != nil {
						t.Fatal(err)
					}
					filled := make(chan error, 1)
					go func() {
						_, err := db.FillMeaningVectorsBatch(ctx, 200)
						filled <- err
					}()
					testwait.Eventually(t, "the fill batch to wait at its copy of LABL-1", func() bool {
						var waiting bool
						err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
							where datname = current_database() and `+lockwaittest.WaitingOn("advisory")+` and query like '%meaning_vectors_fill_batch%')`).Scan(&waiting)
						if err != nil {
							t.Fatal(err)
						}
						return waiting
					})
					attach()
					if _, err := gate.Exec(ctx, `select pg_advisory_unlock(672253568)`); err != nil {
						t.Fatal(err)
					}
					if err := testwait.Receive(t, "the fill batch once its copy of LABL-1 is let through", filled); err != nil {
						t.Fatalf("the fill batch: %v", err)
					}
				}
				want := 1
				if control {
					repaired, want = 0, 0
				}
				repairRun(t, db, 10, repaired)
				requireOrderedCopies(t, ctx, db, want, "once the repair has run")
			})
		}
	}
}

// The attach's transaction ends at its transaction bound even where each statement stays within
// its own, and under a session default of transaction_timeout of 5 s
// (withSessionTransactionTimeout), since its first statement sets transaction_timeout to 0 before
// 4.5 s. With the move's bound lifted to 3 s, a delete trigger makes the move of the project's
// three rows take 2.25 s and an event trigger makes ATTACH PARTITION take 2.35 s: each is inside
// its bound, and the two pass 4.5 s. The transaction ends at 4.5 s, rolls back, and logs ATTACH
// PARTITION, transaction_timeout and its bound with the three rows, which stay in the default
// partition. The next pass, the triggers gone, attaches the partition. Its controls are the attach
// with no transaction_timeout (control cC) and the attach that sets 4.5 s without the 0 (control
// cZ), which the session default's timer, still running from the begin, leaves to commit after
// 4.6 s.
func TestAMeaningVectorPartitionAttachEndsAtItsTransactionBound(t *testing.T) {
	// Not parallel: it sets the attach's bounds (setMeaningVectorAttachBounds) and reads the
	// attach's line through the default logger (logtest.SetDefault).
	setMeaningVectorAttachBounds(t, meaningVectorsAttachStepBound, 3*time.Second, meaningVectorsAttachTransactionBound)
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	for _, sql := range []string{
		`insert into projects (key,name,default_assignee) values ('MVTXN','Transaction','alice@example.test')`,
		`insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,model,embedding)
			select 'MVTXN','issue','MVTXN-' || n,'MVTXN-' || n,'user','test',
			  ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536) from generate_series(1, 3) n`,
		`create function slow_default_delete() returns trigger language plpgsql as $$ begin perform pg_sleep(0.75); return old; end $$`,
		`create trigger slow_default_delete before delete on meaning_vectors_default for each row execute function slow_default_delete()`,
		`create function slow_vector_attach() returns event_trigger language plpgsql as $$
			begin
			  if current_query() like 'alter table public.meaning_vectors attach partition %' then
			    perform pg_sleep(2.35);
			  end if;
			end $$`,
		`create event trigger slow_vector_attach on ddl_command_start when tag in ('ALTER TABLE') execute function slow_vector_attach()`,
	} {
		execFixture(t, ctx, db, "seed the slow attach", sql)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	stop := oldestTransaction(t, db)
	if err := withSessionTransactionTimeout(t, db).EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	oldest := stop()
	passed := loggedLines(records, meaningVectorsAttachPassedBoundLine)
	if len(passed) != 1 {
		t.Fatalf("the pass logged %d attaches past a bound, want one; its oldest transaction was open %s", len(passed), oldest)
	}
	project, statement := loggedAttr(t, passed[0], "project").String(), loggedAttr(t, passed[0], "statement").String()
	timeout, code := loggedAttr(t, passed[0], "timeout").String(), loggedAttr(t, passed[0], "code").String()
	bound, rows := loggedAttr(t, passed[0], "bound").String(), loggedAttr(t, passed[0], "rows").Int64()
	if project != "MVTXN" || statement != "ATTACH PARTITION" || timeout != "transaction_timeout" || code != "25P04" || bound != "4.5s" || rows != 3 {
		t.Errorf("the attach logged project %s, statement %q, timeout %s, code %q, bound %s and %d rows; want MVTXN, ATTACH PARTITION, transaction_timeout, 25P04, 4.5s and 3",
			project, statement, timeout, code, bound, rows)
	}
	if oldest >= meaningVectorsAttachTransactionBound+200*time.Millisecond {
		t.Errorf("the attach's transaction stayed open %s, want it ended at its %s bound", oldest, meaningVectorsAttachTransactionBound)
	}
	var where string
	var count int
	if err := db.Pool.QueryRow(ctx, `select min(tableoid::regclass::text), count(*) from meaning_vectors where project_key = 'MVTXN'`).Scan(&where, &count); err != nil {
		t.Fatal(err)
	}
	if where != "meaning_vectors_default" || count != 3 {
		t.Fatalf("after the attach ended at its bound the project's %d rows are in %s, want its 3 in the default partition", count, where)
	}
	execFixture(t, ctx, db, "drop the slow triggers", `drop event trigger slow_vector_attach; drop trigger slow_default_delete on meaning_vectors_default`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `select min(tableoid::regclass::text), count(*) from meaning_vectors where project_key = 'MVTXN'`).Scan(&where, &count); err != nil {
		t.Fatal(err)
	}
	if where != "meaning_vectors_p_mvtxn" || count != 3 {
		t.Fatalf("after the next pass the project's %d rows are in %s, want its 3 in its own partition", count, where)
	}
}

// The lines an owner repair writes for a new project's vectors. MVLOG has no partition: its writes
// queue their owners with the project in awaiting_partition, which no pass takes, and an entry
// queued with none, as an owner move queues one, is taken once, its delete phase run, and left with
// the project recorded, logging meaningVectorOwnerRepairAwaitingPartition with the owner and the
// project. Once the partition is attached, the pass repairs both owners, logging
// meaningVectorOwnerRepairProgress with the owner, the project and, in the insert phase, the one
// copy each wrote.
func TestAnOwnerRepairWaitsForANewProjectsPartitionAndLogsTheCopiesItThenWrites(t *testing.T) {
	// Not parallel: it reads the repair's lines through the default logger (logtest.SetDefault).
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "seed a project with no partition and two issues holding vectors", `
		insert into projects (key, name, default_assignee) values ('MVLOG', 'Logged', 'alice@d.example');
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'MVLOG-' || n, 'MVLOG', n, 'Logged ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(1, 2) n;
		update embeddings set embedding = ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector,
		  model = 'test', embedded_at = now() where kind = 'issue' and id in ('MVLOG-1', 'MVLOG-2');
		update meaning_vectors_owner_repairs set awaiting_partition = null where owner_id = 'MVLOG-2'`)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	repairRun(t, db, 10, 0)
	awaiting := loggedLines(records, meaningVectorOwnerRepairAwaitingPartition)
	if len(awaiting) != 1 || loggedAttr(t, awaiting[0], "owner").String() != "issue/MVLOG-2" || loggedAttr(t, awaiting[0], "project").String() != "MVLOG" {
		t.Fatalf("the pass before the attach logged %d waits, want one of issue/MVLOG-2 for MVLOG", len(awaiting))
	}
	var recorded int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs where awaiting_partition = 'MVLOG'`).Scan(&recorded); err != nil || recorded != 2 {
		t.Fatalf("%d entries await MVLOG's partition (%v), want both", recorded, err)
	}
	repairRun(t, db, 10, 0)
	if again := loggedLines(records, meaningVectorOwnerRepairAwaitingPartition); len(again) != 1 {
		t.Fatalf("the second pass before the attach took an awaiting entry again: %d waits logged, want the first alone", len(again))
	}
	attachMeaningVectorPartitions(t, db)
	repairRun(t, db, 10, 2)
	written := map[string]int64{}
	for _, record := range loggedLines(records, meaningVectorOwnerRepairProgress) {
		if loggedAttr(t, record, "project").String() != "MVLOG" {
			t.Errorf("a batch of %s logged project %s, want MVLOG", loggedAttr(t, record, "owner"), loggedAttr(t, record, "project"))
		}
		if loggedAttr(t, record, "phase").String() == "insert" {
			written[loggedAttr(t, record, "owner").String()] += loggedAttr(t, record, "changed").Int64()
		}
	}
	if written["issue/MVLOG-1"] != 1 || written["issue/MVLOG-2"] != 1 {
		t.Fatalf("the insert phase logged the copies %v, want one for each owner", written)
	}
}
