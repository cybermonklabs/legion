//go:build natslive

package nativeclient_test

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsdial"
	"github.com/sjawhar/envoy/topology"
)

// The Session on real NATS: a three-server catch-up cluster with the native path's two accounts
// (catchuptest.StartCatchupCluster), whose session user also holds a native session's grant
// (testnats.NativeSession), every store the catch-up service reads, the presence bucket, and an
// ENVOY_MAILBOXES that republishes each session copy to its context's live subject, as fan-out's
// stream does. The real catch-up service answers the tail checks, the catch-up reads, the
// registrations and the retirements; one stand-in answers a retirement unavailable and then its
// retry, an answer the real service gives only when it cannot read its stores. The session's clock
// is a fake that holds every period until the test moves it.

const (
	liveSession = "ses_native_live"
	// peerSession is another session of the account, whose connection aims replies at the
	// session's subjects.
	peerSession  = "ses_native_peer"
	liveInstance = "instance-1"
	// liveReconnect is a session's ReconnectPeriod: a lost connection is dialled again once the
	// session's clock has moved this far past the loss.
	liveReconnect = 5 * time.Second
)

// liveToken is the session's token answer: a person's scope of INFRA.
var liveToken = native.TokenAnswer{AdmissionProfile: "native", AdmissionProfileVersion: "1", Scope: "person", Projects: []string{"INFRA"}}

// liveSendSubject is the session's own agent subject: the topic it follows, and the subject it
// sends on, one of the direct subjects the cluster lets each session send on.
var liveSendSubject = contracts.AgentSubject("INFRA", liveSession)

// liveRig is a cluster as the file's doc says, the session's context, and what records the
// sessions a test starts on it.
type liveRig struct {
	t        *testing.T
	cluster  *testnats.CatchupCluster
	writer   *catchuptest.Writer
	operator jetstream.JetStream
	ctx      string
	mailbox  string
	clock    *clocktest.Fake
	host     *fakeHost
	counts   *recorded[nativeclient.Count]
	// conns is each connection a session of the rig opened, for flushed.
	conns *recorded[*nats.Conn]
	rules *liveRules
	// registration is the sequence of the context's registration record position stored, and marker
	// the sequence of that registration's marker in the context's mailbox.
	registration, marker uint64
}

// newLiveRig starts the cluster and its stores, and the real catch-up service, with settings
// added to its own, unless service is false. The session may send on its own direct subjects
// (notifications.agent.*.<sid>, liveSendSubject among them), and on no other session's: the
// cluster grants and imports them for every session (testnats.CatchupClusterConfig.SessionIDs).
func newLiveRig(t *testing.T, service bool, settings ...string) *liveRig {
	t.Helper()
	return newLiveRigForToken(t, liveToken, service, settings...)
}

func newLiveRigForToken(t *testing.T, token native.TokenAnswer, service bool, settings ...string) *liveRig {
	t.Helper()
	ctx, err := token.ContextID(liveSession)
	if err != nil {
		t.Fatal(err)
	}
	peerCtx, err := liveToken.ContextID(peerSession)
	if err != nil {
		t.Fatal(err)
	}
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{
		ResponseThreshold: time.Minute,
		SessionIDs:        []string{liveSession, peerSession},
		NativeSessions: []testnats.NativeSession{
			// The one user also holds the rows of the contexts the tests move to, standing in for
			// the grant of each context's own connection, which names that context alone.
			{SessionID: liveSession, Contexts: []string{ctx, contextOf(t, "DOCS", "INFRA"), contextOf(t, "DOCS"), contextOf(t, "DOCS", "INFRA", "OPS")}, ClientInstanceID: liveInstance},
			{SessionID: peerSession, Contexts: []string{peerCtx}},
		},
	})
	presence := topology.Store{
		Bucket: &nats.KeyValueConfig{Bucket: native.PresenceBucket, History: 1, Storage: nats.FileStorage, Replicas: 3},
		Owner:  "test fixture",
		Source: "the presence bucket a native session writes its presence to",
	}
	for _, store := range append(catchuptest.Stores(), presence) {
		catchuptest.Create(t, cluster, liveRepublish(store))
	}
	// A session's start reads its context's position by a direct get, which a copy of the
	// positions stream answers once that copy subscribes it, and which a member that has heard no
	// such subscription answers with no responders.
	key, err := native.NativePositionKeySubject(liveSession, ctx)
	if err != nil {
		t.Fatal(err)
	}
	cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, "$JS.API.DIRECT.GET.KV_"+native.PositionsBucket+"."+key)
	operator := cluster.Connect(t, 0, cluster.Operator)
	js, err := jetstream.New(operator, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	if service {
		catchuptest.Start(t, cluster, settings...)
	}
	mailbox, err := native.SessionMailboxSubject(liveSession, ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := &liveRig{
		t:        t,
		cluster:  cluster,
		writer:   catchuptest.NewWriter(t, cluster),
		operator: js,
		ctx:      ctx,
		mailbox:  mailbox,
		clock:    clocktest.Held(),
		host:     newFakeHost(),
		counts:   &recorded[nativeclient.Count]{},
		conns:    &recorded[*nats.Conn]{},
	}
	r.rules = newLiveRules(r)
	return r
}

// liveRepublish is store, and for ENVOY_MAILBOXES store with the RePublish fan-out's stream has:
// each session copy to its context's live subject.
func liveRepublish(store topology.Store) topology.Store {
	if store.Stream != nil && store.Stream.Name == native.MailboxStream {
		store.Stream.RePublish = &nats.RePublish{
			Source:      native.SessionMailboxPrefix + "*.*",
			Destination: native.SessionLivePrefix + "{{wildcard(1)}}.{{wildcard(2)}}",
		}
	}
	return store
}

// position stores what a context that has passed its registration's marker has: its registration
// record in force on its context subject (recordRegistration), that registration's marker in its
// mailbox and its position activated there (positionAt). It returns the position key's revision.
func (r *liveRig) position() uint64 {
	r.t.Helper()
	r.registration = r.recordRegistration(r.ctx, liveToken)
	return r.positionAt()
}

// registeredPosition stores what a context that has registered and read nothing has: its
// registration record as position stores it, and its position at read_seq 0, not activated, with no
// marker in its mailbox. It returns the position key's revision.
func (r *liveRig) registeredPosition() uint64 {
	r.t.Helper()
	r.registration = r.recordRegistration(r.ctx, liveToken)
	return r.storePosition(native.NativePosition{Outcome: native.OutcomeRegistered})
}

// recordRegistration stores the registration of the session's context ctx, of token's scope and
// the session's topic, in force on its context subject as the catch-up service stores one, and
// returns its sequence.
func (r *liveRig) recordRegistration(ctx string, token native.TokenAnswer) uint64 {
	r.t.Helper()
	return r.writer.ContextRecord(listenerwire.CatchupContextRecord{
		SessionID:       liveSession,
		ContextID:       ctx,
		Kind:            listenerwire.CatchupContextRegistration,
		Change:          id.New(),
		Scope:           token.Scope,
		ReadOnly:        token.ReadOnly,
		Projects:        token.Projects,
		Topics:          []string{liveSendSubject},
		MailboxStreamID: r.writer.MailboxIdentity(),
		TailSeq:         r.writer.MailboxTail(),
		TailAt:          time.Now(),
	})
}

// unrecordedPosition writes the context's position as position does, under a registration
// sequence no record of the test holds and with no head of the context, so the service challenges
// the context over a missing head, which the host, holding the context's begun registration,
// answers known, and a session reports the gap and registers it again.
func (r *liveRig) unrecordedPosition() uint64 {
	r.t.Helper()
	r.registration = 1 << 20
	return r.positionAt()
}

// positionAt stores in the context's mailbox the marker of r.registration, as the record at that
// sequence of ENVOY_NOTIFICATIONS under its identity now, and the context's position activated at
// that marker, and returns the position's revision.
func (r *liveRig) positionAt() uint64 {
	r.t.Helper()
	r.marker = storeRegistrationMarkerUnder(r.t, r, r.writer.NotificationsIdentity(), r.registration)
	return r.storePosition(native.NativePosition{MailboxSeq: r.marker, ReadSeq: r.marker, Outcome: native.OutcomeAccounted, Activated: true})
}

// storePosition writes p as the context's position under r.registration, whose pair is that
// sequence under the current ENVOY_NOTIFICATIONS identity's registration_stream, and the mailbox
// stream's identity now, with a watermark of now where p names none, and returns its revision. The
// host's record holds the context's begun registration from then on.
func (r *liveRig) storePosition(p native.NativePosition) uint64 {
	r.t.Helper()
	p.MailboxStreamID = r.writer.MailboxIdentity()
	p.RegistrationSeq, p.RegistrationStream = r.registration, r.writer.RegistrationStream()
	p.SourceStreamID, p.SourceSeq = "source-stream", 1
	if p.AccountedAt.IsZero() {
		p.AccountedAt = time.Now().UTC()
	}
	revision := r.writer.Position(liveSession, r.ctx, p)
	r.cluster.AwaitStreamStored(r.t, testnats.CatchupStoreAccount, positionsStream, 3, revision)
	r.host.begin(r.ctx)
	return revision
}

// activation is the marker the rig's context is activated at, as the positions its sessions wrote
// show it, since the write that reaches the activation point moves mailbox_seq to it, and whether
// it is activated. It waits until the last of those positions is the one session s holds.
func (r *liveRig) activation(s *nativeclient.Session) (uint64, bool) {
	r.t.Helper()
	var point uint64
	activated := false
	r.awaitView(s, "the position the session holds on its wire", func(v nativeclient.ContextView) bool {
		written := positionsWritten(r.t, r.rules.tap.carried.all(), r.ctx)
		point, activated = 0, false
		for _, p := range written {
			if p.Activated && !activated {
				point = p.MailboxSeq
			}
			activated = p.Activated
		}
		return len(written) > 0 && positionOfView(written[len(written)-1], v)
	})
	return point, activated
}

// store stores a session copy in the context's mailbox and returns its sequence.
func (r *liveRig) store(n int) uint64 {
	r.t.Helper()
	return r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: liveSession, ContextID: r.ctx, SourceSeq: uint64(n), Data: r.envelope(n)})
}

