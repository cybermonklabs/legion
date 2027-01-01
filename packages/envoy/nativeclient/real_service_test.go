package nativeclient_test

import (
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

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolemailbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice/server"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
	"github.com/cybermonklabs/legion/packages/envoy/rolelease"
)

type realCall struct {
	at      time.Time
	session string
	verb    string
	body    string
	answers []string
}

type realTreatment struct {
	loseRequest, loseAnswer bool
	requestLate, answerLate time.Duration
	answer                  []byte
}

type realService struct {
	t      testing.TB
	world  *storetest.World
	stores roleservice.Stores
	log    *logs
	begin  time.Time

	mu     sync.Mutex
	engine *roleservice.Engine
	stop   context.CancelFunc
	links  []*realLink
	calls  []*realCall
	treat  func(c *realCall, n int) *realTreatment
	landed func(storetest.Call) error
	last   time.Time
}

type realNotices struct {
	roleservice.Notices
	svc *realService
}

func (n realNotices) Push(ctx context.Context, subject string, body []byte) error {
	n.svc.push(subject, body)
	return n.Notices.Push(ctx, subject, body)
}

func newRealService(t testing.TB) *realService {
	return newRealServiceOn(t, nil)
}

func newRealServiceOn(t testing.TB, change func(*roleservice.Stores)) *realService {
	s := &realService{t: t, world: storetest.NewWorldOn(time.Now), log: &logs{}, begin: time.Now()}
	stores := s.world.Stores()
	stores.Notices = realNotices{stores.Notices, s}
	if change != nil {
		change(&stores)
	}
	s.stores = storetest.Around(stores, func(_ context.Context, call storetest.Call, do func() error) error {
		err := do()
		s.mu.Lock()
		landed := s.landed
		s.mu.Unlock()
		if err != nil || landed == nil {
			return err
		}
		return landed(call)
	})
	s.startsEngine()
	return s
}

func (s *realService) startsEngine() {
	engine := roleservice.New(s.stores, roleservice.Options{
		Now: s.instant, Logger: slog.New(slog.NewTextHandler(s.log, nil)), Signals: roleservice.NewSignals(metrics.New()),
	})
	passes, stop := context.WithCancel(s.t.Context())
	s.mu.Lock()
	last := s.stop
	s.engine, s.stop = engine, stop
	s.mu.Unlock()
	if last != nil {
		last()
	}
	s.t.Cleanup(stop)
	go engine.Run(passes)
}

func (s *realService) present() *roleservice.Engine {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.engine
}

func (s *realService) instant() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last = s.last.Add(time.Microsecond)
	if now := s.world.Now(); now.After(s.last) {
		s.last = now
	}
	return s.last
}

func realScope(projects ...string) native.TokenAnswer {
	return native.TokenAnswer{Scope: native.RoleScopeNamed, Projects: projects, OnBehalfOf: "person:ada@example.com"}
}

func realRights(t testing.TB, session string, projects ...string) nativeclient.Rights {
	t.Helper()
	r, err := nativeclient.NewRights(session, realScope(projects...))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

type realLink struct {
	s       *realService
	session string
	live    string
	replies string
	events  nativeclient.Events
	over    chan struct{}
	once    sync.Once
}

func (s *realService) dial(session string) nativeclient.Dial {
	return func(_ context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		live, err := native.SessionLiveSubject(session, rights.Context)
		if err != nil {
			return nil, err
		}
		replies, err := native.SessionReplyPrefix(session, rights.Context)
		if err != nil {
			return nil, err
		}
		l := &realLink{s: s, session: session, live: live, replies: replies, events: events, over: make(chan struct{})}
		s.links = append(s.links, l)
		return l, nil
	}
}

func (l *realLink) Close() { l.once.Do(func() { close(l.over) }) }

func (l *realLink) isOver() bool {
	select {
	case <-l.over:
		return true
	default:
		return false
	}
}

type realPending struct {
	l      *realLink
	answer chan []byte
}

func (p *realPending) Answer(ctx context.Context) ([]byte, error) {
	select {
	case raw := <-p.answer:
		return raw, nil
	case <-ctx.Done():
		return nil, nativeclient.ErrNoAnswer
	case <-p.l.over:
		return nil, errClosed
	}
}

func (l *realLink) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	if l.isOver() {
		return nil, errClosed
	}
	verb := strings.Split(subject, ".")[3]
	c := &realCall{at: time.Now(), session: l.session, verb: verb, body: string(body)}
	s := l.s
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, c)
	var how realTreatment
	if s.treat != nil {
		n := 0
		for _, before := range s.calls {
			if before.verb == verb && before.session == l.session {
				n++
			}
		}
		if t := s.treat(c, n); t != nil {
			how = *t
		}
	}
	p := &realPending{l: l, answer: make(chan []byte, 1)}
	reply := l.replies + "." + native.RoleReplyToken + "." + id
	if how.loseRequest {
		return p, nil
	}
	time.AfterFunc(lag+how.requestLate, func() {
		raw := how.answer
		if raw == nil {
			raw = s.serve(verb, l.session, subject, reply, header, body)
		}
		said := string(raw)
		if how.loseAnswer {
			said += " (never arrives)"
		}
		s.mu.Lock()
		c.answers = append(c.answers, fmt.Sprintf("%.2f %s", time.Since(s.begin).Seconds(), said))
		s.mu.Unlock()
		if raw != nil && !how.loseAnswer {
			time.AfterFunc(lag+how.answerLate, func() { p.answer <- raw })
		}
	})
	return p, nil
}

