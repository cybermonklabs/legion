package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const endedStart = "pgmigrate: ended the session of a listed login"

type endRig struct {
	url    string
	admin  *pgx.Conn
	runner *pgx.Conn
}

func newEndRig(t *testing.T, ctx context.Context) endRig {
	t.Helper()
	url := testpg.URL(t)
	rig := endRig{url: url, admin: connect(t, ctx, url), runner: connect(t, ctx, url)}
	rig.exec(t, ctx, "create table a (c int); create table t (c int); create table u (c int); insert into t values (1); insert into u values (1)")
	return rig
}

func (r endRig) exec(t *testing.T, ctx context.Context, sql string) {
	t.Helper()
	if _, err := r.admin.Exec(ctx, sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (r endRig) login(t *testing.T, ctx context.Context) (conn *pgx.Conn, name string) {
	t.Helper()
	conn = testdb.OtherLogin(t, r.admin.Config())
	name = conn.Config().User
	r.exec(t, ctx, "grant select, update on a, t, u to "+name)
	return conn, name
}

type endless struct {
	pid   uint32
	began time.Time
	ended <-chan error
}

func (r endRig) readWithoutEnd(t *testing.T, ctx context.Context, conn *pgx.Conn, table string) endless {
	t.Helper()
	return r.runWithoutEnd(t, ctx, conn, "select c, pg_sleep(600) from "+table, table, true)
}

func (r endRig) runWithoutEnd(t *testing.T, ctx context.Context, conn *pgx.Conn, sql, table string, granted bool) endless {
	t.Helper()
	if _, err := conn.Exec(ctx, "set statement_timeout = 0"); err != nil {
		t.Fatal(err)
	}
	read := endless{pid: conn.PgConn().PID(), began: time.Now()}
	read.ended = goUntilCleanup(t, ctx, func(ctx context.Context) error {
		_, err := conn.Exec(ctx, sql)
		return err
	})
	t.Cleanup(func() { _, _ = r.admin.Exec(context.Background(), "select pg_terminate_backend($1)", read.pid) })
	testwait.Until(t, fmt.Sprintf("%q to have its lock on %s, granted %t", sql, table, granted), func() (bool, bool) {
		var holds bool
		if err := r.admin.QueryRow(ctx, "select exists (select 1 from pg_locks where pid = $1 and relation = $2::text::regclass and granted = $3)", read.pid, table, granted).Scan(&holds); err != nil {
			t.Fatal(err)
		}
		return holds, holds
	})
	return read
}

func (e endless) requireEnded(t *testing.T) {
	t.Helper()
	err := testwait.Receive(t, "the endless statement to end", e.ended)
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); !ok || pgErr.Code != pgerrcode.AdminShutdown {
		t.Errorf("the endless statement returned %v, want SQLSTATE %s: its session is ended", err, pgerrcode.AdminShutdown)
	}
}

func (e endless) requireRunning(t *testing.T) {
	t.Helper()
	select {
	case err := <-e.ended:
		t.Errorf("the endless statement returned (%v), want it still running", err)
	default:
	}
}

func (r endRig) endable(t *testing.T, ctx context.Context, names ...string) *EndableLogins {
	t.Helper()
	logins, err := CheckEndableLogins(ctx, r.admin, names)
	if err != nil {
		t.Fatalf("CheckEndableLogins(%q) = %v, want them taken", names, err)
	}
	return logins
}

func migrateOn(ctx context.Context, conn *pgx.Conn, locking Locking, name, sql string) error {
	return locking.RetryLockTimeouts(ctx, name, func(ctx context.Context) error {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if err := locking.Exec(ctx, tx, Migration{Version: 2, Name: name, SQL: sql}, nil); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
}

func (r endRig) locking(t *testing.T, logins *EndableLogins, getsThrough bool) Locking {
	t.Helper()
	budget := time.Second
	if getsThrough {
		budget = 10 * time.Second
	}
	return Locking{Timeout: 500 * time.Millisecond, RetryBudget: budget, Deadline: giveUp(t), EndLogins: logins}.ForRun()
}

func requireOneEndedLine(t *testing.T, records *logtest.Recorder, migration, login, table string, read endless) {
	t.Helper()
	lines := warnings(linesOf(records, migration), endedStart)
	if len(lines) != 1 {
		t.Fatalf("the WARN lines of ended sessions are %v, want one", lines)
	}
	age, err := time.ParseDuration(lines[0]["transaction_age"])
	if err != nil || age <= 0 || age > time.Since(read.began) {
		t.Errorf("the line's transaction_age is %q (%v), want more than zero and at most %s", lines[0]["transaction_age"], err, time.Since(read.began))
	}
	delete(lines[0], "transaction_age")
	want := map[string]string{"migration": migration, "login": login, "pid": fmt.Sprint(read.pid), "table": table}
	if !maps.Equal(lines[0], want) {
		t.Errorf("the line beside its age is %v, want %v", lines[0], want)
	}
}

//nolint:paralleltest // logtest.SetDefault sets the process's default logger, which the WARN lines go to
func TestARunEndsOnlyAListedLoginsSessionThatKeepsItFromItsTable(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	const waits, refused = "alter table t add column d int", "lock table a, public.t in access exclusive mode nowait; alter table t add column d int"
	for i, row := range []struct {
		name, sql, reads string
		unlisted, queues bool
		writes           string
		ended            bool
	}{
		{name: "a wait behind a listed login's read", sql: waits, reads: "t", ended: true},
		{name: "a wait behind an unlisted login's read", sql: waits, reads: "t", unlisted: true},
		{name: "a wait for a table that the listed login does not read", sql: waits, reads: "u", writes: "t"},
		{name: "a wait behind a writer beside a listed login's read", sql: "lock table t in share row exclusive mode", reads: "t", writes: "t"},
		{name: "a wait behind a listed login that itself waits for the table", sql: waits, reads: "t", queues: true, writes: "t"},
		{name: "a refusal behind a listed login's read", sql: refused, reads: "t", ended: true},
		{name: "a refusal behind an unlisted login's read", sql: refused, reads: "t", unlisted: true},
		{name: "a refusal of a table that the listed login does not read", sql: refused, reads: "u", writes: "t"},
		{name: "a refusal behind a writer beside a listed login's read", sql: "lock table a, t in share row exclusive mode nowait", reads: "t", writes: "t"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newEndRig(t, ctx)
			reader, login := rig.login(t, ctx)
			listed := login
			if row.unlisted {
				_, listed = rig.login(t, ctx)
			}
			if row.writes != "" {
				writer, err := connect(t, ctx, rig.url).Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
				if _, err := writer.Exec(ctx, "insert into "+row.writes+" values (2)"); err != nil {
					t.Fatal(err)
				}
			}
			var read endless
			if row.queues {
				read = rig.runWithoutEnd(t, ctx, reader, "begin; select c from u; lock table "+row.reads+" in share mode", row.reads, false)
			} else {
				read = rig.readWithoutEnd(t, ctx, reader, row.reads)
			}
			migration := fmt.Sprintf("0002_end_%d.up.sql", i)
			err := migrateOn(ctx, rig.runner, rig.locking(t, rig.endable(t, ctx, listed), row.ended), migration, row.sql)
			if row.ended {
				if err != nil {
					t.Fatalf("the migration returned %v, want it to get through once the read's session is ended", err)
				}
				read.requireEnded(t)
				requireOneEndedLine(t, records, migration, login, "t", read)
				return
			}
			if _, ok := errors.AsType[*LockTimeoutError](err); !ok {
				t.Errorf("the migration returned %v, want a *LockTimeoutError as without a list", err)
			}
			read.requireRunning(t)
			if lines := warnings(linesOf(records, migration), endedStart); len(lines) != 0 {
				t.Errorf("the run logged ended sessions: %v", lines)
			}
		})
	}
}

//nolint:paralleltest // logtest.SetDefault sets the process's default logger, which the WARN lines go to
func TestGiveWayOnEndsAListedLoginsSessionWhoseLockRefusesTheMode(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	rig := newEndRig(t, ctx)
	reader, login := rig.login(t, ctx)
	holder, err := pgx.ConnectConfig(ctx, reader.Config())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	read := rig.readWithoutEnd(t, ctx, reader, "t")
	holds := endless{pid: holder.PgConn().PID(), began: time.Now()}
	if _, err := holder.Exec(ctx, "begin; lock table t in share mode"); err != nil {
		t.Fatal(err)
	}
	locking := Locking{EndLogins: rig.endable(t, ctx, login)}
	if err := locking.GiveWayOn(ctx, rig.admin, "baseline b", "t", ShareUpdateExclusiveLock); err != nil {
		t.Fatal(err)
	}
	requireOneEndedLine(t, records, "baseline b", login, "t", holds)
	testwait.Until(t, "the session that holds SHARE to end", func() (int, bool) {
		var left int
		if err := rig.admin.QueryRow(ctx, "select count(*) from pg_stat_activity where pid = $1", holds.pid).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return left, left == 0
	})
	read.requireRunning(t)
}

func TestTheRefusedLockIsReadFromTheMigrationsText(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql, refused string
		table              string
		mode               LockMode
	}{
		{"one of many tables", "lock table public.a, only public.b in access exclusive mode nowait", "public.b", "b", "AccessExclusiveLock"},
		{"a mode over two lines", "LOCK TABLE b\n  IN SHARE ROW\n  EXCLUSIVE MODE NOWAIT", "b", "b", "ShareRowExclusiveLock"},
		{"no mode", "lock b nowait", "b", "b", "AccessExclusiveLock"},
		{"a quoted name", `lock table "public"."Odd" in exclusive mode nowait`, "public.Odd", `"Odd"`, "ExclusiveLock"},
		{"a DO block", "do $$ begin lock table public.b in access exclusive mode nowait; end $$", "public.b", "b", "AccessExclusiveLock"},
		{"two statements of one mode", "lock table a in exclusive mode nowait; lock table b in exclusive mode nowait", "b", "b", "ExclusiveLock"},
		{"two modes for the table", "lock table b in share mode nowait; lock table b in access exclusive mode nowait", "b", "", ""},
		{"another mode for another table", "lock table a in share mode nowait; lock table b in access exclusive mode nowait", "b", "b", "AccessExclusiveLock"},
		{"a table that the text does not lock", "lock table a in access exclusive mode nowait", "a_2027", "", ""},
		{"a table of another schema", "lock table other.b in access exclusive mode nowait", "b", "", ""},
		{"a lock that waits", "lock table b in access exclusive mode", "b", "", ""},
		{"a comment and a literal", "-- lock table b in access exclusive mode nowait\nselect 'lock table b in access exclusive mode nowait'", "b", "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			refusal := &pgconn.PgError{Code: pgerrcode.LockNotAvailable, Message: `could not obtain lock on relation "` + row.refused + `"`}
			if table, mode := refusedLock(row.sql, fmt.Errorf("run it: %w", refusal)); table != row.table || mode != row.mode {
				t.Errorf("refusedLock = %q in %q, want %q in %q", table, mode, row.table, row.mode)
			}
		})
	}
	waited := &pgconn.PgError{Code: pgerrcode.LockNotAvailable, Message: "canceling statement due to lock timeout"}
	if table, mode := refusedLock("lock table b in access exclusive mode nowait", waited); table != "" || mode != "" {
		t.Errorf("refusedLock of a lock timeout = %q in %q, want none", table, mode)
	}
}

