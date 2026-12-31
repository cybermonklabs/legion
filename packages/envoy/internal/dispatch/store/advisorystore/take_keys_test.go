package advisorystore

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const heldAdvisoryLocks = `select locktype, classid, objid, objsubid, mode from pg_locks
	where pid = pg_backend_pid() and locktype = 'advisory' and granted`

// Each key a take gives out (Take.Keys), taken by a statement built from its SQL, takes the key that
// testdata/keys_at_base.txt records for its row's statement of that mode, for every row's
// statement held for a transaction: a caller's own statement over TakeKey locks what the registry's
// statements lock. So does the registry's statement over the key (TryKeys, WaitKeys) in that mode:
// a wait of an exclusive or a shared statement's key, an exclusive try of a try's key, and a shared
// try of a shared statement's key where the row tries shared.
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
				locked := func(send func(tx pgx.Tx)) []lockSnapshot {
					t.Helper()
					tx, err := pooled.Begin(ctx)
					must(t, err)
					defer func() { _ = tx.Rollback(context.Background()) }()
					send(tx)
					snapshots, err := tx.Query(ctx, heldAdvisoryLocks)
					must(t, err)
					got, err := pgx.CollectRows(snapshots, pgx.RowToStructByPos[lockSnapshot])
					must(t, err)
					return got
				}
				if got := locked(func(tx pgx.Tx) {
					_, err := tx.Exec(ctx, "select "+function+"("+keys[0].SQL+")", keys[0].Args...)
					must(t, err)
				}); !slices.Equal(got, []lockSnapshot{want.lock}) {
					t.Errorf("%s(%s) %v locks %+v, want %+v", function, keys[0].SQL, keys[0].Args, got, want.lock)
				}
				if !strings.HasPrefix(keys[0].Text, keys[0].row.Name+"/") {
					t.Errorf("key text %q names no row", keys[0].Text)
				}
				statements := map[string]KeyStatement{}
				switch statement.Mode {
				case Tried:
					statements["an exclusive try"] = TryKeys(Exclusive, keys...)
				case Exclusive:
					statements["an exclusive wait"] = WaitKeys(keys, []Mode{Exclusive})
				case Shared:
					statements["a shared wait"] = WaitKeys(keys, []Mode{Shared})
					if row.triesShared {
						statements["a shared try"] = TryKeys(Shared, keys...)
					}
				}
				for name, s := range statements {
					var answer *KeyAnswer
					got := locked(func(tx pgx.Tx) {
						batch := &pgx.Batch{}
						answer = QueueKeys(batch, s)
						must(t, tx.SendBatch(ctx, batch).Close())
					})
					if !slices.Equal(got, []lockSnapshot{want.lock}) {
						t.Errorf("%s of its key locks %+v, want %+v", name, got, want.lock)
					}
					if !slices.Equal(answer.Granted(), []int{0}) {
						t.Errorf("%s of its key was granted %v, want [0]", name, answer.Granted())
					}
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

func (r timerTest) records(dir string) []recordLine {
	r.t.Helper()
	stopRecording()
	records, _, err := ReadRecords(dir)
	must(r.t, err)
	return recordLines(records)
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

func (r timerTest) keys(q BatchSender, s KeyStatement) *KeyAnswer {
	r.t.Helper()
	batch := &pgx.Batch{}
	answer := QueueKeys(batch, s)
	must(r.t, q.SendBatch(r.ctx, batch).Close())
	return answer
}

// keysByNumber returns keys in the order of the numbers Postgres computes for them, both numbers of
// a two-number key, and those numbers.
func keysByNumber(t *testing.T, q RowQuerier, keys []TakeKey) ([]TakeKey, [][]int64) {
	t.Helper()
	type numbered struct {
		key     TakeKey
		numbers []int64
	}
	all := make([]numbered, len(keys))
	for i, key := range keys {
		all[i].key = key
		must(t, q.QueryRow(t.Context(), "select array["+key.SQL+"]::int8[]", key.Args...).Scan(&all[i].numbers))
	}
	slices.SortStableFunc(all, func(a, b numbered) int { return slices.Compare(a.numbers, b.numbers) })
	sorted, numbers := make([]TakeKey, len(all)), make([][]int64, len(all))
	for i, n := range all {
		sorted[i], numbers[i] = n.key, n.numbers
	}
	return sorted, numbers
}

type waiterLock struct {
	Object  uint32
	Mode    string
	Granted bool
}

func advisoryLocksOf(t *testing.T, q pgx.Tx, pid uint32) []waiterLock {
	t.Helper()
	rows, err := q.Query(t.Context(), `select objid, mode, granted from pg_locks
		where pid = $1 and locktype = 'advisory' order by objid, mode`, pid)
	must(t, err)
	locks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[waiterLock])
	must(t, err)
	return locks
}

// A try of keys goes on past a busy key: of three owner keys, the second held by another
// transaction, it answers the first and the third, and the read queued right behind it reads that
// answer in its own callback. The row observes one wait, the two keys share one hold to the commit,
// and the recorder writes the row once, as a try.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAKeyTryGoesOnPastABusyKey(t *testing.T) {
	r := instrumented(t, testPool(t, false))
	dir := recordInto(t)
	keys := OwnerLocks(Exclusive, []string{"issue:TRY-1", "issue:TRY-2", "issue:TRY-3"}).Keys()
	holder, tx := r.tx(), r.tx()
	r.holdLock(holder, OwnerWrite("issue:TRY-2"))
	batch := &pgx.Batch{}
	answer := QueueKeys(batch, TryKeys(Exclusive, keys...))
	var seen []int
	batch.Queue(`select 1`).Exec(func(pgconn.CommandTag) error {
		seen = slices.Clone(answer.Granted())
		return nil
	})
	must(t, tx.SendBatch(r.ctx, batch).Close())
	want := []int{0, 2}
	if !slices.Equal(seen, want) {
		t.Errorf("the read behind the try saw the grants %v, want %v", seen, want)
	}
	if got := answer.Granted(); !slices.Equal(got, want) {
		t.Errorf("the try was granted %v, want %v", got, want)
	}
	if listed, err := answer.Listed(), answer.Err(); len(listed) != 0 || err != nil {
		t.Errorf("the try listed %v and answered %v, want no list and no error", listed, err)
	}
	r.counts(&OwnerIssue, 1, 0)
	must(t, tx.Commit(r.ctx))
	r.counts(&OwnerIssue, 1, 1)
	if got, want := r.records(dir), []recordLine{{OwnerIssue.Name, "", true}}; !slices.Equal(got, want) {
		t.Errorf("records %+v, want %+v", got, want)
	}
}

