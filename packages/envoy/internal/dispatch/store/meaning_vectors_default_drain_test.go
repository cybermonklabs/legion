package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// drainStatementBound is the statement_timeout of each transaction of the default partition's walk
// and truncate (meaningVectorsDefaultDrainBounds), whose statements are each its transaction's
// work: on production's storage each must end within it.
const drainStatementBound = 3500 * time.Millisecond

// parentReaderWait is the longest a reader of meaning_vectors may wait behind a lock a pass of the
// index pass takes of the default partition: the truncate's transaction and an attach of a
// partition after the drain, which moves nothing and scans an empty partition, each take
// milliseconds, where an attach that moves thousands of rows holds the partition for up to its
// 1.9 s move bound.
const parentReaderWait = 200 * time.Millisecond

// parentWriterWait is the longest a write of meaning_vectors whose plan keeps the default partition
// may wait behind the drain's mark: the mark's wait for the partition conflicts with no write's
// lock, and the SHARE lock it then holds lasts one nextval and its commit, where a SHARE request
// that waited would hold such a write for the rest of the mark's 2 s lock_timeout. 200 ms, as
// parentReaderWait, is far above the write's planning and run over the test's few rows on a loaded
// test machine, and a tenth of those 2 s.
const parentWriterWait = 200 * time.Millisecond

// chargedStep is one transaction a cold run measured: what it was, its elapsed time and the pages
// its backend read from storage.
type chargedStep struct {
	what    string
	elapsed time.Duration
	pages   int64
}

// charged is the step's time on production's storage, every page it read charged at pageCharge.
func (c chargedStep) charged() time.Duration {
	return c.elapsed + time.Duration(c.pages)*pageCharge
}

// chargeColdStep runs step, which sends its transaction through worker's one connection
// (workerStore), once db's shared buffers are emptied (pg_buffercache_evict_all), so every page it
// needs is read again; it answers step's error and the step's elapsed time and the pages worker's
// backend read over it, from that backend's I/O statistics, which a forced flush makes current
// before each read of them.
func chargeColdStep(t *testing.T, db, worker *Store, what string, step func() error) (chargedStep, error) {
	t.Helper()
	ctx := context.Background()
	backendReads := func() (int32, int64) {
		t.Helper()
		if _, err := worker.Pool.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
			t.Fatalf("flush the step backend's statistics: %v", err)
		}
		var pid int32
		var pages int64
		if err := worker.Pool.QueryRow(ctx, `select pg_backend_pid(), coalesce(sum(read_bytes), 0)::bigint / current_setting('block_size')::bigint
			from pg_stat_get_backend_io(pg_backend_pid()) where object = 'relation'`).Scan(&pid, &pages); err != nil {
			t.Fatalf("read the step backend's pages read: %v", err)
		}
		return pid, pages
	}
	execFixture(t, ctx, db, "pg_buffercache", `create extension if not exists pg_buffercache`)
	pidBefore, readBefore := backendReads()
	execFixture(t, ctx, db, "an emptied shared buffer cache", `select pg_buffercache_evict_all()`)
	started := time.Now()
	err := step()
	elapsed := time.Since(started)
	pidAfter, readAfter := backendReads()
	if pidAfter != pidBefore {
		t.Fatalf("%s: the backend changed from %d to %d, so its pages read are not counted", what, pidBefore, pidAfter)
	}
	return chargedStep{what: what, elapsed: elapsed, pages: readAfter - readBefore}, err
}

// withoutDefaultAutovacuum turns autovacuum off on the default partition, so a vacuum the staged
// rows would start takes no lock a test's own steps time or try; TestTheDrainsMarkWaitsOutAVacuumLikeHolder
// and TestAWriteOfMeaningVectorsWaitsMillisecondsBehindTheDrainsMark hold such a lock on purpose.
func withoutDefaultAutovacuum(t *testing.T, db *Store) {
	t.Helper()
	execFixture(t, testwait.Context(t), db, "no autovacuum of the default partition", `alter table public.meaning_vectors_default set (autovacuum_enabled = false)`)
}

// stageDefaultRows writes into the default partition, as a release before 20261216010614 or a
// writer outside Dispatch left them, the copies of documents documents of project, numbered from
// first, each of windows windows, every copy holding a vector, and answers how many it wrote.
func stageDefaultRows(t *testing.T, db *Store, project string, first, documents, windows int) int64 {
	t.Helper()
	tag, err := db.Pool.Exec(testwait.Context(t), `insert into public.meaning_vectors_default (project_key, kind, id, owner_id, author_kind, model, embedding)
		select $1, 'document_block', d.owner || '#w' || lpad(w::text, 4, '0'), d.owner, 'user', 'staged', v.vector
		  from generate_series($4::int, $4::int + $2::int - 1) n,
		       lateral (select lpad(to_hex(n), 8, '0') || '-' || lower($1) || '-4000-8000-000000000000' as owner) d,
		       generate_series(1, $3) w,
		       (select ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::halfvec(1536) as vector) v`,
		project, documents, windows, first)
	if err != nil {
		t.Fatalf("stage %s's copies in the default partition: %v", project, err)
	}
	return tag.RowsAffected()
}

