package storetest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The same helper and bound used by the site tests reject a waiter that begins first and
// then takes its advisory owner lock. Such a lock assigns no xid: only xact_start catches it.
// The waiter then writes under that lock, and the write witness shows its wait and its write in one
// virtualtransaction (LockTransactions.Shared), the counterexample its Separate refuses.
func TestHeldWaitCheckRejectsALockWaitInsideItsTransaction(t *testing.T) {
	// Not parallel: checks the waiter's transaction age over the 5.5 s HeldWaitSpan.
	database := Open(t)
	waiter, pid := oneConnectionWaiter(t, database)
	owner := store.IssueOwner("NEGATIVE-CONTROL")
	got, samples := HoldPastTries(t, database, pid, HeldOwner(owner, store.OwnerHoldStatement), func() error {
		ctx := store.WithTransactionTracking(context.Background())
		tx, err := waiter.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if err := store.LockOwner(ctx, tx, owner); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ('NEG', 'Negative control', 'alice')`); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	if got != nil {
		t.Fatal(got)
	}
	failure := samples.Check(store.OwnerHoldStatement)
	if failure == nil || !strings.Contains(failure.Error(), "waited inside its transaction") {
		t.Fatalf("the negative control's check = %v, want an old-transaction failure (samples %+v)", failure, samples)
	}
	if samples.Longest <= 5*time.Second {
		t.Fatalf("oldest transaction = %v, want over 5s", samples.Longest)
	}
	if samples.Transactions == nil {
		t.Fatal("the negative control's samples carry no write witness")
	}
	if err := samples.Transactions.Shared(); err != nil {
		t.Fatalf("the negative control's write witness = %s: %v; want its wait and its write in one virtualtransaction", samples.Transactions, err)
	}
	if err := samples.Transactions.Separate(); err == nil || !strings.Contains(err.Error(), "in one virtualtransaction") {
		t.Fatalf("the negative control's write witness's Separate = %v, want it refused for one virtualtransaction", err)
	}
	t.Logf("expected helper rejection: %v (%d waiting samples across %v); witness %s", failure, samples.Waiting, samples.Span, samples.Transactions)
}

// With the same holder and sampler, BeginHolding retries outside the transaction and commits
// its real write. This also tests the helper without depending on an API or room fixture.
func TestHeldWaitCheckAcceptsBoundedPreBeginTries(t *testing.T) {
	// Not parallel: checks HeldWaitTransactionBound over the 5.5 s HeldWaitSpan.
	database := Open(t)
	owner := store.ProjectOwner("HLP")
	got, samples := HoldPastTries(t, database, 0, HeldOwner(owner, store.OwnerHoldStatement), func() error {
		ctx := store.WithTransactionTracking(context.Background())
		tx, err := database.Pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldOwners(owner))
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if err := store.LockOwner(ctx, tx, owner); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ('HLP', 'Held helper', 'alice')`); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	samples.RequireOutside(t, store.OwnerHoldStatement)
	if got != nil {
		t.Fatal(got)
	}
	var name string
	if err := database.Pool.QueryRow(context.Background(), `select name from projects where key = 'HLP'`).Scan(&name); err != nil || name != "Held helper" {
		t.Fatalf("stored helper write = %q, %v", name, err)
	}
}

// oneConnectionWaiter is a pool of one connection of its own over database, and that connection's
// backend.
func oneConnectionWaiter(t *testing.T, database *store.Store) (*store.Pool, uint32) {
	t.Helper()
	config := database.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, pool.Close)
	waiter := store.NewPool(pool)
	conn, err := waiter.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	pid := conn.Conn().PgConn().PID()
	conn.Release()
	return waiter, pid
}

