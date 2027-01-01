package advisorystore

import (
	"context"
	"database/sql/driver"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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

var errUnencodable = errors.New("the argument cannot be encoded")

type unencodable struct{}

func (unencodable) Value() (driver.Value, error) { return nil, errUnencodable }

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
				switch {
				case statement.Mode == Tried:
					statements["an exclusive try"] = TryKeys(Exclusive, keys...)
				case row.takesKeysByText:
				case statement.Mode == Exclusive:
					statements["an exclusive wait"] = WaitKeys(keys, []Mode{Exclusive})
				case statement.Mode == Shared:
					statements["a shared wait"] = WaitKeys(keys, []Mode{Shared})
				}
				if statement.Mode == Shared && row.triesShared {
					statements["a shared try"] = TryKeys(Shared, keys...)
				}
				for name, s := range statements {
					var answer *KeyAnswer
					got := locked(func(tx pgx.Tx) {
						var locks Batch
						batch := &pgx.Batch{}
						answer = locks.QueueKeys(batch, s)
						must(t, locks.Send(ctx, tx, batch).Close())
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

func storePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	config := testPool(t, true).Config()
	config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer)
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	must(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func (r timerTest) keys(q BatchSender, s KeyStatement) *KeyAnswer {
	r.t.Helper()
	var locks Batch
	batch := &pgx.Batch{}
	answer := locks.QueueKeys(batch, s)
	must(r.t, locks.Send(r.ctx, q, batch).Close())
	return answer
}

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
	var locks Batch
	batch := &pgx.Batch{}
	answer := locks.QueueKeys(batch, TryKeys(Exclusive, keys...))
	var seen []int
	batch.Queue(`select 1`).Exec(func(pgconn.CommandTag) error {
		seen = slices.Clone(answer.Granted())
		return nil
	})
	must(t, locks.Send(r.ctx, tx, batch).Close())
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
	var locks Batch
	batch := &pgx.Batch{}
	batch.Queue(SaveStatementTimeout)
	batch.Queue(`select pg_catalog.set_config('statement_timeout', '300', true)`)
	answer := locks.QueueKeys(batch, WaitKeys(keys, []Mode{Exclusive, Exclusive, Exclusive}))
	batch.Queue(RestoreStatementTimeout)
	err := locks.Send(r.ctx, tx, batch).Close()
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
			var locks Batch
			batch := &pgx.Batch{}
			answer := locks.QueueKeys(batch, c.s)
			must(t, locks.Send(ctx, tx, batch).Close())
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
// numbers, as Postgres shows while it waits. Three issues' owner keys, given from the highest number
// down, wait behind another transaction's hold of the lowest holding nothing, so no key was taken
// before it. So do, in one wait, the owner keys of two issues, two artifacts and two projects, of
// which no two neighbours in number order are of one row, so a wait that sorted each row apart
// would take them in another order; and three repositories' default-branch keys, waited for shared
// behind an exclusive hold. One owner key, given shared and then exclusive, waits behind another
// transaction's shared hold for its exclusive lock holding no shared lock, so the exclusive lock
// comes first. Once the hold ends, each wait lists and is granted its keys in that order.
func TestAKeyWaitLocksInTheOrderOfItsNumbers(t *testing.T) {
	t.Parallel()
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
		{"across the owner rows", func(r timerTest, holder pgx.Tx) ([]TakeKey, []Mode, []waiterLock) {
			keys, numbers := keysByNumber(r.t, holder, OwnerLocks(Exclusive, []string{
				"issue:MIX-1", "issue:MIX-2", "artifact:00000000-0000-4000-8000-000000000071",
				"artifact:00000000-0000-4000-8000-000000000072", "project:MIX", "project:MIX-2",
			}).Keys())
			rows := make([]string, len(keys))
			for i, key := range keys {
				rows[i] = key.Row().Name
			}
			for i := 1; i < len(rows); i++ {
				if rows[i] == rows[i-1] {
					r.t.Fatalf("in the order of their numbers the owner keys are of the rows %q, two neighbours of one row, so a wait that sorted each row apart could take them in this order too", rows)
				}
			}
			r.holdLock(holder, OwnerWrite(keys[0].member))
			slices.Reverse(keys)
			return keys, slices.Repeat([]Mode{Exclusive}, len(keys)),
				[]waiterLock{{uint32(numbers[0][1]), "ExclusiveLock", false}}
		}, []int{5, 4, 3, 2, 1, 0}},
		{"repository-default-branch", func(r timerTest, holder pgx.Tx) ([]TakeKey, []Mode, []waiterLock) {
			keys, numbers := keysByNumber(r.t, holder, LockRepositoryHeadWrites([]string{"order/a", "order/b", "order/c"}).Keys())
			r.sql(holder, "select pg_advisory_xact_lock("+keys[0].SQL+")", keys[0].Args...)
			slices.Reverse(keys)
			return keys, []Mode{Shared, Shared, Shared},
				[]waiterLock{{uint32(numbers[0][0]), "ShareLock", false}}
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
			r := timerTest{t: t, ctx: testwait.Context(t), pool: testPool(t, false)}
			holder, waiter := r.tx(), r.tx()
			keys, modes, waiting := c.keys(r, holder)
			answer := make(chan *KeyAnswer, 1)
			answered, _ := r.aside(func(ctx context.Context) error {
				var locks Batch
				batch := &pgx.Batch{}
				answer <- locks.QueueKeys(batch, WaitKeys(keys, modes))
				return locks.Send(ctx, waiter, batch).Close()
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

// repository-default-branch's own shared statement over several repositories takes their keys in
// the order of their numbers, the order of a wait over them: of heads/a, heads/b and heads/c,
// whose numbers put heads/c first, it waits behind another transaction's exclusive hold of heads/c
// holding no lock, and holds the three once the hold ends.
func TestRepositoryHeadWritesTakeTheirKeysByNumber(t *testing.T) {
	t.Parallel()
	r := timerTest{t: t, ctx: testwait.Context(t), pool: testPool(t, false)}
	holder, waiter := r.tx(), r.tx()
	repos := []string{"heads/a", "heads/b", "heads/c"}
	keys, numbers := keysByNumber(t, holder, LockRepositoryHeadWrites(repos).Keys())
	r.sql(holder, "select pg_advisory_xact_lock("+keys[0].SQL+")", keys[0].Args...)
	answered, _ := r.aside(func(ctx context.Context) error {
		_, err := LockRepositoryHeadWrites(repos).Exec(ctx, waiter)
		return err
	})
	awaitQueuedBehind(t, holder, waiter.Conn().PgConn().PID(), answered)
	want := []waiterLock{{uint32(numbers[0][0]), "ShareLock", false}}
	if got := advisoryLocksOf(t, holder, waiter.Conn().PgConn().PID()); !slices.Equal(got, want) {
		t.Errorf("the head writes hold or wait for %+v, want %+v", got, want)
	}
	must(t, holder.Commit(r.ctx))
	must(t, testwait.Receive(t, "the head writes to take their keys once the hold ended", answered))
	rows, err := waiter.Query(r.ctx, heldAdvisoryLocks)
	must(t, err)
	held, err := pgx.CollectRows(rows, pgx.RowToStructByPos[lockSnapshot])
	must(t, err)
	if len(held) != len(repos) {
		t.Errorf("the head writes hold %+v, want the lock of each repository", held)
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
// shared wait for an issue's and a project's owner keys observes one wait for each row, starts one
// hold for each to the transaction's end, and adds one take of each row to one recorded line, as
// the registry's shared owner take does; a try records a tried line; and a rollback to a savepoint
// begun before a take ends its hold, which was open until then. The control takes the same locks
// through the registry.
//
//nolint:paralleltest // it turns on the process's lock-order recorder and installs the process-wide timers.
func TestAKeyStatementIsTimedAndRecordedAsTheRegistrysTake(t *testing.T) {
	run := func(t *testing.T, pool *pgxpool.Pool, keyed bool) ([]recordLine, timerTest) {
		r := instrumented(t, pool)
		dir := recordInto(t)
		tx := r.tx()
		r.take(tx, LockProjectArtifacts("ACME"))
		owners := OwnerLocks(Shared, []string{"issue:ACME-1", "project:ACME"})
		if keyed {
			r.keys(tx, WaitKeys(owners.Keys(), []Mode{Shared, Shared}))
		} else {
			r.take(tx, owners)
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
	}{{"the registry's tracer", testPool(t, true)}, {"store's wrapped tracer", storePool(t)}}
	for _, pool := range pools {
		for _, keyed := range []bool{false, true} {
			name := pool.name + "/the registry's take"
			if keyed {
				name = pool.name + "/a statement over keys"
			}
			t.Run(name, func(t *testing.T) {
				records, r := run(t, pool.pool, keyed)
				r.counts(&OwnerIssue, 1, 1)
				r.counts(&OwnerProject, 1, 1)
				r.counts(&ProjectArtifacts, 1, 1)
				owners := OwnerIssue.Name + "," + OwnerProject.Name
				want := []recordLine{
					{ProjectArtifacts.Name, "", false},
					{owners, ProjectArtifacts.Name, false},
					{ProjectCopies.Name, owners + "," + ProjectArtifacts.Name, true},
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
	pool := testPool(t, true)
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
				var locks Batch
				batch := &pgx.Batch{}
				if c.before {
					batch.Queue(c.hold)
				}
				locks.QueueKeys(batch, WaitKeys(keys, []Mode{Exclusive}))
				return locks.Send(ctx, waiter, batch).Close()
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
// rows that share no key form, a wait for keys in another number of modes, a try in a mode the row
// does not try in, a wait in a mode the row does not wait in, a wait over the keys of a row whose
// own statement takes several keys in the order of their text, and a wait for two
// repository-default-branch keys exclusive, of which a transaction takes one at most, the first of
// them that of an empty repository name included. A wait for one of them exclusive and the other
// shared is built, and so is an exclusive wait for one repository's key spelled in two cases, which
// is one key.
func TestAStatementOverKeysRefusesKeysItCannotTake(t *testing.T) {
	t.Parallel()
	issue := OwnerLocks(Exclusive, []string{"issue:ACME-1"}).Keys()
	copies := TryProjectCopies("ACME").Keys()
	terms := LockSpecTerms("ACME-1").Keys()
	heads := LockRepositoryHeadWrites([]string{"acme/web", "acme/api"}).Keys()
	spelledTwice := append(LockRepositoryDefaultBranch("Acme/Web").Keys(), LockRepositoryDefaultBranch("acme/web").Keys()...)
	unnamedFirst := append(LockRepositoryDefaultBranch("").Keys(), LockRepositoryDefaultBranch("acme/web").Keys()...)
	panics := func(build func()) (panicked bool) {
		defer func() { panicked = recover() != nil }()
		build()
		return false
	}
	for _, c := range []struct {
		name string
		make func()
	}{
		{"a try of no keys", func() { TryKeys(Exclusive) }},
		{"a wait for no keys", func() { WaitKeys(nil, nil) }},
		{"a try of an owner's and project-copies' keys", func() { TryKeys(Exclusive, append(slices.Clone(issue), copies...)...) }},
		{"a wait for an owner's and spec-terms' keys", func() { WaitKeys(append(slices.Clone(issue), terms...), []Mode{Exclusive, Exclusive}) }},
		{"a wait in fewer modes than keys", func() { WaitKeys(issue, nil) }},
		{"a try of a row that has no try", func() { TryKeys(Exclusive, terms...) }},
		{"a shared try of a row that tries only exclusive", func() { TryKeys(Shared, copies...) }},
		{"a try in no lock mode", func() { TryKeys(Tried, issue...) }},
		{"a shared wait of a row taken only exclusive", func() { WaitKeys(terms, []Mode{Shared}) }},
		{"a wait of session-owner, taken in the order of its logins", func() {
			WaitKeys(LockSessionOwners([]string{"alice"}).Keys(), []Mode{Exclusive})
		}},
		{"an exclusive wait for two repository-default-branch keys", func() { WaitKeys(heads, []Mode{Exclusive, Exclusive}) }},
		{"an exclusive wait for an empty repository name's key and another's", func() {
			WaitKeys(unnamedFirst, []Mode{Exclusive, Exclusive})
		}},
	} {
		if !panics(c.make) {
			t.Errorf("%s did not panic", c.name)
		}
	}
	for _, c := range []struct {
		name string
		make func()
	}{
		{"a wait for one repository-default-branch key exclusive and another shared", func() { WaitKeys(heads, []Mode{Exclusive, Shared}) }},
		{"an exclusive wait for one repository spelled twice", func() { WaitKeys(spelledTwice, []Mode{Exclusive, Exclusive}) }},
	} {
		if panics(c.make) {
			t.Errorf("%s panicked", c.name)
		}
	}
}

// An exclusive wait for one repository's default-branch key spelled in two cases waits for that one
// key: both entries are granted, the wait answers no error, and the transaction holds one exclusive
// advisory lock.
func TestAnExclusiveWaitForOneRepositorySpelledTwiceTakesItsKey(t *testing.T) {
	t.Parallel()
	r := timerTest{t: t, ctx: t.Context(), pool: testPool(t, false)}
	tx := r.tx()
	keys := append(LockRepositoryDefaultBranch("Acme/Web").Keys(), LockRepositoryDefaultBranch("acme/web").Keys()...)
	answer := r.keys(tx, WaitKeys(keys, []Mode{Exclusive, Exclusive}))
	if got := slices.Sorted(slices.Values(answer.Granted())); !slices.Equal(got, []int{0, 1}) || answer.Err() != nil {
		t.Errorf("the wait was granted %v and answered %v, want [0 1] and no error", answer.Granted(), answer.Err())
	}
	if held := r.held(tx); len(held) != 1 || held[0].Mode != "ExclusiveLock" {
		t.Errorf("the transaction holds %+v, want the one exclusive lock of the repository", held)
	}
}

func (r timerTest) held(tx pgx.Tx) []lockSnapshot {
	r.t.Helper()
	rows, err := tx.Query(r.ctx, heldAdvisoryLocks)
	must(r.t, err)
	held, err := pgx.CollectRows(rows, pgx.RowToStructByPos[lockSnapshot])
	must(r.t, err)
	return held
}

type modePool struct {
	name string
	pool *pgxpool.Pool
}

func execModes(t *testing.T) []modePool {
	t.Helper()
	pool := testPool(t, false)
	config := pool.Config()
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	exec, err := pgxpool.NewWithConfig(t.Context(), config)
	must(t, err)
	t.Cleanup(exec.Close)
	return []modePool{{"pgx's default mode", pool}, {"QueryExecModeExec", exec}}
}

func (r timerTest) cancelledNone() {
	r.t.Helper()
	for line := range strings.SplitSeq(strings.TrimSpace(string(r.met.Text(cancelledMetric))), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			r.t.Errorf("%s reads %q, want no series", cancelledMetric, line)
		}
	}
}

// A statement over keys queued behind a callback that fails on the client is still read: pgx runs
// no callback after one that answers an error, so Send wraps the callbacks queued before the
// statement, which Postgres ran, and the registry answers, times, holds and records it. In pgx's
// default mode and in QueryExecModeExec, behind a read whose callback answers pgx.ErrNoRows after
// reading its empty result, a wait and a try each answer their key granted and no error, their row
// observes one wait and, at the rollback, one hold, the recorder writes the row, the batch answers
// the callback's error, and the callback queued after the statement does not run.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysBehindAFailedCallbackIsReadAndTimed(t *testing.T) {
	for _, mode := range execModes(t) {
		for _, c := range []struct {
			name  string
			s     func() KeyStatement
			row   *Row
			tried bool
		}{
			{"a wait", func() KeyStatement { return WaitKeys(LockSpecTerms("BEHIND").Keys(), []Mode{Exclusive}) }, &SpecTerms, false},
			{"a try", func() KeyStatement { return TryKeys(Exclusive, TryProjectCopies("BEHIND").Keys()...) }, &ProjectCopies, true},
		} {
			t.Run(mode.name+"/"+c.name, func(t *testing.T) {
				r := instrumented(t, mode.pool)
				dir := recordInto(t)
				tx := r.tx()
				var locks Batch
				batch := &pgx.Batch{}
				batch.Queue(`select 1 where false`).QueryRow(func(row pgx.Row) error {
					var one int
					return row.Scan(&one)
				})
				answer := locks.QueueKeys(batch, c.s())
				ran := false
				batch.Queue(`select 1`).Exec(func(pgconn.CommandTag) error {
					ran = true
					return nil
				})
				if err := locks.Send(r.ctx, tx, batch).Close(); !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("the batch answered %v, want its failed callback's %v", err, pgx.ErrNoRows)
				}
				if ran {
					t.Error("the callback queued after the statement over keys ran")
				}
				if got, err := answer.Granted(), answer.Err(); !slices.Equal(got, []int{0}) || err != nil {
					t.Errorf("%s was granted %v and answered %v, want [0] and no error", c.name, got, err)
				}
				r.counts(c.row, 1, 0)
				must(t, tx.Rollback(r.ctx))
				r.counts(c.row, 1, 1)
				if got, want := r.records(dir), []recordLine{{c.row.Name, "", c.tried}}; !slices.Equal(got, want) {
					t.Errorf("records %+v, want %+v", got, want)
				}
			})
		}
	}
}

// A statement over keys behind an earlier failure of the server's in its part did not run:
// Postgres skips every statement of a pgx batch after a failure, and pgx hands the earlier error
// on to the reads after it, which the probe before the statement reads. In pgx's default mode and
// in QueryExecModeExec, a wait for an owner key queued behind a spec-terms wait that its bound of
// 300 ms cuts (SQLSTATE 57014), behind a read whose callback answers its division by zero (22012),
// behind one that reads that failure through Query and answers nothing, behind one that opens the
// rows of a division by zero at its first row and leaves them open, behind a statement with no
// callback whose text argument holds a NUL byte (22021), or behind a tracked take with such an
// argument whose callback answers nothing on its failure, answers ErrNotRun, in which errors.As
// finds no *pgconn.PgError, and no key; the owner row observes no wait and no hold, nothing counts
// as cancelled, the recorder writes nothing, and the batch answers the earlier failure. The cut
// wait answers its own 57014 and observes its own wait.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysBehindAServerFailureDidNotRun(t *testing.T) {
	for _, mode := range execModes(t) {
		for _, c := range []struct {
			name   string
			before func(r timerTest, batch *pgx.Batch, locks *Batch) *KeyAnswer
			code   string
		}{
			{"behind a wait its bound cuts", func(r timerTest, batch *pgx.Batch, locks *Batch) *KeyAnswer {
				keys := LockSpecTerms("CUT-BEFORE").Keys()
				r.sql(r.tx(), "select pg_advisory_xact_lock("+keys[0].SQL+")", keys[0].Args...)
				batch.Queue(SaveStatementTimeout)
				batch.Queue(`select pg_catalog.set_config('statement_timeout', '300', true)`)
				return locks.QueueKeys(batch, WaitKeys(keys, []Mode{Exclusive}))
			}, pgerrcode.QueryCanceled},
			{"behind a callback that answers the failure it read", func(_ timerTest, batch *pgx.Batch, _ *Batch) *KeyAnswer {
				batch.Queue(`select 1/0`).QueryRow(func(row pgx.Row) error {
					var one int
					return row.Scan(&one)
				})
				return nil
			}, pgerrcode.DivisionByZero},
			{"behind a callback that drops the failure it read", func(_ timerTest, batch *pgx.Batch, _ *Batch) *KeyAnswer {
				batch.Queue(`select 1/0`).Fn = func(results pgx.BatchResults) error {
					rows, _ := results.Query()
					rows.Close()
					return nil
				}
				return nil
			}, pgerrcode.DivisionByZero},
			{"behind a callback that leaves the rows of its failure open", func(_ timerTest, batch *pgx.Batch, _ *Batch) *KeyAnswer {
				batch.Queue(`select 1/(random()*0)::int`).Fn = func(results pgx.BatchResults) error {
					_, _ = results.Query()
					return nil
				}
				return nil
			}, pgerrcode.DivisionByZero},
			{"behind a statement with no callback whose argument fails", func(_ timerTest, batch *pgx.Batch, _ *Batch) *KeyAnswer {
				batch.Queue(`select $1::text`, "nul\x00byte")
				return nil
			}, pgerrcode.CharacterNotInRepertoire},
			{"behind a tracked take whose callback drops its failure", func(_ timerTest, batch *pgx.Batch, locks *Batch) *KeyAnswer {
				take := LockSpecTerms("nul\x00byte")
				sql, args := take.SQL()
				q := batch.Queue(sql, args...)
				q.Fn = func(results pgx.BatchResults) error {
					_, _ = results.Exec()
					return nil
				}
				locks.Track(q, take)
				return nil
			}, pgerrcode.CharacterNotInRepertoire},
		} {
			t.Run(mode.name+"/"+c.name, func(t *testing.T) {
				r := instrumented(t, mode.pool)
				dir := recordInto(t)
				tx := r.tx()
				var locks Batch
				batch := &pgx.Batch{}
				cut := c.before(r, batch, &locks)
				answer := locks.QueueKeys(batch, WaitKeys(OwnerLocks(Exclusive, []string{"issue:NOT-RUN"}).Keys(), []Mode{Exclusive}))
				if cut != nil {
					batch.Queue(RestoreStatementTimeout)
				}
				if err := locks.Send(r.ctx, tx, batch).Close(); !sqlstate.Read(err).Is(c.code) {
					t.Fatalf("the batch answered %v, want the earlier failure's SQLSTATE %s", err, c.code)
				}
				var server *pgconn.PgError
				if err := answer.Err(); !errors.Is(err, ErrNotRun) {
					t.Errorf("the wait behind the failure answered %v, want %v", err, ErrNotRun)
				}
				if errors.As(answer.Err(), &server) {
					t.Errorf("the wait behind the failure answered %v, in which errors.As finds the server's error %v", answer.Err(), server)
				}
				if listed, granted := answer.Listed(), answer.Granted(); len(listed) != 0 || len(granted) != 0 {
					t.Errorf("the wait behind the failure listed %v and was granted %v, want nothing", listed, granted)
				}
				if cut != nil {
					if !sqlstate.Read(cut.Err()).Is(pgerrcode.QueryCanceled) || !errors.As(cut.Err(), &server) {
						t.Errorf("the cut wait answered %v, want its own SQLSTATE %s", cut.Err(), pgerrcode.QueryCanceled)
					}
				}
				must(t, tx.Rollback(r.ctx))
				r.counts(&OwnerIssue, 0, 0)
				if cut != nil {
					r.counts(&SpecTerms, 1, 0)
				}
				r.cancelledNone()
				if got := r.records(dir); len(got) != 0 {
					t.Errorf("records %+v, want none", got)
				}
			})
		}
	}
}

// A statement over keys behind a callback whose read failed on the client ran, but in pgx's
// default mode pgx hands that failure on to every later read of the batch, so its answer cannot be
// read. Behind a read whose callback scans text into an int, right behind it or behind the save and
// the set of a statement_timeout as store's QueueStatementTimeout queues them, as the turn queue
// does, which take that failure before the probe can, a wait in that mode answers ErrNotRead, which
// is not ErrNotRun and in which errors.As finds no *pgconn.PgError, lists and was granted nothing,
// observes no wait and no hold and is not recorded, while the transaction holds the key that
// Postgres took. In QueryExecModeExec pgx reads on past that failure, and the wait is granted its
// key, which its row observes one wait for and, at the rollback, one hold, and the recorder writes.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysBehindAFailedClientReadIsRunAndUnread(t *testing.T) {
	for _, mode := range execModes(t) {
		for _, c := range []struct {
			name    string
			timeout bool
		}{
			{"right behind the callback", false},
			{"behind a statement_timeout's save and set", true},
		} {
			t.Run(mode.name+"/"+c.name, func(t *testing.T) {
				handsOn := mode.pool.Config().ConnConfig.DefaultQueryExecMode != pgx.QueryExecModeExec
				r := instrumented(t, mode.pool)
				dir := recordInto(t)
				tx := r.tx()
				var locks Batch
				batch := &pgx.Batch{}
				batch.Queue(`select 'not a number'::text`).QueryRow(func(row pgx.Row) error {
					var number int
					return row.Scan(&number)
				})
				if c.timeout {
					batch.Queue(SaveStatementTimeout)
					batch.Queue(`select pg_catalog.set_config('statement_timeout', '30000', true)`)
				}
				answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("UNREAD").Keys(), []Mode{Exclusive}))
				if c.timeout {
					batch.Queue(RestoreStatementTimeout)
				}
				if err := locks.Send(r.ctx, tx, batch).Close(); err == nil {
					t.Fatal("the batch answered no error, want its callback's failure to scan text into an int")
				}
				rows, err := tx.Query(r.ctx, heldAdvisoryLocks)
				must(t, err)
				held, err := pgx.CollectRows(rows, pgx.RowToStructByPos[lockSnapshot])
				must(t, err)
				if len(held) != 1 {
					t.Errorf("the transaction holds %+v, want the one lock of the wait, which Postgres ran", held)
				}
				var server *pgconn.PgError
				switch {
				case !handsOn:
					if got, err := answer.Granted(), answer.Err(); !slices.Equal(got, []int{0}) || err != nil {
						t.Errorf("the wait was granted %v and answered %v, want [0] and no error", got, err)
					}
				case !errors.Is(answer.Err(), ErrNotRead) || errors.Is(answer.Err(), ErrNotRun) || errors.As(answer.Err(), &server):
					t.Errorf("the wait answered %v, want %v alone", answer.Err(), ErrNotRead)
				case len(answer.Listed()) != 0 || len(answer.Granted()) != 0:
					t.Errorf("the unread wait listed %v and was granted %v, want nothing", answer.Listed(), answer.Granted())
				}
				must(t, tx.Rollback(r.ctx))
				want := []recordLine{{SpecTerms.Name, "", false}}
				if handsOn {
					r.counts(&SpecTerms, 0, 0)
					want = nil
				} else {
					r.counts(&SpecTerms, 1, 1)
				}
				if got := r.records(dir); !slices.Equal(got, want) {
					t.Errorf("records %+v, want %+v", got, want)
				}
			})
		}
	}
}

// A statement over keys in a batch that pgx fails to send did not run: pgx encodes every argument
// before it writes the batch, and one whose Value fails fails the batch before any statement of it
// is read, in pgx's default mode as an ErrPreprocessingBatch and in QueryExecModeExec as the
// encoding's own failure, neither a *pgconn.PgError. In both, a wait answers ErrNotRun, lists and
// was granted nothing, and the transaction holds no lock; its row observes no wait and no hold, and
// nothing is recorded or counted as cancelled.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysInABatchPgxCannotSendDidNotRun(t *testing.T) {
	for _, mode := range execModes(t) {
		t.Run(mode.name, func(t *testing.T) {
			r := instrumented(t, mode.pool)
			dir := recordInto(t)
			tx := r.tx()
			var locks Batch
			batch := &pgx.Batch{}
			batch.Queue(`select $1::text`, unencodable{})
			answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("UNSENT").Keys(), []Mode{Exclusive}))
			var server *pgconn.PgError
			if err := locks.Send(r.ctx, tx, batch).Close(); !errors.Is(err, errUnencodable) || errors.As(err, &server) {
				t.Fatalf("the batch answered %v, want pgx's failure to encode the argument: %v", err, errUnencodable)
			}
			if !errors.Is(answer.Err(), ErrNotRun) || errors.As(answer.Err(), &server) {
				t.Errorf("the wait in the unsent batch answered %v, want %v alone", answer.Err(), ErrNotRun)
			}
			if listed, granted := answer.Listed(), answer.Granted(); len(listed) != 0 || len(granted) != 0 {
				t.Errorf("the wait in the unsent batch listed %v and was granted %v, want nothing", listed, granted)
			}
			rows, err := tx.Query(r.ctx, heldAdvisoryLocks)
			must(t, err)
			held, err := pgx.CollectRows(rows, pgx.RowToStructByPos[lockSnapshot])
			must(t, err)
			if len(held) != 0 {
				t.Errorf("the transaction holds %+v, want no lock from a batch pgx never sent", held)
			}
			must(t, tx.Rollback(r.ctx))
			r.counts(&SpecTerms, 0, 0)
			r.cancelledNone()
			if got := r.records(dir); len(got) != 0 {
				t.Errorf("records %+v, want none", got)
			}
		})
	}
}

// The results of a part that holds a statement over keys are read by Close alone: their Exec, Query
// and QueryRow, and the readers of a QueuedTake given them, read nothing and answer
// errKeysReadByClose, and Close then reads the whole part. In pgx's default mode and in
// QueryExecModeExec, in a part with no take, a hand read that scans the text of the part's first
// statement into an int is refused, Close answers no error, and the wait behind it is granted its
// key and answers no error. In QueryExecModeExec, in a part with a try of project-copies and an
// argument pgx cannot encode after the wait, a hand read of the try through its QueuedTake is
// refused, Close answers pgx's failure to encode, and the wait answers ErrNotRun, lists and was
// granted nothing, and the transaction holds no lock; in pgx's default mode pgx closes the
// connection where it fails to encode an argument behind statements it has queued, so that layout
// leaves nothing to hold. In each, no wait answers ErrNotRun while its transaction holds its key.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAPartThatHoldsAStatementOverKeysIsReadByCloseAlone(t *testing.T) {
	modes := execModes(t)
	for _, mode := range modes {
		t.Run(mode.name+"/a hand read of a part with no take", func(t *testing.T) {
			r := instrumented(t, mode.pool)
			tx := r.tx()
			var locks Batch
			batch := &pgx.Batch{}
			batch.Queue(`select 'not a number'::text`)
			answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("BY-HAND").Keys(), []Mode{Exclusive}))
			results := locks.Send(r.ctx, tx, batch)
			var number int
			if err := results.QueryRow().Scan(&number); !errors.Is(err, errKeysReadByClose) {
				t.Errorf("the hand read answered %v, want %v", err, errKeysReadByClose)
			}
			if err := results.Close(); err != nil {
				t.Errorf("the batch answered %v, want no error", err)
			}
			held := r.held(tx)
			if errors.Is(answer.Err(), ErrNotRun) && len(held) != 0 {
				t.Errorf("the wait answered %v while its transaction holds %+v", answer.Err(), held)
			}
			if got, err := answer.Granted(), answer.Err(); !slices.Equal(got, []int{0}) || err != nil {
				t.Errorf("the wait was granted %v and answered %v, want [0] and no error", got, err)
			}
			must(t, tx.Rollback(r.ctx))
		})
	}
	exec := modes[1]
	t.Run(exec.name+"/a hand read through a take of its part", func(t *testing.T) {
		r := instrumented(t, exec.pool)
		dir := recordInto(t)
		tx := r.tx()
		var locks Batch
		batch := &pgx.Batch{}
		item := locks.Queue(batch, TryProjectCopies("BY-HAND"))
		answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("BY-HAND").Keys(), []Mode{Exclusive}))
		batch.Queue(`select $1::text`, unencodable{})
		results := locks.Send(r.ctx, tx, batch)
		if _, err := item.Exec(results); !errors.Is(err, errKeysReadByClose) {
			t.Errorf("the hand read of the try answered %v, want %v", err, errKeysReadByClose)
		}
		var server *pgconn.PgError
		if err := results.Close(); !errors.Is(err, errUnencodable) || errors.As(err, &server) {
			t.Errorf("the batch answered %v, want pgx's failure to encode the argument: %v", err, errUnencodable)
		}
		held := r.held(tx)
		if errors.Is(answer.Err(), ErrNotRun) && len(held) != 0 {
			t.Errorf("the wait answered %v while its transaction holds %+v", answer.Err(), held)
		}
		if !errors.Is(answer.Err(), ErrNotRun) || errors.Is(answer.Err(), ErrNotRead) || errors.As(answer.Err(), &server) {
			t.Errorf("the wait in the unsent batch answered %v, want %v alone", answer.Err(), ErrNotRun)
		}
		if listed, granted := answer.Listed(), answer.Granted(); len(listed) != 0 || len(granted) != 0 {
			t.Errorf("the wait in the unsent batch listed %v and was granted %v, want nothing", listed, granted)
		}
		if len(held) != 0 {
			t.Errorf("the transaction holds %+v, want no lock from a batch pgx never sent", held)
		}
		must(t, tx.Rollback(r.ctx))
		r.counts(&ProjectCopies, 0, 0)
		r.counts(&SpecTerms, 0, 0)
		r.cancelledNone()
		if got := r.records(dir); len(got) != 0 {
			t.Errorf("records %+v, want none", got)
		}
	})
}

type cutSender struct {
	q       BatchSender
	cut     func([]*pgx.QueuedQuery) int
	between func()
}

func (s cutSender) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	cut := s.cut(batch.QueuedQueries)
	rest := &pgx.Batch{QueuedQueries: batch.QueuedQueries[cut:]}
	return &splitResults{
		BatchResults: s.q.SendBatch(ctx, &pgx.Batch{QueuedQueries: batch.QueuedQueries[:cut:cut]}),
		next: func() pgx.BatchResults {
			if s.between != nil {
				s.between()
			}
			return s.q.SendBatch(ctx, rest)
		},
	}
}

func keysAt(locks *Batch) func([]*pgx.QueuedQuery) int {
	return func(queued []*pgx.QueuedQuery) int {
		return slices.IndexFunc(queued, func(q *pgx.QueuedQuery) bool { return locks.keys[q] != nil })
	}
}

// A statement over keys of a part that a sender sends as two pgx batches, sending the second only
// where the first answers no failure, answers by its own pgx batch: its probe counts only where it
// answers in that pgx batch, and where the probe went out in an earlier one, the statement is the
// first of its own pgx batch and its own result is its answer. In pgx's default mode and in
// QueryExecModeExec, a wait whose probe ends a first pgx batch that ran, and in QueryExecModeExec a
// wait behind a first pgx batch whose callback failed on the client, which pgx does not answer as
// that pgx batch's failure, are each granted their key, answer no error, observe one wait and, at
// the rollback, one hold, and the recorder writes their row. A wait behind a first pgx batch that
// pgx never sent; in pgx's default mode, a wait behind a first pgx batch whose callback failed on
// the client, which pgx hands on to the probe as that pgx batch's failure; and a wait whose own pgx
// batch pgx never sent, behind a first pgx batch that ran a callback: each answers ErrNotRun, lists
// and was granted nothing, and leaves the transaction no lock, its row observes no wait and no
// hold, and nothing is recorded or counted as cancelled. No wait answers ErrNotRun while its
// transaction holds its key.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysAnswersByItsOwnPgxBatch(t *testing.T) {
	notANumber := errors.New("the callback read no number")
	readsANumber := func(batch *pgx.Batch) {
		batch.Queue(`select 'not a number'::text`).Fn = func(results pgx.BatchResults) error {
			var number int
			if results.QueryRow().Scan(&number) != nil {
				return notANumber
			}
			return nil
		}
	}
	for _, mode := range execModes(t) {
		for _, c := range []struct {
			name         string
			queue        func(*pgx.Batch)
			before       int
			failure      error
			runs         bool
			handsOnStops bool
		}{
			{"its probe ending a first pgx batch that ran", func(*pgx.Batch) {}, 0, nil, true, false},
			{"behind a first pgx batch that pgx never sent", func(batch *pgx.Batch) {
				batch.Queue(`select $1::text`, unencodable{})
			}, 0, errUnencodable, false, false},
			{"behind a first pgx batch whose callback failed on the client", readsANumber, 0, notANumber, true, true},
			{"its own pgx batch never sent, behind a first pgx batch that ran a callback", func(batch *pgx.Batch) {
				batch.Queue(`select 1`).Fn = func(results pgx.BatchResults) error {
					_, err := results.Exec()
					return err
				}
				batch.Queue(`select $1::text`, unencodable{})
			}, 2, errUnencodable, false, false},
		} {
			t.Run(mode.name+"/"+c.name, func(t *testing.T) {
				handsOn := mode.pool.Config().ConnConfig.DefaultQueryExecMode != pgx.QueryExecModeExec
				r := instrumented(t, mode.pool)
				dir := recordInto(t)
				tx := r.tx()
				var locks Batch
				batch := &pgx.Batch{}
				c.queue(batch)
				answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("APART").Keys(), []Mode{Exclusive}))
				keys := keysAt(&locks)
				sender := cutSender{q: tx, cut: func(queued []*pgx.QueuedQuery) int { return keys(queued) - c.before }}
				if err := locks.Send(r.ctx, sender, batch).Close(); !errors.Is(err, c.failure) || (c.failure == nil) != (err == nil) {
					t.Errorf("the batch answered %v, want %v", err, c.failure)
				}
				held := r.held(tx)
				if errors.Is(answer.Err(), ErrNotRun) && len(held) != 0 {
					t.Errorf("the wait answered %v while its transaction holds %+v", answer.Err(), held)
				}
				if c.runs && !(c.handsOnStops && handsOn) {
					if got, err := answer.Granted(), answer.Err(); !slices.Equal(got, []int{0}) || err != nil {
						t.Errorf("the wait was granted %v and answered %v, want [0] and no error", got, err)
					}
					if len(held) != 1 {
						t.Errorf("the transaction holds %+v, want the wait's one lock", held)
					}
					r.counts(&SpecTerms, 1, 0)
					must(t, tx.Rollback(r.ctx))
					r.counts(&SpecTerms, 1, 1)
					if got, want := r.records(dir), []recordLine{{SpecTerms.Name, "", false}}; !slices.Equal(got, want) {
						t.Errorf("records %+v, want %+v", got, want)
					}
					return
				}
				var server *pgconn.PgError
				if !errors.Is(answer.Err(), ErrNotRun) || errors.Is(answer.Err(), ErrNotRead) || errors.As(answer.Err(), &server) {
					t.Errorf("the unsent wait answered %v, want %v alone", answer.Err(), ErrNotRun)
				}
				if listed, granted := answer.Listed(), answer.Granted(); len(listed) != 0 || len(granted) != 0 {
					t.Errorf("the unsent wait listed %v and was granted %v, want nothing", listed, granted)
				}
				if len(held) != 0 {
					t.Errorf("the transaction holds %+v, want no lock from a pgx batch pgx never sent", held)
				}
				must(t, tx.Rollback(r.ctx))
				r.counts(&SpecTerms, 0, 0)
				r.cancelledNone()
				if got := r.records(dir); len(got) != 0 {
					t.Errorf("records %+v, want none", got)
				}
			})
		}
	}
}

