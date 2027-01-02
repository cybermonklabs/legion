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
	"github.com/sjawhar/envoy/natsversion"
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
// the first. With Native it opens only the stores of these servers. Left says how long the hub leaves one, and is an
// error for a connection on which no role may be served. Hub is an error while no role may be served on the build of a
// connection's server, or while that build is unknown. A shift whose connection it refuses has no stores and is not
// ready, and still ends in time for the next one.
//
// With Native the stores stand on two sets of servers, and a shift has connections to each. Its requests come from
// either set, and one engine answers them all. Whoever asks about a role that a listener serves needs the servers of
// Calls and Stores alone, so a shift goes on without the native ones: it answers the rest unavailable, and looks for
// them again. The last shift stays on those servers until the next one answers there, so that a caller finds somebody. A
// shift does not go on without the other servers, which say who serves a role. The first shift waits where the
// native servers say that a store is missing or unfit, or where Hub refuses one of them. A later one waits for them
// while the last one has them, but only until half of the time is over in which it can follow.
type Shifts struct {
	Calls   func(context.Context) (*nats.Conn, error)
	Stores  func(context.Context) (*nats.Conn, error)
	Hub     func(ctx context.Context, conn *nats.Conn) error
	Open    func(ctx context.Context, conn, calls *nats.Conn, seen *rolestore.Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error)
	Left    func(ctx context.Context, conn *nats.Conn) (time.Duration, error)
	Trusted TrustedScopes
	Sends   *Sends
	Options roleservice.Options
	Native  *NativeServers

	seen           *rolestore.Seen
	on             atomic.Pointer[shift]
	reported       atomic.Pointer[string]
	nativeReported atomic.Pointer[string]
}

// NativeServers are the second set of servers of Shifts. Calls and Stores dial them as those of Shifts do theirs. Open
// adds the stores there to those that the one of Shifts has opened.
type NativeServers struct {
	Calls  func(context.Context) (*nats.Conn, error)
	Stores func(context.Context) (*nats.Conn, error)
	Open   func(ctx context.Context, ofLog roleservice.Stores, conn, calls *nats.Conn, seen *rolestore.Seen, signals *roleservice.Signals, logger *slog.Logger) (roleservice.Stores, func(), error)
}

type shift struct {
	pair
	native atomic.Pointer[pair]
	passOn *Pass
	looked time.Time
	held   atomic.Pointer[string]
	next   time.Time
	ends   time.Time
}

type pair struct {
	calls    *nats.Conn
	endpoint *Endpoint
	refused  bool
	stores   atomic.Pointer[shiftStores]
}

type shiftStores struct {
	opened    roleservice.Stores
	engine    *roleservice.Engine
	conn      *nats.Conn
	close     func()
	endPasses func()
}

func (s *Shifts) storesOf(opened roleservice.Stores, conn *nats.Conn, end func()) *shiftStores {
	return &shiftStores{
		opened: opened, engine: roleservice.New(opened, s.Options), conn: conn,
		close: func() { end(); conn.Close() }, endPasses: func() {},
	}
}

// NotReady says why no shift takes every request now, and is empty when one does. A shift that only lacks the native
// servers takes them.
func (s *Shifts) NotReady() string {
	on := s.on.Load()
	if on == nil || on.calls.IsClosed() {
		if why := s.reported.Load(); why != nil {
			return *why
		}
		return "no NATS connection"
	}
	if native := on.native.Load(); on.refused || native != nil && native.refused {
		return "NATS refused a subscription of the service"
	}
	if held := on.held.Load(); held != nil {
		return *held
	}
	return ""
}

func (s *Shifts) connected(values ...string) float64 {
	on := s.on.Load()
	if on == nil {
		return 0
	}
	of := &on.pair
	switch {
	case values[0] == nativeServers && s.Native != nil:
		of = on.native.Load()
	case values[0] != logServers && values[0] != nativeServers:
		return 0
	}
	if !of.serves() {
		return 0
	}
	return 1
}

// Run serves until ctx ends. It returns once every shift has answered what it took and is closed.
func (s *Shifts) Run(ctx context.Context) {
	var relieved sync.WaitGroup
	defer relieved.Wait()
	var on *shift
	relieve := func(last *shift, limit time.Duration) {
		if last != nil {
			relieved.Go(func() {
				s.standIn(ctx, last)
				last.end(limit, s.Options.Logger)
			})
		}
	}
	defer func() { relieve(on, DrainLimit) }()
	for ctx.Err() == nil {
		next, err := s.open(ctx, on)
		if err != nil {
			s.report(ctx, err)
			wait(ctx, shiftRetry)
			continue
		}
		if next.serves() {
			s.reported.Store(nil)
		}
		last := on
		on = next
		s.on.Store(on)
		relieve(last, shiftRest)
		on.pass()
		s.hold(ctx, on)
	}
}

