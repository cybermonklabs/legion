package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// AdvisoryLock is a transaction's advisory lock on something that is no owner, which a write takes
// before its owner's lock (LockAdvisory). Key is the SQL of the lock's key, in which $1 is Arg and $2
// is Second. A key that LockAdvisories takes several of is a bigint. With a Space the lock is one of
// two numbers, Space and Key, and Key is an int4. OnlyTried marks a lock that the write takes after
// its last owner's lock, and that no writer of BeginInTurn waits for in Postgres.
type AdvisoryLock struct {
	Space     int32
	Key       string
	Arg       string
	Second    string
	OnlyTried bool
}

func (l AdvisoryLock) args() []any {
	args := []any{l.Arg, l.Second}
	for count := len(args); count > 0; count-- {
		if strings.Contains(l.Key, fmt.Sprintf("$%d", count)) {
			return args[:count]
		}
	}
	return nil
}

type turnLock struct {
	owner    Owner
	advisory AdvisoryLock
	rows     bool
	load     string
}

var turnRanks = map[OwnerKind]int{OwnerArtifact: 4, OwnerIssue: 6, OwnerProject: 8}

const (
	turnRankTree      = 2
	turnRankOnlyTried = 10
)

func (l turnLock) ofTree() bool { return l.advisory.Space == advisorystore.DependencyTreeLockNamespace }

func (l turnLock) rank() int {
	switch {
	case l.advisory.OnlyTried:
		return turnRankOnlyTried
	case l.ofTree():
		return turnRankTree
	}
	return turnRanks[l.owner.Kind]
}

func (l turnLock) ofOwner() bool { return l.owner != (Owner{}) && l.load == "" }

func (l turnLock) name() string {
	switch {
	case l.ofOwner():
		return l.owner.LockKey()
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
// request is stored. Owner is the busy owner, or the zero Owner where the busy lock is no owner's or
// the reader of the error may not know the owner. Full tells that Waiting requests wait for the owner
// already. Otherwise the request waited for Waited, as long as its caller lets it (WithTurnWait).
type TurnRefusedError struct {
	Owner   Owner
	Full    bool
	Waiting int
	Waited  time.Duration
}

func (e *TurnRefusedError) Error() string {
	busy := "an item of this write"
	switch e.Owner.Kind {
	case OwnerIssue:
		busy = "issue " + e.Owner.Key
	case OwnerArtifact:
		busy = "document " + e.Owner.Key
	case OwnerProject:
		busy = "project " + e.Owner.Key
	}
	if e.Full {
		return fmt.Sprintf("%s is busy: %d writes wait for it already. Nothing of this write was saved; send it again", busy, e.Waiting)
	}
	return fmt.Sprintf("%s is busy: this write waited %s for its turn. Nothing of it was saved; send it again", busy, e.Waited)
}

type turnRequest struct {
	ownWait   time.Duration
	call      *turnCall
	mu        sync.Mutex
	number    atomic.Uint64
	waited    time.Duration
	committed bool
}

type (
	turnRequestKey struct{}
	turnWaitKey    struct{}
	turnCallKey    struct{}
)

type turnCall struct {
	mu     sync.Mutex
	number atomic.Uint64
	waited time.Duration
	place  *turn
	queue  *turnQueue
	ended  bool
}

// WithTurnCall marks ctx as one write that its caller tries again when a request under ctx
// (WithTurnRequest) has waited for as long as the caller lets it (WithTurnWait). Between two tries
// the write keeps its place at the owner that was busy, with no connection, so no later write of
// that owner goes before it. Where the busy lock is no owner's, the write holds up nobody until its
// next try. The requests count as one for TurnLimits.Release. The caller calls end when it tries no
// more.
func WithTurnCall(ctx context.Context) (_ context.Context, end func()) {
	call := &turnCall{}
	return context.WithValue(ctx, turnCallKey{}, call), call.end
}

// KeepsTurnPlace tells whether the write of ctx (WithTurnCall) has a place that it keeps for its next
// try: its last one ended with the time that its caller gave it, and not at a full queue.
func KeepsTurnPlace(ctx context.Context) bool {
	return turnCallOf(ctx).keepsPlace()
}

func turnCallOf(ctx context.Context) *turnCall {
	call, _ := ctx.Value(turnCallKey{}).(*turnCall)
	return call
}

func (c *turnCall) keepsPlace() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.place != nil
}

func (c *turnCall) keptNumber(next func() uint64) uint64 { return keptNumberOf(&c.number, next) }

// YieldTurnPlace lets each other write go before the write of ctx (WithTurnCall), until a try of it
// finds a lock busy again. A caller that waits for something else between its tries calls it.
func YieldTurnPlace(ctx context.Context) {
	call := turnCallOf(ctx)
	if call == nil {
		return
	}
	call.mu.Lock()
	defer call.mu.Unlock()
	if call.place != nil {
		call.queue.standAside(call.place, turnLock{})
	}
}

func (c *turnCall) end() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ended = true
	if place := c.take(); place != nil {
		c.queue.end(place)
	}
}