type pgxBatchEnd uint8

const (
	contextEnds pgxBatchEnd = iota
	connectionCloses
	backendEnds
)

var pgxBatchEnds = []pgxBatchEnd{contextEnds, connectionCloses, backendEnds}

func (e pgxBatchEnd) String() string {
	switch e {
	case contextEnds:
		return "its context ended before the send"
	case connectionCloses:
		return "its connection closed before the send"
	}
	return "its backend ended before the send"
}

func (r timerTest) between(e pgxBatchEnd, tx pgx.Tx, cancel context.CancelFunc) func() {
	switch e {
	case contextEnds:
		return cancel
	case connectionCloses:
		return func() { must(r.t, tx.Conn().Close(r.ctx)) }
	}
	pid := tx.Conn().PgConn().PID()
	return func() { r.terminate(pid) }
}

func (r timerTest) terminate(pid uint32) {
	r.t.Helper()
	var ended bool
	must(r.t, r.pool.QueryRow(r.ctx, `select pg_terminate_backend($1, 10000)`, pid).Scan(&ended))
	if !ended {
		r.t.Fatalf("backend %d did not end within 10 s", pid)
	}
}

func keptOpen(t *testing.T, mode modePool) modePool {
	t.Helper()
	config := mode.pool.Config()
	config.ConnConfig.OnPgError = func(*pgconn.PgConn, *pgconn.PgError) bool { return true }
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	must(t, err)
	t.Cleanup(pool.Close)
	return modePool{mode.name + ", a fatal failure kept open", pool}
}

