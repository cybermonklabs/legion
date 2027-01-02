package nativeclient_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	mySession    = "01a2a80a-e8ad-7241-9081-1218b905fe01"
	otherSession = "01a2a80a-e8ad-7241-9081-1218b905fdad"
	myProcess    = "process-1"
	lag          = 50 * time.Millisecond
)

var (
	reviewer = nativeclient.Role{Project: "ACME", Name: "reviewer"}
	tester   = nativeclient.Role{Project: "ACME", Name: "tester"}
	planner  = nativeclient.Role{Project: "OPS", Name: "planner"}
)

func rights(name string) nativeclient.Rights {
	return nativeclient.Rights{Context: strings.Repeat(fmt.Sprintf("%x", name[0]%16), 64), Authority: name}
}

type request struct {
	At        time.Time
	Verb      string
	Role      nativeclient.Role
	Epoch     uint64
	Copy      string
	After     uint64
	Authority string
	Body      string
	claim     native.RoleClaimRequest
	release   native.RoleReleaseRequest
	refuse    native.RoleRefuseRequest
	beat      native.HeartbeatRequest
}

type treatment struct {
	loseRequest bool
	loseAnswer  bool
	delay       time.Duration
	answer      []byte
}

type lease struct {
	session, process, authority string
	epoch                       uint64
	handedBack, free            bool
	backAt                      time.Time
	state                       native.HolderState
	suspended                   bool
}

func (l *lease) isNobodys() bool {
	return l == nil || l.free || l.handedBack && !l.suspended && time.Since(l.backAt) >= 5*time.Minute
}

type letter struct {
	copy   native.RoleMailCopy
	hidden bool
}

type service struct {
	visible       bool
	hidesOwnLease bool
	t             testing.TB
	mu            sync.Mutex

	leases    map[nativeclient.Role]*lease
	mail      map[nativeclient.Role][]*letter
	gaps      map[nativeclient.Role]time.Time
	epochs    uint64
	seq       uint64
	mailboxes uint64

	requests    []request
	treat       func(r request, n int) *treatment
	pageLooksAt int

	live func(authority string, push []byte)

	conn     *connection
	conns    int
	refuse   error
	presence map[string]bool
}

func newService(t testing.TB) *service {
	return &service{
		t: t, leases: map[nativeclient.Role]*lease{}, mail: map[nativeclient.Role][]*letter{},
		gaps: map[nativeclient.Role]time.Time{}, epochs: 1000, pageLooksAt: 100, presence: map[string]bool{},
	}
}

type connection struct {
	s      *service
	rights nativeclient.Rights
	events nativeclient.Events
	over   chan struct{}
	once   sync.Once
}

func (s *service) dial(_ context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refuse != nil {
		return nil, s.refuse
	}
	s.conns++
	s.conn = &connection{s: s, rights: rights, events: events, over: make(chan struct{})}
	return s.conn, nil
}

func (c *connection) Close() { c.once.Do(func() { close(c.over) }) }

type pending struct {
	c      *connection
	answer chan []byte
}

var errClosed = errors.New("the connection is closed")

func (p *pending) Answer(ctx context.Context) ([]byte, error) {
	select {
	case raw := <-p.answer:
		return raw, nil
	case <-ctx.Done():
		return nil, nativeclient.ErrNoAnswer
	case <-p.c.over:
		return nil, errClosed
	}
}

func (c *connection) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	select {
	case <-c.over:
		return nil, errClosed
	default:
	}
	s := c.s
	p := &pending{c: c, answer: make(chan []byte, 1)}
	parts := strings.Split(subject, ".")
	r := s.read(parts[3], header, body)
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Verb == native.HeartbeatVerb && r.beat.RequestID != id {
		s.t.Errorf("the answer to the heartbeat %s is awaited under the id %s", r.beat.RequestID, id)
	}
	build := native.RoleCallSubject
	if r.Verb == native.HeartbeatVerb {
		build = native.SessionServiceSubject
	}
	if want, err := build(r.Verb, mySession, c.rights.Context); err != nil || subject != want {
		s.t.Errorf("a request goes out on %s, want %s (%v)", subject, want, err)
	}
	if r.Verb != native.HeartbeatVerb && r.Authority != c.rights.Authority {
		s.t.Errorf("a %s states the rights %q on a connection under %q", r.Verb, r.Authority, c.rights.Authority)
	}
	how := s.arrives(r)
	if how.loseRequest {
		return p, nil
	}
	time.AfterFunc(lag+how.delay, func() {
		s.mu.Lock()
		raw := how.answer
		if raw == nil {
			raw = s.serve(r)
		}
		s.mu.Unlock()
		if !how.loseAnswer {
			time.AfterFunc(lag, func() { p.answer <- raw })
		}
	})
	return p, nil
}