func (s *realService) serve(verb, session, subject, reply string, header nats.Header, body []byte) []byte {
	if verb != native.HeartbeatVerb {
		return server.AnswerCall(s.present(), nil, slog.New(slog.NewTextHandler(s.log, nil)), subject, reply, header, body)
	}
	request, err := native.DecodeHeartbeatRequest(body, session)
	if err != nil {
		s.t.Errorf("a heartbeat cannot be read: %v: %s", err, body)
		return nil
	}
	a := native.HeartbeatAnswer{RequestID: request.RequestID, Presence: native.HeartbeatPresenceStands}
	if request.Presence == nil {
		s.world.Gone(session, request.End)
		a.Presence = native.HeartbeatPresenceEnded
	} else {
		s.world.Seen(session, request.Presence.ClientInstanceID)
	}
	return must(native.EncodeHeartbeatAnswer(a))
}

func (s *realService) push(subject string, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.links {
		if l.live == subject {
			time.AfterFunc(lag, func() {
				if !l.isOver() {
					l.events.Push(body)
				}
			})
		}
	}
}

func (s *realService) breaks() {
	s.mu.Lock()
	links := slices.Clone(s.links)
	s.mu.Unlock()
	for _, l := range links {
		if !l.isOver() {
			l.Close()
			l.events.Lost(errClosed)
		}
	}
}

func realRole(r nativeclient.Role) rolelease.Role {
	return rolelease.Role{Project: r.Project, Name: r.Name}
}

func (s *realService) send(r nativeclient.Role, text string) {
	s.t.Helper()
	by := rolelease.Caller{Kind: rolelease.CallerSession, Principal: "somebody", Session: "ses_sender", Projects: []string{r.Project}}
	s.sends(r, text, by, "envoy.roles.v1.send.session.ses_sender."+strings.Repeat("d", 64), []byte(body(text)))
}

func (s *realService) sendFrom(r nativeclient.Role, text, project string) {
	s.t.Helper()
	event := fmt.Sprintf(`{"id":1,"type":"comment.created","issue_key":"%[1]s-4","project":"%[1]s","actor":{"kind":"user","id":"ada"},"payload":{}}`, project)
	envelope := must(json.Marshal(map[string]any{
		"event_id": "e-" + text, "source": "dispatch", "source_event_id": "s-" + text, "topic": "notifications.role.reviewer",
		"dedupe_key": text, "trace_id": "t-" + text, "issued_at": 1798387190, "payload_summary": text, "payload": event,
	}))
	s.sends(r, text, rolelease.Caller{Kind: rolelease.CallerDispatch, Principal: "dispatch-1", SeesAll: true}, "envoy.roles.v1.send.dispatch.dispatch-1", envelope)
}

func (s *realService) sends(r nativeclient.Role, id string, by rolelease.Caller, origin string, envelope []byte) {
	s.t.Helper()
	answer, err := s.present().Send(context.Background(), by, roleservice.SendRequest{
		Role: r.Name, Project: r.Project, ID: id, Origin: origin, Mode: rolelease.ModeOrdinary, Envelope: envelope,
	})
	if err != nil || answer.Result != rolelease.SendStored && answer.Result != rolelease.SendDelivered {
		s.t.Errorf("the message %s is not taken: %+v, %v", id, answer, err)
	}
}

