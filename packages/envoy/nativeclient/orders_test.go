package nativeclient_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

const (
	orderTaken  = "another session takes the role"
	orderFreed  = "it lets the role go"
	orderAnswer = "the oldest answer arrives"
	orderNewest = "the newest answer arrives"
	orderBreak  = "the connection breaks"
	orderLost   = "the leases are lost"
	orderNever  = "the oldest answer never arrives"
	orderLate   = "the oldest slow request arrives and is answered"
	orderPass   = "a heartbeat passes"
	orderThird  = "a third session takes the role"
	orderTwin   = "another process of the session takes the role"
	orderWait   = "six seconds pass"

	startHeld      = "the session holds the role"
	startReconnect = "its claim on a new connection is open"
	startFirst     = "its first claim is open"
	startFree      = "nobody has the role"
	startOther     = "another session has the role"
	startLost      = "the leases are lost"
	startLostAnew  = "the leases are lost, and its claim on a new connection is open"

	startSlow      = "a claim for the role that it holds is slow on its way, and the answer to its repeat is slow"
	startSlowForce = "a claim is slow on its way, and so is the answer to the look before a claim by force"
	startSlowTry   = "the last try of a claim is slow on its way, and so is the answer to a heartbeat's look"
	startSlowLook  = "the look after a loss is slow on its way, and so is the answer to the one after a claim by force"
	startSlowWin   = "the look after a loss is slow on its way, and so is the answer to a claim by force that has won"

	startWaits     = "a claim was told to wait, and the host claims by force since"
	startOld       = "the role is lost, and each look is answered as if the session still had it"
	startOwnName   = "the leases are lost, and each claim is refused in the name of this session and process"
	startPending   = "another process of the session has the role, and the last try of a claim is slow on its way"
	startUnclaimed = "the leases are lost, and the last try of the claim after that is slow on its way"
	startCrossed   = "another session has the role, and the last try of a claim is overtaken by a look"
)

type lateAnswer struct {
	raw     []byte
	arrives chan struct{}
	over    atomic.Bool
	asks    request
	isSlow  bool
}

func (a *lateAnswer) Answer(ctx context.Context) ([]byte, error) {
	select {
	case <-a.arrives:
		return a.raw, nil
	case <-ctx.Done():
		a.over.Store(true)
		return nil, nativeclient.ErrNoAnswer
	}
}

type passage int

const (
	inTime passage = iota
	lateAnswered
	slowOnItsWay
	neverArrives
	toldToWait
)

type ordered struct {
	mu    sync.Mutex
	holds bool
	late  []*lateAnswer

	goes   func(q request) passage
	twists func(q request) []byte
	last   request
	how    passage
	raw    []byte
	judge  *judge
}

type orderedConnection struct {
	nativeclient.Connection
	o *ordered
}

type orderedAnswer struct {
	nativeclient.Pending
	o *ordered
	c *outgoing
}

func (a orderedAnswer) Answer(ctx context.Context) ([]byte, error) {
	raw, err := a.Pending.Answer(ctx)
	if err == nil {
		a.o.with(func() { a.o.judge.answered(time.Now(), a.c, raw) })
	}
	return raw, err
}

func (c orderedConnection) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	c.o.mu.Lock()
	defer c.o.mu.Unlock()
	c.o.last, c.o.how = request{}, inTime
	p, err := c.Connection.Send(subject, header, body, id)
	if err != nil || c.o.last.Verb == "" {
		return p, err
	}
	q := c.o.last
	goes := c.o.judge.goes(q.At, roleCall{verb: q.Verb, epoch: q.Epoch, mode: q.release.Mode, isHard: q.claim.Mode == native.RoleClaimModeHard, ifEpoch: q.claim.IfEpoch})
	if c.o.how == lateAnswered || c.o.how == slowOnItsWay {
		a := &lateAnswer{raw: c.o.raw, arrives: make(chan struct{}), asks: c.o.last, isSlow: c.o.how == slowOnItsWay}
		c.o.late, p = append(c.o.late, a), a
	}
	return orderedAnswer{p, c.o, goes}, nil
}

