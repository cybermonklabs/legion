package nativeclient_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

var lateOthers = []string{otherSession, "01a2a80a-e8ad-7241-9081-1218b905bbb0", "01a2a80a-e8ad-7241-9081-1218b905ccc0"}

type fate int

const (
	quick fate = iota
	answerIsSlow
	requestIsSlow
	isLost
	isToldToWait
	isToldLate
	isStored
)

const (
	lateAtMost       = 10 * time.Minute
	lateBeforeTheEnd = 9500 * time.Millisecond
)

type lateCall struct {
	q      request
	goes   *outgoing
	raw    []byte
	conn   *connection
	comes  chan struct{}
	served bool
}

var errUnsent = errors.New("the call can't be sent")

type lateOrder struct {
	t      *testing.T
	r      *rig
	rand   *rand.Rand
	mu     sync.Mutex
	judge  *judge
	flows  bool
	last   request
	held   []*lateCall
	atMost time.Duration
	own    *lease
	leases []lease
	// The end gives up no epoch that is over, so the one that a restore has brought back may stay with the session.
	restored uint64
	old      []byte
	plans    func(c *lateCall) (isPlanned bool)
	// The connection takes a call of this kind or not.
	refuses func(verb string) bool

	refusesOwn, hides, isOther bool
}

type lateConnection struct {
	*connection
	o *lateOrder
}

func (o *lateOrder) with(do func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	do()
}

func (c lateConnection) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	c.o.mu.Lock()
	defer c.o.mu.Unlock()
	verb := strings.Split(subject, ".")[3]
	if verb != native.HeartbeatVerb && c.o.refuses(verb) {
		q := c.o.r.svc.read(verb, header, body)
		c.o.judge.isUnsent(time.Now(), roleCall{verb: verb, epoch: q.Epoch, isHard: q.claim.Mode == native.RoleClaimModeHard})
		return nil, errUnsent
	}
	p, err := c.connection.Send(subject, header, body, id)
	switch {
	case err != nil:
		return p, err
	case verb == native.HeartbeatVerb:
		c.o.judge.beats(time.Now())
		return p, nil
	}
	return c.o.goes(c.connection), nil
}

func (o *lateOrder) goes(conn *connection) *latePending {
	q := o.last
	c := &lateCall{q: q, conn: conn, comes: make(chan struct{})}
	c.goes = o.judge.goes(time.Now(), roleCall{verb: q.Verb, epoch: q.Epoch, mode: q.release.Mode, isHard: q.claim.Mode == native.RoleClaimModeHard, ifEpoch: q.claim.IfEpoch})
	if o.plans != nil && o.plans(c) {
		return &latePending{c: c, o: o}
	}
	how := quick
	if n := o.rand.IntN(20); !o.flows {
		switch {
		case n < 6:
			how = answerIsSlow
		case n < 10:
			how = requestIsSlow
		case n < 11:
			how = isLost
		case n < 12:
			how = isToldToWait
		case n < 13:
			how = isToldLate
		case n < 14:
			how = isStored
		}
	}
	wait := []time.Duration{time.Second, 20 * time.Second, 2 * time.Minute}[o.rand.IntN(3)]
	switch how {
	case quick:
		time.AfterFunc(lag, func() { o.with(func() { o.serves(c); o.answers(c) }) })
	case answerIsSlow:
		o.held = append(o.held, c)
		time.AfterFunc(lag, func() { o.with(func() { o.serves(c) }) })
	case requestIsSlow:
		o.held = append(o.held, c)
	case isStored:
		time.AfterFunc(lag, func() {
			o.with(func() { o.serves(c); c.raw = unavailable(q.Verb, wait) })
		})
		time.AfterFunc(2*lag, func() { o.with(func() { o.answers(c) }) })
	case isToldLate:
		c.raw, c.served = unavailable(q.Verb, wait), true
		o.held = append(o.held, c)
	case isToldToWait:
		c.raw, c.served = unavailable(q.Verb, wait), true
		time.AfterFunc(2*lag, func() { o.with(func() { o.answers(c) }) })
	}
	return &latePending{c: c, o: o}
}

