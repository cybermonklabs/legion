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
	shiftRetry = 2 * time.Second
	shiftOpen  = time.Minute
	shiftRest  = 35 * time.Second
	firstPass  = 3 * time.Minute
)

// Shifts serves role sends and calls on one connection after another. The hub ends every login, and no
// connection is made again in place: an answer goes out only where it was judged, and what was read before a
// loss of a store is not used after it. So a shift has its own connections, stores and engine, and the next
// one takes the requests before the hub ends the last one. All of them share what was seen of the leases and of
// the groups.
//
// The first shift waits for its stores. Until then the service takes no request, so each one goes to a replica
// that stands beside it. A later shift without stores waits too while the last one serves, and then takes the
// requests and answers unavailable.
//
// The next shift does a pass before it takes over, since its engine has read no message yet. The last one goes
// on with its calls and passes until then. The pass is cut in time for the change, and at once if the last shift
// loses a connection: what it has read stays read, and the passes that follow read the rest.
//
// Calls and Stores dial connections that never connect again. Open opens the stores on the second, and pushes on
// the first. Left says how long the hub leaves one, and is an error for a connection on which no role may be
// served. Hub is an error while no role may be served on the build of a connection's server, or while that build
// is unknown. A shift whose connection it refuses has no stores and is not ready, and still ends in time for the
// next one.
type Shifts struct {
	Calls   func() (*nats.Conn, error)
	Stores  func() (*nats.Conn, error)
	Hub     func(ctx context.Context, conn *nats.Conn) error
	Open    func(ctx context.Context, conn, calls *nats.Conn, seen *rolestore.Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error)
	Left    func(ctx context.Context, conn *nats.Conn) (time.Duration, error)
	Trusted TrustedScopes
	Sends   *Sends
	Options roleservice.Options

	seen     *rolestore.Seen
	on       atomic.Pointer[shift]
	reported atomic.Pointer[string]
}

type shift struct {
	pair
	held atomic.Pointer[string]
	next time.Time
	ends time.Time
}

type pair struct {
	calls    *nats.Conn
	endpoint *Endpoint
	refused  bool
	stores   atomic.Pointer[shiftStores]
}

type shiftStores struct {
	engine    *roleservice.Engine
	conn      *nats.Conn
	closed    <-chan nats.Status
	close     func()
	endPasses func()
}

func storesOf(engine *roleservice.Engine, conn *nats.Conn, end func()) *shiftStores {
	return &shiftStores{
		engine: engine, conn: conn, closed: conn.StatusChanged(nats.CLOSED),
		close: func() { end(); conn.Close() }, endPasses: func() {},
	}
}

