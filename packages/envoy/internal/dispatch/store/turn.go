package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// AdvisoryLock is a transaction's advisory lock of a row of the lock registry that a write takes
// through LockRegistered or LockAdvisoriesLast, which the registry notes at its grant
// (advisorystore.Granted). Key is the SQL of the lock's key, in which $1 is Arg. A key that
// LockAdvisoriesLast takes several of is a bigint. With a Space the lock is one of two numbers, Space
// and Key, and Key is an int4. Last marks a lock that the write takes after its last owner's lock. A
// writer of BeginInTurn waits in Postgres for such a lock alone, so that it never waits for another
// lock while it holds this one.
type AdvisoryLock struct {
	Space int32
	Key   string
	Arg   string
	Last  bool
}

func (l AdvisoryLock) args() []any {
	if strings.Contains(l.Key, "$1") {
		return []any{l.Arg}
	}
	return nil
}

type turnLock struct {
	owner    Owner
	advisory AdvisoryLock
	row      *advisorystore.Row
	key      string
	rows     bool
	load     string
}

var turnRanks = map[OwnerKind]int{OwnerArtifact: 4, OwnerIssue: 6, OwnerProject: 8}

const (
	turnRankTree = 2
	turnRankLast = 10
)

func (l turnLock) ofTree() bool { return l.advisory.Space == advisorystore.DependencyTreeLockNamespace }

func (l turnLock) rank() int {
	switch {
	case l.advisory.Last:
		return turnRankLast
	case l.ofTree():
		return turnRankTree
	}
	return turnRanks[l.owner.Kind]
}

func (l turnLock) ofOwner() bool { return l.owner != (Owner{}) && l.load == "" }

func (l turnLock) keyed() bool { return l.ofOwner() || l.row != nil }

func (l turnLock) kind() turnLock {
	return turnLock{advisory: AdvisoryLock{Key: l.advisory.Key}, row: l.row}
}

func (l turnLock) name() string {
	switch {
	case l.ofOwner():
		return l.owner.LockKey()
	case l.row != nil:
		return l.key
	case l.rows:
		return "a row"
	}
	return fmt.Sprint(l.advisory.Key, " of ", l.advisory.args())
}

func ownerTurnLocks(owners []Owner) []turnLock {
	locks := make([]turnLock, len(owners))
	for index, owner := range owners {
		locks[index] = turnLock{owner: owner}
	}
	return locks
}

var (
	errTurnBusy    = errors.New("store: a lock of this write is busy, and the write waits for its turn")
	errTurnExpired = errors.New("store: the write waited for its turn as long as it may")
)

// TurnRefusedError is the end of a request's wait for its turn (Pool.BeginInTurn): nothing of the
// request is stored. Owner is the busy owner, or the zero Owner where the busy lock is no owner's.
// Full tells that as many requests wait for the owner as may, and not that the request waited its
// time out.
type TurnRefusedError struct {
	Owner Owner
	Full  bool
	Limit TurnLimits
}

func (e *TurnRefusedError) Error() string {
	busy := "a lock that this write takes first"
	switch e.Owner.Kind {
	case OwnerIssue:
		busy = "issue " + e.Owner.Key
	case OwnerArtifact:
		busy = "document " + e.Owner.Key
	case OwnerProject:
		busy = "project " + e.Owner.Key
	}
	if e.Full {
		return fmt.Sprintf("%s is busy: %d writes wait for it already. Nothing of this write was saved; send it again", busy, e.Limit.Requests)
	}
	return fmt.Sprintf("%s is busy: this write waited %s for its turn. Nothing of it was saved; send it again", busy, e.Limit.Wait)
}

type turnRequest struct {
	turnClock
	ownWait   time.Duration
	mu        sync.Mutex
	number    uint64
	committed bool
}

type turnClock struct {
	mu     sync.Mutex
	waited time.Duration
}

func (c *turnClock) noteWait(waited time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waited += waited
}

func (c *turnClock) left(limit time.Duration) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return limit - c.waited
}

type (
	turnRequestKey struct{}
	turnWaitKey    struct{}
	turnClockKey   struct{}
)

// WithTurnClock makes the waits of all writes under ctx count together toward TurnLimits.Release. It is
// for a caller in this process that sends one write again in a new request. WithTurnRequest does it for
// the writes of a request whose context has no clock yet, and WithoutTurnRequest leaves the clock.
func WithTurnClock(ctx context.Context) context.Context {
	if _, runs := ctx.Value(turnClockKey{}).(*turnClock); runs {
		return ctx
	}
	return context.WithValue(ctx, turnClockKey{}, &turnClock{})
}

