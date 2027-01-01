package nativeclient_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

const (
	nobodyKnown = "nobody"
	mineKnown   = mySession
)

var lateOthers = []string{otherSession, "01a2a80a-e8ad-7241-9081-1218b905bbb0", "01a2a80a-e8ad-7241-9081-1218b905ccc0"}

type known struct {
	top     uint64
	over    bool
	holder  string
	asked   time.Time
	asks    time.Time
	refused time.Time
	within  time.Duration
	either  bool
	by      string
	kept    int
	read    time.Time
	readOn  *connection
	isSlow  bool
}

func (k *known) names(c *lateCall, epoch uint64, holder string) {
	switch {
	case epoch > k.top:
		*k = known{top: epoch, holder: holder, asked: c.q.At, over: holder == nobodyKnown, by: c.q.Verb, read: k.read, readOn: k.readOn}
	case epoch == 0 && c.knew != k.top, epoch != 0 && epoch < k.top, c.q.At.Before(k.asked), holder == mineKnown && k.over:
	default:
		k.holder, k.asked, k.over, k.by, k.isSlow = holder, c.q.At, k.over || holder != mineKnown, c.q.Verb, false
	}
}

func (k *known) ends(c *lateCall, holder string) {
	if c.q.Epoch == k.top && !k.over {
		k.over, k.holder, k.by = true, holder, c.q.Verb
	}
}

func (k *known) takes(t testing.TB, c *lateCall, isLast bool) {
	switch c.q.Verb {
	case native.RoleCallVerbClaim:
		a, err := native.DecodeRoleClaimAnswer(c.raw)
		switch {
		case err != nil:
			t.Fatal(err)
		case a.Result == native.RoleClaimResultHeld:
			k.names(c, a.HolderEpoch, mineKnown)
		case a.Result == native.RoleClaimResultRefused && isLast:
			k.names(c, 0, a.Holder.Session)
			if c.knew == k.top && k.holder == mineKnown && !k.over {
				k.over, k.holder, k.by = true, a.Holder.Session, c.q.Verb
			}
			if c.q.claim.Mode != native.RoleClaimModeHard && (c.knew == k.top || k.holder == a.Holder.Session) && !a.Holder.HandedBack && a.Holder.Session != mySession {
				k.kept = c.number
			}
			k.asks, k.refused = time.Time{}, time.Now()
		case a.Result == native.RoleClaimResultRefused && k.refused.Equal(time.Now()):
		case a.Result == native.RoleClaimResultRefused && (!k.over || k.holder != ""):
			k.asks, k.within = time.Now(), 0
			if c.knew == k.top && k.holder == mineKnown && !k.over {
				k.over, k.holder, k.by, k.within = true, "", "an earlier try of a "+c.q.Verb, 5*time.Second
			}
		}
	case native.RoleCallVerbRead:
		before := *k
		defer func() { k.either = !isLast && (before.either || k.holder != before.holder || k.over != before.over) }()
		a, err := native.DecodeRoleLeaseRead(c.raw)
		switch {
		case err != nil:
			t.Fatal(err)
		case a.Result == native.LeaseResultUnavailable:
			return
		case a.Holder == nil, a.Holder.Session == mySession && a.Holder.HandedBack:
			k.names(c, a.HolderEpoch, nobodyKnown)
		case a.Holder.Session == mySession:
			k.names(c, a.HolderEpoch, mineKnown)
		default:
			k.names(c, a.HolderEpoch, a.Holder.Session)
		}
		k.asks = time.Time{}
		k.read, k.readOn, k.isSlow = time.Now(), c.conn, c.isSlow
	case native.RoleCallVerbCatchup, native.RoleCallVerbReceipt, native.RoleCallVerbRelease:
		switch text := string(c.raw); {
		case strings.Contains(text, `"`+native.RoleEndResultSuperseded+`"`):
			k.ends(c, "")
		case strings.Contains(text, `"`+native.RoleEndResultClaimAgain+`"`), c.q.Verb == native.RoleCallVerbRelease && strings.Contains(text, `"`+native.RoleEndResultDone+`"`):
			k.ends(c, nobodyKnown)
		}
	}
}

type fate int

const (
	quick fate = iota
	answerIsSlow
	requestIsSlow
	isLost
	isToldToWait
	isToldLate
)

const (
	lateAtMost       = 10 * time.Minute
	lateBeforeTheEnd = 9500 * time.Millisecond
)

type lateCall struct {
	q      request
	name   string
	number int
	knew   uint64
	raw    []byte
	conn   *connection
	comes  chan struct{}
	served bool
	rights int
	isSlow bool
}