func (o *ordered) treats(s *service) func(q request, _ int) *treatment {
	return func(q request, _ int) *treatment {
		if q.Verb == native.HeartbeatVerb {
			o.judge.beats(q.At)
			return nil
		}
		o.last, o.raw = q, nil
		if o.twists != nil {
			o.raw = o.twists(q)
		}
		switch {
		case o.raw != nil:
			return &treatment{answer: o.raw}
		case o.goes != nil:
			o.how = o.goes(q)
		case o.holds:
			o.how = lateAnswered
		}
		switch o.how {
		case slowOnItsWay, neverArrives:
			return &treatment{loseRequest: true}
		case toldToWait:
			return &treatment{answer: unavailable(q.Verb, 2*time.Minute)}
		}
		o.raw = s.serve(q)
		return &treatment{answer: o.raw, loseRequest: o.how == lateAnswered}
	}
}

func (o *ordered) arrives(s *service) (one bool) {
	o.with(func() {
		at := slices.IndexFunc(o.late, func(a *lateAnswer) bool { return a.isSlow && !a.over.Load() })
		if one = at >= 0; !one {
			return
		}
		a := o.late[at]
		a.over.Store(true)
		s.with(func() { a.raw = s.serve(a.asks) })
		close(a.arrives)
	})
	return one
}

func (o *ordered) with(do func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	do()
}

func (o *ordered) ends(event string) (one bool) {
	o.with(func() {
		late := slices.DeleteFunc(slices.Clone(o.late), func(a *lateAnswer) bool { return a.isSlow || a.over.Load() })
		if one = len(late) > 0; !one {
			return
		}
		a := late[0]
		if event == orderNewest {
			a = late[len(late)-1]
		}
		a.over.Store(true)
		if event != orderNever {
			close(a.arrives)
		}
	})
	return one
}

