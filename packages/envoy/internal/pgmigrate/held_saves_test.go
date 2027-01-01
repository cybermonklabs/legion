package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const heldLimit = 300 * time.Millisecond

const heldFile = "0002_held.up.sql"

const heldSetup = `
	create table things (id int primary key, n int, constraint positive check (id > 0) not valid);
	insert into things select g, 0 from generate_series(1, 50) g;
	create table others (id int);
	create function nothing() returns trigger language plpgsql as $$ begin return null; end $$;
	create function work(gate int) returns void language plpgsql as $$
	begin
		while not pg_try_advisory_xact_lock_shared(gate) loop
			perform pg_sleep(0.01);
		end loop;
	end $$;
	create function holds_key(n int) returns int language plpgsql immutable as $$
	begin
		perform pg_advisory_xact_lock(7);
		perform public.work(8);
		return n;
	end $$;
	select pg_advisory_lock(8), pg_advisory_lock(9)`

type heldRig struct {
	url           string
	runner, admin *pgx.Conn
	locking       Locking
}

func newHeldRig(t *testing.T, ctx context.Context) heldRig {
	t.Helper()
	url := testpg.URL(t)
	r := heldRig{url: url, runner: connect(t, ctx, url), admin: connect(t, ctx, url)}
	r.onAdmin(t, ctx, heldSetup)
	r.locking = Locking{
		HoldLimit: heldLimit, WatchInterval: 20 * time.Millisecond, Timeout: 10 * time.Second,
		GiveWayTo: giveWayApplication, GiveWayKeys: []int64{giveWayKey}, Deadline: giveUp(t),
	}.ForRun()
	return r
}

func (r heldRig) onAdmin(t *testing.T, ctx context.Context, sql string) {
	t.Helper()
	if _, err := r.admin.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
}

func (r heldRig) openGate(t *testing.T, ctx context.Context, gate int) {
	t.Helper()
	r.onAdmin(t, ctx, fmt.Sprintf("select pg_advisory_unlock(%d)", gate))
}

func (r heldRig) reads(t *testing.T, ctx context.Context, condition string, args ...any) bool {
	t.Helper()
	var holds bool
	if err := r.admin.QueryRow(ctx, "select coalesce(("+condition+"), false)", args...).Scan(&holds); err != nil {
		t.Fatal(err)
	}
	return holds
}

func (r heldRig) apply(t *testing.T, ctx context.Context, locking Locking, sql string, attempted ...func(error)) <-chan error {
	t.Helper()
	file := Migration{Version: 2, Name: heldFile, SQL: sql}
	return goUntilCleanup(t, ctx, func(ctx context.Context) error {
		return locking.RetryLockTimeouts(ctx, file.Name, func(ctx context.Context) error {
			err := pgx.BeginFunc(ctx, r.runner, func(tx pgx.Tx) error { return locking.Exec(ctx, tx, file, nil) })
			for _, f := range attempted {
				f(err)
			}
			return err
		})
	})
}

func (r heldRig) session(t *testing.T, ctx context.Context, sql string) (pid uint32, ended <-chan error) {
	t.Helper()
	conn := connect(t, ctx, r.url)
	return conn.PgConn().PID(), goUntilCleanup(t, ctx, func(ctx context.Context) error {
		_, err := conn.Exec(ctx, sql)
		return err
	})
}

func (r heldRig) holder(t *testing.T, ctx context.Context, sql string) pgx.Tx {
	t.Helper()
	tx, err := connect(t, ctx, r.url).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
	return tx
}

func (r heldRig) awaitWorking(t *testing.T, ctx context.Context) {
	t.Helper()
	testwait.Until(t, "the file to reach its work", func() (bool, bool) {
		working := r.reads(t, ctx, "select wait_event = 'PgSleep' from pg_stat_activity where pid = $1", r.runner.PgConn().PID())
		return working, working
	})
}

const waitedLongerThan = "select clock_timestamp() - waitstart > $2::interval from pg_locks where pid = $1 and not granted"