func (s *service) read(verb string, header nats.Header, body []byte) request {
	r := request{At: time.Now(), Verb: verb, Authority: header.Get(native.RoleAuthorityHeader), Body: string(body)}
	held := func(h native.HeldRole) {
		r.Role, r.Epoch = nativeclient.Role{Project: h.Project, Name: h.Role}, h.HolderEpoch
	}
	var err error
	switch verb {
	case native.HeartbeatVerb:
		r.beat, err = native.DecodeHeartbeatRequest(body, mySession)
	case native.RoleCallVerbClaim:
		r.claim, err = native.DecodeRoleClaimRequest(body)
		r.Role = nativeclient.Role{Project: r.claim.Project, Name: r.claim.Role}
	case native.RoleCallVerbRead:
		var c native.RoleLeaseReadRequest
		c, err = native.DecodeRoleLeaseReadRequest(body)
		r.Role = nativeclient.Role{Project: c.Project, Name: c.Role}
	case native.RoleCallVerbCatchup:
		var c native.RoleCatchupRequest
		c, err = native.DecodeRoleCatchupRequest(body)
		held(c.HeldRole)
		r.After = c.After
	case native.RoleCallVerbReceipt:
		var c native.RoleReceiptRequest
		c, err = native.DecodeRoleReceiptRequest(body)
		held(c.HeldRole)
		r.Copy = c.Copy
		s.place(verb, c)
	case native.RoleCallVerbRefuse:
		r.refuse, err = native.DecodeRoleRefuseRequest(body)
		held(r.refuse.HeldRole)
		r.Copy = r.refuse.Copy
		s.place(verb, r.refuse.RoleReceiptRequest)
	case native.RoleCallVerbRelease:
		r.release, err = native.DecodeRoleReleaseRequest(body)
		held(r.release.HeldRole)
	default:
		err = errors.New("no such call")
	}
	if err != nil {
		s.t.Errorf("a %s cannot be read: %v: %s", verb, err, body)
	}
	return r
}

func (s *service) place(verb string, c native.RoleReceiptRequest) {
	if !strings.HasSuffix(c.Copy, copyName(c.Seq)[numberInCopy:]) {
		s.t.Errorf("a %s of the copy %s names the place %d", verb, c.Copy, c.Seq)
	}
}

const numberInCopy = 48

func copyName(seq uint64) string { return fmt.Sprintf("%064x", seq) }

func must(raw []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return raw
}

func claimAnswer(a native.RoleClaimAnswer) []byte { return must(native.EncodeRoleClaimAnswer(a)) }
func leaseAnswer(a native.RoleLeaseRead) []byte   { return must(native.EncodeRoleLeaseRead(a)) }
func endAnswer(result string) []byte {
	return must(native.EncodeRoleEndAnswer(native.RoleEndAnswer{Result: result}))
}

func catchupAnswer(a native.RoleCatchupAnswer) []byte {
	return must(native.EncodeRoleCatchupAnswer(a))
}

func unavailable(verb string, wait time.Duration) []byte {
	return unavailableFor(verb, uint64(wait.Milliseconds()))
}

func unavailableFor(verb string, ms uint64) []byte {
	switch verb {
	case native.RoleCallVerbClaim:
		return claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: ms})
	case native.RoleCallVerbRead:
		return leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: ms})
	case native.RoleCallVerbCatchup:
		return catchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultUnavailable, RetryAfterMs: ms})
	}
	return must(native.EncodeRoleEndAnswer(native.RoleEndAnswer{Result: native.RoleEndResultUnavailable, RetryAfterMs: ms}))
}

