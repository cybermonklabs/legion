package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/poolguard"
)

// A held transaction (Pool.BeginHolding) waits for its first locks before it begins, as
// session-level advisory locks on the connection that will run it, in tries of SessionLockTry
// (WaitForSessionLock): each try is an implicit transaction of its own, so a wait behind a queue of
// holders is no part of the transaction it precedes, and a transaction that waited is no longer
// open while it waits. The transaction then takes each key again at transaction level in its first
// round trip, which Postgres grants at once to a session that already holds the key in that mode,
// and gives back the session hold in the same round trip. From there on the transaction holds the
// locks it takes itself - the same transaction-level locks, released at its end - from its start
// rather than from its own call of each, and those calls, which still run, return at once.
//
// The order rule. A hold is an exact prefix of its transaction's own lock sequence: the same lock
// calls, in the same order, each call keeping its own order (owner_lock's hash order for an owner
// call). Every "holds X, waits for Y" the hold makes then already exists in that transaction
// without it, so a hold adds no edge a cycle could close through. heldOwners.admit refuses, with
// ErrHoldIncomplete rather than a wait, the owner calls inside the transaction that would break the
// rule.
//
// A meaning vector owner's key (MeaningVectorOwnerKey) is the one key a hold takes out of that
// order: last, though its transaction asks for it only in the vector trigger of its write. A hold
// takes it shared, and the only requests that conflict with a shared hold of it are the fill's and
// the owner repair's exclusive tries, which never wait, so no transaction ever waits for a hold of
// it, and holding it from before the transaction begins makes no edge a cycle could close through.

// ErrHoldStale is a hold's check (HoldStep.Then) finding that what the hold was built from moved
// before the transaction began: the caller resolves its locks again and makes a new hold. Every key
// the hold took is given back first.
var ErrHoldStale = errors.New("what the hold was built from moved before its transaction began")

// ErrHoldEnds is a hold's check (HoldStep.Then) answering that the hold ends at its step: the
// transaction begins holding the keys of that step and the steps before it, and takes the later
// steps' locks itself, inside, in their order, as a transaction with no hold does. A check answers
// it where what a later step's wait would wait on can itself wait on the transaction's own locks
// (docs' live write reservation, on a room that is reloading).
var ErrHoldEnds = errors.New("the hold ends at this step")

// ErrHoldIncomplete is an owner lock asked for inside a held transaction that the hold is no
// prefix of: an owner the hold does not cover asked for while an owner the hold does cover has not
// yet been asked for in the transaction (in one call, an owner that may hash below one the hold
// took), or an owner the hold holds shared asked for exclusive, which would wait on the hold's own
// shared holders. Waiting for it could close a cycle the transaction without the hold never forms,
// so the lock refuses instead; the caller's transaction rolls back, which frees everything. A hold
// read on the pool can miss an owner the transaction's own read then finds - a row written between
// the two reads - and BeginHoldingAndLock reads such a hold again; a hold no read makes whole is
// the caller's mistake, which it answers.
var ErrHoldIncomplete = errors.New("an owner lock inside a held transaction is not the hold's next lock call")

// ErrRowsBusy asks RunHolding to roll back and wait for an earlier build's row again while keeping
// its admission keys, so a later caller cannot pass the caller that was admitted first.
var ErrRowsBusy = errors.New("another transaction holds a row of the held attempt")

// holdAttempts is how many times BeginHoldingAndLock reads and takes its hold before it answers
// what the last attempt met.
const holdAttempts = 3

// AdvisoryKey is one advisory lock in the three spellings a hold takes it in: Session, the
// session-level lock a hold waits for outside the transaction; Xact, the transaction-level lock the
// transaction takes, which is the statement the lock's own helper runs inside a transaction; and
// Unlock, which gives the session-level hold back and answers pg_advisory_unlock's boolean. All
// three take Args. What names the lock in an error. Each key a hold can take is built by one
// constructor below (hold_keys.go), which every in-transaction helper of that lock runs Xact of,
// so the hold's spelling and the transaction's cannot drift apart.
type AdvisoryKey struct {
	What    string
	Session string
	Xact    string
	Unlock  string
	Args    []any
}

// HoldStep is one lock call of a hold, in the order the transaction makes its calls: owners, taken
// in owner_lock's order (HoldOwners, HoldOwnersShared), or other advisory keys, in the order given
// (HoldKeys), and then a check that runs once the step's keys are held (Then). A step's keys are
// waited for as long as the caller's context lasts, or for at most a budget (Within).
type HoldStep struct {
	owners []Owner
	shared bool
	keys   []AdvisoryKey
	rows   []rowWait
	then   func(ctx context.Context, q Queryer) error
	budget time.Duration
}

// HoldOwners holds owners' exclusive owner locks, the keys LockOwners takes, in its order.
func HoldOwners(owners ...Owner) HoldStep { return HoldStep{owners: owners} }

// HoldOwnersShared holds owners' owner locks in shared mode, the keys LockOwnersShared takes.
func HoldOwnersShared(owners ...Owner) HoldStep { return HoldStep{owners: owners, shared: true} }

// HoldKeys holds keys in the order given.
func HoldKeys(keys ...AdvisoryKey) HoldStep { return HoldStep{keys: keys} }

type rowWait struct {
	wait, take string
	args       []any
}

// AwaitingRows is s with rows a writer of a build before its keys may hold: take locks them NOWAIT
// in the transaction's first round trip, and wait locks them on the held connection outside any
// transaction, in tries of SessionLockTry (each a transaction of its own under RowTryBound that
// gives the rows back as it ends, waitForHeldRows). BeginHolding takes them once it holds its keys,
// and where another transaction holds one it rolls back, waits for the rows keeping its keys, and
// begins again. RunHolding waits for them before each attempt: a writer that takes a row between
// the wait and the take answers ErrRowsBusy, and RunHolding waits again keeping its keys.
//
// An empty take leaves the take to the transaction's own write, in the round trip of the write
// that needs the rows, since a row lock gives its transaction an xid: BeginHolding then waits for
// the rows before it begins, and a write that finds one held answers ErrRowsBusy for its caller to
// roll back and begin again.
func (s HoldStep) AwaitingRows(wait, take string, args ...any) HoldStep {
	s.rows = append(slices.Clone(s.rows), rowWait{wait: wait, take: take, args: args})
	return s
}