func turnClockOf(ctx context.Context) *turnClock {
	if clock, runs := ctx.Value(turnClockKey{}).(*turnClock); runs {
		return clock
	}
	return &turnClock{}
}

// WithTurnWait limits how long each request that starts under ctx (WithTurnRequest) waits for its
// turn, where TurnLimits.Wait sets no shorter limit. It is for a caller in this process that holds
// something while its request waits.
func WithTurnWait(ctx context.Context, limit time.Duration) context.Context {
	return context.WithValue(ctx, turnWaitKey{}, limit)
}

// WithTurnRequest marks ctx as one request's, whose waits for its turn can have a limit until a
// transaction that a Pool opened under ctx commits with a write in its record (Pool.BeginInTurn). A
// write under a context without the mark waits without a limit, and so does one under
// AsideFromRequest, whose commit is no part of the request's own change.
func WithTurnRequest(ctx context.Context) context.Context {
	ownWait, _ := ctx.Value(turnWaitKey{}).(time.Duration)
	return context.WithValue(WithTurnClock(ctx), turnRequestKey{}, &turnRequest{ownWait: ownWait})
}

// WithoutTurnRequest takes the mark of WithTurnRequest off ctx.
func WithoutTurnRequest(ctx context.Context) context.Context {
	return context.WithValue(ctx, turnRequestKey{}, (*turnRequest)(nil))
}

func turnRequestOf(ctx context.Context) *turnRequest {
	request, _ := ctx.Value(turnRequestKey{}).(*turnRequest)
	return request
}

func (r *turnRequest) limited() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.committed
}

func (r *turnRequest) writer() string {
	switch {
	case r == nil:
		return turnOfServer
	case r.limited():
		return turnOfRequest
	}
	return turnOfCommitted
}

func (r *turnRequest) keptNumber(next func() uint64) uint64 {
	if r == nil {
		return next()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.number == 0 {
		r.number = next()
	}
	return r.number
}

func (r *turnRequest) noteCommit() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.committed = true
	r.number = 0
}

func (r *turnRequest) waitWithin(limit time.Duration) time.Duration {
	if r == nil || r.ownWait == 0 || limit > 0 && limit < r.ownWait {
		return limit
	}
	return r.ownWait
}

// TurnLimits answers the limits of the writers that wait for their turn on p.
func (p *Pool) TurnLimits() TurnLimits {
	p.turns.mu.Lock()
	defer p.turns.mu.Unlock()
	return p.turns.limits
}

// BeginInTurn opens the transaction of a write once the write has its turn, and answers it holding
// each lock that opening asked for.
//
// opening is what the write does up to its last owner's lock. It reads what tells the owner, and
// takes locks through this package's functions (LockOwner, LockOwners, LockOwnerAndRead,
// LockOwnersAndRead, LockOwnersShared, LockAdvisory, LockAdvisories, LockAdvisoriesAndRead,
// LockRegistered, LockAdvisoriesLast, LockDependencyGraph, LockDependencyTrees, LockRows). On the
// transaction it gets, each of these tries and never waits. When a lock is busy,
// BeginInTurn rolls the transaction back, waits with no connection, and runs opening again in a new
// one. So opening does nothing outside its transaction, and returns the error of a lock as it got
// it, wrapped or not.
//
// Writers of one process go in the order in which they came, those of a request pool and of its
// system pool in one order. A writer waits for each earlier one that needs a lock of its own, and
// for each that is at work on one. Only when no writer of this process stands before it and another
// process has the lock does it wait in Postgres, as one of TurnLimits.Places writers. While these
// places are taken, it tries again after pauses that grow to 200 ms, and the writer that has waited
// longest gets a place as soon as one is free. When the busy lock is a row's, it tries again every 10
// to 30 ms. A step of the
// server (Pool.InBackground) that waits for one of its locks can go before a try that comes after a
// busy row. In Postgres it waits for issue trees, then documents, then issues, then projects, for the owners that the
// opening asks for in one call where the first kind of them stands, and for each other lock where the
// opening asks for it: before or after the owners of one kind. A lock that is Last (AdvisoryLock) it
// takes after all of these and only tries. When that lock is busy, it gives them back, waits in
// Postgres for that lock alone, keeps it, and then only tries the others.
//
// A write that has waited for TurnLimits.Release, over all that its clock counts (WithTurnClock), holds up no
// write of something free: from then on it keeps its place at its busy lock alone, in memory and in
// Postgres, and takes its other locks anew once that one is free. Where its busy lock is no owner's and
// it needs the lock alone, it tries from time to time and lets each write pass that shares the lock.
//
// A request (WithTurnRequest) that waits past a limit gets a TurnRefusedError. The turn ends with the
// transaction, or with the last HoldTurn after it. A step that repeats its write keeps its place
// between the two transactions (KeepPlaceForRepeat).
func (p *Pool) BeginInTurn(ctx context.Context, opening func(ctx context.Context, tx pgx.Tx) error) (pgx.Tx, error) {
	return p.beginInTurn(ctx, turnWriter{opening: opening})
}