// A wait for keys that its statement_timeout cuts answers its own error unchanged, every key's
// index in the order in which it waits for them, and the keys it took before the busy one: of three
// owner keys given in the order of their numbers, the second held by another transaction, under a
// bound of 300 ms set around it as store's QueueStatementTimeout sets one, the wait fails with
// SQLSTATE 57014, lists 0, 1 and 2, and was granted 0. The row observes one wait, of at least the
// bound, and no hold, and the recorder writes nothing.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAKeyWaitCutByItsBoundAnswersWhatItTookBefore(t *testing.T) {
	r := instrumented(t, testPool(t, false))
	dir := recordInto(t)
	holder, tx := r.tx(), r.tx()
	keys, _ := keysByNumber(t, tx, OwnerLocks(Exclusive, []string{"issue:CUT-1", "issue:CUT-2", "issue:CUT-3"}).Keys())
	r.holdLock(holder, OwnerWrite(keys[1].member))
	batch := &pgx.Batch{}
	batch.Queue(SaveStatementTimeout)
	batch.Queue(`select pg_catalog.set_config('statement_timeout', '300', true)`)
	answer := QueueKeys(batch, WaitKeys(keys, []Mode{Exclusive, Exclusive, Exclusive}))
	batch.Queue(RestoreStatementTimeout)
	err := tx.SendBatch(r.ctx, batch).Close()
	if !sqlstate.Read(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the batch answered %v, want SQLSTATE %s at the wait's bound of 300 ms", err, pgerrcode.QueryCanceled)
	}
	if answer.Err() != err {
		t.Errorf("the answer's error is %v, want the batch's %v", answer.Err(), err)
	}
	if _, own := answer.Err().(*pgconn.PgError); !own {
		t.Errorf("the answer's error is a %T, want Postgres's own *pgconn.PgError, unchanged", answer.Err())
	}
	if got, want := answer.Listed(), []int{0, 1, 2}; !slices.Equal(got, want) {
		t.Errorf("the wait listed %v, want %v", got, want)
	}
	if got, want := answer.Granted(), []int{0}; !slices.Equal(got, want) {
		t.Errorf("the wait was granted %v, want %v", got, want)
	}
	must(t, tx.Rollback(r.ctx))
	r.counts(&OwnerIssue, 1, 0)
	if _, seconds := r.samples(&OwnerIssue, waitMetric); seconds < 0.3 {
		t.Errorf("the cut wait observed %g s, want at least its bound of 300 ms", seconds)
	}
	if got := r.records(dir); len(got) != 0 {
		t.Errorf("records %+v, want none", got)
	}
}

