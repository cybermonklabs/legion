package redeliver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// callsKey is the key of the hook's hourly call allowance (callWindow).
const callsKey = "calls"

// defaultHourlyCalls is how many requests the sweeps of one hook send GitHub in any 60 minutes, at
// most, listing pages and redelivery requests together (Sweeper.HourlyCalls). Without it one
// sweeper could send up to 9,600 in one hour: 600 listing pages a sweep (defaultListingPages),
// paced 200 ms apart by the listener, and a sweep 108 to 120 seconds after the one before (Run).
const defaultHourlyCalls = 450

// callsGrant is how many calls a sweep takes from the allowance at a time, before it sends the
// first of them, so a sweep writes the allowance once for each callsGrant requests and once more to
// hand back what it did not send.
const callsGrant = 25

// The calls charged to a minute of the bucket's clock count until the minute after it ends, then
// callsCount and callsSlack more: callsLive after the minute begins (callMinute.frees). A call goes
// out within callSend of the reading of the bucket's clock that charged it to its minute
// (sweepRun.permit), and callSend is shorter than a minute, so it goes out before the minute after
// its own ends; that reading is never later than the bucket's clock, and at most callsRead earlier
// (readBucketClock). So each call counts at least callsCount after it went out.
const (
	callsCount = time.Hour
	callsSlack = 10 * time.Second
	callsLive  = 2*time.Minute + callsCount + callsSlack
)

// expiringWithin is how near its expiry a due delivery is asked for before the others
// (sweepRun.requestDue), and its calls are last calls, which may take the floors of the other
// calls and the reserve (Sweeper.callRoom). A delivery not asked for may wait until the calls
// charged by now free, up to callsLive later, and then for the next sweep, up to Interval after, so
// one GitHub keeps no longer than both may expire before the allowance has a call for it again.
// The slow schedule of a refusal ends this near the delivery's expiry too (refusedUntil).
const expiringWithin = callsLive + Interval

// callSend is the longest a GitHub call of a sweep may take, from before it asks the allowance for
// its permit to the last send under it (Sweeper.callContext): a call whose permit comes later sends
// nothing, and the transport sends nothing once the call's context ends.
const callSend = 30 * time.Second

// callsRead is the longest a sweep may take to read the bucket's clock: a read that takes longer
// leaves that clock too uncertain, and the sweep sends GitHub nothing.
const callsRead = 5 * time.Second

// The reasons a sweep stopped at the hook's hourly call allowance (Report.AllowanceStop).
const (
	// AllowanceSpent: the allowance holds no call; the sweep sent GitHub nothing more.
	AllowanceSpent = "spent"
	// AllowanceUnread: the bucket did not read or write the allowance, or the sweep could not read
	// the bucket's clock, or the allowance granted a call too late for it to go out (callSend); the
	// sweep sent GitHub nothing more.
	AllowanceUnread = "unread"
	// AllowanceListing: the listing of failed attempts had no room left in the allowance, past the
	// floors of the other calls and the reserve (Sweeper.callRoom); the sweep went on asking for
	// redeliveries.
	AllowanceListing = "listing"
	// AllowanceReadBack: the read-back of OK attempts had no room left in the allowance
	// (Sweeper.callRoom); the sweep went on listing failed attempts and asking for redeliveries.
	AllowanceReadBack = "read_back"
	// AllowanceRequests: the redelivery requests had no room left in the allowance, past the floors
	// of the pages and the reserve (Sweeper.callRoom); the sweep went on asking for the deliveries
	// near their expiry (lastRequestCall).
	AllowanceRequests = "requests"
)

// callKind is what a call of a sweep is for, which sets how much of the hook's hourly allowance it
// may take (Sweeper.callRoom). Each kind takes its calls from its own pool (sweepRun.pools), and the
// allowance counts the pages of failed and of OK attempts apart (callMinute).
type callKind uint8