// envelope is the body of the session's nth copy.
func (r *liveRig) envelope(n int) []byte {
	r.t.Helper()
	body, err := json.Marshal(listenerwire.Envelope{
		EventID:        fmt.Sprintf("live-event-%d", n),
		Source:         "agent",
		SourceEventID:  fmt.Sprintf("live-source-%d", n),
		Topic:          liveSendSubject,
		DedupeKey:      fmt.Sprintf("live-dedupe-%d", n),
		IssuedAt:       time.Now().Unix(),
		PayloadSummary: fmt.Sprintf("live message %d", n),
		TraceID:        "trace",
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return body
}

// storedHeader is the header fan-out stores on the copy of source src in the context's mailbox,
// under the mailbox stream identity identity.
func (r *liveRig) storedHeader(identity string, src uint64) map[string][]string {
	r.t.Helper()
	h, err := native.BuildFanoutCopyHeader(native.FanoutCopy{
		SourceSubject:   liveSendSubject,
		SourceStreamID:  "source-stream",
		SourceSeq:       src,
		Sender:          peerSession,
		PublicationID:   native.MsgIDPublicationID(fmt.Sprintf("live-publication-%d", src)),
		OriginProject:   "INFRA",
		MailboxSubject:  r.mailbox,
		MailboxStreamID: identity,
		SessionContexts: []string{r.ctx},
		ContextCap:      catchuptest.ContextCap,
		FenceSeq:        1,
	})
	if err != nil {
		r.t.Fatalf("the header of a session copy: %v", err)
	}
	return h.Map()
}

// start starts a session of the context on servers, its connections named name.
func (r *liveRig) start(servers []string, name string) *nativeclient.Session {
	r.t.Helper()
	return r.startWith(servers, name, nil)
}

// startWith is start with configure's changes, when it is not nil, to the session's config.
func (r *liveRig) startWith(servers []string, name string, configure func(*nativeclient.SessionConfig)) *nativeclient.Session {
	r.t.Helper()
	user := r.cluster.Session(r.t, liveSession, r.ctx)
	cfg := nativeclient.SessionConfig{
		Session:         liveSession,
		Token:           liveToken,
		Topics:          []string{liveSendSubject},
		Servers:         servers,
		Plan:            natsdial.Plan{DialBound: 10 * time.Second, PassBudget: 30 * time.Second, RedialWait: time.Second},
		NATS:            append(user.Options(r.t), nats.Name(name)),
		Clock:           nativeclient.AdaptClock(r.clock),
		Host:            r.host,
		Presence:        native.Presence{ClientInstanceID: liveInstance, Plugin: "nativeclient-live", PluginVersion: "1"},
		Periods:         sessionPeriods,
		PresencePeriod:  time.Hour,
		ReconnectPeriod: liveReconnect,
		OnCount:         r.counts.add,
	}
	if configure != nil {
		configure(&cfg)
	}
	run := r.rules.prepare(&cfg)
	s, err := nativeclient.Start(testwait.Context(r.t), cfg)
	run.started(s)
	if err != nil {
		r.t.Fatalf("start the session: %v", err)
	}
	r.t.Cleanup(func() { _ = s.Close() })
	return s
}

// view waits until holds reports true of the session's view, and returns it.
func (r *liveRig) view(s *nativeclient.Session, what string, holds func(nativeclient.ContextView) bool) nativeclient.ContextView {
	r.t.Helper()
	return testwait.Until(r.t, what, func() (nativeclient.ContextView, bool) {
		v, err := s.View(testwait.Context(r.t))
		if err != nil {
			r.t.Fatalf("the session's view: %v", err)
		}
		return v, holds(v)
	})
}

// flushed returns once every byte session s handed its connections before the call is on the
// session's wire, where a wire tap holds it. nats.go writes a publish out of its buffer on a
// goroutine of its own, so a request the session's loop sent can still be in that buffer when a
// test reads the wire. The loop takes Views only after the step in progress, so every request of
// that step is buffered by then, and a flush of each connection the session holds writes its PING
// after every byte buffered before it and returns once the server answers; a closed connection
// wrote its buffer as it closed.
func (r *liveRig) flushed(s *nativeclient.Session) {
	r.t.Helper()
	held := len(r.views(s))
	open := testwait.Until(r.t, "a connection of each context the session holds", func() ([]*nats.Conn, bool) {
		var open []*nats.Conn
		for _, conn := range r.conns.all() {
			if !conn.IsClosed() {
				open = append(open, conn)
			}
		}
		return open, len(open) >= held
	})
	for _, conn := range open {
		if err := conn.FlushWithContext(testwait.Context(r.t)); err != nil && !errors.Is(err, nats.ErrConnectionClosed) {
			r.t.Fatalf("flush the session's connection: %v", err)
		}
	}
}

// acknowledgingRegistrations is each registration of context ctx that acknowledges a binding, of
// what tap's wire carried from the session, in the order it sent them.
func acknowledgingRegistrations(t *testing.T, tap *wireTap, ctx string) []listenerwire.CatchupRegisterRequest {
	t.Helper()
	return slices.DeleteFunc(sentAs[listenerwire.CatchupRegisterRequest](t, tap, serviceSubject(t, listenerwire.CatchupVerbRegister, ctx)),
		func(req listenerwire.CatchupRegisterRequest) bool { return req.Acknowledges == nil })
}

// unregisteredWhileTheReportIsHeld waits until the host holds a report of a challenge of context
// ctx (fakeHost.reportHold), moving the session's clock to each retry it arms meanwhile, and fails
// t at once when tap's wire, flushed, then carries a registration of ctx that acknowledges a
// binding: one the session sent before its host's report succeeded. It then lets the host answer.
// The wait ends too on such a registration, which then fails t, and once one of over reports true,
// a change that ended with no report, which it leaves to the caller's next check.
func (r *liveRig) unregisteredWhileTheReportIsHeld(s *nativeclient.Session, tap *wireTap, ctx string, over ...func() bool) {
	r.t.Helper()
	r.until("the host holding the report of a challenge of context "+ctx, func() bool {
		return slices.ContainsFunc(r.host.calls.all(), func(c hostCall) bool { return c.gap != nil && c.gap.Context == ctx && c.gap.RecordKey != "" }) ||
			len(acknowledgingRegistrations(r.t, tap, ctx)) > 0 || slices.ContainsFunc(over, func(f func() bool) bool { return f() })
	})
	defer close(r.host.reportHold)
	r.flushed(s)
	if regs := acknowledgingRegistrations(r.t, tap, ctx); len(regs) != 0 {
		r.t.Fatalf("the session sent the registration %+v of context %s before its host answered the report of the challenge", regs, ctx)
	}
}

// wireEvent is one message a tapped connection carried, and whether the session sent it.
type wireEvent struct {
	sent bool
	wireMessage
	run   int
	conn  int64
	order uint64
}

// wireOrder is every message the tapped connections carried, either way, in the order the tap took
// the bytes that completed each.
func wireOrder(all []carried) []wireEvent {
	type way struct {
		conn int64
		sent bool
	}
	streams := map[way][]byte{}
	var events []wireEvent
	for _, c := range all {
		key := way{c.conn, c.sent}
		data := append(streams[key], c.data...)
		for {
			op, ok := wholeOperation(data)
			if !ok {
				break
			}
			if op.message {
				for _, msg := range readMessages(data[:op.size]) {
					events = append(events, wireEvent{sent: c.sent, wireMessage: msg, run: c.run, conn: c.conn, order: c.order})
				}
			}
			data = data[op.size:]
		}
		streams[key] = data
	}
	return events
}

// acknowledgedAnew fails t unless tap's wire carried from the session a registration of context
// ctx that acknowledges a binding, the first of which acknowledges, as the challenge carried it, the
// binding of a challenge of ctx the session was given before it, under a change id that no request
// of ctx the session sent before it carried, nor a challenge or a tail answer's registration in
// force it was given; and returns that registration.
func acknowledgedAnew(t *testing.T, tap *wireTap, ctx string) listenerwire.CatchupRegisterRequest {
	t.Helper()
	ckey, err := native.ContextCkey(liveSession, ctx)
	if err != nil {
		t.Fatal(err)
	}
	changeOf := map[string]func([]byte) (string, error){
		serviceSubject(t, listenerwire.CatchupVerbTail, ctx): func(b []byte) (string, error) {
			req, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailRequest](b)
			return req.RequestID, err
		},
		serviceSubject(t, listenerwire.CatchupVerbFollow, ctx): func(b []byte) (string, error) {
			req, err := listenerwire.DecodeCatchup[listenerwire.CatchupFollowRequest](b)
			return req.Change, err
		},
		serviceSubject(t, listenerwire.CatchupVerbUnfollow, ctx): func(b []byte) (string, error) {
			req, err := listenerwire.DecodeCatchup[listenerwire.CatchupUnfollowRequest](b)
			return req.Change, err
		},
		serviceSubject(t, listenerwire.CatchupVerbRetire, ctx): func(b []byte) (string, error) {
			req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRetireRequest](b)
			return req.Change, err
		},
	}
	register := serviceSubject(t, listenerwire.CatchupVerbRegister, ctx)
	var given []native.ContextBinding
	var earlier []string
	for _, e := range wireOrder(tap.carried.all()) {
		switch {
		case !e.sent:
			if c, err := native.DecodeContextChallenge(e.body); err == nil && c.Challenge.Context == ckey {
				given, earlier = append(given, c.Challenge), append(earlier, c.Change)
			} else if a, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](e.body); err == nil && a.Challenge != nil && a.Challenge.Challenge.Context == ckey {
				given, earlier = append(given, a.Challenge.Challenge), append(earlier, a.Challenge.Change)
			} else if err == nil && a.Result != nil {
				earlier = append(earlier, a.Result.Registration.Change)
			}
		case e.subject == register:
			req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](e.body)
			if err != nil {
				t.Fatalf("the session sent %q on %s: %v", e.body, e.subject, err)
			}
			if req.Acknowledges == nil {
				earlier = append(earlier, req.Change)
				continue
			}
			if !slices.ContainsFunc(given, func(b native.ContextBinding) bool { return reflect.DeepEqual(*req.Acknowledges, b) }) || slices.Contains(earlier, req.Change) {
				t.Fatalf("the session's first registration of context %s that acknowledges a binding is %+v, want one acknowledging one of the bindings %+v it was given, as given, under a change id none of %q", ctx, req, given, earlier)
			}
			return req
		case changeOf[e.subject] != nil:
			change, err := changeOf[e.subject](e.body)
			if err != nil {
				t.Fatalf("the session sent %q on %s: %v", e.body, e.subject, err)
			}
			earlier = append(earlier, change)
		}
	}
	t.Fatalf("the session's wire carries no registration of context %s that acknowledges a binding", ctx)
	return listenerwire.CatchupRegisterRequest{}
}

// copies waits until the host has had n calls, each a copy, and returns their mailbox sequences in
// the order the host had them.
func (r *liveRig) copies(n int) []uint64 {
	r.t.Helper()
	return awaitRecorded(r.t, fmt.Sprintf("%d copies at the host", n), r.host.calls, func(all []hostCall) ([]uint64, bool) {
		var seqs []uint64
		for _, c := range all {
			if c.copy == nil {
				r.t.Fatalf("the host was shown the gap %+v, not a copy", c.gap)
			}
			seqs = append(seqs, c.copy.MailboxSeq)
		}
		return seqs, len(seqs) >= n
	})
}

// countOf waits for the nth (from 1) count of reason, and returns it.
func (r *liveRig) countOf(reason string, nth int) nativeclient.Count {
	r.t.Helper()
	return awaitCount(r.t, r.counts, reason, nth)
}

// subscriptions is the subjects the cluster holds subscribed by the connection named name in the
// session account, as each member's monitoring endpoint lists them, and the member it is on.
func (r *liveRig) subscriptions(name string) []string {
	r.t.Helper()
	return testwait.Until(r.t, "the connection "+name+" on a member", func() ([]string, bool) {
		for _, server := range r.cluster.Servers {
			endpoint := server.MonitorURL() + "/connz?subs=1&limit=1024&acc=" + url.QueryEscape(testnats.CatchupSessionAccount)
			response, err := http.Get(endpoint)
			if err != nil {
				r.t.Fatalf("read %s: %v", endpoint, err)
			}
			var connz struct {
				Connections []struct {
					Name string   `json:"name"`
					Subs []string `json:"subscriptions_list"`
				} `json:"connections"`
			}
			err = json.NewDecoder(response.Body).Decode(&connz)
			response.Body.Close()
			if err != nil {
				r.t.Fatalf("decode %s: %v", endpoint, err)
			}
			for _, c := range connz.Connections {
				if c.Name == name {
					return slices.Sorted(slices.Values(c.Subs)), true
				}
			}
		}
		return nil, false
	})
}

// subjects are the context's live subject, the session's agent-stream control subject and the
// context's reply prefix.
func (r *liveRig) subjects() (live, control, prefix string) {
	r.t.Helper()
	live, err := native.SessionLiveSubject(liveSession, r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	if prefix, err = native.SessionReplyPrefix(liveSession, r.ctx); err != nil {
		r.t.Fatal(err)
	}
	return live, contracts.AgentStreamControlSubject(liveSession), prefix
}

// Start subscribes only the context's live subject, the session's agent-stream control subject and
// the context's reply prefix (and, under that prefix, nats.go's own request replies), and the
// server refuses nothing the session sends: no permissions violation reaches the connection. Its
// tail is answered by the real service and its presence is in the bucket. Catches: a session that
// subscribes one subject more, which the native grant refuses, or that publishes outside it.
func TestStartSubscribesOnlyItsThreeSubjectsAndTheServerRefusesNothing(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	name := "nativeclient-" + t.Name()
	s := r.start(r.cluster.URLs(), name)
	r.view(s, "the tail answer to hold the stream's identity", func(v nativeclient.ContextView) bool { return v.Held != "" })
	live, control, prefix := r.subjects()
	subs := r.subscriptions(name)
	for _, want := range []string{live, control, prefix + ".*"} {
		if !slices.Contains(subs, want) {
			t.Fatalf("the session's connection holds %q, which lacks %s", subs, want)
		}
	}
	for _, sub := range subs {
		if sub != live && sub != control && !strings.HasPrefix(sub, prefix+".") {
			t.Fatalf("the session's connection subscribes %s, outside its three subjects: %q", sub, subs)
		}
	}
	key, err := native.PresenceKey(liveSession, liveInstance)
	if err != nil {
		t.Fatal(err)
	}
	kv, err := r.operator.KeyValue(testnats.Context(t), native.PresenceBucket)
	if err != nil {
		t.Fatal(err)
	}
	entry := testwait.Until(t, "the session's presence in the bucket", func() (jetstream.KeyValueEntry, bool) {
		entry, err := kv.Get(testnats.Context(t), key)
		return entry, err == nil
	})
	if p, err := native.DecodePresence(entry.Value()); err != nil || p.SessionID != liveSession || p.ClientInstanceID != liveInstance {
		t.Fatalf("the presence key holds %+v (%v), want the session's record", p, err)
	}
	for _, c := range r.counts.all() {
		if c.Reason == nativeclient.CountNATSError {
			t.Fatalf("the connection reported %s", c.Detail)
		}
	}
}

// libs-v-frame-identity case 1 on real NATS: with the session's tail request held back on its way
// to the service, the live frames of copies stored after the subscription wait in the buffer, and
// the host gets nothing; once the tail answer comes, the host gets each copy once, in stored
// order. Catches: a session that delivers, discards or takes by predecessor a frame before it
// holds the stream's identity from a tail answer requested after its subscription.
func TestLibsVFrameIdentityCase1ALiveFrameReachesTheHostOnlyAfterTheTailAnswer(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	tailSubject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbTail), liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	held := proxy.Withhold(tailSubject, "")
	s := r.start([]string{proxy.URL()}, "nativeclient-"+t.Name())
	testwait.Receive(t, "the session's tail request held back", held.Held())
	live, _, _ := r.subjects()
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
	first, second := r.store(1), r.store(2)
	v := r.view(s, "both live frames in the buffer", func(v nativeclient.ContextView) bool {
		return slices.Equal(v.Live, []uint64{first, second})
	})
	if v.Held != "" {
		t.Fatalf("the session holds identity %s with its tail request held back", v.Held)
	}
	if calls := r.host.calls.all(); len(calls) != 0 {
		t.Fatalf("the host was shown %d items before the tail answer", len(calls))
	}
	held.Release()
	if got := r.copies(2); !slices.Equal(got, []uint64{first, second}) {
		t.Fatalf("the host had copies %v, want %d then %d once each", got, first, second)
	}
}

// A catch-up read through the real service delivers the stored copies in order, and each handled
// copy's position is written by a compare-and-set on the revision the session holds, through
// positions.UpdateNative, which the exact-key direct get reads back. A write the bucket refuses
// because another writer moved the key is counted, read again and written at the revision read
// after Periods.Retry. Catches: a session that writes a position with no revision, or at 0, which
// fails its start's confirmation or overwrites another writer's record unread.
func TestACatchupReadDeliversInOrderAndWritesThePositionByCompareAndSet(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	written := r.position()
	seqs := []uint64{r.store(1), r.store(2), r.store(3)}
	r.start(r.cluster.URLs(), "nativeclient-"+t.Name())
	if got := r.copies(3); !slices.Equal(got, seqs) {
		t.Fatalf("the host had copies %v, want %v in order", got, seqs)
	}
	reader := r.cluster.Connect(t, 1, r.cluster.Session(t, liveSession, r.ctx))
	read := testwait.Until(t, "the third copy's position", func() (nativeclient.PositionRead, bool) {
		read, err := nativeclient.ReadPosition(testnats.Context(t), reader, liveSession, r.ctx)
		if err != nil {
			t.Fatalf("read the position: %v", err)
		}
		return read, read.Position != nil && read.Position.MailboxSeq == seqs[2]
	})
	if p := read.Position; p.Outcome != native.OutcomeHandled || p.ReadSeq < seqs[2] || read.Revision != written+4 {
		t.Fatalf("the position reads %+v at revision %d, want copy %d handled at %d: the start's confirmation and three writes after %d", p, read.Revision, seqs[2], written+4, written)
	}

	foreign := *read.Position
	foreign.Repeats = 99
	moved := r.writer.Position(liveSession, r.ctx, foreign)
	fourth := r.store(4)
	if got := r.copies(4); got[3] != fourth {
		t.Fatalf("the host's fourth copy is %d, want %d", got[3], fourth)
	}
	if c := r.countOf(nativeclient.CountPositionConflict, 1); c.Detail != fmt.Sprintf("revision %d", read.Revision) {
		t.Fatalf("the conflict names %q, want the revision the session held, %d", c.Detail, read.Revision)
	}
	read = testwait.Until(t, "the fourth copy's position", func() (nativeclient.PositionRead, bool) {
		r.clock.Advance(sessionPeriods.Retry)
		read, err := nativeclient.ReadPosition(testnats.Context(t), reader, liveSession, r.ctx)
		if err != nil {
			t.Fatalf("read the position: %v", err)
		}
		return read, read.Position != nil && read.Position.MailboxSeq == fourth
	})
	if read.Revision != moved+1 || read.Position.Repeats == 99 {
		t.Fatalf("the fourth copy's position is %+v at %d, want it written at the foreign write's revision %d", read.Position, read.Revision, moved)
	}
}

