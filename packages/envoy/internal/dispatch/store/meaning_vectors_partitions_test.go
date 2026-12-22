package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeaningVectorProjectRecreateAfterReset(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(statement string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`insert into projects (key,name,default_assignee) values ('MVRESET','Reset','alice@example.test')`)
	// A partition outlives resetDatabase's truncation, regardless of who created it.
	exec(`create table if not exists public.meaning_vectors_p_mvreset partition of public.meaning_vectors for values in ('MVRESET')`)
	exec(`truncate public.projects cascade`)
	exec(`insert into projects (key,name,default_assignee) values ('MVRESET','Reset','alice@example.test')`)
}

func TestMeaningVectorProjectCreateTakesNoParentLock(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "production", true: "old DDL lock control"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			if control {
				if _, err := db.Pool.Exec(ctx, `create function public.test_project_parent_lock() returns trigger language plpgsql as $$ begin lock table public.meaning_vectors in access exclusive mode; return new; end $$; create trigger test_project_parent_lock after insert on public.projects for each row execute function public.test_project_parent_lock()`); err != nil {
					t.Fatal(err)
				}
			}
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Exec(ctx, `insert into projects (key,name,default_assignee) values ('MVLOCK','Lock','alice@example.test')`); err != nil {
				t.Fatal(err)
			}
			var held bool
			if err := tx.QueryRow(ctx, `select exists(select 1 from pg_locks where pid=pg_backend_pid() and relation='public.meaning_vectors'::regclass and granted)`).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if held != control {
				t.Fatalf("control=%t: project creation holds a meaning_vectors lock=%t", control, held)
			}
		})
	}
}

func TestMeaningVectorPartitionMovesDefaultRowsAndIsIdempotent(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values ('MVMOVE','Move','alice@example.test');
		insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,model,embedding)
		values ('MVMOVE','issue','MVMOVE-1','MVMOVE-1','user','test',
		  ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536))`); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := db.Pool.QueryRow(ctx, `select tableoid::regclass::text from meaning_vectors where project_key='MVMOVE'`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if before != "meaning_vectors_default" {
		t.Fatalf("control: before the maintenance pass the row is in %s, want default", before)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("second maintenance pass is not idempotent: %v", err)
	}
	var after string
	var count int
	if err := db.Pool.QueryRow(ctx, `select min(tableoid::regclass::text), count(*) from meaning_vectors where project_key='MVMOVE'`).Scan(&after, &count); err != nil {
		t.Fatal(err)
	}
	if after != "meaning_vectors_p_mvmove" || count != 1 {
		t.Fatalf("after maintenance partition=%s rows=%d", after, count)
	}
	var cleanupDisabled bool
	if err := db.Pool.QueryRow(ctx, `select coalesce(reloptions @> array['vacuum_index_cleanup=off'], false)
		from pg_class where oid='meaning_vectors_p_mvmove'::regclass`).Scan(&cleanupDisabled); err != nil || cleanupDisabled {
		t.Fatalf("new partition disables index cleanup=%t, error=%v; maintenance owns the setting", cleanupDisabled, err)
	}
}

func TestMeaningVectorOrphanPartitionDoesNotStopOtherBuilds(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values ('MVDROP','Drop','alice@example.test')`); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `delete from projects where key='MVDROP'`); err != nil {
		t.Fatal(err)
	}
	var orphan bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('public.meaning_vectors_p_mvdrop') is not null`).Scan(&orphan); err != nil || !orphan {
		t.Fatalf("control: orphan partition exists=%t, error=%v", orphan, err)
	}
	built, err := db.BuildMeaningVectorIndexes(ctx)
	if err != nil {
		t.Fatalf("an orphan partition stopped builds: %v", err)
	}
	var ready bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('public.meaning_vectors_p_labl_hnsw') is not null`).Scan(&ready); err != nil || !ready {
		t.Fatalf("other project's index ready=%t, built=%v, error=%v", ready, built, err)
	}
}

