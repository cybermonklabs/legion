package nativeclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

type post struct {
	At            time.Time
	Subject, Body string
	Header        nats.Header
	Address       string
	answer        chan postReply
}

func (p *post) hears(body []byte) { p.answer <- postReply{body: body} }

type postReply struct {
	body []byte
	err  error
}

type outbox struct {
	mu      sync.Mutex
	all     []*post
	answers func(p *post, n int) *postReply
	fails   error
}

func (b *outbox) posts() []*post {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.all)
}

func (b *outbox) answer(answers func(p *post, n int) *postReply) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.answers = answers
}

func (b *outbox) refuses(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fails = err
}

type outboxConnection struct {
	*connection
	box *outbox
}

type outboxPending struct {
	c *connection
	p *post
}

func (o outboxPending) Answer(ctx context.Context) ([]byte, error) {
	select {
	case a := <-o.p.answer:
		return a.body, a.err
	case <-ctx.Done():
		return nil, nativeclient.ErrNoAnswer
	case <-o.c.over:
		return nil, errClosed
	}
}

func (c outboxConnection) Send(subject string, header nats.Header, body []byte, id string) (nativeclient.Pending, error) {
	if !strings.HasPrefix(subject, "notifications.") && !strings.HasPrefix(subject, native.RoleServicePrefix+native.RoleSendVerb+".") {
		return c.connection.Send(subject, header, body, id)
	}
	select {
	case <-c.over:
		return nil, errClosed
	default:
	}
	p := &post{At: time.Now(), Subject: subject, Body: string(body), Header: header, Address: id, answer: make(chan postReply, 2)}
	c.box.mu.Lock()
	if err := c.box.fails; err != nil {
		c.box.mu.Unlock()
		return nil, err
	}
	c.box.all = append(c.box.all, p)
	n, answers := len(c.box.all), c.box.answers
	c.box.mu.Unlock()
	if answers != nil {
		if a := answers(p, n); a != nil {
			time.AfterFunc(lag, func() { p.answer <- *a })
		}
	}
	return outboxPending{c.connection, p}, nil
}

func ack(seq int) []byte {
	return fmt.Appendf(nil, `{"stream":%q,"seq":%d}`, native.SessionSendStream, seq)
}

func storesAll(_ *post, n int) *postReply { return &postReply{body: ack(n)} }

func sendRights(t testing.TB, projects ...string) nativeclient.Rights {
	t.Helper()
	under, err := nativeclient.NewRights(mySession, sendScope(projects...))
	if err != nil {
		t.Fatal(err)
	}
	under.OwnSends = true
	return under
}

func sendScope(projects ...string) native.TokenAnswer {
	return native.TokenAnswer{Scope: native.RoleScopeNamed, Projects: projects, OnBehalfOf: "service:builder", Member: native.TokenMemberFull}
}

func newSendRig(t testing.TB, projects ...string) (*rig, *outbox) {
	t.Helper()
	r, box := newRig(t), &outbox{}
	r.config.Rights = sendRights(t, projects...)
	r.config.Dial = func(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
		c, err := r.svc.dial(ctx, rights, events)
		if err != nil {
			return nil, err
		}
		return outboxConnection{c.(*connection), box}, nil
	}
	return r, box
}

const secret = "the plan nobody else may read"

var (
	sender      = native.SessionSender{Machine: "secret-machine", Cwd: "/secret/dir", Title: "secret title"}
	toOther     = native.AgentSendTarget{Session: otherSession}
	toReviewer  = native.RoleSendTarget{Project: reviewer.Project, Role: reviewer.Name}
	secretText  = native.SessionSendText{Text: secret}
	errTooLarge = fmt.Errorf("the request cannot be sent: %w", nats.ErrMaxPayload)
)

func sendID(n int) string { return fmt.Sprintf("%032x", n) }

func named(n int) native.SessionSendNames { return native.SessionSendNames{ID: sendID(n)} }

func toAgent(t testing.TB, r *rig, n int) *nativeclient.OwnSend {
	t.Helper()
	m, err := r.SendToAgent(sender, toOther, secretText, named(n))
	if err != nil {
		t.Fatalf("send message %d: %v", n, err)
	}
	return m
}