// AwaitingEachRow is AwaitingRows with one wait statement a row: wait runs once for each element of
// rows, with that element as its arguments, each in tries of its own. A statement that locks
// several rows keeps those it has locked while it waits for the next, so a writer that locks the
// same rows in another order can deadlock with it; a wait for one row holds no other row while it
// waits. take locks them all NOWAIT, with takeArgs, in the transaction's first round trip, and is
// skipped where it is empty.
func (s HoldStep) AwaitingEachRow(wait string, rows [][]any, take string, takeArgs ...any) HoldStep {
	waits := make([]rowWait, 0, len(s.rows)+len(rows)+1)
	waits = append(waits, s.rows...)
	for _, args := range rows {
		waits = append(waits, rowWait{wait: wait, args: args})
	}
	if take != "" {
		waits = append(waits, rowWait{take: take, args: takeArgs})
	}
	s.rows = waits
	return s
}

// Then runs check on the held connection once the step's keys are held and before any later
// step's: a read of what a later step's keys were chosen from, which cannot move while the step's
// keys are held, or work the transaction does in that place of its lock order. The check reads
// through q, the held connection, which is the only one its caller may use while its context is
// marked as holding one. A check that finds what the hold was built from moved answers
// ErrHoldStale; one that answers ErrHoldEnds ends the hold at its step.
func (s HoldStep) Then(check func(ctx context.Context, q Queryer) error) HoldStep {
	s.then = check
	return s
}

// Within bounds the wait for the step's keys to budget in all, as a lock_timeout of budget bounds
// the wait of the statement that takes them inside a transaction: its last try waits no longer than
// what is left of budget, and a try that then ends at its lock_timeout ends the hold with that
// try's own error (SQLSTATE 55P03, lock_not_available), the error such a statement ends with.
func (s HoldStep) Within(budget time.Duration) HoldStep {
	s.budget = budget
	return s
}

type holdNameKey struct{}

// WithHoldApplicationName is ctx under which a hold's waits show name as the application_name of
// their backend in pg_stat_activity, so a test tells one writer's wait from another's on the same
// statement: Pool.BeginHolding's owner holds, Pool.RunHolding's owner holds, row waits and insert
// probes, and Pool.WaitForOwnerRows' owner row waits. Each try sets the name for its own
// transaction alone (sessionLockTryName): the connection's own name is back the moment a try ends,
// whether the hold then begins its transaction, ends without one or fails, so no pooled connection
// keeps it. The transaction names itself, where its caller wants that, as it does without a hold.
func WithHoldApplicationName(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, holdNameKey{}, name)
}

// HoldApplicationName is the name ctx gives a hold's waits (WithHoldApplicationName), "" for none,
// so a writer names its transaction as its waits were named.
func HoldApplicationName(ctx context.Context) string {
	name, _ := ctx.Value(holdNameKey{}).(string)
	return name
}

// A test-hook writer names each invocation <prefix>:<boot>:<seq> (TestHookName): prefix names the
// writer, boot the process (DISPATCH_TEST_BOOT_ID, else its pid), and seq the invocation, one value
// of a counter of the process, taken once and kept across the invocation's waits, retries and
// transaction. So a reader of pg_stat_activity tells two invocations of one writer on one pooled
// connection apart, and the boot a backend serves, whatever name it saw before. Postgres keeps 63
// bytes of an application_name; a boot of at most TestHookBootMax bytes and a seq of at most 20
// digits leave TestHookPrefixMax for the prefix.
const (
	TestHookBootMax   = 12
	TestHookPrefixMax = 63 - len(":") - TestHookBootMax - len(":") - len("18446744073709551615")
)

var (
	testHookSeq         atomic.Uint64
	testHookBootPattern = regexp.MustCompile(`^[a-z0-9-]{1,12}$`)
)

func CheckTestHookBoot(boot string) error {
	if !testHookBootPattern.MatchString(boot) {
		return fmt.Errorf("a test boot id is 1 to %d of a-z, 0-9 and -, not %q", TestHookBootMax, boot)
	}
	return nil
}

func TestHookName(prefix, boot string) string {
	if boot == "" {
		boot = strconv.Itoa(os.Getpid())
	}
	return prefix + ":" + boot + ":" + strconv.FormatUint(testHookSeq.Add(1), 10)
}

// The owner lock's three spellings for one owner, by its lock key (Owner.LockKey) as owner_lock
// hashes it, and for one key hash, which several owners of one call are held by once their hashes
// are read in owner_lock's order (ownerHoldOrder). The session statements name themselves
// owner_lock_hold, so a reader of pg_stat_activity tells a held wait for an owner from a wait on
// another lock, and a test's `%owner_lock%` matches it beside the transaction's own statement.
const (
	ownerHold         = `select pg_advisory_lock($1, hashtext($2::text)) as owner_lock_hold`
	ownerHoldShared   = `select pg_advisory_lock_shared($1, hashtext($2::text)) as owner_lock_hold`
	ownerXactShared   = `select pg_advisory_xact_lock_shared($1, hashtext($2::text)) as owner_lock`
	ownerUnlock       = `select pg_advisory_unlock($1, hashtext($2::text))`
	ownerUnlockShared = `select pg_advisory_unlock_shared($1, hashtext($2::text))`

	ownerHashHold         = `select pg_advisory_lock($1, $2) as owner_lock_hold`
	ownerHashHoldShared   = `select pg_advisory_lock_shared($1, $2) as owner_lock_hold`
	ownerHashXact         = `select pg_advisory_xact_lock($1, $2) as owner_lock`
	ownerHashXactShared   = `select pg_advisory_xact_lock_shared($1, $2) as owner_lock`
	ownerHashUnlock       = `select pg_advisory_unlock($1, $2)`
	ownerHashUnlockShared = `select pg_advisory_unlock_shared($1, $2)`

	// ownerHoldOrder is the key hashes of a call of several owners in the order owner_lock takes
	// them: its own expression (migration 20261115200014_owner_lock_legacy_gate), every hash once,
	// ascending as a signed int4.
	ownerHoldOrder = `select distinct pg_catalog.hashtext(keyed.lock_key) from pg_catalog.unnest($1::text[]) as keyed(lock_key) order by 1`

	// unlockEverything gives back every session-level advisory lock of the held connection on a
	// hold that failed before its transaction took them over, answering true for FreeSessionLock.
	unlockEverything = `select true from pg_catalog.pg_advisory_unlock_all()`
)