const (
	// requestCall is a redelivery request.
	requestCall callKind = iota
	// listingCall is a page of failed attempts.
	listingCall
	// readBackCall is a page of OK attempts.
	readBackCall
	// lastRequestCall is a redelivery request for a delivery GitHub keeps no longer than
	// expiringWithin more, and lastReadBackCall a page of OK attempts that such a delivery, due,
	// waits for (sweepRun.awaited): the last calls, which may take what the other calls must leave
	// (Sweeper.callRoom). The allowance counts them as requests and as pages of OK attempts
	// (callKind.counted).
	lastRequestCall
	lastReadBackCall
	callKinds
)

// counted is the kind the allowance counts a call of kind as (callMinute).
func (k callKind) counted() callKind {
	switch k {
	case lastRequestCall:
		return requestCall
	case lastReadBackCall:
		return readBackCall
	}
	return k
}

// errCallsSpent refuses a call once the hook's hourly allowance holds none.
var errCallsSpent = errors.New("the hook's hourly call allowance is spent")

// errListingShare refuses a page of failed attempts, errReadBackShare a page of OK attempts and
// errRequestsShare a redelivery request, once the allowance has no room left for the call's kind
// (Sweeper.callRoom).
var (
	errListingShare  = errors.New("the listing of failed attempts used its share of the hook's hourly call allowance")
	errReadBackShare = errors.New("the read-back of OK attempts used its share of the hook's hourly call allowance")
	errRequestsShare = errors.New("the redelivery requests used their share of the hook's hourly call allowance")
)

// callsUnread refuses a call when the bucket did not read or write the allowance, or the sweep
// could not read the bucket's clock, or the allowance granted the call too late for it to go out.
type callsUnread struct{ err error }

func (e *callsUnread) Error() string {
	return "the hook's hourly call allowance not read or written: " + e.err.Error()
}

func (e *callsUnread) Unwrap() error { return e.err }

// callsRefused reports whether err is the allowance's refusal of a call (sweepRun.permit), which
// sent nothing: the GitHub client answers the permit's error.
func callsRefused(err error) bool {
	var unread *callsUnread
	return errors.Is(err, errCallsSpent) || errors.Is(err, errListingShare) || errors.Is(err, errReadBackShare) ||
		errors.Is(err, errRequestsShare) || errors.As(err, &unread)
}

// callWindow is the hook's allowance in the bucket: the calls the hook's sweeps took in each minute
// whose calls still count, oldest first. A minute is a minute of the bucket's clock, and its calls
// count until callsLive after it begins (callMinute.frees), so no 60 minutes hold more calls than
// the allowance, whichever sweeper sent them: the next holder of the lease reads the same window,
// by the same clock.
type callWindow struct {
	Minutes []callMinute `json:"minutes,omitempty"`
}

// callMinute is the calls charged to the minute At: Calls of every kind, of which Listing were
// pages of failed attempts and ReadBack pages of OK attempts, and the rest redelivery requests.
type callMinute struct {
	At       time.Time `json:"at"`
	Calls    int       `json:"calls"`
	Listing  int       `json:"listing,omitempty"`
	ReadBack int       `json:"read_back,omitempty"`
}

// of is how many of the minute's calls are of kind.
func (m callMinute) of(kind callKind) int {
	switch kind.counted() {
	case listingCall:
		return m.Listing
	case readBackCall:
		return m.ReadBack
	}
	return m.Calls - m.Listing - m.ReadBack
}

// live is the window at now: without the minutes whose calls no longer count, or that hold none.
func (w callWindow) live(now time.Time) callWindow {
	w.Minutes = slices.DeleteFunc(slices.Clone(w.Minutes), func(m callMinute) bool {
		return m.Calls <= 0 || !now.Before(m.frees())
	})
	return w
}

func (m callMinute) frees() time.Time { return m.At.Add(callsLive) }

func (w callWindow) spent() int {
	n := 0
	for _, m := range w.Minutes {
		n += m.Calls
	}
	return n
}