func (s *realService) leaseOf(r nativeclient.Role) rolelease.Lease {
	s.t.Helper()
	record, err := s.world.Leases.Read(context.Background(), realRole(r).Key())
	if err != nil || !record.Found {
		return rolelease.Lease{}
	}
	l, err := rolelease.DecodeLease(realRole(r), record.Value)
	if err != nil {
		s.t.Error(err)
	}
	return l
}

func (s *realService) copies(r nativeclient.Role) (all []rolemailbox.Copy) {
	s.t.Helper()
	ctx := context.Background()
	waiting, err := s.world.Mail.Subjects(ctx, rolemailbox.Name(realRole(r).Mailbox()))
	for _, subject := range waiting {
		var c rolemailbox.Copy
		if err == nil {
			c, err = s.world.Mail.Read(ctx, subject)
			all = append(all, c)
		}
	}
	if err != nil {
		s.t.Error(err)
	}
	return all
}

func (s *realService) unread(r nativeclient.Role) int {
	s.t.Helper()
	return len(s.copies(r))
}

func (s *realService) order() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var all strings.Builder
	for _, c := range s.calls {
		fmt.Fprintf(&all, "%8.2f %s %s %s\n", c.at.Sub(s.begin).Seconds(), c.session[len(c.session)-2:], c.verb, c.body)
		for _, a := range c.answers {
			fmt.Fprintf(&all, "             served at %s\n", a)
		}
	}
	return all.String()
}

type realCaller struct {
	s                *realService
	session, process string
	rights           nativeclient.Rights
}

func (s *realService) other(session string, projects ...string) *realCaller {
	if len(projects) == 0 {
		projects = []string{"ACME", "OPS"}
	}
	c := &realCaller{s: s, session: session, process: "other", rights: realRights(s.t, session, projects...)}
	s.world.Seen(session, c.process)
	ctx := s.t.Context()
	go func() {
		beat := time.NewTicker(90 * time.Second)
		defer beat.Stop()
		for {
			select {
			case <-beat.C:
				s.world.Seen(session, c.process)
			case <-ctx.Done():
				return
			}
		}
	}()
	return c
}

func (s *realService) asks(session string, under nativeclient.Rights, verb string, body []byte) []byte {
	subject, err := native.RoleCallSubject(verb, session, under.Context)
	replies, err2 := native.SessionReplyPrefix(session, under.Context)
	if err := errors.Join(err, err2); err != nil {
		s.t.Error(err)
		return nil
	}
	return s.serve(verb, session, subject, replies+"."+native.RoleReplyToken+".x", nats.Header{native.RoleAuthorityHeader: {under.Authority}}, body)
}

func (c *realCaller) call(verb string, body []byte, err error) []byte {
	c.s.t.Helper()
	if err != nil {
		c.s.t.Fatal(err)
	}
	at := time.Now()
	raw := c.s.asks(c.session, c.rights, verb, body)
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.calls = append(c.s.calls, &realCall{at: at, session: c.session, verb: verb, body: string(body), answers: []string{"once " + string(raw)}})
	return raw
}

func (c *realCaller) claim(r nativeclient.Role, mode string, seen uint64) native.RoleClaimAnswer {
	c.s.t.Helper()
	ask := native.RoleClaimRequest{Role: r.Name, Project: r.Project, ClientInstanceID: c.process, Mode: mode}
	if seen != 0 {
		ask.IfEpoch = &seen
	}
	body, err := native.EncodeRoleClaimRequest(ask)
	a, err := native.DecodeRoleClaimAnswer(c.call(native.RoleCallVerbClaim, body, err))
	if err != nil {
		c.s.t.Fatal(err)
	}
	return a
}

func (c *realCaller) release(r nativeclient.Role, epoch uint64, mode string) native.RoleEndAnswer {
	c.s.t.Helper()
	body, err := native.EncodeRoleReleaseRequest(native.RoleReleaseRequest{HeldRole: native.HeldRole{Role: r.Name, Project: r.Project, HolderEpoch: epoch}, Mode: mode})
	a, err := native.DecodeRoleEndAnswer(c.call(native.RoleCallVerbRelease, body, err))
	if err != nil {
		c.s.t.Fatal(err)
	}
	return a
}

func (s *realService) keepsOldLease(r nativeclient.Role) (comesBack func()) {
	key := realRole(r).Key()
	old, err := s.world.Leases.Read(context.Background(), key)
	if err != nil || !old.Found {
		s.t.Fatalf("no lease of %s: %v", r, err)
	}
	return func() { s.putsBack(key, old.Value) }
}