func isShut(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func wantSend(t testing.TB, m *nativeclient.OwnSend, state native.SessionSendState, reason string, ended, mayBeStored bool) {
	t.Helper()
	got := m.Result()
	if got.State != state || got.Reason != reason || got.Ended != ended || got.MayBeStored != mayBeStored || isShut(m.Ended()) != ended {
		t.Errorf("message %s stands at %+v (ended: %t), want %s %q, ended %t, perhaps stored %t", m.ID(), got, isShut(m.Ended()), state, reason, ended, mayBeStored)
	}
}

func wantRefusedCall(t testing.TB, m *nativeclient.OwnSend, err error, reason string) {
	t.Helper()
	if refused, is := errors.AsType[*native.SessionSendRefused](err); m != nil || !is || refused.Reason != reason {
		t.Errorf("the call gives %v and %v, want a refusal for %q", m, err, reason)
	}
}

func wantPosts(t testing.TB, box *outbox, n int) []*post {
	t.Helper()
	all := box.posts()
	if len(all) != n {
		t.Fatalf("%d messages went out, want %d", len(all), n)
	}
	return all
}

func sendLines(t testing.TB, r *rig) []string {
	t.Helper()
	var got []string
	for text := range strings.Lines(r.logs.String()) {
		var line logLine
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(line.Msg, native.SessionSendKeptLine) || strings.HasPrefix(line.Msg, native.SessionSendStoredLine) {
			got = append(got, line.Msg)
		}
	}
	slices.SortStableFunc(got, func(a, b string) int {
		return strings.Compare(a[strings.LastIndex(a, " "):], b[strings.LastIndex(b, " "):])
	})
	return got
}

func wantWarning(t testing.TB, r *rig, why string) {
	t.Helper()
	said := 0
	for text := range strings.Lines(r.logs.String()) {
		if strings.Contains(text, `"level":"WARN"`) && strings.Contains(text, why) {
			said++
		}
	}
	if said != 1 {
		t.Errorf("the log warns of %q %d times, want once", why, said)
	}
}

func wantSendLines(t testing.TB, r *rig, want ...string) {
	t.Helper()
	if got := sendLines(t, r); !slices.Equal(got, want) {
		t.Errorf("the log says %q, want %q", got, want)
	}
	for _, part := range []string{secret, otherSession, sender.Machine, sender.Cwd, sender.Title} {
		if strings.Contains(r.logs.String(), part) {
			t.Errorf("the log holds %q of a message", part)
		}
	}
}

func keptLine(n int) string   { return native.SessionSendKeptLine + " " + sendID(n) }
func storedLine(n int) string { return native.SessionSendStoredLine + " " + sendID(n) }

func senderOf(t testing.TB, p *post) map[string]any {
	t.Helper()
	var said struct {
		Sender map[string]any `json:"sender"`
	}
	if err := json.Unmarshal([]byte(p.Body), &said); err != nil {
		t.Fatalf("read the message %s: %v", p.Body, err)
	}
	return said.Sender
}

func plays(t *testing.T, play func(t *testing.T)) {
	t.Helper()
	t.Parallel()
	synctest.Test(t, play)
}

func TestOwnSend_AnAnsweredMessageIsStoredAtOnce(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		box.answer(storesAll)
		r.start(t)
		after(time.Second)
		m := toAgent(t, r, 1)
		if got := m.Result(); got.State != native.SessionSendAgain || got.Reason != "" || isShut(m.Tried()) || isShut(m.Ended()) {
			t.Errorf("before its answer the message stands at %+v", got)
		}
		after(time.Second)
		wantSend(t, m, native.SessionSendStored, "", true, false)
		if !isShut(m.Tried()) || m.Result().Sequence != 1 {
			t.Errorf("the message stands at %+v, want the log's number 1", m.Result())
		}
		p := wantPosts(t, box, 1)[0]
		if p.Subject != "notifications.agent.ACME."+otherSession || p.Header.Get(native.HeaderNatsMsgID) == "" || p.Header.Get(native.RoleAuthorityHeader) != "" {
			t.Errorf("the message goes to %s with %v", p.Subject, p.Header)
		}
		if got := senderOf(t, p); got["session_id"] != mySession || got["title"] != sender.Title {
			t.Errorf("the message names the sender %v", got)
		}
		wantSendLines(t, r)
		after(time.Hour)
		wantPosts(t, box, 1)
	})
}

