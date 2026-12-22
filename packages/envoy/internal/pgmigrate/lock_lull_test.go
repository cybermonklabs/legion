package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
)

// asksNodeFile is Dispatch's migration 20261125163550_asks_node, relative to this package's
// directory, the directory go test runs the package's tests in.
const asksNodeFile = "../dispatch/store/migrations/20261125163550_asks_node.up.sql"

// A migration whose lock waits time out applies once its table's readers leave a lull, and no read
// fails or waits longer than one of the migration's waits meanwhile. Reads that follow one another
// with no gap time out each of the migration's short waits, and the retry budget waits for a lull
// in them. Here four sessions read asks in transactions that each hold it for 2 s
// (select pg_sleep(2)), longer than the migration's own lock_timeout of 500 ms. They start one
// transaction every 600 ms in turn, each reader on a schedule rather than right after its last, so
// a read the migration held up delays no later start: some reader holds asks at every instant from
// the first read on, three of them after the first 1.8 s, and they start no transaction after
// 20 s. A probe reads asks every 100 ms and records how long each read waited, on the wall clock.
//
// The runner applies the migration's own file, read from Dispatch's set, through RetryLockTimeouts
// and Exec, a transaction per attempt, as Dispatch's store applies it (applyMigration), on the
// wall clock, under a RetryBudget of 60 s, past the readers' 20 s. Each attempt while the readers
// read waits 500 ms for asks and gives up; the first after they stop applies it, the fifth, which
// starts about 26 s in, after pauses of 2, 4, 8 and 10 s. The test holds that the migration
// applied (both columns on both tables), that no read of the readers or the probe failed, that no
// read of a reader or of the probe waited longer than the migration's 500 ms and allowance
// (300 ms, for the round trip and a loaded machine's scheduling), that an attempt timed out before
// the one that applied, and that the attempt that applied began after the readers' last
// transaction ended, so the readers left no lull before then.
//
// Control: give the runner a RetryBudget that ends inside the readers' 20 s (for example 10 s,
// which the fourth attempt's start, about 16 s in, outlasts), and it gives up with a
// *LockTimeoutError while the readers still read.
//
//nolint:paralleltest // the probe's bound is read on the wall clock, and the package's parallel tests, which start only once the sequential ones have ended, would load the server and this process beside it.
func TestAMigrationAppliesInALullOfOverlappingReads(t *testing.T) {
	const (
		readers = 4
		spacing = 600 * time.Millisecond
		hold    = 2 * time.Second
		readFor = 20 * time.Second
		every   = 100 * time.Millisecond
		// migrationWait is the lock_timeout the migration's file sets for its own statements.
		migrationWait = 500 * time.Millisecond
		allowance     = 300 * time.Millisecond
	)
	text, err := os.ReadFile(asksNodeFile)
	if err != nil {
		t.Fatalf("read the migration: %v", err)
	}
	if !strings.Contains(string(text), "set local lock_timeout = '500ms';") {
		t.Fatalf("%s no longer sets its own lock_timeout of 500 ms, the wait this test bounds each read by", asksNodeFile)
	}
	migration := Migration{Version: 20261125163550, Name: filepath.Base(asksNodeFile), SQL: string(text)}

	ctx := testwait.Context(t)
	url := testpg.URL(t)
	admin := connect(t, ctx, url)
	// Stand-ins for the tables the migration alters and references, holding what it needs: its
	// foreign keys reference graph_nodes (kind, id).
	if _, err := admin.Exec(ctx, `create table graph_nodes (kind text, id text, primary key (kind, id));
create table asks (id text primary key);
create table ask_followers (ask_id text not null, session_id text not null, primary key (ask_id, session_id));
insert into asks values ('ask-1');
insert into ask_followers values ('ask-1', 'session-1')`); err != nil {
		t.Fatalf("create the stand-in tables: %v", err)
	}

	// reads is what one reader saw: the transactions it ran, the longest wait of its read of
	// asks, its errors, and when its last transaction ended, after the readers began.
	type reads struct {
		transactions int
		longest      time.Duration
		errs         []error
		lastEnded    time.Duration
	}
	conns := make([]*pgx.Conn, readers)
	pids := make([]int32, readers)
	for i := range conns {
		conns[i] = connect(t, ctx, url)
		pids[i] = int32(conns[i].PgConn().PID())
	}
	probeConn := connect(t, ctx, url)
	runner := connect(t, ctx, url)

	began := time.Now()
	stop := began.Add(readFor)
	readersDone := make([]<-chan reads, readers)
	for i, conn := range conns {
		readersDone[i] = goUntilCleanup(t, ctx, func(ctx context.Context) reads {
			var r reads
			for k := 0; ; k++ {
				at := began.Add(time.Duration(i+k*readers) * spacing)
				if !at.Before(stop) {
					return r
				}
				select {
				case <-ctx.Done():
					return r
				case <-time.After(time.Until(at)):
				}
				waited, err := readAndHold(ctx, conn, hold)
				r.transactions++
				r.longest = max(r.longest, waited)
				r.lastEnded = time.Since(began)
				if err != nil {
					r.errs = append(r.errs, err)
				}
			}
		})
	}
	// The probe reads until the runner has returned, each read on its own, holding nothing between.
	probeStop := make(chan struct{})
	type probes struct {
		waits []time.Duration
		errs  []error
	}
	probeDone := goUntilCleanup(t, ctx, func(ctx context.Context) probes {
		var p probes
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-probeStop:
				return p
			case <-ctx.Done():
				return p
			case <-tick.C:
			}
			sent := time.Now()
			_, err := probeConn.Exec(ctx, "select count(*) from asks")
			p.waits = append(p.waits, time.Since(sent))
			if err != nil {
				p.errs = append(p.errs, err)
			}
		}
	})
	testwait.Until(t, "a reader to hold asks", func() (int, bool) {
		var holding int
		if err := admin.QueryRow(ctx, `select count(*) from pg_locks
			where relation = 'asks'::regclass and mode = 'AccessShareLock' and granted and pid = any($1)`, pids).Scan(&holding); err != nil {
			t.Fatalf("read who holds asks: %v", err)
		}
		return holding, holding > 0
	})

	// attempt is one of the runner's attempts: when it began and ended, after the readers began,
	// and what it returned.
	type attempt struct {
		began, ended time.Duration
		err          error
	}
	var attempts []attempt
	locking := Locking{RetryBudget: 60 * time.Second}
	runErr := locking.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
		at := time.Since(began)
		err := pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
			return locking.Exec(ctx, tx, migration, nil)
		})
		attempts = append(attempts, attempt{at, time.Since(began), err})
		return err
	})
	returned := time.Since(began)
	close(probeStop)
	bound := migrationWait + allowance
	var lastRead time.Duration
	for i := range readers {
		r := testwait.Receive(t, "a reader to end its reads", readersDone[i])
		lastRead = max(lastRead, r.lastEnded)
		t.Logf("a reader ran %d transactions, its longest read of asks waiting %s; its last ended %s in", r.transactions, r.longest.Round(time.Millisecond), r.lastEnded.Round(time.Millisecond))
		for _, err := range r.errs {
			t.Errorf("a reader's transaction failed: %v", err)
		}
		if r.longest > bound {
			t.Errorf("a reader's longest read of asks waited %s, longer than the migration's own %s wait and %s", r.longest.Round(time.Millisecond), migrationWait, allowance)
		}
	}
	probe := testwait.Receive(t, "the probe to end its reads", probeDone)

	for n, a := range attempts {
		outcome := "applied the migration"
		var timedOut *LockTimeoutError
		switch {
		case errors.As(a.err, &timedOut) && timedOut.Wait != nil:
			outcome = fmt.Sprintf("timed out waiting for %s on %s, queued behind %d holders", timedOut.Wait.Mode, timedOut.Wait.Object, len(timedOut.Wait.Holders))
		case errors.As(a.err, &timedOut):
			outcome = "timed out, before its lock watch read the wait"
		case a.err != nil:
			outcome = "failed: " + a.err.Error()
		}
		t.Logf("attempt %d, from %s to %s after the readers began: %s", n+1, a.began.Round(time.Millisecond), a.ended.Round(time.Millisecond), outcome)
	}
	var gaveUp *LockTimeoutError
	switch last := len(attempts) - 1; {
	case runErr != nil:
		t.Errorf("RetryLockTimeouts gave up %s after the readers began, who read for %s, after %d attempts (errors.As finds a *LockTimeoutError: %t): %v", returned.Round(time.Millisecond), readFor, len(attempts), errors.As(runErr, &gaveUp), runErr)
	case len(attempts) == 1:
		t.Errorf("the migration applied on its first attempt, %s after the readers began: the readers held up no attempt", attempts[0].began.Round(time.Millisecond))
	case attempts[last].began < lastRead:
		t.Errorf("the attempt that applied the migration began %s after the readers began, before their last transaction ended at %s: the readers left a lull while they read", attempts[last].began.Round(time.Millisecond), lastRead.Round(time.Millisecond))
	}
	var columns int
	if err := admin.QueryRow(ctx, `select count(*) from information_schema.columns
		where table_schema = current_schema() and table_name in ('asks', 'ask_followers') and column_name in ('node_kind', 'node_address')`).Scan(&columns); err != nil {
		t.Fatalf("read the migration's columns: %v", err)
	}
	if columns != 4 {
		t.Errorf("asks and ask_followers hold %d of the migration's 4 columns, want all 4", columns)
	}

	for _, err := range probe.errs {
		t.Errorf("a probe read of asks failed: %v", err)
	}
	var over, held []time.Duration
	for _, wait := range probe.waits {
		if wait > bound {
			over = append(over, wait.Round(time.Millisecond))
		}
		if wait > every {
			held = append(held, wait.Round(time.Millisecond))
		}
	}
	sorted := slices.Sorted(slices.Values(probe.waits))
	if len(sorted) == 0 {
		t.Fatal("the probe made no read of asks")
	}
	t.Logf("the probe read asks %d times: median wait %s, longest %s; the reads that waited longer than %s: %v",
		len(sorted), sorted[len(sorted)/2].Round(10*time.Microsecond), sorted[len(sorted)-1].Round(time.Millisecond), every, held)
	if len(over) > 0 {
		t.Errorf("%d probe reads of asks waited longer than the migration's own %s wait and %s: %v", len(over), migrationWait, allowance, over)
	}
}

// readAndHold reads asks in a transaction of its own on conn, then holds the transaction, and so
// its ACCESS SHARE lock on asks, for hold (select pg_sleep), and commits. It returns how long the
// read of asks waited.
func readAndHold(ctx context.Context, conn *pgx.Conn, hold time.Duration) (time.Duration, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	sent := time.Now()
	if _, err := tx.Exec(ctx, "select count(*) from asks"); err != nil {
		return time.Since(sent), err
	}
	waited := time.Since(sent)
	if _, err := tx.Exec(ctx, "select pg_sleep($1)", hold.Seconds()); err != nil {
		return waited, err
	}
	return waited, tx.Commit(ctx)
}
