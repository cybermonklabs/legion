package nativeclient_test

import (
	"context"
	"fmt"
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

	startHeld      = "the session holds the role"
	startReconnect = "its claim on a new connection is open"
	startFirst     = "its first claim is open"
	startFree      = "nobody has the role"
	startOther     = "another session has the role"
	startLost      = "the leases are lost"
	startLostAnew  = "the leases are lost, and its claim on a new connection is open"
)

type lateAnswer struct {
	raw     []byte
	arrives chan struct{}
	over    atomic.Bool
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

type ordered struct {
	mu     sync.Mutex
	holds  bool
	event  int
	raw    []byte
	late   []*lateAnswer
	claims []servedClaim
}

type orderedConnection struct {
	nativeclient.Connection
	o *ordered
}

func (c orderedConnection) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	c.o.mu.Lock()
	defer c.o.mu.Unlock()
	c.o.raw = nil
	p, err := c.Connection.Send(subject, header, body, id)
	if err != nil || c.o.raw == nil {
		return p, err
	}
	a := &lateAnswer{raw: c.o.raw, arrives: make(chan struct{})}
	c.o.late = append(c.o.late, a)
	return a, nil
}

func (o *ordered) serve(t *testing.T, s *service) func(q request, _ int) *treatment {
	return func(q request, _ int) *treatment {
		if q.Verb == native.HeartbeatVerb {
			return nil
		}
		raw := s.serve(q)
		if q.Verb == native.RoleCallVerbClaim {
			a, err := native.DecodeRoleClaimAnswer(raw)
			if err != nil {
				t.Fatal(err)
			}
			o.claims = append(o.claims, servedClaim{o.event, q.claim.Mode == native.RoleClaimModeHard, a.Result == native.RoleClaimResultHeld})
		}
		if o.holds {
			o.raw = raw
			return &treatment{loseRequest: true}
		}
		return &treatment{answer: raw}
	}
}

func (o *ordered) with(do func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	do()
}

func (o *ordered) ends(event string) (one bool) {
	o.with(func() {
		late := slices.DeleteFunc(slices.Clone(o.late), func(a *lateAnswer) bool { return a.over.Load() })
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

func playOrder(t *testing.T, start string, order []string, mail bool) (wrong string, played bool) {
	var roles []nativeclient.Role
	if start != startFree && start != startOther {
		roles = append(roles, reviewer)
	}
	r, o := newRig(t, roles...), &ordered{}
	dial := r.config.Dial
	r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
		c, err := dial(ctx, rights, events)
		if err != nil {
			return nil, err
		}
		return orderedConnection{c, o}, nil
	}
	r.svc.treat = o.serve(t, r.svc)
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
		case orderBreak:
			r.svc.lose(nil)
		default:
			word, wordAt = event, i
			switch event {
			case wordClaim, wordForce:
				_ = r.Claim(reviewer, event == wordForce)
			case wordRelease:
				r.Release(reviewer)
			case wordBack:
				r.HandBack(reviewer)
			}
			heard = len(r.host.heard(reviewer))
		}
		synctest.Wait()
	}
	o.with(func() { o.event, o.holds = len(order), false })
	for o.ends(orderAnswer) {
		synctest.Wait()
	}
	after(10 * time.Minute)
	return judgeOrder(r, o, orderEnd{
		start: start, order: order, mail: mail, word: word, wordAt: wordAt, takenAt: takenAt, heard: heard,
		unsure:  losses > 1 || silent > 1,
		excused: losses > 1 && lostAt >= wordAt || silent > 1 && silentAt >= wordAt,
	}), true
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
	case e.takenAt < 0 && e.start != startOther && !e.unsure && !slices.Contains(e.order, wordForce) && slices.Contains(words, nativeclient.WordLost):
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
	case got >= 0 && e.takenAt >= got, word == wordForce && e.takenAt >= e.wordAt, refused, e.excused:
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
	sets := []struct {
		name   string
		events []string
		most   int
		mail   bool
	}{{"without mail", events, 3, false}, {"with mail", events, 2, true}, {"with losses", rare, 2, false}}
	if *everyCall {
		sets[0].most, sets[1].most, sets[2].most = 5, 4, 4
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
		for _, start := range []string{startHeld, startReconnect, startFirst, startFree, startOther, startLost, startLostAnew} {
			t.Run(set.name+", "+start, func(t *testing.T) {
				t.Parallel()
				count, plays, first := 0, map[string]int{}, map[string]string{}
				for _, order := range orders {
					synctest.Test(t, func(t *testing.T) {
						wrong, played := playOrder(t, start, order, set.mail)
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
				for wrong, n := range plays {
					t.Error(fmt.Sprintf("%s, in %d of %d orders, such as: %s", wrong, n, count, first[wrong]))
				}
				if t.Logf("%d of %d orders played; in the others an answer comes and no call is open", count, len(orders)); count == 0 {
					t.Error("no order is played")
				}
			})
		}
	}
}