// Two keys that share a number are both answered: two spellings of one person's machine-login key,
// which Postgres folds to one number, are both listed and granted by a wait, and both granted by a
// try, and the transaction holds the one lock.
func TestTwoKeysThatShareANumberAreBothAnswered(t *testing.T) {
	t.Parallel()
	pool := testPool(t, false)
	keys := append(LockMachineLoginApprovals("Alice@Example.com", Exclusive).Keys(), LockMachineLoginApprovals(" alice@example.com ", Exclusive).Keys()...)
	for _, c := range []struct {
		name   string
		s      KeyStatement
		listed []int
	}{
		{"a wait", WaitKeys(keys, []Mode{Exclusive, Exclusive}), []int{0, 1}},
		{"a try", TryKeys(Exclusive, keys...), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			tx, err := pool.Begin(ctx)
			must(t, err)
			defer func() { _ = tx.Rollback(context.Background()) }()
			batch := &pgx.Batch{}
			answer := QueueKeys(batch, c.s)
			must(t, tx.SendBatch(ctx, batch).Close())
			if got := answer.Listed(); !slices.Equal(got, c.listed) {
				t.Errorf("%s listed %v, want %v", c.name, got, c.listed)
			}
			if got, want := answer.Granted(), []int{0, 1}; !slices.Equal(got, want) {
				t.Errorf("%s was granted %v, want %v", c.name, got, want)
			}
			rows, err := tx.Query(ctx, heldAdvisoryLocks)
			must(t, err)
			held, err := pgx.CollectRows(rows, pgx.RowToStructByPos[lockSnapshot])
			must(t, err)
			if len(held) != 1 {
				t.Errorf("the transaction holds %+v, want the one lock of both spellings", held)
			}
		})
	}
}