const ranLongerThan = "select clock_timestamp() - query_start > $2::interval from pg_stat_activity where pid = $1"

func (r heldRig) awaitWaited(t *testing.T, ctx context.Context, waiter uint32, span time.Duration) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("session %d to have waited %s", waiter, span), func() (bool, bool) {
		long := r.reads(t, ctx, waitedLongerThan, waiter, span)
		return long, long
	})
}

func (r heldRig) endsOrOpensGateOnce(t *testing.T, ctx context.Context, applied <-chan error, condition string, pid uint32, span time.Duration) error {
	t.Helper()
	var ended bool
	var err error
	testwait.Until(t, fmt.Sprintf("the file to end, or session %d to pass %s", pid, span), func() (bool, bool) {
		select {
		case err = <-applied:
			ended = true
			return true, true
		default:
		}
		return false, r.reads(t, ctx, condition, pid, span)
	})
	if ended {
		return err
	}
	r.openGate(t, ctx, 8)
	return testwait.Receive(t, "the file to end once its work is done", applied)
}

func TestHeldSavesBreakAFileOff(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, sql, waits, object string }{
		{"a save waits for its table", "alter table things add column a int; select work(8)", "insert into things (id) values (100)", "things"},
		{"a read waits for its table", "alter table things add column a int; select work(8)", "select count(*) from things", "things"},
		{"a read that locks rows waits for its table", "alter table things add column a int; select work(8)", "select n from things where id = 1 for share", "things"},
		{"a save waits for a row that it changed", "update things set n = 1; select work(8)", "update things set n = 2 where id = 1", "things"},
		{"a save waits for its advisory lock", "select pg_advisory_xact_lock_shared(7); select work(8)", "select pg_advisory_xact_lock(7)", "advisory"},
		{"a save waits for a trigger's table while the file loops", "create trigger t after insert on things for each row execute function nothing(); do $$ begin perform work(8); end $$", "insert into things (id) values (100)", "things"},
		{"statements follow the one that ran", "alter table things add column a int; select work(8); insert into others values (2); insert into others values (3)", "insert into things (id) values (100)", "things"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			r := newHeldRig(t, ctx)
			var attempts atomic.Int32
			applied := r.apply(t, ctx, r.locking, "insert into others values (1); "+c.sql, func(error) { attempts.Add(1) })
			r.awaitWorking(t, ctx)
			waiter, saved := r.session(t, ctx, c.waits)
			err := r.endsOrOpensGateOnce(t, ctx, applied, waitedLongerThan, waiter, 30*heldLimit)
			var held *HeldSavesError
			if !errors.As(err, &held) {
				t.Fatalf("the file ended with %v, want it broken off: session %d waited for it past %s", err, waiter, heldLimit)
			}
			t.Log(err)
			if held.Migration != heldFile || held.Held.PID != waiter || held.Held.Object != c.object || held.Held.Waited <= heldLimit || held.Ran < held.Held.Waited {
				t.Errorf("the error holds %+v, want %s, run for longer than session %d waited for it on %s, and that wait past %s", held, heldFile, waiter, c.object, heldLimit)
			}
			for _, want := range []string{heldFile, held.Ran.Round(time.Millisecond).String(), held.Held.Waited.Round(time.Millisecond).String(), " on " + c.object} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the error %q does not name %q", err, want)
				}
			}
			if got := attempts.Load(); got != 1 {
				t.Errorf("the file ran %d times, want once: what it does has to change before it can pass", got)
			}
			if err := testwait.Receive(t, "the session that waited to go on", saved); err != nil {
				t.Errorf("the session that waited ended with %v, want none", err)
			}
			if !r.reads(t, ctx, "select count(*) = 0 from others") {
				t.Error("the file left rows in others, want nothing of it applied")
			}
		})
	}
}

