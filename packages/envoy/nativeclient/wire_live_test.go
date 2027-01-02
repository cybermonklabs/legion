//go:build natslive

package nativeclient_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

type wire struct {
	*rig
	server *testnats.Granted
	hub    *nats.Conn
	name   string
	drops  nativeclient.NATSDrops
	under  []nativeclient.Rights

	mu        sync.Mutex
	published []*nats.Msg
	first     []string
	sends     []wireSend
	dials     int
	refused   []error
}

type wireSend struct {
	at      time.Time
	subject string
}

func newWire(t *testing.T, signIns ...native.TokenAnswer) *wire {
	t.Helper()
	w := &wire{rig: newRig(t, reviewer), name: "the host of " + t.Name()}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the library logged:\n%s", w.logs)
		}
	})
	var users []testnats.GrantedUser
	for _, answer := range signIns {
		seed, public := testnats.User(t)
		under, err := nativeclient.NewRights(mySession, answer,
			testnats.SeedOption(t, seed), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
				w.mu.Lock()
				defer w.mu.Unlock()
				w.refused = append(w.refused, err)
			}))
		if err != nil {
			t.Fatal(err)
		}
		w.under = append(w.under, under)
		users = append(users, testnats.GrantedUser{Public: public, Grant: wireGrant(t, under.Context)})
	}
	w.server = testnats.StartGranted(t, users...)
	hub, err := testnats.ConnectSeed(t, w.server.AdminURL, "", nats.NoEcho())
	if err != nil {
		t.Fatalf("connect the services' side: %v", err)
	}
	t.Cleanup(hub.Close)
	w.hub = hub
	w.svc.live = func(authority string, push []byte) {
		for _, under := range w.under {
			if under.Authority == authority {
				w.say(t, native.SessionLivePrefix+mySession+"."+under.Context, push)
			}
		}
	}
	w.config.Rights = w.under[0]
	w.config.Times = nativeclient.Times{
		Repeat: 200 * time.Millisecond, RepeatList: 400 * time.Millisecond, RepeatMost: time.Second, PauseLeast: 50 * time.Millisecond, ClaimMost: 300 * time.Millisecond,
		Heartbeat: 300 * time.Millisecond, HeartbeatAnswer: 200 * time.Millisecond, HeartbeatMost: 200 * time.Millisecond,
		End: 2 * time.Second, Farewell: 2 * time.Second,
	}
	w.reach(w.server.URL())
	return w
}

func wireGrant(t *testing.T, contextID string) testnats.Grant {
	t.Helper()
	raw, err := os.ReadFile("../../contracts/fixtures/native-session-grant.json")
	if err != nil {
		t.Fatal(err)
	}
	var grant struct {
		SessionID string   `json:"session_id"`
		ContextID string   `json:"context_id"`
		Publish   []string `json:"publish"`
		Subscribe []string `json:"subscribe"`
	}
	fixture := json.NewDecoder(bytes.NewReader(raw))
	fixture.DisallowUnknownFields()
	if err := fixture.Decode(&grant); err != nil {
		t.Fatal(err)
	}
	if len(grant.Publish) == 0 || len(grant.Subscribe) == 0 {
		t.Fatalf("the grant's file allows everything: %s", raw)
	}
	ours := strings.NewReplacer(grant.SessionID, mySession, grant.ContextID, contextID)
	for _, subjects := range [][]string{grant.Publish, grant.Subscribe} {
		for i, subject := range subjects {
			subjects[i] = ours.Replace(subject)
		}
	}
	return testnats.Grant{Publish: testnats.GrantRules{Allow: grant.Publish}, Subscribe: testnats.GrantRules{Allow: grant.Subscribe}}
}

func (w *wire) reach(uri string) {
	dial := nativeclient.NATS(nativeclient.NATSConfig{Servers: []string{uri}, Session: mySession, Name: w.name, Drops: &w.drops})
	w.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
		c, err := dial(ctx, rights, events)
		if err != nil {
			return nil, err
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		w.dials++
		return wireConnection{c, w}, nil
	}
}

type wireConnection struct {
	nativeclient.Connection
	w *wire
}

func (c wireConnection) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	c.w.mu.Lock()
	c.w.sends = append(c.w.sends, wireSend{time.Now(), subject})
	c.w.mu.Unlock()
	return c.Connection.Send(subject, header, body, id)
}