// A wait for keys locks them in the order of their numbers, exclusive before shared on equal
// numbers, as Postgres shows while it waits. Three owner keys, given from the highest number down,
// wait behind another transaction's hold of the lowest holding nothing, so no key was taken before
// it; and one owner key, given shared and then exclusive, waits behind another transaction's shared
// hold for its exclusive lock holding no shared lock, so the exclusive lock comes first. Once the
// hold ends, each wait lists and is granted its keys in that order.
func TestAKeyWaitLocksInTheOrderOfItsNumbers(t *testing.T) {
	t.Parallel()
	pool := testPool(t, false)
	for _, c := range []struct {
		name  string
		keys  func(r timerTest, holder pgx.Tx) ([]TakeKey, []Mode, []waiterLock)
		order []int
	}{
		{"by number", func(r timerTest, holder pgx.Tx) ([]TakeKey, []Mode, []waiterLock) {
			keys, numbers := keysByNumber(r.t, holder, OwnerLocks(Exclusive, []string{"issue:ORDER-1", "issue:ORDER-2", "issue:ORDER-3"}).Keys())
			r.holdLock(holder, OwnerWrite(keys[0].member))
			return []TakeKey{keys[2], keys[1], keys[0]}, []Mode{Exclusive, Exclusive, Exclusive},
				[]waiterLock{{uint32(numbers[0][1]), "ExclusiveLock", false}}
		}, []int{2, 1, 0}},
		{"exclusive before shared", func(r timerTest, holder pgx.Tx) ([]TakeKey, []Mode, []waiterLock) {
			keys, numbers := keysByNumber(r.t, holder, OwnerLocks(Exclusive, []string{"issue:TIE-1"}).Keys())
			r.sql(holder, "select pg_advisory_xact_lock_shared("+keys[0].SQL+")", keys[0].Args...)
			return []TakeKey{keys[0], keys[0]}, []Mode{Shared, Exclusive},
				[]waiterLock{{uint32(numbers[0][1]), "ExclusiveLock", false}}
		}, []int{1, 0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := timerTest{t: t, ctx: testwait.Context(t), pool: pool}
			holder, waiter := r.tx(), r.tx()
			keys, modes, waiting := c.keys(r, holder)
			answer := make(chan *KeyAnswer, 1)
			answered, _ := r.aside(func(ctx context.Context) error {
				batch := &pgx.Batch{}
				answer <- QueueKeys(batch, WaitKeys(keys, modes))
				return waiter.SendBatch(ctx, batch).Close()
			})
			awaitQueuedBehind(t, holder, waiter.Conn().PgConn().PID(), answered)
			if got := advisoryLocksOf(t, holder, waiter.Conn().PgConn().PID()); !slices.Equal(got, waiting) {
				t.Errorf("the wait holds or waits for %+v, want %+v", got, waiting)
			}
			must(t, holder.Commit(r.ctx))
			must(t, testwait.Receive(t, "the wait to answer once the hold ended", answered))
			got := <-answer
			if !slices.Equal(got.Listed(), c.order) || !slices.Equal(got.Granted(), c.order) {
				t.Errorf("the wait listed %v and was granted %v, want %v for both", got.Listed(), got.Granted(), c.order)
			}
		})
	}
}

// A rollback to a savepoint begun before a statement over keys ends the hold of the keys it took,
// and the hold of keys taken before the savepoint lasts to the commit, as Postgres's locks do. In
// one transaction a wait takes spec-terms KEEP, and in a savepoint of it a wait takes spec-terms
// SAVE: the savepoint's rollback ends one hold and leaves the transaction holding one lock, and the
// commit ends the other.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument), which every registry take of the test binary observes.
func TestARollbackToASavepointEndsTheHoldOfTheKeysTakenAfterIt(t *testing.T) {
	r := instrumented(t, testPool(t, false))
	tx := r.tx()
	r.keys(tx, WaitKeys(LockSpecTerms("KEEP").Keys(), []Mode{Exclusive}))
	savepoint, err := tx.Begin(r.ctx)
	must(t, err)
	if got := r.keys(savepoint, WaitKeys(LockSpecTerms("SAVE").Keys(), []Mode{Exclusive})).Granted(); !slices.Equal(got, []int{0}) {
		t.Fatalf("the wait in the savepoint was granted %v, want [0]", got)
	}
	r.counts(&SpecTerms, 2, 0)
	must(t, savepoint.Rollback(r.ctx))
	r.counts(&SpecTerms, 2, 1)
	rows, err := tx.Query(r.ctx, heldAdvisoryLocks)
	must(t, err)
	held, err := pgx.CollectRows(rows, pgx.RowToStructByPos[lockSnapshot])
	must(t, err)
	if len(held) != 1 {
		t.Errorf("after the savepoint's rollback the transaction holds %+v, want the one lock taken before it", held)
	}
	must(t, tx.Commit(r.ctx))
	r.counts(&SpecTerms, 2, 2)
}