func TestALockModeConflictsAsInPostgreSQL(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	holder, asker := connect(t, ctx, url), connect(t, ctx, url)
	if _, err := holder.Exec(ctx, "create table t (c int)"); err != nil {
		t.Fatal(err)
	}
	statements := map[LockMode]string{
		"AccessShareLock": "access share", "RowShareLock": "row share", "RowExclusiveLock": "row exclusive", "ShareUpdateExclusiveLock": "share update exclusive",
		"ShareLock": "share", "ShareRowExclusiveLock": "share row exclusive", "ExclusiveLock": "exclusive", "AccessExclusiveLock": "access exclusive",
	}
	for asked, askedWords := range statements {
		var refusedBy []LockMode
		for held, heldWords := range statements {
			if _, err := holder.Exec(ctx, "begin; lock table t in "+heldWords+" mode"); err != nil {
				t.Fatal(err)
			}
			_, err := asker.Exec(ctx, "begin; lock table t in "+askedWords+" mode nowait")
			switch {
			case refusedAtOnce(err):
				refusedBy = append(refusedBy, held)
			case err != nil:
				t.Fatal(err)
			}
			for _, conn := range []*pgx.Conn{holder, asker} {
				if _, err := conn.Exec(ctx, "rollback"); err != nil {
					t.Fatal(err)
				}
			}
		}
		slices.Sort(refusedBy)
		if conflicts := slices.Sorted(slices.Values(lockConflicts[asked])); !slices.Equal(conflicts, refusedBy) {
			t.Errorf("%s conflicts with %q, want %q as PostgreSQL refuses it", asked, conflicts, refusedBy)
		}
	}
}

