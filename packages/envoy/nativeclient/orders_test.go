package nativeclient_test

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
	"github.com/nats-io/nats.go"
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

type servedClaim struct {
	event        int
	byForce, got bool
}

type passage int

const (
	inTime passage = iota
	lateAnswered
	slowOnItsWay
	neverArrives
)

type ordered struct {
	mu     sync.Mutex
	holds  bool
	event  int
	late   []*lateAnswer
	claims []servedClaim

	goes func(q request) passage
	last request
	how  passage
	raw  []byte
	said said
}

type said struct {
	wrong            string
	words            []nativeclient.WordKind
	top, nobodyAt    uint64
	mine, over       map[uint64]bool
	wishes, answered bool
	granted, kept    bool
	isOver           bool
	since, claims    int
	turns            int
	out              []openClaim
}

type openClaim struct {
	number, told int
	went         time.Time
}

type sentCall struct {
	turn int
	at   time.Time
}

func (o *ordered) hears(w nativeclient.Word) {
	o.with(func() {
		if w.Role != reviewer || w.Kind == nativeclient.WordStill || w.Kind == nativeclient.WordMoves {
			return
		}
		switch k := &o.said; w.Kind {
		case nativeclient.WordHeld:
			live := func(epoch uint64) bool { return !k.over[epoch] }
			if !slices.ContainsFunc(slices.Collect(maps.Keys(k.mine)), live) {
				k.faults("the host hears that the role is held, and each epoch that the session has won is over")
			}
		case nativeclient.WordLost:
			maps.Copy(k.over, k.mine)
			k.isOver = k.isOver || k.answered && (k.granted || len(k.out) == 0)
		}
		o.said.words = append(o.said.words, w.Kind)
	})
}

func (k *said) faults(what string) {
	if k.wrong == "" {
		k.wrong = what
	}
}

func (k *said) asks(q request) {
	if q.Verb != native.RoleCallVerbClaim {
		return
	}
	k.claims++
	if k.wishes {
		k.wishes, k.answered, k.granted, k.kept, k.isOver, k.since = false, false, false, false, false, len(k.words)
	}
	if k.isOver {
		k.faults("the library claims by itself after a loss")
	}
	k.out = append(k.out, openClaim{number: k.claims, went: time.Now()})
	if q.claim.Mode == native.RoleClaimModeHard && q.claim.IfEpoch == nil && k.nobodyAt != k.top {
		k.faults("a claim by force names no epoch, and the library knows of a holder")
	}
}

func (k *said) settles(by sentCall) {
	k.out = slices.DeleteFunc(k.out, func(c openClaim) bool {
		return !by.at.Before(c.went.Add(5*time.Second)) || c.told != 0 && c.told < by.turn
	})
}

func (k *said) learns(q request, knew uint64, number int, went sentCall, raw []byte) {
	k.turns++
	defer func() {
		isTold := slices.Contains(k.words[k.since:], nativeclient.WordLost)
		k.isOver = k.isOver || isTold && k.answered && k.kept && len(k.out) == 0
	}()
	switch q.Verb {
	case native.RoleCallVerbClaim:
		a, err := native.DecodeRoleClaimAnswer(raw)
		if err != nil || a.Result == native.RoleClaimResultUnavailable {
			if at := slices.IndexFunc(k.out, func(c openClaim) bool { return c.number == number }); at >= 0 {
				k.out[at].told = k.turns
			}
			return
		}
		k.out = slices.DeleteFunc(k.out, func(c openClaim) bool { return c.number == number })
		if number == k.claims {
			k.answered, k.kept = true, a.Holder != nil && a.Holder.Session == otherSession && !a.Holder.HandedBack
			k.settles(went)
		}
		if a.Result == native.RoleClaimResultHeld {
			if number == k.claims && a.HolderEpoch > k.top {
				k.since, k.granted, k.isOver = len(k.words), true, false
			}
			k.mine[a.HolderEpoch], k.top = true, max(k.top, a.HolderEpoch)
		}
	case native.RoleCallVerbRead:
		a, err := native.DecodeRoleLeaseRead(raw)
		if err == nil && a.Result != native.LeaseResultUnavailable {
			k.settles(went)
			k.kept = a.Holder != nil && a.Holder.Session == otherSession && !a.Holder.HandedBack
		}
		switch {
		case err != nil:
		case a.Result == native.LeaseResultNoLease:
			k.nobodyAt = max(k.nobodyAt, knew)
		case a.Result == native.LeaseResultLease:
			k.top = max(k.top, a.HolderEpoch)
			if a.Holder != nil && a.Holder.Session == mySession && a.Holder.ClientInstanceID == myProcess {
				k.mine[a.HolderEpoch] = true
			}
		}
	}
}

