package advisorystore

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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

// A take of several keys gives each distinct key once, in the order it takes them, and two
// spellings of one key give one text.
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
}

// A key that a caller's own statement took and reported (Report) is timed and recorded as the
// registry's own take of it is: one wait and, at the transaction's end, one hold on its row's
// timers, and one recorded line beside what the transaction held. A rollback to a savepoint begun
// before it ends its hold. The control takes the same lock through the registry.
//
//nolint:paralleltest // it turns on the process's lock-order recorder and installs the process-wide timers.
func TestAReportedKeyIsTimedAndRecordedAsTheRegistrysTake(t *testing.T) {
	pool := testPool(t, false)
	run := func(t *testing.T, report bool) ([]Record, timerTest) {
		r := instrumented(t, pool)
		dir := recordInto(t)
		tx := r.tx()
		r.take(tx, LockSpecTerms("ACME-1"))
		lock := LockGoingPlanWrites("run-1")
		if report {
			keys := lock.Keys()
			started := time.Now()
			_, err := tx.Exec(r.ctx, "select pg_catalog.pg_advisory_xact_lock("+keys[0].SQL+")", keys[0].Args...)
			must(t, err)
			Report(r.ctx, tx, false, started, time.Now(), keys...)
		} else {
			r.take(tx, lock)
		}
		_, err := tx.Exec(r.ctx, "savepoint sp_1")
		must(t, err)
		project := LockProjectArtifacts("ACME")
		if report {
			keys := project.Keys()
			_, err = tx.Exec(r.ctx, "select pg_catalog.pg_advisory_xact_lock("+keys[0].SQL+")", keys[0].Args...)
			must(t, err)
			now := time.Now()
			Report(r.ctx, tx, true, now, now, keys...)
		} else {
			r.take(tx, project)
		}
		_, err = tx.Exec(r.ctx, "rollback to savepoint sp_1")
		must(t, err)
		r.counts(&ProjectArtifacts, 1, 1)
		must(t, tx.Commit(r.ctx))
		stopRecording()
		records, _, err := ReadRecords(dir)
		must(t, err)
		return records, r
	}
	for _, report := range []bool{false, true} {
		name := "the registry's take"
		if report {
			name = "a reported key"
		}
		t.Run(name, func(t *testing.T) {
			records, r := run(t, report)
			r.counts(&GoingPlanWrites, 1, 1)
			r.counts(&SpecTerms, 1, 1)
			type line struct{ takes, held string }
			var got []line
			for _, record := range records {
				var takes, held []string
				for _, taken := range record.Takes {
					takes = append(takes, taken.Class)
				}
				for _, h := range record.Held {
					held = append(held, h.Class)
				}
				got = append(got, line{strings.Join(takes, ","), strings.Join(held, ",")})
			}
			want := []line{
				{SpecTerms.Name, ""},
				{GoingPlanWrites.Name, SpecTerms.Name},
				{ProjectArtifacts.Name, GoingPlanWrites.Name + "," + SpecTerms.Name},
			}
			if !slices.Equal(got, want) {
				t.Errorf("records %+v, want %+v", got, want)
			}
		})
	}
}