// frees is when the oldest minute's calls stop counting, the zero time for a window with none.
func (w callWindow) frees() time.Time {
	if len(w.Minutes) == 0 {
		return time.Time{}
	}
	return w.Minutes[0].frees()
}

// spentOn is how many of the window's calls are of kind.
func (w callWindow) spentOn(kind callKind) int {
	n := 0
	for _, m := range w.Minutes {
		n += m.of(kind)
	}
	return n
}

// add counts n more calls of kind in minute, or n fewer for n below zero.
func (w callWindow) add(minute time.Time, kind callKind, n int) callWindow {
	w.Minutes = slices.Clone(w.Minutes)
	i, found := slices.BinarySearchFunc(w.Minutes, minute, func(m callMinute, at time.Time) int { return m.At.Compare(at) })
	if !found {
		w.Minutes = slices.Insert(w.Minutes, i, callMinute{At: minute})
	}
	m := &w.Minutes[i]
	m.Calls += n
	switch kind.counted() {
	case listingCall:
		m.Listing += n
	case readBackCall:
		m.ReadBack += n
	}
	return w
}

// callsIn is how many calls of kind the window counts in minute.
func (w callWindow) callsIn(minute time.Time, kind callKind) int {
	for _, m := range w.Minutes {
		if m.At.Equal(minute) {
			return m.of(kind)
		}
	}
	return 0
}

func callMinuteOf(now time.Time) time.Time { return now.UTC().Truncate(time.Minute) }

func (s *Sweeper) hourlyCalls() int {
	if s.HourlyCalls > 0 {
		return s.HourlyCalls
	}
	return defaultHourlyCalls
}

// callFloor is a tenth of the allowance, 45 calls of 450: each of the listing of failed attempts,
// the read-back of OK attempts and the redelivery requests keeps a floor of callFloor calls of every
// hour, whatever the other two send, unless last calls took it. callReserve is a fifth, 90 calls of 450, the reserve: no call
// of the three takes it, and only the last calls may (Sweeper.callRoom).
func (s *Sweeper) callFloor() int { return s.hourlyCalls() / 10 }

func (s *Sweeper) callReserve() int { return s.hourlyCalls() / 5 }

// callRoom is how many more calls of kind the window has room for. A call of the listing, the
// read-back or the requests leaves room for the reserve (callReserve) and for what the other two
// have yet to spend of their floors (callFloor), so until a last call takes some of them the window
// has room for the reserve and for every floor not yet spent: each of the three may take its floor
// whatever the others sent, and what the reserve and the floors of the others leave besides, at
// most 270 calls of 450 of its own, and the three together at most 360. A last
// call, a page of OK attempts read back for a delivery near its expiry or the request for one, may
// take any call the window has room for, the floors and the reserve with the rest: no share stops
// it while the hour has room.
func (s *Sweeper) callRoom(w callWindow, kind callKind) int {
	floor := s.callFloor()
	unspent := func(k callKind) int { return max(0, floor-w.spentOn(k)) }
	room := s.hourlyCalls() - w.spent()
	if kind == lastRequestCall || kind == lastReadBackCall {
		return room
	}
	room -= s.callReserve()
	for _, other := range [...]callKind{requestCall, listingCall, readBackCall} {
		if other != kind {
			room -= unspent(other)
		}
	}
	return room
}