// A reconnect subscribes the three subjects again and reads the tail again (libs-v-frame-identity
// case 2): the proxy cuts the session's connection, and once the reconnect period passes on the
// session's clock the session dials, subscribes and sends a second tail request, which the proxy
// holds back; a copy stored meanwhile waits in the live buffer and the host gets nothing, and once
// the real service answers the held request the host gets the copy once. Catches: a session that
// waits for nats.go to reconnect, that skips the tail read after a reconnect, or that uses a
// frame's sequence on the new connection before its tail answer.
func TestLibsVFrameIdentityCase2AReconnectSubscribesAgainAndReadsTheTailAgain(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	name := "nativeclient-" + t.Name()
	s := r.start([]string{proxy.URL()}, name)
	r.view(s, "the first tail answer", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	tailSubject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbTail), liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	proxy.Cut()
	r.view(s, "the lost connection", func(v nativeclient.ContextView) bool { return !v.Subscribed })
	held := proxy.Withhold(tailSubject, "")
	proxy.Restore()
	r.clock.Advance(liveReconnect)
	testwait.Receive(t, "the second tail request held back", held.Held())
	live, control, prefix := r.subjects()
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
	seq := r.store(1)
	v := r.view(s, "the copy's live frame in the buffer", func(v nativeclient.ContextView) bool { return slices.Equal(v.Live, []uint64{seq}) })
	if v.Held != "" {
		t.Fatalf("the session holds identity %s with its second tail request held back", v.Held)
	}
	if calls := r.host.calls.all(); len(calls) != 0 {
		t.Fatalf("the host was shown %d items before the second tail answer", len(calls))
	}
	held.Release()
	if got := r.copies(1); !slices.Equal(got, []uint64{seq}) {
		t.Fatalf("the host had copies %v after the reconnect, want %d once", got, seq)
	}
	r.view(s, "the second tail answer", func(v nativeclient.ContextView) bool { return v.Subscribed && v.Held != "" && !v.Reading })
	tails := 0
	for _, subject := range proxy.TakeSubjects(t) {
		if subject == tailSubject {
			tails++
		}
	}
	if tails != 2 {
		t.Fatalf("the session sent %d tail requests, want one on each connection", tails)
	}
	subs := r.subscriptions(name)
	for _, want := range []string{live, control, prefix + ".*"} {
		if !slices.Contains(subs, want) {
			t.Fatalf("the new connection lacks %s", want)
		}
	}
}

// libs-v-frame-identity case 5 on real NATS: a frame naming an identity the session does not hold
// starts one tail read, which the real service answers with the identity already held; the frame,
// which arrived before that request, is dropped and counted with no use of its sequence, no second
// tail read follows, and a valid copy stored after it reaches the host. Catches: a session that
// waits for a new identity after a confirming answer, or that reads the tail again for the same
// frame.
func TestLibsVFrameIdentityCase5AFrameOfAnotherIdentityStartsOneTailRead(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	s := r.start([]string{proxy.URL()}, "nativeclient-"+t.Name())
	r.view(s, "the first tail answer", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	live, _, _ := r.subjects()
	sender := r.cluster.ConnectCatchup(t, 1, natscred.CatchupAnswerUser)
	foreign := republished(t, r.storedHeader("mbx-other", 1), r.mailbox, 100, 99, r.envelope(100))
	if err := sender.PublishMsg(&nats.Msg{Subject: live, Header: nats.Header(foreign.header), Data: foreign.data}); err != nil {
		t.Fatalf("publish the foreign frame: %v", err)
	}
	if c := r.countOf(nativeclient.CountWrongIdentity, 1); c.Detail != "mbx-other" {
		t.Fatalf("the dropped frame names %q, want its identity mbx-other", c.Detail)
	}
	seq := r.store(1)
	if got := r.copies(1); !slices.Equal(got, []uint64{seq}) {
		t.Fatalf("the host had copies %v, want %d", got, seq)
	}
	tailSubject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbTail), liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	tails := 0
	for _, subject := range proxy.TakeSubjects(t) {
		if subject == tailSubject {
			tails++
		}
	}
	if tails != 2 {
		t.Fatalf("the session sent %d tail requests, want the connect's and one for the foreign frame", tails)
	}
}

// The session's end retires the context through the retirement endpoint and reports each answer,
// the unavailable one and its retry's result, then closes; the retry carries the retirement's
// change id under a new request id; a suspension of another session sends no retirement. A
// stand-in answers the retirement, since the real service answers unavailable only when it cannot
// read its stores. Catches: an end that hides the unavailable answer, never closes, retries under a
// new change id, or a suspension that retires.
func TestEndSessionRetiresTheContextAndReportsEachAnswer(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	r.position()
	retire, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbRetire), liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	standIn := r.cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser)
	requests := &recorded[listenerwire.CatchupRetireRequest]{}
	stream := r.writer.RegistrationStream()
	if _, err := standIn.Subscribe(retire, func(msg *nats.Msg) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRetireRequest](msg.Data)
		if err != nil {
			return
		}
		answer := native.ContextCommitAnswer{
			Change: req.Change, Seq: 7, RegistrationSeq: r.registration, RegistrationStream: stream,
			Watermark: native.ContextWatermark{At: time.Now()},
		}
		data, _ := native.EncodeContextCommitAnswer(answer)
		if len(requests.all()) == 0 {
			data, _ = native.EncodeContextRefusal(native.ContextRefusal{Change: req.Change, Refused: native.ContextRefusalUnavailable, RetryAfterMs: listenerwire.CatchupUnavailableRetryAfterMs})
		}
		requests.add(req)
		_ = msg.Respond(data)
	}); err != nil {
		t.Fatalf("subscribe the stand-in: %v", err)
	}
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, retire)

	suspended := r.start(r.cluster.URLs(), "nativeclient-suspended-"+t.Name())
	if err := suspended.Suspend(testwait.Context(t)); err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	if n := len(requests.all()); n != 0 {
		t.Fatalf("the suspension sent %d retirements", n)
	}

	s := r.start(r.cluster.URLs(), "nativeclient-"+t.Name())
	done := endOf(t, s)
	testwait.Until(t, "the retirement asked again", func() (int, bool) {
		n := len(requests.all())
		if n < 2 {
			r.clock.Advance(sessionPeriods.Retry)
		}
		return n, n >= 2
	})
	reports := endedWell(t, testwait.Receive(t, "the session's end", done)).Retirements
	if len(reports) != 2 || reports[0].Refusal == nil || reports[0].Refusal.Refused != native.ContextRefusalUnavailable || reports[1].Result == nil || reports[1].SentAt.Before(reports[0].AnsweredAt) {
		t.Fatalf("the end reported %+v, want the unavailable answer, then the retry's result", reports)
	}
	if all := requests.all(); all[0].Change != all[1].Change || all[0].RequestID == all[1].RequestID {
		t.Fatalf("the retirement went as %+v, then as %+v; want its change id again under a new request id", all[0], all[1])
	}
	if _, err := s.View(testwait.Context(t)); err == nil {
		t.Fatal("the ended session still answers View")
	}
}

// libs-v-protocol-go, the injected messages: while the session's tail request is in flight (the
// proxy holds it back), another session's connection aims the reply of its own presence write at
// the session's reply prefix, its live subject and its agent-stream control subject, so the
// bucket's publish acknowledgement, a message with no header and no reply subject, arrives on each;
// and a publisher of the live subjects sends a copy's republish whose Nats-Stream names the source
// stream, ENVOY_NOTIFICATIONS, and a catch-up frame carrying the Nats-TTL only a republish may
// carry. The session drops and counts each: the reply as one that names no request, each live
// message as a frame the decoder refuses, for its reason, and the control as no control. Catches: a
// session that takes any message under its reply prefix (as the answer of the request in flight,
// among others), any live message or control, a frame of the source stream's spelling, or a
// service frame with a republish's Nats-TTL.
func TestLibsVProtocolInjectedMessagesAreDroppedAndCounted(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	r.position()
	tailSubject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbTail), liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	held := proxy.Withhold(tailSubject, "")
	r.start([]string{proxy.URL()}, "nativeclient-"+t.Name())
	testwait.Receive(t, "the session's tail request held back, in flight", held.Held())
	peerCtx, err := liveToken.ContextID(peerSession)
	if err != nil {
		t.Fatal(err)
	}
	peer := r.cluster.Connect(t, 1, r.cluster.Session(t, peerSession, peerCtx))
	presence, err := native.PresenceKeySubject(peerSession, "")
	if err != nil {
		t.Fatal(err)
	}
	live, control, prefix := r.subjects()
	r.cluster.AwaitAccountInterest(t, testnats.CatchupSessionAccount, prefix+".forged")
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
	for _, reply := range []string{prefix + ".0123456789abcdef0123456789abcdef", live, control} {
		if err := peer.PublishMsg(&nats.Msg{Subject: presence, Reply: reply, Data: []byte("x")}); err != nil {
			t.Fatalf("publish the peer's presence: %v", err)
		}
	}
	identity := r.writer.MailboxIdentity()
	stored := r.storedHeader(identity, 1)
	wrongStream := republished(t, stored, r.mailbox, 1, 0, r.envelope(1))
	wrongStream.header[native.HeaderNatsStream] = []string{"ENVOY_NOTIFICATIONS"}
	withTTL := serviceFrame(t, stored, r.mailbox, 1, identity, "0123456789abcdef0123456789abcdef", 0, r.envelope(1))
	withTTL.header[native.HeaderNatsTTL] = []string{native.FanoutCopyTTL}
	sender := r.cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser)
	for _, frame := range []message{wrongStream, withTTL} {
		if err := sender.PublishMsg(&nats.Msg{Subject: live, Header: nats.Header(frame.header), Data: frame.data}); err != nil {
			t.Fatalf("publish a frame: %v", err)
		}
	}
	// The reply aimed at the prefix is judged either way the session can take it: as a reply that
	// names no request, or as the answer of the request in flight, which its decoder refuses. The
	// wait ends on both, so the reason is read by value.
	judged := awaitRecorded(t, "the reply under the prefix judged", r.counts, func(all []nativeclient.Count) (nativeclient.Count, bool) {
		for _, c := range all {
			if (c.Reason == nativeclient.CountReplyUnmatched && strings.HasPrefix(c.Detail, prefix+".")) || c.Reason == nativeclient.CountReplyRefused {
				return c, true
			}
		}
		return nativeclient.Count{}, false
	})
	if judged.Reason != nativeclient.CountReplyUnmatched {
		t.Fatalf("the reply under the prefix was counted %+v, want one that names no request", judged)
	}
	r.countOf(nativeclient.CountControlRefused, 1)
	r.countOf(nativeclient.CountFrameRefused, 3)
	var reasons []string
	for _, c := range r.counts.all() {
		if c.Reason == nativeclient.CountFrameRefused {
			reasons = append(reasons, c.Detail)
		}
	}
	if want := []string{native.RefusalForbiddenHeader, native.RefusalInvalidHeader, native.RefusalMissingHeader}; !slices.Equal(slices.Sorted(slices.Values(reasons)), want) {
		t.Fatalf("the refused frames name %q, want the acknowledgement's missing header, the source stream's invalid one and the service frame's forbidden Nats-TTL, %q", reasons, want)
	}
	if calls := r.host.calls.all(); len(calls) != 0 {
		t.Fatalf("the host was shown %+v", calls)
	}
}

// The session-end tests below run on the real catch-up service, which stores and answers each
// registration, retirement and tail check; the session connects through a proxy, which holds back
// a request on its way to the service where a test needs it in flight (testnats.Proxy.Withhold).

// serviceSubject is the subject of verb for context ctx of the session.
func serviceSubject(t *testing.T, verb listenerwire.CatchupVerb, ctx string) string {
	t.Helper()
	subject, err := native.SessionServiceSubject(string(verb), liveSession, ctx)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

// tokenOf is the token answer of a person's scope of projects, and contextOf its context id.
func tokenOf(projects ...string) native.TokenAnswer {
	return native.TokenAnswer{Scope: "person", Projects: projects}
}

func contextOf(t *testing.T, projects ...string) string {
	t.Helper()
	ctx, err := tokenOf(projects...).ContextID(liveSession)
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

// moveTo moves session s to the context of a person's scope of projects, and returns its id.
func (r *liveRig) moveTo(s *nativeclient.Session, projects ...string) string {
	r.t.Helper()
	ctx, err := s.ChangeScope(testwait.Context(r.t), tokenOf(projects...), []string{liveSendSubject})
	if err != nil {
		r.t.Fatalf("change the session's scope to %q: %v", projects, err)
	}
	return ctx
}

// publishedOf is how many publishes on subject subjects, as the proxy read them, holds.
func publishedOf(subjects []string, subject string) int {
	n := 0
	for _, s := range subjects {
		if s == subject {
			n++
		}
	}
	return n
}

// tailOf is the service's answer to a tail check of context ctx, asked as a session asks one.
func (r *liveRig) tailOf(ctx string) listenerwire.CatchupTailAnswer {
	r.t.Helper()
	conn := r.cluster.Connect(r.t, 2, r.cluster.Session(r.t, liveSession, ctx))
	body, err := listenerwire.EncodeCatchup(listenerwire.CatchupTailRequest{RequestID: id.New()})
	if err != nil {
		r.t.Fatal(err)
	}
	reply, err := conn.RequestWithContext(testnats.Context(r.t), serviceSubject(r.t, listenerwire.CatchupVerbTail, ctx), body)
	if err != nil {
		r.t.Fatalf("ask the tail of context %s: %v", ctx, err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](reply.Data)
	if err != nil {
		r.t.Fatalf("the tail answer of context %s: %v", ctx, err)
	}
	return answer
}

// libs-v-send-dial, the session of three contexts: the session moves from its context to two more,
// whose registrations the proxy holds back so no old context retires; its end sends the three
// retirements in one step, so with each held back by the proxy, which no answer can then come
// before, the session's wire carries all three once the first is held; it reports each context's
// answer once (the registered one's result, and the unknown of each never registered) with its send
// and answer times, sends no registration, and closes. Catches: an end that skips a context's
// retirement, or retires the contexts one after another.
func TestLibsVSendDialTheEndRetiresThreeContextsAtOnce(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	contexts := []string{r.ctx, contextOf(t, "DOCS", "INFRA"), contextOf(t, "DOCS")}
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	for _, ctx := range contexts[1:] {
		proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbRegister, ctx), "")
	}
	tap := newWireTap()
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), tap.on)
	r.moveTo(s, "DOCS", "INFRA")
	r.moveTo(s, "DOCS")
	held := make([]*testnats.Withheld, len(contexts))
	for i, ctx := range contexts {
		held[i] = proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbRetire, ctx), "")
	}
	reports := endOf(t, s)
	r.until("a retirement held back", func() bool {
		return slices.ContainsFunc(held, func(w *testnats.Withheld) bool {
			select {
			case <-w.Held():
				return true
			default:
				return false
			}
		})
	})
	r.flushed(s)
	for _, ctx := range contexts {
		if n := len(sentOn(tap.carried.all(), serviceSubject(t, listenerwire.CatchupVerbRetire, ctx))); n != 1 {
			t.Fatalf("before any retirement was answered the end sent %d retirements of context %s, want one of each of %q", n, ctx, contexts)
		}
	}
	for _, w := range held {
		w.Release()
	}
	report := endedWell(t, testwait.Receive(t, "the session's end", reports))
	reported := map[string]nativeclient.RetirementReport{}
	var firstAnswer time.Time
	for _, rt := range report.Retirements {
		if _, twice := reported[rt.Context]; twice {
			t.Fatalf("the end reported context %s's retirement twice: %+v", rt.Context, report.Retirements)
		}
		reported[rt.Context] = rt
		if firstAnswer.IsZero() || rt.AnsweredAt.Before(firstAnswer) {
			firstAnswer = rt.AnsweredAt
		}
	}
	if len(reported) != 3 || reported[r.ctx].Result == nil {
		t.Fatalf("the end reported %+v, want one answer of each of %q, the registered context's a result", report.Retirements, contexts)
	}
	for _, ctx := range contexts[1:] {
		if a := reported[ctx]; a.Refusal == nil || a.Refusal.Refused != native.ContextRefusalUnknown {
			t.Fatalf("context %s, never registered, answered %+v, want the service's unknown", ctx, a)
		}
	}
	for _, rt := range report.Retirements {
		if !rt.SentAt.Before(firstAnswer) {
			t.Fatalf("context %s's retirement went at %v, not before the first answer at %v", rt.Context, rt.SentAt, firstAnswer)
		}
	}
	r.connectionsClosed()
	if n := publishedOf(proxy.TakeSubjects(t), serviceSubject(t, listenerwire.CatchupVerbRegister, r.ctx)); n != 0 {
		t.Fatalf("the session registered its first context %d times", n)
	}
	if _, err := s.View(testwait.Context(t)); err == nil {
		t.Fatal("the ended session still answers View")
	}
}