// BeginInTurnAt is BeginInTurn for a write that names the isolation level of its transactions.
func (p *Pool) BeginInTurnAt(ctx context.Context, level pgx.TxIsoLevel, opening func(ctx context.Context, tx pgx.Tx) error) (pgx.Tx, error) {
	return p.beginInTurn(ctx, turnWriter{options: pgx.TxOptions{IsoLevel: level}, opening: opening})
}

func (p *Pool) beginInTurn(ctx context.Context, w turnWriter) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	watchInTurn(p)
	w.pool, w.queue, w.request, w.limits, w.repeat = p, p.turns, turnRequestOf(ctx), p.TurnLimits(), turnRepeatOf(ctx)
	w.limits.Wait, w.clock = w.request.waitWithin(w.limits.Wait), turnClockOf(ctx)
	w.onLine = accesslog.EditOf(ctx)
	w.onLine.AwaitTurn()()
	return w.begin(ctx)
}

// TransactionStart sets the bound of a write's transaction (Pool.BeginInTurnWithin). The write takes
// its locks and runs its opening under the context within, and release ends that context.
type TransactionStart func(ctx context.Context, tx pgx.Tx) (within context.Context, release func(), err error)

// BeginInTurnWithin is BeginInTurn for a write whose transaction has a bound. start runs in each
// transaction that the write opens, before the transaction's first lock, so the bound counts no wait
// in memory.
func (p *Pool) BeginInTurnWithin(ctx context.Context, start TransactionStart, opening func(ctx context.Context, tx pgx.Tx) error) (pgx.Tx, error) {
	return p.beginInTurn(ctx, turnWriter{start: start, opening: opening})
}

type turnWriter struct {
	pool      *Pool
	queue     *turnQueue
	limits    TurnLimits
	request   *turnRequest
	clock     *turnClock
	repeat    *turnRepeat
	load      *TurnLoad
	start     TransactionStart
	opening   func(ctx context.Context, tx pgx.Tx) error
	options   pgx.TxOptions
	step      *stepWait
	committed func()
	turn      *turn
	started   time.Time
	firstHeld time.Time
	onLine    accesslog.Edit
	asked     map[turnLock]time.Time
	keys      map[string]advisorystore.TakeKey
}

func (w *turnWriter) begin(ctx context.Context) (_ pgx.Tx, err error) {
	var kept uint64
	if place := w.repeat.placeIn(w.queue); place != nil {
		kept, w.committed = place.turn.number, place.committed
	} else if w.committed, err = beforeWrite(ctx); err != nil {
		return nil, err
	}
	w.started = time.Now()
	if w.step != nil {
		w.turn = w.joinStep(ctx)
	} else {
		w.turn = w.queue.join(w.request, kept, w.load)
	}
	granted := false
	defer func() {
		took := time.Since(w.started)
		if !granted {
			w.end(false)
		}
		if w.request != nil {
			w.request.noteWait(took)
		}
		if w.clock != nil {
			w.clock.noteWait(took)
		}
		w.queue.waited(w.turn, turnOutcome(granted, err), took)
	}()
	if err := w.loadFirst(ctx); err != nil {
		return nil, err
	}
	inLine, busy := false, turnLock{}
	for {
		tx, elsewhere, err := w.try(ctx, inLine, busy)
		if err == nil {
			granted = true
			w.repeat.leavePlace()
			return tx, nil
		}
		if !errors.Is(err, errTurnBusy) {
			return nil, err
		}
		busy = elsewhere
		if inLine, err = w.await(ctx, busy); err != nil {
			return nil, err
		}
	}
}

func (w *turnWriter) end(stored bool) {
	w.forgetLoad()
	if stored || !w.repeat.keep(w) {
		w.queue.end(w.turn)
	}
}

func turnOutcome(granted bool, err error) string {
	var refused *TurnRefusedError
	switch {
	case granted:
		return turnGranted
	case !errors.As(err, &refused):
		return turnFailed
	case refused.Full:
		return turnFull
	}
	return turnExpired
}