func (c *turnCall) take() *turn {
	place := c.place
	c.place = nil
	return place
}

func (r *turnRequest) takePlace() *turn {
	if r == nil || r.call == nil {
		return nil
	}
	r.call.mu.Lock()
	defer r.call.mu.Unlock()
	return r.call.take()
}

func (w *turnWriter) keepPlace() bool {
	if w.request == nil || w.request.call == nil {
		return false
	}
	call := w.request.call
	call.mu.Lock()
	defer call.mu.Unlock()
	if call.ended || call.place != nil {
		return false
	}
	w.queue.standAside(w.turn, w.turn.last)
	call.queue, call.place = w.queue, w.turn
	return true
}

// WithTurnWait limits how long each request that starts under ctx (WithTurnRequest) waits for its
// turn, over each of its transactions. It is for a caller in this process that holds something while
// its request waits. No other write is refused for its time.
func WithTurnWait(ctx context.Context, limit time.Duration) context.Context {
	return context.WithValue(ctx, turnWaitKey{}, limit)
}

// WithTurnRequest marks ctx as one request's, whose waits for its turn count together
// (TurnLimits.Release). Until the first commit of a transaction that a Pool opened under ctx
// (Pool.BeginInTurn), it is refused where TurnLimits.Requests others wait for an owner. A write
// under a context without the mark is refused for no number of others. A commit under
// WithoutBeforeCommit is no part of the request's own change.
func WithTurnRequest(ctx context.Context) context.Context {
	ownWait, _ := ctx.Value(turnWaitKey{}).(time.Duration)
	return context.WithValue(ctx, turnRequestKey{}, &turnRequest{ownWait: ownWait, call: turnCallOf(ctx)})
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
	switch {
	case r == nil:
		return next()
	case r.call != nil:
		return r.call.keptNumber(next)
	}
	return keptNumberOf(&r.number, next)
}

func keptNumberOf(kept *atomic.Uint64, next func() uint64) uint64 {
	if number := kept.Load(); number != 0 {
		return number
	}
	number := next()
	if kept.CompareAndSwap(0, number) {
		return number
	}
	return cmp.Or(kept.Load(), number)
}

func (r *turnRequest) noteCommit() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.committed = true
	r.number.Store(0)
}

func (r *turnRequest) noteWait(waited time.Duration) {
	r.mu.Lock()
	r.waited += waited
	r.mu.Unlock()
	if r.call != nil {
		r.call.mu.Lock()
		defer r.call.mu.Unlock()
		r.call.waited += waited
	}
}

