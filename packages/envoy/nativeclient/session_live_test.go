//go:build natslive

package nativeclient_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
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
// (testnats.StartCatchupCluster), whose session user also holds a native session's grant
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
	// registration is the sequence of the context's registration record position stored.
	registration uint64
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
	cluster := testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{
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
	return &liveRig{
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

// position stores what a context registered at the session's start has: its registration record
// in force on its context subject (recordRegistration), and its position at mailbox_seq 0 under
// that registration and the mailbox stream's identity now, with a watermark of now. It returns the
// position key's revision.
func (r *liveRig) position() uint64 {
	r.t.Helper()
	r.registration = r.recordRegistration(r.ctx, liveToken)
	return r.positionAt()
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

// positionAt writes the context's position under r.registration, whose pair is that sequence
// under the current ENVOY_NOTIFICATIONS identity's registration_stream, and returns its revision.
// The host's record holds the context's begun registration from then on.
func (r *liveRig) positionAt() uint64 {
	r.t.Helper()
	revision := r.writer.Position(liveSession, r.ctx, native.NativePosition{
		MailboxStreamID:    r.writer.MailboxIdentity(),
		RegistrationSeq:    r.registration,
		RegistrationStream: r.writer.RegistrationStream(),
		SourceStreamID:     "source-stream",
		SourceSeq:          1,
		AccountedAt:        time.Now().UTC(),
		Outcome:            native.OutcomeRegistered,
	})
	r.cluster.AwaitStreamStored(r.t, testnats.CatchupStoreAccount, positionsStream, 3, revision)
	r.host.begin(r.ctx)
	return revision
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
		Activated:       true,
		Servers:         servers,
		Plan:            natsdial.Plan{DialBound: 10 * time.Second, PassBudget: 30 * time.Second, RedialWait: time.Second},
		NATS:            append(user.Options(r.t), nats.Name(name), nats.ConnectHandler(r.conns.add)),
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
	s, err := nativeclient.Start(testwait.Context(r.t), cfg)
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
}

// wireOrder is every message the tapped connections carried, either way, in the order the tap took
// the bytes that completed each.
func wireOrder(all []carried) []wireEvent {
	type way struct {
		conn int64
		sent bool
	}
	type stream struct {
		data []byte
		read int
	}
	streams := map[way]*stream{}
	var events []wireEvent
	for _, c := range all {
		s := streams[way{c.conn, c.sent}]
		if s == nil {
			s = &stream{}
			streams[way{c.conn, c.sent}] = s
		}
		s.data = append(s.data, c.data...)
		messages := readMessages(s.data)
		for _, m := range messages[s.read:] {
			events = append(events, wireEvent{sent: c.sent, wireMessage: m})
		}
		s.read = len(messages)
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
	storage := r.cluster.ConnectCatchup(t, 1, natscred.CatchupStoreUser)
	foreign := republished(t, r.storedHeader("mbx-other", 1), r.mailbox, 100, 99, r.envelope(100))
	if err := storage.PublishMsg(&nats.Msg{Subject: live, Header: nats.Header(foreign.header), Data: foreign.data}); err != nil {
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
	storage := r.cluster.ConnectCatchup(t, 0, natscred.CatchupStoreUser)
	for _, frame := range []message{wrongStream, withTTL} {
		if err := storage.PublishMsg(&nats.Msg{Subject: live, Header: nats.Header(frame.header), Data: frame.data}); err != nil {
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