func (w *wire) serve(t *testing.T) {
	t.Helper()
	if _, err := w.hub.Subscribe(">", func(m *nats.Msg) {
		if strings.HasPrefix(m.Subject, "$SYS.") {
			return
		}
		w.mu.Lock()
		first := len(w.published) == 0
		w.published = append(w.published, m)
		w.mu.Unlock()
		if first {
			listed := liveListed(t, w.server.Server, w.name)
			w.mu.Lock()
			w.first = listed
			w.mu.Unlock()
		}
		parts := strings.Split(m.Subject, ".")
		if len(parts) != 7 {
			t.Errorf("the session publishes on %s", m.Subject)
			return
		}
		r := w.svc.read(parts[3], m.Header, m.Data)
		w.svc.mu.Lock()
		how := w.svc.arrives(r)
		raw := how.answer
		if raw == nil && !how.loseRequest {
			raw = w.svc.serve(r)
		}
		w.svc.mu.Unlock()
		if !how.loseRequest && !how.loseAnswer {
			to := m.Reply
			if r.Verb == native.HeartbeatVerb {
				to = "_INBOX_envoy.session." + parts[5] + "." + parts[6] + ".catchup." + r.beat.RequestID
			}
			w.say(t, to, raw)
		}
	}); err != nil {
		t.Fatalf("serve: %v", err)
	}
	if err := w.hub.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("serve: %v", err)
	}
}

func (w *wire) say(t *testing.T, subject string, body []byte) {
	if err := w.hub.Publish(subject, body); err != nil && !errors.Is(err, nats.ErrConnectionClosed) {
		t.Errorf("publish on %s: %v", subject, err)
	}
}

func (w *wire) messages(rights *nativeclient.Rights) (all []*nats.Msg) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, m := range w.published {
		if rights == nil || strings.HasSuffix(m.Subject, "."+rights.Context) {
			all = append(all, m)
		}
	}
	return all
}

func (w *wire) judge(t *testing.T, rights nativeclient.Rights) {
	t.Helper()
	replies, err := native.SessionReplyPrefix(mySession, rights.Context)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, m := range w.messages(&rights) {
		verb := strings.Split(m.Subject, ".")[3]
		header := nats.Header{native.RoleAuthorityHeader: {rights.Authority}}
		subject, err := native.RoleCallSubject(verb, mySession, rights.Context)
		if verb == native.HeartbeatVerb {
			header = nil
			subject, err = native.SessionServiceSubject(verb, mySession, rights.Context)
		}
		if err != nil || m.Subject != subject {
			t.Errorf("a %s goes out on %s, want %s (%v)", verb, m.Subject, subject, err)
		}
		if len(m.Header) != len(header) || !slices.Equal(m.Header[native.RoleAuthorityHeader], header[native.RoleAuthorityHeader]) {
			t.Errorf("a %s goes out with the header %v, want %v", verb, m.Header, header)
		}
		if verb == native.HeartbeatVerb {
			if m.Reply != "" {
				t.Errorf("a heartbeat asks for its answer on %s, want no address", m.Reply)
			}
			continue
		}
		if !regexp.MustCompile(`^`+regexp.QuoteMeta(replies)+`\.roles\.[0-9a-f]{32}$`).MatchString(m.Reply) || seen[m.Reply] {
			t.Errorf("a %s asks for its answer on %s, want a new address below %s.roles", verb, m.Reply, replies)
		}
		seen[m.Reply] = true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.refused) != 0 {
		t.Errorf("the server refused the session: %v", w.refused)
	}
}

func wireVerbs(messages []*nats.Msg) (verbs []string) {
	for _, m := range messages {
		verbs = append(verbs, strings.Split(m.Subject, ".")[3])
	}
	return verbs
}

func wireSubscriptions(rights nativeclient.Rights) []string {
	own := mySession + "." + rights.Context
	return []string{"_INBOX_envoy.session." + own + ".catchup.*", "_INBOX_envoy.session." + own + ".roles.*", native.SessionLivePrefix + own}
}

func (w *wire) awaitHeld(t *testing.T, authority string) {
	t.Helper()
	testwait.Eventually(t, "the role is held under "+authority, func() bool {
		l := w.svc.leaseOf(reviewer)
		return !l.free && l.session == mySession && l.authority == authority
	})
}

