package advisorystore

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Each key a take gives out (Take.Keys), taken by a statement built from its SQL, takes the key that
// testdata/keys_at_base.txt records for its row's statement of that mode, for every row's
// statement held for a transaction: a caller's own statement over TakeKey locks what the registry's
// statements lock.
func TestEveryTakeKeyTakesItsRowsKey(t *testing.T) {
	t.Parallel()
	pool := testPool(t, true)
	fixtures := readFixture(t)
	for _, row := range Rows {
		for _, statement := range row.Statements {
			if statement.Scope != Transaction || statement.sql == "" || statement.sql == ownerWriteLock {
				continue
			}
			want, exists := fixtures[fixtureKey{row.Name, modeName(statement.Mode), scopeName(statement.Scope)}]
			if !exists {
				continue
			}
			t.Run(row.Name+"/"+modeName(statement.Mode), func(t *testing.T) {
				ctx := t.Context()
				pooled, err := pool.Acquire(ctx)
				must(t, err)
				defer pooled.Release()
				take := fixtureTake(t, pooled.Conn(), row, statement, want.input)
				if take.answersGrants {
					if keys := take.Keys(); len(keys) != 0 {
						t.Fatalf("a take whose answer names its keys gives %d keys, want none", len(keys))
					}
					return
				}
				keys := take.Keys()
				if len(keys) != 1 {
					t.Fatalf("a take of one input gives %d keys, want 1", len(keys))
				}
				function := "pg_catalog.pg_advisory_xact_lock"
				if statement.Mode == Shared {
					function += "_shared"
				}
				tx, err := pooled.Begin(ctx)
				must(t, err)
				defer func() { _ = tx.Rollback(context.Background()) }()
				_, err = tx.Exec(ctx, "select "+function+"("+keys[0].SQL+")", keys[0].Args...)
				must(t, err)
				snapshots, err := tx.Query(ctx, `select locktype, classid, objid, objsubid, mode from pg_locks
					where pid = pg_backend_pid() and locktype = 'advisory' and granted`)
				must(t, err)
				got, err := pgx.CollectRows(snapshots, pgx.RowToStructByPos[lockSnapshot])
				must(t, err)
				if !slices.Equal(got, []lockSnapshot{want.lock}) {
					t.Errorf("%s(%s) %v locks %+v, want %+v", function, keys[0].SQL, keys[0].Args, got, want.lock)
				}
				if !strings.HasPrefix(keys[0].Text, keys[0].row.Name+"/") {
					t.Errorf("key text %q names no row", keys[0].Text)
				}
			})
		}
	}
}

// A take of several keys gives each key once, and two spellings of one key give one text.
func TestATakeOfSeveralKeysGivesEachKeyOnce(t *testing.T) {
	t.Parallel()
	texts := func(take Take) []string {
		var out []string
		for _, key := range take.Keys() {
			out = append(out, key.Text)
		}
		return out
	}
	if got, want := texts(LockRepositoryHeadWrites([]string{"Acme/Web", "acme/api", "acme/web"})), []string{
		"repository-default-branch/acme/api", "repository-default-branch/acme/web",
	}; !slices.Equal(got, want) {
		t.Errorf("repository head writes give %q, want %q", got, want)
	}
	if got, want := texts(LockPullRequestLinkReadPairs([]string{"Acme/Web", "acme/web"}, []int{7, 7})), []string{
		"pull-request-link-read/acme/web#7",
	}; !slices.Equal(got, want) {
		t.Errorf("link reads give %q, want %q", got, want)
	}
	if got := texts(LockRepositoryDefaultBranch("Acme/Web")); !slices.Equal(got, texts(LockRepositoryHeadWrites([]string{"acme/web"}))) {
		t.Errorf("the exclusive and shared takes of one repository give the texts %q and %q, want one", got, texts(LockRepositoryHeadWrites([]string{"acme/web"})))
	}
	if got, want := texts(OwnerLocks(Exclusive, []string{"issue:ACME-1", "project:ACME", "issue:ACME-1"})), []string{
		"owner-lock/issue/ACME-1", "owner-lock/project/ACME",
	}; !slices.Equal(got, want) {
		t.Errorf("owner locks give %q, want %q", got, want)
	}
}

