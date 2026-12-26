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

type oweProbe struct {
	name string
	tx   pgx.Tx
	pid  uint32
}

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
			t.Errorf("%s failed: %v", what, err)
		}
	}
	settle := func() {
		t.Helper()
		for index, answered := range pending {
			if err := testwait.Receive(t, whats[index]+", which waited, to answer", answered); err != nil {
				t.Errorf("%s, which waited, failed: %v", whats[index], err)
			}
		}
		pending, whats = nil, nil
	}
	commit := func(probe *oweProbe) {
		t.Helper()
		if err := probe.tx.Commit(ctx); err != nil {
			t.Errorf("%s did not commit: %v", probe.name, err)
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