func (r timerTest) prepare(tx pgx.Tx, sql string) {
	r.t.Helper()
	_, err := tx.Conn().Prepare(r.ctx, sql, sql)
	must(r.t, err)
}

type endedBatch struct {
	mode modePool
	end  pgxBatchEnd
}

func endedBatches(t *testing.T) []endedBatch {
	t.Helper()
	modes := execModes(t)
	var cases []endedBatch
	for _, mode := range modes {
		for _, end := range pgxBatchEnds {
			cases = append(cases, endedBatch{mode: mode, end: end})
		}
	}
	return append(cases, endedBatch{mode: keptOpen(t, modes[0]), end: backendEnds})
}

func (c endedBatch) name() string { return c.mode.name + "/" + c.end.String() }

func (c endedBatch) answered(t *testing.T, err error) {
	t.Helper()
	switch {
	case c.end == backendEnds && !sqlstate.Read(err).Is(pgerrcode.AdminShutdown):
		t.Errorf("the batch answered %v, want the ended backend's SQLSTATE %s", err, pgerrcode.AdminShutdown)
	case err == nil:
		t.Error("the batch answered no error, want the failure of the statement's pgx batch")
	}
}

// A statement over keys that is the first statement of its own pgx batch, behind a first pgx batch
// that ran its probe, holds nothing where that pgx batch never answers it: pgx does not send the pgx
// batch, or the connection ends before the statement answers, though pgx reads it there, in
// QueryExecModeExec always and in pgx's default mode where the connection ends after the send, and
// answers it that failure. In pgx's default mode and in QueryExecModeExec, with the statement
// prepared on its connection so that its pgx batch needs no round trip of its own: where the part's
// context ended before the second pgx batch, a wait answers ErrNotRun, in which errors.As finds no
// *pgconn.PgError, lists and was granted nothing, and leaves the transaction no lock, its row
// observes no wait and no hold, it counts one cancellation, and nothing is recorded; where the
// connection closed before the second pgx batch, a wait behind a try of project-copies, which the
// first pgx batch ran against the part's T0, answers ErrNotRun alone and lists and was granted
// nothing, its row observes no wait and no hold, nothing counts as cancelled, and the recorder
// writes the try alone; where another session ended the backend between the two pgx batches, a wait
// answers ErrNotRun alone and lists and was granted nothing, its row observes no wait and no hold,
// nothing counts as cancelled, nothing is recorded, and the batch answers the backend's fatal
// failure (SQLSTATE 57P01). In pgx's default mode the backend's end is also run with pgx keeping the
// connection open on a fatal failure, as pgx does where a server translates "FATAL": the same
// holds. In QueryExecModeExec pgx hands the statement's read no fatal failure on an open
// connection: one that arrives before any result stops MultiResultReader.NextResult, whose Close,
// which Query calls, reads on to the connection's end and closes it, and one that ends the wait
// arrives after the rows the wait lists, so Query answers no error and the failure is the
// statement's own.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysFirstInAPgxBatchThatNeverAnsweredItHoldsNothing(t *testing.T) {
	for _, c := range endedBatches(t) {
		t.Run(c.name(), func(t *testing.T) {
			r := instrumented(t, c.mode.pool)
			dir := recordInto(t)
			tx := r.tx()
			ctx, cancel := context.WithCancel(r.ctx)
			defer cancel()
			var locks Batch
			batch := &pgx.Batch{}
			if c.end == connectionCloses {
				locks.Queue(batch, TryProjectCopies("UNSENT"))
			}
			s := WaitKeys(LockSpecTerms("UNSENT").Keys(), []Mode{Exclusive})
			r.prepare(tx, s.sql)
			answer := locks.QueueKeys(batch, s)
			c.answered(t, locks.Send(ctx, cutSender{q: tx, cut: keysAt(&locks), between: r.between(c.end, tx, cancel)}, batch).Close())
			var server *pgconn.PgError
			if !errors.Is(answer.Err(), ErrNotRun) || errors.Is(answer.Err(), ErrNotRead) || errors.As(answer.Err(), &server) {
				t.Errorf("the wait its pgx batch never answered gave %v, want %v alone", answer.Err(), ErrNotRun)
			}
			if listed, granted := answer.Listed(), answer.Granted(); len(listed) != 0 || len(granted) != 0 {
				t.Errorf("the wait its pgx batch never answered listed %v and was granted %v, want nothing", listed, granted)
			}
			var want []recordLine
			switch c.end {
			case contextEnds:
				if held := r.held(tx); len(held) != 0 {
					t.Errorf("the transaction holds %+v, want no lock from a pgx batch pgx never sent", held)
				}
				must(t, tx.Rollback(r.ctx))
				r.cancelledOnce(&SpecTerms)
			case connectionCloses:
				r.cancelledNone()
				want = []recordLine{{ProjectCopies.Name, "", true}}
			default:
				r.cancelledNone()
			}
			r.counts(&SpecTerms, 0, 0)
			if got := r.records(dir); !slices.Equal(got, want) {
				t.Errorf("records %+v, want %+v", got, want)
			}
		})
	}
}

