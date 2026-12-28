package nativeclient_test

import (
	"bytes"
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

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

const (
	mySession    = "01a2a80a-e8ad-7241-9081-1218b905fe01"
	otherSession = "01a2a80a-e8ad-7241-9081-1218b905fdad"
	myProcess    = "process-1"
	lag          = 50 * time.Millisecond // each way of a request
)

var (
	reviewer = nativeclient.Role{Project: "ACME", Name: "reviewer"}
	tester   = nativeclient.Role{Project: "ACME", Name: "tester"}
	planner  = nativeclient.Role{Project: "OPS", Name: "planner"}
)

// rights are the rights of the session under a name: "full" sees every role and message, and "narrow"
// no role of OPS and no message that is hidden.
func rights(name string) nativeclient.Rights {
	return nativeclient.Rights{Context: strings.Repeat(fmt.Sprintf("%x", name[0]%16), 64), Authority: name}
}

// request is one call that went out, or one heartbeat (Verb "heartbeat").
type request struct {
	At        time.Time
	Verb      string
	Role      nativeclient.Role
	Epoch     uint64
	Copy      string
	After     uint64 // of a catchup
	Authority string
	Body      string
	claim     native.RoleClaimRequest
	release   native.RoleReleaseRequest
	refuse    native.RoleRefuseRequest
	beat      native.HeartbeatRequest
}

// treatment is what the stand-in does with one request in place of its own answer.
type treatment struct {
	loseRequest bool
	loseAnswer  bool
	delay       time.Duration // more, before the service looks at the request
	answer      []byte        // in place of what the service would say; the service does nothing
}

type lease struct {
	session, process, authority string
	epoch                       uint64
	handedBack, free            bool
}

type letter struct {
	copy   native.RoleMailCopy
	hidden bool
}

// service stands in for the role service and the read service, by the shared contract. Its zero
// behaviour is that of a sound service; treat changes single answers.
type service struct {
	t  testing.TB
	mu sync.Mutex

	leases map[nativeclient.Role]*lease
	mail   map[nativeclient.Role][]*letter
	gaps   map[nativeclient.Role]time.Time
	epochs uint64
	seq    uint64

	requests []request
	// treat says what happens to a request: n counts the requests of its verb and role, from 1.
	treat func(r request, n int) *treatment
	// pageLooksAt is how many copies one page holds at most.
	pageLooksAt int

	// live delivers a push to the connection under authority, where conn is not the session's.
	live func(authority string, push []byte)

	conn     *connection
	conns    int
	refuse   error // of a dial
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
	if want := []string{"session", mySession, c.rights.Context}; !slices.Equal(parts[4:], want) {
		s.t.Errorf("a request goes out on %s, want it to end in %s", subject, strings.Join(want, "."))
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

// place holds a receipt or a refusal to the place of its copy, of which the copy's name is made here.
func (s *service) place(verb string, c native.RoleReceiptRequest) {
	if c.Copy != copyName(c.Seq) {
		s.t.Errorf("a %s of the copy %s names the place %d", verb, c.Copy, c.Seq)
	}
}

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

// unavailable is the answer to a call of verb that names a time to wait.
func unavailable(verb string, wait time.Duration) []byte {
	ms := uint64(wait.Milliseconds())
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

// arrives records r and says what happens to it. The caller holds mu.
func (s *service) arrives(r request) treatment {
	n := 1
	for _, before := range s.requests {
		if before.Verb == r.Verb && before.Role == r.Role {
			n++
		}
	}
	s.requests = append(s.requests, r)
	if s.treat != nil {
		if how := s.treat(r, n); how != nil {
			return *how
		}
	}
	return treatment{}
}

func (s *service) sees(authority string, r nativeclient.Role) bool {
	return authority != "narrow" || r.Project != planner.Project
}

func (l *lease) holder() *native.RoleLeaseHolder {
	if l.free {
		return nil
	}
	return &native.RoleLeaseHolder{Session: l.session, ClientInstanceID: l.process, HolderState: native.HolderLive, HandedBack: l.handedBack}
}

// serve answers r as the service does. The caller holds mu.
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
		switch {
		case !s.sees(r.Authority, r.Role):
			return claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed})
		case mine && !l.handedBack:
			l.authority = r.Authority
		case l != nil && !l.free && !l.handedBack && c.Mode == native.RoleClaimModeSoft && l.session != c.PreviousSessionID,
			l != nil && !l.free && c.IfEpoch != nil && *c.IfEpoch != l.epoch:
			return claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: l.holder()})
		default:
			l = s.grant(r.Role, mySession, c.ClientInstanceID)
			l.authority = r.Authority
		}
		return claimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: l.epoch})
	case native.RoleCallVerbRead:
		switch {
		case !s.sees(r.Authority, r.Role) && !mine:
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
			l.free, l.handedBack = r.release.Mode == native.RoleReleaseModeRelease, r.release.Mode == native.RoleReleaseModeHandBack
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

// body is the text of a sound message that says text.
func body(text string) string {
	raw, err := json.Marshal(map[string]any{
		"event_id": "e-" + text, "source": "agent", "source_event_id": "s-" + text, "topic": "notifications.role.reviewer",
		"dedupe_key": "d-" + text, "trace_id": "t-" + text, "issued_at": 1798387190, "payload_summary": text, "sender": map[string]string{"session_id": otherSession},
	})
	return string(must(raw, err))
}

// store puts a message for r into its mailbox and pushes. text also names the message.
func (s *service) store(r nativeclient.Role, text string) string {
	return s.storeCopy(r, body(text), "envoy.roles.v1.send.session."+otherSession+".c1", true)
}

// storeCopy puts any copy into r's mailbox and returns its name.
func (s *service) storeCopy(r nativeclient.Role, body, origin string, push bool) string {
	s.mu.Lock()
	s.seq++
	id := copyName(s.seq)
	s.mail[r] = append(s.mail[r], &letter{copy: native.RoleMailCopy{
		Copy: id, Seq: s.seq, FirstAt: uint64(time.Now().UnixMilli()), PublicationDigest: id, OriginSubject: origin, OriginProject: r.Project, Body: body,
	}})
	s.mu.Unlock()
	if push {
		s.push(r)
	}
	return id
}

// push says that there is mail, as the service does, to whoever holds r.
func (s *service) push(r nativeclient.Role) {
	s.mu.Lock()
	l, c := s.leases[r], s.conn
	s.mu.Unlock()
	if l == nil || l.free || l.session != mySession {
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

// pushEachMinute pushes for each role with mail or a gap each minute, as the service does, until ctx
// ends.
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

// with runs change on the service's state.
func (s *service) with(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

// take gives r to another session.
func (s *service) take(r nativeclient.Role) (epoch uint64) {
	s.with(func() { epoch = s.grant(r, otherSession, "other").epoch })
	return epoch
}

// lose ends the connection that stands. The next dial fails with refuse until it is nil again.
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

// sent are the requests of verb for r that went out, in order. r is the zero Role for a heartbeat.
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

// given is one item that the host got, and told one word.
type given struct {
	At     time.Time
	Item   nativeclient.Item
	Text   string // what the message says, or "gap"
	answer func(nativeclient.Answer) uint64
	ended  bool
}

type told struct {
	At time.Time
	nativeclient.Word
}

// host records what it gets. It answers each item as answers says, or leaves it open where answers
// is nil or returns nil.
type host struct {
	mu      sync.Mutex
	items   []*given
	words   []told
	answers func(*given) *nativeclient.Answer
	fails   func(*given) error // the error that Give returns
}

func (h *host) Give(_ context.Context, item nativeclient.Item, answer func(nativeclient.Answer) uint64) error {
	g := &given{At: time.Now(), Item: item, Text: "gap", answer: answer}
	if item.Copy != nil {
		g.Text = item.Copy.Envelope.PayloadSummary
	}
	h.mu.Lock()
	h.items = append(h.items, g)
	answers, fails := h.answers, h.fails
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
	defer h.mu.Unlock()
	h.words = append(h.words, told{time.Now(), w})
}

// answer answers g and returns the number that the library gives back.
func (h *host) answer(g *given, a nativeclient.Answer) uint64 {
	n := g.answer(a)
	h.mu.Lock()
	defer h.mu.Unlock()
	g.ended = true
	return n
}

func handles(*given) *nativeclient.Answer { return &nativeclient.Handled }

// texts are what the items of r say, in the order in which the host got them.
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

// open are the items of r that have no answer, in order.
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

// heard are the kinds of the words about r, in order.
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

// logs is what the library logged, one JSON object to a line.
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

// lines are the lines at level, such as "ERROR".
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

// rig is one session on the stand-in. Its clock is that of the synctest bubble in which it is made.
type rig struct {
	*nativeclient.Session
	svc    *service
	host   *host
	logs   *logs
	config nativeclient.Config
}

func newRig(t testing.TB, roles ...nativeclient.Role) *rig {
	r := &rig{svc: newService(t), host: &host{answers: handles}, logs: &logs{}}
	r.config = nativeclient.Config{
		Session: mySession, ClientInstanceID: myProcess, Roles: roles, Host: r.host, Rights: rights("full"), Dial: r.svc.dial,
		Presence: func() native.Presence {
			return native.Presence{Plugin: "test", PluginVersion: "1", MachineID: "m", Host: "h", Dir: "/", Title: "t"}
		},
		Log: slog.New(slog.NewJSONHandler(r.logs, nil)),
	}
	return r
}

// start starts the session and closes it at the end of the test.
func (r *rig) start(t testing.TB) {
	t.Helper()
	s, err := nativeclient.Start(r.config)
	if err != nil {
		t.Fatal(err)
	}
	r.Session = s
	t.Cleanup(s.Close)
}

// after lets d pass and waits until everything that it brought is done.
func after(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func TestAStartHoldsTheRoleAndGivesItsMail(t *testing.T) {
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