func (s *realService) putsBack(key string, older []byte) {
	s.t.Helper()
	now, err := s.world.Leases.Read(context.Background(), key)
	landed := false
	if err == nil {
		landed, err = s.world.Leases.Write(context.Background(), key, older, now.Revision)
	}
	if err != nil || !landed {
		s.t.Errorf("the older lease of %s does not come back: %v", key, err)
	}
}

func (s *realService) losesLeases() {
	s.world.Leases.Lose()
	s.group(func(g *roleservice.Group) { g.LeasesLostAt = time.Now() })
}

const nextSession = "01a2a80a-e8ad-7241-9081-1218b905fe02"

type realRig struct {
	*rig
	real *realService
}

func newRealRig(t testing.TB, roles ...nativeclient.Role) *realRig {
	s := newRealService(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the calls:\n%s\nthe service's log:\n%s", s.order(), s.log)
		}
	})
	return newRealRigOn(t, s, mySession, myProcess, "", roles...)
}

func newRealRigOn(t testing.TB, s *realService, session, process, previous string, roles ...nativeclient.Role) *realRig {
	r := &realRig{rig: &rig{host: &host{t: t, answers: handles}, logs: &logs{}}, real: s}
	r.config = nativeclient.Config{
		Session: session, ClientInstanceID: process, PreviousSession: previous, Roles: roles, Host: r.host,
		Rights: realRights(t, session, "ACME", "OPS"), Dial: s.dial(session),
		Presence: func() native.Presence {
			return native.Presence{Plugin: "test", PluginVersion: "1", MachineID: "m", Host: "h", Dir: "/", Title: "t"}
		},
		Log: slog.New(slog.NewJSONHandler(r.logs, nil)),
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the log of %s in %s:\n%s", process, session, r.logs)
		}
	})
	return r
}

const (
	soft, hard        = native.RoleClaimModeSoft, native.RoleClaimModeHard
	release, handBack = native.RoleReleaseModeRelease, native.RoleReleaseModeHandBack
)

const (
	held       = nativeclient.WordHeld
	lost       = nativeclient.WordLost
	pendingNow = nativeclient.WordPending
	notAllowed = nativeclient.WordNotAllowed
)

func playReal(t *testing.T, order func(t *testing.T, r *realRig), roles ...nativeclient.Role) {
	t.Helper()
	t.Parallel()
	synctest.Test(t, func(t *testing.T) { order(t, newRealRig(t, roles...)) })
}

func (r *realRig) wantHolder(t *testing.T, role nativeclient.Role, session string) uint64 {
	t.Helper()
	l := r.real.leaseOf(role)
	got := ""
	if l.Holder != nil {
		got = l.Holder.Session
	}
	if got != session {
		t.Errorf("%s holds %s at %v, want %q", got, role, time.Since(r.real.begin), session)
	}
	return l.Epoch
}

func (r *realRig) wantAllRead(t *testing.T, role nativeclient.Role) {
	t.Helper()
	if n := r.real.unread(role); n != 0 {
		t.Errorf("%d messages of %s are still unread at %v", n, role, time.Since(r.real.begin))
	}
}

func (s *realService) group(change func(*roleservice.Group)) {
	g := roleservice.Group{Side: roleservice.SideService}
	change(&g)
	s.world.Serve(roleservice.Groups{Small: g, Rest: g})
}

func (s *realService) losesFirst(verb string, how realTreatment) {
	s.treat = func(c *realCall, n int) *realTreatment {
		if c.verb == verb && n == 1 {
			return &how
		}
		return nil
	}
}

func TestRealServiceAMessageGoesFromTheClaimToItsReceipt(t *testing.T) {
	playReal(t, func(t *testing.T, r *realRig) {
		r.real.send(reviewer, "before")
		r.start(t)
		after(2 * time.Second)
		r.real.send(reviewer, "after")
		after(2 * time.Second)
		wantHeard(t, r.rig, reviewer, held)
		wantTexts(t, r.rig, reviewer, "before", "after")
		r.wantAllRead(t, reviewer)
	}, reviewer)
}