func TestWireARoleWorksUnderTheSessionsOwnPermissions(t *testing.T) {
	t.Parallel()
	_, answer := signIn(t, "agent-7", 7)
	w := newWire(t, answer)
	w.serve(t)
	w.start(t)
	w.awaitHeld(t, w.under[0].Authority)
	testwait.Eventually(t, "the mailbox is read", func() bool { return len(w.svc.sent(native.RoleCallVerbCatchup, reviewer)) >= 1 })

	w.svc.store(reviewer, "one")
	testwait.Eventually(t, "the push brings the message, and its receipt goes", func() bool { return w.svc.unread(reviewer) == 0 })
	testwait.Eventually(t, "the heartbeat goes again after each period", func() bool {
		return len(w.svc.sent(native.HeartbeatVerb, nativeclient.Role{})) >= 3
	})
	w.End(testwait.GiveUpContext(t))
	ended := len(w.messages(nil))
	wantTexts(t, w.rig, reviewer, "one")
	wantHeard(t, w.rig, reviewer, nativeclient.WordHeld)

	w.judge(t, w.under[0])
	verbs := wireVerbs(w.messages(nil))
	if len(verbs) < 2 || verbs[0] != native.HeartbeatVerb || verbs[1] != native.RoleCallVerbClaim {
		t.Errorf("the session starts with %q, want its heartbeat and then its claim", verbs)
	}
	if want := wireSubscriptions(w.under[0]); !slices.Equal(w.first, want) {
		t.Errorf("the first message went with the subscriptions %q, want %q", w.first, want)
	}
	beats := w.svc.sent(native.HeartbeatVerb, nativeclient.Role{})
	if last := beats[len(beats)-1]; last.beat.End != myProcess || verbs[len(verbs)-1] != native.HeartbeatVerb {
		t.Errorf("the session ends with a %s, %+v, want the word that its process ends", verbs[len(verbs)-1], last.beat)
	}
	testwait.Eventually(t, "the session has left the server", func() bool { return !slices.Contains(liveNames(t, w.server.Server), w.name) })
	if after := w.messages(nil)[ended:]; len(after) != 0 {
		t.Errorf("%q went after the end", wireVerbs(after))
	}
}

func TestWireARefusalAndAReleaseGoOutLikeTheOtherCalls(t *testing.T) {
	t.Parallel()
	_, answer := signIn(t, "agent-7", 7)
	w := newWire(t, answer)
	w.host.answers = func(*given) *nativeclient.Answer { return &nativeclient.Never }
	w.serve(t)
	w.start(t)
	w.awaitHeld(t, w.under[0].Authority)
	w.svc.store(reviewer, "one")
	testwait.Eventually(t, "the refusal ends the message", func() bool { return w.svc.unread(reviewer) == 0 })
	w.Release(reviewer)
	testwait.Eventually(t, "the release frees the role", func() bool { return w.svc.leaseOf(reviewer).free })
	w.End(testwait.GiveUpContext(t))
	w.judge(t, w.under[0])
	verbs := wireVerbs(w.messages(nil))
	for _, verb := range []string{native.RoleCallVerbRefuse, native.RoleCallVerbRelease} {
		if !slices.Contains(verbs, verb) {
			t.Errorf("%q went out, and no %s among them", verbs, verb)
		}
	}
}

func TestWireEachSignInIsStatedAsItWasGiven(t *testing.T) {
	t.Parallel()
	var texts []string
	var answers []native.TokenAnswer
	for _, owner := range []string{"", "agent-7"} {
		for _, binding := range []int{0, 7} {
			text, answer := signIn(t, owner, binding)
			texts, answers = append(texts, text), append(answers, answer)
		}
	}
	w := newWire(t, answers...)
	w.serve(t)
	w.start(t)
	for i, under := range w.under {
		if i > 0 {
			w.SetRights(under)
		}
		w.awaitHeld(t, `{"scope":`+texts[i]+`}`)
		testwait.Eventually(t, "the session has one connection, with the subscriptions of its present rights", func() bool {
			names := slices.DeleteFunc(liveNames(t, w.server.Server), func(name string) bool { return name != w.name })
			return len(names) == 1 && slices.Equal(liveListed(t, w.server.Server, w.name), wireSubscriptions(under))
		})
		w.svc.store(reviewer, texts[i])
		testwait.Eventually(t, "a push reaches the session under its present rights", func() bool { return w.svc.unread(reviewer) == 0 })
	}
	w.End(testwait.GiveUpContext(t))
	var order []string
	for _, m := range w.messages(nil) {
		if own := m.Subject[strings.LastIndex(m.Subject, ".")+1:]; len(order) == 0 || order[len(order)-1] != own {
			order = append(order, own)
		}
	}
	for i, under := range w.under {
		w.judge(t, under)
		id, err := answers[i].ContextID(mySession)
		if err != nil || i >= len(order) || order[i] != id {
			t.Errorf("the messages went under the contexts %q, want number %d to be %s (%v)", order, i, id, err)
		}
	}
	if len(order) != len(w.under) || w.dials != len(w.under) {
		t.Errorf("%d connections carried %d turns of context, want %d of each", w.dials, len(order), len(w.under))
	}
}