func TestTheListRefusesTheRunsOwnLoginAndAnOwner(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := newEndRig(t, ctx)
	listed, login := rig.login(t, ctx)
	rig.exec(t, ctx, "grant create on schema public to "+login)
	requireRefused := func(q Querier, name string, naming ...string) {
		t.Helper()
		logins, err := CheckEndableLogins(ctx, q, []string{name})
		if err == nil || logins != nil {
			t.Errorf("CheckEndableLogins(%q) = %v, %v; want a refusal", name, logins, err)
			return
		}
		for _, part := range append(naming, name) {
			if !strings.Contains(err.Error(), part) {
				t.Errorf("CheckEndableLogins(%q) refused with %q, want %q in it", name, err, part)
			}
		}
	}

	own := rig.admin.Config().User
	requireRefused(rig.admin, own, "own login")
	rig.exec(t, ctx, "grant "+login+" to "+pgx.Identifier{own}.Sanitize()+" with set true")
	rig.exec(t, ctx, "set role "+login)
	requireRefused(rig.admin, own, "own login")
	requireRefused(rig.admin, login, "own login")
	rig.exec(t, ctx, "reset role")

	for _, owned := range []struct{ name, create, drop string }{
		{"owned_t", "create table owned_t (c int)", "drop table owned_t"},
		{"owned_p", "create table owned_p (c int) partition by range (c)", "drop table owned_p"},
		{"owned_v", "create view owned_v as select 1 as c", "drop view owned_v"},
		{"owned_m", "create materialized view owned_m as select 1 as c", "drop materialized view owned_m"},
		{"owned_s", "create sequence owned_s", "drop sequence owned_s"},
	} {
		if _, err := listed.Exec(ctx, owned.create); err != nil {
			t.Fatal(err)
		}
		requireRefused(rig.admin, login, "owns", owned.name)
		if _, err := listed.Exec(ctx, owned.drop); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := listed.Exec(ctx, "create temporary table scratch (c int)"); err != nil {
		t.Fatal(err)
	}
	if rig.endable(t, ctx, login) == nil {
		t.Error("a login that owns a temporary table alone is not taken")
	}
}

//nolint:paralleltest // logtest.SetDefault sets the process's default logger, which the WARN lines go to
func TestALoginThatTheRunCannotEndIsLoggedOnceAndLeftAlone(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	rig := newEndRig(t, ctx)
	reader, login := rig.login(t, ctx)
	runner, runnerLogin := rig.login(t, ctx)
	rig.exec(t, ctx, "grant create on schema public to "+runnerLogin)
	if _, err := runner.Exec(ctx, "create table own (c int); insert into own values (1); grant select on own to "+login); err != nil {
		t.Fatal(err)
	}

	const absent = "no_login_of_this_server"
	logins, err := CheckEndableLogins(ctx, runner, []string{absent, login})
	if err != nil {
		t.Fatalf("CheckEndableLogins = %v, want a WARN and no refusal", err)
	}
	if lines := warnings(records, "pgmigrate: no login has this name"); len(lines) != 1 || lines[0]["login"] != absent {
		t.Errorf("the WARN lines of absent logins are %v, want one that names %s", lines, absent)
	}
	lines := warnings(records, "pgmigrate: the run lacks the right")
	if len(lines) != 1 || lines[0]["login"] != login || lines[0]["missing"] != "pg_signal_backend, pg_read_all_stats" {
		t.Errorf("the WARN lines of missing rights are %v, want one that names %s, pg_signal_backend and pg_read_all_stats", lines, login)
	}

	if err := migrateOn(ctx, runner, rig.locking(t, logins, false), "0002_free.up.sql", "alter table own add column d int"); err != nil {
		t.Errorf("a migration that nobody blocks returned %v", err)
	}
	read := rig.readWithoutEnd(t, ctx, reader, "own")
	err = migrateOn(ctx, runner, rig.locking(t, logins, false), "0003_blocked.up.sql", "alter table own add column e int")
	requireTheReadReported(t, err, read)
	read.requireRunning(t)
}

func requireTheReadReported(t *testing.T, err error, read endless) {
	t.Helper()
	timedOut, ok := errors.AsType[*LockTimeoutError](err)
	if !ok || timedOut.Wait == nil || !slices.ContainsFunc(timedOut.Wait.Holders, func(s Session) bool { return s.PID == read.pid }) {
		t.Errorf("the migration returned %v, want a *LockTimeoutError that names session %d", err, read.pid)
	}
}

func TestAListedLoginNeedsEachRightToBeEnded(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := newEndRig(t, ctx)
	_, login := rig.login(t, ctx)
	runner, runnerLogin := rig.login(t, ctx)
	for _, step := range []struct{ grant, missing string }{
		{"select", "pg_signal_backend, pg_read_all_stats"},
		{"grant " + login + " to " + runnerLogin, ""},
		{"revoke " + login + " from " + runnerLogin + "; grant pg_signal_backend to " + runnerLogin, "pg_read_all_stats"},
		{"revoke pg_signal_backend from " + runnerLogin + "; grant pg_read_all_stats to " + runnerLogin, "pg_signal_backend"},
		{"grant pg_signal_backend to " + runnerLogin, ""},
		{"alter role " + login + " superuser", "superuser"},
	} {
		rig.exec(t, ctx, step.grant)
		rows, err := readListedLogins(ctx, runner, []string{login})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].missing != step.missing {
			t.Errorf("after %q the login is read as %+v, want missing %q", step.grant, rows, step.missing)
		}
	}
}