// libs-v-send-dial, a failed retirement: the session ends holding two contexts, its first,
// registered at its start, and the one it moved to, whose registration in force the service holds
// (recordRegistration) while the proxy holds back the session's own registration of it, so the
// first does not retire on the move. The end sends both retirements, and the service retires the
// moved-to context. The proxy holds back the first context's retirement, so the service never sees
// that request, and the test has the service answer it with a bad_request refusal, which no retry
// changes: it sends the service, from the session's own user and under the held request's reply
// subject and request id, a retirement whose body the service cannot decode
// (unreadableRetirement). The end reports that refusal and the moved-to context's result, counts
// the refusal, asks for no retirement of the first context again, and closes; the service then
// answers the first context's tail check as registered and the moved-to context's as retired.
// Catches: an end that marks the failed context retired, which counts no refusal, and one that
// retries the bad_request, whose second retirement of the context the proxy reads.
func TestLibsVSendDialAFailedRetirementLeavesItsContextRegisteredAndTheEndCloses(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	moved := contextOf(t, "DOCS")
	r.recordRegistration(moved, tokenOf("DOCS"))
	retire := serviceSubject(t, listenerwire.CatchupVerbRetire, r.ctx)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbRegister, moved), "")
	held := proxy.Withhold(retire, "")
	s := r.start([]string{proxy.URL()}, "nativeclient-"+t.Name())
	r.moveTo(s, "DOCS")
	reports := endOf(t, s)
	testwait.Receive(t, "the first context's retirement held back", held.Held())
	reply, body := held.Request()
	request, err := listenerwire.DecodeCatchup[listenerwire.CatchupRetireRequest](body)
	if err != nil {
		t.Fatalf("the held retirement %q: %v", body, err)
	}
	answerer := r.cluster.Connect(t, 1, r.cluster.Session(t, liveSession, r.ctx))
	if err := answerer.PublishMsg(&nats.Msg{Subject: retire, Reply: reply, Data: unreadableRetirement(request.RequestID)}); err != nil {
		t.Fatalf("send the service the unreadable retirement: %v", err)
	}
	var (
		sent  []string
		ended endResult
	)
	r.until("the session's end", func() bool {
		sent = append(sent, proxy.TakeSubjects(t)...)
		if n := publishedOf(sent, retire); n > 1 {
			t.Fatalf("the session sent the first context's retirement %d times, after a bad_request no retry changes", n)
		}
		select {
		case ended = <-reports:
			return true
		default:
			return false
		}
	})
	report := endedWell(t, ended)
	answers := map[string]nativeclient.RetirementReport{}
	for _, rt := range report.Retirements {
		if _, twice := answers[rt.Context]; twice {
			t.Fatalf("the end reported context %s's retirement twice: %+v", rt.Context, report.Retirements)
		}
		answers[rt.Context] = rt
	}
	var failed *nativeclient.ServiceRefused
	if len(answers) != 2 || answers[moved].Result == nil || !errors.As(answers[r.ctx].Err, &failed) || failed.Code != string(listenerwire.CatchupRefusalBadRequest) {
		t.Fatalf("the end reported %+v, want the first context's bad_request of request %s and the moved-to context's result", report.Retirements, request.RequestID)
	}
	// EndSession returns once the session has closed, after every count it made.
	var refusals []nativeclient.Count
	for _, c := range r.counts.all() {
		if c.Reason == nativeclient.CountRefusal && c.Context == r.ctx {
			refusals = append(refusals, c)
		}
	}
	if len(refusals) != 1 || refusals[0].Detail != string(listenerwire.CatchupRefusalBadRequest) {
		t.Fatalf("the first context's refusals were counted as %+v, want its bad_request once", refusals)
	}
	if n := publishedOf(append(sent, proxy.TakeSubjects(t)...), retire); n != 1 {
		t.Fatalf("the session sent the first context's retirement %d times, want once", n)
	}
	if tail := r.tailOf(r.ctx); tail.Result == nil {
		t.Fatalf("the failed context's tail answers %+v, want it registered", tail)
	}
	if tail := r.tailOf(moved); tail.Challenge == nil || tail.Challenge.Challenge.Reason != native.ContextChallengeRetired {
		t.Fatalf("the retired context's tail answers %+v, want a retired challenge", tail)
	}
	if _, err := s.View(testwait.Context(t)); err == nil {
		t.Fatal("the ended session still answers View")
	}
}

// unreadableRetirement is a retirement request body that names request id but that the catch-up
// service cannot decode, for the escaped lone surrogate of a field the request does not know: the
// service answers it with its bad_request refusal of that request id (internal/catchup's
// refuseBody), a refusal no retry changes.
func unreadableRetirement(id string) []byte {
	return fmt.Appendf(nil, `{"request_id":%q,"unread":"\ud800"}`, id)
}

// libs-v-send-dial, the end's recoveries stop: the session's one context, registered at its start,
// is answered retired (a retirement committed on its head) or unknown (no head of it) by the
// service, to a tail check the proxy holds back until the session's end has sent the context's
// retirement, which the proxy holds too. The session takes the answer (its view no longer
// registered), sends no registration during or after its end, and closes once the retirement goes
// on; a running session of the context given the same answer reports the gap once, which the host
// holds with no registration acknowledging a binding on the session's wire meanwhile, and then
// registers the context again, acknowledging the challenge's binding under a new change id, the one
// registration of it the proxy saw. The third subtest ends a session of three contexts with a
// reconnect recovery pending (endWithAPendingReconnect). Catches: an end that keeps the
// re-registration after a retired or unknown tail answer, a running session that registers before
// its host's report succeeds, and one that lets a pending reconnect recovery register.
func TestLibsVSendDialNoRegistrationDuringTheEndAfterRetiredAndUnknownTailAnswers(t *testing.T) {
	t.Parallel()
	for _, code := range []listenerwire.CatchupRefusalCode{listenerwire.CatchupRefusalRetired, listenerwire.CatchupRefusalUnknown} {
		t.Run(string(code), func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			if code == listenerwire.CatchupRefusalRetired {
				r.position()
			} else {
				r.unrecordedPosition()
			}
			register := serviceSubject(t, listenerwire.CatchupVerbRegister, r.ctx)
			proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
			tail := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx), "")
			retire := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbRetire, r.ctx), "")
			s := r.start([]string{proxy.URL()}, "nativeclient-"+t.Name())
			if v := r.view(s, "the session's start", func(nativeclient.ContextView) bool { return true }); !v.Registered {
				t.Fatalf("the session started with %+v, want its context registered", v)
			}
			testwait.Receive(t, "the tail request held back", tail.Held())
			reports := endOf(t, s)
			testwait.Receive(t, "the retirement held back", retire.Held())
			if code == listenerwire.CatchupRefusalRetired {
				r.writer.ContextRecord(listenerwire.CatchupContextRecord{
					SessionID: liveSession, ContextID: r.ctx, Kind: listenerwire.CatchupContextRetirement, Change: id.New(),
					Scope: liveToken.Scope, Projects: liveToken.Projects, Topics: []string{liveSendSubject}, RegistrationSeq: &r.registration,
					MailboxStreamID: r.writer.MailboxIdentity(), TailSeq: r.writer.MailboxTail(), TailAt: time.Now(),
				})
			}
			tail.Release()
			r.view(s, "the "+string(code)+" tail answer taken", func(v nativeclient.ContextView) bool { return !v.Registered })
			retire.Release()
			report := endedWell(t, testwait.Receive(t, "the session's end", reports))
			r.connectionsClosed()
			if len(report.Retirements) != 1 {
				t.Fatalf("the end reported %+v, want the context's answer", report.Retirements)
			}
			if n := publishedOf(proxy.TakeSubjects(t), register); n != 0 {
				t.Fatalf("the ending session registered its context %d times", n)
			}

			r.host.reportHold = make(chan struct{})
			tap := newWireTap()
			running := r.startWith([]string{proxy.URL()}, "nativeclient-running-"+t.Name(), tap.on)
			r.unregisteredWhileTheReportIsHeld(running, tap, r.ctx)
			r.view(running, "the running session's new registration in force", func(v nativeclient.ContextView) bool {
				return v.Registered && v.RegistrationSeq != r.registration
			})
			if n := publishedOf(proxy.TakeSubjects(t), register); n != 1 {
				t.Fatalf("the context was registered %d times, want once, by the running session", n)
			}
			kind := nativeclient.GapContextUnknown
			if code == listenerwire.CatchupRefusalRetired {
				kind = nativeclient.GapContextRetired
			}
			if gaps := r.contextGaps(); len(gaps) != 1 || gaps[0].Kind != kind {
				t.Fatalf("the host was shown context gaps %+v, want the running session's one %s report", gaps, kind)
			}
			acknowledgedAnew(t, tap, r.ctx)
		})
	}
	t.Run("three contexts and a pending reconnect", endWithAPendingReconnect)
}

// endWithAPendingReconnect (libs-v-send-dial) ends a session of three contexts, each on a
// connection of its own: a, registered at the start, b, which a moved to and the service
// registered, and c, which b moved to and whose registration the proxy holds back, so c never
// registers and the session drops neither a nor b; a's retirement on the move to b is held back
// too. The session dials the proxy cut first, and cut refuses every dial while a and b connect, so
// they reach the steady proxy, and c reaches cut. While the session runs, cut drops c's
// connection, and c's reconnect sends its owed registration again. Cut drops it once more before
// the end, so c's reconnect, owing that registration, is pending when the end starts. The end's
// retirement of b completes, refused unknown since b's head key is deleted (forgetHead), while a's
// stays held back; a's and b's tail checks, held back since they connected, are answered retired
// and unknown during the end; and c's reconnect carries its retirement, refused unknown. Once a's
// retirement goes on, the end reports each context's answer once, b's before a's, and closes, with
// no registration of any of the three sent from the end's start on. Catches: an end that lets the
// pending reconnect recovery register. a and b, which their moves stop, register again in no
// running session either, so an end that keeps the re-registration after a retired or unknown tail
// answer fails the subtests of one context, not this one.
func endWithAPendingReconnect(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	a, b, c := r.ctx, contextOf(t, "DOCS", "INFRA"), contextOf(t, "DOCS")
	steady := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	cut := testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
	tailA := steady.Withhold(serviceSubject(t, listenerwire.CatchupVerbTail, a), "")
	tailB := steady.Withhold(serviceSubject(t, listenerwire.CatchupVerbTail, b), "")
	retireA := steady.Withhold(serviceSubject(t, listenerwire.CatchupVerbRetire, a), "")
	registerC := serviceSubject(t, listenerwire.CatchupVerbRegister, c)
	heldC := cut.Withhold(registerC, "")

	cut.Cut()
	s := r.startWith([]string{cut.URL(), steady.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		cfg.NATS = append(cfg.NATS, nats.DontRandomize())
	})
	testwait.Receive(t, "a's tail request held back", tailA.Held())
	r.moveTo(s, "DOCS", "INFRA")
	testwait.Receive(t, "b's tail request held back", tailB.Held())
	// a retires on the move once b's registration is in force.
	testwait.Receive(t, "a's retirement on the move held back", retireA.Held())
	cut.Restore()
	r.moveTo(s, "DOCS")
	testwait.Receive(t, "c's registration held back", heldC.Held())
	views := func(what string, holds func(map[string]nativeclient.ContextView) bool) {
		t.Helper()
		testwait.Until(t, what, func() (map[string]nativeclient.ContextView, bool) {
			v := r.views(s)
			return v, holds(v)
		})
	}

	cut.Cut()
	views("c's lost connection", func(v map[string]nativeclient.ContextView) bool { return !v[c].Subscribed })
	cut.Restore()
	r.clock.Advance(liveReconnect)
	var sent []string
	testwait.Until(t, "c's registration sent again on the running session's reconnect", func() (int, bool) {
		sent = append(sent, cut.TakeSubjects(t)...)
		n := publishedOf(sent, registerC)
		return n, n >= 2
	})
	cut.Cut()
	views("c's connection lost again", func(v map[string]nativeclient.ContextView) bool { return !v[c].Subscribed })
	cut.Restore()
	r.endRegistration(listenerwire.CatchupRefusalRetired)
	r.forgetHead(b)
	steady.TakeSubjects(t)
	cut.TakeSubjects(t)

	counted := len(r.counts.all())
	reports := endOf(t, s)
	if got := r.refusalCounted(b, counted); got.Detail != string(listenerwire.CatchupRefusalUnknown) {
		t.Fatalf("b's retirement was refused %+v, want unknown", got)
	}
	tailA.Release()
	tailB.Release()
	views("a's retired and b's unknown tail answers taken", func(v map[string]nativeclient.ContextView) bool {
		return !v[a].Registered && !v[b].Registered
	})
	r.clock.Advance(liveReconnect)
	if got := r.refusalCounted(c, counted); got.Detail != string(listenerwire.CatchupRefusalUnknown) {
		t.Fatalf("c's retirement on its reconnect was refused %+v, want unknown", got)
	}
	select {
	case got := <-reports:
		t.Fatalf("the end finished with a's retirement held back: %+v, %v", got.report, got.err)
	default:
	}
	retireA.Release()
	report := endedWell(t, testwait.Receive(t, "the session's end", reports))

	reported := map[string]nativeclient.RetirementReport{}
	for _, rt := range report.Retirements {
		if _, twice := reported[rt.Context]; twice {
			t.Fatalf("the end reported context %s's retirement twice: %+v", rt.Context, report.Retirements)
		}
		reported[rt.Context] = rt
	}
	unknown := func(rt nativeclient.RetirementReport) bool {
		return rt.Refusal != nil && rt.Refusal.Refused == native.ContextRefusalUnknown
	}
	if len(reported) != 3 || reported[a].Result == nil || !unknown(reported[b]) || !unknown(reported[c]) {
		t.Fatalf("the end reported %+v, want a's result and b's and c's unknown", report.Retirements)
	}
	if !reported[b].AnsweredAt.Before(reported[a].AnsweredAt) {
		t.Fatalf("a's held retirement was answered at %v, not after b's at %v", reported[a].AnsweredAt, reported[b].AnsweredAt)
	}
	sent = append(steady.TakeSubjects(t), cut.TakeSubjects(t)...)
	for name, ctx := range map[string]string{"a": a, "b": b, "c": c} {
		if n := publishedOf(sent, serviceSubject(t, listenerwire.CatchupVerbRegister, ctx)); n != 0 {
			t.Fatalf("the ending session registered context %s (%s) %d times", name, ctx, n)
		}
	}
	if _, err := s.View(testwait.Context(t)); err == nil {
		t.Fatal("the ended session still answers View")
	}
	r.connectionsClosed()
}