// A statement over keys that a caller sends without Batch.Send, which the registry then does not
// answer exactly, is read without a panic where pgx does not send its pgx batch. In
// QueryExecModeExec, which still reads it there, a wait on a connection closed before the send
// answers an error, and so does the batch.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument), which every registry take of the test binary reaches.
func TestAStatementOverKeysSentWithoutSendIsRead(t *testing.T) {
	r := instrumented(t, execModes(t)[1].pool)
	tx := r.tx()
	var locks Batch
	batch := &pgx.Batch{}
	answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("BARE").Keys(), []Mode{Exclusive}))
	must(t, tx.Conn().Close(r.ctx))
	if err := tx.SendBatch(r.ctx, batch).Close(); err == nil {
		t.Error("the batch answered no error, want pgx's failure to send it on a closed connection")
	}
	if answer.Err() == nil {
		t.Error("the wait answered no error, want one for a pgx batch pgx never sent")
	}
}

type ownRewritersOnly struct {
	t *testing.T
	q BatchSender
}

func (s ownRewritersOnly) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, q := range batch.QueuedQueries {
		for _, arg := range q.Arguments {
			if _, rewrites := arg.(pgx.QueryRewriter); rewrites && !OwnRewriter(arg) {
				s.t.Errorf("%q carries the rewriter %T, which OwnRewriter does not name", q.SQL, arg)
			}
		}
	}
	return copyingSender{s.q}.SendBatch(ctx, batch)
}