// OwnerHoldStatement and OwnerHoldSharedStatement are the statements a hold of one owner waits on
// (HoldOwners, HoldOwnersShared), and OwnerHashHoldStatement the one a hold of several owners
// waits on for each key hash, exported so a test finds a session waiting on a held owner in
// pg_stat_activity (cmd/dispatch/shutdown_test.go, api/inbox_dismiss_race_test.go).
const (
	OwnerHoldStatement       = ownerHold
	OwnerHoldSharedStatement = ownerHoldShared
	OwnerHashHoldStatement   = ownerHashHold
)

// ownerKey is owner's lock held alone, keyed by its lock key.
func ownerKey(owner Owner, shared bool) AdvisoryKey {
	key := AdvisoryKey{
		What:    "lock " + string(owner.Kind) + " " + owner.Key,
		Session: ownerHold, Xact: ownerLock, Unlock: ownerUnlock,
		Args: []any{OwnerLockNamespace, owner.LockKey()},
	}
	if shared {
		key.What += " for share"
		key.Session, key.Xact, key.Unlock = ownerHoldShared, ownerXactShared, ownerUnlockShared
	}
	return key
}

// ownerHashKey is the owner lock of the key hash hash, one of a call of several owners, which what
// names (ownerHashWhat).
func ownerHashKey(hash int32, what string, shared bool) AdvisoryKey {
	key := AdvisoryKey{
		What:    what,
		Session: ownerHashHold, Xact: ownerHashXact, Unlock: ownerHashUnlock,
		Args: []any{OwnerLockNamespace, hash},
	}
	if shared {
		key.Session, key.Xact, key.Unlock = ownerHashHoldShared, ownerHashXactShared, ownerHashUnlockShared
	}
	return key
}

// ownerHashWhat names, in an error, the owner locks of one call of several owners, the owners by
// their lock keys.
func ownerHashWhat(owners []string, shared bool) string {
	what := fmt.Sprintf("lock owners %v", owners)
	if shared {
		what += " for share"
	}
	return what
}

// heldOwners is the owners a held transaction's hold took, by lock key, each with whether it is
// held shared, and which of them the transaction has asked for since it began (claimed). It lives
// on the context's holding mark from the transaction's begin to its end, and every read-phase owner
// lock of the transaction asks it first (admit).
type heldOwners struct {
	mu      sync.Mutex
	shared  map[string]bool
	claimed map[string]bool
}

// admit decides whether a waiting owner lock of owners (shared or exclusive) inside the held
// transaction keeps the hold a prefix of the transaction's lock calls, and records the hold's
// owners it asks for. A call of covered owners alone is the call the hold took, or one the
// transaction made before; a call that names an owner the hold does not cover is a later call,
// which the transaction without the hold makes holding everything the hold holds only once every
// owner of the hold has been asked for. Anything else is refused with ErrHoldIncomplete before it
// waits: an uncovered owner asked for while a held one is not yet asked for - in one call, an
// owner that may hash below one the hold took, which owner_lock would have taken first - and an
// owner held shared asked for exclusive, which waits on every other shared holder of it.
func (h *heldOwners) admit(owners []Owner, shared bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	var uncovered, fresh []string
	for _, owner := range owners {
		key := owner.LockKey()
		heldShared, held := h.shared[key]
		switch {
		case !held:
			uncovered = append(uncovered, key)
		case heldShared && !shared:
			return fmt.Errorf("%w: %s is held shared and asked for exclusive", ErrHoldIncomplete, key)
		case !h.claimed[key]:
			fresh = append(fresh, key)
		}
	}
	if len(uncovered) > 0 && len(h.claimed) < len(h.shared) {
		var pending []string
		for key := range h.shared {
			if !h.claimed[key] {
				pending = append(pending, key)
			}
		}
		slices.Sort(pending)
		return fmt.Errorf("%w: %v asked for while the hold's %v are not yet asked for", ErrHoldIncomplete, uncovered, pending)
	}
	for _, key := range fresh {
		h.claimed[key] = true
	}
	return nil
}

// admitHeld is admit for ctx's held transaction, nil where ctx holds none. A try never waits, so
// it adds no edge, and is never refused.
func admitHeld(ctx context.Context, level *ownerLockLevel, owners []Owner) error {
	if level.skips {
		return nil
	}
	state := trackedBy(ctx)
	if state == nil {
		return nil
	}
	held := state.owners.Load()
	if held == nil {
		return nil
	}
	return held.admit(owners, level == ownerLockShared)
}

// BeginHolding opens a transaction as BeginTx does, every wrapper begin adds included, once it
// holds the keys of steps, waited for outside any transaction of its own (the comment above).
//
// It takes a connection of the pool and marks ctx as holding it for the whole wait, so a pooled
// read made under that mark is refused (poolguard.ErrNestedAcquire), and a step's check reads through the
// connection it is handed. For each step in order it waits for each key in tries of SessionLockTry
// (WaitForSessionLock) and then runs the step's check. Several owners of one step are held in
// owner_lock's order, read in one round trip before the first wait (ownerHoldOrder). A key two
// steps name is held once, at its first step, and an owner held shared that a later step asks for
// exclusive is refused (ErrHoldIncomplete), since that later wait would wait on the hold's own
// fellow holders. Then it begins on that connection, and in the transaction's first round trip
// takes every key at transaction level, takes the steps' rows without waiting where the step names
// a take (AwaitingRows) and gives back every session hold, each of whose unlocks must answer true.
//
// Every failure before the transaction holds the keys gives every session hold back
// (duty.FreeSessionLock of pg_advisory_unlock_all, which closes the connection out of the pool
// where the unlock does not answer) and clears the mark; a context that ended inside a try has had
// its connection closed by pgx already, and Postgres drops what that session held. A check's
// ErrHoldStale comes back as it is. With no step, or no key and no check in any step, it is
// BeginTx. Under a cut it is refused, as a connection handed out is (RefusedAtCutError): a cut's
// transaction cannot write, so nothing at a cut takes an owner lock.
//
// Legacy owner rows are taken at the transaction's original owner call, not here: moving them
// ahead of an intervening row lock could add a wait-for cycle with a writer of an earlier build.
// That call only tries the rows and returns HoldRowsBusy if one is held. Its whole caller must
// roll back, release every reservation, wait outside and reconstruct its attempt (RetryHeld).
func (p *Pool) BeginHolding(ctx context.Context, options pgx.TxOptions, steps ...HoldStep) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(steps, func(step HoldStep) bool {
		return len(step.owners) > 0 || len(step.keys) > 0 || step.then != nil
	}) {
		return p.begin(ctx, options)
	}
	if err := refuseAtCut(ctx, "BeginHolding"); err != nil {
		return nil, err
	}
	conn, err := p.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	release := holdHeld(ctx)
	run := &holdRun{conn: conn, release: release}
	tx, err := run.begin(ctx, options, steps)
	if err != nil {
		return nil, err
	}
	beforeCommit, _ := ctx.Value(beforeCommitKey{}).(BeforeCommit)
	tracker := trackerOf(ctx)
	if tracker != nil {
		tracker.owners.Store(&heldOwners{shared: run.owners, claimed: make(map[string]bool, len(run.owners))})
	}
	return &trackedTx{Tx: tx, conn: conn, release: release, beforeCommit: beforeCommit, mark: ctx}, nil
}

