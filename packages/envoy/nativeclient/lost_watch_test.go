package nativeclient

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// StartWatched is Start, and plays the check of early losses beside the lease of each role: t fails where a word
// that a role is lost ends the host's wish while a claim can still win. The check gets its events from the lease's
// own value, in the order in which the lease has taken them. It looks at that value on the goroutine of the role:
// before each call and each answer, and behind each word.
func StartWatched(t testing.TB, cfg Config) (*Session, error) {
	w := &lostWatch{t: t, started: make(chan struct{}), views: map[*holder]*lostView{}}
	dial, host := cfg.Dial, cfg.Host
	if dial != nil {
		cfg.Dial = func(ctx context.Context, rights Rights, events Events) (Connection, error) {
			<-w.started
			c, err := dial(ctx, rights, events)
			if err != nil {
				return nil, err
			}
			return lostConnection{c, w}, nil
		}
	}
	if _, takesMail := host.(SessionMailHost); host != nil && !takesMail {
		cfg.Host = lostHost{host, w}
	}
	s, err := Start(cfg)
	if err != nil {
		return nil, err
	}
	w.s = s
	ends := sync.OnceFunc(func() {
		s.Close()
		for _, h := range s.holders() {
			w.looks(h)
		}
	})
	context.AfterFunc(s.ctx, ends)
	t.Cleanup(ends)
	close(w.started)
	return s, nil
}

type lostWatch struct {
	t       testing.TB
	s       *Session
	started chan struct{}

	mu    sync.Mutex
	views map[*holder]*lostView
}

type lostView struct {
	check    *lostCheck
	upTo     uint64
	isOnline bool
	last     leaseHeard
	calls    map[uint64]*lostSent
	ends     []lostEnd
	told     int
	trace    []string
}

type lostSent struct {
	call         *lostCall
	verb         string
	link, rights uint64
	raw          []byte
	came         time.Time
}

type lostEnd struct {
	epoch  uint64
	result string
	came   time.Time
}

type lostHost struct {
	Host
	w *lostWatch
}

func (h lostHost) Tell(word Word) {
	h.w.looksSoon()
	h.Host.Tell(word)
}

type lostConnection struct {
	Connection
	w *lostWatch
}

func (c lostConnection) Close() {
	c.w.looksSoon()
	c.Connection.Close()
}

func (c lostConnection) Send(subject string, header nats.Header, body []byte, id string) (Pending, error) {
	var request struct {
		Role, Project string
		Epoch         uint64 `json:"holder_epoch"`
	}
	isOwnSend := strings.HasPrefix(subject, native.RoleServicePrefix+native.RoleSendVerb+".")
	if isOwnSend || json.Unmarshal(body, &request) != nil || request.Role == "" {
		return c.Connection.Send(subject, header, body, id)
	}
	c.w.s.mu.Lock()
	h := c.w.s.roles[Role{Project: request.Project, Name: request.Role}]
	c.w.s.mu.Unlock()
	c.w.looks(h)
	pending, err := c.Connection.Send(subject, header, body, id)
	if err != nil {
		return nil, err
	}
	p := lostPending{Pending: pending, w: c.w, h: h, epoch: request.Epoch}
	if slices.Contains(leaseVerbs, strings.Split(subject, ".")[3]) {
		p.number = h.lease.numbers + 1
	}
	return p, nil
}

type lostPending struct {
	Pending
	w             *lostWatch
	h             *holder
	number, epoch uint64
}

func (p lostPending) Answer(ctx context.Context) ([]byte, error) {
	raw, err := p.Pending.Answer(ctx)
	if err == nil {
		p.w.hears(p, raw)
	}
	p.h.post(func() { p.w.looks(p.h) })
	return raw, err
}

func (w *lostWatch) looksSoon() {
	<-w.started
	for _, h := range w.s.holders() {
		h.post(func() { w.looks(h) })
	}
}

func (w *lostWatch) viewOf(h *holder) *lostView {
	if w.views[h] == nil {
		w.views[h] = &lostView{calls: map[uint64]*lostSent{}}
	}
	return w.views[h]
}

func (w *lostWatch) hears(p lostPending, raw []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	v := w.viewOf(p.h)
	if p.number != 0 {
		if v.calls[p.number] == nil {
			v.calls[p.number] = &lostSent{}
		}
		v.calls[p.number].raw, v.calls[p.number].came = raw, w.s.clock.Now()
		return
	}
	var said struct{ Result string }
	if json.Unmarshal(raw, &said) == nil && (said.Result == native.RoleEndResultSuperseded || said.Result == native.RoleEndResultClaimAgain) {
		v.ends = append(v.ends, lostEnd{epoch: p.epoch, result: said.Result, came: w.s.clock.Now()})
	}
}

type lostEvent struct {
	order uint64
	rank  int
	at    time.Time
	what  string
	do    func(at time.Time)
}