// Store's transactions send a batch as copies of its items, each callback handed results whose rows
// refuse Conn, and refuse an item whose argument rewrites its query unless the registry names that
// argument its own (OwnRewriter). Every such argument that Send puts on a part's statements is one
// OwnRewriter names, and, sent as copies: in a part with a wait for an issue-rank key and a wait
// over a spec-terms key, the wait over keys is granted its key and answers no error, and its row
// observes one wait and, at the rollback, one hold; a wait over keys queued behind another
// transaction's hold of its key, whose batch's context then ends, observes no wait and no hold and
// counts one cancellation.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument), which every registry take of the test binary reaches.
func TestAStatementOverKeysThatItsSenderCopiesIsAnswered(t *testing.T) {
	pool := testPool(t, true)
	keys := LockSpecTerms("COPIED").Keys()
	t.Run("granted", func(t *testing.T) {
		r := instrumented(t, pool)
		tx := r.tx()
		var locks Batch
		batch := &pgx.Batch{}
		locks.Queue(batch, LockIssueRank("COPIED"))
		answer := locks.QueueKeys(batch, WaitKeys(keys, []Mode{Exclusive}))
		must(t, locks.Send(r.ctx, ownRewritersOnly{t, tx}, batch).Close())
		if got, err := answer.Granted(), answer.Err(); !slices.Equal(got, []int{0}) || err != nil {
			t.Errorf("the copied wait was granted %v and answered %v, want [0] and no error", got, err)
		}
		r.counts(&SpecTerms, 1, 0)
		must(t, tx.Rollback(r.ctx))
		r.counts(&SpecTerms, 1, 1)
	})
	t.Run("cancelled", func(t *testing.T) {
		r := instrumented(t, pool)
		holder, waiter := r.tx(), r.tx()
		r.sql(holder, "select pg_advisory_xact_lock("+keys[0].SQL+")", keys[0].Args...)
		answered, cancel := r.aside(func(ctx context.Context) error {
			var locks Batch
			batch := &pgx.Batch{}
			locks.QueueKeys(batch, WaitKeys(keys, []Mode{Exclusive}))
			return locks.Send(ctx, ownRewritersOnly{t, waiter}, batch).Close()
		})
		awaitQueuedBehind(t, holder, waiter.Conn().PgConn().PID(), answered)
		cancel()
		if err := testwait.Receive(t, "the cancelled batch to answer", answered); !errors.Is(err, context.Canceled) {
			t.Fatalf("the cancelled batch answered %v, want its context's cancellation", err)
		}
		must(t, holder.Commit(r.ctx))
		r.counts(&SpecTerms, 0, 0)
		r.cancelledOnce(&SpecTerms)
	})
}