func (w *turnWriter) await(ctx context.Context, elsewhere turnLock) (inLine bool, err error) {
	if w.step != nil {
		return w.awaitStep(ctx, elsewhere)
	}
	defer w.onLine.AwaitTurn()()
	if lock, admitted := w.queue.admit(w.turn); !admitted {
		return false, &TurnRefusedError{Owner: lock.owner, Full: true, Limit: w.limits}
	}
	defer w.releaseInTime()()
	var expired <-chan time.Time
	if left, limited := w.left(); limited {
		if left <= 0 {
			return false, w.expired(elsewhere)
		}
		timer := time.NewTimer(left)
		defer timer.Stop()
		expired = timer.C
	}
	if err := w.queue.wait(ctx, w.turn, expired); err != nil {
		if errors.Is(err, errTurnExpired) {
			return false, w.expired(elsewhere)
		}
		return false, err
	}
	if elsewhere == (turnLock{}) {
		return false, nil
	}
	if !elsewhere.rows && w.queue.mayStand(w.turn) {
		return true, nil
	}
	pause := time.NewTimer(w.queue.pauseBeforeNextTry(w.turn, !elsewhere.rows))
	defer pause.Stop()
	for {
		select {
		case <-w.turn.wake:
			if !elsewhere.rows && w.queue.mayStand(w.turn) {
				return true, nil
			}
		case <-pause.C:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		case <-expired:
			return false, w.expired(elsewhere)
		}
	}
}

func (w *turnWriter) left() (time.Duration, bool) {
	if w.limits.Wait == 0 || !w.request.limited() {
		return 0, false
	}
	return w.request.left(w.limits.Wait) - time.Since(w.started), true
}

func (w *turnWriter) releaseLeft() (time.Duration, bool) {
	if w.step != nil || w.limits.Release == 0 {
		return 0, false
	}
	return w.clock.left(w.limits.Release) - time.Since(w.started), true
}

func (w *turnWriter) releaseInTime() (stop func()) {
	left, ends := w.releaseLeft()
	if !ends {
		return func() {}
	}
	release := func() {
		w.queue.age(w.turn)
		w.repeat.leavePlace()
	}
	if left <= 0 {
		release()
		return func() {}
	}
	timer := time.AfterFunc(left, release)
	return func() { timer.Stop() }
}

func (w *turnWriter) lineLeft(locks int) (time.Duration, bool) {
	if w.step != nil {
		return w.partialLeft(locks)
	}
	left, limited := w.left()
	if release, ends := w.releaseLeft(); ends && (!limited || release < left) && (w.queue.hasToRelease(w.turn) || w.repeat.placeIn(w.queue) != nil) {
		return release, true
	}
	return left, limited
}

func (w *turnWriter) noteHeld() {
	if !w.firstHeld.IsZero() {
		return
	}
	w.firstHeld = time.Now()
	if w.step != nil && w.stepHold() > 0 {
		w.step.limit.start(workTime(w.stepHold()))
	}
}

func (w *turnWriter) expired(elsewhere turnLock) error {
	if w.step != nil {
		return errTurnBusy
	}
	busy := w.queue.busiest(w.turn)
	if busy == (turnLock{}) {
		busy = elsewhere
	}
	return &TurnRefusedError{Owner: busy.owner, Limit: w.limits}
}

func (w *turnWriter) try(ctx context.Context, inLine bool, busy turnLock) (_ pgx.Tx, elsewhere turnLock, err error) {
	var tx *turnTx
	w.firstHeld = time.Time{}
	granted := false
	defer func() {
		if granted {
			return
		}
		if w.step != nil && !w.step.limit.stop() && err != nil {
			err = fmt.Errorf("%w: %s", errHoldEnded, err.Error())
		}
		if tx != nil {
			_ = tx.Rollback(ctx)
		}
		if gave := w.queue.giveBack(w.turn); gave && w.hasOneOwner() {
			w.step.tries = time.Now()
		}
	}()
	if !w.queue.mayTry(w.turn, inLine) {
		return nil, turnLock{}, errTurnBusy
	}
	answered := w.onLine.AwaitLock()
	defer func() {
		if !errors.Is(err, errTurnBusy) || inLine {
			answered(granted)
		}
	}()
	stopRelease := w.releaseInTime()
	opened, err := w.pool.conn.BeginTx(withWriteChecked(ctx, w.committed), BeginOptions{TxOptions: w.options})
	stopRelease()
	if err != nil {
		return nil, turnLock{}, err
	}
	tx = &turnTx{Tx: opened, writer: w, opening: true}
	watchOpening(opened, true)
	if !w.queue.claimKnown(w.turn, inLine) {
		return nil, turnLock{}, errTurnBusy
	}
	known := w.queue.knownInOrder(w.turn)
	if w.load != nil && len(known) == 1 && !inLine {
		known = nil
	}
	within := ctx
	if w.start != nil {
		bounded, release, err := w.start(ctx, tx.Tx)
		if err != nil {
			return nil, turnLock{}, err
		}
		defer release()
		within = bounded
	}
	if err := w.takeKnown(within, tx, known, inLine, busy); err != nil {
		return nil, tx.elsewhere, err
	}
	err = w.opening(within, tx)
	if tx.busy {
		return nil, tx.elsewhere, errTurnBusy
	}
	if err != nil {
		return nil, turnLock{}, err
	}
	if tx.rolledBack {
		return nil, turnLock{}, errors.New("store: the opening of a write rolled its transaction back and returned no error")
	}
	tx.opening = false
	watchOpening(opened, false)
	w.queue.grant(w.turn)
	granted = true
	return tx, turnLock{}, nil
}