// refusalCounted waits for the first count of a refusal of context ctx's among the counts from
// the from-th on, and returns it.
func (r *liveRig) refusalCounted(ctx string, from int) nativeclient.Count {
	r.t.Helper()
	return awaitRecorded(r.t, "a refusal of context "+ctx+" counted", r.counts, func(all []nativeclient.Count) (nativeclient.Count, bool) {
		for _, c := range all[min(from, len(all)):] {
			if c.Reason == nativeclient.CountRefusal && c.Context == ctx {
				return c, true
			}
		}
		return nativeclient.Count{}, false
	})
}

type liveRules struct {
	r       *liveRig
	tap     *wireTap
	order   atomic.Uint64
	mu      sync.Mutex
	runs    []*liveRuleRun
	events  *recorded[liveHostEvent]
	initial map[int]string
}

type liveHostEvent struct {
	Order           uint64                   `json:"order"`
	Run             int                      `json:"run"`
	Call            uint64                   `json:"call,omitempty"`
	Kind            string                   `json:"kind"`
	Session         string                   `json:"session,omitempty"`
	Context         string                   `json:"context,omitempty"`
	Receiver        string                   `json:"receiver,omitempty"`
	Stream          string                   `json:"stream,omitempty"`
	Connection      int64                    `json:"connection,omitempty"`
	RoleLiveAndPage bool                     `json:"role_live_and_page,omitempty"`
	Traversal       string                   `json:"traversal,omitempty"`
	RoleHold        *nativeclient.HeldRole   `json:"role_hold,omitempty"`
	Seen            *time.Time               `json:"generation_seen,omitempty"`
	New             bool                     `json:"new,omitempty"`
	Gap             *nativeclient.Gap        `json:"gap,omitempty"`
	Copy            *nativeclient.Copy       `json:"copy,omitempty"`
	Count           uint64                   `json:"count,omitempty"`
	Outcome         nativeclient.HostOutcome `json:"outcome,omitempty"`
	Expired         bool                     `json:"expired,omitempty"`
	Error           string                   `json:"error,omitempty"`
}

type liveRuleRun struct {
	rules        *liveRules
	untilClosed  context.Context
	id           int
	session      string
	ready        chan struct{}
	s            *nativeclient.Session
	conns        *recorded[*nats.Conn]
	mu           sync.Mutex
	ambiguous    map[uint64][]liveFrameIdentity
	wireMu       sync.Mutex
	wireBuffers  map[wireDirection][]byte
	wireContexts map[int64]string
	wireFrames   map[liveFrameIdentity]liveFrameSource
	wireStreams  map[string][]string
	wireCopies   map[liveCopyKey][]liveFrameIdentity
}

func newLiveRules(r *liveRig) *liveRules {
	g := &liveRules{r: r, tap: newWireTap(), events: &recorded[liveHostEvent]{}, initial: map[int]string{}}
	r.t.Cleanup(g.check)
	return g
}

func (g *liveRules) prepare(cfg *nativeclient.SessionConfig) *liveRuleRun {
	g.mu.Lock()
	run := &liveRuleRun{rules: g, untilClosed: testwait.Context(g.r.t), id: len(g.runs) + 1, session: cfg.Session, ready: make(chan struct{}), conns: &recorded[*nats.Conn]{}, ambiguous: map[uint64][]liveFrameIdentity{}}
	run.wireBuffers = map[wireDirection][]byte{}
	run.wireContexts = map[int64]string{}
	run.wireFrames = map[liveFrameIdentity]liveFrameSource{}
	run.wireStreams = map[string][]string{}
	run.wireCopies = map[liveCopyKey][]liveFrameIdentity{}
	g.initial[run.id], _ = cfg.Token.ContextID(cfg.Session)
	for _, held := range cfg.Roles {
		run.event(liveHostEvent{Kind: "role_hold", Context: g.initial[run.id], RoleHold: &held})
	}
	g.runs = append(g.runs, run)
	g.mu.Unlock()
	cfg.Dialer = liveRuleDialer{run: run, inner: cfg.Dialer}
	cfg.NATS = append(cfg.NATS, func(o *nats.Options) error {
		previous := o.ConnectedCB
		o.ConnectedCB = func(c *nats.Conn) {
			run.conns.add(c)
			g.r.conns.add(c)
			if previous != nil {
				previous(c)
			}
		}
		return nil
	})
	cfg.Host = &liveRuleHost{Host: cfg.Host, run: run}
	return run
}

func (r *liveRuleRun) started(s *nativeclient.Session) {
	r.s = s
	close(r.ready)
}

func (r *liveRuleRun) event(e liveHostEvent) uint64 {
	e.Order, e.Run = r.rules.order.Add(1), r.id
	if e.Copy != nil {
		c := *e.Copy
		c.Envelope = listenerwire.Envelope{EventID: c.Envelope.EventID}
		e.Copy = &c
	}
	if e.Session == "" {
		e.Session = r.session
	}
	r.rules.events.add(e)
	return e.Order
}

type liveRuleDialer struct {
	run   *liveRuleRun
	inner natsdial.Dialer
}

func (d liveRuleDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	inner := d.inner
	if inner == nil {
		inner = &net.Dialer{}
	}
	conn, err := inner.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return &liveRuleConn{Conn: conn, run: d.run, id: d.run.rules.tap.conns.Add(1)}, nil
}

type liveRuleConn struct {
	net.Conn
	run *liveRuleRun
	id  int64
}

func (c *liveRuleConn) record(b []byte, sent bool) {
	c.run.wireMu.Lock()
	defer c.run.wireMu.Unlock()
	g := c.run.rules
	order := g.order.Add(1)
	g.tap.carried.add(carried{conn: c.id, sent: sent, data: slices.Clone(b), run: c.run.id, order: order})
	c.run.indexWire(c.id, sent, order, b)
}

func (c *liveRuleConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		c.record(b[:n], false)
	}
	return n, err
}

func (c *liveRuleConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if n > 0 {
		c.record(b[:n], true)
	}
	return n, err
}

type liveRuleHost struct {
	nativeclient.Host
	run *liveRuleRun
}

func (h *liveRuleHost) Handle(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, error) {
	source, candidates := h.run.copySource(c)
	source.Kind, source.Copy = "handle", &c
	call := h.run.event(source)
	if candidates != nil {
		h.run.mu.Lock()
		h.run.ambiguous[call] = candidates
		h.run.mu.Unlock()
	}
	outcome, err := h.Host.Handle(context.WithValue(ctx, liveHandleScopeKey{}, &liveHandleScope{run: h.run, call: call}), c)
	e := source
	e.Kind, e.Call, e.Outcome = "handled", call, outcome
	if err != nil {
		e.Error = err.Error()
	}
	h.run.event(e)
	return outcome, err
}

func (h *liveRuleHost) ReportGap(ctx context.Context, gap nativeclient.Gap) (nativeclient.HostOutcome, error) {
	receiver := h.run.gapSource(gap).Receiver
	call := h.run.event(liveHostEvent{Kind: "report", Context: gap.Context, Receiver: receiver, Gap: &gap})
	outcome, err := h.Host.ReportGap(ctx, gap)
	h.run.checkHeld(gap.Context, gap.RecordKey)
	e := liveHostEvent{Kind: "reported", Call: call, Context: gap.Context, Receiver: receiver, Gap: &gap, Outcome: outcome, Expired: ctx.Err() != nil}
	if err != nil {
		e.Error = err.Error()
	}
	h.run.event(e)
	return outcome, err
}

func (h *liveRuleHost) ContextIsNew(ctx context.Context, session, cid string, seen *time.Time) (bool, error) {
	h.run.event(liveHostEvent{Kind: "question", Session: session, Context: cid, Seen: seen})
	isNew, err := h.Host.ContextIsNew(ctx, session, cid, seen)
	h.run.checkHeld(cid, "")
	e := liveHostEvent{Kind: "answered", Session: session, Context: cid, Seen: seen, New: isNew, Expired: ctx.Err() != nil}
	if err != nil {
		e.Error = err.Error()
	}
	h.run.event(e)
	return isNew, err
}

func (h *liveRuleHost) WithheldCopies(ctx context.Context, session, cid string, count uint64) error {
	h.run.event(liveHostEvent{Kind: "withheld", Session: session, Context: cid, Count: count})
	return h.Host.WithheldCopies(ctx, session, cid, count)
}

func (r *liveRuleRun) flush() error {
	select {
	case <-r.ready:
	case <-r.untilClosed.Done():
		return r.untilClosed.Err()
	}
	if r.s != nil {
		if _, err := r.s.Views(r.untilClosed); err != nil && !errors.Is(err, nativeclient.ErrClosed) {
			return err
		}
	}
	if len(r.conns.all()) == 0 {
		return errors.New("the held host answer has no recorded NATS connection to flush")
	}
	for _, c := range r.conns.all() {
		if !c.IsClosed() {
			if err := c.FlushWithContext(r.untilClosed); err != nil && !errors.Is(err, nats.ErrConnectionClosed) {
				return err
			}
		}
	}
	return nil
}

func (r *liveRuleRun) checkHeld(cid, key string) {
	if err := r.flush(); err != nil {
		r.rules.r.t.Errorf("flush before releasing host answer: %v", err)
		return
	}
	r.rules.checkHeld(r.id, cid, key)
}

type liveChallenge struct {
	wireEvent
	context string
	key     string
	answer  native.ContextChallenge
}

type liveAcknowledgment struct {
	wireEvent
	context string
	change  string
	binding native.ContextBinding
}

func (g *liveRules) protocol() ([]liveChallenge, []liveAcknowledgment) {
	var challenges []liveChallenge
	var acks []liveAcknowledgment
	for _, e := range wireOrder(g.tap.carried.all()) {
		if !e.sent {
			ch, err := native.DecodeContextChallenge(e.body)
			if err != nil {
				tail, tailErr := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](e.body)
				if tailErr != nil || tail.Challenge == nil {
					continue
				}
				ch = tail.Challenge.ContextChallenge
			}
			key, err := native.GapChallengeRecordKey(ch.Challenge)
			if err != nil {
				continue
			}
			parts := strings.Split(e.subject, ".")
			if len(parts) < 2 {
				continue
			}
			challenges = append(challenges, liveChallenge{wireEvent: e, context: parts[len(parts)-2], key: key, answer: ch})
			continue
		}
		parts := strings.Split(e.subject, ".")
		if len(parts) < 2 || !strings.Contains(e.subject, ".register.") {
			continue
		}
		cid := parts[len(parts)-1]
		if req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](e.body); err == nil && req.Acknowledges != nil {
			acks = append(acks, liveAcknowledgment{wireEvent: e, context: cid, change: req.Change, binding: *req.Acknowledges})
		} else if manifest, err := native.DecodeContextManifest(e.body); err == nil && manifest.Acknowledges != nil {
			acks = append(acks, liveAcknowledgment{wireEvent: e, context: cid, change: manifest.Change, binding: *manifest.Acknowledges})
		}
	}
	return challenges, acks
}

func hostSucceeded(e liveHostEvent) bool {
	return e.Error == "" && !e.Expired && (e.Outcome == nativeclient.HostApplied || e.Outcome == nativeclient.HostAlreadyApplied)
}

func (g *liveRules) reportedBefore(ch liveChallenge, before uint64) bool {
	for _, e := range g.events.all() {
		if e.Run == ch.run && e.Kind == "reported" && e.Context == ch.context && e.Order < before && hostSucceeded(e) && g.reportMatches(ch, e.Gap.RecordKey) {
			return true
		}
	}
	return false
}

func (g *liveRules) newBefore(ch liveChallenge, before uint64) bool {
	for _, e := range g.events.all() {
		if e.Run == ch.run && e.Kind == "answered" && e.Context == ch.context && e.Order > g.firstStateOrder(ch) && e.Order < before && e.Error == "" && !e.Expired && e.New {
			return true
		}
	}
	return false
}

var liveMissingStates = func() [2]string {
	creation, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextCreation{Create: true})
	if err != nil {
		panic(err)
	}
	empty, created := sha256.Sum256(nil), sha256.Sum256(creation)
	return [2]string{hex.EncodeToString(empty[:]), hex.EncodeToString(created[:])}
}()

func missingChallenge(ch liveChallenge) bool {
	return ch.answer.Challenge.Reason == native.ContextChallengeUnknown && slices.Contains(liveMissingStates[:], ch.answer.Challenge.State)
}

func (g *liveRules) ownCreation(ch liveChallenge, acks []liveAcknowledgment) bool {
	if ch.answer.Challenge.State != liveMissingStates[1] {
		return false
	}
	for _, e := range g.events.all() {
		if e.Run != ch.run || e.Kind != "answered" || e.Context != ch.context || !e.New || e.Error != "" || e.Expired || e.Order >= ch.order {
			continue
		}
		if slices.ContainsFunc(acks, func(a liveAcknowledgment) bool {
			return a.run == ch.run && a.context == ch.context && a.order > e.Order && a.order < ch.order
		}) {
			return true
		}
	}
	return false
}

func (g *liveRules) checkHeld(run int, cid, key string) {
	challenges, acks := g.protocol()
	for _, ch := range challenges {
		if ch.run != run || ch.context != cid || key != "" && ch.key != key {
			continue
		}
		for _, ack := range acks {
			if ack.run == run && ack.context == cid && ack.order > ch.order && sameLiveState(ack.binding, ch.answer.Challenge) && !g.reportedBefore(ch, ack.order) && !g.newBefore(ch, ack.order) && !g.ownCreation(ch, acks) {
				g.r.t.Errorf("G1: context %s sent acknowledged registration %s before its host succeeded for %s", cid, ack.change, ch.key)
			}
		}
	}
}