//nolint:paralleltest // logtest.SetDefault sets the process's default logger, which the WARN lines go to
func TestAnEndThatEndsNobodyIsLoggedOnceAndHidesNothing(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	for i, row := range []struct {
		name, standIn string
		ended, failed int
	}{
		{"refused", `raise exception 'permission denied to terminate process' using errcode = 'insufficient_privilege'`, 0, 1},
		{"slow to take effect", "return true", 1, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newEndRig(t, ctx)
			reader, login := rig.login(t, ctx)
			rig.exec(t, ctx, "create function public.pg_terminate_backend(pid int) returns boolean language plpgsql as $$ begin "+row.standIn+"; end $$")
			locking := rig.locking(t, rig.endable(t, ctx, login), false)
			watcher := rig.admin.Config()
			watcher.RuntimeParams["search_path"] = "public, pg_catalog"
			locking.WatchConn = func(ctx context.Context) (*pgx.Conn, func(), error) {
				conn, err := pgx.ConnectConfig(ctx, watcher)
				return conn, nil, err
			}
			read := rig.readWithoutEnd(t, ctx, reader, "t")
			migration := fmt.Sprintf("0002_stand_in_%d.up.sql", i)
			err := migrateOn(ctx, rig.runner, locking, migration, alterT().SQL)
			requireTheReadReported(t, err, read)
			read.requireRunning(t)
			own := linesOf(records, migration)
			if lines := warnings(own, endedStart); len(lines) != row.ended {
				t.Errorf("the WARN lines of ended sessions are %v, want %d", lines, row.ended)
			}
			if lines := warnings(own, "pgmigrate: could not end"); len(lines) != row.failed || len(lines) == 1 && !strings.Contains(lines[0]["reason"], "permission denied to terminate process") {
				t.Errorf("the WARN lines of failed ends are %v, want %d with PostgreSQL's refusal", lines, row.failed)
			}
		})
	}
}