type lateOrder struct {
	t        testing.TB
	r        *rig
	rand     *rand.Rand
	calls    *rand.Rand
	begun    time.Time
	mu       sync.Mutex
	flows    bool
	last     request
	held     []*lateCall
	count    map[string]int
	known    known
	isLost   bool
	claimed  time.Time
	beat     time.Time
	look     *lateCall
	until    time.Time
	rights   int
	atMost   time.Duration
	early    string
	slowLook bool
	mine     uint64
	lets     uint64
	traced   []string
}

func (o *lateOrder) says(format string, args ...any) {
	o.traced = append(o.traced, fmt.Sprintf("%7.2f ", time.Since(o.begun).Seconds())+fmt.Sprintf(format, args...))
}

type lateConnection struct {
	*connection
	o *lateOrder
}

func (c lateConnection) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	c.o.mu.Lock()
	defer c.o.mu.Unlock()
	p, err := c.connection.Send(subject, header, body, id)
	if strings.Split(subject, ".")[3] == native.HeartbeatVerb {
		if c.o.beat = time.Now(); c.o.look != nil && c.o.beat.Sub(c.o.look.q.At) < time.Second {
			c.o.look.isSlow = true
		}
		return p, err
	}
	if err != nil {
		return p, err
	}
	return c.o.goes(c.connection), nil
}

func (o *lateOrder) goes(conn *connection) *latePending {
	q := o.last
	o.count[q.Verb]++
	if q.Verb == native.RoleCallVerbRelease {
		o.lets = q.Epoch
	}
	c := &lateCall{q: q, name: fmt.Sprintf("%s %d", q.Verb, o.count[q.Verb]), number: o.count[q.Verb], knew: o.known.top, conn: conn, comes: make(chan struct{}), rights: o.rights}
	switch q.Verb {
	case native.RoleCallVerbClaim:
		o.claimed = q.At
	case native.RoleCallVerbRead:
		if o.look = nil; o.isLost && o.known.readOn == conn && q.At.Sub(o.claimed) >= 12*time.Minute && q.At.Sub(o.known.read) >= 5*time.Minute {
			c.isSlow, o.look = q.At.Sub(o.beat) < time.Second, c
		}
	}
	how := quick
	if n := o.calls.IntN(20); !o.flows {
		switch {
		case n < 7:
			how = answerIsSlow
		case n < 11:
			how = requestIsSlow
		case n < 12:
			how = isLost
		case n < 13 && q.Verb == native.RoleCallVerbClaim:
			how = isToldToWait
		case n < 14 && q.Verb == native.RoleCallVerbClaim:
			how = isToldLate
		}
	}
	if o.slowLook && q.Verb == native.RoleCallVerbRead {
		how = requestIsSlow
	}
	o.says("%s goes%s", c.name, []string{"", ", its answer is slow", ", its request is slow", " and is lost", ", and is told to wait", ", and is told to wait, slowly"}[how])
	switch how {
	case quick:
		time.AfterFunc(lag, func() { o.with(func() { o.serves(c); o.answers(c) }) })
	case answerIsSlow:
		o.held = append(o.held, c)
		time.AfterFunc(lag, func() { o.with(func() { o.serves(c) }) })
	case requestIsSlow:
		o.held = append(o.held, c)
	case isToldLate:
		c.raw, c.served = unavailable(q.Verb, 30*time.Minute), true
		o.held = append(o.held, c)
	case isToldToWait:
		c.raw, c.served = unavailable(q.Verb, 30*time.Minute), true
		time.AfterFunc(2*lag, func() { o.with(func() { o.answers(c) }) })
	}
	return &latePending{c: c, o: o}
}

func (o *lateOrder) with(do func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	do()
}

func (o *lateOrder) serves(c *lateCall) {
	if c.served {
		return
	}
	if time.Since(c.q.At) > o.atMost {
		o.says("  %s never arrives", c.name)
		o.held = slices.DeleteFunc(o.held, func(x *lateCall) bool { return x == c })
		return
	}
	c.served = true
	o.r.svc.with(func() { c.raw = o.r.svc.serve(c.q) })
	o.says("  %s is served: %s", c.name, c.raw)
}

func (o *lateOrder) answers(c *lateCall) {
	if !c.served {
		return
	}
	o.held = slices.DeleteFunc(o.held, func(x *lateCall) bool { return x == c })
	if time.Since(c.q.At) > lateAtMost {
		o.says("  the answer to %s never comes", c.name)
		return
	}
	close(c.comes)
}