func (g *liveRules) check() {
	challenges, acks := g.protocol()
	events := g.enrichedEvents()
	for _, violation := range g.checkOverlap(events, takenChallenges(wireOrder(g.tap.carried.all()), challenges)) {
		g.r.t.Error(violation)
	}
	for _, ch := range challenges {
		for _, ack := range acks {
			if ack.run != ch.run || ack.context != ch.context || ack.order <= ch.order || !sameLiveState(ack.binding, ch.answer.Challenge) {
				continue
			}
			if missingChallenge(ch) && !g.ownCreation(ch, acks) {
				asked := slices.ContainsFunc(events, func(e liveHostEvent) bool {
					return e.Run == ch.run && e.Kind == "question" && e.Context == ch.context && e.Order > g.firstStateOrder(ch) && e.Order < ack.order &&
						(e.Seen == nil && ch.answer.GenerationSeen.IsZero() || e.Seen != nil && e.Seen.Equal(ch.answer.GenerationSeen))
				})
				if !asked {
					g.r.t.Errorf("G2: context %s acknowledged missing-head challenge %s without asking first with generation_seen %v", ch.context, ch.key, ch.answer.GenerationSeen)
				}
			}
			if !g.reportedBefore(ch, ack.order) && !g.newBefore(ch, ack.order) && !g.ownCreation(ch, acks) {
				g.r.t.Errorf("G1: context %s registered before its host succeeded for challenge %s", ch.context, ch.key)
			}
			if g.reportedBefore(ch, ack.order) {
				g.recordRule("G1", "reported", ch.run, ch.context, ch.key)
			}
			if !g.reportedBefore(ch, ack.order) && !g.newBefore(ch, ack.order) && !g.ownCreation(ch, acks) {
				g.r.t.Errorf("G4: context %s acknowledged challenge %s without its report or a permitted exception", ch.context, ch.key)
			}
			if g.selfRetiredBefore(ch) && !g.reportedBefore(ch, ack.order) {
				g.r.t.Errorf("G3: returned context %s acknowledged %s without reporting its self-retirement", ch.context, ch.key)
			}
			if g.selfRetiredBefore(ch) {
				g.recordRule("G3", "self_retired", ch.run, ch.context, ch.key)
			}
			break
		}
	}
	type copyKey struct {
		run                                          int
		receiver, mailbox, stream, digest, traversal string
		seq                                          uint64
	}
	handled := map[copyKey]bool{}
	for _, e := range events {
		if e.Copy == nil || e.Copy.Replay != "" {
			continue
		}
		key := copyKey{e.Run, e.Receiver, e.Copy.MailboxSubject, e.Stream, e.Copy.PublicationDigest, e.Traversal, e.Copy.MailboxSeq}
		switch e.Kind {
		case "handle":
			if len(e.Copy.PublicationDigest) != 64 || strings.Trim(e.Copy.PublicationDigest, "0123456789abcdef") != "" {
				g.r.t.Errorf("G5: Handle copy %s:%d has invalid publication digest %q", e.Copy.MailboxSubject, e.Copy.MailboxSeq, e.Copy.PublicationDigest)
			}
			if handled[key] {
				g.r.t.Errorf("G5: Handle received %s:%d publication %s twice in run %d for receiver %s", e.Copy.MailboxSubject, e.Copy.MailboxSeq, e.Copy.PublicationDigest, e.Run, e.Receiver)
			}
		case "handled":
			if hostSucceeded(e) {
				handled[key] = true
			}
		}
	}
	for _, ch := range challenges {
		if !g.ownCreation(ch, acks) {
			continue
		}
		for _, e := range events {
			if e.Run == ch.run && e.Order > ch.order && e.Context == ch.context &&
				(e.Kind == "question" || e.Kind == "report" && e.Gap.RecordKey == ch.key) {
				g.r.t.Errorf("G4: the library's own creation record for %s got a %s", ch.context, e.Kind)
				break
			}
		}
	}
	for _, e := range events {
		if e.Kind == "report" && e.Gap.RecordKey != "" {
			known := slices.ContainsFunc(challenges, func(ch liveChallenge) bool {
				return ch.run == e.Run && ch.context == e.Context && ch.key == e.Gap.RecordKey
			})
			for _, frame := range wireOrder(g.tap.carried.all()) {
				if frame.sent || frame.run != e.Run {
					continue
				}
				header := nats.Header(headerLines(frame.header))
				if header.Get(native.HeaderGapContext) != e.Context {
					continue
				}
				key, err := native.GapLossRecordKey(header.Get(native.HeaderGapLoss))
				known = known || err == nil && key == e.Gap.RecordKey
			}
			if !known {
				g.r.t.Errorf("G4: report of context %s used record key %s from no received challenge or loss marker", e.Context, e.Gap.RecordKey)
			}
		}
		if e.Kind == "question" {
			branch := "start"
			if e.Context != g.initial[e.Run] {
				branch = "scope_successor"
			}
			g.recordRule("G2", branch, e.Run, e.Context, "")
		}
		if e.Kind == "handle" {
			branch := "session"
			if strings.HasPrefix(e.Copy.MailboxSubject, native.RoleMailboxPrefix) {
				branch = "role"
			}
			g.recordRule("G5", branch, e.Run, e.Receiver, e.Copy.PublicationDigest)
			if branch == "role" && e.RoleLiveAndPage {
				g.recordRule("G5", "role_live_and_page", e.Run, e.Receiver, e.Copy.PublicationDigest)
			}
		}
	}
	for _, ch := range challenges {
		branch := "reported"
		switch {
		case g.ownCreation(ch, acks):
			branch = "own_creation"
		case g.newBefore(ch, ^uint64(0)):
			branch = "new"
		case ch.answer.Challenge.State == liveMissingStates[1]:
			branch = "other_creation"
		}
		g.recordRule("G4", branch, ch.run, ch.context, ch.key)
	}
	for _, ch := range challenges {
		b, err := json.Marshal(struct {
			Test        string                `json:"test"`
			Kind        string                `json:"kind"`
			Run         int                   `json:"run"`
			Context     string                `json:"context"`
			Key         string                `json:"key"`
			Binding     native.ContextBinding `json:"binding"`
			SelfRetired bool                  `json:"self_retired"`
		}{g.r.t.Name(), "challenge", ch.run, ch.context, ch.key, ch.answer.Challenge, g.selfRetiredBefore(ch)})
		if err == nil {
			g.r.t.Logf("GLOBAL_PROTOCOL %s", b)
		}
	}
	for _, ack := range acks {
		b, err := json.Marshal(struct {
			Test    string                `json:"test"`
			Kind    string                `json:"kind"`
			Run     int                   `json:"run"`
			Context string                `json:"context"`
			Binding native.ContextBinding `json:"binding"`
		}{g.r.t.Name(), "acknowledgment", ack.run, ack.context, ack.binding})
		if err == nil {
			g.r.t.Logf("GLOBAL_PROTOCOL %s", b)
		}
	}
	for _, e := range events {
		b, err := json.Marshal(struct {
			Test  string        `json:"test"`
			Event liveHostEvent `json:"event"`
		}{g.r.t.Name(), e})
		if err != nil {
			g.r.t.Errorf("record the host event: %v", err)
			continue
		}
		g.r.t.Logf("GLOBAL_TRACE %s", b)
	}
}

func (r *liveRig) connectionsClosed() {
	r.t.Helper()
	if len(r.conns.all()) == 0 {
		r.t.Error("EndSession has no recorded NATS connections to check")
	}
	for i, conn := range r.conns.all() {
		if !conn.IsClosed() {
			r.t.Errorf("EndSession left NATS connection %d open", i+1)
		}
	}
}

func sameLiveState(a, b native.ContextBinding) bool {
	a.At, b.At = time.Time{}, time.Time{}
	return reflect.DeepEqual(a, b)
}

func (g *liveRules) reportMatches(ch liveChallenge, key string) bool {
	challenges, _ := g.protocol()
	return slices.ContainsFunc(challenges, func(other liveChallenge) bool {
		return other.run == ch.run && other.key == key && sameLiveState(ch.answer.Challenge, other.answer.Challenge)
	})
}

func (g *liveRules) selfRetiredBefore(ch liveChallenge) bool {
	for _, e := range wireOrder(g.tap.carried.all()) {
		if !e.sent || e.order >= ch.order || !strings.HasSuffix(e.subject, "."+ch.context) || !strings.Contains(e.subject, ".retire.") {
			continue
		}
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRetireRequest](e.body)
		if err != nil {
			continue
		}
		for _, answer := range wireOrder(g.tap.carried.all()) {
			if answer.sent || answer.subject != e.reply || answer.order >= ch.order {
				continue
			}
			if commit, err := native.DecodeContextCommitAnswer(answer.body); err == nil && commit.Change == req.Change {
				return true
			}
		}
	}
	return false
}

type liveHandleScopeKey struct{}

type liveHandleScope struct {
	run  *liveRuleRun
	call uint64
}

func withLiveUnfollowRecovery(ctx context.Context, call func() error) error {
	scope, _ := ctx.Value(liveHandleScopeKey{}).(*liveHandleScope)
	if scope == nil {
		return call()
	}
	scope.run.event(liveHostEvent{Kind: "unfollowing", Call: scope.call})
	defer scope.run.event(liveHostEvent{Kind: "unfollowed", Call: scope.call})
	return call()
}

func (g *liveRules) recordRule(rule, branch string, run int, cid, key string) {
	b, err := json.Marshal(struct {
		Test    string `json:"test"`
		Rule    string `json:"rule"`
		Branch  string `json:"branch"`
		Run     int    `json:"run"`
		Context string `json:"context,omitempty"`
		Key     string `json:"key,omitempty"`
	}{g.r.t.Name(), rule, branch, run, cid, key})
	if err != nil {
		g.r.t.Errorf("record %s event: %v", rule, err)
		return
	}
	g.r.t.Logf("GLOBAL_RULE %s", b)
}

func (g *liveRules) enrichedEvents() []liveHostEvent {
	events := g.events.all()
	slices.SortFunc(events, func(a, b liveHostEvent) int {
		if a.Order < b.Order {
			return -1
		}
		if a.Order > b.Order {
			return 1
		}
		return 0
	})
	wire := wireOrder(g.tap.carried.all())
	g.resolveHandles(events, wire)
	connections := map[int64]*liveRuleRun{}
	both := map[liveFrameIdentity]liveFrameSource{}
	for _, run := range g.runs {
		run.wireMu.Lock()
		for conn := range run.wireContexts {
			connections[conn] = run
		}
		for key, source := range run.wireFrames {
			both[key] = source
		}
		run.wireMu.Unlock()
	}
	// A traversal is one read of the view: it ends where the context's view starts again, with a
	// registered position at read_seq 0, which can keep the pair. That record sent again ends none.
	traversals := map[string]string{}
	starts := map[string]int{}
	written := map[string]native.NativePosition{}
	roles := map[string]string{}
	calls := map[uint64]string{}
	at := 0
	for i := range events {
		e := &events[i]
		if e.RoleHold != nil {
			for project := range e.RoleHold.Claim.Projects {
				if mailbox, err := native.RoleMailboxSubject(project, e.RoleHold.Role); err == nil {
					roles[fmt.Sprintf("%d/%s/%s", e.Run, e.Context, mailbox)] = fmt.Sprintf("%d/%d", e.RoleHold.Claim.HolderGeneration, e.RoleHold.Claim.HolderEpoch)
				}
			}
		}
		for at < len(wire) && wire[at].order < e.Order {
			msg := wire[at]
			at++
			if !msg.sent || !strings.HasPrefix(msg.subject, "$KV."+native.PositionsBucket+".") {
				continue
			}
			if p, err := native.DecodeNativePosition(msg.body); err == nil {
				if run := connections[msg.conn]; run != nil {
					view := fmt.Sprintf("%d/%s", msg.run, run.wireContexts[msg.conn])
					if p.Outcome == native.OutcomeRegistered && p.ReadSeq == 0 && p != written[view] {
						starts[view]++
					}
					written[view] = p
					traversals[view] = fmt.Sprintf("%s/%d/%d", p.RegistrationStream, p.RegistrationSeq, starts[view])
				}
			}
		}
		if e.Copy == nil {
			continue
		}
		if e.Kind == "handled" {
			e.Traversal = calls[e.Call]
		} else {
			e.Traversal = traversals[fmt.Sprintf("%d/%s", e.Run, e.Receiver)]
			if strings.HasPrefix(e.Copy.MailboxSubject, native.RoleMailboxPrefix) {
				e.Traversal = roles[fmt.Sprintf("%d/%s/%s", e.Run, e.Receiver, e.Copy.MailboxSubject)]
			}
			calls[e.Order] = e.Traversal
		}
		key := liveFrameIdentity{e.Connection, e.Receiver, e.Copy.MailboxSubject, e.Stream, e.Copy.PublicationDigest, e.Copy.MailboxSeq}
		source := both[key]
		e.RoleLiveAndPage = source.live && source.page
	}
	return events
}

func (g *liveRules) firstStateOrder(ch liveChallenge) uint64 {
	first := ch.order
	challenges, _ := g.protocol()
	for _, other := range challenges {
		if other.run == ch.run && other.context == ch.context && sameLiveState(other.answer.Challenge, ch.answer.Challenge) && other.order < first {
			first = other.order
		}
	}
	return first
}

func (r *liveRig) holdRole(s *nativeclient.Session, cid, role string, raw []byte) error {
	claim, err := listenerwire.DecodeRoleClaimAnswer(raw)
	if err != nil {
		return err
	}
	r.rules.mu.Lock()
	for _, run := range r.rules.runs {
		if run.s == s {
			held := nativeclient.HeldRole{Role: role, Claim: claim}
			run.event(liveHostEvent{Kind: "role_hold", Context: cid, RoleHold: &held})
			break
		}
	}
	r.rules.mu.Unlock()
	return s.HoldRole(testwait.Context(r.t), cid, role, raw)
}

type wireDirection struct {
	conn int64
	sent bool
}

type liveFrameIdentity struct {
	conn                              int64
	receiver, mailbox, stream, digest string
	seq                               uint64
}

type liveCopyKey struct {
	mailbox, digest string
	seq             uint64
}

type liveFrameSource struct {
	order      uint64
	live, page bool
	accepted   bool
	gapKey     string
}

func liveReceiver(subject, session string) string {
	for _, prefix := range []string{native.SessionLivePrefix, native.SessionInboxPrefix} {
		if rest, ok := strings.CutPrefix(subject, prefix+session+"."); ok {
			cid, _, _ := strings.Cut(rest, ".")
			if len(cid) == 64 {
				return cid
			}
		}
	}
	return ""
}