const mostRequests = 10_000

func (s *service) arrives(r request) treatment {
	n := 1
	for _, before := range s.requests {
		if before.Verb == r.Verb && before.Role == r.Role {
			n++
		}
	}
	s.requests = append(s.requests, r)
	if over := len(s.requests) - mostRequests; over > 0 {
		if over == 1 {
			s.t.Errorf("more than %d requests went out, the last one a %s of %s: something goes round without a pause", mostRequests, r.Verb, r.Role)
		}
		return treatment{loseRequest: true}
	}
	if s.treat != nil {
		if how := s.treat(r, n); how != nil {
			return *how
		}
	}
	return treatment{}
}

func (s *service) sees(authority string, r nativeclient.Role) bool {
	return s.visible || authority != "narrow" || r.Project != planner.Project
}

func (l *lease) holder() *native.RoleLeaseHolder {
	if l.isNobodys() {
		return nil
	}
	state := cmp.Or(l.state, native.HolderLive)
	if l.suspended && state == native.HolderGone {
		state = native.HolderUnresponsive
	}
	return &native.RoleLeaseHolder{Session: l.session, ClientInstanceID: l.process, HolderState: state, HandedBack: l.handedBack}
}

func (s *service) serve(r request) []byte {
	l := s.leases[r.Role]
	mine := l != nil && !l.free && l.session == mySession && l.process == myProcess
	switch r.Verb {
	case native.HeartbeatVerb:
		a := native.HeartbeatAnswer{RequestID: r.beat.RequestID, Presence: native.HeartbeatPresenceStands}
		if r.beat.Presence != nil {
			s.presence[r.beat.Presence.ClientInstanceID] = true
		} else {
			a.Presence = native.HeartbeatPresenceEnded
			delete(s.presence, r.beat.End)
		}
		return must(native.EncodeHeartbeatAnswer(a))
	case native.RoleCallVerbClaim:
		c := r.claim
		isForced, isLast := c.Mode == native.RoleClaimModeHard, l != nil && l.session == c.PreviousSessionID && l.process == c.ClientInstanceID
		switch {
		case !s.sees(r.Authority, r.Role):
			return claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed})
		case mine && !l.handedBack:
			l.authority = r.Authority
		case !l.isNobodys() && !mine && (isForced && c.IfEpoch != nil && *c.IfEpoch != l.epoch ||
			!isForced && (l.suspended || cmp.Or(l.state, native.HolderLive) == native.HolderLive && !isLast)):
			return claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: l.holder()})
		default:
			l = s.grant(r.Role, mySession, c.ClientInstanceID)
			l.authority = r.Authority
		}
		return claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: l.epoch})
	case native.RoleCallVerbRead:
		switch {
		case !s.sees(r.Authority, r.Role) && (l.isNobodys() || l.session != mySession || s.hidesOwnLease):
			return leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultNotAllowed})
		case l == nil:
			return leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultNoLease})
		}
		return leaseAnswer(native.RoleLeaseRead{Result: native.LeaseResultLease, Holder: l.holder(), HolderEpoch: l.epoch})
	case native.RoleCallVerbCatchup:
		if !s.sees(r.Authority, r.Role) {
			return catchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultNotAllowed})
		}
	}
	word := native.RoleEndResultDone
	switch {
	case l == nil:
		word = native.RoleEndResultClaimAgain
	case !mine || l.epoch != r.Epoch:
		word = native.RoleEndResultSuperseded
	}
	if r.Verb == native.RoleCallVerbCatchup {
		if word != native.RoleEndResultDone {
			return catchupAnswer(native.RoleCatchupAnswer{Result: word})
		}
		return s.page(r)
	}
	if word == native.RoleEndResultDone {
		if r.Verb == native.RoleCallVerbRelease {
			switch {
			case r.release.Mode == native.RoleReleaseModeRelease:
				l.free, l.handedBack = true, false
			case !l.handedBack:
				l.handedBack, l.backAt = true, time.Now()
			}
		} else {
			s.mail[r.Role] = slices.DeleteFunc(s.mail[r.Role], func(m *letter) bool { return m.copy.Copy == r.Copy })
		}
	}
	return endAnswer(word)
}

