package store

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/poolguard"
)

const sessionLocksApplicationName = "dispatch-session-locks"
const goingPlanWritesPrefix = "going_plan_writes:"

var errSessionLockEnded = errors.New("store: the session lock scope has ended")
var errSessionLockOpenTransaction = errors.New("store: the session lock callback returned with an open transaction")

type sessionLockKey struct{}

type sessionLockSlot struct {
	gate  chan struct{}
	users int
}

type sessionLockScope struct {
	pool   *Pool
	conn   *pgxpool.Conn
	driver *pgx.Conn
	dead   *pgx.Conn
	raw    net.Conn
	ctx    context.Context
	life   context.Context
	end    context.CancelFunc

	ended atomic.Bool

	mu        sync.Mutex
	ops       int
	tx        *classedTx
	starting  bool
	retired   bool
	finished  bool
	finalized bool
	closeOnce sync.Once
	stopWatch func() bool
	watchDone <-chan struct{}
}

type sessionOperationContext struct {
	context.Context
	values context.Context
}

func (c sessionOperationContext) Value(key any) any { return c.values.Value(key) }

func (c sessionOperationContext) Err() error {
	if err := c.Context.Err(); err != nil {
		if callerErr := c.values.Err(); callerErr != nil {
			return callerErr
		}
		return err
	}
	return nil
}

func (c sessionOperationContext) Deadline() (time.Time, bool) {
	deadline, ok := c.Context.Deadline()
	other, set := c.values.Deadline()
	if set && (!ok || other.Before(deadline)) {
		return other, true
	}
	return deadline, ok
}

func sessionLockFrom(ctx context.Context) *sessionLockScope {
	scope, _ := ctx.Value(sessionLockKey{}).(*sessionLockScope)
	return scope
}

func withoutSessionLock(ctx context.Context) context.Context {
	if sessionLockFrom(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, sessionLockKey{}, (*sessionLockScope)(nil))
}

func (s *sessionLockScope) check() error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if s.ended.Load() {
		return errSessionLockEnded
	}
	return nil
}

func (s *sessionLockScope) operationContext(caller context.Context) (context.Context, context.CancelFunc) {
	op, cancel := context.WithCancel(s.life)
	stop := context.AfterFunc(caller, cancel)
	if caller.Err() != nil {
		cancel()
	}
	return sessionOperationContext{Context: op, values: caller}, func() {
		stop()
		cancel()
	}
}

func (s *sessionLockScope) admit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.check(); err != nil {
		return err
	}
	s.ops++
	return nil
}

func (s *sessionLockScope) releaseOp() {
	s.mu.Lock()
	s.ops--
	s.mu.Unlock()
	s.maybeFinalize()
}

func (s *sessionLockScope) retire() {
	s.mu.Lock()
	s.ended.Store(true)
	s.retired = true
	s.mu.Unlock()
	s.end()
	s.closeOnce.Do(func() {
		if s.raw != nil {
			_ = s.raw.Close()
		}
	})
	s.maybeFinalize()
}

func (s *sessionLockScope) maybeFinalize() {
	s.mu.Lock()
	if s.finalized || !s.finished || !s.retired || s.ops != 0 {
		s.mu.Unlock()
		return
	}
	s.finalized = true
	tx := s.tx
	s.tx = nil
	dead := s.dead
	s.mu.Unlock()
	if tx != nil {
		tx.end(false)
	}
	cleanup, cancel := duty.LeaseCall()
	if dead != nil {
		_ = dead.Close(cleanup)
		advisorystore.ReportClosed(dead)
	} else {
		_ = s.driver.Close(cleanup)
		advisorystore.ReportClosed(s.driver)
		s.conn.Release()
	}
	cancel()
}

func refuseSessionHandle(ctx context.Context, method string) error {
	if scope := sessionLockFrom(ctx); scope != nil {
		if err := scope.check(); err != nil {
			return err
		}
		return fmt.Errorf("store: %s is refused in a session lock scope; use the pool's classed transaction", method)
	}
	return nil
}

func refuseBareSessionStatement(ctx context.Context, method, sql string, args []any) error {
	if sessionLockFrom(ctx) == nil {
		return nil
	}
	class, err := checkedClass(sql, args, false)
	if err != nil {
		return err
	}
	if class != Read || asof.LeavesReadOnly(sql) != "" {
		return refuseSessionHandle(ctx, method)
	}
	return nil
}

func (p *Pool) sessionLockPool() (*pgxpool.Pool, error) {
	return p.separate(&p.sessionLocks, p.sizes.SessionLocks, "scoped session locks", sessionLocksApplicationName, nil)
}

func (p *Pool) sessionLockSlot(key string) (*sessionLockSlot, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrPoolClosed
	}
	if p.sessionLockSlots == nil {
		p.sessionLockSlots = make(map[string]*sessionLockSlot)
	}
	slot := p.sessionLockSlots[key]
	if slot == nil {
		slot = &sessionLockSlot{gate: make(chan struct{}, 1)}
		p.sessionLockSlots[key] = slot
	}
	slot.users++
	return slot, nil
}

func (p *Pool) releaseSessionLockSlot(key string, slot *sessionLockSlot) {
	p.mu.Lock()
	defer p.mu.Unlock()
	slot.users--
	if slot.users == 0 {
		delete(p.sessionLockSlots, key)
	}
}