func (o *lateOrder) serves(c *lateCall) {
	if c.served {
		return
	}
	if time.Since(c.q.At) > o.atMost {
		o.drops(c)
		return
	}
	c.served = true
	switch isClaim, isLook := c.q.Verb == native.RoleCallVerbClaim, c.q.Verb == native.RoleCallVerbRead; {
	case isLook && o.old != nil:
		c.raw = o.old
	case isClaim && o.refusesOwn:
		c.raw = claimAnswer(native.RoleClaimAnswer{
			Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: (&lease{session: mySession, process: myProcess}).holder(),
		})
	default:
		o.r.svc.with(func() {
			c.raw = o.r.svc.serve(c.q)
			if l := o.r.svc.leases[reviewer]; l != nil && tenureMine(*l) {
				own := *l
				o.own = &own
			}
		})
		if a, err := native.DecodeRoleClaimAnswer(c.raw); isClaim && o.hides && err == nil && a.Holder != nil && a.Holder.Session != mySession {
			a.Holder = nil
			c.raw = claimAnswer(a)
		}
	}
}

func (o *lateOrder) drops(c *lateCall) {
	o.held = slices.DeleteFunc(o.held, func(x *lateCall) bool { return x == c })
}

func (o *lateOrder) answers(c *lateCall) {
	if !c.served {
		return
	}
	o.drops(c)
	close(c.comes)
}

type latePending struct {
	c *lateCall
	o *lateOrder
}

func (p *latePending) Answer(ctx context.Context) ([]byte, error) {
	select {
	case <-p.c.comes:
		p.o.with(func() { p.o.judge.answered(time.Now(), p.c.goes, p.c.raw) })
		return p.c.raw, nil
	case <-ctx.Done():
		return nil, nativeclient.ErrNoAnswer
	case <-p.c.conn.over:
		return nil, errClosed
	}
}

type lateEvent struct {
	often int
	name  string
	may   func(o *lateOrder) bool
	do    func(o *lateOrder)
}

func always(*lateOrder) bool { return true }

func holdsBack(o *lateOrder) bool { return len(o.held) > 0 }

func hasHeld(o *lateOrder) bool { return o.own != nil }

func hasTheRole(isTwin bool) func(o *lateOrder) bool {
	return func(o *lateOrder) bool {
		l := o.r.svc.leaseOf(reviewer)
		return l.epoch != 0 && !tenureMine(l) && !l.free && (l.session == mySession) == isTwin
	}
}

func frees(o *lateOrder) { o.r.svc.with(func() { o.r.svc.leases[reviewer].free = true }) }

func pushesOwn(o *lateOrder) {
	raw := must(native.EncodeRolePush(native.RolePush{Role: reviewer.Name, HolderEpoch: o.own.epoch}))
	o.r.svc.mu.Lock()
	c := o.r.svc.conn
	o.r.svc.mu.Unlock()
	if c != nil {
		c.events.Push(raw)
	}
}

func passes(often int, d time.Duration) lateEvent {
	return lateEvent{often, d.String() + " pass", always, func(*lateOrder) { after(d) }}
}

func word(often int, name string) lateEvent {
	return lateEvent{often, "", always, func(o *lateOrder) {
		o.with(func() { o.judge.says(time.Now(), name) })
		switch name {
		case saysClaim, saysForce:
			_ = o.r.Claim(reviewer, name == saysForce)
		case saysRelease:
			o.r.Release(reviewer)
		case saysBack:
			o.r.HandBack(reviewer)
		}
	}}
}

func grants(often int, name string, holder func(o *lateOrder) (session, process string)) lateEvent {
	return lateEvent{often, name, always, func(o *lateOrder) {
		session, process := holder(o)
		o.r.svc.with(func() {
			var was lease
			if l := o.r.svc.leases[reviewer]; l != nil {
				was = *l
			}
			o.leases = append(o.leases, was)
		})
		o.r.svc.with(func() { o.r.svc.grant(reviewer, session, process) })
	}}
}