func (s *service) page(r request) []byte {
	a := native.RoleCatchupAnswer{Result: native.RoleCatchupResultPage, Next: r.After}
	if at := s.gaps[r.Role]; !at.IsZero() {
		a.GapAt = uint64(at.UnixMilli())
	}
	looked := 0
	for _, m := range s.mail[r.Role] {
		if m.copy.Seq <= r.After {
			continue
		}
		if looked == s.pageLooksAt {
			a.More = true
			break
		}
		looked++
		a.Next = m.copy.Seq
		if !m.hidden || r.Authority != "narrow" {
			a.Copies = append(a.Copies, m.copy)
		}
	}
	return catchupAnswer(a)
}

func (s *service) grant(r nativeclient.Role, session, process string) *lease {
	s.epochs++
	s.leases[r] = &lease{session: session, process: process, epoch: s.epochs}
	for _, m := range s.mail[r] {
		m.copy.Repeat = true
	}
	return s.leases[r]
}

func body(text string) string {
	raw, err := json.Marshal(map[string]any{
		"event_id": "e-" + text, "source": "agent", "source_event_id": "s-" + text, "topic": "notifications.role.reviewer",
		"dedupe_key": "d-" + text, "trace_id": "t-" + text, "issued_at": 1798387190, "payload_summary": text, "sender": map[string]string{"session_id": otherSession},
	})
	return string(must(raw, err))
}

func (s *service) store(r nativeclient.Role, text string) string {
	return s.storeCopy(r, body(text), "envoy.roles.v1.send.session."+otherSession+".c1", true)
}

func (s *service) storeCopy(r nativeclient.Role, body, origin string, push bool) string {
	s.mu.Lock()
	s.seq++
	id := s.putLocked(r, body, origin)
	s.mu.Unlock()
	if push {
		s.push(r)
	}
	return id
}

func (s *service) putLocked(r nativeclient.Role, body, origin string) string {
	id := fmt.Sprintf("%0*x", numberInCopy, s.mailboxes) + copyName(s.seq)[numberInCopy:]
	s.mail[r] = append(s.mail[r], &letter{copy: native.RoleMailCopy{
		Copy: id, Seq: s.seq, FirstAt: uint64(time.Now().UnixMilli()), PublicationDigest: id, OriginSubject: origin, OriginProject: r.Project, Body: body,
	}})
	return id
}

func (s *service) push(r nativeclient.Role) {
	l := s.leaseOf(r)
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	if l.free || l.session != mySession {
		return
	}
	raw := must(native.EncodeRolePush(native.RolePush{Role: r.Name, HolderEpoch: l.epoch}))
	if s.live != nil {
		s.live(l.authority, raw)
		return
	}
	if c == nil || l.authority != c.rights.Authority {
		return
	}
	time.AfterFunc(lag, func() {
		select {
		case <-c.over:
		default:
			c.events.Push(raw)
		}
	})
}

func (s *service) pushEachMinute(ctx context.Context, roles ...nativeclient.Role) {
	go func() {
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				for _, r := range roles {
					s.mu.Lock()
					waits := len(s.mail[r]) > 0 || !s.gaps[r].IsZero()
					s.mu.Unlock()
					if waits {
						s.push(r)
					}
				}
			case <-ctx.Done():
				return
			}
		}
	}()
}