func (s *Shifts) standIn(ctx context.Context, last *shift) {
	native := last.native.Load()
	isAlone := func() bool {
		return s.on.Load().native.Load() == nil && !native.calls.IsClosed() && ctx.Err() == nil
	}
	if native == nil || !isAlone() {
		return
	}
	limit, done := context.WithTimeout(ctx, shiftRest)
	defer done()
	if err := last.endpoint.takesNoMore(limit); err != nil && !last.calls.IsClosed() {
		s.Options.Logger.ErrorContext(ctx, "a relieved shift of the role service still takes requests", "error", err)
	}
	for isAlone() {
		wait(ctx, drainLook)
	}
}

func (s *Shifts) open(ctx context.Context, last *shift) (*shift, error) {
	calls, err := s.Calls(ctx)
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
	case s.Native != nil && (last == nil || last.serves()):
		native, nativeErr := s.openNative(ctx, next)
		if nativeErr != nil && !last.givesWayWithout(nativeErr) {
			next.close()
			return nil, nativeErr
		}
		s.reportNative(ctx, nativeErr)
		next.native.Store(native)
	}
	if err == nil && s.servesAll(last) && s.servesAll(next) {
		if err := next.firstPass(ctx, last); err != nil {
			s.Options.Logger.WarnContext(ctx, "the first pass on a new connection was not whole", "error", err)
		}
	}
	next.passOn = NewPass(calls, s.Options.Logger, s.Sends)
	own := Own{Engine: next.engine, Next: next.passOn, Sends: s.Sends, Logger: s.Options.Logger}
	if next.endpoint, err = Serve(calls, own, s.Trusted, s.Sends, s.Options.Logger); err == nil {
		err = next.answerCalls(ctx, next.engine, next.passOn)
	}
	if native := next.native.Load(); err == nil && native != nil {
		err = next.answerOn(ctx, native)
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
	conn, err := s.Stores(ctx)
	if err != nil {
		return err
	}
	stores, end, err := s.storesOn(ctx, on, conn)
	if err != nil {
		conn.Close()
		return err
	}
	on.stores.Store(s.storesOf(stores, conn, end))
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

func (s *Shifts) openNative(ctx context.Context, on *shift) (*pair, error) {
	native, err := s.nativePair(ctx, on)
	on.looked = time.Now()
	var held *string
	if errors.Is(err, natsversion.ErrHubNotFixed) {
		why := err.Error()
		held = &why
	}
	on.held.Store(held)
	return native, err
}

func (s *Shifts) nativePair(ctx context.Context, on *shift) (*pair, error) {
	ctx, done := context.WithTimeout(ctx, shiftOpen)
	defer done()
	calls, err := s.dialNative(ctx, on, s.Native.Calls)
	if err != nil {
		return nil, err
	}
	conn, err := s.dialNative(ctx, on, s.Native.Stores)
	if err != nil {
		calls.Close()
		return nil, err
	}
	stores, end, err := s.Native.Open(ctx, on.stores.Load().opened, conn, calls, s.seen, s.Options.Signals, s.Options.Logger)
	if err != nil {
		conn.Close()
		calls.Close()
		return nil, err
	}
	native := &pair{calls: calls}
	native.stores.Store(s.storesOf(stores, conn, end))
	return native, nil
}

func (s *Shifts) dialNative(ctx context.Context, on *shift, dial func(context.Context) (*nats.Conn, error)) (*nats.Conn, error) {
	conn, err := dial(ctx)
	if err != nil {
		return nil, err
	}
	if err = s.Hub(ctx, conn); err == nil {
		err = s.follow(ctx, on, conn)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func (last *shift) givesWayWithout(native error) bool {
	if last == nil {
		return !rolestore.Unfit(native) && !errors.Is(native, natsversion.ErrHubNotFixed)
	}
	return !last.native.Load().serves() || time.Until(last.ends) < last.ends.Sub(last.next)/2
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
	for ctx.Err() == nil && !on.calls.IsClosed() {
		var next, again <-chan time.Time
		if !on.next.IsZero() {
			next = time.After(time.Until(on.next))
		}
		look := s.takeStores
		switch native := on.native.Load(); {
		case on.stores.Load() == nil:
			again = time.After(shiftRetry)
		case !on.serves():
			s.Options.Logger.WarnContext(ctx, "the connection to the role service's stores ended early")
			return
		case s.Native == nil || native.serves():
		case native != nil:
			s.Options.Logger.WarnContext(ctx, "a connection to the native servers ended early")
			on.native.Store(nil)
			native.close()
			on.pass()
			continue
		default:
			look, again = s.takeNative, time.After(time.Until(on.looked.Add(shiftRetry)))
		}
		standing, done := on.standing(ctx)
		select {
		case <-next:
			done()
			return
		case <-standing.Done():
		case <-again:
			look(standing, on)
		}
		done()
	}
}

func (s *Shifts) takeStores(ctx context.Context, on *shift) {
	if err := s.openStores(ctx, on); err != nil {
		s.report(ctx, err)
		return
	}
	s.reported.Store(nil)
	on.pass()
}

func (s *Shifts) takeNative(ctx context.Context, on *shift) {
	native, err := s.openNative(ctx, on)
	if err == nil {
		if err = on.answerOn(ctx, native); err != nil {
			native.close()
		}
	}
	s.reportNative(ctx, err)
	if err != nil {
		return
	}
	on.stores.Load().endPasses()
	on.native.Store(native)
	on.pass()
}

func (s *Shifts) report(ctx context.Context, err error) {
	s.reportOnce(ctx, &s.reported, "the role service cannot serve roles on a new connection", err)
}

func (s *Shifts) reportNative(ctx context.Context, err error) {
	if err == nil {
		s.nativeReported.Store(nil)
		return
	}
	s.reportOnce(ctx, &s.nativeReported, "the role service goes on without the native servers", err)
}

func (s *Shifts) reportOnce(ctx context.Context, reported *atomic.Pointer[string], message string, err error) {
	text := err.Error()
	if last := reported.Load(); (last == nil || *last != text) && ctx.Err() == nil {
		reported.Store(&text)
		s.Options.Logger.ErrorContext(ctx, message, "error", err)
	}
}

func (on *shift) answerOn(ctx context.Context, native *pair) (err error) {
	if native.endpoint, err = on.endpoint.beside(native.calls); err != nil {
		return err
	}
	return native.answerCalls(ctx, on.engine, on.passOn)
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

func (on *pair) serves() bool {
	if on == nil || on.calls.IsClosed() {
		return false
	}
	stores := on.stores.Load()
	return stores != nil && !stores.conn.IsClosed()
}

func (on *pair) conns() []*nats.Conn {
	conns := []*nats.Conn{on.calls}
	if stores := on.stores.Load(); stores != nil {
		conns = append(conns, stores.conn)
	}
	return conns
}

func (on *shift) acting() *shiftStores {
	if native := on.native.Load(); native.serves() {
		return native.stores.Load()
	}
	return on.stores.Load()
}

func (on *shift) engine() *roleservice.Engine {
	if !on.serves() {
		return nil
	}
	return on.acting().engine
}

func (on *shift) standing(ctx context.Context) (context.Context, context.CancelFunc) {
	conns := on.conns()
	if native := on.native.Load(); native != nil {
		conns = append(conns, native.conns()...)
	}
	ctx, done := context.WithCancel(ctx)
	for _, conn := range conns {
		closed := conn.StatusChanged(nats.CLOSED)
		go func() {
			defer conn.RemoveStatusListener(closed)
			select {
			case <-ctx.Done():
			case <-closed:
				done()
			}
		}()
		if conn.IsClosed() {
			done()
		}
	}
	return ctx, done
}

func (s *Shifts) servesAll(on *shift) bool {
	return on != nil && on.serves() && (s.Native == nil || on.native.Load().serves())
}

func (on *shift) firstPass(ctx context.Context, last *shift) error {
	ctx, done := context.WithTimeout(ctx, min(firstPass, time.Until(last.ends)/2))
	defer done()
	standing, stop := last.standing(ctx)
	defer stop()
	return on.acting().engine.Pass(standing)
}

func (on *shift) pass() {
	stores := on.acting()
	if stores == nil {
		return
	}
	stores.endPasses()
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
	note := func(p *pair, err error) {
		if err != nil && !p.calls.IsClosed() {
			logger.Error("a connection of the role service ended with requests under way", "error", err)
		}
	}
	native := on.native.Load()
	both := native != nil && native.endpoint != nil
	if both {
		note(native, native.endpoint.takesNoMore(ctx))
	}
	if on.endpoint != nil {
		note(&on.pair, errors.Join(on.endpoint.Stop(ctx), on.calls.FlushWithContext(ctx)))
	}
	if both {
		note(native, native.calls.FlushWithContext(ctx))
	}
	on.close()
}

func (on *shift) close() {
	if native := on.native.Load(); native != nil {
		native.close()
	}
	on.pair.close()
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