func (w *turnWriter) takeKnown(ctx context.Context, tx *turnTx, known []turnWant, inLine bool, busy turnLock) error {
	if inLine && busy.advisory.Last {
		at := slices.IndexFunc(known, func(want turnWant) bool { return want.lock == busy })
		if err := w.standAt(ctx, tx, known[at:at+1]); err != nil {
			return err
		}
		known, inLine = slices.Concat(known[:at], known[at+1:]), false
	}
	for start := 0; start < len(known); {
		end := start + 1
		for end < len(known) && known[end].inOneCallWith(known[start]) {
			end++
		}
		if !inLine || known[start].lock.advisory.Last {
			if err := tx.tryKnown(ctx, tx.Tx, known[start:end]); err != nil {
				return err
			}
		} else if err := w.standAt(ctx, tx, known[start:end]); err != nil {
			return err
		}
		start = end
	}
	w.queue.noteGotAllLocks(w.turn)
	return nil
}

func (w *turnWriter) standAt(ctx context.Context, tx *turnTx, wants []turnWant) error {
	w.queue.noteStandsAt(w.turn, wants)
	busy, err := w.standFor(ctx, tx.Tx, wants)
	if err == nil {
		return nil
	}
	if tx.elsewhere = busy; busy != (turnLock{}) {
		w.queue.noteFound(w.turn, busy)
	} else if w.step != nil {
		w.queue.noteFound(w.turn)
	}
	return err
}

// lineClientCheckBefore keeps the client_connection_check_interval in force before the line
// statement, transaction-local, for restoreLineClientCheck.
const lineClientCheckBefore = "dispatch.client_connection_check_interval_before"

// The line statement of standFor runs with a client_connection_check_interval of 1s where none is
// in force: saveLineClientCheck keeps the interval in force, setLineClientCheck sets 1s where that
// is 0 and leaves a shorter or longer one of the session as it is, and restoreLineClientCheck sets
// the kept one again for the statements after the line. A request that ends while its line
// statement waits has pgx close the connection, and pgx sends one cancel as it closes (pgconn's
// asyncClose). PostgreSQL drops a cancel that reaches the backend between two statements of the
// pipeline, and one that is lost on the way does not reach it at all. Without the check, the
// backend then takes the locks of the line before the busy one, waits for that one with its client
// gone, and holds up every write of the locks it took until the busy one is free. With it, the
// backend sees within a second of the close that its client is gone and ends, which gives back its
// locks. Postgres arms the check as a statement starts, from the setting then, so the set is a
// statement of its own before the line. The three are set_config(…, true), so none outlasts the
// transaction, which a failed line rolls back (try).
const (
	saveLineClientCheck = `select pg_catalog.set_config('` + lineClientCheckBefore + `', ` +
		`pg_catalog.current_setting('client_connection_check_interval'), true)`
	setLineClientCheck = `select pg_catalog.set_config('client_connection_check_interval', ` +
		`case when pg_catalog.current_setting('` + lineClientCheckBefore + `') OPERATOR(pg_catalog.=) '0' ` +
		`then '1s' else pg_catalog.current_setting('` + lineClientCheckBefore + `') end, true)`
	restoreLineClientCheck = `select pg_catalog.set_config('client_connection_check_interval', ` +
		`pg_catalog.current_setting('` + lineClientCheckBefore + `'), true)`
)