func (r *liveRuleRun) indexWire(conn int64, sent bool, order uint64, data []byte) {
	way := wireDirection{conn, sent}
	buffer := append(r.wireBuffers[way], data...)
	for {
		op, ok := wholeOperation(buffer)
		if !ok {
			break
		}
		if sent && len(op.fields) > 1 && op.fields[0] == "SUB" {
			if cid := liveReceiver(op.fields[1], r.session); cid != "" {
				r.wireContexts[conn] = cid
			}
		}
		if op.message {
			for _, msg := range readMessages(buffer[:op.size]) {
				if cid := liveReceiver(msg.subject, r.session); cid != "" {
					r.wireContexts[conn] = cid
				}
				if sent {
					continue
				}
				if tail, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](msg.body); err == nil && tail.Result != nil {
					cid := r.wireContexts[conn]
					r.wireStreams[cid] = append(r.wireStreams[cid], tail.Result.MailboxStreamID)
				}
				h := nats.Header(headerLines(msg.header))
				seq, ok := native.ParseSequence(h.Get(native.HeaderNatsSequence))
				if !ok || h.Get(native.HeaderNatsSubject) == "" {
					continue
				}
				key := liveFrameIdentity{conn, r.wireContexts[conn], h.Get(native.HeaderNatsSubject), h.Get(native.HeaderMailboxStreamID), h.Get(native.HeaderPublicationDigest), seq}
				source := r.wireFrames[key]
				if _, err := native.DecodeFrame(headerLines(msg.header), msg.body); err == nil && !source.accepted {
					source.accepted = true
					copyKey := liveCopyKey{key.mailbox, key.digest, key.seq}
					r.wireCopies[copyKey] = append(r.wireCopies[copyKey], key)
					if key.digest != "" {
						copyKey.digest = ""
						r.wireCopies[copyKey] = append(r.wireCopies[copyKey], key)
					}
				}
				source.order = order
				source.live = source.live || h.Get(native.HeaderFrame) == native.FrameKindRole
				source.page = source.page || h.Get(native.HeaderFrame) == native.FrameKindCatchup
				if loss := h.Get(native.HeaderGapLoss); loss != "" {
					source.gapKey, _ = native.GapLossRecordKey(loss)
				}
				r.wireFrames[key] = source
			}
		}
		buffer = buffer[op.size:]
	}
	r.wireBuffers[way] = buffer
}

func (r *liveRuleRun) copySource(c nativeclient.Copy) (liveHostEvent, []liveFrameIdentity) {
	r.wireMu.Lock()
	defer r.wireMu.Unlock()
	candidates := slices.Clone(r.wireCopies[liveCopyKey{c.MailboxSubject, c.PublicationDigest, c.MailboxSeq}])
	if len(candidates) == 0 || slices.ContainsFunc(candidates, func(k liveFrameIdentity) bool { return k.receiver == "" }) {
		r.rules.r.t.Errorf("host attribution: copy %s:%d digest %q has candidates %+v", c.MailboxSubject, c.MailboxSeq, c.PublicationDigest, candidates)
		return liveHostEvent{}, nil
	}
	if len(candidates) > 1 {
		return liveHostEvent{}, candidates
	}
	return liveHostEvent{Receiver: candidates[0].receiver, Stream: candidates[0].stream, Connection: candidates[0].conn}, nil
}

// resolveHandles settles each Handle call that more than one received frame could have fed by
// the library's own later evidence of handling: the receipt of a role copy, the position write
// of a session copy. Several contexts can receive one physical copy during a scope change, and
// a restore can bring one sequence and digest under two stream identities.
func (g *liveRules) resolveHandles(events []liveHostEvent, wire []wireEvent) {
	type callKey struct {
		run  int
		call uint64
	}
	returned := map[callKey]uint64{}
	copies := map[callKey]nativeclient.Copy{}
	for _, e := range events {
		switch e.Kind {
		case "handle":
			copies[callKey{e.Run, e.Order}] = *e.Copy
		case "handled":
			returned[callKey{e.Run, e.Call}] = e.Order
		}
	}
	resolved := map[callKey]liveHostEvent{}
	for _, run := range g.runs {
		run.mu.Lock()
		ambiguous := map[uint64][]liveFrameIdentity{}
		for call, candidates := range run.ambiguous {
			ambiguous[call] = candidates
		}
		run.mu.Unlock()
		for call, candidates := range ambiguous {
			key := callKey{run.id, call}
			c := copies[key]
			after, ok := returned[key]
			var source liveHostEvent
			writes := "the call never returned"
			if ok {
				source, writes, ok = run.resolveCopy(c, candidates, after, wire)
			}
			if !ok {
				g.r.t.Errorf("host attribution: copy %s:%d digest %q has candidates %+v and no later receipt or position write that names exactly one of them; first position writes after the call: %s", c.MailboxSubject, c.MailboxSeq, c.PublicationDigest, candidates, writes)
				continue
			}
			resolved[key] = source
		}
	}
	for i := range events {
		e := &events[i]
		call := e.Order
		switch e.Kind {
		case "handle":
		case "handled":
			call = e.Call
		default:
			continue
		}
		if s, ok := resolved[callKey{e.Run, call}]; ok {
			e.Receiver, e.Stream, e.Connection = s.Receiver, s.Stream, s.Connection
		}
	}
}

// resolveCopy finds the library's own evidence of which candidate it handled. A session context
// moves mailbox_seq only for a copy on its own mailbox subject and read_seq, its merged-view
// cursor, for every handled copy (machine_handling.go, position.go), so a copy of another
// context's mailbox is named by read_seq.
func (r *liveRuleRun) resolveCopy(c nativeclient.Copy, candidates []liveFrameIdentity, after uint64, wire []wireEvent) (liveHostEvent, string, bool) {
	role := strings.HasPrefix(c.MailboxSubject, native.RoleMailboxPrefix)
	keys := map[string]string{}
	for _, k := range candidates {
		if subject, err := native.NativePositionKeySubject(r.session, k.receiver); err == nil {
			keys[subject] = k.receiver
		}
	}
	first := map[string]string{}
	for _, msg := range wire {
		if !msg.sent || msg.run != r.id || msg.order <= after {
			continue
		}
		var match []liveFrameIdentity
		if role {
			req, err := native.DecodeRoleReceiptRequest(msg.body)
			if err != nil || req.ReceiptSeq != c.MailboxSeq {
				continue
			}
			if mailbox, err := req.MailboxSubject(); err != nil || mailbox != c.MailboxSubject {
				continue
			}
			for _, k := range candidates {
				if k.conn == msg.conn {
					match = append(match, k)
				}
			}
			if len(match) == 0 {
				return liveHostEvent{}, fmt.Sprintf("receipt %d on connection %d", req.ReceiptSeq, msg.conn), false
			}
		} else {
			cid, ok := keys[msg.subject]
			if !ok {
				continue
			}
			p, err := native.DecodeNativePosition(msg.body)
			if err != nil {
				continue
			}
			if _, seen := first[cid]; !seen {
				first[cid] = fmt.Sprintf("{key %s mailbox_subject %s mailbox_seq %d read_seq %d stream %s}", msg.subject, p.MailboxSubject, p.MailboxSeq, p.ReadSeq, p.MailboxStreamID)
			}
			own := p.MailboxSubject == c.MailboxSubject && p.MailboxSeq == c.MailboxSeq
			merged := p.MailboxSubject != c.MailboxSubject && p.ReadSeq == c.MailboxSeq
			if !own && !merged {
				continue
			}
			for _, k := range candidates {
				if k.receiver == cid && k.stream == p.MailboxStreamID {
					match = append(match, k)
				}
			}
			if len(match) == 0 {
				continue
			}
		}
		chosen := match[0]
		for _, k := range match[1:] {
			if k.receiver != chosen.receiver || k.stream != chosen.stream {
				return liveHostEvent{}, fmt.Sprintf("%+v", match), false
			}
			if k.conn != chosen.conn {
				chosen.conn = 0
			}
		}
		return liveHostEvent{Receiver: chosen.receiver, Stream: chosen.stream, Connection: chosen.conn}, "", true
	}
	if role {
		return liveHostEvent{}, "no receipt of that sequence", false
	}
	var writes []string
	for _, k := range candidates {
		write, ok := first[k.receiver]
		if !ok {
			write = "none"
		}
		writes = append(writes, k.receiver+": "+write)
	}
	return liveHostEvent{}, strings.Join(writes, "; "), false
}

func takenChallenges(wire []wireEvent, challenges []liveChallenge) []liveChallenge {
	type contextKey struct {
		run     int
		context string
	}
	type sentTail struct {
		reply, id string
		results   int
	}
	type contextWire struct {
		tail      *sentTail
		register  string
		results   int
		challenge *native.ContextBinding
	}
	type answerKey struct {
		run     int
		subject string
		order   uint64
	}
	contexts := map[contextKey]*contextWire{}
	taken := map[answerKey]bool{}
	for _, e := range wire {
		parts := strings.Split(e.subject, ".")
		if len(parts) < 2 {
			continue
		}
		if e.sent {
			key := contextKey{e.run, parts[len(parts)-1]}
			c := contexts[key]
			if c == nil {
				c = &contextWire{}
				contexts[key] = c
			}
			switch {
			case strings.Contains(e.subject, ".tail."):
				req, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailRequest](e.body)
				if err == nil {
					c.tail = &sentTail{reply: e.reply, id: req.RequestID, results: c.results}
				}
			case strings.Contains(e.subject, ".register."):
				c.register = e.reply
			}
			continue
		}
		c := contexts[contextKey{e.run, parts[len(parts)-2]}]
		var binding native.ContextBinding
		switch {
		case c == nil:
			continue
		case c.tail != nil && e.subject == c.tail.reply:
			sent := c.tail
			c.tail = nil
			answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](e.body)
			if err != nil || answer.RequestID != sent.id || answer.Challenge == nil || sent.results != c.results {
				continue
			}
			binding = answer.Challenge.Challenge
		case c.register != "" && e.subject == c.register:
			c.register = ""
			if _, err := native.DecodeContextRefusal(e.body); err == nil {
				continue
			}
			challenge, err := native.DecodeContextChallenge(e.body)
			if err != nil {
				if _, err := native.DecodeContextPartAnswer(e.body); err != nil {
					if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](e.body); err == nil {
						c.results++
						c.challenge = nil
					}
				}
				continue
			}
			binding = challenge.Challenge
		default:
			continue
		}
		if _, err := native.GapChallengeRecordKey(binding); err != nil {
			continue
		}
		taken[answerKey{e.run, e.subject, e.order}] = true
		if c.challenge == nil || !sameBindingState(*c.challenge, binding) {
			c.register = ""
		}
		c.challenge = &binding
	}
	return slices.DeleteFunc(slices.Clone(challenges), func(ch liveChallenge) bool {
		return !taken[answerKey{ch.run, ch.subject, ch.order}]
	})
}

// checkOverlap names each break of the Host contract of one Handle or ReportGap at a time for each
// receiving context and each role mailbox, except a ReportGap inside the UnfollowInEachContext a
// Handle makes, which the library serves while that Handle waits: the report of that Handle's
// context, keyed by a challenge of the context that the wire carried before the report began.
func (g *liveRules) checkOverlap(events []liveHostEvent, challenges []liveChallenge) []string {
	type callKey struct {
		run  int
		call uint64
	}
	type interval struct {
		kind, key  string
		run        int
		start, end uint64
		gap        *nativeclient.Gap
	}
	recovery := func(run int, receiver string, start uint64, gap *nativeclient.Gap) bool {
		if gap.Context != receiver || gap.RecordKey == "" {
			return false
		}
		var taken []liveChallenge
		for _, ch := range challenges {
			if ch.run == run && ch.context == receiver && ch.order < start {
				taken = append(taken, ch)
			}
		}
		slices.SortFunc(taken, func(a, b liveChallenge) int { return cmp.Compare(a.order, b.order) })
		var outstanding *liveChallenge
		for i := range taken {
			if outstanding == nil || !sameBindingState(outstanding.answer.Challenge, taken[i].answer.Challenge) {
				outstanding = &taken[i]
			}
		}
		if outstanding == nil || outstanding.key != gap.RecordKey {
			return false
		}
		return !slices.ContainsFunc(events, func(e liveHostEvent) bool {
			if e.Run != run || e.Context != receiver || e.Order <= outstanding.order || e.Order >= start {
				return false
			}
			reported := e.Kind == "reported" && e.Gap != nil && e.Gap.RecordKey == outstanding.key && hostSucceeded(e)
			return reported || e.Kind == "answered" && e.New && e.Error == "" && !e.Expired
		})
	}
	ends := map[callKey]uint64{}
	for _, e := range events {
		if e.Kind == "handled" || e.Kind == "reported" {
			ends[callKey{e.Run, e.Call}] = e.Order
		}
	}
	end := func(run int, call uint64) uint64 {
		if order, ok := ends[callKey{run, call}]; ok {
			return order
		}
		return ^uint64(0)
	}
	var calls []interval
	unfollowing := map[callKey][]interval{}
	open := map[callKey]uint64{}
	for _, e := range events {
		switch e.Kind {
		case "handle":
			if e.Receiver != "" || strings.HasPrefix(e.Copy.MailboxSubject, native.RoleMailboxPrefix) {
				calls = append(calls, interval{"Handle", liveHostScope(e.Receiver, e.Copy.MailboxSubject), e.Run, e.Order, end(e.Run, e.Order), nil})
			}
		case "report":
			if e.Receiver != "" || strings.HasPrefix(e.Gap.MailboxSubject, native.RoleMailboxPrefix) {
				calls = append(calls, interval{"ReportGap", liveHostScope(e.Receiver, e.Gap.MailboxSubject), e.Run, e.Order, end(e.Run, e.Order), e.Gap})
			}
		case "unfollowing":
			open[callKey{e.Run, e.Call}] = e.Order
		case "unfollowed":
			k := callKey{e.Run, e.Call}
			unfollowing[k] = append(unfollowing[k], interval{start: open[k], end: e.Order})
			delete(open, k)
		}
	}
	for k, start := range open {
		unfollowing[k] = append(unfollowing[k], interval{start: start, end: ^uint64(0)})
	}
	var violations []string
	for i, a := range calls {
		for _, b := range calls[i+1:] {
			if a.run != b.run || a.key != b.key || b.start >= a.end {
				continue
			}
			inside := a.kind == "Handle" && b.kind == "ReportGap" && recovery(b.run, a.key, b.start, b.gap) && slices.ContainsFunc(unfollowing[callKey{a.run, a.start}], func(u interval) bool {
				return u.start < b.start && b.end < u.end
			})
			if !inside {
				violations = append(violations, fmt.Sprintf("host overlap: %s at %d and %s at %d of %s overlap", a.kind, a.start, b.kind, b.start, a.key))
			}
		}
	}
	return violations
}

