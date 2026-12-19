package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// oweProbe is a transaction of TestTwoCommitsThatOweTwoIssuesInOppositeOrderBothCommit: its name
// in the test's failures, the transaction, and its backend.
type oweProbe struct {
	name string
	tx   pgx.Tx
	pid  uint32
}

// lockWaitsNamed names each lock backend pid waits for, by its type and mode, and the backends
// that block it (pg_blocking_pids), each by its name in names where it has one; the empty text
// where it waits for none. It reads pg_locks and pg_stat_activity through the pool, outside any
// transaction, so each read is fresh, and only for a backend of this test's database.
func lockWaitsNamed(t *testing.T, database *store.Store, pid uint32, names map[uint32]string) string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select l.locktype, l.mode, pg_blocking_pids(l.pid)
		from pg_locks l join pg_stat_activity a on a.pid = l.pid
		where l.pid = $1 and not l.granted and a.datname = current_database()`, pid)
	if err != nil {
		t.Fatalf("read what backend %d waits for: %v", pid, err)
	}
	var waits []string
	for rows.Next() {
		var locktype, mode string
		var blockers []int32
		if err := rows.Scan(&locktype, &mode, &blockers); err != nil {
			t.Fatalf("read what backend %d waits for: %v", pid, err)
		}
		by := make([]string, len(blockers))
		for index, blocker := range blockers {
			by[index] = names[uint32(blocker)]
			if by[index] == "" {
				by[index] = fmt.Sprintf("backend %d", blocker)
			}
		}
		waits = append(waits, fmt.Sprintf("%s %s, blocked by %s", locktype, mode, strings.Join(by, " and ")))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read what backend %d waits for: %v", pid, err)
	}
	return strings.Join(waits, "; ")
}

// Two transactions that owe two uncounted issues in opposite order both commit, and no owe waits:
// neither on the other's owed row, as the speculative insert of a unique key waits on an
// uncommitted row of the same key, nor on the issue's row, as a foreign key's check takes it in
// KEY SHARE mode against a writer that holds it FOR UPDATE.
//
// A version insert takes its issue's row FOR NO KEY UPDATE in an immediate trigger
// (0140_issue_embedding_spec, 20261209083726_primary_version_issue_lock_order), so two version
// writes of two issues in opposite order would wait on the issue rows whatever the owed table is.
// The fixture therefore isolates the owe: a scratch table with an artifact_id column, whose
// deferred constraint trigger runs task_progress_owe(), which resolves the id to the primary
// document's issue as it does for a version, and each transaction sets that trigger immediate, so
// each insert owes its issue within its own statement. T1 owes A, T2 owes B, T1 owes B and T2 owes
// A; then a third transaction holds issue C's row FOR UPDATE while T3 owes C. Each step must
// answer before its backend waits on any lock, read from pg_locks and pg_blocking_pids, and a wait
// is named by its lock and the transaction that blocks it. This promises no freedom from every
// wait: each transaction that owes an issue still notifies at its commit, and so takes the lock
// every notifying commit takes there.
//
// Control: with the owed table of one row per issue, its key unique and the owe an insert `on
// conflict do nothing`, and a foreign key to issues, T1's owe of B waits on T2's transaction, T2's
// owe of A then ends one of the two with 40P01, and T3's owe of C waits on the holder of C's row:
// the test fails naming each.
func TestTwoCommitsThatOweTwoIssuesInOppositeOrderBothCommit(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	keys := seedUncountedIssues(t, database, oneOfTwo, oneOfTwo, oneOfTwo)
	a, b, c := keys[0], keys[1], keys[2]
	specs := map[string]string{}
	for _, key := range keys {
		specs[key] = primaryDocumentOf(t, database, key)
	}
	if _, err := database.Pool.Exec(ctx, `
		delete from task_progress_owed;
		create table owe_probe (artifact_id uuid not null);
		create constraint trigger owe_probe_owes after insert on owe_probe
			deferrable initially deferred for each row execute function task_progress_owe()`); err != nil {
		t.Fatalf("make the fixture that owes an issue alone: %v", err)
	}
	names := map[uint32]string{}
	begin := func(name string) *oweProbe {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
		if _, err := tx.Exec(ctx, `set constraints owe_probe_owes immediate`); err != nil {
			t.Fatalf("%s: make the owe immediate: %v", name, err)
		}
		probe := &oweProbe{name: name, tx: tx, pid: tx.Conn().PgConn().PID()}
		names[probe.pid] = name
		return probe
	}
	// pending holds the answer of each step that waited, which a later step or a commit ends.
	var pending []<-chan error
	var whats []string
	owe := func(probe *oweProbe, key string) {
		t.Helper()
		what := fmt.Sprintf("%s's owe of %s", probe.name, key)
		answered := make(chan error, 1)
		go func() {
			_, err := probe.tx.Exec(ctx, `insert into owe_probe (artifact_id) values ($1::uuid)`, specs[key])
			answered <- err
		}()
		var err error
		done := false
		waits := testwait.Until(t, what+" to answer or to wait on a lock", func() (string, bool) {
			select {
			case err = <-answered:
				done = true
				return "answered", true
			default:
			}
			waits := lockWaitsNamed(t, database, probe.pid, names)
			return waits, waits != ""
		})
		if !done {
			t.Errorf("%s waits: %s", what, waits)
			pending, whats = append(pending, answered), append(whats, what)
			return
		}
		if err != nil {
			t.Errorf("%s failed (SQLSTATE %q): %v", what, pgErrorCode(err), err)
		}
	}
	settle := func() {
		t.Helper()
		for index, answered := range pending {
			if err := testwait.Receive(t, whats[index]+", which waited, to answer", answered); err != nil {
				t.Errorf("%s, which waited, failed (SQLSTATE %q): %v", whats[index], pgErrorCode(err), err)
			}
		}
		pending, whats = nil, nil
	}
	commit := func(probe *oweProbe) {
		t.Helper()
		if err := probe.tx.Commit(ctx); err != nil {
			t.Errorf("%s did not commit (SQLSTATE %q): %v", probe.name, pgErrorCode(err), err)
		}
	}

	t1, t2 := begin("T1"), begin("T2")
	owe(t1, a)
	owe(t2, b)
	owe(t1, b)
	owe(t2, a)
	settle()
	commit(t1)
	commit(t2)

	holder := begin("the holder of " + c + "'s row")
	if _, err := holder.tx.Exec(ctx, `select 1 from issues where key = $1 for update`, c); err != nil {
		t.Fatalf("hold %s's row: %v", c, err)
	}
	t3 := begin("T3")
	owe(t3, c)
	if err := holder.tx.Rollback(ctx); err != nil {
		t.Fatalf("release %s's row: %v", c, err)
	}
	settle()
	commit(t3)

	rows, err := database.Pool.Query(ctx, `select issue_key || '=' || count(*) from task_progress_owed group by issue_key order by issue_key`)
	if err != nil {
		t.Fatalf("count the owed rows: %v", err)
	}
	counts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("count the owed rows: %v", err)
	}
	if want := []string{a + "=2", b + "=2", c + "=1"}; !slices.Equal(counts, want) {
		t.Errorf("the owed rows by issue are %v, want %v: one for each owe that committed", counts, want)
	}
}