func TestOwnSend_TheSameBytesGoOutAgainAfterEachPauseUntilTheyAreStored(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		const silent = 7
		box.answer(func(_ *post, n int) *postReply {
			if n <= silent {
				return nil
			}
			return &postReply{body: ack(n)}
		})
		r.start(t)
		after(time.Second)
		m := toAgent(t, r, 1)
		after(native.SessionSendAnswerWaitMs * time.Millisecond)
		if !isShut(m.Tried()) {
			t.Error("the caller does not hear that the message is kept")
		}
		wantSend(t, m, native.SessionSendAgain, native.SessionSendWaitNoAcknowledgement, false, true)
		after(10 * time.Minute)
		wantSend(t, m, native.SessionSendStored, "", true, false)
		all := wantPosts(t, box, silent+1)
		addresses := map[string]bool{}
		for i, p := range all {
			addresses[p.Address] = true
			if p.Subject != all[0].Subject || p.Body != all[0].Body || p.Header.Get(native.HeaderNatsMsgID) != all[0].Header.Get(native.HeaderNatsMsgID) {
				t.Errorf("try %d is another message: %+v, want %+v", i+1, p, all[0])
			}
			if i > 0 {
				want := native.SessionSendAnswerWaitMs*time.Millisecond + native.SessionSendPause(i, 0)
				if got := p.At.Sub(all[i-1].At); got != want {
					t.Errorf("try %d goes out %s after the one before, want %s", i+1, got, want)
				}
			}
		}
		if len(addresses) != len(all) {
			t.Errorf("%d tries wait at %d addresses", len(all), len(addresses))
		}
		wantSendLines(t, r, keptLine(1), storedLine(1))
	})
}

// Whoever knows a message, the number of its try and the time cannot tell where the session waits for the log's
// answer, so nobody can aim an answer there.
func TestOwnSend_NobodyCanTellWhereItsAnswerIsAwaited(t *testing.T) {
	t.Parallel()
	const tries = 3
	var first []*post
	for range 2 {
		synctest.Test(t, func(t *testing.T) {
			r, box := newSendRig(t, "ACME")
			r.start(t)
			after(time.Second)
			toAgent(t, r, 1)
			for len(box.posts()) < tries {
				after(time.Second)
			}
			all := wantPosts(t, box, tries)
			for i, p := range first {
				if !p.At.Equal(all[i].At) || p.Body != all[i].Body {
					t.Fatalf("try %d of the second play is another message: %+v, want %+v", i+1, all[i], p)
				}
				if p.Address == all[i].Address {
					t.Errorf("try %d of the same message waits at %s in both plays", i+1, p.Address)
				}
			}
			first = all
		})
	}
}

// An answer that comes after its time, in the pause before the next try, ends the message without another try.
func TestOwnSend_ALateAnswerCounts(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		r.start(t)
		after(time.Second)
		m := toAgent(t, r, 1)
		after(native.SessionSendAnswerWaitMs*time.Millisecond + native.SessionSendPauseFirstMs*time.Millisecond/2)
		wantPosts(t, box, 1)[0].hears(ack(7))
		after(time.Hour)
		wantSend(t, m, native.SessionSendStored, "", true, false)
		wantPosts(t, box, 1)
		wantSendLines(t, r, keptLine(1), storedLine(1))
	})
}

// A second answer to one id changes nothing: neither one of an older try nor one that comes after the end.
func TestOwnSend_ASecondAnswerChangesNothing(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		r.start(t)
		after(time.Second)
		m := toAgent(t, r, 1)
		after(native.SessionSendAnswerWaitMs*time.Millisecond + native.SessionSendPauseFirstMs*time.Millisecond)
		tries := wantPosts(t, box, 2)
		tries[1].hears(ack(8))
		tries[0].hears([]byte(`{"error":{"code":400,"err_code":10077,"description":"maximum messages exceeded"}}`))
		after(time.Second)
		tries[1].hears(ack(9))
		after(time.Hour)
		wantSend(t, m, native.SessionSendStored, "", true, false)
		if got := m.Result().Sequence; got != 8 {
			t.Errorf("the message has the number %d, want that of its answer, 8", got)
		}
		wantPosts(t, box, 2)
		wantSendLines(t, r, keptLine(1), storedLine(1))
	})
}