// A write under the waited key by another backend is no proof of the call's own. The call holds an
// owner before it begins and commits writing nothing; a stranger queued behind it on the same
// owner, as a background writer of that owner queues, takes the owner once the call commits and
// writes under it, and the call answers only once the witness has sampled that write held back.
// The witness binds the protected write to the backend that waited, so it refuses the proof,
// naming no write of the call's, where a witness that took any backend's write under the key
// would have taken the stranger's.
func TestAnotherBackendsWriteUnderTheKeyIsNoProofOfTheCall(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := Open(t)
	owner := store.ProjectOwner("STR")
	waiter, pid := oneConnectionWaiter(t, database)
	holderConn := heldWaitConnection(t, database)
	witness := startWriteWitness(t, database, holderConn.PgConn().PID())
	holder, err := holderConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := HeldOwner(owner, store.OwnerHoldStatement).Take(ctx, holder); err != nil {
		t.Fatal(err)
	}
	answered := make(chan error, 1)
	go func() {
		answered <- func() error {
			held := store.WithTransactionTracking(context.Background())
			tx, err := waiter.BeginHolding(held, pgx.TxOptions{}, store.HoldOwners(owner))
			if err != nil {
				return err
			}
			defer tx.Rollback(held)
			if err := tx.Commit(held); err != nil {
				return err
			}
			for {
				if stranger, _ := witness.stranger(pid); stranger != 0 {
					return nil
				}
				time.Sleep(LockTransactionInterval)
			}
		}()
	}()
	if answer, early := WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("the call answered %v before it queued behind the held owner", answer)
	}
	strangerWrote := make(chan error, 1)
	go func() {
		strangerWrote <- func() error {
			tx, err := database.Pool.Begin(context.Background())
			if err != nil {
				return err
			}
			defer tx.Rollback(context.Background())
			if err := store.LockOwner(context.Background(), tx, owner); err != nil {
				return err
			}
			if _, err := tx.Exec(context.Background(), `insert into projects (key, name, default_assignee) values ('STR', 'Stranger', 'alice')`); err != nil {
				return err
			}
			return tx.Commit(context.Background())
		}()
	}()
	WaitForLockWaiters(t, holder, 2)
	testwait.Until(t, "a sample of pg_locks to see the call wait on the held owner", func() (bool, bool) {
		seen := witness.sawWaiting(pid)
		return seen, seen
	})
	got, seen := releaseWitnessed(t, witness, rollingBack(t, holder), HeldOwner(owner, store.OwnerHoldStatement), pid, answered)
	if got != nil {
		t.Fatalf("the call: %v", got)
	}
	if err := testwait.Receive(t, "the stranger's write to commit once the witness let it through", strangerWrote); err != nil {
		t.Fatalf("the stranger's write: %v", err)
	}
	if len(seen.Writing) != 0 {
		t.Fatalf("the witness took %v for the call's write, want none: the call wrote nothing (%s)", seen.Writing, seen)
	}
	if err := seen.Separate(); err == nil {
		t.Fatalf("the witness's Separate = nil for a call that wrote nothing beside a stranger's write under its key (%s)", seen)
	} else {
		t.Logf("expected refusal: %v", err)
	}
}