func TestRealServiceTwoSessionsAndOneRole(t *testing.T) {
	playReal(t, func(t *testing.T, r *realRig) {
		other := r.real.other(otherSession)
		first := other.claim(reviewer, soft, 0)
		r.start(t)
		after(2 * time.Second)
		wantHeard(t, r.rig, reviewer, lost)
		if words := wordsOf(r.rig, reviewer); len(words) == 0 || words[0].Holder == nil || words[0].Holder.Session != otherSession {
			t.Errorf("the host hears %+v, want that %s has the role", words, otherSession)
		}
		_ = r.Claim(reviewer, true)
		after(2 * time.Second)
		wantHeard(t, r.rig, reviewer, lost, held)
		r.wantHolder(t, reviewer, mySession)
		if a := other.release(reviewer, first.HolderEpoch, release); a.Result != native.RoleEndResultSuperseded {
			t.Errorf("the release of the epoch that is over is answered %+v", a)
		}
		hostAnswers(r.rig, func(*given) *nativeclient.Answer { return nil })
		r.real.send(reviewer, "open")
		after(time.Second)
		if a := other.claim(reviewer, soft, 0); a.Reason != native.RoleClaimRefusalHeldByOther || a.Holder == nil || a.Holder.Session != mySession {
			t.Errorf("the soft claim of the other session is answered %+v", a)
		}
		other.claim(reviewer, hard, 0)
		r.host.answer(r.host.nth(reviewer, 1), nativeclient.Handled)
		after(2 * time.Second)
		wantHeard(t, r.rig, reviewer, lost, held, lost)
		r.wantHolder(t, reviewer, otherSession)
		if n := r.real.unread(reviewer); n != 1 {
			t.Errorf("%d messages wait for the new holder, want 1", n)
		}
	}, reviewer)
}

func TestRealServiceARoleIsReleasedAndHandedBack(t *testing.T) {
	playReal(t, func(t *testing.T, r *realRig) {
		other := r.real.other(otherSession)
		r.start(t)
		after(2 * time.Second)
		r.Release(reviewer)
		r.HandBack(tester)
		after(2 * time.Second)
		r.wantHolder(t, reviewer, "")
		if a := other.claim(reviewer, soft, 0); a.Result != native.RoleClaimResultHeld {
			t.Errorf("a claim after the release is answered %+v", a)
		}
		before := r.wantHolder(t, tester, mySession)
		if a := other.claim(tester, soft, 0); a.Holder == nil || !a.Holder.HandedBack {
			t.Errorf("a claim after the hand-back is answered %+v", a)
		}
		_ = r.Claim(tester, false)
		after(2 * time.Second)
		wantHeard(t, r.rig, tester, held, held)
		if now := r.wantHolder(t, tester, mySession); now <= before {
			t.Errorf("the role that was handed back is held with %d again, and was with %d", now, before)
		}
		r.HandBack(tester)
		after(5*time.Minute + 2*time.Second)
		if a := other.claim(tester, soft, 0); a.Result != native.RoleClaimResultHeld {
			t.Errorf("a claim five minutes after the hand-back is answered %+v", a)
		}
		wantHeard(t, r.rig, reviewer, held)
	}, reviewer, tester)
}

func TestRealServiceTheProgramEndsAndTheNextSessionHasTheRole(t *testing.T) {
	playReal(t, func(t *testing.T, r *realRig) {
		r.start(t)
		after(2 * time.Second)
		r.real.send(reviewer, "open")
		after(time.Second)
		next := newRealRigOn(t, r.real, nextSession, myProcess, mySession, reviewer)
		next.start(t)
		after(2 * time.Second)
		wantHeard(t, next.rig, reviewer, held)
		r.wantHolder(t, reviewer, nextSession)
		r.End(context.Background())
		r.real.send(reviewer, "for the next")
		after(2 * time.Second)
		wantTexts(t, next.rig, reviewer, "for the next")
		next.End(context.Background())
		third := newRealRigOn(t, r.real, nextSession, "process-2", "", reviewer)
		third.start(t)
		after(2 * time.Second)
		wantHeard(t, third.rig, reviewer, held)
		third.Close()
		fourth := newRealRigOn(t, r.real, nextSession, "process-3", "", reviewer)
		fourth.start(t)
		after(2 * time.Second)
		wantHeard(t, fourth.rig, reviewer, pendingNow)
		r.real.send(reviewer, "for the fourth")
		after(7 * time.Minute)
		wantHeard(t, fourth.rig, reviewer, pendingNow, held)
		wantTexts(t, fourth.rig, reviewer, "for the fourth")
		r.wantAllRead(t, reviewer)
	}, reviewer)
}