func moves(o *lateOrder, do func(c *lateCall)) {
	o.with(func() { do(o.held[o.rand.IntN(len(o.held))]) })
}

var lateEvents = []lateEvent{
	word(4, saysClaim), word(3, saysForce), word(2, saysRelease), word(1, saysBack),
	grants(4, "another session takes the role", func(o *lateOrder) (string, string) { return lateOthers[o.rand.IntN(len(lateOthers))], "other" }),
	grants(4, "another process of the session takes the role", func(*lateOrder) (string, string) { return mySession, "process-0" }),
	{3, "the other session lets the role go", hasTheRole(false), frees},
	{3, "the other process of the session lets the role go", hasTheRole(true), frees},
	{2, "the leases are lost", always, func(o *lateOrder) { o.r.svc.with(func() { delete(o.r.svc.leases, reviewer) }) }},
	{1, "a restore brings the session's last lease back", hasHeld, func(o *lateOrder) {
		own := *o.own
		o.restored = own.epoch
		o.r.svc.with(func() { o.r.svc.leases[reviewer] = &own })
	}},
	{1, "a restore brings back what the service knew once", func(o *lateOrder) bool { return len(o.leases) > 0 }, func(o *lateOrder) {
		was := o.leases[o.rand.IntN(len(o.leases))]
		o.r.svc.with(func() {
			if delete(o.r.svc.leases, reviewer); was.epoch != 0 {
				o.r.svc.leases[reviewer], o.restored = &was, was.epoch
			}
		})
	}},
	{3, "a push comes", hasHeld, pushesOwn},
	{8, "a slow call moves on", holdsBack, func(o *lateOrder) {
		moves(o, func(c *lateCall) {
			if wasServed := c.served; !wasServed {
				if o.serves(c); o.rand.IntN(2) == 0 {
					return
				}
			}
			o.answers(c)
		})
	}},
	{1, "a slow answer is lost", holdsBack, func(o *lateOrder) { moves(o, o.drops) }},
	{1, "from now on each look is answered as when the session had the role", hasHeld, func(o *lateOrder) {
		o.with(func() {
			o.old = leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: o.own.epoch, Holder: o.own.holder()})
		})
	}},
	{1, "from now on each claim is refused in the name of this session and process", always, func(o *lateOrder) { o.with(func() { o.refusesOwn = true }) }},
	{1, "from now on no refusal says who has the role", always, func(o *lateOrder) { o.with(func() { o.hides = true }) }},
	{2, "the service answers as it should again", func(o *lateOrder) bool { return o.old != nil || o.refusesOwn || o.hides }, func(o *lateOrder) {
		o.with(func() { o.old, o.refusesOwn, o.hides = nil, false, false })
	}},
	{1, "", always, func(o *lateOrder) {
		o.with(func() { o.judge.changesRights(time.Now()) })
		o.isOther = !o.isOther
		o.r.SetRights(rights(map[bool]string{false: "full", true: "other"}[o.isOther]))
	}},
	{1, "", always, func(o *lateOrder) {
		o.with(func() { o.judge.breaks(time.Now()) })
		o.r.svc.lose(nil)
	}},
	passes(2, time.Second), passes(5, 6500*time.Millisecond), passes(1, 12*time.Second), passes(2, 100*time.Second),
}

const (
	flowsOn     = "all calls are answered"
	programEnds = "the program ends"
)