// A transaction that writes another table before it takes the key it waited for, as one that
// waits for that key outside itself, lets it go and takes it again only after a write of its own,
// gets a refusal that names what to do: its first write after the release holds no such key, and
// the witness asks for the table it writes once it holds the key (HeldWaitLock.Writing), rather
// than taking that first write for the protected one.
func TestAWriteBeforeItsKeyAsksForTheTableItWritesUnderTheKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := Open(t)
	key := store.RoomKey("annotation")
	waiter, pid := oneConnectionWaiter(t, database)
	got, witnessed := ContendedWrite(t, database, HeldKey(key), func() error {
		held := store.WithTransactionTracking(context.Background())
		waited, err := waiter.BeginHolding(held, pgx.TxOptions{}, store.HoldKeys(key))
		if err != nil {
			return err
		}
		if err := waited.Rollback(held); err != nil {
			return err
		}
		tx, err := waiter.Begin(held)
		if err != nil {
			return err
		}
		defer tx.Rollback(held)
		if _, err := tx.Exec(held, `insert into projects (key, name, default_assignee) values ('ANN', 'Before the key', 'alice')`); err != nil {
			return err
		}
		if _, err := tx.Exec(held, key.Xact, key.Args...); err != nil {
			return err
		}
		if _, err := tx.Exec(held, `insert into projects (key, name, default_assignee) values ('ANN2', 'Under the key', 'alice')`); err != nil {
			return err
		}
		return tx.Commit(held)
	})
	if got != nil {
		t.Fatalf("the call: %v", got)
	}
	if witnessed.PID != pid {
		t.Fatalf("the witness followed backend %d, want the call's %d", witnessed.PID, pid)
	}
	err := witnessed.Separate()
	if err == nil || !strings.Contains(err.Error(), "HeldWaitLock.Writing") {
		t.Fatalf("the witness's Separate = %v, want a refusal asking for the table written under the key (%s)", err, witnessed)
	}
	var stored int
	if err := database.Pool.QueryRow(ctx, `select count(*) from projects where key in ('ANN', 'ANN2')`).Scan(&stored); err != nil || stored != 2 {
		t.Fatalf("the call stored %d of its two projects (%v), want both", stored, err)
	}
	t.Logf("expected refusal: %v", err)
}

// A call refused under the lock it waited for has no write to tell from its wait, so a hold
// annotated as refused (HeldWaitLock.Refusing) holds every write back and requires that the
// waiting backend wrote nothing (WroteNothing): a call that holds an owner before it begins and
// commits writing nothing passes it, and the same call that writes under the owner is refused for
// writing. Neither run proves an identity: Separate refuses both, saying so.
func TestARefusingHoldRequiresTheCallToWriteNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		writes bool
	}{{"a call that writes nothing", false}, {"a call that writes", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := Open(t)
			owner := store.ProjectOwner("RDO")
			waiter, pid := oneConnectionWaiter(t, database)
			got, witnessed := ContendedWrite(t, database, HeldOwner(owner, store.OwnerHoldStatement).Refusing(), func() error {
				held := store.WithTransactionTracking(context.Background())
				tx, err := waiter.BeginHolding(held, pgx.TxOptions{}, store.HoldOwners(owner))
				if err != nil {
					return err
				}
				defer tx.Rollback(held)
				if _, err := tx.Exec(held, `select count(*) from projects`); err != nil {
					return err
				}
				if row.writes {
					if _, err := tx.Exec(held, `insert into projects (key, name, default_assignee) values ('RDO', 'Refused', 'alice')`); err != nil {
						return err
					}
				}
				return tx.Commit(held)
			})
			if got != nil {
				t.Fatalf("the call: %v", got)
			}
			if witnessed.PID != pid {
				t.Fatalf("the witness followed backend %d, want the call's %d", witnessed.PID, pid)
			}
			wroteNothing, identity := witnessed.WroteNothing(), witnessed.Separate()
			switch {
			case !row.writes && wroteNothing != nil:
				t.Fatalf("the refusing witness refused a call that wrote nothing: %v (%s)", wroteNothing, witnessed)
			case row.writes && (wroteNothing == nil || !strings.Contains(wroteNothing.Error(), "must write nothing")):
				t.Fatalf("the refusing witness's WroteNothing = %v for a call that wrote, want it refused for writing (%s)", wroteNothing, witnessed)
			case identity == nil || !strings.Contains(identity.Error(), "no virtualtransaction identity"):
				t.Fatalf("the refusing witness's Separate = %v, want it to say no write identity is proven (%s)", identity, witnessed)
			}
			t.Logf("%s: wrote nothing %v; identity %v", witnessed, wroteNothing, identity)
		})
	}
}