// heldState is what the pool keeps on a caller's mark (poolguard.Keep) for its held transactions.
// owners is the owners a held transaction's hold took (BeginHolding, RunHolding), which its owner
// locks are checked against (heldOwners.admit), until that hold's release (holdHeld). busy is the
// HoldRowsBusy an owner call of the mark's own held transaction last answered (lockOwnersAt), which
// outlives that transaction's end for its caller to read back (BusyOf), and commits counts the
// transactions the pool opened under the mark that have committed since the state was kept
// (trackedTx.Commit, CommittedSince); no release clears either. A fresh mark (poolguard's
// ForConcurrentRead, ForConcurrentWorker) keeps a state of its own, so callers side by side never
// read each other's held owners.
type heldState struct {
	owners  atomic.Pointer[heldOwners]
	busy    atomic.Pointer[HoldRowsBusy]
	commits atomic.Uint64
}

type heldStateKey struct{}

func newHeldState() any { return new(heldState) }

// trackerOf is the state the pool keeps on ctx's mark, kept now where the mark keeps none yet, and
// nil for a context the pool does not track.
func trackerOf(ctx context.Context) *heldState {
	state, _ := poolguard.Keep(ctx, heldStateKey{}, newHeldState).(*heldState)
	return state
}

// trackedBy is the state the pool keeps on ctx's mark, nil where it keeps none. Only a held
// transaction (BeginHolding, RunHolding) and a commit mark (MarkCommits) keep one, so a reader that
// finds none has nothing to read, and an unheld transaction allocates none.
func trackedBy(ctx context.Context) *heldState {
	state, _ := poolguard.Kept(ctx, heldStateKey{}).(*heldState)
	return state
}

// holdHeld marks ctx as holding a connection of the pool for a held transaction (poolguard.Hold),
// and returns the release that clears that mark and the owners the transaction's hold took, at most
// once: a second call must not clear what a later hold under the same mark took.
func holdHeld(ctx context.Context) func() {
	release := poolguard.Hold(ctx)
	return sync.OnceFunc(func() {
		release()
		if state := trackedBy(ctx); state != nil {
			state.owners.Store(nil)
		}
	})
}

// HoldRowsBusy means an owner call found a legacy owner row held by another transaction. It takes
// no waiting row lock. Before calling Wait, the caller must roll back its entire transaction and
// release every reservation or writer slot; rolling back a savepoint alone is not sufficient.
// After Wait it must rebuild the whole attempt, not reuse reservation steps (RetryHeld). The owner
// call records it on its context's tracker as it answers it, and only a caller that reads it back
// under that context (BusyOf) acts on it.
type HoldRowsBusy struct {
	exclusive, shared []Owner
}

func (b *HoldRowsBusy) Error() string {
	return fmt.Sprintf("another transaction holds the rows of owners %v, and of owners %v held shared", lockKeys(b.exclusive), lockKeys(b.shared))
}

// BusyOf answers the HoldRowsBusy in err's chain that an owner call of ctx's own held transaction
// recorded on ctx's tracker (lockOwnersAt), and true, once: it takes that record as it answers it,
// so the same busy is never waited for twice. Any other HoldRowsBusy in the chain - another
// operation's, carried in an error that operation left for others to read (a document room's
// failure keeps its cause), or one already answered - is an ordinary error, and BusyOf answers
// false, as it does for an error with none in its chain and for a context the pool does not track,
// where no owner call answers a busy (lockOwnersAt waits for the row as before instead).
func BusyOf(ctx context.Context, err error) (*HoldRowsBusy, bool) {
	tracker := trackedBy(ctx)
	if tracker == nil || err == nil {
		return nil, false
	}
	busy := tracker.busy.Load()
	if busy == nil || !errors.Is(err, busy) || !tracker.busy.CompareAndSwap(busy, nil) {
		return nil, false
	}
	return busy, true
}

// CommitMark is a point in the run of transactions ctx's tracker has seen commit (MarkCommits).
type CommitMark struct {
	tracker *heldState
	commits uint64
}

// MarkCommits marks where ctx's run of commits stands now, for CommittedSince: a caller that may
// run its work again, as a retry of a held attempt does, marks before each attempt.
func MarkCommits(ctx context.Context) CommitMark {
	tracker := trackerOf(ctx)
	if tracker == nil {
		return CommitMark{}
	}
	return CommitMark{tracker: tracker, commits: tracker.commits.Load()}
}

// CommittedSince reports whether a transaction the pool opened under ctx (Begin, BeginTx,
// BeginHolding, and every one opened under a context derived from it) has committed since mark was
// made, so a caller can refuse to run work again once part of it is durable. A savepoint's release
// is no commit. A statement run alone on the pool, its own implicit transaction, is not counted:
// a caller that writes that way before an attempt guards that write itself. A context the pool does
// not track, or a mark made under another context, answers true, since nothing says no commit
// happened.
func CommittedSince(ctx context.Context, mark CommitMark) bool {
	tracker := trackedBy(ctx)
	return tracker == nil || tracker != mark.tracker || tracker.commits.Load() != mark.commits
}

// HeldPool is the guarded, outside-transaction row wait needed by a held attempt's retry.
type HeldPool interface {
	WaitForOwnerRows(context.Context, []Owner, bool) error
}

// WaitForOwnerRows waits outside any transaction for owners' rows at their held mode. The caller
// must release every reservation and transaction before entering this guarded wait.
func (p *Pool) WaitForOwnerRows(ctx context.Context, owners []Owner, shared bool) error {
	level := ownerLockExclusive
	if shared {
		level = ownerLockShared
	}
	return waitForOwnerRows(ctx, p, level, owners)
}