// The keys of a statement over keys are timed and recorded as the registry's own take of them is,
// on a pool with the registry's tracer alone and on one whose tracer is wrapped as store's are: a
// shared wait for two keys of one row observes one wait, shares one hold to the transaction's end,
// and adds one take to one recorded line; a try records a tried line; and a rollback to a
// savepoint begun before a take ends its hold, which was open until then. The control takes the
// same locks through the registry.
//
//nolint:paralleltest // it turns on the process's lock-order recorder and installs the process-wide timers.
func TestAKeyStatementIsTimedAndRecordedAsTheRegistrysTake(t *testing.T) {
	run := func(t *testing.T, pool *pgxpool.Pool, keyed bool) ([]recordLine, timerTest) {
		r := instrumented(t, pool)
		dir := recordInto(t)
		tx := r.tx()
		r.take(tx, LockSpecTerms("ACME-1"))
		heads := LockRepositoryHeadWrites([]string{"acme/web", "acme/api"})
		if keyed {
			r.keys(tx, WaitKeys(heads.Keys(), []Mode{Shared, Shared}))
		} else {
			r.take(tx, heads)
		}
		r.sql(tx, "savepoint sp_1")
		copies := TryProjectCopies("ACME")
		if keyed {
			if granted := r.keys(tx, TryKeys(Exclusive, copies.Keys()...)).Granted(); !slices.Equal(granted, []int{0}) {
				t.Fatalf("an uncontended try was granted %v, want [0]", granted)
			}
		} else if granted, err := copies.Try(r.ctx, tx); err != nil || !granted {
			t.Fatalf("an uncontended try answered %v, %v", granted, err)
		}
		r.counts(&ProjectCopies, 1, 0)
		r.sql(tx, "rollback to savepoint sp_1")
		r.counts(&ProjectCopies, 1, 1)
		must(t, tx.Commit(r.ctx))
		return r.records(dir), r
	}
	pools := []struct {
		name string
		pool *pgxpool.Pool
	}{{"the registry's tracer", testPool(t, false)}, {"store's wrapped tracer", storePool(t)}}
	for _, pool := range pools {
		for _, keyed := range []bool{false, true} {
			name := pool.name + "/the registry's take"
			if keyed {
				name = pool.name + "/a statement over keys"
			}
			t.Run(name, func(t *testing.T) {
				records, r := run(t, pool.pool, keyed)
				r.counts(&RepositoryDefaultBranch, 1, 1)
				r.counts(&SpecTerms, 1, 1)
				want := []recordLine{
					{SpecTerms.Name, "", false},
					{RepositoryDefaultBranch.Name, SpecTerms.Name, false},
					{ProjectCopies.Name, RepositoryDefaultBranch.Name + "," + SpecTerms.Name, true},
				}
				if !slices.Equal(records, want) {
					t.Errorf("records %+v, want %+v", records, want)
				}
			})
		}
	}
}

// A try of keys that took none answers no row, so it observes no wait, starts no hold and records
// nothing, as the registry's batched owner try that took no key does.
//
//nolint:paralleltest // it turns on the process's lock-order recorder and installs the process-wide timers.
func TestAKeyTryThatTookNoKeyObservesNothing(t *testing.T) {
	pool := testPool(t, false)
	for _, keyed := range []bool{false, true} {
		name := "the registry's batched owner try"
		if keyed {
			name = "a try of keys"
		}
		t.Run(name, func(t *testing.T) {
			r := instrumented(t, pool)
			dir := recordInto(t)
			holder, tx := r.tx(), r.tx()
			r.holdLock(holder, OwnerWrite("issue:NONE-1"))
			owner := OwnerLocks(Tried, []string{"issue:NONE-1"})
			if keyed {
				if granted := r.keys(tx, TryKeys(Exclusive, owner.Keys()...)).Granted(); len(granted) != 0 {
					t.Fatalf("the try took %v, a key another transaction holds", granted)
				}
			} else {
				batch := &pgx.Batch{}
				var locks Batch
				item := locks.Queue(batch, owner)
				results := locks.Send(r.ctx, tx, batch)
				rows, err := item.Query(results)
				must(t, err)
				for rows.Next() {
					t.Error("the owner try took a key another transaction holds")
				}
				must(t, rows.Err())
				must(t, results.Close())
			}
			must(t, tx.Commit(r.ctx))
			r.counts(&OwnerIssue, 0, 0)
			if got := r.records(dir); len(got) != 0 {
				t.Errorf("records %+v, want none", got)
			}
		})
	}
}