func (w *lostWatch) looks(h *holder) {
	w.mu.Lock()
	defer w.mu.Unlock()
	v, l, now := w.viewOf(h), &h.lease, h.now()
	if v.check == nil {
		v.check = newLostCheck(lostHolder(l.me), l.previous, time.Time{}, false)
	}
	for _, e := range v.events(l, now) {
		at := e.at
		if at.Before(v.check.now) {
			at = v.check.now
		}
		v.trace = append(v.trace, fmt.Sprintf("%s %4d %s", at.Format("04:05.000"), e.order, e.what))
		e.do(at)
	}
	v.upTo = l.orders
	v.check.passes(now)
	for _, what := range v.check.wrong[v.told:] {
		w.t.Errorf("%s: %s\n%s", h.role, what, strings.Join(v.trace[max(0, len(v.trace)-60):], "\n"))
	}
	v.told = len(v.check.wrong)
}

func (v *lostView) events(l *lease, now time.Time) (all []lostEvent) {
	add := func(m moment, rank int, what string, do func(at time.Time)) {
		if m.order > v.upTo {
			all = append(all, lostEvent{m.order, rank, m.at, what, do})
		}
	}
	c := v.check
	add(l.word.moment, 0, fmt.Sprintf("the host says %d", l.word.kind), func(at time.Time) { c.says(at, l.claims(), l.word.kind == leaseForces) })
	add(l.rights, 0, "new rights", c.changesRights)
	add(l.ending, 0, "the end", c.ends)
	add(l.link, 0, "a connection", func(at time.Time) { c.links(at, true) })
	if !l.isOnline && (v.isOnline || l.link.order > v.upTo) {
		add(moment{l.orders, now}, 0, "no connection", func(at time.Time) { c.links(at, false) })
	}
	v.isOnline = l.isOnline
	for _, u := range l.unsents {
		add(u.moment, 0, "a call that can't be sent", c.isUnsent)
	}
	for i := range l.tries {
		all = append(all, v.tried(&l.tries[i])...)
	}
	for number, s := range v.calls {
		if s.call == nil || s.call.answered || l.tried(number) != nil {
			continue
		}
		if a, _, err := readLease(s.verb, s.raw); s.raw != nil && err == nil && s.link == l.links && s.rights == l.changes {
			all = append(all, lostEvent{v.upTo + 1, 1, s.came, fmt.Sprintf("%d was answered %+v", number, a), func(at time.Time) { c.answered(at, s.call, lostAnswerOf(a)) }})
		}
		delete(v.calls, number)
	}
	page := func(epoch uint64, result string) func(at time.Time) {
		return func(at time.Time) {
			c.answered(at, c.goes(at, &lostCall{verb: "page", epoch: epoch}), lostAnswer{result: result})
		}
	}
	add(l.barred.moment, 1, "not allowed", page(0, "not_allowed"))
	v.ends = slices.DeleteFunc(v.ends, func(e lostEnd) bool {
		if !l.isEnded(e.epoch) {
			return false
		}
		ended := moment{l.orders, e.came}
		if i := slices.IndexFunc(l.ends, func(x leaseEnd) bool { return x.epoch == e.epoch }); i >= 0 {
			ended.order = max(l.ends[i].order, v.upTo+1)
		}
		add(ended, 1, fmt.Sprintf("the mail says %s of %d", e.result, e.epoch), page(e.epoch, e.result))
		return true
	})
	if n := l.heard; n.order > v.upTo && n.kind != heardNothing {
		if n.kind == heardPending && v.last == heardHeld && n.holder.session != l.me.session {
			add(n.moment, 2, "the host hears lost", func(at time.Time) { c.hears(at, "lost") })
		}
		word := []string{"", "held", "pending", "lost", "not_allowed"}[n.kind]
		add(n.moment, 3, "the host hears "+word, func(at time.Time) { c.hears(at, word) })
	}
	v.last = l.heard.kind
	slices.SortStableFunc(all, func(a, b lostEvent) int {
		return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.order, b.order), cmp.Compare(a.rank, b.rank))
	})
	return all
}

func (v *lostView) tried(t *leaseTry) (all []lostEvent) {
	s := v.calls[t.number]
	if s == nil {
		s = &lostSent{}
		v.calls[t.number] = s
	}
	if s.call == nil {
		s.verb, s.link, s.rights = t.call.verb, t.link, t.rights
		s.call = &lostCall{verb: t.call.verb, epoch: cmp.Or(t.call.epoch, t.call.seen), isHard: t.call.mode == native.RoleClaimModeHard, names: t.call.previous, isSlow: t.call.isSlow}
		all = append(all, lostEvent{t.order, 0, t.at, fmt.Sprintf("%d goes %+v", t.number, t.call), func(at time.Time) { v.check.goes(at, s.call) }})
	}
	if t.answered.order > v.upTo {
		answer := t.answer
		s.raw = nil
		all = append(all, lostEvent{t.answered.order, 1, t.answered.at, fmt.Sprintf("%d is answered %+v", t.number, answer), func(at time.Time) { v.check.answered(at, s.call, lostAnswerOf(answer)) }})
	}
	return all
}