type latePending struct {
	c *lateCall
	o *lateOrder
}

func (p *latePending) Answer(ctx context.Context) ([]byte, error) {
	select {
	case <-p.c.comes:
		p.o.with(func() {
			p.o.says("  %s is answered: %s", p.c.name, p.c.raw)
			if p.c.rights == p.o.rights || p.c.q.Verb == native.RoleCallVerbCatchup {
				p.o.known.takes(p.o.t, p.c, p.c.number == p.o.count[p.c.q.Verb])
			}
			if p.c.q.Verb != native.RoleCallVerbClaim {
				return
			}
			a, _ := native.DecodeRoleClaimAnswer(p.c.raw)
			p.o.mine = max(p.o.mine, a.HolderEpoch)
			if wait := time.Duration(a.RetryAfterMs) * time.Millisecond; wait > 0 {
				p.o.until = time.Now().Add(wait * 5 / 4)
			}
		})
		return p.c.raw, nil
	case <-ctx.Done():
		return nil, nativeclient.ErrNoAnswer
	case <-p.c.conn.over:
		return nil, errClosed
	}
}

type lateEvent struct {
	often int
	core  bool
	name  string
	may   func(o *lateOrder) bool
	do    func(o *lateOrder)
}

func always(*lateOrder) bool { return true }

func otherHolds(o *lateOrder) bool {
	l := o.r.svc.leaseOf(reviewer)
	return l.session != "" && l.session != mySession && !l.free
}

func pushesOwn(o *lateOrder) {
	raw := must(native.EncodeRolePush(native.RolePush{Role: reviewer.Name, HolderEpoch: o.ownEpoch()}))
	o.r.svc.mu.Lock()
	c := o.r.svc.conn
	o.r.svc.mu.Unlock()
	if c != nil {
		c.events.Push(raw)
	}
}

func passes(often int, core bool, d time.Duration) lateEvent {
	return lateEvent{often, core, d.String() + " pass", always, func(*lateOrder) { after(d) }}
}

func word(often int, core bool, name string) lateEvent {
	return lateEvent{often, core, "the host: " + name, always, func(o *lateOrder) {
		switch name {
		case wordClaim, wordForce:
			_ = o.r.Claim(reviewer, name == wordForce)
		case wordRelease:
			o.r.Release(reviewer)
		case wordBack:
			o.r.HandBack(reviewer)
		}
	}}
}

var lateEvents = []lateEvent{
	word(4, true, wordClaim), word(1, false, wordForce), word(2, true, wordRelease), word(1, false, wordBack),
	{4, true, "another session takes the role", always, func(o *lateOrder) {
		o.r.svc.with(func() { o.r.svc.grant(reviewer, lateOthers[o.rand.IntN(len(lateOthers))], "other") })
	}},
	{3, true, "the other session lets the role go", otherHolds, func(o *lateOrder) { o.r.svc.with(func() { o.r.svc.leases[reviewer].free = true }) }},
	{1, false, "the leases are lost", always, func(o *lateOrder) { o.r.svc.with(func() { delete(o.r.svc.leases, reviewer) }) }},
	{3, false, "a push comes", func(o *lateOrder) bool { return o.ownEpoch() > 0 }, pushesOwn},
	{8, true, "a slow call moves on", holdsBack, func(o *lateOrder) {
		o.with(func() {
			c := o.held[o.rand.IntN(len(o.held))]
			if wasServed := c.served; !wasServed {
				o.serves(c)
				if o.rand.IntN(2) == 0 {
					return
				}
			}
			o.answers(c)
		})
	}},
	{1, false, "a slow answer is lost", holdsBack, func(o *lateOrder) {
		o.with(func() {
			c := o.held[o.rand.IntN(len(o.held))]
			o.says("  that of %s", c.name)
			o.held = slices.DeleteFunc(o.held, func(x *lateCall) bool { return x == c })
		})
	}},
	{1, false, "the rights change", always, func(o *lateOrder) {
		var name string
		o.with(func() {
			o.rights++
			name = []string{"full", "other"}[o.rights%2]
		})
		o.r.SetRights(rights(name))
	}},
	{1, false, "the connection breaks", always, func(o *lateOrder) { o.r.svc.lose(nil) }},
	passes(2, false, time.Second), passes(5, true, 6500*time.Millisecond), passes(1, false, 12*time.Second), passes(1, false, 150*time.Second), passes(1, false, 30*time.Minute),
}

func holdsBack(o *lateOrder) (is bool) {
	o.with(func() { is = len(o.held) > 0 })
	return is
}