func playOrder(t *testing.T, start string, order []string, mail bool) (wrong []string, seen *judge, played bool) {
	var roles []nativeclient.Role
	if start != startFree && start != startOther && start != startWaits {
		roles = append(roles, reviewer)
	}
	r, o := newRig(t, roles...), &ordered{judge: newJudge(holderName{mySession, myProcess}, time.Now(), len(roles) > 0)}
	r.host.busy = func(w nativeclient.Word) {
		loser := notNamed
		if w.Holder != nil {
			loser = holderName{w.Holder.Session, w.Holder.ClientInstanceID}
		}
		if w.Role == reviewer {
			o.with(func() { o.judge.hears(time.Now(), string(w.Kind), loser) })
		}
	}
	dial := r.config.Dial
	r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
		c, err := dial(ctx, rights, events)
		if err != nil {
			return nil, err
		}
		o.with(func() { o.judge.connects(time.Now()) })
		return orderedConnection{c, o}, nil
	}
	r.svc.treat = o.treats(r.svc)
	passes := func(rest passage, first ...passage) {
		o.goes = func(request) (how passage) {
			if how = rest; len(first) > 0 {
				how, first = first[0], first[1:]
			}
			return how
		}
	}
	switch start {
	case startOther:
		r.svc.take(reviewer)
	case startPending:
		r.config.Times.Heartbeat = 14 * time.Second
		r.svc.with(func() { r.svc.grant(reviewer, mySession, "process-0") })
		passes(inTime, inTime, neverArrives, slowOnItsWay)
	}
	if mail {
		r.svc.store(reviewer, "one")
		r.svc.store(reviewer, "two")
	}
	o.holds = start == startFirst
	r.start(t)
	if start == startPending {
		after(5 * time.Second)
	}
	if start != startFirst {
		after(10 * time.Second)
	}
	synctest.Wait()
	o.with(func() { o.holds = o.goes == nil })
	loses := func() { r.svc.with(func() { delete(r.svc.leases, reviewer) }) }
	if start == startLost || start == startLostAnew {
		loses()
	}
	if start == startReconnect || start == startLostAnew {
		o.with(func() { o.judge.breaks(time.Now()) })
		r.svc.lose(nil)
		synctest.Wait()
	}

	asks := func(byForce bool) {
		word := saysClaim
		if byForce {
			word = saysForce
		}
		o.with(func() { o.judge.says(time.Now(), word) })
		_ = r.Claim(reviewer, byForce)
	}
	goes := func(rest passage, first ...passage) { o.with(func() { passes(rest, first...) }) }
	switch start {
	case startSlow:
		goes(lateAnswered, slowOnItsWay)
		asks(false)
		after(6500 * time.Millisecond)
	case startSlowForce:
		goes(lateAnswered, slowOnItsWay)
		asks(false)
		after(4 * time.Second)
		asks(true)
		after(2500 * time.Millisecond)
	case startSlowTry:
		after(72 * time.Second)
		goes(lateAnswered, neverArrives, slowOnItsWay)
		asks(false)
		after(9 * time.Second)
	case startSlowLook, startSlowWin:
		epoch := r.svc.leaseOf(reviewer).epoch
		r.svc.take(reviewer)
		if goes(lateAnswered, inTime, slowOnItsWay, inTime, neverArrives); start == startSlowWin {
			goes(lateAnswered, inTime, slowOnItsWay, inTime)
		}
		pushRaw(r, reviewer.Name, epoch)
		after(5500 * time.Millisecond)
		loses()
		asks(true)
		if after(time.Second); start == startSlowWin {
			break
		}
		after(2 * time.Second)
		r.svc.take(reviewer)
		after(3500 * time.Millisecond)
	case startWaits:
		goes(inTime, toldToWait)
		asks(false)
		after(time.Second)
		asks(true)
		after(time.Second)
	case startOld:
		goes(inTime)
		epoch := r.svc.leaseOf(reviewer).epoch
		r.svc.take(reviewer)
		pushRaw(r, reviewer.Name, epoch)
		after(time.Second)
		own := leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: epoch, Holder: &native.RoleLeaseHolder{
			Session: mySession, ClientInstanceID: myProcess, HolderState: native.HolderLive,
		}})
		o.with(func() {
			o.twists = func(q request) (raw []byte) {
				if q.Verb == native.RoleCallVerbRead {
					raw = own
				}
				return raw
			}
		})
	case startOwnName:
		goes(inTime)
		refused := claimAnswer(native.RoleClaimAnswer{
			Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther,
			Holder: &native.RoleLeaseHolder{Session: mySession, ClientInstanceID: myProcess, HolderState: native.HolderLive},
		})
		epoch := r.svc.leaseOf(reviewer).epoch
		loses()
		o.with(func() {
			o.twists = func(q request) (raw []byte) {
				if q.Verb == native.RoleCallVerbClaim {
					raw = refused
				}
				return raw
			}
		})
		pushRaw(r, reviewer.Name, epoch)
		after(time.Second)
	case startCrossed:
		epoch := r.svc.leaseOf(reviewer).epoch
		r.svc.take(reviewer)
		pushRaw(r, reviewer.Name, epoch)
		after(72 * time.Second)
		goes(inTime, neverArrives, slowOnItsWay)
		asks(false)
		after(9 * time.Second)
	case startUnclaimed:
		after(72 * time.Second)
		goes(inTime, inTime, neverArrives, slowOnItsWay)
		epoch := r.svc.leaseOf(reviewer).epoch
		loses()
		pushRaw(r, reviewer.Name, epoch)
		after(8500 * time.Millisecond)
	}
	for _, event := range order {
		switch event {
		case orderTaken:
			r.svc.take(reviewer)
		case orderThird:
			r.svc.with(func() { r.svc.grant(reviewer, "01a2a80a-e8ad-7241-9081-1218b905bbb0", "third") })
		case orderTwin:
			r.svc.with(func() { r.svc.grant(reviewer, mySession, "process-0") })
		case orderFreed:
			r.svc.with(func() {
				if l := r.svc.leases[reviewer]; l != nil && !tenureMine(*l) {
					l.free = true
				}
			})
		case orderLost:
			loses()
		case orderAnswer, orderNewest, orderNever:
			if !o.ends(event) {
				o.with(func() { o.holds = false })
				return nil, nil, false
			}
		case orderLate:
			if !o.arrives(r.svc) {
				o.with(func() { o.goes, o.holds = nil, false })
				return nil, nil, false
			}
		case orderPass:
			after(100 * time.Second)
		case orderWait:
			after(6 * time.Second)
		case orderBreak:
			o.with(func() { o.judge.breaks(time.Now()) })
			r.svc.lose(nil)
		case wordClaim, wordForce:
			asks(event == wordForce)
		case wordRelease:
			o.with(func() { o.judge.says(time.Now(), saysRelease) })
			r.Release(reviewer)
		case wordBack:
			o.with(func() { o.judge.says(time.Now(), saysBack) })
			r.HandBack(reviewer)
		}
		synctest.Wait()
	}
	o.with(func() { o.goes, o.twists, o.holds = nil, nil, false })
	for o.ends(orderAnswer) || o.arrives(r.svc) {
		synctest.Wait()
	}
	after(10 * time.Minute)
	judge := func() (wrong []string) {
		l := r.svc.leaseOf(reviewer)
		o.with(func() { wrong = o.judge.atTheEnd(time.Now(), tenureMine(l), l.free || l.epoch == 0) })
		if len(wrong) == 0 && mail && tenureMine(l) && r.svc.unread(reviewer) > 0 {
			return []string{"the session holds the role, and mail is left"}
		}
		return wrong
	}
	if wrong = judge(); len(wrong) > 0 || slices.Contains(plainStarts, start) {
		return wrong, o.judge, true
	}
	o.with(func() { o.judge.breaks(time.Now()) })
	r.svc.lose(nil)
	after(time.Minute)
	return judge(), o.judge, true
}