//nolint:paralleltest // it replaces the process-wide logger to check per-project errors.
func TestMeaningVectorPartitionFailureDoesNotStopLaterAttachOrBuild(t *testing.T) {
	db := openLabelTestStore(t)
	ctx := context.Background()
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values
		('MVAA','Bad','alice@example.test'), ('MVAB','Also bad','alice@example.test'),
		('MVZZ','Good','alice@example.test');
		create table public.meaning_vectors_p_mvaa (unrelated integer);
		create table public.meaning_vectors_p_mvab (unrelated integer);
		update meaning_vectors_fill set done=true, paused=false, requires_backup=false`); err != nil {
		t.Fatal(err)
	}
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))

	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("per-project attach errors must not abort maintenance: %v", err)
	}
	var attached bool
	if err := db.Pool.QueryRow(ctx, `select exists(select 1 from pg_inherits
		where inhparent='public.meaning_vectors'::regclass
		and inhrelid='public.meaning_vectors_p_mvzz'::regclass)`).Scan(&attached); err != nil || !attached {
		t.Fatalf("later project attached=%t, error=%v", attached, err)
	}
	assertMeaningVectorPartitionLog(t, logs.String(), "MVAA", "ERROR")
	assertMeaningVectorPartitionLog(t, logs.String(), "MVAB", "ERROR")

	built, err := db.BuildMeaningVectorIndexes(ctx)
	if err != nil {
		t.Fatalf("partition errors stopped index build: %v", err)
	}
	var ready bool
	if err := db.Pool.QueryRow(ctx, `select exists(select 1 from pg_index
		where indexrelid=to_regclass('public.meaning_vectors_p_mvzz_hnsw')
		and indisvalid and indisready and indislive)`).Scan(&ready); err != nil || !ready {
		t.Fatalf("later project index ready=%t, built=%v, error=%v", ready, built, err)
	}
}

//nolint:paralleltest // it replaces the process-wide logger to check the lock-timeout level.
func TestMeaningVectorPartitionLockTimeoutIsInformational(t *testing.T) {
	db := openLabelTestStore(t)
	ctx := context.Background()
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values
		('MVTIME1','One','alice@example.test'), ('MVTIME2','Two','alice@example.test')`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `lock table public.meaning_vectors_default in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("lock timeout must not abort maintenance: %v", err)
	}
	assertMeaningVectorPartitionLog(t, logs.String(), "MVTIME1", "INFO")
	assertMeaningVectorPartitionLog(t, logs.String(), "MVTIME2", "INFO")
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	var attached bool
	if err := db.Pool.QueryRow(ctx, `select exists(select 1 from pg_inherits
		where inhparent='public.meaning_vectors'::regclass
		and inhrelid='public.meaning_vectors_p_mvtime2'::regclass)`).Scan(&attached); err != nil || !attached {
		t.Fatalf("partition attached after lock release=%t, error=%v", attached, err)
	}
}

type cancelOnPartitionLog struct {
	logtest.Buffer
	cancel context.CancelFunc
}

func (w *cancelOnPartitionLog) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	w.cancel()
	return n, err
}

//nolint:paralleltest // it replaces the process-wide logger to cancel after the first failure.
func TestMeaningVectorPartitionCancellationStopsLaterProjects(t *testing.T) {
	db := openLabelTestStore(t)
	ctx := context.Background()
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values
		('MVCA','Bad','alice@example.test'), ('MVCB','Also bad','alice@example.test'),
		('MVCZ','Good','alice@example.test');
		create table public.meaning_vectors_p_mvca (unrelated integer);
		create table public.meaning_vectors_p_mvcb (unrelated integer)`); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	logs := &cancelOnPartitionLog{cancel: cancel}
	logtest.SetDefault(t, slog.NewJSONHandler(logs, nil))

	err := db.EnsureMeaningVectorPartitions(cancelled)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("maintenance after cancellation: got %v, want context.Canceled", err)
	}
	assertMeaningVectorPartitionLog(t, logs.String(), "MVCA", "ERROR")
	if strings.Contains(logs.String(), `"project":"MVCB"`) || strings.Contains(logs.String(), `"project":"MVCZ"`) {
		t.Fatalf("maintenance logged later projects after cancellation: %s", logs.String())
	}
	var attached bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('public.meaning_vectors_p_mvcz') is not null`).Scan(&attached); err != nil || attached {
		t.Fatalf("later partition created=%t, error=%v", attached, err)
	}
}

func assertMeaningVectorPartitionLog(t *testing.T, output, project, level string) {
	t.Helper()
	found := false
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		var record struct {
			Level   string `json:"level"`
			Project string `json:"project"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log %q: %v", line, err)
		}
		if record.Project == project {
			if record.Level != level {
				t.Fatalf("project %s log level=%s, want %s: %s", project, record.Level, level, output)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("no log for project %s: %s", project, output)
	}
}