type recordLine struct {
	takes, held string
	tried       bool
}

func recordLines(records []Record) []recordLine {
	var lines []recordLine
	for _, record := range records {
		var takes, held []string
		for _, taken := range record.Takes {
			takes = append(takes, taken.Class)
		}
		for _, h := range record.Held {
			held = append(held, h.Class)
		}
		lines = append(lines, recordLine{strings.Join(takes, ","), strings.Join(held, ","), record.Tried})
	}
	return lines
}

// storePool is a pool on testPool's database behind the tracer store's pools install: the
// registry's tracer inside a multitracer, as store's open wraps it.
func storePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	config := testPool(t, false).Config()
	config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer)
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	must(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// Keys that a caller's own statement took and reported (Report) are timed and recorded as the
// registry's own statement that took them is, on a pool with the registry's tracer alone and on one
// whose tracer is wrapped as store's are: two keys of one row observe one wait, share one hold to
// the transaction's end, and add one take to one recorded line; a reported try records a tried
// line; and a rollback to a savepoint begun before a take ends its hold, which was open until
// then. The control takes the same locks through the registry.
//
//nolint:paralleltest // it turns on the process's lock-order recorder and installs the process-wide timers.
func TestAReportedKeyIsTimedAndRecordedAsTheRegistrysTake(t *testing.T) {
	run := func(t *testing.T, pool *pgxpool.Pool, report bool) ([]Record, timerTest) {
		r := instrumented(t, pool)
		dir := recordInto(t)
		tx := r.tx()
		r.take(tx, LockSpecTerms("ACME-1"))
		heads := LockRepositoryHeadWrites([]string{"acme/web", "acme/api"})
		if report {
			keys := heads.Keys()
			sent := time.Now()
			for _, key := range keys {
				r.sql(tx, "select pg_catalog.pg_advisory_xact_lock_shared("+key.SQL+")", key.Args...)
			}
			Report(r.ctx, tx, Reported{Took: true, Sent: sent, Answered: time.Now()}, keys...)
		} else {
			r.take(tx, heads)
		}
		r.sql(tx, "savepoint sp_1")
		copies := TryProjectCopies("ACME")
		if report {
			keys := copies.Keys()
			var granted bool
			sent := time.Now()
			must(t, tx.QueryRow(r.ctx, "select pg_catalog.pg_try_advisory_xact_lock("+keys[0].SQL+")", keys[0].Args...).Scan(&granted))
			if !granted {
				t.Fatal("an uncontended try was refused")
			}
			Report(r.ctx, tx, Reported{Tried: true, Took: true, Sent: sent, Answered: time.Now()}, keys...)
		} else if granted, err := copies.Try(r.ctx, tx); err != nil || !granted {
			t.Fatalf("an uncontended try answered %v, %v", granted, err)
		}
		r.counts(&ProjectCopies, 1, 0)
		r.sql(tx, "rollback to savepoint sp_1")
		r.counts(&ProjectCopies, 1, 1)
		must(t, tx.Commit(r.ctx))
		stopRecording()
		records, _, err := ReadRecords(dir)
		must(t, err)
		return records, r
	}
	pools := []struct {
		name string
		pool *pgxpool.Pool
	}{{"the registry's tracer", testPool(t, false)}, {"store's wrapped tracer", storePool(t)}}
	for _, pool := range pools {
		for _, report := range []bool{false, true} {
			name := pool.name + "/the registry's take"
			if report {
				name = pool.name + "/a reported key"
			}
			t.Run(name, func(t *testing.T) {
				records, r := run(t, pool.pool, report)
				r.counts(&RepositoryDefaultBranch, 1, 1)
				r.counts(&SpecTerms, 1, 1)
				want := []recordLine{
					{SpecTerms.Name, "", false},
					{RepositoryDefaultBranch.Name, SpecTerms.Name, false},
					{ProjectCopies.Name, RepositoryDefaultBranch.Name + "," + SpecTerms.Name, true},
				}
				if got := recordLines(records); !slices.Equal(got, want) {
					t.Errorf("records %+v, want %+v", got, want)
				}
			})
		}
	}
}

// A try that found its key busy, reported as taking nothing, observes its wait from its send to its
// answer and starts no hold and no record, as the registry's own try that answers false does.
//
//nolint:paralleltest // it turns on the process's lock-order recorder and installs the process-wide timers.
func TestAReportedTryThatFoundItsKeyBusyTimesItsWaitAlone(t *testing.T) {
	pool := storePool(t)
	for _, report := range []bool{false, true} {
		name := "the registry's try"
		if report {
			name = "a reported try"
		}
		t.Run(name, func(t *testing.T) {
			r := instrumented(t, pool)
			dir := recordInto(t)
			key := TryProjectCopies("ACME").Keys()[0]
			holder := r.tx()
			r.sql(holder, "select pg_catalog.pg_advisory_xact_lock("+key.SQL+")", key.Args...)
			tx := r.tx()
			if report {
				var granted bool
				must(t, tx.QueryRow(r.ctx, "select pg_catalog.pg_try_advisory_xact_lock("+key.SQL+")", key.Args...).Scan(&granted))
				if granted {
					t.Fatal("a try of a held key was granted")
				}
				answered := time.Now()
				Report(r.ctx, tx, Reported{Tried: true, Sent: answered.Add(-2 * time.Second), Answered: answered}, key)
				if _, seconds := r.samples(&ProjectCopies, waitMetric); seconds < 2 {
					t.Errorf("the reported wait is %vs, want the 2 s from its send to its answer", seconds)
				}
			} else if granted, err := TryProjectCopies("ACME").Try(r.ctx, tx); err != nil || granted {
				t.Fatalf("a try of a held key answered %v, %v", granted, err)
			}
			must(t, tx.Commit(r.ctx))
			must(t, holder.Commit(r.ctx))
			r.counts(&ProjectCopies, 1, 0)
			stopRecording()
			records, _, err := ReadRecords(dir)
			must(t, err)
			if len(records) != 0 {
				t.Errorf("records %+v, want none", recordLines(records))
			}
		})
	}
}

// On a connection without the registry's tracer a reported key observes its wait and starts no
// hold and no record, as the registry's own take there does.
//
//nolint:paralleltest // it turns on the process's lock-order recorder and installs the process-wide timers.
func TestAReportOnAConnectionWithoutTheTracerTimesItsWaitAlone(t *testing.T) {
	pool := testPool(t, false)
	r := instrumented(t, pool)
	dir := recordInto(t)
	config := pool.Config().ConnConfig.Copy()
	config.Tracer = nil
	conn, err := pgx.ConnectConfig(r.ctx, config)
	must(t, err)
	defer func() { _ = conn.Close(context.Background()) }()
	tx, err := conn.Begin(r.ctx)
	must(t, err)
	keys := LockSpecTerms("ACME-1").Keys()
	sent := time.Now()
	r.sql(tx, "select pg_catalog.pg_advisory_xact_lock("+keys[0].SQL+")", keys[0].Args...)
	Report(r.ctx, tx, Reported{Took: true, Sent: sent, Answered: time.Now()}, keys...)
	must(t, tx.Commit(r.ctx))
	r.counts(&SpecTerms, 1, 0)
	stopRecording()
	records, _, err := ReadRecords(dir)
	must(t, err)
	if len(records) != 0 {
		t.Errorf("records %+v, want none", recordLines(records))
	}
}