// Wait waits for each busy row outside any transaction, one row per implicit batch, at its
// owner's row-lock level. The pool guard refuses a context whose transaction has not ended.
func (b *HoldRowsBusy) Wait(ctx context.Context, p HeldPool) error {
	if err := p.WaitForOwnerRows(ctx, b.exclusive, false); err != nil {
		return err
	}
	return p.WaitForOwnerRows(ctx, b.shared, true)
}

// RetryHeld runs a complete held attempt again when an owner call of ctx's own held transaction
// only tried a busy legacy row (BusyOf); a busy recorded under any other context is an ordinary
// error, answered as it is. attempt runs under ctx, or a context derived from it, and must release
// its transaction, ledger and external reservations before it returns an error, and create fresh
// ones each time. The wait holds nothing: it is refused (poolguard.ErrNestedAcquire) while ctx still marks a
// connection held, so an attempt that returns its HoldRowsBusy before its transaction has ended
// fails rather than waits inside it. A busy retry has no attempt cap and consumes none of a
// caller's stale-input attempts; only ctx, and its deadline, ends it. Each outside wait gives up
// its queue position.
func RetryHeld[T any](ctx context.Context, pool HeldPool, attempt func() (T, error)) (T, error) {
	for {
		if err := ctx.Err(); err != nil {
			var zero T
			return zero, err
		}
		answer, err := attempt()
		busy, ok := BusyOf(ctx, err)
		if !ok {
			return answer, err
		}
		if err := busy.Wait(ctx, pool); err != nil {
			return answer, err
		}
	}
}

// BeginHoldingAndLock begins a held transaction (BeginHolding) of the steps hold reads, and runs
// lock in it: the transaction's own first lock calls, those the hold was read for. The hold is read
// on the pool and the transaction reads its locks again, and a row written between the two reads
// can make the second name an owner the first did not (ErrHoldIncomplete), or a check of the hold
// find what it was read from moved (ErrHoldStale). Then the transaction rolls back, which frees
// everything, and the hold is read and taken again, holdAttempts times in all; past that it answers
// the last attempt's error. Any other error of the begin or of lock it answers as it is.
func (p *Pool) BeginHoldingAndLock(
	ctx context.Context, options pgx.TxOptions, hold func(context.Context) []HoldStep, lock func(context.Context, pgx.Tx) error,
) (pgx.Tx, error) {
	for attempt := 1; ; attempt++ {
		tx, err := p.BeginHolding(ctx, options, hold(ctx)...)
		if err == nil {
			if err = lock(ctx, tx); err == nil {
				return tx, nil
			}
			rollback, cancel := duty.LeaseCall()
			_ = tx.Rollback(rollback)
			cancel()
		}
		if attempt == holdAttempts || (!errors.Is(err, ErrHoldIncomplete) && !errors.Is(err, ErrHoldStale)) {
			return nil, err
		}
	}
}

// holdRun is one BeginHolding: its connection, the release of ctx's mark, the keys it holds at
// session level in the order it took them, and the owners among them by lock key, each with
// whether it is held shared: those of the steps it reached, which a check that ends the hold
// leaves out the later steps of.
type holdRun struct {
	conn    *pgxpool.Conn
	release func()
	held    []AdvisoryKey
	owners  map[string]bool
}

// begin waits for every step's keys, runs each step's check, begins and takes the keys over into
// the transaction. Every failure frees what the run holds (free) before it answers, and so does a
// panic - of a check, of the resolve, of the begin - which it raises again once the run is free, so
// no connection holding session locks outlives the panic the server's handler recovers.
func (r *holdRun) begin(ctx context.Context, options pgx.TxOptions, steps []HoldStep) (pgx.Tx, error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			r.free()
			panic(recovered)
		}
	}()
	keys, ownersOf, err := r.resolve(ctx, steps)
	if err != nil {
		r.free()
		return nil, err
	}
	r.owners = map[string]bool{}
	var rows []rowWait
	name, _ := ctx.Value(holdNameKey{}).(string)
waits:
	for index, step := range steps {
		var deadline time.Time
		if step.budget > 0 {
			deadline = time.Now().Add(step.budget)
		}
		for _, key := range keys[index] {
			if held, err := waitForSessionLockUntil(ctx, r.conn, deadline, name, key.Session, key.Unlock, key.Args...); err != nil {
				if held {
					r.held = append(r.held, key)
				}
				r.free()
				return nil, fmt.Errorf("hold %s: %w", key.What, err)
			}
			r.held = append(r.held, key)
		}
		for _, owner := range ownersOf[index] {
			r.owners[owner.LockKey()] = step.shared
		}
		rows = append(rows, step.rows...)
		if step.then != nil {
			switch err := step.then(ctx, r.conn); {
			case errors.Is(err, ErrHoldEnds):
				break waits
			case err != nil:
				r.free()
				return nil, err
			}
		}
	}
	for _, held := range rows {
		if held.take != "" {
			continue
		}
		if err := waitForHeldRows(ctx, r.conn, name, held); err != nil {
			r.free()
			return nil, err
		}
	}
	for {
		tx, err := r.conn.BeginTx(ctx, options)
		if err != nil {
			r.free()
			return nil, fmt.Errorf("begin transaction: %w", err)
		}
		err = r.takeOver(ctx, tx, rows)
		if err == nil {
			return tx, nil
		}
		rollback, cancel := duty.LeaseCall()
		_ = tx.Rollback(rollback)
		cancel()
		if len(rows) == 0 || !IsLockNotAvailable(err) {
			r.free()
			return nil, err
		}
		for _, held := range rows {
			if err := waitForHeldRows(ctx, r.conn, name, held); err != nil {
				r.free()
				return nil, err
			}
		}
	}
}