func TestRealServiceTheRightsShrinkAndComeBack(t *testing.T) {
	playReal(t, func(t *testing.T, r *realRig) {
		r.real.world.Private(planner.Project, rolelease.No)
		r.start(t)
		after(2 * time.Second)
		r.SetRights(realRights(t, mySession, reviewer.Project))
		after(2 * time.Second)
		wantHeard(t, r.rig, planner, held, notAllowed)
		r.wantHolder(t, planner, "")
		r.real.send(reviewer, "under the narrow rights")
		r.real.send(planner, "waits")
		after(2 * time.Second)
		wantTexts(t, r.rig, reviewer, "under the narrow rights")
		r.SetRights(r.config.Rights)
		after(2 * time.Second)
		wantHeard(t, r.rig, planner, held, notAllowed, held)
		wantTexts(t, r.rig, planner, "waits")
		wantHeard(t, r.rig, reviewer, held)
	}, reviewer, planner)
}

func TestRealServiceTheLeasesAreLostAndMadeAgainEmpty(t *testing.T) {
	playReal(t, func(t *testing.T, r *realRig) {
		r.start(t)
		after(2 * time.Second)
		old := r.wantHolder(t, reviewer, mySession)
		r.wantHolder(t, tester, mySession)
		r.real.losesLeases()
		r.real.other(otherSession).claim(tester, soft, 0)
		r.real.send(reviewer, "after the loss")
		after(91 * time.Second)
		wantHeard(t, r.rig, reviewer, held)
		wantTexts(t, r.rig, reviewer, "after the loss")
		r.wantAllRead(t, reviewer)
		if now := r.wantHolder(t, reviewer, mySession); now <= old {
			t.Errorf("the epoch is %d after the loss, and was %d", now, old)
		}
		wantHeard(t, r.rig, tester, held, lost)
		r.wantHolder(t, tester, otherSession)
	}, reviewer, tester)
}

func TestRealServiceTheLeaseOfOneRoleGoesBackToAnOlderValue(t *testing.T) {
	playReal(t, func(t *testing.T, r *realRig) {
		other := r.real.other(otherSession)
		r.start(t)
		after(2 * time.Second)
		old := r.wantHolder(t, reviewer, mySession)
		wanted, unwanted := r.real.keepsOldLease(reviewer), r.real.keepsOldLease(tester)
		for _, role := range []nativeclient.Role{reviewer, tester} {
			other.claim(role, hard, 0)
		}
		after(91 * time.Second)
		other.release(reviewer, r.real.leaseOf(reviewer).Epoch, release)
		_ = r.Claim(reviewer, false)
		after(time.Second)
		wantHeard(t, r.rig, reviewer, held, lost, held)
		wantHeard(t, r.rig, tester, held, lost)
		wanted()
		unwanted()
		after(3 * time.Minute)
		r.real.send(reviewer, "after it")
		after(time.Second)
		wantHeard(t, r.rig, reviewer, held, lost, held)
		wantTexts(t, r.rig, reviewer, "after it")
		if now := r.wantHolder(t, reviewer, mySession); now <= old {
			t.Errorf("the epoch is %d in the end, and was %d", now, old)
		}
		wantHeard(t, r.rig, tester, held, lost)
		r.wantHolder(t, tester, "")
	}, reviewer, tester)
}

func TestRealServiceTheHostHearsOfAHolderThatTheSessionMaySee(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		isPublic rolelease.Answer
		holder   string
	}{
		"in a private project": {rolelease.No, ""},
		"in a public project":  {rolelease.Yes, otherSession},
	} {
		t.Run(name, func(t *testing.T) {
			playReal(t, func(t *testing.T, r *realRig) {
				r.real.world.Private("CORE", run.isPublic)
				other := r.real.other(otherSession, "CORE")
				other.claim(reviewer, soft, 0)
				r.start(t)
				after(2 * time.Second)
				_ = r.Claim(reviewer, true)
				after(2 * time.Second)
				r.wantHolder(t, reviewer, mySession)
				other.claim(reviewer, hard, 0)
				r.real.send(reviewer, "for the other one")
				after(10 * time.Minute)
				wantHeard(t, r.rig, reviewer, lost, held, lost)
				for _, w := range wordsOf(r.rig, reviewer, lost) {
					holder := ""
					if w.Holder != nil {
						holder = w.Holder.Session
					}
					if holder != run.holder {
						t.Errorf("the host hears of the holder %q, want %q", holder, run.holder)
					}
				}
				r.wantHolder(t, reviewer, otherSession)
			}, reviewer)
		})
	}
}