func TestHeldSavesLeaveAFileAlone(t *testing.T) {
	t.Parallel()
	const locks = "alter table things add column a int; select work(8)"
	const checks = "alter table things validate constraint positive; select work(8)"
	const save = "insert into things (id) values (100)"
	for _, c := range []struct {
		name, holds, sql, beside string
		waits, forTheFile        bool
		limit                    time.Duration
	}{
		{name: "nobody waits", sql: locks, limit: heldLimit},
		{name: "it changes rows, and saves of other rows go on", sql: "update things set n = 1; select work(8)", beside: save, limit: heldLimit},
		{name: "it checks rows under a weak lock, and saves go on", sql: checks, beside: save, limit: heldLimit},
		{name: "only an analyze waits for it", sql: checks, beside: "analyze things", waits: true, forTheFile: true, limit: heldLimit},
		{name: "a save waits for another session", holds: "update things set n = 5 where id = 1", sql: checks, beside: "update things set n = 2 where id = 1", waits: true, limit: heldLimit},
		{name: "a save waits for it under no limit", sql: locks, beside: save, waits: true, forTheFile: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			r := newHeldRig(t, ctx)
			var holder pgx.Tx
			if c.holds != "" {
				holder = r.holder(t, ctx, c.holds)
			}
			locking := r.locking
			locking.HoldLimit = c.limit
			applied := r.apply(t, ctx, locking, c.sql)
			r.awaitWorking(t, ctx)
			condition, pid := ranLongerThan, r.runner.PgConn().PID()
			var ended <-chan error
			if c.beside != "" {
				var beside uint32
				beside, ended = r.session(t, ctx, c.beside)
				if c.waits {
					condition, pid = waitedLongerThan, beside
					r.awaitWaited(t, ctx, beside, 0)
					if got := r.reads(t, ctx, "select $1::int = any(pg_blocking_pids($2))", r.runner.PgConn().PID(), beside); got != c.forTheFile {
						t.Fatalf("the session beside the file waits for it: %t, want %t", got, c.forTheFile)
					}
				} else if err := testwait.Receive(t, "the save beside the file to end", ended); err != nil {
					t.Fatalf("the save beside the file ended with %v, want none", err)
				}
			}
			if err := r.endsOrOpensGateOnce(t, ctx, applied, condition, pid, 4*heldLimit); err != nil {
				t.Fatalf("the file ended with %v, want it run to its end", err)
			}
			if holder != nil {
				if err := holder.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if c.waits {
				if err := testwait.Receive(t, "the session that waited to end", ended); err != nil {
					t.Errorf("the session that waited ended with %v, want none", err)
				}
			}
		})
	}
}

type handsOverItsPauses struct {
	clock.Clock
	paused, resume chan struct{}
}