// readUnder is a call that waits for key outside its transaction on waiter and, in a transaction
// holding key from its begin, reads the table of site (readWitnessSites) and rolls back, as
// docs.historyReplacedUnderLock does with doc_updates. inside waits for key in that transaction
// instead, as a build that waits inside BEGIN does; writes inserts a project in that transaction
// after the read and commits it; later inserts one in a transaction of its own once the reading one
// has ended, as api.respondWithExistingExternalIssue records its related check; apart takes key
// outside, gives it back and reads in a transaction that holds no key.
type readUnder struct {
	site                         string
	inside, writes, later, apart bool
}

func (r readUnder) call(waiter *store.Pool, key store.AdvisoryKey) func() error {
	return func() error {
		held := store.WithTransactionTracking(context.Background())
		var tx pgx.Tx
		var err error
		switch {
		case r.inside:
			if tx, err = waiter.Begin(held); err == nil {
				_, err = tx.Exec(held, key.Xact, key.Args...)
			}
		case r.apart:
			var waited pgx.Tx
			if waited, err = waiter.BeginHolding(held, pgx.TxOptions{}, store.HoldKeys(key)); err == nil {
				if err = waited.Rollback(held); err == nil {
					tx, err = waiter.Begin(held)
				}
			}
		default:
			tx, err = waiter.BeginHolding(held, pgx.TxOptions{}, store.HoldKeys(key))
		}
		if tx != nil {
			defer tx.Rollback(held)
		}
		if err != nil {
			return err
		}
		var rows int
		if err := tx.QueryRow(held, `select count(*) from `+readWitnessSites[r.site].table).Scan(&rows); err != nil {
			return err
		}
		if r.writes {
			if _, err := tx.Exec(held, `insert into projects (key, name, default_assignee) values ('RDW', 'Read and written', 'alice')`); err != nil {
				return err
			}
			return tx.Commit(held)
		}
		if err := tx.Rollback(held); err != nil || !r.later {
			return err
		}
		after, err := waiter.Begin(held)
		if err != nil {
			return err
		}
		defer after.Rollback(held)
		if _, err := after.Exec(held, `insert into projects (key, name, default_assignee) values ('RDL', 'Written later', 'alice')`); err != nil {
			return err
		}
		return after.Commit(held)
	}
}