func TestRealServiceAProgramGoesOnUnderOtherProjects(t *testing.T) {
	playReal(t, func(t *testing.T, r *realRig) {
		r.start(t)
		after(2 * time.Second)
		next := newRealRigOn(t, r.real, nextSession, myProcess, mySession, reviewer)
		next.config.Rights = realRights(t, nextSession, reviewer.Project)
		next.start(t)
		after(5 * time.Minute)
		wantHeard(t, next.rig, reviewer, lost)
		r.wantHolder(t, reviewer, mySession)
		r.End(context.Background())
		_ = next.Claim(reviewer, false)
		after(time.Second)
		wantHeard(t, next.rig, reviewer, lost, held)
	}, reviewer)
}

func TestRealServiceTwoProcessesOfOneSession(t *testing.T) {
	playReal(t, func(t *testing.T, r *realRig) {
		r.start(t)
		after(2 * time.Second)
		twin := newRealRigOn(t, r.real, mySession, "process-2", "", reviewer)
		twin.start(t)
		after(time.Minute)
		_ = twin.Claim(reviewer, true)
		after(time.Second)
		r.real.send(reviewer, "one")
		after(5 * time.Minute)
		wantHeard(t, r.rig, reviewer, held, pendingNow)
		wantHeard(t, twin.rig, reviewer, pendingNow, held)
		wantTexts(t, r.rig, reviewer)
		wantTexts(t, twin.rig, reviewer, "one")
		r.wantAllRead(t, reviewer)
	}, reviewer)
}

func TestRealServiceAReadHasThreePages(t *testing.T) {
	playReal(t, func(t *testing.T, r *realRig) {
		var want []string
		for i := range 250 {
			want = append(want, fmt.Sprintf("m%03d", i))
			r.real.send(reviewer, want[i])
		}
		r.start(t)
		after(10 * time.Second)
		wantTexts(t, r.rig, reviewer, want...)
		r.wantAllRead(t, reviewer)
	}, reviewer)
}

func TestRealServiceTheSenderHearsOfARefusal(t *testing.T) {
	playReal(t, func(t *testing.T, r *realRig) {
		hostAnswers(r.rig, func(g *given) *nativeclient.Answer {
			if g.Text == "bad" {
				return &nativeclient.Never
			}
			return &nativeclient.Handled
		})
		r.start(t)
		after(time.Second)
		for _, text := range []string{"one", "bad", "two"} {
			r.real.send(reviewer, text)
		}
		after(2 * time.Second)
		wantTexts(t, r.rig, reviewer, "one", "bad", "two")
		r.wantAllRead(t, reviewer)
		if told := r.real.world.Notices(); len(told) != 1 || !strings.Contains(string(told[0].Body), "bad") {
			t.Errorf("the senders are told %+v", told)
		}
	}, reviewer)
}

func TestRealServiceTheMailboxesAreMadeAgain(t *testing.T) {
	playReal(t, func(t *testing.T, r *realRig) {
		for _, text := range []string{"one", "two", "three"} {
			r.real.send(reviewer, text)
		}
		r.start(t)
		after(10 * time.Second)
		r.real.world.Mail.Lose()
		r.real.send(reviewer, "from the start again")
		after(2 * time.Minute)
		wantTexts(t, r.rig, reviewer, "one", "two", "three", "from the start again")
		r.wantAllRead(t, reviewer)
	}, reviewer)
}

func TestRealServiceNobodyCanSayForFiveMinutesWhoHasTheRole(t *testing.T) {
	for what, order := range map[string]func(s *realService) (over func()){
		"the roles move": func(s *realService) func() {
			s.group(func(g *roleservice.Group) { g.Side = roleservice.SideMoving })
			return func() { s.group(func(*roleservice.Group) {}) }
		},
		"a listener serves them": func(s *realService) func() {
			s.group(func(g *roleservice.Group) { g.Side = roleservice.SideListener })
			return func() { s.group(func(*roleservice.Group) {}) }
		},
		"the clocks are apart": func(s *realService) func() {
			s.world.StoreBehind(time.Minute)
			return func() { s.world.StoreBehind(0) }
		},
		"the presences are lost": func(s *realService) func() {
			gone := &realCaller{s: s, session: otherSession, process: "gone", rights: realRights(s.t, otherSession, reviewer.Project)}
			gone.claim(reviewer, soft, 0)
			s.world.LosePresence()
			return func() {}
		},
	} {
		t.Run(what, func(t *testing.T) {
			playReal(t, func(t *testing.T, r *realRig) {
				over := order(r.real)
				r.start(t)
				after(5 * time.Minute)
				over()
				after(30 * time.Second)
				r.real.send(reviewer, "one")
				after(time.Second)
				r.wantHolder(t, reviewer, mySession)
				wantTexts(t, r.rig, reviewer, "one")
			}, reviewer)
		})
	}
}