//nolint:paralleltest // it sets the commit that the whole process names as its build
func TestWireALostConnectionIsReplacedByAnother(t *testing.T) {
	before := liveCommit
	t.Cleanup(func() { liveCommit = before })
	liveCommit = strings.Repeat("ab", 20)

	_, answer := signIn(t, "", 0)
	w := newWire(t, answer)
	proxy := testnats.StartProxy(t, w.server.URL())
	w.reach(proxy.URL())
	w.name += " legion@" + liveCommit
	var cut atomic.Bool
	w.svc.treat = func(q request, _ int) *treatment {
		if q.Verb == native.RoleCallVerbCatchup && !cut.Load() {
			return &treatment{loseAnswer: true}
		}
		return nil
	}
	w.serve(t)
	w.start(t)
	catchups := func() (all []*nats.Msg) {
		for _, m := range w.messages(nil) {
			if strings.HasPrefix(m.Subject, "envoy.roles.v1."+native.RoleCallVerbCatchup+".") {
				all = append(all, m)
			}
		}
		return all
	}
	testwait.Eventually(t, "a read is open", func() bool { return len(catchups()) > 0 })
	proxy.Cut()
	testwait.Eventually(t, "the server has let the old connection go", func() bool { return !slices.Contains(liveNames(t, w.server.Server), w.name) })
	cut.Store(true)
	broken, reads := len(w.messages(nil)), len(catchups())
	proxy.Restore()
	testwait.Eventually(t, "the mailbox is read again", func() bool { return len(catchups()) > reads })

	dropped := w.drops.Answers()
	w.say(t, catchups()[0].Reply, catchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultPage, Next: 9, Copies: []native.RoleMailCopy{{
		Copy: strings.Repeat("9", 64), Seq: 9, FirstAt: 1, PublicationDigest: strings.Repeat("9", 64),
		OriginSubject: "envoy.roles.v1.send.session." + otherSession + ".c1", OriginProject: reviewer.Project, Body: body("from before"),
	}}}))
	testwait.Eventually(t, "the late answer is counted as dropped", func() bool { return w.drops.Answers() > dropped })
	w.svc.store(reviewer, "one")
	testwait.Eventually(t, "the session goes on", func() bool { return w.svc.unread(reviewer) == 0 })
	if !slices.Contains(liveNames(t, w.server.Server), w.name) {
		t.Errorf("the server lists the connections %q, want one named %q", liveNames(t, w.server.Server), w.name)
	}
	w.End(testwait.GiveUpContext(t))
	wantTexts(t, w.rig, reviewer, "one")
	if verbs := wireVerbs(w.messages(nil)[broken:]); verbs[0] != native.HeartbeatVerb || verbs[1] != native.RoleCallVerbClaim {
		t.Errorf("the new connection starts with %q, want the heartbeat and the claim", verbs[:2])
	}
	w.judge(t, w.under[0])
	if w.dials != 2 {
		t.Errorf("the session dialled %d times, want twice", w.dials)
	}
}

func TestWireTheServerClosesTheConnection(t *testing.T) {
	t.Parallel()
	_, answer := signIn(t, "", 0)
	w := newWire(t, answer)
	w.serve(t)
	w.start(t)
	reads := func() (n int) {
		for _, m := range w.messages(nil) {
			if strings.HasPrefix(m.Subject, "envoy.roles.v1."+native.RoleCallVerbCatchup+".") {
				n++
			}
		}
		return n
	}
	open := func() (ids []uint64) {
		for _, c := range w.server.Server.Connections(t) {
			if c.Stop == nil && strings.HasPrefix(c.Name, w.name) {
				ids = append(ids, c.Cid)
			}
		}
		return ids
	}
	testwait.Eventually(t, "the mailbox is read", func() bool { return reads() > 0 })
	old := open()
	if len(old) != 1 {
		t.Fatalf("the server lists the connections %v of the session, want one", old)
	}
	before, was := len(w.messages(nil)), reads()
	w.server.Server.CloseConnection(t, old[0])
	testwait.Eventually(t, "the mailbox is read again", func() bool { return reads() > was })
	if now := open(); len(now) != 1 || now[0] == old[0] {
		t.Errorf("the server lists the connections %v after it has closed %v, want one new one", now, old)
	}
	verbs := wireVerbs(w.messages(nil)[before:])
	if i := slices.Index(verbs, native.RoleCallVerbClaim); i < 1 || verbs[i-1] != native.HeartbeatVerb {
		t.Errorf("after the close go %q, want the heartbeat and then the claim", verbs)
	}
	w.svc.store(reviewer, "one")
	testwait.Eventually(t, "the session goes on", func() bool { return w.svc.unread(reviewer) == 0 })
	w.End(testwait.GiveUpContext(t))
	wantTexts(t, w.rig, reviewer, "one")
	if w.dials != 2 {
		t.Errorf("the session dialled %d times, want twice", w.dials)
	}
	w.judge(t, w.under[0])
}