// An issue owed twice is counted once, and the batch that counts it deletes both rows it read,
// and no row that committed after its snapshot. The issue, its spec and the spec's version are
// written with no count in one transaction, as a build that records no count writes them, so the
// commit runs both owing triggers, the issue insert's and the version insert's, and each appends a
// row. The batch parks in its count phase, where a third row owing the issue commits, as another
// process's step that owes the stamps of another rule appends one. The first publish leaves that
// third row alone; the pass then finds the issue current in its next batch, writes nothing, and
// deletes the third row.
func TestAnIssueOwedTwiceIsCountedOnceAndBothRowsGo(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	key := seedUncountedIssue(t, database, 1, oneOfTwo)
	read, err := taskOwedRowsOf(ctx, database, key)
	if err != nil {
		t.Fatal(err)
	}
	if len(read) != 2 {
		t.Fatalf("%s is owed by rows %v, want the issue insert's and the version insert's", key, read)
	}
	service, _ := taskProgressService(t, database)
	count := newParkOnce(t)
	var mu sync.Mutex
	var snapshots [][]string
	var afterPublish [][]int64
	var issueWriter []string
	var failures []error
	service.taskProgressTest = &taskProgressTest{
		inCount: func(_ context.Context, keys []string) {
			mu.Lock()
			snapshots = append(snapshots, keys)
			mu.Unlock()
			count.park(0)
		},
		afterTransaction: func(record taskProgressTransaction) {
			if record.phase != "publish" {
				return
			}
			left, err := taskOwedRowsOf(context.Background(), database, key)
			var xmin string
			if err == nil {
				err = database.Pool.QueryRow(context.Background(), `select xmin::text from issues where key = $1`, key).Scan(&xmin)
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil || record.err != nil {
				failures = append(failures, fmt.Errorf("publish: %v; read after it: %v", record.err, err))
				return
			}
			afterPublish = append(afterPublish, left)
			issueWriter = append(issueWriter, xmin)
		},
	}
	returned := reconcileInTheBackground(t, service)
	testwait.Receive(t, "the batch to park in its count phase", count.parked)
	later := oweAgain(t, database, key)
	count.free()
	if left := testwait.Receive(t, "the pass to return", returned); left {
		t.Fatal("the pass left drift with nothing held")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(failures) > 0 {
		t.Fatalf("the publishes failed: %v", failures)
	}
	if len(snapshots) == 0 || !slices.Equal(snapshots[0], []string{key}) {
		t.Fatalf("the batches' snapshots read %v, want the first to read %s once, both its rows in one issue", snapshots, key)
	}
	if len(afterPublish) == 0 || !slices.Equal(afterPublish[0], []int64{later}) {
		t.Fatalf("after each publish %s is owed by rows %v, want the first to leave only row %d, which committed after its snapshot, of rows %v and %d",
			key, afterPublish, later, read, later)
	}
	requireCounted(t, database, key, 1, 2, 1)
	requireTaskOwed(t, database, "once the pass has ended,")
	if final := rowXmin(t, database, "issues", "key", key); final != issueWriter[0] {
		t.Errorf("%s's row was last written by transaction %s, want the first publish's %s: the later batch found the count current and wrote nothing",
			key, final, issueWriter[0])
	}
}

// An owed row of an issue that is gone - task_progress_owed has no foreign key, so nothing deletes
// a row with its issue - is deleted by the round a wake runs, which then ends with nothing left and
// rests with no due time. The row is written after the loop's boot round, and the loop runs on
// wakes of the test's own.
func TestAnOwedRowOfAGoneIssueIsDeletedAndTheLoopRests(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, _ := hookedTaskProgressService(t, database, Deps{})
	waits := make(chan loopWait, 64)
	service.taskProgressTest = &taskProgressTest{waiting: recordWaits(service, waits)}
	loop := runTaskProgressLoop(t, service)
	if rested := awaitRest(t, waits, "the loop to rest after its boot round"); rested.rounds != 1 {
		t.Fatalf("the loop first rested after %d rounds, want its boot round alone", rested.rounds)
	}
	const gone = "GONE-1"
	oweAgain(t, database, gone)
	requireTaskOwed(t, database, "once a row owes an issue no issue row holds,", gone)

	loop.wake()
	if rested := awaitRest(t, waits, "the loop to rest after the round its wake ran"); rested.rounds != 2 {
		t.Fatalf("once woken the loop rested after %d rounds, want its boot round and the woken one", rested.rounds)
	}
	if got, want := workerShape(readWorker(t, service)), "boot_done=true pause=running rounds=2 last=2:owed:no drift"; got != want {
		t.Fatalf("after the woken round the worker reads %s, want %s", got, want)
	}
	requireTaskOwed(t, database, "once the woken round has ended,")
}