// The read witness, which Verification v10 and the architect's v11 ruling admit for the calls
// readWitnessSites names alone (HeldWaitLock.ReadingOnly), records the waiting backend's own
// SELECT of the site's table held back, with its virtualtransaction and its statement, and follows
// that transaction until its commit or rollback ends it. A call that waits for the key outside its
// transaction and reads in another passes SeparateRead; one that waits inside the transaction it
// reads in is the control SharedRead answers and SeparateRead refuses; one that writes in its
// reading transaction is refused for the write, as one that writes at all is at a site that writes
// nothing; a write after the reading transaction has ended is no refusal at the site that records
// its related check so; and one whose read holds no key is refused for reading outside the lock. No
// run is a write proof: Separate refuses each.
func TestAReadWitnessTellsTheReadsTransactionFromItsWait(t *testing.T) {
	t.Parallel()
	const history, existing = "docs.historyReplacedUnderLock", "api.respondWithExistingExternalIssue"
	for _, row := range []struct {
		name    string
		call    readUnder
		refusal string
	}{
		{"a read in a transaction of its own", readUnder{site: history}, ""},
		{"a read in the transaction it waited in", readUnder{site: history, inside: true}, "in one virtualtransaction"},
		{"a read that writes", readUnder{site: history, writes: true}, "must write nothing"},
		{"a read followed by a write where the site writes nothing", readUnder{site: history, later: true}, "must write nothing"},
		{"a read that holds no key", readUnder{site: history, apart: true}, "did not hold the key"},
		{"a read of issues followed by a write of its own", readUnder{site: existing, later: true}, ""},
		{"a read of issues that writes in its transaction", readUnder{site: existing, writes: true}, "no read-only witness"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := Open(t)
			key := store.RoomKey("read-witness")
			waiter, pid := oneConnectionWaiter(t, database)
			got, witnessed := ContendedWrite(t, database, HeldKey(key).ReadingOnly(row.call.site), row.call.call(waiter, key))
			t.Logf("%s", witnessed)
			if got != nil {
				t.Fatalf("the call: %v", got)
			}
			if witnessed.PID != pid {
				t.Fatalf("the witness followed backend %d, want the call's %d", witnessed.PID, pid)
			}
			if table := readWitnessSites[row.call.site].table; witnessed.Reads != table || !strings.Contains(witnessed.ReadQuery, "from "+table) {
				t.Fatalf("the witness recorded the read of %s as %q, want the call's SELECT of %s", witnessed.Reads, witnessed.ReadQuery, table)
			}
			separate := witnessed.SeparateRead()
			switch {
			case row.refusal == "" && separate != nil:
				t.Fatalf("SeparateRead = %v for a read outside the transaction it waited in", separate)
			case row.refusal != "" && (separate == nil || !strings.Contains(separate.Error(), row.refusal)):
				t.Fatalf("SeparateRead = %v, want a refusal naming %q", separate, row.refusal)
			}
			if shared := witnessed.SharedRead(); (shared == nil) != row.call.inside {
				t.Fatalf("SharedRead = %v for a call that waited inside its transaction %t", shared, row.call.inside)
			}
			if row.refusal == "" && !witnessed.ReadEnded {
				t.Fatalf("the witness did not follow the reading transaction %v to its end", witnessed.Reading)
			}
			if err := witnessed.Separate(); err == nil || !strings.Contains(err.Error(), "no write proof") {
				t.Fatalf("Separate = %v for a read witness's run, want it refused as no write proof", err)
			}
			if err := witnessed.Shared(); err == nil || !strings.Contains(err.Error(), "no write proof") {
				t.Fatalf("Shared = %v for a read witness's run, want it refused as no write proof", err)
			}
		})
	}
}

// A held wait whose call reads doc_updates in a transaction of its own, the read witness's form of
// TestHeldWaitCheckAcceptsBoundedPreBeginTries, passes Check over a hold of HeldWaitSpan: its age
// and hold statement, and its read witnessed in another virtualtransaction than its waits.
func TestHeldWaitCheckAcceptsAReadWitnessedOutsideItsWait(t *testing.T) {
	// Not parallel: checks HeldWaitTransactionBound over the 5.5 s HeldWaitSpan.
	database := Open(t)
	key := store.RoomKey("read-witness-held")
	waiter, pid := oneConnectionWaiter(t, database)
	call := readUnder{site: "docs.historyReplacedUnderLock"}
	got, samples := HoldPastTries(t, database, pid, HeldKey(key).ReadingOnly(call.site), call.call(waiter, key))
	samples.RequireOutside(t, key.Session)
	if got != nil {
		t.Fatal(got)
	}
	if samples.Transactions == nil || samples.Transactions.Reads != "doc_updates" {
		t.Fatalf("the held read's samples carry %+v, want its read witness", samples.Transactions)
	}
}