// A statement over keys that is the first statement of its own pgx batch, behind a first pgx batch
// that ran its probe, keeps a failure of the server's that arrives before its first row and leaves
// the connection open. In pgx's default mode and in QueryExecModeExec, a wait for the spec-terms key
// of an input that holds a NUL byte, which Postgres refuses as it binds the statement's arguments
// with SQLSTATE 22021, answers that failure as its own, in which errors.As finds the
// *pgconn.PgError, and not ErrNotRun, lists and was granted nothing, and the batch answers it; its
// row observes one wait and no hold, nothing counts as cancelled, and nothing is recorded.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysFirstInAPgxBatchKeepsAFailureOfTheServers(t *testing.T) {
	for _, mode := range execModes(t) {
		t.Run(mode.name, func(t *testing.T) {
			r := instrumented(t, mode.pool)
			dir := recordInto(t)
			tx := r.tx()
			var locks Batch
			batch := &pgx.Batch{}
			answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("nul\x00byte").Keys(), []Mode{Exclusive}))
			if err := locks.Send(r.ctx, cutSender{q: tx, cut: keysAt(&locks)}, batch).Close(); !sqlstate.Read(err).Is(pgerrcode.CharacterNotInRepertoire) {
				t.Errorf("the batch answered %v, want the wait's SQLSTATE %s", err, pgerrcode.CharacterNotInRepertoire)
			}
			var server *pgconn.PgError
			if err := answer.Err(); errors.Is(err, ErrNotRun) || !errors.As(err, &server) || server.Code != pgerrcode.CharacterNotInRepertoire {
				t.Errorf("the wait answered %v, want its own SQLSTATE %s", err, pgerrcode.CharacterNotInRepertoire)
			}
			if listed, granted := answer.Listed(), answer.Granted(); len(listed) != 0 || len(granted) != 0 {
				t.Errorf("the failed wait listed %v and was granted %v, want nothing", listed, granted)
			}
			must(t, tx.Rollback(r.ctx))
			r.counts(&SpecTerms, 1, 0)
			r.cancelledNone()
			if got := r.records(dir); len(got) != 0 {
				t.Errorf("records %+v, want none", got)
			}
		})
	}
}

