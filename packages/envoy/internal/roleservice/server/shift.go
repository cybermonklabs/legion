package server

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore"
)

const (
	// shiftRetry is the wait before another try to open a shift, or the stores of one.
	shiftRetry = 2 * time.Second
	// shiftOpen is how long it may take to open a shift, its first pass included, or the stores of one.
	shiftOpen = time.Minute
	// shiftRest is how long a shift that was relieved may go on with what it has begun. It is longer than
	// an act of the engine may run.
	shiftRest = 35 * time.Second
)

// Shifts serves role sends and calls on one connection after another. The hub ends every login, and no
// connection is made again in place: an answer goes out only where it was judged, and what was read before
// a loss of a store is not used after it. So a shift has its own connections, stores and engine, and the
// next one takes the requests before the hub ends the last one.
type Shifts struct {
	// Calls dials the connection on which the requests come, and Stores the one of the storage identity.
	// Neither comes back once it has ended.
	Calls  func() (*nats.Conn, error)
	Stores func() (*nats.Conn, error)
	// Left is how long the hub leaves a connection. An error is a connection on which no role is served.
	Left    func(ctx context.Context, conn *nats.Conn) (time.Duration, error)
	Trusted TrustedScopes
	Sends   *Sends
	Options roleservice.Options

	on       atomic.Pointer[shift]
	reported string
}

// shift hands each send on to a listener, and answers each call unavailable, while it has no stores.
type shift struct {
	calls    *nats.Conn
	endpoint *Endpoint
	stores   atomic.Pointer[shiftStores]
	// next is when the next shift has to open: once half of the time is over that the hub leaves this one.
	// It is zero where the hub names no end.
	next time.Time
	// refused says that NATS did not take a subscription of this shift.
	refused bool
}

type shiftStores struct {
	engine *roleservice.Engine
	conn   *nats.Conn
	// closed gives a status once conn is closed.
	closed <-chan nats.Status
	close  func()
	// endPasses stops the minute passes, and returns once none runs.
	endPasses func()
}

// NotReady says why no shift takes every request now, and is empty when one does.
func (s *Shifts) NotReady() string {
	switch on := s.on.Load(); {
	case on == nil || on.calls.IsClosed():
		return "no NATS connection"
	case on.refused:
		return "NATS refused a subscription of the service"
	}
	return ""
}

// Run serves until ctx ends. It returns once every shift has answered what it took and is closed.
func (s *Shifts) Run(ctx context.Context) {
	var relieved sync.WaitGroup
	defer relieved.Wait()
	var on *shift
	relieve := func(limit time.Duration) {
		if last := on; last != nil {
			relieved.Go(func() { last.end(limit, s.Options.Logger) })
		}
	}
	defer func() { relieve(DrainLimit) }()
	for ctx.Err() == nil {
		next, err := s.open(ctx, on)
		if err != nil {
			s.report(ctx, err)
			wait(ctx, shiftRetry)
			continue
		}
		relieve(shiftRest)
		on = next
		s.on.Store(on)
		on.pass()
		s.hold(ctx, on)
	}
}

// open makes the next shift, which takes requests from its return on. It is an error if the last one could
// serve roles and this one cannot, so that the last one goes on.
func (s *Shifts) open(ctx context.Context, last *shift) (*shift, error) {
	ctx, done := context.WithTimeout(ctx, shiftOpen)
	defer done()
	calls, err := s.Calls()
	if err != nil {
		return nil, err
	}
	next := &shift{calls: calls}
	err = s.openStores(ctx, next)
	switch {
	case last.engine() == nil && err != nil:
		s.report(ctx, err)
	case err != nil:
		calls.Close()
		return nil, err
	case last.engine() != nil:
		// The first pass reads all the mail that waits, so no caller of this shift has to wait for that.
		if err := next.engine().Pass(ctx); err != nil {
			s.Options.Logger.WarnContext(ctx, "the first pass on a new connection was not whole", "error", err)
		}
	}
	own := Own{Engine: next.engine, Next: NewPass(calls, s.Options.Logger, s.Sends), Sends: s.Sends, Logger: s.Options.Logger}
	if next.endpoint, err = Serve(calls, own, s.Trusted, s.Sends, s.Options.Logger); err == nil {
		err = errors.Join(next.endpoint.AnswerCalls(next.engine), calls.FlushWithContext(ctx))
	}
	if err != nil {
		next.end(shiftRest, s.Options.Logger)
		return nil, err
	}
	refusal := calls.LastError()
	next.refused = errors.Is(refusal, nats.ErrPermissionViolation) && strings.Contains(refusal.Error(), "Subscription to ")
	return next, nil
}