// takeCalls charges calls of kind to the minute of now, the run's reading of the bucket's clock
// (sweepRun.bucketNow), by compare-and-set (updateState). Holding unsent calls of kind taken for an
// earlier minute the window still counts, it moves them to now's minute; else it takes up to
// callsGrant, as many as the kind has room for (callRoom). In the same write it hands back the
// calls the run holds for the other kinds and did not send, so calls one kind took and does not
// send keep no other kind from the allowance. It answers how many calls of kind the run holds for
// now's minute, none once the kind has no room, and the window at now.
func (s *Sweeper) takeCalls(now time.Time, pools *[callKinds]callPool, kind callKind) (int, callWindow, error) {
	minute := callMinuteOf(now)
	held := pools[kind]
	taken := 0
	window, err := updateState(s, callsKey, "call allowance", func(current callWindow) (callWindow, bool) {
		current = current.live(now)
		handed := false
		for other, pool := range pools {
			if k := callKind(other); k != kind && pool.calls > 0 && current.callsIn(pool.at, k) >= pool.calls {
				current, handed = current.add(pool.at, k, -pool.calls).live(now), true
			}
		}
		if held.calls > 0 && current.callsIn(held.at, kind) >= held.calls {
			taken = held.calls
			return current.add(held.at, kind, -held.calls).add(minute, kind, held.calls).live(now), true
		}
		taken = max(0, min(callsGrant, s.callRoom(current, kind)))
		if taken == 0 {
			return current, handed
		}
		return current.add(minute, kind, taken), true
	})
	if err != nil {
		return 0, callWindow{}, err
	}
	for other := range pools {
		if callKind(other) != kind {
			pools[other].calls = 0
		}
	}
	return taken, window.live(now), nil
}

// handBackCalls gives back to the allowance the calls of kind a sweep took for minute and did not
// send. It frees no other minute's calls, as it reads no clock. A hand-back the bucket refuses
// leaves those calls counted until their minute frees them: the allowance only ever counts more
// calls than the sweeps sent.
func (s *Sweeper) handBackCalls(minute time.Time, kind callKind, unsent int) {
	if unsent == 0 {
		return
	}
	if _, err := updateState(s, callsKey, "call allowance", func(current callWindow) (callWindow, bool) {
		if current.callsIn(minute, kind) < unsent {
			// The minute's calls no longer count: there is nothing to give back.
			return current, false
		}
		// The zero time frees no minute: live drops only the minutes left with no calls.
		return current.add(minute, kind, -unsent).live(time.Time{}), true
	}); err != nil {
		s.Logger.Warn("webhook redelivery calls not handed back to the hourly allowance; they count until their minute frees them",
			append(s.hookAttrs(), "calls", unsent, "minute", minute.Format(time.RFC3339), "error", bucketErr(err))...)
	}
}

// bucketStamp reads the bucket's clock: the stamp its stream's leader put on the newest write of
// the allowance, which is the run's own write or a later one (readBucketClock).
func (s *Sweeper) bucketStamp(ctx context.Context) (time.Time, error) {
	if s.bucketStamped != nil {
		return s.bucketStamped(), nil
	}
	ctx, cancel := context.WithTimeout(ctx, callsRead)
	defer cancel()
	entry, err := s.state.NewestFromLeader(ctx, s.key(callsKey))
	if err != nil {
		return time.Time{}, fmt.Errorf("read the stamp of the call allowance from its stream's leader: %w", bucketErr(err))
	}
	return entry.Created(), nil
}

// callPool is the calls a run took from the allowance and has not sent, charged to the minute at.
type callPool struct {
	calls int
	at    time.Time
}

// bucketNow is the run's reading of the bucket's clock: the stamp readBucketClock last read, moved
// on by the time the run's own clock measured since, by its monotonic reading where it has one
// (time.Time.Sub), so a step of the wall clock does not move it. It is never later than the
// bucket's clock, and at most callsRead earlier, while the two clocks run at the same rate.
func (r *sweepRun) bucketNow() time.Time {
	return r.clockStamp.Add(r.s.clock().Now().Sub(r.clockAt)).UTC()
}