func (r *turnRequest) ownWaitLeft() (time.Duration, bool) {
	if r == nil || r.ownWait == 0 {
		return 0, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ownWait - r.waited, true
}

func (r *turnRequest) waitedInAll() time.Duration {
	switch {
	case r == nil:
		return 0
	case r.call != nil:
		r.call.mu.Lock()
		defer r.call.mu.Unlock()
		return r.call.waited
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.waited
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
// LockOwnersAndRead, LockOwnersShared, LockAdvisory, LockAdvisories, LockAdvisoriesShared,
// LockRows). On the transaction it gets, each of these tries and never waits. When a lock is busy,
// BeginInTurn rolls the transaction back, waits with no connection, and runs opening again in a new
// one. So opening does nothing outside its transaction, and returns the error of a lock as it got
// it, wrapped or not.
//
// Writers of one process go in the order in which they came, those of a request pool and of its
// system pool in one order. A writer waits for each earlier one that needs a lock of its own, and
// for each that is at work on one. Only when no writer of this process stands before it and another
// process has the lock does it wait in Postgres, as one of TurnLimits.Places writers. While these
// places are taken, or the busy lock is a row's, it tries again from time to time. In Postgres it
// waits for documents, then issues, then projects, for the owners that the opening asks for in one
// call where the first kind of them stands, and for each other lock where the opening asks for it:
// before or after the owners of one kind. A lock that is OnlyTried (AdvisoryLock) it takes after all
// of these, and when that lock is busy it gives them back and tries again some milliseconds later.
//
// A write that has waited for TurnLimits.Release holds up no write of something free: from then on it
// keeps its place at the busy lock alone, in memory and in Postgres, and takes all its locks anew
// when that one is free. Where the busy lock is no owner's, it lets each write pass that shares the
// lock.
//
// A request (WithTurnRequest) that finds TurnLimits.Requests others waiting for an owner gets a
// TurnRefusedError, and so does one that has waited for as long as its caller lets it (WithTurnWait).
// The turn ends with the transaction, or with the last HoldTurn after it.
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
	w.pool, w.queue, w.request, w.limits = p, p.turns, turnRequestOf(ctx), p.TurnLimits()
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
	load      *TurnLoad
	start     TransactionStart
	opening   func(ctx context.Context, tx pgx.Tx) error
	options   pgx.TxOptions
	step      *stepWait
	turn      *turn
	started   time.Time
	firstHeld time.Time
	asked     map[turnLock]time.Time
	aging     *time.Timer
}

func (w *turnWriter) begin(ctx context.Context) (_ pgx.Tx, err error) {
	w.started = time.Now()
	if w.step != nil {
		w.turn = w.joinStep(ctx, turnCallOf(ctx))
	} else if w.turn = w.request.takePlace(); w.turn == nil {
		w.turn = w.queue.join(w.request, w.load)
	} else {
		w.queue.resume(w.turn, w.request, w.load)
	}
	w.startAging()
	defer w.stopAging()
	granted := false
	defer func() {
		took := time.Since(w.started)
		if !granted && (turnOutcome(granted, err) != turnExpired || !w.keepPlace()) {
			w.queue.end(w.turn)
		}
		if w.request != nil {
			w.request.noteWait(took)
		}
		w.queue.waited(w.turn, turnOutcome(granted, err), took)
	}()
	if err := w.loadFirst(ctx); err != nil {
		return nil, err
	}
	inLine := false
	for {
		tx, elsewhere, err := w.try(ctx, inLine)
		if err == nil {
			granted = true
			return tx, nil
		}
		if !errors.Is(err, errTurnBusy) {
			return nil, err
		}
		if inLine, err = w.await(ctx, elsewhere); err != nil {
			return nil, err
		}
	}
}

func (w *turnWriter) startAging() {
	if left, ends := w.releaseLeft(); ends {
		w.aging = time.AfterFunc(left, func() { w.queue.age(w.turn) })
	}
}

func (w *turnWriter) stopAging() {
	if w.aging != nil {
		w.aging.Stop()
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
	if lock, admitted := w.queue.admit(w.turn); !admitted {
		return false, &TurnRefusedError{Owner: lock.owner, Full: true, Waiting: w.limits.Requests}
	}
	var expired <-chan time.Time
	if left, ends := w.ownWaitLeft(); ends {
		if left <= 0 {
			return false, w.expired()
		}
		timer := time.NewTimer(left)
		defer timer.Stop()
		expired = timer.C
	}
	if err := w.queue.wait(ctx, w.turn, expired); err != nil {
		if errors.Is(err, errTurnExpired) {
			return false, w.expired()
		}
		return false, err
	}
	if elsewhere == (turnLock{}) {
		return false, nil
	}
	if w.queue.mayStand(w.turn, elsewhere) {
		return true, nil
	}
	pause := time.NewTimer(10*time.Millisecond + rand.N(20*time.Millisecond))
	defer pause.Stop()
	select {
	case <-pause.C:
		return false, nil
	case <-ctx.Done():
		return false, ctx.Err()
	case <-expired:
		return false, w.expired()
	}
}

func (w *turnWriter) ownWaitLeft() (time.Duration, bool) {
	left, ends := w.request.ownWaitLeft()
	return left - time.Since(w.started), ends
}

func (w *turnWriter) releaseLeft() (time.Duration, bool) {
	if w.step != nil || w.limits.Release == 0 || w.queue.hasAged(w.turn) {
		return 0, false
	}
	return w.limits.Release - w.request.waitedInAll() - time.Since(w.started), true
}

func (w *turnWriter) lineLeft(locks int) (time.Duration, bool) {
	if w.step != nil {
		return w.partialLeft(locks)
	}
	if !w.firstHeld.IsZero() && w.queue.hasAged(w.turn) {
		return 0, true
	}
	left, ends := w.ownWaitLeft()
	if release, releases := w.releaseLeft(); releases && (!ends || release < left) {
		return release, true
	}
	return left, ends
}

func (w *turnWriter) noteHeld() {
	if w.firstHeld.IsZero() {
		w.firstHeld = time.Now()
	}
}

func (w *turnWriter) expired() error {
	return &TurnRefusedError{Owner: w.queue.lastBusy(w.turn).owner, Waited: w.request.ownWait}
}

func (w *turnWriter) leaveLine() error {
	if w.step != nil {
		return errTurnBusy
	}
	if left, ends := w.releaseLeft(); ends && left <= 0 {
		w.queue.age(w.turn)
	}
	return errTurnBusy
}

func (w *turnWriter) try(ctx context.Context, inLine bool) (_ pgx.Tx, elsewhere turnLock, err error) {
	if !inLine {
		if err := w.admit(ctx, false); err != nil {
			return nil, turnLock{}, err
		}
	}
	var tx *turnTx
	w.firstHeld = time.Time{}
	granted, claimed := false, false
	defer func() {
		if granted {
			return
		}
		if tx != nil {
			_ = tx.Rollback(ctx)
		}
		w.queue.giveBack(w.turn)
		if w.step != nil && claimed {
			w.queue.yield(w.turn)
		}
	}()
	if !w.queue.mayClaim(w.turn, inLine) {
		return nil, turnLock{}, errTurnBusy
	}
	opened, err := w.connect(ctx)
	if err != nil {
		return nil, turnLock{}, err
	}
	tx = &turnTx{Tx: opened, writer: w, opening: true}
	watchOpening(opened, true)
	within := ctx
	if w.start != nil {
		bounded, release, err := w.start(ctx, tx.Tx)
		if err != nil {
			return nil, turnLock{}, err
		}
		defer release()
		within = bounded
	}
	if claimed = w.queue.claimKnown(w.turn, inLine); !claimed {
		return nil, turnLock{}, errTurnBusy
	}
	known := w.queue.claimedInOrder(w.turn)
	if w.load != nil && len(known) == 1 && !inLine {
		known = nil
	}
	if err := w.takeKnown(within, tx, known, inLine); err != nil {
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

func (w *turnWriter) connect(ctx context.Context) (pgx.Tx, error) {
	left, ends := w.ownWaitLeft()
	if !ends {
		return w.pool.conn.BeginTx(ctx, w.options)
	}
	within, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	tx, err := w.pool.conn.BeginTx(within, w.options)
	if err != nil && ctx.Err() == nil && within.Err() != nil {
		return nil, w.expired()
	}
	return tx, err
}

func (w *turnWriter) takeKnown(ctx context.Context, tx *turnTx, known []turnWant, inLine bool) error {
	for start := 0; start < len(known); {
		end := start + 1
		for end < len(known) && known[end].inOneCallWith(known[start]) {
			end++
		}
		if !inLine || known[start].lock.advisory.OnlyTried {
			if err := tx.tryKnown(ctx, tx.Tx, known[start:end]); err != nil {
				return err
			}
		} else if held, busy, err := w.standFor(ctx, tx.Tx, known[start:end]); err != nil {
			if errors.Is(err, errTurnBusy) {
				for _, want := range known[:start] {
					held = append(held, want.lock)
				}
				if !w.queue.hasAged(w.turn) {
					tx.elsewhere = busy
				}
				w.queue.noteStood(w.turn, held, busy)
			}
			return err
		}
		start = end
	}
	return nil
}

func (w *turnWriter) standFor(ctx context.Context, tx pgx.Tx, wants []turnWant) (held []turnLock, busy turnLock, err error) {
	left, limited := w.lineLeft(len(wants))
	if limited && left <= 0 {
		return nil, turnLock{}, w.leaveLine()
	}
	statement, args := turnStatement([]turnLock{wants[0].lock}, wants[0].mode)
	if len(wants) > 1 {
		statement, args = lineStatement(wants)
	}
	batch := &LockBatch{}
	var line *pgx.QueuedQuery
	if limited {
		restore := QueueStatementTimeout(&batch.batch, left)
		line = batch.Queue(statement, args...)
		restore()
	} else {
		line = QueueLockWait(batch, "", statement, args...)
	}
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
	switch {
	case err == nil:
		w.noteHeld()
		return nil, turnLock{}, nil
	case ctx.Err() == nil && ReadSQLState(err).Is(pgerrcode.DeadlockDetected):
		return nil, turnLock{}, errTurnBusy
	case ctx.Err() != nil || !ReadSQLState(err).Is(pgerrcode.QueryCanceled):
		return nil, turnLock{}, fmt.Errorf("wait in line for %s: %w", wants[0].lock.name(), err)
	case len(wants) == 1:
		return nil, wants[0].lock, w.leaveLine()
	}
	held, busy = stoodFor(wants, names)
	return held, busy, w.leaveLine()
}

// names are those of all the locks in the order in which lineStatement takes them, and after them
// those that it got.
func stoodFor(wants []turnWant, names []string) (held []turnLock, busy turnLock) {
	if len(names) < len(wants) {
		return nil, turnLock{}
	}
	named := func(name string) turnLock {
		return wants[slices.IndexFunc(wants, func(want turnWant) bool { return want.lock.tryAnswer() == name })].lock
	}
	order, got := names[:len(wants)], names[len(wants):]
	for _, name := range got {
		held = append(held, named(name))
	}
	if len(got) < len(order) {
		busy = named(order[len(got)])
	}
	return held, busy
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

// Each statement of a line answers the names of its locks in the order in which it takes them, and
// then the name of each lock once it has it. PostgreSQL sends the rows that it has before the error
// that ends the wait, so they tell which locks it got and which one was busy.
const (
	lineOfOwners = "with wanted as materialized (select listed.key, listed.mode from rows from (" +
		"pg_catalog.unnest($2::text[]), pg_catalog.unnest($3::text[])) as listed(key, mode)" +
		" order by pg_catalog.hashtext(listed.key), listed.mode)" +
		" select wanted.key from wanted union all select wanted.key from wanted" +
		" cross join lateral public.owner_lock(wanted.mode, $1, array[wanted.key], 0, 0) as locked"
	lineOfAdvisories = "with wanted as materialized (select listed.arg || chr(10) || listed.second as name, listed.alone, %[2]s as key from rows from (" +
		"pg_catalog.unnest($1::text[]), pg_catalog.unnest($2::text[]), pg_catalog.unnest($3::bool[])) as listed(arg, second, alone)" +
		" order by key, listed.alone desc)" +
		" select wanted.name from wanted union all select wanted.name from wanted where case when wanted.alone" +
		" then pg_advisory_xact_lock(%[1]s)::text else pg_advisory_xact_lock_shared(%[1]s)::text end is not null"
)

func lineStatement(wants []turnWant) (string, []any) {
	locks, modes, alone := make([]turnLock, len(wants)), make([]string, len(wants)), make([]bool, len(wants))
	for index, want := range wants {
		locks[index], modes[index], alone[index] = want.lock, "exclusive", want.mode != turnShared
		if !alone[index] {
			modes[index] = "shared"
		}
	}
	if locks[0].ofOwner() {
		return lineOfOwners, []any{OwnerLockNamespace, ownerKeysOf(locks), modes}
	}
	return fmt.Sprintf(lineOfAdvisories, locks[0].advisory.inSpace("wanted.key"), locks[0].advisory.keyOfListed()), append(advisoryArgs(locks), alone)
}

func ownerKeysOf(locks []turnLock) []string {
	keys := make([]string, len(locks))
	for index, lock := range locks {
		keys[index] = lock.owner.LockKey()
	}
	return keys
}

func turnStatement(locks []turnLock, mode turnMode) (string, []any) {
	if advisory := locks[0].advisory; !locks[0].ofOwner() {
		if len(locks) == 1 {
			return "select " + advisoryFunction(mode) + "(" + advisory.inSpace(advisory.Key) + ")", advisory.args()
		}
		return "select " + advisoryFunction(mode) + "(" + advisory.inSpace("keys.key") + ") from (select distinct " + advisory.keyOfListed() + " as key" +
			" from " + listedAdvisories + " order by key offset 0) keys", advisoryArgs(locks)
	}
	keys := ownerKeysOf(locks)
	if mode == turnShared {
		return ownersLockShared, []any{OwnerLockNamespace, keys}
	}
	return ownersLock, []any{OwnerLockNamespace, keys}
}

func advisoryFunction(mode turnMode) string {
	if mode == turnShared {
		return "pg_advisory_xact_lock_shared"
	}
	return "pg_advisory_xact_lock"
}

const listedAdvisories = "rows from (pg_catalog.unnest($1::text[]), pg_catalog.unnest($2::text[])) as listed(arg, second)"

func (l AdvisoryLock) ofListed() string {
	return strings.NewReplacer("$1", "listed.arg", "$2", "listed.second").Replace(l.Key)
}

func (l AdvisoryLock) keyOfListed() string {
	if l.Space != 0 {
		return "(" + l.ofListed() + ")::int4"
	}
	return "(" + l.ofListed() + ")::bigint"
}

func (l AdvisoryLock) inSpace(key string) string {
	if l.Space == 0 {
		return key
	}
	return fmt.Sprintf("%d, %s", l.Space, key)
}

func advisoryArgs(locks []turnLock) []any {
	args, seconds := make([]string, len(locks)), make([]string, len(locks))
	for index, lock := range locks {
		args[index], seconds[index] = lock.advisory.Arg, lock.advisory.Second
	}
	return []any{args, seconds}
}

// LockAdvisory takes lock for tx's transaction. It waits as ExecLockWait does, and only tries while
// BeginInTurn opens the transaction.
func LockAdvisory(ctx context.Context, tx pgx.Tx, lock AdvisoryLock) error {
	return lockAdvisories(ctx, tx, []turnLock{{advisory: lock}}, turnExclusive)
}

// LockAdvisoryShared takes lock as LockAdvisory does, and stands beside each other write that shares it.
func LockAdvisoryShared(ctx context.Context, tx pgx.Tx, lock AdvisoryLock) error {
	return lockAdvisories(ctx, tx, []turnLock{{advisory: lock}}, turnShared)
}

// LockAdvisories takes the lock of each of args under one key, as LockAdvisory takes one. Those that
// it waits for, it takes in the order of their keys.
func LockAdvisories(ctx context.Context, tx pgx.Tx, key string, args []string) error {
	return lockAdvisories(ctx, tx, advisoriesOf(AdvisoryLock{Key: key}, args), turnExclusive)
}

// LockAdvisoriesOnlyTried takes the locks of LockAdvisories, each of them OnlyTried.
func LockAdvisoriesOnlyTried(ctx context.Context, tx pgx.Tx, key string, args []string) error {
	return lockAdvisories(ctx, tx, advisoriesOf(AdvisoryLock{Key: key, OnlyTried: true}, args), turnExclusive)
}

// LockAdvisoriesShared takes the locks of LockAdvisories as LockAdvisoryShared takes one.
func LockAdvisoriesShared(ctx context.Context, tx pgx.Tx, key string, args []string) error {
	return lockAdvisories(ctx, tx, advisoriesOf(AdvisoryLock{Key: key}, args), turnShared)
}

func advisoriesOf(lock AdvisoryLock, args []string) []turnLock {
	locks := make([]turnLock, len(args))
	for index, arg := range args {
		lock.Arg = arg
		locks[index] = turnLock{advisory: lock}
	}
	return locks
}

func lockAdvisories(ctx context.Context, tx pgx.Tx, locks []turnLock, mode turnMode) error {
	if len(locks) == 0 {
		return nil
	}
	if turn := openingTurn(tx); turn != nil {
		return turn.take(ctx, tx, locks, mode, nil)
	}
	statement, args := turnStatement(locks, mode)
	return ExecLockWait(ctx, tx, statement, args...)
}

// LockRows runs sql, a statement that ends with the clause of its row lock (for update, for share),
// and answers its command tag. It waits as ExecLockWaitTag does. While BeginInTurn opens the
// transaction it only tries, so a row that another transaction has ends the opening, which runs again
// some milliseconds later.
func LockRows(ctx context.Context, tx pgx.Tx, sql string, args ...any) (pgconn.CommandTag, error) {
	turn := openingTurn(tx)
	if turn == nil {
		return ExecLockWaitTag(ctx, tx, sql, args...)
	}
	var tag pgconn.CommandTag
	err := turn.tryRows(func() (err error) {
		tag, err = tx.Exec(ctx, sql+onlyTried, args...)
		return err
	})
	return tag, err
}

// ReadLockedRows is LockRows for a statement that reads the rows it locks. It calls read for each.
func ReadLockedRows(ctx context.Context, tx pgx.Tx, read func(pgx.CollectableRow) error, sql string, args ...any) error {
	collect := func(rows pgx.Rows) error {
		_, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) { return struct{}{}, read(row) })
		return err
	}
	if turn := openingTurn(tx); turn != nil {
		batch := &pgx.Batch{}
		batch.Queue(sql+onlyTried, args...).Query(collect)
		return turn.tryRows(func() error { return tx.SendBatch(ctx, batch).Close() })
	}
	batch := &LockBatch{}
	QueueLockWait(batch, "", sql, args...).Query(collect)
	return SendBatch(ctx, tx, batch)
}

const onlyTried = " nowait"

func (t *turnTx) tryRows(try func() error) error {
	if t.busy {
		return errTurnBusy
	}
	err := try()
	if ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.busy, t.elsewhere = true, turnLock{rows: true}
		t.writer.queue.noteBusy(t.writer.turn, []turnLock{t.elsewhere})
		return errTurnBusy
	}
	if err == nil {
		t.writer.noteHeld()
	}
	return err
}

// LockRow is LockRows for one row that sql reads into dest, for duty.CheckFence: this package
// imports duty, which finds the method on its transaction.
func (t *turnTx) LockRow(ctx context.Context, sql string, args []any, dest ...any) error {
	return t.lockRow(ctx, t.Tx, sql, args, dest)
}

// LockRow is the method of the transaction that s is a savepoint of.
func (s *turnSavepoint) LockRow(ctx context.Context, sql string, args []any, dest ...any) error {
	return s.root.lockRow(ctx, s.Tx, sql, args, dest)
}

func (t *turnTx) lockRow(ctx context.Context, tx pgx.Tx, sql string, args, dest []any) error {
	if !t.opening {
		return tx.QueryRow(ctx, sql, args...).Scan(dest...)
	}
	return t.tryRows(func() error { return tx.QueryRow(ctx, sql+onlyTried, args...).Scan(dest...) })
}

const ownersTryLockShared = `select listed.lock_key from pg_catalog.unnest($2::text[]) as listed(lock_key)
	where pg_catalog.pg_try_advisory_xact_lock_shared($1, pg_catalog.hashtext(listed.lock_key))`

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
	defer t.end()
	if !t.limit.stop() {
		_ = t.Tx.Rollback(context.WithoutCancel(ctx))
		return errHoldEnded
	}
	return t.Tx.Commit(ctx)
}

func (t *turnTx) Rollback(ctx context.Context) error {
	t.rolledBack = true
	if !t.opening {
		defer t.end()
	}
	return t.Tx.Rollback(ctx)
}

func (t *turnTx) end() {
	if !t.over {
		t.over, t.endedAt = true, time.Now()
	}
	t.writer.queue.end(t.writer.turn)
}

func turnOf(tx any) *turnTx {
	switch tx := tx.(type) {
	case *turnTx:
		return tx
	case *turnSavepoint:
		return tx.root
	case interface{ Unwrap() pgx.Tx }:
		return turnOf(tx.Unwrap())
	}
	return nil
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

func (t *turnTx) take(ctx context.Context, q pgx.Tx, locks []turnLock, mode turnMode, read *guardedRead) error {
	if t.busy {
		return errTurnBusy
	}
	if !t.writer.queue.claim(t.writer.turn, locks, mode, t.reached) {
		t.busy = true
		return errTurnBusy
	}
	for _, lock := range locks {
		if !lock.advisory.OnlyTried {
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

func (t *turnTx) tryAndRead(ctx context.Context, q pgx.Tx, locks []turnLock, mode turnMode, read *guardedRead) error {
	statement, args := turnTryStatement(locks, mode)
	batch := &pgx.Batch{}
	batch.Queue(statement, args...)
	if read != nil {
		batch.Queue(read.sql, read.args...)
	}
	results := q.SendBatch(ctx, batch)
	rows, err := results.Query()
	var held []string
	if err == nil {
		held, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		_ = results.Close()
		return fmt.Errorf("try %s: %w", locks[0].name(), err)
	}
	if missing := slices.DeleteFunc(slices.Clone(locks), func(lock turnLock) bool {
		return slices.Contains(held, lock.tryAnswer())
	}); len(missing) > 0 {
		t.busy, t.elsewhere = true, missing[0]
		t.writer.queue.noteBusy(t.writer.turn, missing)
		_ = results.Close()
		return errTurnBusy
	}
	t.writer.noteHeld()
	if read != nil {
		return read.scan(results)
	}
	return results.Close()
}

func (l turnLock) tryAnswer() string {
	if l.ofOwner() {
		return l.owner.LockKey()
	}
	return l.advisory.Arg + "\n" + l.advisory.Second
}

func turnTryStatement(locks []turnLock, mode turnMode) (string, []any) {
	if !locks[0].ofOwner() {
		try := strings.Replace(advisoryFunction(mode), "pg_", "pg_try_", 1)
		return "select listed.arg || chr(10) || listed.second from " + listedAdvisories +
			" where " + try + "(" + locks[0].advisory.inSpace(locks[0].advisory.ofListed()) + ")", advisoryArgs(locks)
	}
	_, args := turnStatement(locks, mode)
	if mode == turnShared {
		return ownersTryLockShared, args
	}
	return ownersTryLock, args
}