type sentStatements struct {
	mu   sync.Mutex
	sent []string
}

func (s *sentStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, data.SQL)
	return ctx
}

func (s *sentStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestARunWithAnEmptyListSendsNothingForIt(t *testing.T) {
	t.Parallel()
	if logins, err := CheckEndableLogins(context.Background(), nil, nil); logins != nil || err != nil {
		t.Fatalf("CheckEndableLogins of no name = %v, %v; want nil, nil", logins, err)
	}
	ctx := context.Background()
	rig := newEndRig(t, ctx)
	reader, _ := rig.login(t, ctx)
	read := rig.readWithoutEnd(t, ctx, reader, "t")
	sent := &sentStatements{}
	watcher := rig.admin.Config()
	watcher.Tracer = sent
	for name, sql := range map[string]string{
		"0002_waits.up.sql":   "alter table t add column d int",
		"0003_refused.up.sql": "lock table t in access exclusive mode nowait",
	} {
		locking := rig.locking(t, nil, false)
		locking.WatchConn = func(ctx context.Context) (*pgx.Conn, func(), error) {
			conn, err := pgx.ConnectConfig(ctx, watcher)
			return conn, nil, err
		}
		if err := migrateOn(ctx, rig.runner, locking, name, sql); err == nil {
			t.Errorf("%s got through the endless read", name)
		}
	}
	read.requireRunning(t)
	sent.mu.Lock()
	defer sent.mu.Unlock()
	if !slices.Contains(sent.sent, lockWaitQuery) {
		t.Errorf("the watch sent %q, want its reading of the wait among them", sent.sent)
	}
	for _, sql := range sent.sent {
		if strings.Contains(sql, "pg_terminate_backend") || strings.Contains(sql, "pg_blocking_pids") && sql != lockWaitQuery && sql != cancelWaitQuery {
			t.Errorf("the watch sent %s, want none but its readings of the wait to look for a blocker", sql)
		}
	}
}