// defaultPartitionPages is the default partition's size in pages.
func defaultPartitionPages(t *testing.T, db *Store) int64 {
	t.Helper()
	var pages int64
	if err := db.Pool.QueryRow(context.Background(), `select pg_relation_size('public.meaning_vectors_default') / current_setting('block_size')::bigint`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	return pages
}

// meaningVectorPartitionName is meaning_vectors_partition_name's name of project's partition.
func meaningVectorPartitionName(project string) string {
	return "meaning_vectors_p_" + strings.ToLower(project)
}

// requireDrained fails unless project's partition is attached, the default partition holds no row,
// and owners distinct owners of project's staged copies are queued for a repair awaiting it.
func requireDrained(t *testing.T, db *Store, project string, owners int) {
	t.Helper()
	var attached bool
	var queued, left int
	if err := db.Pool.QueryRow(context.Background(), `select public.meaning_vectors_partition_attached($1),
		(select count(distinct owner_id) from meaning_vectors_owner_repairs where kind = 'document_block' and awaiting_partition = $1),
		(select count(*) from only meaning_vectors_default)`, project).Scan(&attached, &queued, &left); err != nil {
		t.Fatal(err)
	}
	if !attached || queued != owners || left != 0 {
		t.Fatalf("%s's partition attached %t, %d of its %d owners queued, %d rows in the default partition; want attached, every owner queued, none left",
			project, attached, queued, owners, left)
	}
}

// defaultRows is how many rows the default partition holds.
func defaultRows(t *testing.T, db *Store) int64 {
	t.Helper()
	var rows int64
	if err := db.Pool.QueryRow(context.Background(), `select count(*) from only meaning_vectors_default`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// A project whose 50,000 copies stand in the default partition beside another project's 2,000,
// far more than an attach moves and scans within its bounds, is attached, and so is the other,
// with every transaction of the drain and of each attach under its bound on production's storage
// cold: each drain transaction under its 3.5 s statement bound, and each attach under the 1.9 s of
// its move and of ATTACH PARTITION's scan, every page charged at pageCharge once the shared buffers
// are emptied. Every owner of a staged copy is queued for a repair awaiting its project's
// partition, and the default partition is left empty. An attach of the staged partition as the
// branch had it, its rows moved and the partition scanned in the attach's own transaction, read
// every page of it: the recipe's meaning smoke staged 569,046 rows there, 35,916 pages, and no
// attach committed while they stood.
func TestAProjectWithManyRowsInTheDefaultPartitionAttachesWithEachTransactionUnderItsBoundCold(t *testing.T) {
	// Not parallel: it times each transaction and empties the server's shared buffers before it
	// (pg_buffercache_evict_all), and the package's tests beside it would move both.
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	withoutDefaultAutovacuum(t, db)
	execFixture(t, ctx, db, "seed the two projects", `insert into projects (key, name, default_assignee)
		values ('DRAN', 'Drained', 'alice@d.example'), ('OTHR', 'Other', 'alice@d.example')`)
	staged := stageDefaultRows(t, db, "DRAN", 1, 500, 100)
	staged += stageDefaultRows(t, db, "OTHR", 1, 20, 100)
	execFixture(t, ctx, db, "the planner's statistics", `analyze meaning_vectors_default`)
	pages := defaultPartitionPages(t, db)
	t.Logf("the default partition holds %d staged rows in %d pages: a scan of them reads %s at %s a page",
		staged, pages, time.Duration(pages)*pageCharge, pageCharge)
	if pages <= meaningVectorsDefaultDrainPages {
		t.Fatalf("the staged default partition holds %d pages, want past the drain's %d", pages, meaningVectorsDefaultDrainPages)
	}

	worker := workerStore(t, db)
	// The attach's own statement bounds are lifted, so each attach runs to its end on the test
	// machine and its time on production's storage, every page charged, is judged by the move bound.
	moveBound := meaningVectorsAttachMoveBound
	liftMeaningVectorAttachBounds(worker)
	var steps []chargedStep
	var mark int64
	step, err := chargeColdStep(t, db, worker, "the mark of the walk", func() (err error) {
		mark, err = worker.markMeaningVectorsDefaultWalk(ctx)
		return err
	})
	if err != nil {
		t.Fatalf("mark the walk: %v", err)
	}
	steps = append(steps, step)
	var at meaningVectorsDefaultKey
	var walked int64
	for batch := 1; ; batch++ {
		var rows int64
		step, err := chargeColdStep(t, db, worker, "a batch of the walk", func() (err error) {
			rows, at, err = worker.queueMeaningVectorsDefaultOwners(ctx, at)
			return err
		})
		if err != nil {
			t.Fatalf("batch %d of the walk: %v", batch, err)
		}
		steps = append(steps, step)
		walked += rows
		if rows < meaningVectorsDefaultDrainRows {
			break
		}
	}
	var truncated bool
	step, err = chargeColdStep(t, db, worker, "the truncate", func() (err error) {
		truncated, err = worker.truncateMeaningVectorsDefault(ctx, mark)
		return err
	})
	if err != nil || !truncated {
		t.Fatalf("the truncate after the walk truncated %t, %v; want the partition truncated", truncated, err)
	}
	steps = append(steps, step)
	var attaches []chargedStep
	for _, project := range []string{"DRAN", "OTHR"} {
		attach, err := chargeColdStep(t, db, worker, "the attach of "+project, func() error {
			return worker.attachMeaningVectorPartition(ctx, project, meaningVectorPartitionName(project))
		})
		t.Logf("%s: %s elapsed, %d pages read, %s charged", attach.what, attach.elapsed, attach.pages, attach.charged())
		if err != nil {
			t.Fatalf("the attach of %s after the drain: %v", project, err)
		}
		attaches = append(attaches, attach)
	}

	var longest chargedStep
	for _, step := range steps {
		t.Logf("%s: %s elapsed, %d pages read, %s charged", step.what, step.elapsed, step.pages, step.charged())
		if step.charged() > longest.charged() {
			longest = step
		}
	}
	t.Logf("the drain walked %d rows in %d transactions; its longest, %s, %s elapsed, %d pages read, %s charged",
		walked, len(steps), longest.what, longest.elapsed, longest.pages, longest.charged())
	if walked != staged {
		t.Errorf("the drain walked %d rows, want the %d staged", walked, staged)
	}
	for _, step := range steps {
		if step.charged() >= drainStatementBound {
			t.Errorf("%s took %s charged (%s elapsed, %d pages read), want under its %s statement bound",
				step.what, step.charged(), step.elapsed, step.pages, drainStatementBound)
		}
	}
	for _, attach := range attaches {
		if attach.charged() >= moveBound {
			t.Errorf("%s took %s charged (%s elapsed, %d pages read), want under its %s statement bounds",
				attach.what, attach.charged(), attach.elapsed, attach.pages, moveBound)
		}
	}
	requireDrained(t, db, "DRAN", 500)
	requireDrained(t, db, "OTHR", 20)
	if after := defaultPartitionPages(t, db); after != 0 {
		t.Errorf("the default partition holds %d pages after the drain, want none", after)
	}
}

// The index pass drains a default partition past meaningVectorsDefaultDrainPages before it
// attaches, and once the repairs the drain queued have run, each drained owner's copies in its
// project's partition are what embeddings holds for it, in count and in vectors: two documents' and
// an issue's copies the release before wrote there come back from their sources, a copy whose
// vector its source has since replaced comes back with the source's vector, and the copy of a
// window whose source is gone does not come back.
func TestEachDrainedOwnersCopiesAreWhatEmbeddingsHoldsOnceTheRepairsRun(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	withoutDefaultAutovacuum(t, db)
	const first, second = "44444444-4444-4444-8444-444444444441", "44444444-4444-4444-8444-444444444442"
	owners := map[string]int{first: 1500, second: 600}
	execFixture(t, ctx, db, "seed DRNB", `insert into projects (key, name, default_assignee) values ('DRNB', 'Drained back', 'alice@d.example')`)
	execFixture(t, ctx, db, "seed the issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('DRNB-1', 'DRNB', 1, 'An issue drained', '{"kind":"user","id":"alice"}', '00000001')`)
	for document, windows := range owners {
		execFixture(t, ctx, db, "seed a document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
			values ($1::uuid, 'DRNB', 'drained-' || $1, 'Drained', 'doc', '{"kind":"user","id":"alice"}')`, document)
		execFixture(t, ctx, db, "seed its windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
			select 'document_block', $1 || '#w' || lpad(n::text, 4, '0'), 'test', 'v1', 'v1',
			       (select ('[' || array_to_string(array_fill((n % 97)::real / 97, array[1536]), ',') || ']')::vector), 'first', now()
			  from generate_series(1, $2) n`, document, windows)
	}
	execFixture(t, ctx, db, "embed the issue", `update embeddings set embedding = ('[' || array_to_string(array_fill(0.5::real, array[1536]), ',') || ']')::vector,
		model = 'first', embedded_hash = content_hash, embedded_at = now() where kind = 'issue' and id = 'DRNB-1'`)
	execFixture(t, ctx, db, "copy every source into the default partition as the release before did", `insert into public.meaning_vectors_default
		(project_key, kind, id, owner_id, author_kind, model, embedding)
		select 'DRNB', e.kind, e.id, case when e.kind = 'issue' then e.id else split_part(e.id, '#', 1) end, 'user', e.model, e.embedding::halfvec(1536)
		  from embeddings e where e.project_key = 'DRNB' and e.embedding is not null`)
	execFixture(t, ctx, db, "replace one window's vector after its copy", `update embeddings set model = 'second' where kind = 'document_block' and id = $1`, first+"#w0007")
	execFixture(t, ctx, db, "remove one window's source after its copy", `delete from embeddings where kind = 'document_block' and id = $1`, second+"#w0009")
	execFixture(t, ctx, db, "forget the repairs the sources' writes queued", `delete from meaning_vectors_owner_repairs`)
	if pages := defaultPartitionPages(t, db); pages <= meaningVectorsDefaultDrainPages {
		t.Fatalf("the default partition holds %d pages, want past the drain's %d", pages, meaningVectorsDefaultDrainPages)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("the index pass: %v", err)
	}
	if left := defaultRows(t, db); left != 0 {
		t.Fatalf("the default partition holds %d rows after the index pass, want none", left)
	}
	// A pass takes an entry only once the transactions older than its observation have ended, so a
	// pass can repair nothing while entries wait: the test runs passes until none is left.
	testwait.Eventually(t, "the maintenance passes to run every repair the drain queued", func() bool {
		if _, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch, 500); err != nil {
			t.Fatalf("the repair: %v", err)
		}
		var pending int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs`).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return pending == 0
	})
	for _, owner := range []struct{ kind, key string }{{"document_block", first}, {"document_block", second}, {"issue", "DRNB-1"}} {
		var sources, copies, unlike, strays int
		if err := db.Pool.QueryRow(ctx, `with s as (
				select e.kind, e.id, e.model, e.embedding::halfvec(1536) as embedding from embeddings e
				 where e.kind = $1 and (case when $1 = 'issue' then e.id else split_part(e.id, '#', 1) end) = $2
				   and e.embedding is not null and e.model is not null
			), c as (
				select v.kind, v.id, v.model, v.embedding from meaning_vectors v
				 where v.project_key = 'DRNB' and v.kind = $1 and (case when $1 = 'issue' then v.id else split_part(v.id, '#', 1) end) = $2
			)
			select (select count(*) from s), (select count(*) from c),
			       (select count(*) from c join s using (kind, id) where (c.model, c.embedding) is distinct from (s.model, s.embedding)),
			       (select count(*) from c where not exists (select 1 from s where s.kind = c.kind and s.id = c.id))`,
			owner.kind, owner.key).Scan(&sources, &copies, &unlike, &strays); err != nil {
			t.Fatal(err)
		}
		if copies != sources || unlike != 0 || strays != 0 {
			t.Errorf("%s/%s: %d copies of its %d sources, %d unlike their source, %d with no source; want one like its source for each and no other",
				owner.kind, owner.key, copies, sources, unlike, strays)
		}
	}
}

// A drain truncates nothing where a row was written into the default partition after its walk was
// marked, since its walk may not have met that row, and the next drain, marked after the write,
// truncates the partition.
func TestADrainTruncatesNothingWhereARowCameInDuringItsWalk(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	withoutDefaultAutovacuum(t, db)
	execFixture(t, ctx, db, "seed DRNC", `insert into projects (key, name, default_assignee) values ('DRNC', 'Drained during', 'alice@d.example')`)
	stageDefaultRows(t, db, "DRNC", 1, 1, 5)
	mark, err := db.markMeaningVectorsDefaultWalk(ctx)
	if err != nil {
		t.Fatalf("mark the walk: %v", err)
	}
	if rows, _, err := db.queueMeaningVectorsDefaultOwners(ctx, meaningVectorsDefaultKey{}); err != nil || rows != 5 {
		t.Fatalf("the walk walked %d rows, %v; want the 5 staged", rows, err)
	}
	execFixture(t, ctx, db, "write a row into the default partition during the walk", `insert into public.meaning_vectors_default
		(project_key, kind, id, owner_id, author_kind, model, embedding)
		values ('DRNC', 'issue', 'DRNC-1', 'DRNC-1', 'user', 'late', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::halfvec(1536))`)
	truncated, err := db.truncateMeaningVectorsDefault(ctx, mark)
	if err != nil || truncated {
		t.Fatalf("the truncate after a row came in truncated %t, %v; want nothing truncated", truncated, err)
	}
	if left := defaultRows(t, db); left != 6 {
		t.Fatalf("the default partition holds %d rows, want the 6 written", left)
	}
	mark, err = db.markMeaningVectorsDefaultWalk(ctx)
	if err != nil {
		t.Fatalf("mark the next walk: %v", err)
	}
	if rows, _, err := db.queueMeaningVectorsDefaultOwners(ctx, meaningVectorsDefaultKey{}); err != nil || rows != 6 {
		t.Fatalf("the next walk walked %d rows, %v; want the 6 written", rows, err)
	}
	if truncated, err := db.truncateMeaningVectorsDefault(ctx, mark); err != nil || !truncated {
		t.Fatalf("the next truncate truncated %t, %v; want the partition truncated", truncated, err)
	}
}

// A drain stopped at any of its steps leaves the copies in the default partition and the repairs it
// queued, and a later pass finishes it: a process that ends after the mark, in the middle of the
// walk or after the walk leaves a pass of the next process (a store of its own) to walk again and
// truncate, and a truncate refused by NOWAIT, while another transaction holds the partition, leaves
// the next pass of the same process to truncate alone, queuing nothing again. Each later pass
// attaches the project with every owner queued and the default partition empty.
func TestADrainStoppedAtAnyStepIsFinishedByALaterPass(t *testing.T) {
	t.Parallel()
	const documents, windows = 25, 100
	for _, stop := range []string{"after the mark", "in the middle of the walk", "after the walk", "a refused truncate"} {
		t.Run(stop, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			withoutDefaultAutovacuum(t, db)
			execFixture(t, ctx, db, "seed RSTA", `insert into projects (key, name, default_assignee) values ('RSTA', 'Restarted', 'alice@d.example')`)
			staged := stageDefaultRows(t, db, "RSTA", 1, documents, windows)
			if pages := defaultPartitionPages(t, db); pages <= meaningVectorsDefaultDrainPages {
				t.Fatalf("the default partition holds %d pages, want past the drain's %d", pages, meaningVectorsDefaultDrainPages)
			}
			ended := workerStore(t, db)
			later := ended
			if stop != "a refused truncate" {
				if _, err := ended.markMeaningVectorsDefaultWalk(ctx); err != nil {
					t.Fatalf("mark the walk: %v", err)
				}
				var at meaningVectorsDefaultKey
				for stop != "after the mark" {
					rows, last, err := ended.queueMeaningVectorsDefaultOwners(ctx, at)
					if err != nil {
						t.Fatalf("a batch of the walk: %v", err)
					}
					at = last
					if rows < meaningVectorsDefaultDrainRows || stop == "in the middle of the walk" {
						break
					}
				}
				later = workerStore(t, db)
			} else {
				holder, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := holder.Exec(ctx, `lock table only public.meaning_vectors_default in access share mode`); err != nil {
					t.Fatal(err)
				}
				if err := ended.EnsureMeaningVectorPartitions(ctx); err != nil {
					t.Fatalf("the pass whose truncate is refused: %v", err)
				}
				if err := holder.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
			var queued int
			if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs`).Scan(&queued); err != nil {
				t.Fatal(err)
			}
			if left := defaultRows(t, db); left != staged {
				t.Fatalf("stopped %s: the default partition holds %d rows, want the %d staged still there", stop, left, staged)
			}
			if err := later.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatalf("the later pass: %v", err)
			}
			requireDrained(t, db, "RSTA", documents)
			if stop == "a refused truncate" {
				var again int
				if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs`).Scan(&again); err != nil {
					t.Fatal(err)
				}
				if again != queued {
					t.Fatalf("the pass after the refused truncate left %d queue entries where the refused pass left %d; want it to truncate alone, queuing nothing again", again, queued)
				}
			}
		})
	}
}

// readMeaningVectorsDuring reads meaning_vectors in a loop on a connection of its own, each read
// taking every partition's lock, the default partition's included, while run runs, and answers
// how many reads it made and the longest one.
func readMeaningVectorsDuring(t *testing.T, db *Store, run func()) (int64, time.Duration) {
	t.Helper()
	ctx := testwait.Context(t)
	reader := workerStore(t, db)
	var longest, reads atomic.Int64
	stop := make(chan struct{})
	var done sync.WaitGroup
	done.Add(1)
	go func() {
		defer done.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			started := time.Now()
			if _, err := reader.Pool.Exec(ctx, `select 1 from public.meaning_vectors limit 1`); err != nil {
				t.Errorf("a read of meaning_vectors: %v", err)
				return
			}
			reads.Add(1)
			if took := int64(time.Since(started)); took > longest.Load() {
				longest.Store(took)
			}
		}
	}()
	run()
	close(stop)
	done.Wait()
	return reads.Load(), time.Duration(longest.Load())
}

// While the index pass drains a large default partition and attaches its project, a reader of
// meaning_vectors, whose every read takes each partition's lock, the default partition's included,
// waits no more than parentReaderWait behind any lock the pass takes: the truncate holds the
// partition ACCESS EXCLUSIVE in one short transaction, and the attach after it moves nothing. The
// truncate's and the attach's NOWAIT locks give way to a read in flight, as they give way to one in
// production, so the test runs passes, as the index pass's minutes would, until the project is
// attached.
func TestAReaderOfMeaningVectorsWaitsMillisecondsBehindTheDrain(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	withoutDefaultAutovacuum(t, db)
	execFixture(t, ctx, db, "seed RDRA", `insert into projects (key, name, default_assignee) values ('RDRA', 'Read during', 'alice@d.example')`)
	stageDefaultRows(t, db, "RDRA", 1, 200, 100)
	var err error
	reads, longest := readMeaningVectorsDuring(t, db, func() {
		for pass := 0; pass < 20 && err == nil; pass++ {
			err = db.EnsureMeaningVectorPartitions(ctx)
			var attached bool
			if read := db.Pool.QueryRow(ctx, `select public.meaning_vectors_partition_attached('RDRA')`).Scan(&attached); read != nil {
				err = read
			}
			if attached {
				return
			}
		}
	})
	if err != nil {
		t.Fatalf("the index pass: %v", err)
	}
	requireDrained(t, db, "RDRA", 200)
	t.Logf("%d reads of meaning_vectors during the passes, the longest %s", reads, longest)
	if longest >= parentReaderWait {
		t.Fatalf("a read of meaning_vectors during the passes took %s, want under %s", longest, parentReaderWait)
	}
}

// A pass whose drain stopped attaches nothing, and a later pass drains and attaches: a row written
// into the default partition during the walk (by a trigger on the repair queue the walk writes)
// leaves the truncate undone, and that pass leaves the project's partition unattached and every
// row in the default partition. An attach after it would move every row under the partition's
// ACCESS EXCLUSIVE lock, in front of every reader of meaning_vectors, for up to its 1.9 s move
// bound: the attach's bounds are lifted, so such an attach would run to its end and attach. Once
// nothing writes the partition, the next pass drains it and attaches.
func TestAPassWhoseDrainStoppedAttachesNothing(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	withoutDefaultAutovacuum(t, db)
	liftMeaningVectorAttachBounds(db)
	execFixture(t, ctx, db, "seed STOP", `insert into projects (key, name, default_assignee) values ('STOP', 'Stopped', 'alice@d.example')`)
	staged := stageDefaultRows(t, db, "STOP", 1, 200, 100)
	// Only the walk queues a repair awaiting a partition; an attach's move queues none awaiting.
	execFixture(t, ctx, db, "write a row into the default partition with each repair the walk queues", `
		create function write_default_during_walk() returns trigger language plpgsql as $$
		begin
		  insert into public.meaning_vectors_default (project_key, kind, id, owner_id, author_kind, model, embedding)
		  select 'STOP', 'issue', 'STOP-1', 'STOP-1', 'user', 'late', embedding from public.meaning_vectors_default limit 1
		  on conflict do nothing;
		  return null;
		end $$;
		create trigger write_default_during_walk after insert on public.meaning_vectors_owner_repairs
		for each row when (new.awaiting_partition is not null) execute function write_default_during_walk()`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("the pass whose drain stops: %v", err)
	}
	var attached bool
	if err := db.Pool.QueryRow(ctx, `select public.meaning_vectors_partition_attached('STOP')`).Scan(&attached); err != nil {
		t.Fatal(err)
	}
	if left := defaultRows(t, db); attached || left != staged+1 {
		t.Fatalf("after the pass whose drain stopped STOP's partition is attached %t and the default partition holds %d rows; want unattached and the %d rows still there",
			attached, left, staged+1)
	}
	execFixture(t, ctx, db, "stop writing the default partition", `drop trigger write_default_during_walk on public.meaning_vectors_owner_repairs`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("the later pass: %v", err)
	}
	requireDrained(t, db, "STOP", 200)
}

// The drain's mark waits for a lock a vacuum of the default partition holds, as an autovacuum of
// newly written rows does, rather than being refused at once: a holder of SHARE UPDATE EXCLUSIVE,
// the vacuum's lock, that lets it go within the mark's 2 s lock_timeout delays the mark by that
// one try, and the mark then answers.
func TestTheDrainsMarkWaitsOutAVacuumLikeHolder(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(ctx, `lock table only public.meaning_vectors_default in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}
	const held = 500 * time.Millisecond
	release := time.AfterFunc(held, func() { _ = holder.Rollback(context.Background()) })
	defer release.Stop()
	started := time.Now()
	_, err = db.markMeaningVectorsDefaultWalk(ctx)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("the mark while a vacuum-like holder held the partition for %s: %v; want it to wait the holder out", held, err)
	}
	if took < held || took >= 2*time.Second {
		t.Fatalf("the mark took %s, want past the holder's %s and within one try's 2 s", took, held)
	}
}

// A write of meaning_vectors whose plan keeps the default partition, as meaning_vectors_sync's
// delete of the copy of a source whose owner is gone does, waits no more than parentWriterWait
// behind the drain's mark while the mark waits for a vacuum-like holder of the partition (SHARE
// UPDATE EXCLUSIVE, an autovacuum's lock, which PostgreSQL cancels for no test session): the mark's
// wait conflicts with no write's lock, where a SHARE request that waited would queue every such
// write behind it. Once the holder lets go with the write still open, the mark's SHARE NOWAIT meets
// the write and the try fails at once, with the SQLSTATE the drain tries again on, and a later try,
// after the write has committed, marks.
func TestAWriteOfMeaningVectorsWaitsMillisecondsBehindTheDrainsMark(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	const write = `delete from public.meaning_vectors where kind = 'issue' and id = 'WRIT-1'`
	writer := workerStore(t, db)
	explained, err := writer.Pool.Query(ctx, `explain (costs off) `+write)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := pgx.CollectRows(explained, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if keeps := regexp.MustCompile(`\bon meaning_vectors_default\b`); !keeps.MatchString(strings.Join(plan, "\n")) {
		t.Fatalf("the write's plan prunes the default partition, so it takes no lock of it:\n%s", strings.Join(plan, "\n"))
	}
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	var holderPID int32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `lock table only public.meaning_vectors_default in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}
	marker := workerStore(t, db)
	var markerPID int32
	if err := marker.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&markerPID); err != nil {
		t.Fatal(err)
	}
	type markAnswer struct {
		mark int64
		err  error
	}
	marked := make(chan markAnswer, 1)
	go func() {
		mark, err := marker.markMeaningVectorsDefaultWalk(ctx)
		marked <- markAnswer{mark, err}
	}()
	testwait.Until(t, "the mark's backend to wait behind the holder", func() (bool, bool) {
		select {
		case early := <-marked:
			t.Fatalf("the mark answered %d, %v while the holder held the partition; want it to wait for the holder", early.mark, early.err)
		default:
		}
		var waiting bool
		if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where pid = $1 and `+lockwaittest.WaitingOn("relation")+`
			and $2::int = any(pg_blocking_pids(pid)))`, markerPID, holderPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	tx, err := writer.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	started := time.Now()
	_, err = tx.Exec(ctx, write)
	waited := time.Since(started)
	t.Logf("the write of meaning_vectors while the mark waited for the holder took %s", waited)
	if err != nil || waited >= parentWriterWait {
		t.Fatalf("the write of meaning_vectors while the mark waited for the holder took %s, %v; want it to answer within %s", waited, err, parentWriterWait)
	}
	select {
	case early := <-marked:
		t.Fatalf("the mark answered %d, %v before the holder let go; want it still waiting", early.mark, early.err)
	default:
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	released := time.Now()
	refused := testwait.Receive(t, "the mark's try once the holder let go", marked)
	took := time.Since(released)
	t.Logf("with the write open, the mark's try answered %v %s after the holder let go", refused.err, took)
	if !IsLockNotAvailable(refused.err) || took >= parentWriterWait {
		t.Fatalf("with the write's transaction open, the mark's try answered %d, %v %s after the holder let go; want its SHARE NOWAIT refused at once (55P03), a try the drain tries again",
			refused.mark, refused.err, took)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if mark, err := marker.markMeaningVectorsDefaultWalk(ctx); err != nil || mark <= 0 {
		t.Fatalf("the try after the write committed answered %d, %v; want a mark", mark, err)
	}
}

// A default partition of meaningVectorsDefaultDrainPages pages, all its rows one project's, which
// the index pass leaves to the attach, is moved and scanned by the attach under the 1.9 s of its
// move and of ATTACH PARTITION's scan on production's storage cold, every page charged at
// pageCharge once the shared buffers are emptied: the size past which the pass drains the
// partition first is one an attach carries.
func TestAnAttachOfADefaultPartitionAtTheDrainSizeKeepsItsBoundCold(t *testing.T) {
	// Not parallel: it times the attach and empties the server's shared buffers before it
	// (pg_buffercache_evict_all), and the package's tests beside it would move both.
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	withoutDefaultAutovacuum(t, db)
	execFixture(t, ctx, db, "seed DRND", `insert into projects (key, name, default_assignee) values ('DRND', 'Drain size', 'alice@d.example')`)
	var staged int64
	for first := 1; defaultPartitionPages(t, db) < meaningVectorsDefaultDrainPages; first += 2 {
		staged += stageDefaultRows(t, db, "DRND", first, 2, 50)
	}
	pages := defaultPartitionPages(t, db)
	worker := workerStore(t, db)
	moveBound := meaningVectorsAttachMoveBound
	liftMeaningVectorAttachBounds(worker)
	attach, err := chargeColdStep(t, db, worker, "the attach of DRND", func() error {
		return worker.attachMeaningVectorPartition(ctx, "DRND", meaningVectorPartitionName("DRND"))
	})
	t.Logf("the attach of DRND moving %d rows out of a default partition of %d pages: %s elapsed, %d pages read, %s charged",
		staged, pages, attach.elapsed, attach.pages, attach.charged())
	if err != nil {
		t.Fatalf("the attach of DRND: %v", err)
	}
	if attach.charged() >= moveBound {
		t.Errorf("the attach of DRND took %s charged (%s elapsed, %d pages read), want under its %s statement bounds",
			attach.charged(), attach.elapsed, attach.pages, moveBound)
	}
	var attached bool
	var moved int64
	if err := db.Pool.QueryRow(ctx, `select public.meaning_vectors_partition_attached('DRND'), (select count(*) from meaning_vectors where project_key = 'DRND')`).
		Scan(&attached, &moved); err != nil || !attached || moved != staged {
		t.Fatalf("after the attach DRND's partition is attached %t and holds %d rows, %v; want attached and the %d staged", attached, moved, err, staged)
	}
}

// drainLivenessWriters and drainLivenessHold are the writes of vectors the recipe's meaning smoke
// runs beside a partition's attach (scripts/short-transactions.ts, MEANING_ATTACH_WRITERS and
// MEANING_ATTACH_HOLD_MS): each writer holds its write's transaction open 30 ms and begins the next
// at once, the writers begun 10 ms apart, so a write, and the sync of its copy, is always open.
const (
	drainLivenessWriters = 3
	drainLivenessHold    = 30 * time.Millisecond
)

// drainLivenessRows is how many copies the test stages in the default partition, each with a
// vector: far past meaningVectorsDefaultDrainPages, so the pass drains the partition rather than
// moving its rows in the attach, and its walk runs beside many of each writer's writes.
const drainLivenessRows = 50000

// drainLivenessAllowedPasses is how many index passes the drain and the attach may take beside the
// writes: one, since no write holds the default partition, so nothing refuses the mark's, the
// truncate's or the attach's NOWAIT lock, and each pass a refusal costs is a minute in production.
const drainLivenessAllowedPasses = 1

// drainLivenessPasses is the most index passes the test runs back to back while the writes run,
// so a run that is not attached within drainLivenessAllowedPasses logs how the passes after go:
// an hour of production's passes, one a minute.
const drainLivenessPasses = 60

// drainLivenessProbes is how many times the test tries the truncate's ACCESS EXCLUSIVE NOWAIT of
// the default partition, the lock each attach asks too, beside the writes: back to back, a few
// milliseconds each, they span dozens of the writers' 30 ms transactions.
const drainLivenessProbes = 200

// writeVectorHeld writes value into every place of owner's vector on writer, as the recipe's
// writer does (ATTACH_EMBEDDING_WRITE), in a transaction it holds open drainLivenessHold before
// its commit.
func writeVectorHeld(ctx context.Context, writer *Store, owner string, value float32) error {
	tx, err := writer.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	tag, err := tx.Exec(ctx, `update public.embeddings set embedding = array_fill($2::real, array[1536])::public.vector(1536),
		model = 'test', embedded_hash = content_hash, embedded_at = now() where kind = 'issue' and id = $1`, owner, value)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("the write of %s's vector wrote %d rows, want 1", owner, tag.RowsAffected())
	}
	if _, err := tx.Exec(ctx, `select pg_sleep($1)`, drainLivenessHold.Seconds()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// While the recipe's writers write the vectors of an attached project's sources, a write and the
// sync of its copy always open, and every connection runs plan_cache_mode = force_generic_plan for
// the role, the index pass drains LIVE's copies from the default partition and attaches LIVE's
// partition in its first pass: meaning_vectors_sync plans its statements with their values
// (force_custom_plan), so a write locks its own project's partition and not the default one, and
// the drain's mark (SHARE NOWAIT), its truncate and the attach (ACCESS EXCLUSIVE NOWAIT) meet no
// write. The truncate's lock, tried again and again beside the writes after the passes, is never
// refused. Under the sync's generic form every write holds the default partition ROW EXCLUSIVE to
// its commit, and the mark's tries meet one pass after pass. The test logs each pass, the
// refusals, the drain's time and batches, and the plan of the walk's statement as the role's
// setting plans it.
func TestTheDrainFinishesInOnePassBesideVectorWritesUnderGenericPlans(t *testing.T) {
	// Not parallel: it reads the records the default logger is sent (logtest.SetDefault).
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	withoutDefaultAutovacuum(t, db)
	// The attach's statement bounds are lifted so the attach runs to its end on a slow test machine;
	// its locks stay NOWAIT and its other tries 1 ms.
	liftMeaningVectorAttachBounds(db)
	owners := []string{"LABL-1", "LABL-2", "LABL-3"}
	execFixture(t, ctx, db, "seed LIVE and two more issues of LABL", `
		insert into projects (key, name, default_assignee) values ('LIVE', 'Live', 'alice@d.example');
		insert into issues (key, project_key, number, title, created_by, rank) values
		  ('LABL-2', 'LABL', 2, 'A second issue', '{"kind":"user","id":"alice"}', '00000002'),
		  ('LABL-3', 'LABL', 3, 'A third issue', '{"kind":"user","id":"alice"}', '00000003')`)
	for _, owner := range owners {
		execFixture(t, ctx, db, "the text of "+owner, `select embeddings_enqueue('issue', $1::text, 'The text of ' || $1::text)`, owner)
	}
	execFixture(t, ctx, db, "the writers' first vectors", `update embeddings set embedding = array_fill(0.01::real, array[1536])::vector(1536),
		model = 'test', embedded_hash = content_hash, embedded_at = now() where kind = 'issue' and id = any($1)`, owners)
	documents := drainLivenessRows / 100
	staged := stageDefaultRows(t, db, "LIVE", 1, documents, 100)
	if rest := drainLivenessRows % 100; rest != 0 {
		documents++
		staged += stageDefaultRows(t, db, "LIVE", documents, 1, rest)
	}
	execFixture(t, ctx, db, "the planner's statistics", `analyze meaning_vectors_default`)
	pages := defaultPartitionPages(t, db)
	forceGenericPlans(t, db)
	for _, function := range []string{"meaning_vectors_sync(text, text, text)", "meaning_vectors_embedding_delete_stmt()", "meaning_vectors_embedding_clear_stmt()",
		"meaning_vectors_repair_owner_batch(text, text, text, text, integer)", "meaning_vectors_repair_owner(text, text)"} {
		execFixture(t, ctx, db, "ctl-11: the generic form of "+function, `alter function `+function+` reset plan_cache_mode`)
	}
	passer := genericPlanStore(t, db)
	writers := make([]*Store, len(owners))
	for index := range owners {
		writers[index] = genericPlanStore(t, db)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)

	var stop atomic.Bool
	var longest atomic.Int64
	written := make([]atomic.Int64, len(owners))
	var writing sync.WaitGroup
	stopWriters := func() {
		stop.Store(true)
		writing.Wait()
	}
	t.Cleanup(stopWriters)
	for index, owner := range owners {
		writing.Add(1)
		go func() {
			defer writing.Done()
			if _, err := writers[index].Pool.Exec(ctx, `select pg_sleep($1)`, (time.Duration(index) * drainLivenessHold / drainLivenessWriters).Seconds()); err != nil {
				t.Errorf("start the writer of %s: %v", owner, err)
				return
			}
			for n := 0; !stop.Load(); n++ {
				started := time.Now()
				if err := writeVectorHeld(ctx, writers[index], owner, float32(n%100+1)/1000); err != nil {
					t.Errorf("a write of %s's vector: %v", owner, err)
					return
				}
				written[index].Add(1)
				for took := int64(time.Since(started)); ; {
					was := longest.Load()
					if took <= was || longest.CompareAndSwap(was, took) {
						break
					}
				}
			}
		}()
	}
	testwait.Until(t, "each writer's first write to commit", func() (bool, bool) {
		for index := range owners {
			if written[index].Load() == 0 {
				return false, false
			}
		}
		return true, true
	})

	type passReading struct {
		took   time.Duration
		writes []int64
	}
	var passes []passReading
	attachedIn := 0
	for pass := 1; pass <= drainLivenessPasses && attachedIn == 0; pass++ {
		before := make([]int64, len(owners))
		for index := range owners {
			before[index] = written[index].Load()
		}
		started := time.Now()
		if err := passer.EnsureMeaningVectorPartitions(ctx); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		reading := passReading{took: time.Since(started)}
		for index := range owners {
			reading.writes = append(reading.writes, written[index].Load()-before[index])
		}
		passes = append(passes, reading)
		var attached bool
		if err := db.Pool.QueryRow(ctx, `select public.meaning_vectors_partition_attached('LIVE')`).Scan(&attached); err != nil {
			t.Fatal(err)
		}
		if attached {
			attachedIn = pass
		}
	}
	refused := 0
	for range drainLivenessProbes {
		if _, err := passer.truncateMeaningVectorsDefault(ctx, 0); IsLockNotAvailable(err) {
			refused++
		} else if err != nil {
			t.Fatalf("a try of the truncate's lock beside the writes: %v", err)
		}
	}
	stopWriters()

	var markStops, truncateRefusals, attachRefusals int
	var drained []slog.Record
	stops := map[string]int{}
	var bounds []string
	for _, record := range records.Records() {
		switch record.Message {
		case meaningVectorsDefaultDrainedLine:
			drained = append(drained, record)
		case meaningVectorsDefaultDrainStoppedLine:
			step, reason := loggedAttr(t, record, "step").String(), loggedAttr(t, record, "reason").String()
			stops[step+": "+reason]++
			switch {
			case step == "mark of its walk":
				markStops++
			case step == "truncate" && reason == "a lock another transaction holds":
				truncateRefusals++
			}
		case meaningVectorsDefaultDrainPassedBoundLine:
			bounds = append(bounds, loggedAttr(t, record, "step").String()+" "+loggedAttr(t, record, "code").String())
		case MeaningVectorOwnerBusy:
			if loggedAttr(t, record, "site").String() == "attach" && loggedAttr(t, record, "owner").String() == "LIVE" {
				attachRefusals++
			}
		}
	}
	var total int64
	for index := range owners {
		total += written[index].Load()
	}
	t.Logf("%d copies of LIVE in %d pages of the default partition, %d writers each holding its write's transaction %s: %d passes back to back, LIVE attached in pass %d (0: in none); passes stopped at the mark %d, truncates refused %d, attaches refused %d; stops %v; bounds passed %v; the truncate's lock refused %d of %d tries beside the writes; %d writes, the longest %s",
		staged, pages, drainLivenessWriters, drainLivenessHold, len(passes), attachedIn, markStops, truncateRefusals, attachRefusals, stops, bounds,
		refused, drainLivenessProbes, total, time.Duration(longest.Load()))
	for pass, reading := range passes {
		t.Logf("pass %d: %s, each writer's writes during it %v", pass+1, reading.took, reading.writes)
	}
	for _, line := range drained {
		t.Logf("drained: %d rows in %d batches, %s", loggedAttr(t, line, "rows").Int64(), loggedAttr(t, line, "batches").Int64(), loggedAttr(t, line, "duration").Duration())
	}
	// The read is sent unprepared, so it is not among the prepared statements it reads.
	var walk string
	var genericPlans, customPlans int64
	switch err := passer.Pool.QueryRow(ctx, `select statement, generic_plans, custom_plans from pg_prepared_statements
		where statement like '%meaning_vectors_owner_repairs (kind, owner_id, awaiting_partition)%'`, pgx.QueryExecModeSimpleProtocol).
		Scan(&walk, &genericPlans, &customPlans); {
	case err == nil:
		if _, err := passer.Pool.Exec(ctx, `prepare drain_walk as `+walk); err != nil {
			t.Fatal(err)
		}
		explained, err := passer.Pool.Query(ctx, `explain (costs off) execute drain_walk('', '', '', 1000, '')`)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := pgx.CollectRows(explained, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("the walk's statement ran under %d generic and %d custom plans; the plan the role's setting gives it:\n%s", genericPlans, customPlans, strings.Join(plan, "\n"))
	case errors.Is(err, pgx.ErrNoRows):
		t.Logf("the walk's statement never ran")
	default:
		t.Fatal(err)
	}

	var drainedRows int64
	if len(drained) == 1 {
		drainedRows = loggedAttr(t, drained[0], "rows").Int64()
	}
	if attachedIn < 1 || attachedIn > drainLivenessAllowedPasses || drainedRows != staged {
		t.Errorf("LIVE's partition was attached in pass %d of %d (0: in none), with %d drains logged and %d rows drained; want the drain of the %d copies and the attach within %d pass(es)",
			attachedIn, len(passes), len(drained), drainedRows, staged, drainLivenessAllowedPasses)
	}
	if refused != 0 {
		t.Errorf("the truncate's lock of the default partition, tried %d times beside the writes, was refused %d times; want never, since no write holds the partition",
			drainLivenessProbes, refused)
	}
	if attachedIn >= 1 {
		for index, owner := range owners {
			var during int64
			for _, reading := range passes[:attachedIn] {
				during += reading.writes[index]
			}
			if during == 0 {
				t.Errorf("the writer of %s committed no write during the passes up to the attach, so the drain ran beside none of its writes", owner)
			}
		}
		requireDrained(t, db, "LIVE", documents)
	}
}