func (w *turnWriter) standFor(ctx context.Context, tx pgx.Tx, wants []turnWant) (busy turnLock, err error) {
	left, limited := w.lineLeft(len(wants))
	if limited && left <= 0 {
		return turnLock{}, errTurnBusy
	}
	if wants[0].lock.keyed() {
		return w.standForKeys(ctx, tx, wants, left, limited)
	}
	statement, args := turnStatement([]turnLock{wants[0].lock}, wants[0].mode)
	if len(wants) > 1 {
		statement, args = lineStatement(wants)
	}
	batch := &LockBatch{}
	batch.Queue(saveLineClientCheck)
	batch.Queue(setLineClientCheck)
	var line *pgx.QueuedQuery
	if limited {
		restore := QueueStatementTimeout(&batch.batch, left)
		line = batch.Queue(statement, args...)
		restore()
	} else {
		line = QueueLockWait(batch, "", statement, args...)
	}
	batch.Queue(restoreLineClientCheck)
	var names []string
	if len(wants) > 1 {
		line.Query(func(rows pgx.Rows) error {
			for rows.Next() {
				var name string
				if err := rows.Scan(&name); err != nil {
					return err
				}
				names = append(names, name)
			}
			return rows.Err()
		})
	}
	err = SendBatch(ctx, tx, batch)
	canceled := ReadSQLState(err).Is(pgerrcode.QueryCanceled)
	switch {
	case err == nil:
		w.noteHeld()
		return turnLock{}, nil
	case canceled && ctx.Err() != nil:
		return turnLock{}, fmt.Errorf("wait in line for %s: %w: %w", wants[0].lock.name(), ctx.Err(), err)
	case !canceled:
		return turnLock{}, fmt.Errorf("wait in line for %s: %w", wants[0].lock.name(), err)
	case len(wants) == 1:
		return wants[0].lock, errTurnBusy
	}
	return stoodAt(wants, names), errTurnBusy
}

func (w *turnWriter) standForKeys(ctx context.Context, tx pgx.Tx, wants []turnWant, left time.Duration, limited bool) (turnLock, error) {
	locks := make([]turnLock, len(wants))
	for i, want := range wants {
		locks[i] = want.lock
	}
	keys, of := w.keysOf(locks)
	modes := make([]advisorystore.Mode, len(keys))
	for i, want := range wants {
		if modes[of[i]] == 0 || want.mode != turnShared {
			modes[of[i]] = want.mode.registry()
		}
	}
	batch := &LockBatch{}
	batch.Queue(saveLineClientCheck)
	batch.Queue(setLineClientCheck)
	var restore func()
	if limited {
		restore = QueueStatementTimeout(&batch.batch, left)
	} else {
		restore = queueLiftDefaultStatementTimeout(&batch.batch)
	}
	answer := batch.QueueKeys(advisorystore.WaitKeys(keys, modes))
	restore()
	batch.Queue(restoreLineClientCheck)
	err := SendBatch(ctx, tx, batch)
	canceled := ReadSQLState(err).Is(pgerrcode.QueryCanceled)
	name := wants[0].lock.name()
	switch {
	case err == nil:
		w.noteHeld()
		return turnLock{}, nil
	case errors.Is(answer.Err(), advisorystore.ErrNotRead):
		return turnLock{}, fmt.Errorf("wait in line for %s: %w: %w", name, advisorystore.ErrNotRead, err)
	case canceled && ctx.Err() != nil:
		return turnLock{}, fmt.Errorf("wait in line for %s: %w: %w", name, ctx.Err(), err)
	case !canceled:
		return turnLock{}, fmt.Errorf("wait in line for %s: %w", name, err)
	}
	return busyKeyAt(wants, of, answer.Listed(), answer.Granted()), errTurnBusy
}

func busyKeyAt(wants []turnWant, of, listed, granted []int) turnLock {
	if len(listed) > len(granted) {
		return wants[slices.Index(of, listed[len(granted)])].lock
	}
	return wants[0].lock
}

func (w *turnWriter) keysOf(locks []turnLock) (keys []advisorystore.TakeKey, of []int) {
	if locks[0].ofOwner() {
		return ownerLockKeys(locks)
	}
	of = make([]int, len(locks))
	index := make(map[string]int, len(locks))
	for i, lock := range locks {
		j, seen := index[lock.key]
		if !seen {
			j = len(keys)
			index[lock.key] = j
			keys = append(keys, w.keys[lock.key])
		}
		of[i] = j
	}
	return keys, of
}

func (w *turnWriter) keyLocks(keys []advisorystore.TakeKey) []turnLock {
	if w.keys == nil {
		w.keys = make(map[string]advisorystore.TakeKey, len(keys))
	}
	locks := make([]turnLock, len(keys))
	for i, key := range keys {
		w.keys[key.Text] = key
		locks[i] = turnLock{row: key.Row(), key: key.Text}
	}
	return locks
}

func ownerLockKeys(locks []turnLock) (keys []advisorystore.TakeKey, of []int) {
	owners := make([]string, 0, len(locks))
	of = make([]int, len(locks))
	index := make(map[Owner]int, len(locks))
	for i, lock := range locks {
		j, seen := index[lock.owner]
		if !seen {
			j = len(owners)
			index[lock.owner] = j
			owners = append(owners, lock.owner.LockKey())
		}
		of[i] = j
	}
	return advisorystore.OwnerLocks(advisorystore.Exclusive, owners).Keys(), of
}