// The live overlap check takes, inside a Handle's UnfollowInEachContext, only the report of that
// Handle's context keyed by a challenge the wire carried to it first: not a report under another
// key, and not one outside the unfollow. Catches: a check that takes any report in the window.
func TestTheLiveOverlapCheckTakesOnlyTheRecoverysChallengeReport(t *testing.T) {
	t.Parallel()
	ctx := contextID(t, "scope-o")
	mailbox := mailboxOf(t, ctx)
	challenges := []liveChallenge{{wireEvent: wireEvent{run: 1, order: 3}, context: ctx, key: "challenge-key"}}
	for _, tc := range []struct {
		name       string
		key        string
		unfollowed uint64
		violation  bool
	}{
		{name: "the recovery's report", key: "challenge-key", unfollowed: 6},
		{name: "a report under another key", key: "other-key", unfollowed: 6, violation: true},
		{name: "a report after the unfollow", key: "challenge-key", unfollowed: 3, violation: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			events := []liveHostEvent{
				{Kind: "handle", Run: 1, Order: 1, Receiver: ctx, Copy: &nativeclient.Copy{MailboxSubject: mailbox}},
				{Kind: "unfollowing", Run: 1, Order: 2, Call: 1},
				{Kind: "unfollowed", Run: 1, Order: tc.unfollowed, Call: 1},
				{Kind: "report", Run: 1, Order: 4, Receiver: ctx, Gap: &nativeclient.Gap{Kind: nativeclient.GapContextUnknown, Context: ctx, RecordKey: tc.key}},
				{Kind: "reported", Run: 1, Order: 5, Call: 4},
				{Kind: "handled", Run: 1, Order: 7, Call: 1},
			}
			if got := (&liveRules{}).checkOverlap(events, challenges); (len(got) > 0) != tc.violation {
				t.Fatalf("the check named %q, want a violation %t", got, tc.violation)
			}
		})
	}
}

// Within one Handle's UnfollowInEachContext, the live overlap check takes a report under the key
// of the recovery outstanding only: a later challenge of another state supersedes the first
// recovery, and the host's success for the first report completes it. Catches: a check that takes
// a key of any earlier recovery, so a report under the first recovery's key during the second
// passes.
func TestTheLiveOverlapCheckTakesOnlyTheOutstandingRecoverysReport(t *testing.T) {
	t.Parallel()
	ctx := contextID(t, "scope-o")
	mailbox := mailboxOf(t, ctx)
	first := liveChallenge{wireEvent: wireEvent{run: 1, order: 3}, context: ctx, key: "first-key", answer: native.ContextChallenge{Challenge: native.ContextBinding{Context: ctx, Revision: 1}}}
	second := liveChallenge{wireEvent: wireEvent{run: 1, order: 8}, context: ctx, key: "second-key", answer: native.ContextChallenge{Challenge: native.ContextBinding{Context: ctx, Revision: 9}}}
	for _, tc := range []struct {
		name       string
		challenges []liveChallenge
		answered   nativeclient.HostOutcome
		key        string
		violation  bool
	}{
		{name: "the second recovery's report", challenges: []liveChallenge{first, second}, answered: nativeclient.HostApplied, key: "second-key"},
		{name: "the first recovery's key during the second", challenges: []liveChallenge{first, second}, answered: nativeclient.HostApplied, key: "first-key", violation: true},
		{name: "the first key once its report succeeded", challenges: []liveChallenge{first}, answered: nativeclient.HostApplied, key: "first-key", violation: true},
		{name: "the first key again after its report waited", challenges: []liveChallenge{first}, answered: nativeclient.HostWait, key: "first-key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			events := []liveHostEvent{
				{Kind: "handle", Run: 1, Order: 1, Receiver: ctx, Copy: &nativeclient.Copy{MailboxSubject: mailbox}},
				{Kind: "unfollowing", Run: 1, Order: 2, Call: 1},
				{Kind: "report", Run: 1, Order: 4, Receiver: ctx, Gap: &nativeclient.Gap{Kind: nativeclient.GapContextUnknown, Context: ctx, RecordKey: "first-key"}},
				{Kind: "reported", Run: 1, Order: 5, Call: 4, Context: ctx, Gap: &nativeclient.Gap{Kind: nativeclient.GapContextUnknown, Context: ctx, RecordKey: "first-key"}, Outcome: tc.answered},
				{Kind: "report", Run: 1, Order: 9, Receiver: ctx, Gap: &nativeclient.Gap{Kind: nativeclient.GapContextUnknown, Context: ctx, RecordKey: tc.key}},
				{Kind: "reported", Run: 1, Order: 10, Call: 9, Context: ctx, Gap: &nativeclient.Gap{Kind: nativeclient.GapContextUnknown, Context: ctx, RecordKey: tc.key}, Outcome: nativeclient.HostApplied},
				{Kind: "unfollowed", Run: 1, Order: 11, Call: 1},
				{Kind: "handled", Run: 1, Order: 12, Call: 1},
			}
			if got := (&liveRules{}).checkOverlap(events, tc.challenges); (len(got) > 0) != tc.violation {
				t.Fatalf("the check named %q, want a violation %t", got, tc.violation)
			}
		})
	}
}

// The live overlap check takes, inside a Handle's UnfollowInEachContext, a report under the key of
// a challenge the session took only: not one that answers a tail check sent before a registration
// result the session took, nor one that answers a registration attempt a later attempt superseded.
// Catches: a check that takes every challenge the wire carried, so a report under the key of a
// challenge the session refused passes beside the Handle.
func TestTheLiveOverlapCheckTakesOnlyTheChallengesTheSessionTook(t *testing.T) {
	t.Parallel()
	ctx := contextID(t, "scope-o")
	mailbox := mailboxOf(t, ctx)
	prefix, err := native.SessionReplyPrefix(liveSession, ctx)
	if err != nil {
		t.Fatal(err)
	}
	binding := bindingOf(t, ctx, native.ContextChallengeUnknown, lostState, t0)
	key, request, change := recordKeyOf(t, binding), fmt.Sprintf("%032x", 1), drawnChange(1)
	encode := func(raw []byte, err error) []byte {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	sent := func(order uint64, verb listenerwire.CatchupVerb, token string, body []byte) wireEvent {
		return wireEvent{sent: true, wireMessage: wireMessage{subject: serviceSubject(t, verb, ctx), reply: prefix + "." + token, body: body}, run: 1, order: order}
	}
	received := func(order uint64, token string, body []byte) wireEvent {
		return wireEvent{wireMessage: wireMessage{subject: prefix + "." + token, body: body}, run: 1, order: order}
	}
	tail := encode(listenerwire.EncodeCatchup(listenerwire.CatchupTailRequest{RequestID: request}))
	tailChallenge := encode(listenerwire.EncodeCatchup(listenerwire.CatchupTailAnswer{RequestID: request, Challenge: &listenerwire.CatchupTailChallenge{ContextChallenge: native.ContextChallenge{Change: request, Challenge: binding}}}))
	registerChallenge := encode(native.EncodeContextChallenge(native.ContextChallenge{Change: change, Challenge: binding}))
	result := encode(listenerwire.EncodeCatchup(listenerwire.CatchupRegisterResult{Commit: native.ContextCommitAnswer{Change: change, Seq: 9, RegistrationSeq: 9, RegistrationStream: registrationStream, Watermark: native.ContextWatermark{Seq: 3, At: t0}}, MailboxStreamID: streamA, AccountedSeq: 3, AccountedAt: t0}))
	for _, tc := range []struct {
		name      string
		wire      []wireEvent
		violation bool
	}{
		{name: "a tail check's challenge", wire: []wireEvent{sent(1, listenerwire.CatchupVerbTail, "t1", tail), received(2, "t1", tailChallenge)}},
		{name: "a tail check sent before a registration result", wire: []wireEvent{
			sent(1, listenerwire.CatchupVerbTail, "t1", tail), sent(2, listenerwire.CatchupVerbRegister, "r1", nil), received(3, "r1", result), received(4, "t1", tailChallenge),
		}, violation: true},
		{name: "a registration attempt's challenge", wire: []wireEvent{sent(1, listenerwire.CatchupVerbRegister, "r1", nil), received(2, "r1", registerChallenge)}},
		{name: "a superseded registration attempt", wire: []wireEvent{
			sent(1, listenerwire.CatchupVerbRegister, "r1", nil), sent(2, listenerwire.CatchupVerbRegister, "r2", nil), received(3, "r1", registerChallenge),
		}, violation: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			answer := tc.wire[len(tc.wire)-1]
			challenges := []liveChallenge{{wireEvent: answer, context: ctx, key: key, answer: native.ContextChallenge{Challenge: binding}}}
			events := []liveHostEvent{
				{Kind: "handle", Run: 1, Order: 10, Receiver: ctx, Copy: &nativeclient.Copy{MailboxSubject: mailbox}},
				{Kind: "unfollowing", Run: 1, Order: 11, Call: 10},
				{Kind: "report", Run: 1, Order: 12, Receiver: ctx, Gap: &nativeclient.Gap{Kind: nativeclient.GapContextUnknown, Context: ctx, RecordKey: key}},
				{Kind: "reported", Run: 1, Order: 13, Call: 12},
				{Kind: "unfollowed", Run: 1, Order: 14, Call: 10},
				{Kind: "handled", Run: 1, Order: 15, Call: 10},
			}
			if got := (&liveRules{}).checkOverlap(events, takenChallenges(tc.wire, challenges)); (len(got) > 0) != tc.violation {
				t.Fatalf("the check named %q, want a violation %t", got, tc.violation)
			}
		})
	}
}

func (r *liveRuleRun) gapSource(gap nativeclient.Gap) liveHostEvent {
	r.wireMu.Lock()
	defer r.wireMu.Unlock()
	contexts := map[string]bool{}
	var candidates []liveFrameIdentity
	for key, source := range r.wireFrames {
		if !source.accepted {
			continue
		}
		matches := gap.RecordKey != "" && source.gapKey == gap.RecordKey
		if gap.RecordKey == "" {
			matches = (gap.MailboxSubject == "" || gap.MailboxSubject == key.mailbox) &&
				(gap.MailboxStreamID == "" || gap.MailboxStreamID == key.stream) &&
				(gap.MailboxSeq == 0 || gap.MailboxSeq == key.seq) &&
				(gap.FirstSeq == 0 || gap.FirstSeq == key.seq)
		}
		if matches {
			contexts[key.receiver] = true
			candidates = append(candidates, key)
		}
	}
	if len(contexts) == 1 {
		for cid := range contexts {
			return liveHostEvent{Receiver: cid, Stream: gap.MailboxStreamID}
		}
	}
	if len(contexts) > 1 {
		if cid := r.repeatedGapReceiver(gap, candidates); cid != "" {
			return liveHostEvent{Receiver: cid, Stream: gap.MailboxStreamID}
		}
		r.rules.r.t.Errorf("host attribution: gap %s of %s has candidates %+v", gap.Kind, gap.MailboxSubject, candidates)
		return liveHostEvent{}
	}
	if gap.Context != "" {
		return liveHostEvent{Receiver: gap.Context}
	}
	contexts = map[string]bool{}
	for _, cid := range r.wireContexts {
		contexts[cid] = true
	}
	if len(contexts) > 1 && gap.Kind == native.GapKindStreamReplaced {
		for cid := range contexts {
			streams := r.wireStreams[cid]
			at := slices.Index(streams, gap.MailboxStreamID)
			if at < 1 {
				delete(contexts, cid)
			}
		}
	}
	if len(contexts) == 1 {
		for cid := range contexts {
			return liveHostEvent{Receiver: cid}
		}
	}
	r.rules.r.t.Errorf("host attribution: gap %s of %s has no receiving context", gap.Kind, gap.MailboxSubject)
	return liveHostEvent{}
}

func (r *liveRuleRun) repeatedGapReceiver(gap nativeclient.Gap, candidates []liveFrameIdentity) string {
	var answered uint64
	receiver := ""
	for _, e := range r.rules.events.all() {
		if e.Run != r.id || e.Kind != "reported" || e.Order < answered {
			continue
		}
		if g := e.Gap; g.Kind == gap.Kind && g.RecordKey == gap.RecordKey && g.MailboxStreamID == gap.MailboxStreamID && g.MailboxSubject == gap.MailboxSubject && g.MailboxSeq == gap.MailboxSeq && g.FirstSeq == gap.FirstSeq {
			answered, receiver = e.Order, e.Receiver
		}
	}
	if receiver == "" {
		return ""
	}
	later := map[string]bool{}
	for _, key := range candidates {
		if r.wireFrames[key].order > answered {
			later[key.receiver] = true
		}
	}
	if len(later) > 1 {
		return ""
	}
	for cid := range later {
		return cid
	}
	return receiver
}

func TestTheLiveGapAttributionFollowsAChangeOfScope(t *testing.T) {
	t.Parallel()
	const oldContext, newContext = "old", "new"
	frame := func(conn int64, receiver string) liveFrameIdentity {
		return liveFrameIdentity{conn: conn, receiver: receiver, mailbox: "mailbox", stream: "stream-a", digest: "digest", seq: 7}
	}
	retention := nativeclient.Gap{Kind: native.GapKindRetention, MailboxStreamID: "stream-a", FirstSeq: 7}
	replaced := nativeclient.Gap{Kind: native.GapKindStreamReplaced, MailboxStreamID: "stream-b"}
	reported := func(order uint64) []liveHostEvent {
		return []liveHostEvent{{Kind: "reported", Run: 1, Order: order, Receiver: oldContext, Gap: &retention}}
	}
	for _, tc := range []struct {
		name    string
		gap     nativeclient.Gap
		frames  map[liveFrameIdentity]liveFrameSource
		streams map[string][]string
		events  []liveHostEvent
		want    string
	}{
		{name: "a report of the new context, whose frame came after the old one's answer", gap: retention,
			frames: map[liveFrameIdentity]liveFrameSource{frame(1, oldContext): {order: 1, accepted: true}, frame(2, newContext): {order: 9, accepted: true}}, events: reported(5), want: newContext},
		{name: "a report again with no later frame", gap: retention,
			frames: map[liveFrameIdentity]liveFrameSource{frame(1, oldContext): {order: 1, accepted: true}, frame(2, newContext): {order: 2, accepted: true}}, events: reported(5), want: oldContext},
		{name: "a replaced stream, which only the old context knew before", gap: replaced,
			streams: map[string][]string{oldContext: {"stream-a", "stream-b"}, newContext: {"stream-b"}}, want: oldContext},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rules := &liveRules{r: &liveRig{t: t}, events: &recorded[liveHostEvent]{}}
			for _, e := range tc.events {
				rules.events.add(e)
			}
			run := &liveRuleRun{rules: rules, id: 1, wireContexts: map[int64]string{1: oldContext, 2: newContext}, wireFrames: tc.frames, wireStreams: tc.streams}
			if got := run.gapSource(tc.gap).Receiver; got != tc.want {
				t.Fatalf("the report is of context %q, want %q", got, tc.want)
			}
		})
	}
}

func liveHostScope(receiver, mailbox string) string {
	if strings.HasPrefix(mailbox, native.RoleMailboxPrefix) {
		return mailbox
	}
	return receiver
}