// A write under another key than the one its backend waited for is no proof of the call: the call
// waits for one key outside its transaction, gives it back, and writes in a transaction that holds
// another. The witness records that write apart (Other) and Separate refuses it, naming the key
// that write did not hold.
func TestAWriteUnderAnotherKeyIsNoProofOfTheCall(t *testing.T) {
	t.Parallel()
	database := Open(t)
	waited, other := store.RoomKey("waited-key"), store.RoomKey("other-key")
	waiter, pid := oneConnectionWaiter(t, database)
	got, witnessed := ContendedWrite(t, database, HeldKey(waited), func() error {
		held := store.WithTransactionTracking(context.Background())
		hold, err := waiter.BeginHolding(held, pgx.TxOptions{}, store.HoldKeys(waited))
		if err != nil {
			return err
		}
		if err := hold.Rollback(held); err != nil {
			return err
		}
		tx, err := waiter.BeginHolding(held, pgx.TxOptions{}, store.HoldKeys(other))
		if err != nil {
			return err
		}
		defer tx.Rollback(held)
		if _, err := tx.Exec(held, `insert into projects (key, name, default_assignee) values ('OTK', 'Another key', 'alice')`); err != nil {
			return err
		}
		return tx.Commit(held)
	})
	if got != nil {
		t.Fatalf("the call: %v", got)
	}
	if witnessed.PID != pid || len(witnessed.Writing) != 0 || len(witnessed.Other) == 0 {
		t.Fatalf("the witness saw %s, want backend %d's write recorded apart from the key it waited on", witnessed, pid)
	}
	if err := witnessed.Separate(); err == nil || !strings.Contains(err.Error(), "did not hold the key") {
		t.Fatalf("Separate = %v for a write under another key, want it refused for not holding the waited key (%s)", err, witnessed)
	}
}

// A drive whose holders the test runs itself witnesses the waiter behind all of them
// (StartWriteWitness, WitnessRelease): a second holder queued behind the first is never taken for
// the waiter, the test's own release lets the first go and commits the second, and the waiter's
// write after it is seen in another virtualtransaction than its waits.
func TestAWitnessOfTheTestsOwnHoldersFollowsTheWaiterBehindThemAll(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := Open(t)
	owner := store.ProjectOwner("QUE")
	waiter, pid := oneConnectionWaiter(t, database)
	first, second := heldWaitConnection(t, database), heldWaitConnection(t, database)
	witness := StartWriteWitness(t, database, first.PgConn().PID(), second.PgConn().PID())
	lock := HeldOwner(owner, store.OwnerHoldStatement)
	firstTx, err := first.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer firstTx.Rollback(ctx)
	if err := lock.Take(ctx, firstTx); err != nil {
		t.Fatal(err)
	}
	secondTx, err := second.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer secondTx.Rollback(ctx)
	secondHeld := make(chan error, 1)
	go func() { secondHeld <- lock.Take(context.Background(), secondTx) }()
	WaitForLockWaiters(t, firstTx, 1)
	answered := make(chan error, 1)
	go func() {
		answered <- func() error {
			held := store.WithTransactionTracking(context.Background())
			tx, err := waiter.BeginHolding(held, pgx.TxOptions{}, store.HoldOwners(owner))
			if err != nil {
				return err
			}
			defer tx.Rollback(held)
			if _, err := tx.Exec(held, `insert into projects (key, name, default_assignee) values ('QUE', 'Queued', 'alice')`); err != nil {
				return err
			}
			return tx.Commit(held)
		}()
	}()
	WaitForLockWaiters(t, firstTx, 2)
	testwait.Until(t, "a sample of pg_locks to see the call wait behind the holders", func() (bool, bool) {
		seen := witness.SawWaiting(pid)
		return seen, seen
	})
	if waiting, _ := witness.Waiting(); waiting != pid {
		t.Fatalf("the witness's first waiter is backend %d, want the call's %d: a queued holder is no waiter", waiting, pid)
	}
	got, witnessed := WitnessRelease(t, witness, lock, pid, func() {
		if err := firstTx.Rollback(ctx); err != nil {
			t.Fatalf("release the first holder: %v", err)
		}
		if err := testwait.Receive(t, "the second holder to take the owner", secondHeld); err != nil {
			t.Fatalf("the second holder: %v", err)
		}
		if err := secondTx.Commit(ctx); err != nil {
			t.Fatalf("commit the second holder: %v", err)
		}
	}, answered)
	if got != nil {
		t.Fatalf("the call: %v", got)
	}
	witnessed.RequireSeparate(t)
}