func (m turnMode) registry() advisorystore.Mode {
	if m == turnShared {
		return advisorystore.Shared
	}
	return advisorystore.Exclusive
}

func (m turnMode) each(n int) []advisorystore.Mode {
	modes := make([]advisorystore.Mode, n)
	for i := range modes {
		modes[i] = m.registry()
	}
	return modes
}

func stoodAt(wants []turnWant, inOrderThenGot []string) turnLock {
	got := len(inOrderThenGot) - len(wants)
	if got < 0 || got >= len(wants) {
		return turnLock{}
	}
	return wants[slices.IndexFunc(wants, func(want turnWant) bool { return want.lock.tryAnswer() == inOrderThenGot[got] })].lock
}

func byMode(wants []turnWant) (alone, shared []turnLock) {
	for _, want := range wants {
		if want.mode == turnShared {
			shared = append(shared, want.lock)
		} else {
			alone = append(alone, want.lock)
		}
	}
	return alone, shared
}

//carry:part turn_locks.go

func (t *turnTx) tryAndRead(ctx context.Context, q pgx.Tx, locks []turnLock, mode turnMode, read *guardedRead) error {
	if !locks[0].keyed() {
		return t.tryAdvisoriesAndRead(ctx, q, locks, mode, read)
	}
	keys, of := t.writer.keysOf(locks)
	batch := &LockBatch{}
	answer := batch.QueueKeys(advisorystore.TryKeys(mode.registry(), keys...))
	var readErr error
	if read != nil {
		batch.Queue(read.sql, read.args...).Query(func(rows pgx.Rows) error {
			if answer.Err() != nil || len(answer.Granted()) < len(keys) {
				return nil
			}
			readErr = (batchRow{rows: rows}).Scan(read.dest...)
			if readErr == pgx.ErrNoRows {
				return nil
			}
			return readErr
		})
	}
	var inLine []int64
	if mode == turnShared && len(keys) > 1 {
		statement, args := keysInLine(locks, keys, of)
		batch.Queue(statement, args...).QueryRow(func(row pgx.Row) error { return row.Scan(&inLine) })
	}
	err := SendBatch(ctx, q, batch)
	if answerErr := answer.Err(); answerErr != nil {
		if err != nil && !errors.Is(err, answerErr) {
			answerErr = fmt.Errorf("%w: %w", answerErr, err)
		}
		return fmt.Errorf("try %s: %w", locks[0].name(), answerErr)
	}
	granted := make([]bool, len(keys))
	for _, i := range answer.Granted() {
		granted[i] = true
	}
	var missing []int
	for i := range locks {
		if !granted[of[i]] {
			missing = append(missing, i)
		}
	}
	if len(missing) > 0 {
		if inLine != nil {
			place := make([]int, len(keys))
			for p, n := range inLine {
				place[n-1] = p
			}
			slices.SortStableFunc(missing, func(a, b int) int { return cmp.Compare(place[of[a]], place[of[b]]) })
		}
		busy := make([]turnLock, len(missing))
		for i, at := range missing {
			busy[i] = locks[at]
		}
		t.busy, t.elsewhere = true, busy[0]
		t.writer.queue.noteFound(t.writer.turn, busy...)
		return errTurnBusy
	}
	t.writer.noteHeld()
	if err != nil {
		return err
	}
	return readErr
}

// keysInLine orders keys as a wait over them takes them, by their numbers, so that a shared try
// names first the busy key at which the writer's wait stands.
func keysInLine(locks []turnLock, keys []advisorystore.TakeKey, of []int) (string, []any) {
	inputs := make([]string, len(keys))
	if locks[0].ofOwner() {
		for i, lock := range locks {
			inputs[of[i]] = lock.owner.LockKey()
		}
		return ownersInLine, []any{inputs}
	}
	for i, key := range keys {
		inputs[i] = key.Args[0].(string)
	}
	return `select pg_catalog.array_agg(listed.n order by ` + strings.ReplaceAll(keys[0].SQL, "$1", "listed.input") +
		`) from pg_catalog.unnest($1::pg_catalog.text[]) with ordinality as listed(input, n)`, []any{inputs}
}

const ownersInLine = `select pg_catalog.array_agg(listed.n order by pg_catalog.hashtext(listed.lock_key)) from pg_catalog.unnest($1::pg_catalog.text[]) with ordinality as listed(lock_key, n)`

type turnTx struct {
	pgx.Tx
	writer     *turnWriter
	opening    bool
	busy       bool
	rolledBack bool
	elsewhere  turnLock
	reached    int
	limit      *holdLimit
	over       bool
	endedAt    time.Time
}