func (s *service) with(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

func (s *service) take(r nativeclient.Role) (epoch uint64) {
	s.with(func() { epoch = s.grant(r, otherSession, "other").epoch })
	return epoch
}

func (s *service) lose(refuse error) {
	s.mu.Lock()
	c := s.conn
	s.conn, s.refuse = nil, refuse
	s.mu.Unlock()
	if c != nil {
		c.Close()
		c.events.Lost(errors.New("the server closed the connection"))
	}
}

func (s *service) sent(verb string, r nativeclient.Role) (all []request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, q := range s.requests {
		if q.Verb == verb && q.Role == r {
			all = append(all, q)
		}
	}
	return all
}

func (s *service) nth(verb string, r nativeclient.Role, n int) request {
	s.t.Helper()
	all := s.sent(verb, r)
	if len(all) < n {
		s.t.Fatalf("%d requests of %s went out for %s, want %d or more", len(all), verb, r, n)
	}
	return all[n-1]
}

func (s *service) last(verb string, r nativeclient.Role) request {
	s.t.Helper()
	return s.nth(verb, r, max(1, len(s.sent(verb, r))))
}

func (s *service) await(verb string, r nativeclient.Role, n int, step time.Duration) request {
	s.t.Helper()
	for begun := time.Now(); len(s.sent(verb, r)) < n && time.Since(begun) < time.Hour; {
		after(step)
	}
	return s.nth(verb, r, n)
}

func (s *service) unread(r nativeclient.Role) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.mail[r])
}

func (s *service) leaseOf(r nativeclient.Role) (l lease) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.leases[r] != nil {
		l = *s.leases[r]
	}
	return l
}

type given struct {
	At     time.Time
	Item   nativeclient.Item
	Text   string
	answer func(nativeclient.Answer) uint64
	ended  bool
}

type told struct {
	At time.Time
	nativeclient.Word
}

type host struct {
	t       testing.TB
	mu      sync.Mutex
	items   []*given
	words   []told
	answers func(*given) *nativeclient.Answer
	fails   func(*given) error
	busy    func(nativeclient.Word)
	flooded bool
}

const mostAtOnce = 1000

func (h *host) Give(_ context.Context, item nativeclient.Item, answer func(nativeclient.Answer) uint64) error {
	g := &given{At: time.Now(), Item: item, Text: "gap", answer: answer}
	switch {
	case item.Copy != nil:
		g.Text = item.Copy.Envelope.PayloadSummary
	case item.Unreadable != nil:
		g.Text = "unreadable"
	}
	h.mu.Lock()
	h.items = append(h.items, g)
	answers, fails := h.answers, h.fails
	if before := len(h.items) - mostAtOnce; before > 0 && h.items[before-1].At.Equal(g.At) {
		answers, fails = nil, nil
		if !h.flooded {
			h.flooded = true
			h.t.Errorf("the host got more than %d items at one moment, the last one %q of %s: something goes round without a pause", mostAtOnce, g.Text, item.Role)
		}
	}
	h.mu.Unlock()
	if fails != nil {
		if err := fails(g); err != nil {
			g.ended = true
			return err
		}
	}
	if answers != nil {
		if a := answers(g); a != nil {
			h.answer(g, *a)
		}
	}
	return nil
}

func (h *host) Tell(w nativeclient.Word) {
	h.mu.Lock()
	h.words = append(h.words, told{time.Now(), w})
	busy := h.busy
	h.mu.Unlock()
	if busy != nil {
		busy(w)
	}
}

func (h *host) answer(g *given, a nativeclient.Answer) uint64 {
	n := g.answer(a)
	h.mu.Lock()
	defer h.mu.Unlock()
	g.ended = true
	return n
}

func handles(*given) *nativeclient.Answer { return &nativeclient.Handled }

func (h *host) texts(r nativeclient.Role) (all []string) {
	for _, g := range h.of(r) {
		all = append(all, g.Text)
	}
	return all
}

func (h *host) of(r nativeclient.Role) (all []*given) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, g := range h.items {
		if g.Item.Role == r {
			all = append(all, g)
		}
	}
	return all
}

func (h *host) nth(r nativeclient.Role, n int) *given {
	h.t.Helper()
	all := h.of(r)
	if len(all) < n {
		h.t.Fatalf("the host got %d items of %s, want %d or more", len(all), r, n)
	}
	return all[n-1]
}

func (h *host) open(r nativeclient.Role) (all []*given) {
	for _, g := range h.of(r) {
		h.mu.Lock()
		ended := g.ended
		h.mu.Unlock()
		if !ended {
			all = append(all, g)
		}
	}
	return all
}

func (h *host) heard(r nativeclient.Role) (all []nativeclient.WordKind) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, w := range h.words {
		if w.Role == r {
			all = append(all, w.Kind)
		}
	}
	return all
}