// NotReady says why no shift takes every request now, and is empty when one does.
func (s *Shifts) NotReady() string {
	on := s.on.Load()
	switch {
	case on == nil || on.calls.IsClosed():
		if why := s.reported.Load(); why != nil {
			return *why
		}
		return "no NATS connection"
	case on.refused:
		return "NATS refused a subscription of the service"
	}
	if held := on.held.Load(); held != nil {
		return *held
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

func (s *Shifts) open(ctx context.Context, last *shift) (*shift, error) {
	calls, err := s.Calls()
	if err != nil {
		return nil, err
	}
	next := &shift{pair: pair{calls: calls}}
	err = s.openStores(ctx, next)
	switch {
	case err != nil && (last == nil || last.serves()):
		calls.Close()
		return nil, err
	case err != nil:
		s.report(ctx, err)
	case last != nil:
		if err := next.firstPass(ctx, last); err != nil {
			s.Options.Logger.WarnContext(ctx, "the first pass on a new connection was not whole", "error", err)
		}
	}
	pass := NewPass(calls, s.Options.Logger, s.Sends)
	own := Own{Engine: next.engine, Next: pass, Sends: s.Sends, Logger: s.Options.Logger}
	if next.endpoint, err = Serve(calls, own, s.Trusted, s.Sends, s.Options.Logger); err == nil {
		err = next.answerCalls(ctx, next.engine, pass)
	}
	if err != nil {
		next.end(shiftRest, s.Options.Logger)
		return nil, err
	}
	return next, nil
}

func (s *Shifts) openStores(ctx context.Context, on *shift) error {
	ctx, done := context.WithTimeout(ctx, shiftOpen)
	defer done()
	if err := errors.Join(s.allows(ctx, on, on.calls), s.follow(ctx, on, on.calls)); err != nil {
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
	on.stores.Store(storesOf(roleservice.New(stores, s.Options), conn, end))
	s.reported.Store(nil)
	return nil
}

func (s *Shifts) storesOn(ctx context.Context, on *shift, conn *nats.Conn) (roleservice.Stores, func(), error) {
	if err := s.allows(ctx, on, conn); err != nil {
		return roleservice.Stores{}, nil, err
	}
	on.held.Store(nil)
	if err := s.follow(ctx, on, conn); err != nil {
		return roleservice.Stores{}, nil, err
	}
	return s.Open(ctx, conn, on.calls, s.seen, s.Options.Signals, s.Options.Logger)
}

func (s *Shifts) allows(ctx context.Context, on *shift, conn *nats.Conn) error {
	err := s.Hub(ctx, conn)
	if err != nil {
		why := err.Error()
		on.held.Store(&why)
	}
	return err
}

func (s *Shifts) follow(ctx context.Context, on *shift, conn *nats.Conn) error {
	left, err := s.Left(ctx, conn)
	if err != nil {
		return err
	}
	if now := time.Now(); on.ends.IsZero() || now.Add(left).Before(on.ends) {
		on.next, on.ends = now.Add(left/2), now.Add(left)
	}
	return nil
}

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

func (s *Shifts) report(ctx context.Context, err error) {
	text := err.Error()
	if last := s.reported.Load(); (last == nil || *last != text) && ctx.Err() == nil {
		s.reported.Store(&text)
		s.Options.Logger.ErrorContext(ctx, "the role service cannot serve roles on a new connection", "error", err)
	}
}

func (on *pair) answerCalls(ctx context.Context, engine func() *roleservice.Engine, pass *Pass) error {
	ctx, done := context.WithTimeout(ctx, shiftOpen)
	defer done()
	if err := errors.Join(on.endpoint.AnswerCalls(engine, pass), on.calls.FlushWithContext(ctx)); err != nil {
		return err
	}
	refusal := on.calls.LastError()
	on.refused = errors.Is(refusal, nats.ErrPermissionViolation) && strings.Contains(refusal.Error(), "Subscription to ")
	return nil
}

func (on *pair) engine() *roleservice.Engine {
	if stores := on.stores.Load(); stores != nil && !stores.conn.IsClosed() {
		return stores.engine
	}
	return nil
}

func (on *pair) serves() bool { return on.engine() != nil && !on.calls.IsClosed() }

func (on *shift) firstPass(ctx context.Context, last *shift) error {
	ctx, done := context.WithTimeout(ctx, min(firstPass, time.Until(last.ends)/2))
	defer done()
	closed := last.calls.StatusChanged(nats.CLOSED)
	defer last.calls.RemoveStatusListener(closed)
	if !last.serves() {
		return nil
	}
	go func() {
		select {
		case <-ctx.Done():
		case <-closed:
		case <-last.stores.Load().closed:
		}
		done()
	}()
	return on.stores.Load().engine.Pass(ctx)
}

func (on *pair) pass() {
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

func (on *shift) end(limit time.Duration, logger *slog.Logger) {
	ctx, done := context.WithTimeout(context.Background(), limit)
	defer done()
	if on.endpoint != nil {
		if err := errors.Join(on.endpoint.Stop(ctx), on.calls.FlushWithContext(ctx)); err != nil && !on.calls.IsClosed() {
			logger.Error("a connection of the role service ended with requests under way", "error", err)
		}
	}
	on.close()
}

func (on *pair) close() {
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
