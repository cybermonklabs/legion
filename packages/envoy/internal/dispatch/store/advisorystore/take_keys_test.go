//go:build testhooks

package advisorystore

import (
	"context"
	"database/sql/driver"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore/lockrecords"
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
// a wait of an exclusive or a shared statement's key, and a try in its mode of a try's key.
func TestEveryTakeKeyTakesItsRowsKey(t *testing.T) {
	t.Parallel()
	pool := testPool(t, true)
	fixtures := readFixture(t)
	for _, row := range Rows {
		for _, statement := range row.Statements {
			if statement.Scope != Transaction || statement.sql == "" || statement.sql == ownerWriteLock {
				continue
			}
			mode := captureMode(statement)
			want, exists := fixtures[fixtureKey{row.Name, modeName(mode), scopeName(statement.Scope)}]
			if !exists {
				continue
			}
			t.Run(row.Name+"/"+modeName(mode), func(t *testing.T) {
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
				if statement.Mode == Shared || statement.triesShared() {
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
				case statement.triesShared():
					statements["a shared try"] = TryKeys(Shared, keys...)
				case statement.Mode == Tried:
					statements["an exclusive try"] = TryKeys(Exclusive, keys...)
				case keyRules[row].takesKeysByText:
				case statement.Mode == Exclusive:
					statements["an exclusive wait"] = WaitKeys(keys, []Mode{Exclusive})
				case statement.Mode == Shared:
					statements["a shared wait"] = WaitKeys(keys, []Mode{Shared})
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
	records, _, err := lockrecords.Read[Record](dir)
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

// Each statement over keys panics where its keys or modes have no statement: no keys, keys of two
// rows that share no key form, a wait for keys in another number of modes, a try in a mode the row
// does not try in, a wait in a mode the row does not wait in, a wait over the keys of a row whose
// own statement takes several keys in the order of their text, a wait for two
// repository-default-branch keys exclusive, of which a transaction takes one at most, the first of
// them that of an empty repository name included, a wait for two deploy-program-set keys in any
// modes, of which an issue-state close can hold several exclusive, and a wait for two
// deploy-program keys, one or both of them exclusive, which could meet a close and a deploy write
// in 40P01. A wait for one repository-default-branch key exclusive and another shared is built, and
// so are an exclusive wait for one repository's key spelled in two cases, which is one key, a
// shared wait for two deploy-program keys, and a wait for one deploy-program key and for one
// deploy-program-set key, exclusive or shared.
func TestAStatementOverKeysRefusesKeysItCannotTake(t *testing.T) {
	t.Parallel()
	issue := OwnerLocks(Exclusive, []string{"issue:ACME-1"}).Keys()
	copies := TryProjectCopies("ACME").Keys()
	terms := LockSpecTerms("ACME-1").Keys()
	heads := LockRepositoryHeadWrites([]string{"acme/web", "acme/api"}).Keys()
	spelledTwice := append(LockRepositoryDefaultBranch("Acme/Web").Keys(), LockRepositoryDefaultBranch("acme/web").Keys()...)
	unnamedFirst := append(LockRepositoryDefaultBranch("").Keys(), LockRepositoryDefaultBranch("acme/web").Keys()...)
	programs := append(LockDeployProgram("acme/web", "api", Exclusive).Keys(), LockDeployProgram("acme/web", "worker", Exclusive).Keys()...)
	programSets := append(LockDeployProgramSet("acme/web", Exclusive).Keys(), LockDeployProgramSet("acme/api", Exclusive).Keys()...)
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
		{"an exclusive wait for two deploy-program keys", func() { WaitKeys(programs, []Mode{Exclusive, Exclusive}) }},
		{"an exclusive wait for two deploy-program-set keys", func() { WaitKeys(programSets, []Mode{Exclusive, Exclusive}) }},
		{"a shared wait for two deploy-program-set keys", func() { WaitKeys(programSets, []Mode{Shared, Shared}) }},
		{"a wait for one deploy-program key exclusive and another shared", func() { WaitKeys(programs, []Mode{Exclusive, Shared}) }},
		{"a wait for one deploy-program-set key exclusive and another shared", func() { WaitKeys(programSets, []Mode{Exclusive, Shared}) }},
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
		{"a shared wait for two deploy-program keys", func() { WaitKeys(programs, []Mode{Shared, Shared}) }},
		{"an exclusive wait for one deploy-program key", func() { WaitKeys(programs[:1], []Mode{Exclusive}) }},
		{"a shared wait for one deploy-program key", func() { WaitKeys(programs[:1], []Mode{Shared}) }},
		{"an exclusive wait for one deploy-program-set key", func() { WaitKeys(programSets[:1], []Mode{Exclusive}) }},
		{"a shared wait for one deploy-program-set key", func() { WaitKeys(programSets[:1], []Mode{Shared}) }},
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

// InLine names the keys of a statement over keys in the order in which a wait over them takes them
// (KeyAnswer.Listed): owner keys of the three owner rows together, keys of one number and keys of
// two numbers.
func TestInLineNamesTheKeysInTheOrderOfTheirWait(t *testing.T) {
	t.Parallel()
	pool := storePool(t)
	personMarks := func(logins ...string) []TakeKey {
		var keys []TakeKey
		for _, login := range logins {
			keys = append(keys, LockPersonMarks(login, Exclusive).Keys()...)
		}
		return keys
	}
	for _, c := range []struct {
		name string
		keys []TakeKey
	}{
		{"owners", OwnerLocks(Exclusive, []string{"issue:ACME-1", "project:ACME", "artifact:one", "issue:ACME-2", "project:BETA"}).Keys()},
		{"keys of one number", LockPullRequestLinkReadPairs([]string{"acme/a", "acme/b", "acme/c", "acme/d"}, []int{1, 2, 3, 4}).Keys()},
		{"keys of two numbers", personMarks("alice", "bob", "carol", "dave", "erin")},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			modes := make([]Mode, len(c.keys))
			for i := range modes {
				modes[i] = Exclusive
			}
			wait := WaitKeys(c.keys, modes)
			tx, err := pool.Begin(t.Context())
			must(t, err)
			defer func() { _ = tx.Rollback(context.Background()) }()
			var locks Batch
			batch := &pgx.Batch{}
			answer := locks.QueueKeys(batch, wait)
			must(t, locks.Send(t.Context(), tx, batch).Close())
			sql, args := wait.InLine()
			var inLine []int
			must(t, tx.QueryRow(t.Context(), sql, args...).Scan(&inLine))
			if !slices.Equal(inLine, answer.Listed()) {
				t.Errorf("InLine names the keys in the order %v, and the wait over them listed %v", inLine, answer.Listed())
			}
		})
	}
}
