// Package connwait bounds how long a request waits for a pooled database connection. A request waits
// a short time for its first connection, longer for each later one, and without a bound once it has
// committed, once another service has done or may have done a write that it asked for, once an answer
// other than the refusal of a wait has begun, and where it is background work.
// Once one wait of a request is refused, each later one is refused at once, so a request that goes on
// after a failed read of its own still commits nothing. That holds after the refusal is written too,
// since a wait there would hold it back: what must still be done then runs beside the request. Apart is
// for a wait that the request can go without.
//
// The state that a wait reads stands on the request's accesslog.Timing. A wait reads it when its time
// is up rather than when it begins, so a connection that another read of the request got meanwhile
// gives the wait its longer bound.
package connwait

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// Bounds is how long a request waits for a pooled connection before the wait is refused. First is
// what all its waits have together until one of them has had a connection, and Later is what each
// wait has after that.
type Bounds struct {
	First, Later time.Duration
}

// DefaultBounds is the bounds of a process that sets none.
var DefaultBounds = Bounds{First: 500 * time.Millisecond, Later: 2 * time.Second}

// Check refuses bounds that no wait could keep: each is positive, and Later is no shorter than First.
func (b Bounds) Check() error {
	if b.First <= 0 || b.Later < b.First {
		return fmt.Errorf("connwait: the bounds %s and %s: the first is positive, and the later one is no shorter", b.First, b.Later)
	}
	return nil
}

// RefusedError ends a wait that passed its bound. It wraps no context error, since a caller that
// tests for one reads it as its client's leaving or as a limit of its own. Later reports that the
// request had had a connection when the wait was refused.
type RefusedError struct {
	Later bool
}

func (e *RefusedError) Error() string {
	if e.Later {
		return "no database connection came free in time for a request that had begun"
	}
	return "no database connection came free in time for the request to begin"
}

// Refused reports whether err holds a refused wait, and gives it.
func Refused(err error) (*RefusedError, bool) {
	var refused *RefusedError
	return refused, errors.As(err, &refused)
}

// Refuse refuses a wait of ctx's request that its caller ended by a bound of its own, later than the
// request's first connection or not, and gives the refusal. It counts as any refused wait does.
func Refuse(ctx context.Context, later bool) error {
	refused := &RefusedError{Later: later}
	noteRefused(ctx, accesslog.TimingOf(ctx), refused)
	return refused
}

func noteRefused(ctx context.Context, timing *accesslog.Timing, refused *RefusedError) {
	wait := accesslog.FirstWait
	if refused.Later {
		wait = accesslog.LaterWait
	}
	if apart := apartOf(ctx); apart != nil {
		apart.NoteRefusedWait(wait)
	} else {
		timing.NoteRefusedWait(wait)
	}
	if end, held := ctx.Value(endOnRefusalKey{}).(context.CancelCauseFunc); held {
		end(refused)
	}
}

type endOnRefusalKey struct{}

// EndOnRefusal is ctx that the first refused wait under it ends, with its *RefusedError as the cause,
// for work that goes on after a read of it failed. The caller asks EndedOnRefusal of that context
// before it uses anything that the work found.
func EndOnRefusal(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, end := context.WithCancelCause(ctx)
	return context.WithValue(ctx, endOnRefusalKey{}, end), func() { end(nil) }
}

// EndedOnRefusal is the refused wait that ended ctx, a context that EndOnRefusal or WhileWanted gave, or
// nil.
func EndedOnRefusal(ctx context.Context) error {
	if refused, held := Refused(context.Cause(ctx)); held {
		return refused
	}
	return nil
}

type apartKey struct{}

// Apart is ctx for a wait that its request can go without, or for one of several reads that the
// request answers one by one: a refused wait under it ends the later waits under it alone.
func Apart(ctx context.Context) context.Context {
	return context.WithValue(ctx, apartKey{}, &accesslog.Timing{})
}

// Wait is the context that one wait of a request for a pooled connection runs on. It ends with its
// parent, whose error it then gives, or with a *RefusedError. It adds no deadline, since pgx hands a
// deadline on to its ping of an idle connection, and closes that connection where the ping passes it.
type Wait struct {
	context.Context
	timing     *accesslog.Timing
	places     *Places
	ahead      *Places
	placed     bool
	done       chan struct{}
	stopParent func() bool

	mu     sync.Mutex
	err    error
	bounds Bounds
	began  time.Time
	timer  *time.Timer
}

func newWait(ctx context.Context, timing *accesslog.Timing) *Wait {
	w := &Wait{Context: ctx, timing: timing, done: make(chan struct{})}
	if err := ctx.Err(); err != nil {
		w.finish(err)
	}
	w.stopParent = context.AfterFunc(ctx, func() { w.finish(ctx.Err()) })
	return w
}