type orderedConnection struct {
	nativeclient.Connection
	o *ordered
}

type orderedAnswer struct {
	nativeclient.Pending
	o      *ordered
	q      request
	knew   uint64
	number int
	went   sentCall
}

func (a orderedAnswer) Answer(ctx context.Context) ([]byte, error) {
	raw, err := a.Pending.Answer(ctx)
	if err == nil {
		a.o.with(func() { a.o.said.learns(a.q, a.knew, a.number, a.went, raw) })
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
	c.o.said.turns++
	went := sentCall{c.o.said.turns, time.Now()}
	c.o.said.asks(c.o.last)
	if c.o.how == lateAnswered || c.o.how == slowOnItsWay {
		a := &lateAnswer{raw: c.o.raw, arrives: make(chan struct{}), asks: c.o.last, isSlow: c.o.how == slowOnItsWay}
		c.o.late, p = append(c.o.late, a), a
	}
	return orderedAnswer{p, c.o, c.o.last, c.o.said.top, c.o.said.claims, went}, nil
}

func (o *ordered) serves(t testing.TB, s *service, q request) []byte {
	raw := s.serve(q)
	if q.Verb == native.RoleCallVerbClaim {
		a, err := native.DecodeRoleClaimAnswer(raw)
		if err != nil {
			t.Fatal(err)
		}
		o.claims = append(o.claims, servedClaim{o.event, q.claim.Mode == native.RoleClaimModeHard, a.Result == native.RoleClaimResultHeld})
	}
	return raw
}

func (o *ordered) treats(t testing.TB, s *service) func(q request, _ int) *treatment {
	return func(q request, _ int) *treatment {
		if q.Verb == native.HeartbeatVerb {
			return nil
		}
		o.last = q
		switch {
		case o.goes != nil:
			o.how = o.goes(q)
		case o.holds:
			o.how = lateAnswered
		}
		if o.how == slowOnItsWay || o.how == neverArrives {
			return &treatment{loseRequest: true}
		}
		o.raw = o.serves(t, s, q)
		return &treatment{answer: o.raw, loseRequest: o.how == lateAnswered}
	}
}

func (o *ordered) arrives(t testing.TB, s *service) (one bool) {
	o.with(func() {
		at := slices.IndexFunc(o.late, func(a *lateAnswer) bool { return a.isSlow && !a.over.Load() })
		if one = at >= 0; !one {
			return
		}
		a := o.late[at]
		a.over.Store(true)
		s.with(func() { a.raw = o.serves(t, s, a.asks) })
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

func playOrder(t testing.TB, start string, order []string, mail bool) (wrong string, played bool) {
	var roles []nativeclient.Role
	if start != startFree && start != startOther {
		roles = append(roles, reviewer)
	}
	r, o := newRig(t, roles...), &ordered{said: said{mine: map[uint64]bool{}, over: map[uint64]bool{}, wishes: true}}
	r.host.busy = o.hears
	dial := r.config.Dial
	r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
		c, err := dial(ctx, rights, events)
		if err != nil {
			return nil, err
		}
		return orderedConnection{c, o}, nil
	}
	r.svc.treat = o.treats(t, r.svc)
	if start == startOther {
		r.svc.take(reviewer)
	}
	if mail {
		r.svc.store(reviewer, "one")
		r.svc.store(reviewer, "two")
	}
	o.holds = start == startFirst
	r.start(t)
	if start != startFirst {
		after(10 * time.Second)
	}
	synctest.Wait()
	o.with(func() { o.holds = true })
	losses, silent, lostAt, silentAt := 0, 0, -1, -1
	loses := func(at int) {
		losses, lostAt = losses+1, at
		r.svc.with(func() { delete(r.svc.leases, reviewer) })
	}
	if start == startLost || start == startLostAnew {
		loses(-1)
	}
	if start == startReconnect || start == startLostAnew {
		r.svc.lose(nil)
		synctest.Wait()
	}

	word, wordAt, takenAt, heard := "", -1, -1, 0
	if len(roles) > 0 {
		word = wordClaim
	}
	asks := func(byForce bool) {
		word, heard = wordClaim, len(r.host.heard(reviewer))
		if byForce {
			word = wordForce
		}
		o.with(func() { o.said.wishes = true })
		_ = r.Claim(reviewer, byForce)
	}
	goes := func(passes ...passage) {
		o.with(func() {
			o.goes = func(request) (how passage) {
				if how = lateAnswered; len(passes) > 0 {
					how, passes = passes[0], passes[1:]
				}
				return how
			}
		})
	}
	switch start {
	case startSlow:
		goes(slowOnItsWay)
		asks(false)
		after(6500 * time.Millisecond)
	case startSlowForce:
		goes(slowOnItsWay)
		asks(false)
		after(4 * time.Second)
		asks(true)
		after(2500 * time.Millisecond)
	case startSlowTry:
		after(72 * time.Second)
		goes(neverArrives, slowOnItsWay)
		asks(false)
		after(9 * time.Second)
	case startSlowLook:
		epoch := r.svc.leaseOf(reviewer).epoch
		r.svc.take(reviewer)
		goes(inTime, slowOnItsWay, inTime, neverArrives)
		pushRaw(r, reviewer.Name, epoch)
		after(5500 * time.Millisecond)
		loses(-1)
		asks(true)
		after(3 * time.Second)
		r.svc.take(reviewer)
		after(3500 * time.Millisecond)
	}
	for i, event := range order {
		o.with(func() { o.event = i })
		switch event {
		case orderTaken:
			takenAt = i
			r.svc.take(reviewer)
		case orderFreed:
			r.svc.with(func() {
				if l := r.svc.leases[reviewer]; l != nil && l.session == otherSession {
					l.free = true
				}
			})
		case orderLost:
			loses(i)
		case orderAnswer, orderNewest, orderNever:
			if event == orderNever {
				silent, silentAt = silent+1, i
			}
			if !o.ends(event) {
				o.with(func() { o.holds = false })
				return "", false
			}
		case orderLate:
			if !o.arrives(t, r.svc) {
				o.with(func() { o.goes, o.holds = nil, false })
				return "", false
			}
		case orderBreak:
			r.svc.lose(nil)
		default:
			word, wordAt = event, i
			switch event {
			case wordClaim, wordForce:
				asks(event == wordForce)
			case wordRelease:
				r.Release(reviewer)
			case wordBack:
				r.HandBack(reviewer)
			}
			heard = len(r.host.heard(reviewer))
		}
		synctest.Wait()
	}
	o.with(func() { o.event, o.goes, o.holds = len(order), nil, false })
	for o.ends(orderAnswer) || o.arrives(t, r.svc) {
		synctest.Wait()
	}
	after(10 * time.Minute)
	judge := func() string {
		return judgeOrder(r, o, orderEnd{
			start: start, order: order, mail: mail, word: word, wordAt: wordAt, takenAt: takenAt, heard: heard,
			unsure:  losses > 1 || silent > 1,
			excused: losses > 1 && lostAt >= wordAt || silent > 1 && silentAt >= wordAt,
		})
	}
	if wrong = judge(); wrong != "" || start != startSlow && start != startSlowForce && start != startSlowTry && start != startSlowLook {
		return wrong, true
	}
	r.svc.lose(nil)
	after(time.Minute)
	return judge(), true
}

type orderEnd struct {
	start                  string
	order                  []string
	mail, unsure, excused  bool
	word                   string
	wordAt, takenAt, heard int
}

func judgeOrder(r *rig, o *ordered, e orderEnd) string {
	l, words := r.svc.leaseOf(reviewer), slices.DeleteFunc(r.host.heard(reviewer), func(w nativeclient.WordKind) bool {
		return w == nativeclient.WordStill || w == nativeclient.WordMoves
	})
	last := nativeclient.WordKind("nothing")
	if len(words) > 0 {
		last = words[len(words)-1]
	}
	mine, word := tenureMine(l), e.word
	switch {
	case o.said.wrong != "":
		return o.said.wrong
	case (word == wordClaim || word == wordForce) && last != nativeclient.WordHeld && !slices.ContainsFunc(r.host.heard(reviewer)[e.heard:], func(w nativeclient.WordKind) bool {
		return w != nativeclient.WordStill && w != nativeclient.WordMoves
	}):
		return "the host asked for the role, and hears nothing"
	case e.word != wordForce && slices.ContainsFunc(o.claims, func(c servedClaim) bool { return c.byForce && c.event >= e.wordAt }):
		return "a claim goes by force after a word that does not ask for it"
	case mine && e.mail && r.svc.unread(reviewer) > 0:
		return "the session holds the role, and mail is left"
	case word == "" && mine:
		return "nobody asked for the role, and the session holds it"
	case word == "":
		return ""
	case (word == wordRelease || word == wordBack) && mine:
		return "the host gave the role up, and the session holds it"
	case word == wordRelease || word == wordBack:
		if late := r.host.heard(reviewer)[e.heard:]; slices.ContainsFunc(late, func(w nativeclient.WordKind) bool {
			return w == nativeclient.WordHeld || w == nativeclient.WordPending || w == nativeclient.WordLost
		}) {
			return "the host hears a word about a hold that it gave up"
		}
		return ""
	case e.takenAt < 0 && e.start != startOther && e.start != startSlowLook && !e.unsure && !slices.Contains(e.order, wordForce) && slices.Contains(words, nativeclient.WordLost):
		return "the host hears a loss, and no other session has had the role"
	case mine && last != nativeclient.WordHeld:
		return "the session holds the role, and the host last heard " + string(last)
	case mine:
		return ""
	case last != nativeclient.WordLost:
		return "the session does not hold the role, and the host last heard " + string(last)
	}
	got, refused := -1, false
	for _, c := range o.claims {
		if c.event >= e.wordAt && c.got {
			got = c.event
		}
		refused = refused || c.event >= e.wordAt && !c.got && word == wordClaim
	}
	switch {
	case got >= 0 && e.takenAt >= got, word == wordForce && e.takenAt >= e.wordAt, refused, e.excused,
		e.takenAt >= e.wordAt && slices.Contains(r.host.heard(reviewer)[e.heard:], nativeclient.WordHeld):
		return ""
	case l.free, l.epoch == 0:
		return "the host asked for a role that is free, and nobody has it"
	}
	return "the host asked for the role, and another session has it"
}

func TestEveryOrderOfEventsOnARole(t *testing.T) {
	t.Parallel()
	events := []string{wordClaim, wordForce, wordRelease, wordBack, orderTaken, orderFreed, orderAnswer}
	rare := append(slices.Clone(events), orderBreak, orderNewest, orderLost, orderNever)
	late := []string{orderTaken, orderFreed, orderLost, orderLate, orderAnswer}
	starts := []string{startHeld, startReconnect, startFirst, startFree, startOther, startLost, startLostAnew}
	sets := []struct {
		name   string
		events []string
		most   int
		mail   bool
		starts []string
	}{
		{"without mail", events, 3, false, starts}, {"with mail", events, 2, true, starts}, {"with losses", rare, 2, false, starts},
		{"with slow requests", late, 3, false, []string{startSlow, startSlowTry, startSlowLook}}, {"with slow requests", late, 4, false, []string{startSlowForce}},
	}
	if *everyCall {
		sets[0].most, sets[1].most, sets[2].most, sets[3].most, sets[4].most = 5, 4, 4, 6, 6
	}
	search := nativeclient.NewSearch(t, "orders of up to %d events, %d with mail, %d with losses, and %d and %d with slow requests", sets[0].most, sets[1].most, sets[2].most, sets[3].most, sets[4].most)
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
				ends := search.Part()
				count, plays, first := 0, map[string]int{}, map[string]string{}
				for _, order := range orders {
					synctest.Test(t, func(t *testing.T) {
						wrong, played := playOrder(search.Listens(t, start+": "+strings.Join(order, "; ")), start, order, set.mail)
						if played {
							count++
						}
						if wrong != "" {
							if plays[wrong]++; plays[wrong] == 1 {
								first[wrong] = strings.Join(order, "; ")
							}
						}
					})
				}
				search.Plays.Add(int64(count))
				for wrong, n := range plays {
					search.Complains(t, n, wrong, start+": "+first[wrong])
				}
				if t.Logf("%d of %d orders played; in the others an answer comes and no call is open", count, len(orders)); count == 0 {
					t.Error("no order is played")
				}
				ends()
			})
		}
	}
}