// A failure of the server's makes a statement first in its pgx batch hold nothing on a connection
// pgx keeps open where its unlocalized severity is FATAL or PANIC or, from a server that sends no
// unlocalized severity (older than Postgres 9.6), its severity is: handed a FATAL whose severity the
// server translated, a translated PANIC, and an untranslated FATAL with no unlocalized severity, the
// part abandons the statement's attempt.
func TestAFatalFailureOfTheServersHoldsNothing(t *testing.T) {
	t.Parallel()
	conn, err := testPool(t, false).Acquire(t.Context())
	must(t, err)
	defer conn.Release()
	for _, c := range []struct {
		name string
		err  *pgconn.PgError
	}{
		{"a translated FATAL", &pgconn.PgError{Severity: "ВАЖНО", SeverityUnlocalized: "FATAL", Code: pgerrcode.AdminShutdown}},
		{"a translated PANIC", &pgconn.PgError{Severity: "ПАНИКА", SeverityUnlocalized: "PANIC", Code: pgerrcode.InternalError}},
		{"a FATAL with no unlocalized severity", &pgconn.PgError{Severity: "FATAL", Code: pgerrcode.AdminShutdown}},
	} {
		a := &attempt{}
		if got := (&sentPart{ctx: t.Context()}).unsent(a, conn.Conn(), nil, c.err); !got || !a.done {
			t.Errorf("%s on an open connection: holds nothing %t, attempt done %t; want both", c.name, got, a.done)
		}
	}
}

// A statement over keys counts a take's callback in its own pgx batch as a sign that pgx sent that
// pgx batch. In a part with a try of project-copies that a sender sends as two pgx batches, cut
// right before the try, with the try's own callback scanning its answer into a time, a select of 1
// without a callback, and a wait behind it: in pgx's default mode the callback's failure on the
// client stops the reading before the probe, while Postgres ran the whole pgx batch, and the wait
// answers ErrNotRead; in QueryExecModeExec pgx reads on, and the wait is granted its key and answers
// no error. No wait answers ErrNotRun while its transaction holds its key. In both modes the try,
// the first statement of a pgx batch that pgx sent, whose read failed on the client after its
// result arrived, observes its one wait.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument), which every registry take of the test binary reaches.
func TestAStatementOverKeysCountsATakesCallbackOfItsPgxBatch(t *testing.T) {
	for _, mode := range execModes(t) {
		t.Run(mode.name, func(t *testing.T) {
			handsOn := mode.pool.Config().ConnConfig.DefaultQueryExecMode != pgx.QueryExecModeExec
			r := instrumented(t, mode.pool)
			tx := r.tx()
			var locks Batch
			batch := &pgx.Batch{}
			take := TryProjectCopies("TRACKED")
			q := batch.Queue(take.statement.sql, take.args...)
			q.Fn = func(results pgx.BatchResults) error {
				var at time.Time
				return results.QueryRow().Scan(&at)
			}
			locks.Track(q, take)
			batch.Queue(`select 1`)
			answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("TRACKED").Keys(), []Mode{Exclusive}))
			sender := cutSender{q: tx, cut: func(queued []*pgx.QueuedQuery) int { return slices.Index(queued, q) }}
			if err := locks.Send(r.ctx, sender, batch).Close(); err == nil {
				t.Error("the batch answered no error, want the callback's failure to scan a boolean into a time")
			}
			if count, _ := r.samples(&ProjectCopies, waitMetric); count != 1 {
				t.Errorf("%s{lock=%q}: %d samples; want the try's one wait", waitMetric, ProjectCopies.Name, count)
			}
			held := r.held(tx)
			if errors.Is(answer.Err(), ErrNotRun) && len(held) != 0 {
				t.Errorf("the wait answered %v while its transaction holds %+v", answer.Err(), held)
			}
			var server *pgconn.PgError
			switch {
			case !handsOn:
				if got, err := answer.Granted(), answer.Err(); !slices.Equal(got, []int{0}) || err != nil {
					t.Errorf("the wait was granted %v and answered %v, want [0] and no error", got, err)
				}
			case !errors.Is(answer.Err(), ErrNotRead) || errors.Is(answer.Err(), ErrNotRun) || errors.As(answer.Err(), &server):
				t.Errorf("the wait answered %v, want %v alone", answer.Err(), ErrNotRead)
			}
			must(t, tx.Rollback(r.ctx))
		})
	}
}

// A statement over keys behind a callback that opens its rows through Query and returns without
// reading or closing them is read, timed and held as any other: Send closes those rows, so in
// QueryExecModeExec, which reads the next result without closing an open one, the probe and the
// statement read their own results. Behind a callback that leaves open the empty rows of
// select 1 where false, a wait in pgx's default mode and in QueryExecModeExec is granted its key and
// answers no error, the batch answers none, its row observes one wait and, at the rollback, one hold,
// and the recorder writes the row.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysBehindRowsACallbackLeftOpenIsRead(t *testing.T) {
	for _, mode := range execModes(t) {
		t.Run(mode.name, func(t *testing.T) {
			r := instrumented(t, mode.pool)
			dir := recordInto(t)
			tx := r.tx()
			var locks Batch
			batch := &pgx.Batch{}
			batch.Queue(`select 1 where false`).Fn = func(results pgx.BatchResults) error {
				_, err := results.Query()
				return err
			}
			answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("OPEN").Keys(), []Mode{Exclusive}))
			if err := locks.Send(r.ctx, tx, batch).Close(); err != nil {
				t.Errorf("the batch answered %v, want no error", err)
			}
			if got, err := answer.Granted(), answer.Err(); !slices.Equal(got, []int{0}) || err != nil {
				t.Errorf("the wait was granted %v and answered %v, want [0] and no error", got, err)
			}
			r.counts(&SpecTerms, 1, 0)
			must(t, tx.Rollback(r.ctx))
			r.counts(&SpecTerms, 1, 1)
			if got, want := r.records(dir), []recordLine{{SpecTerms.Name, "", false}}; !slices.Equal(got, want) {
				t.Errorf("records %+v, want %+v", got, want)
			}
		})
	}
}

// A statement_timeout that ends during the probe before a statement over keys leaves the statement
// unrun, and its SQLSTATE 57014 to the batch's results: in pgx's default mode and in
// QueryExecModeExec, with the probe made to sleep a second under the bound of 1 ms that store's
// QueueStatementTimeout sets at the least, a wait answers ErrNotRun, in which errors.As finds no
// *pgconn.PgError, and lists and was granted nothing; its row observes no wait and no hold, nothing
// counts as cancelled or is recorded, and the batch answers the probe's 57014 as a *pgconn.PgError.
//
//nolint:paralleltest // it replaces the process's probe statement (keyProbeSQL), and each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysWhoseProbeItsBoundEndsDidNotRun(t *testing.T) {
	probe := keyProbeSQL
	keyProbeSQL = `select pg_sleep(1)`
	t.Cleanup(func() { keyProbeSQL = probe })
	for _, mode := range execModes(t) {
		t.Run(mode.name, func(t *testing.T) {
			r := instrumented(t, mode.pool)
			dir := recordInto(t)
			tx := r.tx()
			var locks Batch
			batch := &pgx.Batch{}
			batch.Queue(SaveStatementTimeout)
			batch.Queue(`select pg_catalog.set_config('statement_timeout', '1', true)`)
			answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("PROBE").Keys(), []Mode{Exclusive}))
			batch.Queue(RestoreStatementTimeout)
			err := locks.Send(r.ctx, tx, batch).Close()
			var server *pgconn.PgError
			if !errors.As(err, &server) || server.Code != pgerrcode.QueryCanceled {
				t.Fatalf("the batch answered %v, want the probe's SQLSTATE %s as a *pgconn.PgError", err, pgerrcode.QueryCanceled)
			}
			if !errors.Is(answer.Err(), ErrNotRun) || errors.As(answer.Err(), &server) {
				t.Errorf("the wait behind the cut probe answered %v, want %v alone", answer.Err(), ErrNotRun)
			}
			if listed, granted := answer.Listed(), answer.Granted(); len(listed) != 0 || len(granted) != 0 {
				t.Errorf("the wait behind the cut probe listed %v and was granted %v, want nothing", listed, granted)
			}
			must(t, tx.Rollback(r.ctx))
			r.counts(&SpecTerms, 0, 0)
			r.cancelledNone()
			if got := r.records(dir); len(got) != 0 {
				t.Errorf("records %+v, want none", got)
			}
		})
	}
}