func (o *lateOrder) isTold() (is bool) {
	o.with(func() { is = time.Now().Before(o.until) })
	return is
}

func (o *lateOrder) ownEpoch() (epoch uint64) {
	o.with(func() { epoch = o.mine })
	return epoch
}

const (
	lostAtOnce = 4

	flowsOn     = "all calls are answered"
	flowsLong   = "all calls are answered, and the heartbeats go on"
	programEnds = "the program ends"
)

func (o *lateOrder) finds(how string, wants bool, spokeAt, gaveUpAt int) string {
	l, words := o.r.svc.leaseOf(reviewer), o.r.host.heard(reviewer)
	since := words[spokeAt:]
	words = words[gaveUpAt:]
	last := nativeclient.WordKind("nothing")
	for _, w := range words {
		if w != nativeclient.WordStill && w != nativeclient.WordMoves {
			last = w
		}
	}
	stands := wordsOf(o.r, reviewer, nativeclient.WordStill, nativeclient.WordMoves)
	mine, holds, waits := tenureMine(l), last == nativeclient.WordHeld, time.Now().Before(o.until)
	knows, lost := o.known.holder == mineKnown && !o.known.over, wordsOf(o.r, reviewer, nativeclient.WordLost)
	switch {
	case !wants && slices.ContainsFunc(since, func(w nativeclient.WordKind) bool { return w == nativeclient.WordHeld || w == nativeclient.WordLost }):
		return "the host hears a word about a hold that it gave up"
	case !wants && how == programEnds && mine && o.lets == l.epoch:
		return ""
	case !wants && how != flowsOn && mine:
		return "the host gave the role up, and the session holds it"
	case !wants && mine && knows && l.epoch == o.known.top:
		return "the host gave the role up, and the library was told that the session holds it"
	case !wants, how == programEnds, how == flowsOn && o.known.either:
		return ""
	case knows && !holds:
		return fmt.Sprintf("the library was told by the answer to %s that the session holds the role, and the host last heard %s", o.known.by, last)
	case knows:
		return ""
	case o.known.top != 0 && o.known.holder != nobodyKnown && holds:
		return "the library was told by the answer to " + o.known.by + " that its epoch is over, and the host last heard held"
	case waits && last != nativeclient.WordLost && (len(stands) == 0 || stands[len(stands)-1].Kind == nativeclient.WordMoves):
		return "the role waits, and the host has heard nothing of it"
	case !waits && last != nativeclient.WordLost:
		return "the session does not hold the role, and the host last heard " + string(last)
	case !waits && !(o.isLost && o.known.isSlow) && o.known.holder != nobodyKnown && o.known.holder != "" && o.known.holder != mineKnown && last == nativeclient.WordLost && lost[len(lost)-1].Holder != nil && lost[len(lost)-1].Holder.Session != o.known.holder:
		return "the library was told by the answer to " + o.known.by + " of another holder than the host has heard of last"
	case how == flowsLong && mine:
		return "the session holds the role, and the library does not know it"
	}
	return ""
}