func TestOwnSend_ALostConnectionKeepsTheMessageAndTheNextOneTriesAtOnce(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		r.start(t)
		after(time.Second)
		first, second := toAgent(t, r, 1), toAgent(t, r, 2)
		after(time.Second)
		r.svc.lose(errors.New("no server answers"))
		after(time.Second)
		for _, m := range []*nativeclient.OwnSend{first, second} {
			wantSend(t, m, native.SessionSendAgain, native.SessionSendWaitUnavailable, false, true)
		}
		third := toAgent(t, r, 3)
		after(time.Second)
		wantSend(t, third, native.SessionSendAgain, native.SessionSendWaitUnavailable, false, false)
		if !isShut(third.Tried()) {
			t.Error("the caller does not hear that a message without a connection is kept")
		}
		wantPosts(t, box, 2)
		box.answer(storesAll)
		r.svc.with(func() { r.svc.refuse = nil })
		after(time.Minute)
		all := wantPosts(t, box, 5)
		for i, p := range all[2:] {
			if p.At != all[2].At || !strings.Contains(p.Header.Get(native.HeaderNatsMsgID), sendID(i+1)) {
				t.Errorf("message %d of the new connection is %s at %s, want them all at once in their order", i+1, p.Header.Get(native.HeaderNatsMsgID), p.At)
			}
		}
		if all[2].Body != all[0].Body {
			t.Error("the message has changed over the new connection")
		}
		for _, m := range []*nativeclient.OwnSend{first, second, third} {
			wantSend(t, m, native.SessionSendStored, "", true, false)
		}
		wantSendLines(t, r, keptLine(1), storedLine(1), keptLine(2), storedLine(2), keptLine(3), storedLine(3))
	})
}

// The room is counted once, when a message is taken: none that is kept is ever refused as full, also under new rights,
// and one that finds no room leaves nothing behind.
func TestOwnSend_AFullStoreRefusesTheNewMessageAlone(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		box.answer(storesAll)
		r.svc.refuse = errors.New("no server answers")
		r.start(t)
		after(time.Second)
		kept := make([]*nativeclient.OwnSend, native.SessionSendKeptMax)
		for i := range kept {
			kept[i] = toAgent(t, r, i+1)
		}
		m, err := r.SendToAgent(sender, toOther, secretText, named(5000))
		wantRefusedCall(t, m, err, native.SessionSendRefusalFull)
		r.SetRights(sendRights(t, "OPS", "OTHER"))
		r.svc.with(func() { r.svc.refuse = nil })
		after(time.Minute)
		for _, m := range kept {
			wantSend(t, m, native.SessionSendStored, "", true, false)
		}
		for _, p := range wantPosts(t, box, len(kept)) {
			if strings.Contains(p.Header.Get(native.HeaderNatsMsgID), sendID(5000)) {
				t.Error("the refused message went out")
			}
		}
		toAgent(t, r, 5001)
	})
}

func TestOwnSend_TheBytesOfAStoredMessageMakeRoom(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		r.start(t)
		after(time.Second)
		large := native.SessionSendText{Text: strings.Repeat("x", native.CopyTextMaxBytes-10_000)}
		n := 0
		var full error
		for ; full == nil; n++ {
			_, full = r.SendToAgent(sender, toOther, large, named(n+1))
		}
		wantRefusedCall(t, nil, full, native.SessionSendRefusalFull)
		if n-1 != native.SessionSendKeptMaxBytes/native.CopyTextMaxBytes {
			t.Errorf("%d messages of almost %d bytes have room", n-1, native.CopyTextMaxBytes)
		}
		after(time.Second)
		box.posts()[0].hears(ack(1))
		after(time.Second)
		if _, err := r.SendToAgent(sender, toOther, large, named(100)); err != nil {
			t.Errorf("a stored message makes no room: %v", err)
		}
	})
}

func TestOwnSend_AMessageTooLargeForTheConnectionIsRefused(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		box.answer(func(*post, int) *postReply { return &postReply{err: errTooLarge} })
		r.start(t)
		after(time.Second)
		m := toAgent(t, r, 1)
		after(time.Hour)
		wantSend(t, m, native.SessionSendRefusedForGood, native.SessionSendRefusalTooLarge, true, false)
		wantPosts(t, box, 1)
		wantSendLines(t, r)
	})
}