// A statement over keys in a part that also holds a take of the registry's reads its clocks
// against the part's own T0 and S, as the take does, and each is held and recorded as a take of its
// own. In one batch, opened by a text begin, a take of project-artifacts, then a wait for a
// spec-terms key that another session lets go 2 s after the wait queued behind it, then two seconds
// of pg_sleep, then the commit: the take and the wait each observe one wait and one hold, the
// wait's wait and hold each at least 2 s and under 3 s, and the recorder writes the take's line and
// then the wait's, beside the take.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches, and holds its wait and its hold under 3 s of real time.
func TestAStatementOverKeysBesideATakeReadsThePartsClocks(t *testing.T) {
	r := instrumented(t, testPool(t, false))
	dir := recordInto(t)
	holder, waiter := r.tx(), r.conn()
	keys := LockSpecTerms("BESIDE").Keys()
	r.sql(holder, "select pg_advisory_xact_lock("+keys[0].SQL+")", keys[0].Args...)
	pid := waiter.Conn().PgConn().PID()
	answered, _ := r.aside(func(ctx context.Context) error {
		var locks Batch
		batch := &pgx.Batch{}
		batch.Queue(`begin`)
		locks.Queue(batch, LockProjectArtifacts("BESIDE"))
		locks.QueueKeys(batch, WaitKeys(keys, []Mode{Exclusive}))
		batch.Queue(`select pg_sleep(2)`)
		batch.Queue(`commit`)
		return locks.Send(ctx, waiter, batch).Close()
	})
	awaitQueuedBehind(t, holder, pid, answered)
	r.pause(2 * time.Second)
	must(t, holder.Commit(r.ctx))
	must(t, testwait.Receive(t, "the batch to answer once its key was let go", answered))
	r.counts(&ProjectArtifacts, 1, 1)
	r.counts(&SpecTerms, 1, 1)
	r.observed(&SpecTerms, waitMetric, 2*time.Second, 3*time.Second)
	r.observed(&SpecTerms, holdMetric, 2*time.Second, 3*time.Second)
	want := []recordLine{{ProjectArtifacts.Name, "", false}, {SpecTerms.Name, ProjectArtifacts.Name, false}}
	if got := r.records(dir); !slices.Equal(got, want) {
		t.Errorf("records %+v, want %+v", got, want)
	}
}

// The registry builds no statement text over keys that no statement over keys reaches: none for
// the artifact and project owner rows, whose keys the issue row's texts take, and no wait for a row
// whose own statement takes several keys in the order of their text, which WaitKeys refuses.
func TestEveryStatementTextOverKeysIsReachable(t *testing.T) {
	t.Parallel()
	for form := range keyStatements {
		switch {
		case keyFamily(form.row) != form.row:
			t.Errorf("%s has a statement text over keys of its own, which the issue row's texts serve", form.row.Name)
		case form.form == keyWait && form.row.takesKeysByText:
			t.Errorf("%s has a wait text over keys, which WaitKeys refuses for it", form.row.Name)
		}
	}
}

// A statement over keys in a later part of a batch counts as cancelled where the context of an
// earlier part ends. A batch sent in two parts through one Batch, as store's SendBatch sends one,
// whose first part waits behind another transaction's lock until its context ends, never sends its
// second part, which holds the statement: the statement observes no wait, starts no hold, adds no
// take to the recorder, and counts one cancellation.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysInALaterPartCountsAsCancelled(t *testing.T) {
	r := instrumented(t, testPool(t, false))
	dir := recordInto(t)
	holder, waiter := r.tx(), r.tx()
	const hold = "select pg_advisory_xact_lock(7303)"
	r.sql(holder, hold)
	answered, cancel := r.aside(func(ctx context.Context) error {
		var locks Batch
		batch := &pgx.Batch{}
		batch.Queue(hold)
		locks.QueueKeys(batch, WaitKeys(LockSpecTerms("LATER").Keys(), []Mode{Exclusive}))
		for _, part := range [][]*pgx.QueuedQuery{batch.QueuedQueries[:1], batch.QueuedQueries[1:]} {
			if err := locks.Send(ctx, waiter, &pgx.Batch{QueuedQueries: part}).Close(); err != nil {
				return err
			}
		}
		return nil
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
}

// Two statements over keys in one pgx batch are both timed: the second shares the write clock that
// the first armed for the batch. A wait of spec-terms and a wait of person-marks, sent in one batch,
// each observe one wait and, at the commit, one hold.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument), which every registry take of the test binary observes.
func TestTwoStatementsOverKeysInOneBatchAreBothTimed(t *testing.T) {
	r := instrumented(t, testPool(t, false))
	tx := r.tx()
	var locks Batch
	batch := &pgx.Batch{}
	locks.QueueKeys(batch, WaitKeys(LockSpecTerms("BOTH").Keys(), []Mode{Exclusive}))
	locks.QueueKeys(batch, WaitKeys(LockPersonMarks("alice", Exclusive).Keys(), []Mode{Exclusive}))
	must(t, locks.Send(r.ctx, tx, batch).Close())
	must(t, tx.Commit(r.ctx))
	r.counts(&SpecTerms, 1, 1)
	r.counts(&PersonMarks, 1, 1)
}

// A wait for keys is timed to its last grant, and the hold of its keys starts there. In one batch,
// opened by a text begin, a wait for two spec-terms keys, the second in the order of their numbers
// held by another session that lets it go 2 s after the wait queued behind it, then two seconds of
// pg_sleep, then the commit: the wait is at least 2 s and under 3 s, and the hold, to the commit,
// at least 2 s and under 3 s. Timed to its first grant, the wait would be about 0 and the hold
// about 4 s.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument), which every registry take of the test binary observes, and holds its wait and its hold under 3 s of real time.
func TestAKeyWaitIsTimedToItsLastGrant(t *testing.T) {
	r := instrumented(t, testPool(t, false))
	holder, waiter := r.tx(), r.conn()
	keys, _ := keysByNumber(t, holder, append(LockSpecTerms("FIRST").Keys(), LockSpecTerms("LAST").Keys()...))
	r.sql(holder, "select pg_advisory_xact_lock("+keys[1].SQL+")", keys[1].Args...)
	pid := waiter.Conn().PgConn().PID()
	answered, _ := r.aside(func(ctx context.Context) error {
		var locks Batch
		batch := &pgx.Batch{}
		batch.Queue(`begin`)
		locks.QueueKeys(batch, WaitKeys(keys, []Mode{Exclusive, Exclusive}))
		batch.Queue(`select pg_sleep(2)`)
		batch.Queue(`commit`)
		return locks.Send(ctx, waiter, batch).Close()
	})
	awaitQueuedBehind(t, holder, pid, answered)
	r.pause(2 * time.Second)
	must(t, holder.Commit(r.ctx))
	must(t, testwait.Receive(t, "the batch to answer once its last key was let go", answered))
	r.counts(&SpecTerms, 1, 1)
	r.observed(&SpecTerms, waitMetric, 2*time.Second, 3*time.Second)
	r.observed(&SpecTerms, holdMetric, 2*time.Second, 3*time.Second)
}

// A try of one key waits from its statement's start to its grant, as the registry's batched try
// waits from the clock read just before it, and not from its first grant: its wait is more than 0.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument), which every registry take of the test binary observes.
func TestAOneKeyTryWaitsFromItsStatementsStart(t *testing.T) {
	r := instrumented(t, testPool(t, false))
	tx := r.tx()
	if got := r.keys(tx, TryKeys(Exclusive, TryProjectCopies("START").Keys()...)).Granted(); !slices.Equal(got, []int{0}) {
		t.Fatalf("an uncontended try was granted %v, want [0]", got)
	}
	r.counts(&ProjectCopies, 1, 0)
	if _, seconds := r.samples(&ProjectCopies, waitMetric); seconds <= 0 {
		t.Errorf("the try's wait is %g s, want more than 0, from its statement's start to its grant", seconds)
	}
}

// A wait for keys that its bound cuts before its first row observes its wait, from the start of the
// write that carries it to its failure's arrival, as a take of the registry's that fails does: a
// wait for 300 000 keys, which Postgres sorts before it answers its first row, under a bound of
// 10 ms, which the probe before it answers well within, fails with its own SQLSTATE 57014 having
// answered no row, and its row observes one wait and no hold.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument), which every registry take of the test binary observes.
func TestAKeyWaitCutBeforeItsFirstRowObservesItsWait(t *testing.T) {
	r := instrumented(t, testPool(t, false))
	tx := r.tx()
	keys := make([]TakeKey, 0, 300000)
	for i := range 300000 {
		keys = append(keys, LockSpecTerms(strconv.Itoa(i)).Keys()...)
	}
	var locks Batch
	batch := &pgx.Batch{}
	batch.Queue(SaveStatementTimeout)
	batch.Queue(`select pg_catalog.set_config('statement_timeout', '10', true)`)
	answer := locks.QueueKeys(batch, WaitKeys(keys, slices.Repeat([]Mode{Exclusive}, len(keys))))
	batch.Queue(RestoreStatementTimeout)
	if err := locks.Send(r.ctx, tx, batch).Close(); !sqlstate.Read(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the batch answered %v, want SQLSTATE %s at the wait's bound of 10 ms", err, pgerrcode.QueryCanceled)
	}
	if !sqlstate.Read(answer.Err()).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the wait answered %v, want its own SQLSTATE %s, not the probe's", answer.Err(), pgerrcode.QueryCanceled)
	}
	if listed := answer.Listed(); len(listed) != 0 {
		t.Fatalf("the wait listed %d keys before its bound cut it, want none", len(listed))
	}
	must(t, tx.Rollback(r.ctx))
	r.counts(&SpecTerms, 1, 0)
}