func (c handsOverItsPauses) Sleep(ctx context.Context, _ time.Duration) error {
	for _, step := range []chan struct{}{c.paused, c.resume} {
		select {
		case step <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func TestHeldSavesMakeAWaitingFileStepAside(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, holds, sql, waitsOn string }{
		{"it waits for its own lock, with a save behind it", "select count(*) from things", "alter table things add column a int", "things"},
		{"it holds the table of the save and waits for another", "select count(*) from others", "alter table things add column a int; lock table others in access exclusive mode", "others"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			r := newHeldRig(t, ctx)
			holder := r.holder(t, ctx, c.holds)
			pauses := handsOverItsPauses{clock.Real(), make(chan struct{}), make(chan struct{})}
			r.locking.Clock = pauses
			runner := r.runner.PgConn().PID()
			attempts := make(chan error, 8)
			applied := r.apply(t, ctx, r.locking, c.sql, func(err error) { attempts <- err })
			testwait.Until(t, "the file to wait for its lock on "+c.waitsOn, func() (bool, bool) {
				waits := r.reads(t, ctx, "select mode = 'AccessExclusiveLock' and relation = to_regclass($2) from pg_locks where pid = $1 and not granted", runner, c.waitsOn)
				return waits, waits
			})
			waiter, saved := r.session(t, ctx, "insert into things (id) values (100)")
			testwait.Receive(t, "the file to pause after its first attempt", pauses.paused)
			if err := testwait.Receive(t, "the save to go on while the file pauses and its holder still stands", saved); err != nil {
				t.Errorf("the save ended with %v, want none", err)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the file's pause to end", pauses.resume)
			if err := testwait.Receive(t, "the file to pass once its holder has ended", applied); err != nil {
				t.Fatalf("the file ended with %v, want it applied by its second attempt", err)
			}
			if got := len(attempts); got != 2 {
				t.Fatalf("the file ran %d times, want twice", got)
			}
			first := <-attempts
			var aside *LockTimeoutError
			if !errors.As(first, &aside) || aside.Held == nil {
				t.Fatalf("the first attempt ended with %v, want the file to step aside for the save behind it", first)
			}
			t.Log(first)
			if aside.Held.PID != waiter || aside.Held.Object != "things" || aside.Held.Waited <= heldLimit || aside.RunDeadline {
				t.Errorf("the first attempt stepped aside for %+v (run deadline %t), want session %d, past %s on things", aside.Held, aside.RunDeadline, waiter, heldLimit)
			}
			if aside.Wait == nil || aside.Wait.Object != c.waitsOn || !slices.ContainsFunc(aside.Wait.Holders, func(s Session) bool { return s.PID == holder.Conn().PgConn().PID() }) {
				t.Errorf("the first attempt names the wait %+v, want %s behind its holder", aside.Wait, c.waitsOn)
			}
			if text := first.Error(); strings.Contains(text, "ran out") || !strings.Contains(text, "under its lock_timeout (10s") || !strings.Contains(text, fmt.Sprintf("pid %d", waiter)) {
				t.Errorf("the first attempt says %q, want it to name pid %d and the lock_timeout that held, which did not run out", text, waiter)
			}
		})
	}
}

func TestHeldSavesMakeAFileThatWaitsForARowStepAside(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	r := newHeldRig(t, ctx)
	r.holder(t, ctx, "update things set n = 5 where id = 1")
	attempts := make(chan error, 8)
	r.apply(t, ctx, r.locking, "update things set n = 1", func(err error) { attempts <- err })
	testwait.Until(t, "the file to wait for the row", func() (bool, bool) {
		waits := r.reads(t, ctx, "select locktype = 'transactionid' from pg_locks where pid = $1 and not granted", r.runner.PgConn().PID())
		return waits, waits
	})
	waiter, _ := r.session(t, ctx, "update things set n = 2 where id = 1")
	first := testwait.Receive(t, "the file's first attempt to end", attempts)
	var aside *LockTimeoutError
	if !errors.As(first, &aside) || aside.Held == nil || aside.Held.PID != waiter || aside.Held.Object != "things" {
		t.Fatalf("the first attempt ended with %v, want the file to step aside for session %d, which queued behind it for a row of things", first, waiter)
	}
}

func TestHeldSavesMakeAFileThatHasJustGotItsLockStepAside(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	r := newHeldRig(t, ctx)
	holder := r.holder(t, ctx, "select count(*) from things")
	attempts := make(chan error, 8)
	r.apply(t, ctx, r.locking, "alter table things add column a int; select work(8)", func(err error) { attempts <- err })
	testwait.Until(t, "the file to wait for its table", func() (bool, bool) {
		waits := r.reads(t, ctx, "select mode = 'AccessExclusiveLock' from pg_locks where pid = $1 and not granted", r.runner.PgConn().PID())
		return waits, waits
	})
	waiter, _ := r.session(t, ctx, "insert into things (id) values (100)")
	r.awaitWaited(t, ctx, waiter, heldLimit/2)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	first := testwait.Receive(t, "the file's first attempt to end", attempts)
	var aside *LockTimeoutError
	if !errors.As(first, &aside) || aside.Held == nil || aside.Held.PID != waiter {
		t.Fatalf("the first attempt ended with %v, want the file to step aside for session %d, which began to wait while the file waited too", first, waiter)
	}
}

func TestHeldSavesLeaveAFileWithNobodyBehindItToItsLockTimeout(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	r := newHeldRig(t, ctx)
	r.holder(t, ctx, "select count(*) from things")
	file := Migration{Version: 2, Name: heldFile, SQL: "set local lock_timeout = '1200ms'; alter table things add column a int"}
	err := pgx.BeginFunc(ctx, r.runner, func(tx pgx.Tx) error { return r.locking.Exec(ctx, tx, file, nil) })
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) || !isLockNotAvailable(err) || timedOut.Held != nil {
		t.Fatalf("the file ended with %v, want its own lock_timeout", err)
	}
}

//nolint:paralleltest // logtest.SetDefault sets the process's default logger, which the retry's WARN lines go to
func TestHeldSavesRetryLineSaysTheFileSteppedAside(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	aside := &LockTimeoutError{
		Migration: heldFile, Timeout: LockTimeout, Wait: &LockWait{LockType: "relation", Mode: "AccessExclusiveLock", Object: "things"},
		Held: &HeldSave{PID: 7, Object: "things", Waited: time.Second}, Err: &pgconn.PgError{Code: pgerrcode.QueryCanceled},
	}
	err := Locking{RetryBudget: 3 * time.Second, Clock: sleepsAtOnce{clocktest.New(time.Unix(0, 0).UTC())}}.RetryLockTimeouts(t.Context(), heldFile, func(context.Context) error { return aside })
	if !errors.Is(err, error(aside)) {
		t.Fatalf("the retry returned %v, want the last attempt's %v", err, aside)
	}
	lines := warnings(records, "pgmigrate: a migration stepped aside for a read or a save that waited behind it")
	if len(lines) != 2 {
		t.Fatalf("the retry wrote %d lines that the file stepped aside, want one for each of its 2 attempts", len(lines))
	}
	for _, line := range lines {
		if bound, named := line["lock_timeout"]; named {
			t.Errorf("the line of attempt %s names lock_timeout %s, which no wait reached", line["attempt"], bound)
		}
	}
}

func ranLines(t *testing.T, records *logtest.Recorder) (lines []map[string]slog.Value) {
	t.Helper()
	for _, record := range records.Records() {
		if record.Message != ranLine {
			continue
		}
		if record.Level != slog.LevelInfo {
			t.Errorf("the line %q is at %s, want INFO", record.Message, record.Level)
		}
		line := map[string]slog.Value{}
		record.Attrs(func(attr slog.Attr) bool {
			line[attr.Key] = attr.Value
			return true
		})
		lines = append(lines, line)
	}
	return lines
}

//nolint:paralleltest // logtest.SetDefault sets the process's default logger, which the file's line goes to
func TestHeldSavesLogOneLineForEachFile(t *testing.T) {
	const passed = 3 * heldLimit
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	transactional := func(ctx context.Context, r heldRig, exec func(pgx.Tx) error) error {
		return pgx.BeginFunc(ctx, r.runner, exec)
	}
	for _, c := range []struct {
		name  string
		file  string
		limit time.Duration
		waits string
		run   func(ctx context.Context, r heldRig, name string) error
		lines int
	}{
		{"an ordinary file, whose waits end in time", "0002_ordinary.up.sql", time.Minute, "insert into things (id) values (100)", func(ctx context.Context, r heldRig, name string) error {
			file := Migration{Version: 2, Name: name, SQL: "lock table things in access share mode nowait; alter table things add column a int; select work(8)"}
			return transactional(ctx, r, func(tx pgx.Tx) error { return r.locking.Exec(ctx, tx, file, nil) })
		}, 1},
		{"a baseline, which the limit leaves alone", "0002_baseline.up.sql", heldLimit, "select pg_advisory_xact_lock(7)", func(ctx context.Context, r heldRig, name string) error {
			file := Migration{Version: 2, Name: name, SQL: "select pg_advisory_xact_lock(7); select work(8)", Baseline: &Baseline{}}
			return transactional(ctx, r, func(tx pgx.Tx) error { return r.locking.ExecBaseline(ctx, tx, file, nil) })
		}, 1},
		{"an index build beside running saves, which the limit leaves alone", "0002_index_build.up.sql", heldLimit, "select pg_advisory_xact_lock(7)", func(ctx context.Context, r heldRig, name string) error {
			file := Migration{Version: 2, Name: name, SQL: "create index concurrently if not exists others_key on others (holds_key(id))", NonTransactional: true}
			return r.locking.ExecNonTransactional(ctx, r.runner, file, nil)
		}, 1},
		{"a file of a run without the limit", "0002_no_limit.up.sql", 0, "insert into things (id) values (100)", func(ctx context.Context, r heldRig, name string) error {
			file := Migration{Version: 2, Name: name, SQL: "alter table things add column a int; select work(8)"}
			return transactional(ctx, r, func(tx pgx.Tx) error { return r.locking.Exec(ctx, tx, file, nil) })
		}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			r := newHeldRig(t, ctx)
			r.onAdmin(t, ctx, "insert into others values (1)")
			r.locking.HoldLimit = c.limit
			applied := goUntilCleanup(t, ctx, func(ctx context.Context) error { return c.run(ctx, r, c.file) })
			r.awaitWorking(t, ctx)
			waiter, saved := r.session(t, ctx, c.waits)
			if err := r.endsOrOpensGateOnce(t, ctx, applied, waitedLongerThan, waiter, passed); err != nil {
				t.Fatalf("the file ended with %v, want it run to its end", err)
			}
			if err := testwait.Receive(t, "the session that waited to end", saved); err != nil {
				t.Errorf("the session that waited ended with %v, want none", err)
			}
			lines := ranLines(t, linesOf(records, c.file))
			if len(lines) != c.lines {
				t.Fatalf("the file wrote the lines %v, want %d", lines, c.lines)
			}
			for _, line := range lines {
				if line["longest_wait"].Duration() <= heldLimit || line["took"].Duration() < line["longest_wait"].Duration() {
					t.Errorf("the file's line holds %v, want the time it took, and a longest wait past %s within it", line, heldLimit)
				}
			}
		})
	}
}