// A statement over keys whose batch's context ends before it answers observes no wait, starts no
// hold, adds no take to the recorder, and counts one cancellation, labelled by its row's name alone:
// a wait that its batch never ran, behind a statement of the batch that waits for another lock,
// and a wait that waits for its own key's holder.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestACancelledKeyStatementIsCountedNotTimed(t *testing.T) {
	pool := testPool(t, false)
	keys := LockSpecTerms("CANCEL").Keys()
	for _, c := range []struct {
		name   string
		hold   string
		before bool
	}{
		{"a statement its batch never ran", "select pg_advisory_xact_lock(7303)", true},
		{"a statement that waits", "select pg_advisory_xact_lock(" + keys[0].SQL + ")", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := instrumented(t, pool)
			dir := recordInto(t)
			holder, waiter := r.tx(), r.tx()
			args := keys[0].Args
			if c.before {
				args = nil
			}
			r.sql(holder, c.hold, args...)
			answered, cancel := r.aside(func(ctx context.Context) error {
				batch := &pgx.Batch{}
				if c.before {
					batch.Queue(c.hold)
				}
				QueueKeys(batch, WaitKeys(keys, []Mode{Exclusive}))
				return waiter.SendBatch(ctx, batch).Close()
			})
			awaitQueuedBehind(t, holder, waiter.Conn().PgConn().PID(), answered)
			cancel()
			if err := testwait.Receive(t, "the cancelled batch to answer", answered); !errors.Is(err, context.Canceled) {
				t.Fatalf("the cancelled batch answered %v, want its context's cancellation", err)
			}
			must(t, holder.Commit(r.ctx))
			r.counts(&SpecTerms, 0, 0)
			r.cancelledOnce(&SpecTerms)
			if got := r.records(dir); len(got) != 0 {
				t.Errorf("records %+v, want none", got)
			}
		})
	}
}

// On a connection without the registry's tracer a statement over keys observes its wait and starts
// no hold and no record, as the registry's own take there does.
//
//nolint:paralleltest // it turns on the process's lock-order recorder and installs the process-wide timers.
func TestAKeyStatementOnAConnectionWithoutTheTracerTimesItsWaitAlone(t *testing.T) {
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
	if got := r.keys(tx, WaitKeys(LockSpecTerms("ACME-1").Keys(), []Mode{Exclusive})).Granted(); !slices.Equal(got, []int{0}) {
		t.Fatalf("the wait was granted %v, want [0]", got)
	}
	must(t, tx.Commit(r.ctx))
	r.counts(&SpecTerms, 1, 0)
	if got := r.records(dir); len(got) != 0 {
		t.Errorf("records %+v, want none", got)
	}
}

// Each statement over keys panics where its keys or modes have no statement: no keys, keys of two
// rows, a wait for keys in another number of modes, a try in a mode the row does not try in, and
// a wait in a mode the row does not wait in.
func TestAStatementOverKeysRefusesKeysItCannotTake(t *testing.T) {
	t.Parallel()
	issue := OwnerLocks(Exclusive, []string{"issue:ACME-1"}).Keys()
	project := OwnerLocks(Exclusive, []string{"project:ACME"}).Keys()
	terms := LockSpecTerms("ACME-1").Keys()
	for _, c := range []struct {
		name string
		make func()
	}{
		{"a try of no keys", func() { TryKeys(Exclusive) }},
		{"a wait for no keys", func() { WaitKeys(nil, nil) }},
		{"a try of two rows' keys", func() { TryKeys(Exclusive, append(slices.Clone(issue), project...)...) }},
		{"a wait for two rows' keys", func() { WaitKeys(append(slices.Clone(issue), project...), []Mode{Exclusive, Exclusive}) }},
		{"a wait in fewer modes than keys", func() { WaitKeys(issue, nil) }},
		{"a try of a row that has no try", func() { TryKeys(Exclusive, terms...) }},
		{"a shared try of a row that tries only exclusive", func() { TryKeys(Shared, TryProjectCopies("ACME").Keys()...) }},
		{"a try in no lock mode", func() { TryKeys(Tried, issue...) }},
		{"a shared wait of a row taken only exclusive", func() { WaitKeys(terms, []Mode{Shared}) }},
	} {
		panicked := func() (panicked bool) {
			defer func() { panicked = recover() != nil }()
			c.make()
			return false
		}()
		if !panicked {
			t.Errorf("%s did not panic", c.name)
		}
	}
}