// resolve is each step's keys in the order the step takes them, and each step's owners, every key
// a step before it holds left out, read in one round trip for the steps of several owners
// (ownerHoldOrder). A key is the one a step before it holds where both name one statement and
// arguments Go spells alike (%#v): spelled bare, the arguments of two distinct keys can run
// together alike - ("a", "bc") and ("ab", "c") - and the later would go unheld. It refuses an owner
// held shared that a later step asks for exclusive.
func (r *holdRun) resolve(ctx context.Context, steps []HoldStep) ([][]AdvisoryKey, [][]Owner, error) {
	modes := map[string]bool{}
	taken := map[[2]string]bool{}
	ownersOf := make([][]Owner, len(steps))
	batch := &pgx.Batch{}
	for index, step := range steps {
		for _, owner := range step.owners {
			key := owner.LockKey()
			heldShared, held := modes[key]
			switch {
			case held && heldShared && !step.shared:
				return nil, nil, fmt.Errorf("%w: %s is held shared by an earlier step and asked for exclusive", ErrHoldIncomplete, key)
			case held:
				continue
			}
			modes[key] = step.shared
			ownersOf[index] = append(ownersOf[index], owner)
		}
		if len(ownersOf[index]) > 1 {
			batch.Queue(ownerHoldOrder, lockKeys(ownersOf[index]))
		}
	}
	var results pgx.BatchResults
	if batch.Len() > 0 {
		results = r.conn.SendBatch(ctx, batch)
		defer results.Close()
	}
	keys := make([][]AdvisoryKey, len(steps))
	for index, step := range steps {
		switch owners := ownersOf[index]; {
		case len(owners) == 1:
			keys[index] = append(keys[index], ownerKey(owners[0], step.shared))
		case len(owners) > 1:
			names := lockKeys(owners)
			rows, err := results.Query()
			if err != nil {
				return nil, nil, fmt.Errorf("order owners %v: %w", names, err)
			}
			hashes, err := pgx.CollectRows(rows, pgx.RowTo[int32])
			if err != nil {
				return nil, nil, fmt.Errorf("order owners %v: %w", names, err)
			}
			what := ownerHashWhat(names, step.shared)
			for _, hash := range hashes {
				keys[index] = append(keys[index], ownerHashKey(hash, what, step.shared))
			}
		}
		for _, key := range step.keys {
			identity := [2]string{key.Session, fmt.Sprintf("%#v", key.Args)}
			if taken[identity] {
				continue
			}
			taken[identity] = true
			keys[index] = append(keys[index], key)
		}
	}
	if results != nil {
		if err := results.Close(); err != nil {
			return nil, nil, fmt.Errorf("order the hold's owners: %w", err)
		}
	}
	return keys, ownersOf, nil
}

// takeOver takes every held key at transaction level in tx, then NOWAIT the rows of the hold's
// steps that name a take (HoldStep.AwaitingRows), and gives back each key's session hold, in one
// round trip: the transaction-level requests are granted at once, the session holding each key in
// the mode asked, and an unlock leaves the transaction's own hold of that key in place. Each unlock
// must answer true. A row another transaction holds ends the batch with 55P03 before any unlock, so
// the session keeps every key. Owner rows remain at the transaction's own owner call.
func (r *holdRun) takeOver(ctx context.Context, tx pgx.Tx, rows []rowWait) error {
	batch := &pgx.Batch{}
	for _, key := range r.held {
		QueueExec(batch, "take over "+key.What, key.Xact, key.Args...)
	}
	for _, held := range rows {
		if held.take != "" {
			batch.Queue(held.take, held.args...)
		}
	}
	for _, key := range r.held {
		batch.Queue(key.Unlock, key.Args...).QueryRow(func(row pgx.Row) error {
			var freed bool
			if err := row.Scan(&freed); err != nil {
				return fmt.Errorf("give back the hold of %s: %w", key.What, err)
			}
			if !freed {
				return fmt.Errorf("give back the hold of %s: the session did not hold it", key.What)
			}
			return nil
		})
	}
	return tx.SendBatch(ctx, batch).Close()
}

// free gives back every session hold the run may have taken and its connection
// (duty.FreeSessionLock, which closes a connection whose unlock does not answer, and releases one a
// cancelled statement closed), then clears ctx's mark. A run that took nothing gives the
// connection back as it is.
func (r *holdRun) free() {
	if len(r.held) == 0 {
		r.conn.Release()
	} else if err := duty.FreeSessionLock(r.conn, unlockEverything); err != nil && !errors.Is(err, duty.ErrSessionClosed) {
		slog.Error("dispatch: free a hold's session locks", "error", err)
	}
	r.release()
}