func TestHeldSavesCancelOnlyTheStatementThatTheReadingBeforeSaw(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	r := newHeldRig(t, ctx)
	watcher := connect(t, ctx, r.url)
	tx, err := r.runner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, "alter table things add column a int"); err != nil {
		t.Fatal(err)
	}
	waiter, _ := r.session(t, ctx, "insert into things (id) values (100)")
	r.awaitWaited(t, ctx, waiter, heldLimit)
	later, _ := r.session(t, ctx, "select count(*) from things")
	r.awaitWaited(t, ctx, later, heldLimit/2)
	held := &heldSaves{limit: heldLimit}
	read := func(what string, cancels bool) {
		t.Helper()
		if err := held.read(ctx, watcher, r.runner.PgConn().PID()); err != nil {
			t.Fatal(err)
		}
		if got := held.cut != nil; got != cancels {
			t.Fatalf("%s cancelled: %t, want %t", what, got, cancels)
		}
		if held.longest <= heldLimit {
			t.Fatalf("%s saw a wait of %s, want the save's, past %s", what, held.longest, heldLimit)
		}
	}
	read("the first reading, after the file's first statement ended", false)
	read("the second reading, while the session is idle in its transaction", false)
	next := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		_, err := tx.Exec(ctx, "select work(8)")
		return err
	})
	r.awaitWorking(t, ctx)
	read("the first reading of the next statement", false)
	read("the second reading of the next statement", true)
	if held.cut.PID != waiter {
		t.Errorf("the statement was cancelled for session %d, want session %d, which has waited longest", held.cut.PID, waiter)
	}
	var pgErr *pgconn.PgError
	if err := testwait.Receive(t, "the next statement to be cancelled", next); !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.QueryCanceled {
		t.Errorf("the next statement ended with %v, want SQLSTATE %s", err, pgerrcode.QueryCanceled)
	}
}