func (p *Pool) takeSessionLock(ctx context.Context, run string) (*pgxpool.Conn, error) {
	pool, err := p.sessionLockPool()
	if err != nil {
		return nil, err
	}
	backoff := retry.Backoff{Base: 10 * time.Millisecond, Cap: 100 * time.Millisecond}
	var pause time.Duration
	lock := advisorystore.TryGoingPlanWritesSession(run)
	for {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			return nil, err
		}
		held, err := lock.Try(ctx, conn)
		if err != nil {
			dead := conn.Hijack()
			cleanup, cancel := duty.LeaseCall()
			closeErr := dead.Close(cleanup)
			advisorystore.ReportClosed(dead)
			cancel()
			return nil, errors.Join(err, closeErr)
		}
		if held {
			return conn, nil
		}
		conn.Release()
		pause = backoff.Next(pause)
		if err := clock.Real().Sleep(ctx, pause); err != nil {
			return nil, err
		}
	}
}

// WithSessionLock holds key's exclusive advisory lock while run prepares and records its work.
// The key must be going_plan_writes:<run> with a nonempty run suffix.
// Other keys are refused before any local slot or connection is acquired.
// The callback holds no transaction between operations. Begin, BeginTx and Snapshot on p use
// the lock-owning session through the classed transaction path. The context and its transactions
// cannot be used after the callback returns or its context is cancelled. WithoutAttempt and
// AsideFromAttempt explicitly detach independently permitted work from this binding.
func (p *Pool) WithSessionLock(ctx context.Context, key string, run func(context.Context) error) (err error) {
	runID, declared := strings.CutPrefix(key, goingPlanWritesPrefix)
	if !declared || runID == "" {
		return errors.New("store: WithSessionLock requires going_plan_writes:<run> with a nonempty run suffix")
	}
	if err := p.guard(ctx); err != nil {
		return err
	}
	if err := refuseSessionHandle(ctx, "Pool.WithSessionLock"); err != nil {
		return err
	}
	if err := refuseAtCut(ctx, "WithSessionLock"); err != nil {
		return err
	}
	slot, err := p.sessionLockSlot(key)
	if err != nil {
		return err
	}
	defer p.releaseSessionLockSlot(key, slot)
	select {
	case slot.gate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-slot.gate }()
	conn, err := p.takeSessionLock(ctx, runID)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		cleanupErr := duty.FreeSessionLock(conn, advisorystore.TryGoingPlanWritesSession(runID).Unlock())
		return errors.Join(err, cleanupErr)
	}
	scope := &sessionLockScope{pool: p, conn: conn, ctx: ctx}
	scope.driver = conn.Conn()
	scope.raw = rawHealthConn(conn.Conn().PgConn().Conn())
	scope.life, scope.end = context.WithCancel(ctx)
	watchDone := make(chan struct{})
	scope.watchDone = watchDone
	scope.stopWatch = context.AfterFunc(ctx, func() {
		defer close(watchDone)
		scope.retire()
	})
	defer func() {
		if cleanupErr := scope.finish(key); cleanupErr != nil {
			err = errors.Join(err, cleanupErr)
		}
	}()
	if err := scope.check(); err != nil {
		return err
	}
	return run(context.WithValue(ctx, sessionLockKey{}, scope))
}

func (s *sessionLockScope) begin(ctx context.Context, p *Pool, options pgx.TxOptions, snapshot bool) (pgx.Tx, error) {
	if s.pool != p {
		return nil, refuseSessionHandle(ctx, "Begin on another pool")
	}
	s.mu.Lock()
	if err := s.check(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if s.tx != nil || s.starting {
		s.mu.Unlock()
		return nil, poolguard.ErrNestedAcquire
	}
	s.starting = true
	s.ops++
	s.mu.Unlock()
	driverCtx, cancel := s.operationContext(ctx)
	tx, err := beginTransaction(driverCtx, s.driver, options, snapshot)
	cancel()
	if err != nil {
		s.mu.Lock()
		s.starting = false
		s.mu.Unlock()
		s.releaseOp()
		return nil, err
	}
	classed := tx.(*classedTx)
	classed.state.scope = s
	release := hold(ctx)
	classed.release = func() {
		if release != nil {
			release()
		}
		s.mu.Lock()
		if s.tx == classed {
			s.tx = nil
		}
		s.mu.Unlock()
	}
	s.mu.Lock()
	s.starting = false
	s.tx = classed
	s.mu.Unlock()
	s.releaseOp()
	return tx, nil
}

func (s *sessionLockScope) finish(key string) error {
	if s.stopWatch != nil && !s.stopWatch() {
		<-s.watchDone
	}
	s.end()
	s.mu.Lock()
	s.ended.Store(true)
	s.finished = true
	tx := s.tx
	unfinished := tx != nil || s.ops != 0
	retire := s.retired || tx != nil || s.ops != 0 || s.ctx.Err() != nil
	s.mu.Unlock()
	if tx != nil && tx.release != nil {
		tx.release()
	}
	var err error
	if unfinished {
		err = errSessionLockOpenTransaction
	}
	if !retire {
		return duty.FreeSessionLock(s.conn, advisorystore.TryGoingPlanWritesSession(strings.TrimPrefix(key, goingPlanWritesPrefix)).Unlock())
	}
	s.retire()
	s.mu.Lock()
	if !s.finalized && s.ops != 0 && s.dead == nil {
		s.dead = s.conn.Hijack()
	}
	s.mu.Unlock()
	s.maybeFinalize()
	return err
}