func playLateOrder(t testing.TB, seed uint64) (wrong, how string, trace []string) {
	var roles []nativeclient.Role
	draw := rand.New(rand.NewPCG(seed, 9024))
	starts := draw.IntN(5)
	if starts > 0 {
		roles = append(roles, reviewer)
	}
	how = []string{flowsOn, flowsOn, flowsLong, programEnds}[draw.IntN(4)]
	r := newRig(t, roles...)
	o := &lateOrder{t: t, r: r, rand: draw, calls: rand.New(rand.NewPCG(seed, 9025)), begun: time.Now(), flows: starts > 1, count: map[string]int{}, atMost: lateAtMost}
	if how == programEnds {
		o.atMost = lateBeforeTheEnd
	}
	dial := r.config.Dial
	r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
		c, err := dial(ctx, rights, events)
		if err != nil {
			return nil, err
		}
		return lateConnection{c.(*connection), o}, nil
	}
	r.svc.treat = func(q request, _ int) *treatment {
		if q.Verb == native.HeartbeatVerb {
			return nil
		}
		o.last = q
		return &treatment{loseRequest: true}
	}
	if how != flowsLong {
		r.config.Times.Heartbeat = 24 * time.Hour
	}
	r.host.busy = func(w nativeclient.Word) {
		o.with(func() {
			o.says("  the host hears %s", w.Kind)
			isOther := !slices.Contains([]string{"", nobodyKnown, mineKnown}, o.known.holder)
			isNamed, isKept := isOther && o.known.by == native.RoleCallVerbRead, isOther && o.known.kept == o.count[native.RoleCallVerbClaim]
			if asks := o.known.asks; w.Kind == nativeclient.WordLost && !asks.IsZero() && !isKept && time.Since(asks) <= max(0, o.known.within-time.Millisecond) && !(isNamed && time.Now().Before(o.until)) {
				o.early = "the host hears of a loss by the refusal of an earlier try, and no read has said so"
			}
			isLoss := w.Kind == nativeclient.WordLost
			if isLoss && o.isLost && o.known.isSlow {
				o.early = "the host has not asked again for a role that it has lost, and hears of a holder that a slow look has named"
			}
			o.isLost = isLoss || o.isLost && (w.Kind == nativeclient.WordStill || w.Kind == nativeclient.WordMoves)
		})
	}
	r.start(t)
	after(time.Second)
	if starts == lostAtOnce {
		o.with(func() {
			o.says("another session takes the role, and the look for it is slow")
			o.slowLook = true
		})
		r.svc.take(reviewer)
		pushesOwn(o)
		after(4 * lag)
	}
	o.with(func() { o.flows, o.slowLook = false, false })
	wants, spokeAt, gaveUpAt := len(roles) > 0, 0, 0
	coreAlone := draw.IntN(2) == 0
	for range 3 + draw.IntN(10) {
		var may []lateEvent
		for _, e := range lateEvents {
			if e.may(o) && (e.core || !coreAlone) {
				for range e.often {
					may = append(may, e)
				}
			}
		}
		e := may[draw.IntN(len(may))]
		o.with(func() { o.says("%s", e.name) })
		if spoken, says := strings.CutPrefix(e.name, "the host: "); says {
			o.with(func() { o.known.kept, o.isLost = 0, false })
			if wants, spokeAt = spoken == wordClaim || spoken == wordForce, len(r.host.heard(reviewer)); !wants {
				gaveUpAt = spokeAt
			}
		}
		e.do(o)
		after(time.Duration(draw.IntN(3)) * 2 * lag)
	}
	o.with(func() { o.says("%s", how); o.flows = true })
	if how == programEnds {
		o.with(func() {
			for _, c := range slices.Clone(o.held) {
				o.held = o.held[1:]
				if left := min(8500*time.Millisecond, time.Until(c.q.At.Add(lateBeforeTheEnd))); left > 0 && !c.served {
					time.AfterFunc(left, func() { o.with(func() { o.serves(c) }) })
				}
			}
		})
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		r.End(ctx)
		after(time.Minute)
	} else {
		for holdsBack(o) {
			o.with(func() {
				c := o.held[draw.IntN(len(o.held))]
				o.serves(c)
				o.answers(c)
			})
			after(4 * lag)
		}
		if after(40 * time.Second); how == flowsLong {
			after(15 * time.Minute)
		} else if o.isTold() {
			after(150 * time.Second)
		}
	}
	o.with(func() {
		if wrong = o.early; wrong == "" {
			wrong = o.finds(how, wants, spokeAt, gaveUpAt)
		}
		trace = slices.Clone(o.traced)
	})
	return wrong, how, trace
}

func TestNoOrderOfLateAnswersLeavesTheHostWithAnOldWord(t *testing.T) {
	t.Parallel()
	const shares = 8
	plays := uint64(150)
	if n := os.Getenv("PLAYS"); n != "" {
		fmt.Sscan(n, &plays)
	}
	if *everyCall {
		plays = 40_000
	}
	search := nativeclient.NewSearch(t, "random orders, %d in each of %d shares", plays, shares)
	for share := range uint64(shares) {
		t.Run(fmt.Sprintf("share %d of %d", share+1, shares), func(t *testing.T) {
			t.Parallel()
			ends := search.Part()
			found, shortest := map[string]int{}, map[string][]string{}
			for i := range plays {
				synctest.Test(t, func(t *testing.T) {
					wrong, how, trace := playLateOrder(search.Listens(t, fmt.Sprintf("order %d", i*shares+share)), i*shares+share)
					if wrong == "" {
						return
					}
					wrong = how + ": " + wrong
					if found[wrong]++; shortest[wrong] == nil || len(trace) < len(shortest[wrong]) {
						shortest[wrong] = trace
					}
				})
			}
			search.Plays.Add(int64(plays))
			for wrong, n := range found {
				search.Complains(t, n, wrong, strings.Join(shortest[wrong], "\n"))
			}
			ends()
		})
	}
}