func newLateOrder(t *testing.T, draw *rand.Rand, isNamed bool) *lateOrder {
	var roles []nativeclient.Role
	if isNamed {
		roles = append(roles, reviewer)
	}
	r := newRig(t, roles...)
	o := &lateOrder{t: t, r: r, rand: draw, flows: true, atMost: lateAtMost, judge: newJudge(holderName{mySession, myProcess}, time.Now(), isNamed)}
	o.refuses = func(string) bool { return !o.flows && draw.IntN(40) == 0 }
	dial := r.config.Dial
	r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
		c, err := dial(ctx, rights, events)
		if err != nil {
			return nil, err
		}
		o.with(func() { o.judge.connects(time.Now()) })
		return lateConnection{c.(*connection), o}, nil
	}
	r.svc.treat = func(q request, _ int) *treatment {
		if q.Verb == native.HeartbeatVerb {
			return nil
		}
		o.last = q
		return &treatment{loseRequest: true}
	}
	r.host.busy = func(w nativeclient.Word) {
		loser := notNamed
		if w.Holder != nil {
			loser = holderName{w.Holder.Session, w.Holder.ClientInstanceID}
		}
		o.with(func() { o.judge.hears(time.Now(), string(w.Kind), loser) })
	}
	return o
}

func (o *lateOrder) finishes() {
	o.with(func() { o.judge.finishes(time.Now(), time.Minute) })
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	o.r.End(ctx)
	after(time.Minute)
}

func (o *lateOrder) isWrong() (is bool) {
	o.with(func() { is = len(o.judge.found(time.Now())) > 0 })
	return is
}

func (o *lateOrder) settles() {
	l := o.r.svc.leaseOf(reviewer)
	o.with(func() {
		isBack := o.judge.ending && l.epoch == o.restored
		o.judge.atTheEnd(time.Now(), tenureMine(l) && !isBack, l.free || l.epoch == 0)
	})
}

func playLateOrder(t *testing.T, seed uint64) (how string, seen *judge) {
	draw := rand.New(rand.NewPCG(seed, 9024))
	o := newLateOrder(t, draw, draw.IntN(6) > 0)
	how = []string{flowsOn, flowsOn, flowsOn, programEnds}[draw.IntN(4)]
	if o.flows = draw.IntN(3) > 0; how == programEnds {
		o.atMost = lateBeforeTheEnd
	}
	o.with(func() { o.judge.notes(time.Now(), "= seed %d, and the library draws its own pauses", seed) })
	o.r.start(t)
	after(time.Second)
	o.with(func() { o.flows = false })
	for range 3 + draw.IntN(12) {
		var may []lateEvent
		for _, e := range lateEvents {
			if e.may(o) {
				for range e.often {
					may = append(may, e)
				}
			}
		}
		e := may[draw.IntN(len(may))]
		if e.name != "" {
			o.with(func() {
				o.judge.notes(time.Now(), "= %s", e.name)
				o.judge.sees("= " + e.name)
			})
		}
		e.do(o)
		if after(time.Duration(draw.IntN(3)) * 2 * lag); o.isWrong() {
			return how, o.judge
		}
	}
	o.with(func() {
		o.judge.notes(time.Now(), "= %s", how)
		o.flows, o.old, o.refusesOwn, o.hides = true, nil, false, false
	})
	if how == programEnds {
		o.with(func() {
			for _, c := range slices.Clone(o.held) {
				o.drops(c)
				if left := min(8500*time.Millisecond, time.Until(c.q.At.Add(lateBeforeTheEnd))); left > 0 && !c.served {
					time.AfterFunc(left, func() { o.with(func() { o.serves(c) }) })
				}
			}
		})
		o.finishes()
	} else {
		for holdsBack(o) {
			moves(o, func(c *lateCall) {
				o.serves(c)
				o.answers(c)
			})
			after(4 * lag)
		}
		for range 90 {
			if after(10 * time.Second); o.isWrong() {
				return how, o.judge
			}
		}
	}
	o.judge.sees("the play goes to its end")
	o.settles()
	return how, o.judge
}