// RunHolding retains the session-level admission keys until the complete operation ends. Unlike
// BeginHolding, a row taken by an earlier build between the outside wait and the NOWAIT take can
// roll the transaction back without releasing those keys and admitting a later operation first.
// attempt may commit itself (including a committed partial result with an error); otherwise a
// successful attempt is committed here. Only ErrRowsBusy retries a rolled-back attempt.
//
// Where steps hold owners, each attempt's transaction is a held one to its owner calls, as a
// BeginHolding transaction is: beside an earlier build, under a context the pool tracks, the call
// only tries the owners' rows and answers a HoldRowsBusy, which ends RunHolding with every key
// given back, for its caller to wait for those rows outside it (RetryHeld).
func (p *Pool) RunHolding(ctx context.Context, options pgx.TxOptions, steps []HoldStep, attempt func(pgx.Tx) error) error {
	if err := p.guard(ctx); err != nil {
		return err
	}
	if err := refuseAtCut(ctx, "RunHolding"); err != nil {
		return err
	}
	conn, err := p.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	run := &holdRun{conn: conn, release: holdHeld(ctx)}
	defer run.free()
	keys, ownersOf, err := run.resolve(ctx, steps)
	if err != nil {
		return err
	}
	run.owners = map[string]bool{}
	for index, step := range steps {
		for _, owner := range ownersOf[index] {
			run.owners[owner.LockKey()] = step.shared
		}
	}
	name, _ := ctx.Value(holdNameKey{}).(string)
	for index, step := range steps {
		var deadline time.Time
		if step.budget > 0 {
			deadline = time.Now().Add(step.budget)
		}
		for _, key := range keys[index] {
			held, err := waitForSessionLockUntil(ctx, conn, deadline, name, key.Session, key.Unlock, key.Args...)
			if held {
				run.held = append(run.held, key)
			}
			if err != nil {
				return fmt.Errorf("hold %s: %w", key.What, err)
			}
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, step := range steps {
			for _, rows := range step.rows {
				if err := waitForHeldRows(ctx, conn, name, rows); err != nil {
					return err
				}
			}
			if step.then != nil {
				if err := step.then(ctx, conn); err != nil {
					return err
				}
			}
		}
		err := run.rowAttempt(ctx, options, steps, attempt)
		if !errors.Is(err, ErrRowsBusy) {
			return err
		}
		var busy *busyInsert
		if errors.As(err, &busy) {
			if err := probeHeldInsert(ctx, conn, name, busy); err != nil {
				return err
			}
		}
	}
}

// waitForHeldRows sends rows' wait statement in tries until one ends neither at its bound nor in a
// deadlock. Each try is a transaction of its own bounded whole by RowTryBound (sendAlone), which
// commits where the wait succeeded. A name that is not empty is the application_name each try shows
// while it waits (sessionLockTryName), local to the try's transaction.
func waitForHeldRows(ctx context.Context, conn *pgxpool.Conn, name string, rows rowWait) error {
	if rows.wait == "" {
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		bound := SessionLockTry
		if deadline, ok := ctx.Deadline(); ok {
			bound = min(bound, time.Until(deadline))
			if bound <= 0 {
				<-ctx.Done()
				return ctx.Err()
			}
		}
		err := sendAlone(ctx, conn, true, rowTryBounds(bound, name), batchOf(rows.wait, rows.args...))
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !TryEndedAtBound(err) && !deadlockDetected(err) {
			return err
		}
	}
}

// deadlockDetected reports whether err is a deadlock Postgres broke (SQLSTATE 40P01). A row wait's
// try and an insert's probe are each a transaction of its own that locks only what its one
// statement locks, so the deadlock that ends one ends that transaction's part of the cycle and
// gives those locks back, and the wait goes on as after a try that ended at its bound. It ends no
// other part: the session-level keys RunHolding keeps across its tries stay held, and nothing here
// rules out a cycle through them.
func deadlockDetected(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40P01"
}

func (r *holdRun) rowAttempt(ctx context.Context, options pgx.TxOptions, steps []HoldStep, attempt func(pgx.Tx) error) error {
	raw, err := r.conn.BeginTx(ctx, options)
	if err != nil {
		return err
	}
	before, _ := ctx.Value(beforeCommitKey{}).(BeforeCommit)
	if len(r.owners) > 0 {
		if tracker := trackerOf(ctx); tracker != nil {
			tracker.owners.Store(&heldOwners{shared: r.owners, claimed: make(map[string]bool, len(r.owners))})
		}
	}
	tx := &trackedTx{Tx: raw, beforeCommit: before, mark: ctx}
	defer func() {
		rollback, cancel := duty.LeaseCall()
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	batch := &pgx.Batch{}
	for _, key := range r.held {
		batch.Queue(key.Xact, key.Args...)
	}
	for _, step := range steps {
		for _, rows := range step.rows {
			if rows.take != "" {
				batch.Queue(rows.take, rows.args...)
			}
		}
	}
	if batch.Len() > 0 {
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			if IsLockNotAvailable(err) {
				return fmt.Errorf("%w: %w", ErrRowsBusy, err)
			}
			return err
		}
	}
	err = attempt(tx)
	if tx.Conn().PgConn().TxStatus() == 'I' {
		return err
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// busyInsert is a try's refusal (tryStatement): ErrRowsBusy, with the statement and arguments
// RunHolding probes for again, and the server's own error.
type busyInsert struct {
	statement string
	args      []any
	cause     error
}

func (b *busyInsert) Error() string   { return ErrRowsBusy.Error() + ": " + b.cause.Error() }
func (b *busyInsert) Unwrap() []error { return []error{ErrRowsBusy, b.cause} }

// TryWrite bounds only the write statement's lock waits, restoring the exact setting before later
// statements. RunHolding rolls a busy attempt back before probing this statement without committing
// it; an earlier build's uncommitted same-key insert must not reserve the key without its effect.
func TryWrite(ctx context.Context, tx pgx.Tx, statement string, args ...any) (pgconn.CommandTag, error) {
	var tag pgconn.CommandTag
	err := tryStatement(ctx, tx, func(queued *pgx.QueuedQuery) {
		queued.Exec(func(got pgconn.CommandTag) error {
			tag = got
			return nil
		})
	}, statement, args...)
	return tag, err
}

// TryWriteRows is TryWrite of a write that answers rows, which read reads.
func TryWriteRows(ctx context.Context, tx pgx.Tx, read func(pgx.Rows) error, statement string, args ...any) error {
	return tryStatement(ctx, tx, func(queued *pgx.QueuedQuery) { queued.Query(read) }, statement, args...)
}

// TryRow is TryWrite of a statement that answers one row, which scan reads; no row is
// pgx.ErrNoRows. A read sent as one is refused at once by a table another transaction holds in
// access exclusive mode, as a migration does, rather than wait for it inside the transaction.
func TryRow(ctx context.Context, tx BatchSender, scan func(pgx.Row) error, statement string, args ...any) error {
	return tryStatement(ctx, tx, func(queued *pgx.QueuedQuery) { queued.QueryRow(scan) }, statement, args...)
}

// BatchSender is what a row try is sent on (TryRow): the caller's transaction, which a read of
// another package takes by this method alone, so that package's census of its reads, which knows
// a read by the interface it reads on, still finds it (refs.DocumentIsCited).
type BatchSender interface {
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
}

// aloneTryBound is the lock_timeout of a statement sent as a try of its own (Pool.TryExec), local
// to the try's transaction (sendAlone), so the connection goes back to its pool as it came.
const aloneTryBound = `select set_config('lock_timeout', '1ms', true)`

// TryExec sends statement with args as a transaction of its own under a lock_timeout of 1 ms
// (aloneTryBound), set in its first round trip, before the statement is parsed (sendAlone). A lock
// another transaction holds is refused at once with the server's own error (IsLockNotAvailable),
// and the statement writes nothing: a writer that leaves a held row for its next pass, rather than
// wait for it inside the statement.
func (p *Pool) TryExec(ctx context.Context, statement string, args ...any) (pgconn.CommandTag, error) {
	var tag pgconn.CommandTag
	batch := &pgx.Batch{}
	batch.Queue(statement, args...).Exec(func(got pgconn.CommandTag) error {
		tag = got
		return nil
	})
	return tag, p.tryAlone(ctx, batch)
}

// TryQueryRow is TryExec of a statement that answers one row, which scan reads; no row is
// pgx.ErrNoRows.
func (p *Pool) TryQueryRow(ctx context.Context, scan func(pgx.Row) error, statement string, args ...any) error {
	batch := &pgx.Batch{}
	batch.Queue(statement, args...).QueryRow(scan)
	return p.tryAlone(ctx, batch)
}

// tryAlone sends batch on a connection of p in a transaction of its own under aloneTryBound, and
// commits it where batch succeeded (sendAlone).
func (p *Pool) tryAlone(ctx context.Context, batch *pgx.Batch) error {
	conn, err := p.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	return sendAlone(ctx, conn, true, func(bounds *pgx.Batch) { bounds.Queue(aloneTryBound) }, batch)
}

// TryAlone sends statement with args once on conn, outside any transaction of its caller's, as a
// try bounded whole by bound (RowTryBound) in a transaction of its own, set before the statement is
// parsed, which commits where the statement succeeded (sendAlone). A try that ends at its bound
// answers TryEndedAtBound, and the caller tries again while it waits.
func TryAlone(ctx context.Context, conn *pgxpool.Conn, bound time.Duration, statement string, args ...any) error {
	return sendAlone(ctx, conn, true, rowTryBounds(bound, ""), batchOf(statement, args...))
}

// sendAlone sends batch on conn in a transaction of its own: its first round trip begins the
// transaction and runs bound's statements, each a set_config local to it, and batch follows in a
// round trip of its own, so every bound is in force when batch's statements are parsed. One batch
// holding both would not give that: pgx describes a statement its connection has not prepared in a
// round trip before the batch that runs it, outside that batch's implicit transaction, and that
// parse takes the statement's table locks under the session's own lock_timeout. The transaction
// commits where keep is set and batch succeeded, and rolls back otherwise, so no setting outlives
// it on conn.
func sendAlone(ctx context.Context, conn *pgxpool.Conn, keep bool, bound func(*pgx.Batch), batch *pgx.Batch) error {
	bounds := &pgx.Batch{}
	bounds.BeginTx(pgx.TxOptions{})
	bound(bounds)
	return runAlone(ctx, conn.SendBatch(ctx, bounds), keep, batch)
}

// runAlone ends a try of sendAlone's once begun answers its first round trip, a batch that began
// the try's transaction (pgx.Batch.BeginTx) and set its bounds: it sends batch in that
// transaction, then commits where keep is set and both succeeded, or rolls back.
func runAlone(ctx context.Context, begun pgx.BatchResults, keep bool, batch *pgx.Batch) error {
	tx := begun.Tx()
	defer func() {
		rollback, cancel := duty.LeaseCall()
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	if err := begun.Close(); err != nil {
		return err
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	if !keep {
		return nil
	}
	return tx.Commit(ctx)
}

// rowTryBounds queues RowTryBound at bound, and the try's application_name where name is not empty
// (sessionLockTryName), into a try's first round trip (sendAlone).
func rowTryBounds(bound time.Duration, name string) func(*pgx.Batch) {
	return func(bounds *pgx.Batch) {
		bounds.Queue(RowTryBound, strconv.FormatInt(StatementTimeout(bound).Milliseconds(), 10))
		if name != "" {
			bounds.Queue(sessionLockTryName, name)
		}
	}
}

// batchOf is a batch of statement with args alone.
func batchOf(statement string, args ...any) *pgx.Batch {
	batch := &pgx.Batch{}
	batch.Queue(statement, args...)
	return batch
}

// rowTrySet and rowTryRestore are a try's bound within a transaction: rowTrySet keeps the
// transaction's own lock_timeout and sets 1 ms, and rowTryRestore sets the kept one back, both
// local to the transaction (tryStatement, WriteBatch.QueueTry).
const (
	rowTrySet     = `select set_config('dispatch.row_lock_timeout', current_setting('lock_timeout'), true), set_config('lock_timeout', '1ms', true)`
	rowTryRestore = `select set_config('lock_timeout', current_setting('dispatch.row_lock_timeout'), true)`
)

// tryStatement sends statement with args in tx under a lock_timeout of 1 ms, restoring the
// transaction's own after it, and answers a lock it was refused as a *busyInsert (ErrRowsBusy).
// answer sets what reads the statement's answer. The bound is a round trip of its own before the
// statement's batch: pgx describes a statement it has not prepared in a round trip before the
// batch runs, and that parse takes the statement's table locks, so a bound sent in the same batch
// would not be in force there.
func tryStatement(ctx context.Context, tx BatchSender, answer func(*pgx.QueuedQuery), statement string, args ...any) error {
	bound := &pgx.Batch{}
	bound.Queue(rowTrySet)
	err := tx.SendBatch(ctx, bound).Close()
	if err == nil {
		batch := &pgx.Batch{}
		answer(batch.Queue(statement, args...))
		batch.Queue(rowTryRestore)
		err = tx.SendBatch(ctx, batch).Close()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if IsLockNotAvailable(err) {
		return &busyInsert{statement: statement, args: args, cause: err}
	}
	return err
}

// WaitForRefusedTry waits, where err carries a try another transaction's lock refused (TryWrite,
// WriteBatch.QueueTry), for that lock: it sends the try's statement on a connection of p, outside
// any transaction of ctx's, in tries of SessionLockTry that roll back (probeHeldInsert), until one
// ends neither at its bound nor in a deadlock. It answers whether err carried one; it waits for
// nothing where it did not.
func (p *Pool) WaitForRefusedTry(ctx context.Context, err error) (bool, error) {
	var busy *busyInsert
	if !errors.As(err, &busy) {
		return false, nil
	}
	if err := p.guard(ctx); err != nil {
		return true, err
	}
	conn, err := p.pool.Acquire(ctx)
	if err != nil {
		return true, err
	}
	defer conn.Release()
	return true, probeHeldInsert(ctx, conn, "", busy)
}

// probeHeldInsert waits for busy's insert in tries, each a transaction of its own that it rolls
// back (sendAlone), until one ends neither at its bound nor in a deadlock. A name that is not empty
// is the application_name each try shows while it waits (sessionLockTryName).
func probeHeldInsert(ctx context.Context, conn *pgxpool.Conn, name string, busy *busyInsert) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		bound := SessionLockTry
		if deadline, ok := ctx.Deadline(); ok {
			bound = min(bound, time.Until(deadline))
			if bound <= 0 {
				<-ctx.Done()
				return ctx.Err()
			}
		}
		err := sendAlone(ctx, conn, false, rowTryBounds(bound, name), batchOf(busy.statement, busy.args...))
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !TryEndedAtBound(err) && !deadlockDetected(err) {
			return err
		}
	}
}