func TestRealServiceASessionWhoseHeartbeatsAreLostReadsByItself(t *testing.T) {
	playReal(t, func(t *testing.T, r *realRig) {
		r.real.treat = func(c *realCall, _ int) *realTreatment {
			at := time.Since(r.real.begin)
			return &realTreatment{loseRequest: c.verb == native.HeartbeatVerb && at > time.Minute && at < 10*time.Minute}
		}
		r.start(t)
		after(8 * time.Minute)
		r.real.send(reviewer, "waits")
		after(95 * time.Second)
		wantTexts(t, r.rig, reviewer, "waits")
		r.wantAllRead(t, reviewer)
	}, reviewer)
}

func isOpenOnTheService(t *testing.T, isThere bool, what string) {
	t.Helper()
	if isThere {
		t.Errorf("the service now %s: want that here from now on, in place of isOpenOnTheService", what)
	}
}

// TestRealServiceNamesNobodyItsOwnLeaseUnderFewerRights and each other order that ends in isOpenOnTheService hold
// what the service does otherwise than its contract. Such an order fails in the build that repairs it, and then
// has to want the repair.
func TestRealServiceNamesNobodyItsOwnLeaseUnderFewerRights(t *testing.T) {
	playReal(t, func(t *testing.T, r *realRig) {
		r.real.world.Private(planner.Project, rolelease.No)
		r.real.losesFirst(native.RoleCallVerbClaim, realTreatment{loseAnswer: true})
		r.start(t)
		after(time.Second)
		r.SetRights(realRights(t, mySession, reviewer.Project))
		after(20 * time.Minute)
		wantHeard(t, r.rig, planner, notAllowed)
		a := r.real.other(otherSession).claim(planner, soft, 0)
		isOpenOnTheService(t, a.Result == native.RoleClaimResultHeld,
			"names a session its own lease under rights that do not see the role, so that the session can release it")
	}, planner)
}

func TestRealServicePushesNoGapWithoutMail(t *testing.T) {
	playReal(t, func(t *testing.T, r *realRig) {
		r.real.world.Private(planner.Project, rolelease.No)
		r.config.Rights = realRights(t, mySession, reviewer.Project)
		r.real.sendFrom(reviewer, "hidden", planner.Project)
		r.real.world.Pass(rolelease.CopyAge - time.Minute)
		r.start(t)
		after(5 * time.Minute)
		r.wantAllRead(t, reviewer)
		if r.real.leaseOf(reviewer).GapAt.IsZero() {
			t.Error("the service notes no gap")
		}
		isOpenOnTheService(t, slices.Equal(r.host.texts(reviewer), []string{"gap"}), "pushes each minute for five minutes after a gap, also if no mail waits")
	}, reviewer)
}

func TestRealServicePushesNoGapOfARestore(t *testing.T) {
	playReal(t, func(t *testing.T, r *realRig) {
		r.start(t)
		after(time.Minute)
		r.real.group(func(g *roleservice.Group) { g.RestoredAt = time.Now() })
		after(5 * time.Minute)
		isOpenOnTheService(t, slices.Equal(r.host.texts(reviewer), []string{"gap"}), "pushes each minute for five minutes after a restore of the mailboxes")
		r.real.send(reviewer, "next")
		after(time.Second)
		wantTexts(t, r.rig, reviewer, "gap", "next")
	}, reviewer)
}

func TestRealServiceGivesARoleAwayBeforeTheFirstHeartbeat(t *testing.T) {
	playReal(t, func(t *testing.T, r *realRig) {
		r.real.losesFirst(native.HeartbeatVerb, realTreatment{loseRequest: true})
		r.start(t)
		after(500 * time.Millisecond)
		r.wantHolder(t, reviewer, mySession)
		a := r.real.other(otherSession).claim(reviewer, soft, 0)
		isOpenOnTheService(t, a.Result != native.RoleClaimResultHeld, "keeps a role for its holder until the first heartbeat after the claim")
	}, reviewer)
}