// Begin starts a wait of the request whose line timing is, under bounds, at the pool whose places are
// places. It returns once the request has its place, or once the wait has ended without one. End ends
// the wait. ahead is nil, or the places of another pool that the request goes to next: a new request
// is let in only while that pool has room too, so that it does not start and then wait there.
func Begin(ctx context.Context, timing *accesslog.Timing, bounds Bounds, places, ahead *Places) *Wait {
	w := newWait(ctx, timing)
	w.places, w.ahead = places, ahead
	w.begin(bounds, time.Now())
	w.enter()
	return w
}

// End ends the wait. connected reports whether it got its connection. The places it returns then are
// those that the caller gives one back to once the connection goes back (Places.GiveBack).
func (w *Wait) End(connected bool) *Places {
	w.end(connected)
	w.stopParent()
	if connected {
		w.timing.NoteStart()
	}
	if !w.placed {
		return nil
	}
	w.placed = false
	if connected {
		return w.places
	}
	w.places.GiveBack()
	return nil
}

func (w *Wait) enter() {
	if w.Err() != nil {
		return
	}
	if w.timing.Started() || w.timing.Unbounded() {
		w.places.take()
		w.placed = true
		return
	}
	var stood bool
	if w.placed, stood = w.awaitPlaces(); w.placed && stood {
		w.leaveLine()
	}
}

// awaitPlaces gets a new request its place once the pool ahead has room too. It keeps no place at the
// pool ahead, and none here while it stands in line there, so neither pool counts a request that is
// elsewhere.
func (w *Wait) awaitPlaces() (got, stood bool) {
	started := w.timing.StartCame()
	for {
		got, inLine := w.places.await(started, w.done)
		stood = stood || inLine
		if !got || w.ahead == nil || w.timing.Started() || w.ahead.hasRoom() {
			return got, stood
		}
		w.places.GiveBack()
		stood = true
		if room, _ := w.ahead.await(started, w.done); !room {
			return false, stood
		}
		w.ahead.GiveBack()
	}
}

// leaveLine gives a request that stood in line at least half its first bound for the connection
// itself: the line serves the one that has waited longest, whose bound has all but passed.
func (w *Wait) leaveLine() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer != nil && w.err == nil {
		w.timer.Reset(max(w.bounds.First/2, time.Until(w.began.Add(w.bounds.First))))
	}
}

// started reports whether the request has had a connection of its own. A wait that joined a shared
// read has started once that read has had one.
func (w *Wait) started() bool {
	if w.places != nil {
		return w.timing.Started()
	}
	return w.timing.Connected()
}

// Done is closed when the wait's parent ends or the wait is refused.
func (w *Wait) Done() <-chan struct{} { return w.done }

// Err is the parent's error where the parent ended, a *RefusedError where the wait was refused, and
// nil before either.
func (w *Wait) Err() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}

func (w *Wait) begin(bounds Bounds, began time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return
	}
	if before := refusedBefore(w, w.timing); before != nil {
		w.refuseLocked(before.Later)
		return
	}
	if w.refusedForTest() {
		w.refuseLocked(w.started())
		return
	}
	w.bounds, w.began = bounds, began
	left := bounds.Later
	if !w.started() && !w.timing.Unbounded() {
		left = bounds.First - w.timing.UnconnectedWait()
	}
	if left <= 0 {
		w.refuseLocked(false)
		return
	}
	w.timer = time.AfterFunc(left-time.Since(began), w.expire)
}

func (w *Wait) connect() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.noteWaitedLocked()
	w.timing.NoteConnection()
}

func (w *Wait) noteWaitedLocked() {
	switch {
	case w.began.IsZero() || w.timing.Unbounded():
	case w.started():
		w.timing.AddLaterWait(time.Since(w.began))
	default:
		w.timing.AddUnconnectedWait(time.Since(w.began))
	}
}

func (w *Wait) unbound() { w.timing.Unbound() }

func (w *Wait) wasRefused() bool {
	_, refused := Refused(w.Err())
	return refused
}

func (w *Wait) end(connected bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	w.noteWaitedLocked()
	if connected {
		w.timing.NoteConnection()
	}
	w.began = time.Time{}
}

func (w *Wait) expire() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer == nil || w.err != nil {
		return
	}
	if w.timing.Unbounded() {
		w.timer.Reset(w.bounds.Later)
		return
	}
	started := w.started()
	if left := w.bounds.Later - time.Since(w.began); started && left > 0 {
		w.timer.Reset(left)
		return
	}
	w.refuseLocked(started)
}