// readBucketClock reads the bucket's clock: it writes the allowance back as it is and reads the
// stamp of that write, or of a later one, at read. The stamp is no later than the bucket's clock at
// read, so the run's reading of that clock (bucketNow) is never ahead of it, and is at most the
// read's time behind it. The run reads it again before each take of calls (ensure), so a reading
// that went wrong since, as when the run's wall clock stepped or the stream's leader changed, frees
// and charges no call.
func (r *sweepRun) readBucketClock() error {
	asked := r.s.clock().Now()
	if _, err := updateState(r.s, callsKey, "call allowance", func(current callWindow) (callWindow, bool) { return current, true }); err != nil {
		return err
	}
	stamp, err := r.s.bucketStamp(r.ctx)
	read := r.s.clock().Now()
	if err != nil {
		return err
	}
	if took := read.Sub(asked); took > callsRead {
		return fmt.Errorf("the bucket's clock took %s to read, longer than %s", took, callsRead)
	}
	r.clockStamp, r.clockAt = stamp, read
	return nil
}

// ensure makes sure the run holds a call of kind charged to the minute it is in by the bucket's
// clock: it reads the bucket's clock again (readBucketClock) and takes callsGrant more from the
// hook's allowance, or, as the minute turns, moves the calls the run holds to the new minute. The
// calls of each kind come from their own pool and take the allowance only as far as the kind has
// room (Sweeper.callRoom). The answer is why the run may not send the call, nil when it may.
//
// Once the allowance is spent, or the bucket cannot read or write it, or its clock, the run sends
// GitHub nothing more and is not complete, so the next sweep takes up where it stopped: a cut-short
// listing keeps its progress, and a delivery not asked for stays due in the index. Once a kind has
// no room left while the allowance holds calls, the run sends no more calls of that kind and is not
// complete, and goes on with the others.
func (r *sweepRun) ensure(kind callKind) error {
	if r.callsOut != nil {
		return r.callsOut
	}
	if r.shareUsed[kind] {
		return shareRefusal(kind)
	}
	pool := &r.pools[kind]
	if pool.calls > 0 && callMinuteOf(r.bucketNow()).Equal(pool.at) {
		return nil
	}
	if r.clockAt.IsZero() {
		if err := r.readBucketClock(); err != nil {
			return r.stopCalls(&callsUnread{err: err}, callWindow{})
		}
	}
	now := r.bucketNow()
	minute := callMinuteOf(now)
	if pool.calls > 0 && minute.Equal(pool.at) {
		return nil
	}
	taken, window, err := r.s.takeCalls(now, &r.pools, kind)
	if err != nil {
		return r.stopCalls(&callsUnread{err: err}, callWindow{})
	}
	if taken == 0 {
		if window.spent() < r.s.hourlyCalls() {
			return r.shareUsedUp(kind, window)
		}
		return r.stopCalls(errCallsSpent, window)
	}
	pool.calls, pool.at = taken, minute
	return nil
}

func shareRefusal(kind callKind) error {
	switch kind.counted() {
	case readBackCall:
		return errReadBackShare
	case requestCall:
		return errRequestsShare
	}
	return errListingShare
}

// shareUsedUp ends the run's calls of kind, which has no room left in the allowance
// (Sweeper.callRoom), and says so in an INFO line: the run goes on with the calls of the other
// kinds.
func (r *sweepRun) shareUsedUp(kind callKind, window callWindow) error {
	r.shareUsed[kind], r.report.Complete = true, false
	stop, said := AllowanceListing, "webhook redelivery listing of failed attempts stopped at its share of the hook's hourly call allowance; the sweep goes on asking for redeliveries, and a later sweep lists on once calls free"
	switch kind.counted() {
	case readBackCall:
		stop, said = AllowanceReadBack, "webhook redelivery read-back of OK attempts stopped at its share of the hook's hourly call allowance; the sweep goes on asking for redeliveries, and a later sweep reads on once calls free"
	case requestCall:
		stop, said = AllowanceRequests, "webhook redelivery requests stopped at their share of the hook's hourly call allowance; the sweep goes on asking for the deliveries near their expiry, and a later sweep asks for the others once calls free"
	}
	if r.report.AllowanceStop == "" {
		r.report.AllowanceStop = stop
	}
	r.s.Logger.Info(said, append(r.s.hookAttrs(), "floor", r.s.callFloor(), "kind_spent", window.spentOn(kind), "reserve", r.s.callReserve(), "allowance", r.s.hourlyCalls(), "spent", window.spent(), "frees_at", window.frees().Format(time.RFC3339))...)
	return shareRefusal(kind)
}