func (s *Shifts) openStores(ctx context.Context, on *shift) error {
	ctx, done := context.WithTimeout(ctx, shiftOpen)
	defer done()
	if err := s.follow(ctx, on, on.calls); err != nil {
		return err
	}
	conn, err := s.Stores()
	if err != nil {
		return err
	}
	stores, end, err := s.storesOn(ctx, on, conn)
	if err != nil {
		conn.Close()
		return err
	}
	on.stores.Store(&shiftStores{
		engine: roleservice.New(stores, s.Options), conn: conn, closed: conn.StatusChanged(nats.CLOSED),
		close: func() { end(); conn.Close() }, endPasses: func() {},
	})
	s.reported = ""
	return nil
}

func (s *Shifts) storesOn(ctx context.Context, on *shift, conn *nats.Conn) (roleservice.Stores, func(), error) {
	if err := s.follow(ctx, on, conn); err != nil {
		return roleservice.Stores{}, nil, err
	}
	return rolestore.Open(ctx, conn, s.Options.Signals, s.Options.Logger)
}

// follow notes when the hub ends this connection of the shift.
func (s *Shifts) follow(ctx context.Context, on *shift, conn *nats.Conn) error {
	left, err := s.Left(ctx, conn)
	if err != nil {
		return err
	}
	if next := time.Now().Add(left / 2); on.next.IsZero() || next.Before(on.next) {
		on.next = next
	}
	return nil
}

// hold returns once the next shift has to open: in time before the end of this one, or because one of its
// connections is gone. Until then it opens the stores of a shift that has none.
func (s *Shifts) hold(ctx context.Context, on *shift) {
	closed := on.calls.StatusChanged(nats.CLOSED)
	defer on.calls.RemoveStatusListener(closed)
	for !on.calls.IsClosed() {
		var next, again <-chan time.Time
		if !on.next.IsZero() {
			next = time.After(time.Until(on.next))
		}
		var storesClosed <-chan nats.Status
		if stores := on.stores.Load(); stores == nil {
			again = time.After(shiftRetry)
		} else if storesClosed = stores.closed; on.engine() == nil {
			s.Options.Logger.WarnContext(ctx, "the connection to the role service's stores ended early")
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-next:
			return
		case <-closed:
		case <-storesClosed:
		case <-again:
			if err := s.openStores(ctx, on); err != nil {
				s.report(ctx, err)
				continue
			}
			on.pass()
		}
	}
}

// report logs an error once for each run of tries that fail with it.
func (s *Shifts) report(ctx context.Context, err error) {
	if text := err.Error(); text != s.reported && ctx.Err() == nil {
		s.reported = text
		s.Options.Logger.ErrorContext(ctx, "the role service cannot serve roles on a new connection", "error", err)
	}
}

// engine is nil while the shift has no stores.
func (on *shift) engine() *roleservice.Engine {
	if on == nil {
		return nil
	}
	if stores := on.stores.Load(); stores != nil && !stores.conn.IsClosed() {
		return stores.engine
	}
	return nil
}

func (on *shift) pass() {
	stores := on.stores.Load()
	if stores == nil {
		return
	}
	passes, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		stores.engine.Run(passes)
	}()
	stores.endPasses = func() { stop(); <-ended }
}

// end takes no new request, waits for the answers to those that the shift took, and closes it.
func (on *shift) end(limit time.Duration, logger *slog.Logger) {
	ctx, done := context.WithTimeout(context.Background(), limit)
	defer done()
	if on.endpoint != nil {
		if err := errors.Join(on.endpoint.Stop(ctx), on.calls.FlushWithContext(ctx)); err != nil && !on.calls.IsClosed() {
			logger.Error("a connection of the role service ended with requests under way", "error", err)
		}
	}
	if stores := on.stores.Load(); stores != nil {
		stores.endPasses()
		stores.close()
	}
	on.calls.Close()
}

func wait(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