// An attach's statements each run under a bound, so its transaction, which holds the default
// partition ACCESS EXCLUSIVE, ends within 5 s. A trigger on the default partition's deletes makes
// the move of the project's three rows take 3 s, as a large backlog a release before 20261216010614
// left would: the move ends at its 1.9 s bound, the attach rolls back, its transaction open under
// 5 s, and logs the project, the move, its timeout and bound and the three rows, which stay in the
// default partition. The next pass, the move fast again, attaches the partition and logs it with the
// three rows it moved.
func TestAMeaningVectorPartitionAttachPastItsBoundRollsBackWithinItAndLeavesItsRowsInTheDefaultPartition(t *testing.T) {
	// Not parallel: it reads the attach's line through the default logger (logtest.SetDefault).
	db := openLabelTestStore(t)
	setMeaningVectorAttachBounds(db, meaningVectorsAttachStepBound, meaningVectorsAttachMoveBound, meaningVectorsAttachTransactionBound)
	ctx := testwait.Context(t)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`insert into projects (key,name,default_assignee) values ('MVBND','Bound','alice@example.test')`,
		`insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,model,embedding)
			select 'MVBND','issue','MVBND-' || n,'MVBND-' || n,'user','test',
			  ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536) from generate_series(1, 3) n`,
		`create function slow_default_delete() returns trigger language plpgsql as $$ begin perform pg_sleep(1); return old; end $$`,
		`create trigger slow_default_delete before delete on meaning_vectors_default for each row execute function slow_default_delete()`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	stop := oldestTransaction(t, db)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if oldest := stop(); oldest >= 5*time.Second {
		t.Errorf("the attach's transaction stayed open %s, want under 5 s", oldest)
	}
	passed := loggedLines(records, meaningVectorsAttachPassedBoundLine)
	if len(passed) != 1 {
		t.Fatalf("the pass logged %d attaches past their bound, want one", len(passed))
	}
	project, statement := loggedAttr(t, passed[0], "project").String(), loggedAttr(t, passed[0], "statement").String()
	timeout, bound, rows := loggedAttr(t, passed[0], "timeout").String(), loggedAttr(t, passed[0], "bound").String(), loggedAttr(t, passed[0], "rows").Int64()
	if project != "MVBND" || statement != "move of the project's rows" || timeout != "statement_timeout" || bound != "1.9s" || rows != 3 {
		t.Errorf("the attach logged project %s, statement %q, timeout %s, bound %s and %d rows; want MVBND, the move, statement_timeout, 1.9s and 3", project, statement, timeout, bound, rows)
	}
	var where string
	var count int
	if err := db.Pool.QueryRow(ctx, `select min(tableoid::regclass::text), count(*) from meaning_vectors where project_key = 'MVBND'`).Scan(&where, &count); err != nil {
		t.Fatal(err)
	}
	if where != "meaning_vectors_default" || count != 3 {
		t.Fatalf("after the rolled-back attach the project's %d rows are in %s, want its 3 in the default partition", count, where)
	}
	if _, err := db.Pool.Exec(ctx, `drop trigger slow_default_delete on meaning_vectors_default`); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `select min(tableoid::regclass::text), count(*) from meaning_vectors where project_key = 'MVBND'`).Scan(&where, &count); err != nil {
		t.Fatal(err)
	}
	if where != "meaning_vectors_p_mvbnd" || count != 3 {
		t.Fatalf("after the next pass the project's %d rows are in %s, want its 3 in its own partition", count, where)
	}
	attached := loggedLines(records, meaningVectorsAttachedLine)
	if len(attached) != 1 || loggedAttr(t, attached[0], "project").String() != "MVBND" || loggedAttr(t, attached[0], "rows").Int64() != 3 {
		t.Fatalf("the passes logged %d attaches, want one of MVBND moving its 3 rows", len(attached))
	}
	if passed := loggedLines(records, meaningVectorsAttachPassedBoundLine); len(passed) != 1 {
		t.Fatalf("the passes logged %d attaches past their bound, want the first alone", len(passed))
	}
}