func (w *Wait) finish(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.finishLocked(err)
}

func (w *Wait) refuseLocked(later bool) {
	refused := &RefusedError{Later: later}
	w.finishLocked(refused)
	noteRefused(w, w.timing, refused)
}

func apartOf(ctx context.Context) *accesslog.Timing {
	apart, _ := ctx.Value(apartKey{}).(*accesslog.Timing)
	return apart
}

// RefusedBefore is the refusal that the next wait under ctx would get at once because an earlier one
// was refused, or nil where none was, or where the request's waits have no bound any more. It says what
// the first refusal said, or that the request has begun where another of its reads got a connection since.
func RefusedBefore(ctx context.Context) error {
	if refused := refusedBefore(ctx, accesslog.TimingOf(ctx)); refused != nil {
		return refused
	}
	return nil
}

func refusedBefore(ctx context.Context, timing *accesslog.Timing) *RefusedError {
	first := timing.RefusedWait()
	if apart := apartOf(ctx); apart != nil {
		first = apart.RefusedWait()
	}
	if first == "" || timing.Unbounded() {
		return nil
	}
	return &RefusedError{Later: first == accesslog.LaterWait || timing.Started()}
}

func (w *Wait) finishLocked(err error) {
	if w.err != nil {
		return
	}
	w.err = err
	if w.timer != nil {
		w.timer.Stop()
	}
	close(w.done)
}

// Shared is a read that several requests wait on, which runs on a context of its own (Carry). Its
// waits for a connection have no bound, whoever began it: each request that joins it (Join) runs its
// own bound while the read waits, and has had a connection once the read has. A read that itself
// joins another passes the other's waits on to the requests that joined it.
type Shared struct {
	mu        sync.Mutex
	waiting   int
	bounds    Bounds
	connected bool
	unbounded bool
	joined    []*member
	refused   bool
	stop      context.CancelCauseFunc
	stopped   bool
}

type member struct{ joiner }

type joiner interface {
	begin(bounds Bounds, began time.Time)
	connect()
	end(connected bool)
	unbound()
	wasRefused() bool
}

type unlimited struct{}

func (unlimited) begin(Bounds, time.Time) {}
func (unlimited) connect()                {}
func (unlimited) end(bool)                {}
func (unlimited) unbound()                {}
func (unlimited) wasRefused() bool        { return false }

type sharedKey struct{}

// Carry is ctx carrying the read, for the statements that it sends.
func (s *Shared) Carry(ctx context.Context) context.Context {
	return context.WithValue(ctx, sharedKey{}, s)
}

// SharedOf is the read whose context ctx is, or nil.
func SharedOf(ctx context.Context) *Shared {
	shared, _ := ctx.Value(sharedKey{}).(*Shared)
	return shared
}

// Unbound ends the bound on every wait of the request of ctx, as a commit of its own does: a write at
// another service calls it once that service did or may have done it, and the renewal of a credential
// once the issuer has answered, so that the new token is stored. Where ctx is a shared read's, it does
// so for each request that joined the read, or joins it later.
func Unbound(ctx context.Context) {
	if shared := SharedOf(ctx); shared != nil {
		shared.unbound()
	} else {
		accesslog.TimingOf(ctx).Unbound()
	}
}

func (s *Shared) unbound() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopUnwantedLocked(); s.stopped {
		return
	}
	s.unbounded = true
	for _, j := range s.joined {
		j.unbound()
	}
}

// WhileWanted is ctx for a shared read until done is called. It ends, with a *RefusedError as its cause
// (EndedOnRefusal), where each request that still waits for the read was refused and the read has sent no
// write: each was told that it stored nothing. A request whose client left ends nothing. A Group begins
// another read for a request that comes after that. A later call takes the place of an earlier one.
func WhileWanted(ctx context.Context) (wanted context.Context, done context.CancelFunc) {
	wanted, stop := context.WithCancelCause(ctx)
	shared := SharedOf(ctx)
	if shared == nil {
		return wanted, func() { stop(nil) }
	}
	shared.stopWith(stop)
	return wanted, func() {
		shared.stopWith(nil)
		stop(nil)
	}
}

func (s *Shared) stopWith(stop context.CancelCauseFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopUnwantedLocked()
	s.stop = stop
	s.stopUnwantedLocked()
}

func (s *Shared) stopUnwantedLocked() {
	if s.stop == nil || s.stopped || s.unbounded || !s.allRefusedLocked() {
		return
	}
	s.stopped = true
	s.stop(&RefusedError{Later: s.connected})
}

func (s *Shared) wasRefused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.allRefusedLocked()
}