func TestNoOrderOfLateAnswersBreaksARuleOfTheLease(t *testing.T) {
	t.Parallel()
	const shares = 8
	plays, first := uint64(150), uint64(0)
	if n := os.Getenv("PLAYS"); n != "" {
		fmt.Sscan(n, &plays)
	}
	fmt.Sscan(os.Getenv("FIRST"), &first)
	if *everyCall {
		plays = 40_000
	}
	for share := range uint64(shares) {
		t.Run(fmt.Sprintf("share %d of %d", share+1, shares), func(t *testing.T) {
			t.Parallel()
			found, shortest, saw := map[string]int{}, map[string][]string{}, map[string]int{}
			for i := range plays {
				synctest.Test(t, func(t *testing.T) {
					how, seen := playLateOrder(t, (first+i)*shares+share)
					for what, n := range seen.saw {
						saw[what] += n
					}
					for _, wrong := range seen.found(seen.till) {
						wrong = how + ": " + wrong
						if found[wrong]++; shortest[wrong] == nil || len(seen.trace) < len(shortest[wrong]) {
							shortest[wrong] = seen.trace
						}
					}
				})
			}
			for wrong, n := range found {
				t.Errorf("%s, in %d of %d orders, such as:\n%s", wrong, n, plays, strings.Join(shortest[wrong], "\n"))
			}
			for _, what := range slices.Sorted(maps.Keys(saw)) {
				t.Logf("came up %d times: %s", saw[what], what)
			}
		})
	}
}

func TestTheJudgeKnowsWhoHasTheRole(t *testing.T) {
	t.Parallel()
	mine, twin, other := holderName{mySession, myProcess}, holderName{mySession, "process-0"}, holderName{otherSession, "other"}
	lease := func(epoch uint64, who holderName) []byte {
		a := native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: epoch}
		if who != nobodyHas {
			a.Holder = &native.RoleLeaseHolder{Session: who.session, ClientInstanceID: who.process, HolderState: native.HolderLive}
		}
		return leaseAnswer(a)
	}
	refused := func(who holderName) []byte {
		return claimAnswer(native.RoleClaimAnswer{
			Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther,
			Holder: &native.RoleLeaseHolder{Session: who.session, ClientInstanceID: who.process, HolderState: native.HolderLive},
		})
	}
	held := claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: 7})
	nobody := leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultNoLease})
	const claim, look = native.RoleCallVerbClaim, native.RoleCallVerbRead
	type answer struct {
		to  int
		raw []byte
	}
	for name, run := range map[string]struct {
		calls   []string
		answers []answer
		want    holderName
	}{
		"a refusal counts against a later look, also after a refusal before it": {[]string{claim, claim, look}, []answer{{0, refused(twin)}, {2, nobody}, {1, refused(other)}}, other},
		"a refusal that names nobody new gives way to a later look":             {[]string{claim, claim, look}, []answer{{0, refused(other)}, {2, nobody}, {1, refused(other)}}, nobodyHas},
		"a look from before the refusal arrived does not count":                 {[]string{claim, look}, []answer{{0, refused(other)}, {1, nobody}}, other},
		"a look from before the claim shows its epoch as released":              {[]string{look, claim}, []answer{{1, held}, {0, lease(7, nobodyHas)}}, nobodyHas},
		"a look from before the claim names its epoch":                          {[]string{look, claim}, []answer{{1, held}, {0, lease(7, mine)}}, mine},
		"a higher epoch counts however old its question":                        {[]string{look, claim}, []answer{{1, held}, {0, lease(8, other)}}, other},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			begun := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			j, calls := oneJudge(mine, begun, true), make([]*outgoing, len(run.calls))
			j.connects(begun)
			goes := func(at time.Time, i int) {
				if i < len(calls) && calls[i] == nil {
					calls[i] = j.goes(at, roleCall{verb: run.calls[i]})
				}
			}
			at := begun
			for i := range run.answers {
				at = at.Add(6 * time.Second)
				if i == 0 && run.answers[0].to == 0 && len(calls) == 3 {
					goes(at, 0)
				} else {
					for i := range calls {
						at = at.Add(time.Second)
						goes(at, i)
					}
				}
				at = at.Add(time.Second)
				j.answered(at, calls[run.answers[i].to], run.answers[i].raw)
			}
			if j.who != run.want {
				t.Errorf("by these answers %+v has the role, want %+v:\n%s", j.who, run.want, strings.Join(j.trace, "\n"))
			}
		})
	}
}