type logs struct {
	mu  sync.Mutex
	all bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.all.Write(p)
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.all.String()
}

func (l *logs) lines(level string) (all []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for line := range strings.Lines(l.all.String()) {
		if strings.Contains(line, `"level":"`+level+`"`) {
			all = append(all, line)
		}
	}
	return all
}

type rig struct {
	*nativeclient.Session
	svc    *service
	host   *host
	logs   *logs
	config nativeclient.Config
}

func newRig(t testing.TB, roles ...nativeclient.Role) *rig {
	r := &rig{svc: newService(t), host: &host{t: t, answers: handles}, logs: &logs{}}
	r.config = nativeclient.Config{
		Session: mySession, ClientInstanceID: myProcess, Roles: roles, Host: r.host, Rights: rights("full"), Dial: r.svc.dial,
		Presence: func() native.Presence {
			return native.Presence{Plugin: "test", PluginVersion: "1", MachineID: "m", Host: "h", Dir: "/", Title: "t"}
		},
		Log: slog.New(slog.NewJSONHandler(r.logs, nil)),
	}
	return r
}

func (r *rig) start(t testing.TB) {
	t.Helper()
	s, err := nativeclient.StartWatched(t, r.config)
	if err != nil {
		t.Fatal(err)
	}
	r.Session = s
	t.Cleanup(s.Close)
}

func after(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func TestAStartHoldsTheRoleAndGivesItsMail(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.svc.store(reviewer, "one")
		r.svc.store(reviewer, "two")
		r.start(t)
		after(2 * time.Second)
		if got := r.host.texts(reviewer); !slices.Equal(got, []string{"one", "two"}) {
			t.Errorf("the host got %q", got)
		}
		if got := r.host.heard(reviewer); !slices.Equal(got, []nativeclient.WordKind{nativeclient.WordHeld}) {
			t.Errorf("the host heard %q", got)
		}
		if n := r.svc.unread(reviewer); n != 0 {
			t.Errorf("%d messages are still unread", n)
		}
	})
}

func wantHeard(t testing.TB, r *rig, role nativeclient.Role, want ...nativeclient.WordKind) {
	t.Helper()
	if got := r.host.heard(role); !slices.Equal(got, want) {
		t.Errorf("the host heard %q of %s, want %q", got, role, want)
	}
}

func wantTexts(t testing.TB, r *rig, role nativeclient.Role, want ...string) {
	t.Helper()
	if got := r.host.texts(role); !slices.Equal(got, want) {
		t.Errorf("the host got %q of %s, want %q", got, role, want)
	}
}

func wantHeld(t testing.TB, r *rig, role nativeclient.Role, epoch uint64) {
	t.Helper()
	if l := r.svc.leaseOf(role); !tenureMine(l) || l.epoch != epoch {
		t.Errorf("the lease of %s is %+v, want this process with the epoch %d", role, l, epoch)
	}
}

func hostAnswers(r *rig, answers func(*given) *nativeclient.Answer) {
	r.host.mu.Lock()
	defer r.host.mu.Unlock()
	r.host.answers = answers
}

func wordsOf(r *rig, role nativeclient.Role, kinds ...nativeclient.WordKind) (all []told) {
	r.host.mu.Lock()
	defer r.host.mu.Unlock()
	for _, w := range r.host.words {
		if w.Role == role && (len(kinds) == 0 || slices.Contains(kinds, w.Kind)) {
			all = append(all, w)
		}
	}
	return all
}

type logLine struct {
	Time     time.Time `json:"time"`
	Level    string    `json:"level"`
	Msg      string    `json:"msg"`
	Role     string    `json:"role"`
	Epoch    uint64    `json:"epoch"`
	WaitsFor string    `json:"waits_for"`
	Since    time.Time `json:"since"`
	Copy     string    `json:"copy"`
}

func logOf(t testing.TB, r *rig, role nativeclient.Role) (all []logLine) {
	t.Helper()
	for text := range strings.Lines(r.logs.String()) {
		var line logLine
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatalf("a line of the log cannot be read: %v: %s", err, text)
		}
		if line.Role == role.String() {
			all = append(all, line)
		}
	}
	return all
}