func (s *Shared) allRefusedLocked() bool {
	if len(s.joined) == 0 {
		return s.refused
	}
	return !slices.ContainsFunc(s.joined, func(j *member) bool { return !j.wasRefused() })
}

// Begin notes that the read waits for a connection of a pool whose requests wait under bounds.
func (s *Shared) Begin(bounds Bounds) { s.begin(bounds, time.Now()) }

func (s *Shared) begin(bounds Bounds, began time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waiting++
	if s.waiting > 1 {
		return
	}
	s.bounds = bounds
	for _, j := range s.joined {
		j.begin(bounds, began)
	}
}

// End notes that a wait that Begin noted has ended. connected reports whether it got its connection.
func (s *Shared) End(connected bool) { s.end(connected) }

func (s *Shared) end(connected bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waiting--
	s.connected = s.connected || connected
	for _, j := range s.joined {
		if s.waiting == 0 {
			j.end(s.connected)
		} else if connected {
			j.connect()
		}
	}
}

// Connected notes that the read has a connection of a pool on which no request's wait has a bound.
func (s *Shared) Connected() { s.connect() }

func (s *Shared) connect() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.connected = true
	for _, j := range s.joined {
		j.connect()
	}
}

// Join is the context on which the caller of ctx waits for the read. It ends with ctx, or with a
// *RefusedError once the bound of the request of ctx for the read's wait has passed. It is ctx itself
// where ctx carries no request's line, or is the context of another shared read, whose own joined
// requests have the bounds. leave ends the join.
func (s *Shared) Join(ctx context.Context) (joined context.Context, leave func()) {
	joined, leave, _ = s.join(ctx)
	return joined, leave
}

func (s *Shared) join(ctx context.Context) (joined context.Context, leave func(), open bool) {
	if outer := SharedOf(ctx); outer != nil {
		leave, open = s.add(outer)
		return ctx, leave, open
	}
	timing := accesslog.TimingOf(ctx)
	if timing == nil {
		leave, open = s.add(unlimited{})
		return ctx, leave, open
	}
	w := newWait(ctx, timing)
	remove, open := s.add(w)
	return w, func() {
		remove()
		w.End(false)
	}, open
}

func (s *Shared) add(waiter joiner) (remove func(), open bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return func() {}, false
	}
	j := &member{waiter}
	s.joined = append(s.joined, j)
	if s.unbounded {
		j.unbound()
	}
	if s.connected {
		j.connect()
	}
	if s.waiting > 0 {
		j.begin(s.bounds, time.Now())
	}
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.refused = j.wasRefused()
		s.joined = slices.DeleteFunc(s.joined, func(other *member) bool { return other == j })
		if s.waiting > 0 {
			j.end(false)
		}
		s.stopUnwantedLocked()
	}), true
}

// NoteOutsideCall notes that the request of ctx calls another service (accesslog.NoteOutsideCall), for a
// package that may not import accesslog.
func NoteOutsideCall(ctx context.Context) { accesslog.NoteOutsideCall(ctx) }

// Group is a singleflight.Group whose calls are shared reads. The zero value is ready.
type Group struct {
	mu    sync.Mutex
	calls singleflight.Group
	reads map[string]*Shared
}

// DoChan runs read once for the callers that ask for key while it runs, on ctx without its end, and
// joins the caller of ctx to it (Shared.Join). The caller waits for answers or for the end of joined,
// and then calls leave. The read ends early where nobody wants it any more (WhileWanted). One that calls
// another service whose answer must be kept calls WhileWanted itself, and its done before that call.
func (g *Group) DoChan(ctx context.Context, key string, read func(context.Context) (any, error)) (answers <-chan singleflight.Result, joined context.Context, leave func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	shared, open := g.reads[key], false
	if shared != nil {
		if joined, leave, open = shared.join(ctx); !open {
			leave()
			g.forgetLocked(key, shared)
		}
	}
	if !open {
		shared = &Shared{}
		if g.reads == nil {
			g.reads = make(map[string]*Shared)
		}
		g.reads[key] = shared
		joined, leave = shared.Join(ctx)
	}
	answers = g.calls.DoChan(key, func() (any, error) {
		defer g.forget(key, shared)
		wanted, done := WhileWanted(shared.Carry(context.WithoutCancel(ctx)))
		defer done()
		answer, err := read(wanted)
		if refused := EndedOnRefusal(wanted); err != nil && refused != nil {
			err = refused
		}
		return answer, err
	})
	return answers, joined, leave
}

func (g *Group) forget(key string, shared *Shared) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.forgetLocked(key, shared)
}

func (g *Group) forgetLocked(key string, shared *Shared) {
	if g.reads[key] == shared {
		delete(g.reads, key)
		g.calls.Forget(key)
	}
}