// A machine that slept, or a network that fell silent, ends no connection by itself.
func TestWireASilentConnectionIsReplaced(t *testing.T) {
	t.Parallel()
	_, answer := signIn(t, "", 0)
	w := newWire(t, answer)
	proxy := testnats.StartProxy(t, w.server.URL())
	w.reach(proxy.URL())
	w.config.Rights.NATS = append(w.config.Rights.NATS, nats.PingInterval(100*time.Millisecond))
	w.serve(t)
	w.start(t)
	w.awaitHeld(t, w.under[0].Authority)
	proxy.Freeze()
	testwait.Eventually(t, "the session gives the silent connection up", func() bool {
		return slices.ContainsFunc(w.logs.lines("INFO"), func(line string) bool { return strings.Contains(line, "the session's connection is lost") })
	})
	proxy.Restore()
	w.svc.store(reviewer, "one")
	testwait.Eventually(t, "the session goes on over a new connection", func() bool { return w.svc.unread(reviewer) == 0 })
	wantHeard(t, w.rig, reviewer, nativeclient.WordHeld)
}

func TestWireNoClaimWaitsForTheHeartbeatsAnswer(t *testing.T) {
	t.Parallel()
	_, answer := signIn(t, "", 0)
	w := newWire(t, answer)
	w.svc.treat = func(q request, _ int) *treatment {
		if q.Verb == native.HeartbeatVerb {
			return &treatment{loseAnswer: true}
		}
		return nil
	}
	w.config.Times.HeartbeatAnswer = time.Hour
	w.serve(t)
	w.start(t)
	w.awaitHeld(t, w.under[0].Authority)
	if verbs := wireVerbs(w.messages(nil)); verbs[0] != native.HeartbeatVerb || slices.Contains(verbs[1:], native.HeartbeatVerb) {
		t.Errorf("the session starts with %q, want one heartbeat and then its claim", verbs)
	}
}

// The server says at once that nobody listens. That is no answer, and the call waits before it goes again.
func TestWireWithNoServiceACallWaitsAsAfterNoAnswer(t *testing.T) {
	t.Parallel()
	_, answer := signIn(t, "", 0)
	w := newWire(t, answer)
	w.start(t)
	claims := func() (all []time.Time) {
		w.mu.Lock()
		defer w.mu.Unlock()
		for _, s := range w.sends {
			if strings.Contains(s.subject, "."+native.RoleCallVerbClaim+".") {
				all = append(all, s.at)
			}
		}
		return all
	}
	testwait.Eventually(t, "the claim goes a third time", func() bool { return len(claims()) >= 3 })
	for i, least := range []time.Duration{w.config.Times.Repeat / 2, 3 * w.config.Times.Repeat / 2} {
		if at := claims(); at[i+1].Sub(at[i]) < least {
			t.Errorf("claim %d went %s after the one before, want no sooner than %s", i+2, at[i+1].Sub(at[i]), least)
		}
	}
	w.serve(t)
	w.awaitHeld(t, w.under[0].Authority)
}

func TestWireASessionIDPastTheContractsBoundSendsNothing(t *testing.T) {
	t.Parallel()
	_, answer := signIn(t, "", 0)
	w := newWire(t, answer)
	w.serve(t)
	w.config.Session = strings.Repeat("a", native.NativeSessionIDMaxBytes+1)
	if s, err := nativeclient.Start(w.config); err == nil {
		s.Close()
		t.Error("a session starts under an id that no subject takes")
	}
	if n := len(w.messages(nil)); n != 0 || w.dials != 0 {
		t.Errorf("%d messages went out over %d connections", n, w.dials)
	}
}

func TestWireTheHeartbeatSaysWhatTheHostSays(t *testing.T) {
	t.Parallel()
	_, answer := signIn(t, "", 0)
	w := newWire(t, answer)
	w.serve(t)
	w.start(t)
	w.awaitHeld(t, w.under[0].Authority)
	want := w.config.Presence()
	want.SessionID, want.ClientInstanceID = mySession, myProcess
	got := w.svc.sent(native.HeartbeatVerb, nativeclient.Role{})[0].beat
	if a, b := must(native.EncodePresence(*got.Presence)), must(native.EncodePresence(want)); !bytes.Equal(a, b) {
		t.Errorf("the heartbeat says %s, want %s", a, b)
	}
}