// stopCalls ends the run's calls for why, errCallsSpent or a *callsUnread, and says so.
func (r *sweepRun) stopCalls(why error, window callWindow) error {
	r.callsOut, r.report.Complete = why, false
	var unread *callsUnread
	if errors.As(why, &unread) {
		r.report.AllowanceStop = AllowanceUnread
		r.s.Logger.Warn("webhook redelivery hourly call allowance not read or written; the sweep sends GitHub nothing more and the next sweep takes up where it stopped",
			append(r.s.hookAttrs(), "error", bucketErr(unread.err))...)
		return why
	}
	r.report.AllowanceStop = AllowanceSpent
	r.s.Logger.Warn("webhook redelivery sweep stopped at the hook's hourly call allowance; a later sweep takes up where it stopped once calls free",
		append(r.s.hookAttrs(), "allowance", r.s.hourlyCalls(), "spent", window.spent(), "frees_at", window.frees().Format(time.RFC3339))...)
	return why
}

// mayCall reports whether the run may send GitHub one more call of kind under the hook's hourly
// allowance (ensure).
func (r *sweepRun) mayCall(kind callKind) bool { return r.ensure(kind) == nil }

// mayRequest is mayCall for a redelivery request (Sweeper.decide), a last call (lastRequestCall)
// for a delivery near its expiry: it answers ctx with the permit of the request's kind, and whether
// the run may send the request.
func (r *sweepRun) mayRequest(ctx context.Context, last bool) (context.Context, bool) {
	kind := requestCall
	if last {
		kind = lastRequestCall
		ctx = githubapp.WithRESTRequestPermit(ctx, r.permit(kind))
	}
	return ctx, r.mayCall(kind)
}

// callBegan is the key of the time a GitHub call of a sweep began, by the sweeper's clock, on the
// call's context (Sweeper.callContext).
type callBegan struct{}

// callContext is ctx for one GitHub call of a sweep, made before the call asks for its permit: it
// ends callSend later, and carries the time the call began by the sweeper's clock, which the
// permit reads (sweepRun.permit).
func (s *Sweeper) callContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithValue(ctx, callBegan{}, s.clock().Now()), callSend)
}

// permit is the run's GitHub REST permit for the calls of kind (githubapp.WithRESTRequestPermit),
// which the client asks for before each send of a call: its first, a redirect, a retry, and a send
// net/http makes again. Each spends one call charged to the minute the run's reading of the
// bucket's clock is in (ensure), and one the allowance refuses goes out not at all. A permit the
// allowance grants callSend or more after the call began (Sweeper.callContext), as when the
// bucket was slow to take the calls, leaves the call unsent and the run sending nothing more: a send
// that late could go out after the minute after its own, which its call no longer covers.
func (r *sweepRun) permit(kind callKind) func(context.Context) error {
	return func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := r.ensure(kind); err != nil {
			return err
		}
		if began, ok := ctx.Value(callBegan{}).(time.Time); ok {
			if took := r.s.clock().Now().Sub(began); took >= callSend {
				return r.stopCalls(&callsUnread{err: fmt.Errorf("the allowance granted a call %s after it began, not within %s", took, callSend)}, callWindow{})
			}
		}
		r.pools[kind].calls--
		return nil
	}
}

// settleCalls hands back what the run took from the allowance and did not send (handBackCalls).
func (r *sweepRun) settleCalls() {
	for kind := range r.pools {
		pool := &r.pools[kind]
		if pool.calls > 0 {
			r.s.handBackCalls(pool.at, callKind(kind), pool.calls)
		}
		pool.calls = 0
	}
}