var plainStarts = []string{startHeld, startReconnect, startFirst, startFree, startOther, startLost, startLostAnew}

var faultyStarts = []string{startWaits, startOld, startOwnName, startPending, startUnclaimed, startCrossed}

func TestEveryOrderOfEventsOnARole(t *testing.T) {
	t.Parallel()
	events := []string{wordClaim, wordForce, wordRelease, wordBack, orderTaken, orderFreed, orderAnswer}
	rare := append(slices.Clone(events), orderBreak, orderNewest, orderLost, orderNever)
	late := []string{orderTaken, orderTwin, orderFreed, orderLost, orderLate, orderAnswer}
	faulty := []string{wordClaim, orderTaken, orderTwin, orderThird, orderFreed, orderLate, orderPass}
	sets := []struct {
		name   string
		events []string
		most   int
		mail   bool
		starts []string
	}{
		{"without mail", events, 3, false, plainStarts}, {"with mail", events, 2, true, plainStarts}, {"with losses", rare, 2, false, plainStarts},
		{"with slow requests", append(slices.Clone(late), orderWait), 3, false, []string{startSlow, startSlowTry, startSlowLook, startSlowWin}}, {"with slow requests", late, 4, false, []string{startSlowForce}},
		{"with faults", faulty, 3, false, faultyStarts},
	}
	if *everyCall {
		sets[0].most, sets[1].most, sets[2].most, sets[3].most, sets[4].most, sets[5].most = 5, 4, 4, 6, 6, 5
	}
	for _, set := range sets {
		var orders [][]string
		var grow func(order []string)
		grow = func(order []string) {
			if len(order) > 0 {
				orders = append(orders, order)
			}
			if len(order) < set.most {
				for _, event := range set.events {
					grow(append(slices.Clone(order), event))
				}
			}
		}
		grow(nil)
		for _, start := range set.starts {
			t.Run(set.name+", "+start, func(t *testing.T) {
				t.Parallel()
				count, plays, first, saw := 0, map[string]int{}, map[string][]string{}, map[string]int{}
				for _, order := range orders {
					synctest.Test(t, func(t *testing.T) {
						wrong, seen, played := playOrder(t, start, order, set.mail)
						if !played {
							return
						}
						count++
						for what, n := range seen.saw {
							saw[what] += n
						}
						trace := seen.trace
						for _, what := range wrong {
							if plays[what]++; first[what] == nil || len(trace) < len(first[what]) {
								first[what] = append(slices.Clone(trace), "the order: "+strings.Join(order, "; "))
							}
						}
					})
				}
				for wrong, n := range plays {
					t.Error(fmt.Sprintf("%s, in %d of %d orders, such as:\n%s", wrong, n, count, strings.Join(first[wrong], "\n")))
				}
				for _, what := range slices.Sorted(maps.Keys(saw)) {
					t.Logf("came up %d times: %s", saw[what], what)
				}
				if t.Logf("%d of %d orders played; in the others an answer comes and no call is open", count, len(orders)); count == 0 {
					t.Error("no order is played")
				}
			})
		}
	}
}