// The role service names the least wait before the next try, which holds over a new connection too. A failure of the
// service is tried again, and its refusal is not.
// A connection that does not send a message, as one of a host without roles does, leaves it kept. The log says why, and
// says it once.
func TestOwnSend_TheLogSaysWhyAMessageDoesNotGoOut(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		box.refuses(errors.New("this host takes no roles"))
		r.start(t)
		after(time.Second)
		m, err := r.SendToRole(sender, toReviewer, secretText, named(1))
		if err != nil {
			t.Fatal(err)
		}
		after(time.Minute)
		wantSend(t, m, native.SessionSendAgain, native.SessionSendWaitUnavailable, false, false)
		wantPosts(t, box, 0)
		wantWarning(t, r, "this host takes no roles")
		wantSendLines(t, r, keptLine(1))
	})
}

func TestOwnSend_ARoleServiceThatFailsIsAskedAgainAndOneThatRefusesIsNot(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		const asked = time.Second
		answers := []postReply{
			{body: must(native.EncodeRoleSendAnswer(native.RoleSendAnswer{
				PublicationID: "publish." + sendID(1), Outcome: native.RoleSendOutcomeUnavailable, RetryAfterMS: uint64(asked.Milliseconds()),
			}))},
			{err: &nativeclient.ServiceError{Code: "500"}},
			{err: &nativeclient.ServiceError{Code: "403"}},
		}
		box.answer(func(_ *post, n int) *postReply { return &answers[n-1] })
		r.start(t)
		after(time.Second)
		m, err := r.SendToRole(sender, toReviewer, secretText, named(1))
		if err != nil {
			t.Fatal(err)
		}
		after(lag)
		wantSend(t, m, native.SessionSendAgain, native.SessionSendWaitUnavailable, false, true)
		r.SetRights(sendRights(t, "ACME", "OPS"))
		after(asked + lag)
		wantSend(t, m, native.SessionSendAgain, native.SessionSendWaitServiceError, false, true)
		after(time.Hour)
		wantSend(t, m, native.SessionSendRefusedForGood, native.SessionSendRefusalRoleService, true, true)
		all := wantPosts(t, box, 3)
		for i, want := range []time.Duration{asked, native.SessionSendPause(2, 0)} {
			if got := all[i+1].At.Sub(all[i].At) - lag; got != want {
				t.Errorf("try %d goes out %s after the answer before it, want %s", i+2, got, want)
			}
		}
	})
}

func TestOwnSend_TheFormRefusesAtTheCall(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		r.start(t)
		after(time.Second)
		m, err := r.SendToAgent(sender, native.AgentSendTarget{Session: "no address"}, secretText, named(1))
		wantRefusedCall(t, m, err, native.SessionSendRefusalTarget)
		m, err = r.SendToTeam(sender, "notifications.github.a.b", secretText, named(1))
		wantRefusedCall(t, m, err, native.SessionSendRefusalTarget)
		m, err = r.SendToRole(sender, native.RoleSendTarget{Project: "ACME"}, secretText, named(1))
		wantRefusedCall(t, m, err, native.SessionSendRefusalTarget)
		after(time.Minute)
		wantPosts(t, box, 0)
	})
}

func TestOwnSend_AMessageWithoutANameGetsOne(t *testing.T) {
	plays(t, func(t *testing.T) {
		r, box := newSendRig(t, "ACME")
		box.answer(storesAll)
		r.start(t)
		after(time.Second)
		m, err := r.SendToTeam(sender, "notifications.team.builders", secretText, native.SessionSendNames{})
		if err != nil {
			t.Fatal(err)
		}
		at := time.Now().UnixMilli()
		after(time.Second)
		wantSend(t, m, native.SessionSendStored, "", true, false)
		p := wantPosts(t, box, 1)[0]
		if p.Subject != "notifications.team.builders" || len(m.ID()) != 32 || !strings.Contains(p.Body, m.ID()) || !strings.Contains(p.Body, fmt.Sprintf(`"issued_at":%d`, at)) {
			t.Errorf("message %q goes out on %s as %s", m.ID(), p.Subject, p.Body)
		}
	})
}