type turnSavepoint struct {
	pgx.Tx
	root *turnTx
}

func (t *turnTx) Unwrapped() pgx.Tx { return t.Tx }

func (s *turnSavepoint) Unwrapped() pgx.Tx { return s.Tx }

func (s *turnSavepoint) RollbackAndRelease(ctx context.Context) error {
	return RollbackAndRelease(ctx, s.Tx)
}

func (t *turnTx) Begin(ctx context.Context) (pgx.Tx, error) {
	return beginTurnSavepoint(ctx, t.Tx, t)
}

func (s *turnSavepoint) Begin(ctx context.Context) (pgx.Tx, error) {
	return beginTurnSavepoint(ctx, s.Tx, s.root)
}

func beginTurnSavepoint(ctx context.Context, tx pgx.Tx, root *turnTx) (pgx.Tx, error) {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &turnSavepoint{Tx: savepoint, root: root}, nil
}

func (t *turnTx) Commit(ctx context.Context) error {
	stored := true
	defer func() { t.leave(stored) }()
	if !t.limit.stop() {
		stored = false
		_ = t.Tx.Rollback(context.WithoutCancel(ctx))
		return &CommitNotSentError{Err: errHoldEnded}
	}
	err := t.Tx.Commit(ctx)
	stored = !CommitStoredNothing(err)
	return err
}

func (t *turnTx) Rollback(ctx context.Context) error {
	t.rolledBack = true
	if !t.opening {
		defer t.leave(false)
	}
	return t.Tx.Rollback(ctx)
}

func (t *turnTx) leave(stored bool) {
	if t.over {
		return
	}
	t.over, t.endedAt = true, time.Now()
	t.writer.onLine.ReleaseLock()
	t.writer.end(stored)
}

func turnOf(tx any) *turnTx {
	for {
		switch held := tx.(type) {
		case *turnTx:
			return held
		case *turnSavepoint:
			return held.root
		case WrappedTx:
			tx = held.Unwrapped()
		default:
			return nil
		}
	}
}

func openingTurn(tx any) *turnTx {
	if turn := turnOf(tx); turn != nil && turn.opening {
		return turn
	}
	return nil
}

// HoldTurn keeps the turn of tx's write (Pool.BeginInTurn) after its transaction has ended, until
// the caller calls release. A write that publishes to an open document after its commit holds its
// turn until then. A transaction with no turn has nothing to hold.
func HoldTurn(tx pgx.Tx) (release func()) {
	turn := turnOf(tx)
	if turn == nil {
		return func() {}
	}
	turn.writer.queue.hold(turn.writer.turn)
	return sync.OnceFunc(func() { turn.writer.queue.release(turn.writer.turn) })
}

func (t *turnTx) take(ctx context.Context, q pgx.Tx, locks []turnLock, mode turnMode, listed bool, read *guardedRead) error {
	if t.busy {
		return errTurnBusy
	}
	if !t.writer.queue.claim(t.writer.turn, locks, mode, listed, t.reached) {
		t.busy = true
		return errTurnBusy
	}
	for _, lock := range locks {
		if !lock.advisory.Last {
			t.reached = max(t.reached, lock.rank())
		}
	}
	return t.tryAndRead(ctx, q, locks, mode, read)
}

func (t *turnTx) tryKnown(ctx context.Context, tx pgx.Tx, wants []turnWant) error {
	alone, shared := byMode(wants)
	if len(alone) > 0 {
		if err := t.tryAndRead(ctx, tx, alone, turnExclusive, nil); err != nil {
			return err
		}
	}
	if len(shared) > 0 {
		return t.tryAndRead(ctx, tx, shared, turnShared, nil)
	}
	return nil
}

func (t *turnTx) tryAdvisoriesAndRead(ctx context.Context, q pgx.Tx, locks []turnLock, mode turnMode, read *guardedRead) error {
	statement, args := turnTryStatement(locks, mode)
	batch := &pgx.Batch{}
	batch.Queue(statement, args...)
	if read != nil {
		batch.Queue(read.sql, read.args...)
	}
	results := q.SendBatch(ctx, batch)
	rows, err := results.Query()
	var answered []string
	if err == nil {
		answered, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		_ = results.Close()
		return fmt.Errorf("try %s: %w", locks[0].name(), err)
	}
	if busy := foundBusy(locks, mode, answered); len(busy) > 0 {
		t.busy, t.elsewhere = true, busy[0]
		t.writer.queue.noteFound(t.writer.turn, busy...)
		_ = results.Close()
		return errTurnBusy
	}
	t.writer.noteHeld()
	if read != nil {
		return read.scan(results)
	}
	return results.Close()
}