// While writers of a new project overlap with no gap between them, and owner repairs run beside
// them, its attach lands on its first pass and the writes go on into its partition. The writers
// are one chain on two connections (writeMeaningVectorChain): each transaction gives an issue of
// MVGRO a vector, and the next begins and writes before it commits, so a write is open at every
// moment. A repair loop queues each of LABL's 21 issues not queued already and runs a pass, every
// 10 ms, so repair batches run throughout. Before 20261216010614 each write held the default
// partition ROW EXCLUSIVE to its commit and every attach's NOWAIT was refused; the control is that
// release's sync. The test requires the attach on its one pass, the chain still writing once it
// landed, and a write copied into the partition by the chain itself, and logs the figures. Once
// the chain and the loop stop and the repair has run, every vector the chain wrote is in the
// partition once, the default partition holds none, and no transaction stayed open 5 s or more.
func TestAMeaningVectorPartitionAttachLandsWhileWritersOverlapWithNoGap(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	const issues = 400
	execFixture(t, ctx, db, "seed a project with no partition, and LABL issues for the repairs beside", fmt.Sprintf(`
		insert into projects (key, name, default_assignee) values ('MVGRO', 'Grow', 'alice@example.test');
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'MVGRO-' || n, 'MVGRO', n, 'Grow ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(1, %d) n;
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'LABL-' || n, 'LABL', n, 'Repaired ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(2, 21) n;
		update embeddings set embedding = ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector,
		  model = 'test', embedded_at = now() where kind = 'issue' and id like 'LABL-%%'`, issues))
	stop := oldestTransaction(t, db)
	writing, stopWriting := context.WithCancel(ctx)
	defer stopWriting()
	var written atomic.Int64
	chained := make(chan error, 1)
	go func() { chained <- writeMeaningVectorChain(writing, db, "MVGRO", issues, &written) }()
	repairing, stopRepairing := context.WithCancel(ctx)
	defer stopRepairing()
	var repairPasses, repairedOwners atomic.Int64
	repaired := make(chan error, 1)
	go func() {
		for repairing.Err() == nil {
			if _, err := db.Pool.Exec(repairing, `insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at)
				select 'issue', i.key, clock_timestamp() from issues i
				 where i.project_key = 'LABL'
				   and not exists (select 1 from meaning_vectors_owner_repairs q where q.kind = 'issue' and q.owner_id = i.key)`); err != nil {
				if repairing.Err() == nil {
					repaired <- err
					return
				}
				break
			}
			n, err := RepairMeaningVectorOwners(repairing, db.Pool, MeaningVectorOwnerRepairBatch, DefaultMeaningVectorOwnerRepairCopies)
			if err != nil && repairing.Err() == nil {
				repaired <- err
				return
			}
			repairPasses.Add(1)
			repairedOwners.Add(int64(n))
			select {
			case <-repairing.Done():
			case <-time.After(10 * time.Millisecond):
			}
		}
		repaired <- nil
	}()
	testwait.Eventually(t, "the chain to commit 20 writes and the repairs to run", func() bool {
		return written.Load() >= 20 && repairedOwners.Load() > 0
	})
	started := time.Now()
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("the attach's pass: %v", err)
	}
	took := time.Since(started)
	var attached bool
	if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_inherits where inhrelid = to_regclass('public.meaning_vectors_p_mvgro'))`).Scan(&attached); err != nil {
		t.Fatal(err)
	}
	landed, landedRepairs := written.Load(), repairedOwners.Load()
	if attached {
		testwait.Eventually(t, "the chain to copy a vector into the attached partition", func() bool {
			var copies int
			return db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_p_mvgro`).Scan(&copies) == nil && copies > 0
		})
	}
	stopWriting()
	if err := testwait.Receive(t, "the chain to stop", chained); err != nil {
		t.Fatalf("the chain's write %d: %v", written.Load()+1, err)
	}
	stopRepairing()
	if err := testwait.Receive(t, "the repair loop to stop", repaired); err != nil {
		t.Fatalf("a repair pass beside the chain: %v", err)
	}
	total := written.Load()
	oldest := stop()
	if !attached {
		t.Fatalf("the attach did not land on its pass while the chain wrote %d vectors and %d repair passes repaired %d owners", total, repairPasses.Load(), repairedOwners.Load())
	}
	if total <= landed {
		t.Fatalf("the chain committed %d writes, none after the attach landed at its %dth, want writes still running then", total, landed)
	}
	t.Logf("the attach landed on its one pass, %s, after %d of the chain's writes and %d owners repaired beside it; the chain wrote %d in all, and %d repair passes beside it repaired %d owners; the oldest transaction was open %s",
		took, landed, landedRepairs, total, repairPasses.Load(), repairedOwners.Load(), oldest)
	for range 10 {
		var queued int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs`).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		if queued == 0 {
			break
		}
		if _, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch, DefaultMeaningVectorOwnerRepairCopies); err != nil {
			t.Fatal(err)
		}
	}
	var sources, copies, inPartition, inDefault int
	if err := db.Pool.QueryRow(ctx, `select
		(select count(*) from embeddings where kind = 'issue' and id like 'MVGRO-%' and embedding is not null),
		(select count(*) from meaning_vectors where kind = 'issue' and id like 'MVGRO-%'),
		(select count(*) from meaning_vectors_p_mvgro),
		(select count(*) from only meaning_vectors_default where project_key = 'MVGRO')`).Scan(&sources, &copies, &inPartition, &inDefault); err != nil {
		t.Fatal(err)
	}
	if sources == 0 || copies != sources || inPartition != sources || inDefault != 0 {
		t.Fatalf("once the repair ran, %d sources hold a vector and have %d copies, %d in the partition and %d in the default partition; want one each, in the partition", sources, copies, inPartition, inDefault)
	}
	if oldest >= 5*time.Second {
		t.Errorf("a transaction stayed open %s while the project was written and attached, want under 5 s", oldest)
	}
}

// writeMeaningVectorChain gives the issues project-1 to project-issues vectors, in turn and again
// from the first, until ctx ends, each in a transaction of its own on one of two connections: the
// next transaction begins and writes before the last one commits, so a write is open at every
// moment. written counts the committed transactions. It answers nil once ctx ends.
func writeMeaningVectorChain(ctx context.Context, db *Store, project string, issues int, written *atomic.Int64) error {
	var conns [2]*pgxpool.Conn
	for i := range conns {
		conn, err := db.Pool.Acquire(ctx)
		if err != nil {
			return err
		}
		defer conn.Release()
		conns[i] = conn
	}
	write := func(conn *pgxpool.Conn, n int) (pgx.Tx, error) {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `update embeddings set embedding = ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector,
			model = 'test', embedded_at = now() where kind = 'issue' and id = $1`, fmt.Sprintf("%s-%d", project, n%issues+1)); err != nil {
			_ = tx.Rollback(context.Background())
			return nil, err
		}
		return tx, nil
	}
	open, err := write(conns[0], 0)
	for n := 1; err == nil; n++ {
		var next pgx.Tx
		if next, err = write(conns[n%2], n); err != nil {
			_ = open.Rollback(context.Background())
			break
		}
		if err = open.Commit(ctx); err != nil {
			_ = next.Rollback(context.Background())
			break
		}
		written.Add(1)
		open = next
	}
	if ctx.Err() != nil {
		return nil
	}
	return err
}
