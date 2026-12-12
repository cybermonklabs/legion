//go:build natslive

package nativeclient_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natsdial"
	"github.com/sjawhar/envoy/topology"
)

// The Session on real NATS: a three-server catch-up cluster with the native path's two accounts
// (testnats.StartCatchupCluster), whose session user also holds a native session's grant
// (testnats.NativeSession), every store the catch-up service reads, the presence bucket, and an
// ENVOY_MAILBOXES that republishes each session copy to its context's live subject, as fan-out's
// stream does. The real catch-up service answers the tail checks and the catch-up reads; a
// stand-in answers only what that service still answers unavailable (the retirement). The
// session's clock is a fake that holds every period until the test moves it.

const (
	liveSession = "ses_native_live"
	// peerSession is another session of the account, whose connection aims replies at the
	// session's subjects.
	peerSession  = "ses_native_peer"
	liveInstance = "instance-1"
)

// liveToken is the session's token answer: a person's scope of INFRA.
var liveToken = native.TokenAnswer{AdmissionProfile: "native", AdmissionProfileVersion: "1", Scope: "person", Projects: []string{"INFRA"}}

// livePeriods are the machine's periods on the real cluster: none passes unless the test moves the
// clock, but for Retry, which a test moves past.
var livePeriods = nativeclient.Periods{Heartbeat: time.Hour, CatchupAnswer: 10 * time.Minute, Retry: time.Second, RoleAnswer: 10 * time.Second}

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
}

// newLiveRig starts the cluster and its stores, and the real catch-up service unless service is
// false.
func newLiveRig(t *testing.T, service bool) *liveRig {
	t.Helper()
	ctx, err := liveToken.ContextID(liveSession)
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
			{SessionID: liveSession, Contexts: []string{ctx}, ClientInstanceID: liveInstance},
			{SessionID: peerSession, Contexts: []string{peerCtx}},
		},
	})
	presence := topology.Store{
		Bucket: &nats.KeyValueConfig{Bucket: native.PresenceBucket, History: 1, Storage: nats.FileStorage, Replicas: 3},
		Owner:  "test fixture",
		Source: "the presence bucket a native session writes its presence to",
	}
	for _, store := range append(catchuptest.Stores(), presence) {
		if store.Stream != nil && store.Stream.Name == native.MailboxStream {
			store.Stream.RePublish = &nats.RePublish{
				Source:      native.SessionMailboxPrefix + "*.*",
				Destination: native.SessionLivePrefix + "{{wildcard(1)}}.{{wildcard(2)}}",
			}
		}
		catchuptest.Create(t, cluster, store)
	}
	operator := cluster.Connect(t, 0, cluster.Operator)
	js, err := jetstream.New(operator, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	if service {
		catchuptest.Start(t, cluster)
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
		host:     &fakeHost{calls: &recorded[hostCall]{}},
		counts:   &recorded[nativeclient.Count]{},
	}
}

// position writes the context's position at mailbox_seq 0 under the mailbox stream's identity now,
// with a watermark of now, as a context registered at the session's start holds it, and returns
// the key's revision.
func (r *liveRig) position() uint64 {
	r.t.Helper()
	return r.writer.Position(liveSession, r.ctx, native.NativePosition{
		MailboxStreamID: r.writer.MailboxIdentity(),
		RegistrationSeq: 1,
		SourceStreamID:  "source-stream",
		SourceSeq:       1,
		AccountedAt:     time.Now().UTC(),
		Outcome:         native.OutcomeRegistered,
	})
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
		Topic:          "notifications.agent.INFRA." + liveSession,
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
		SourceSubject:   "notifications.agent.INFRA." + liveSession,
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
	user := r.cluster.Session(r.t, liveSession, r.ctx)
	s, err := nativeclient.Start(testwait.Context(r.t), nativeclient.SessionConfig{
		Session:         liveSession,
		Token:           liveToken,
		Topics:          []string{"notifications.agent.INFRA." + liveSession},
		Activated:       true,
		Servers:         servers,
		Plan:            natsdial.Plan{DialBound: 10 * time.Second, PassBudget: 30 * time.Second, RedialWait: time.Second},
		NATS:            append(user.Options(r.t), nats.Name(name)),
		Clock:           r.clock,
		Host:            r.host,
		Presence:        native.Presence{ClientInstanceID: liveInstance, Plugin: "nativeclient-live", PluginVersion: "1"},
		Periods:         livePeriods,
		PresencePeriod:  time.Hour,
		ReconnectPeriod: 5 * time.Second,
		OnCount:         r.counts.add,
	})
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

// copies waits until the host has had n calls, each a copy, and returns their mailbox sequences in
// the order the host had them.
func (r *liveRig) copies(n int) []uint64 {
	r.t.Helper()
	return awaitRecorded(r.t, fmt.Sprintf("%d copies at the host", n), r.host.calls, func(all []hostCall) ([]uint64, bool) {
		var seqs []uint64
		for _, c := range all {
			if c.copy == nil {
				r.t.Fatalf("the host was shown %+v, not a copy", c)
			}
			seqs = append(seqs, c.copy.MailboxSeq)
		}
		return seqs, len(seqs) >= n
	})
}

// countOf waits for the nth (from 1) count of reason, and returns it.
func (r *liveRig) countOf(reason string, nth int) nativeclient.Count {
	r.t.Helper()
	return awaitRecorded(r.t, fmt.Sprintf("count %d of %s", nth, reason), r.counts, func(all []nativeclient.Count) (nativeclient.Count, bool) {
		n := 0
		for _, c := range all {
			if c.Reason == reason {
				if n++; n == nth {
					return c, true
				}
			}
		}
		return nativeclient.Count{}, false
	})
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
	for _, want := range []string{live, control, prefix + ".>"} {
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
	entry := testwait.Until(t, "the session's presence in the bucket", func() (jetstream.KeyValueEntry, bool) {
		kv, err := r.operator.KeyValue(testnats.Context(t), native.PresenceBucket)
		if err != nil {
			t.Fatal(err)
		}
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
	r.view(s, "both live frames in the buffer", func(v nativeclient.ContextView) bool {
		return slices.Equal(v.Live, []uint64{first, second})
	})
	if v, _ := s.View(testwait.Context(t)); v.Held != "" {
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
		r.clock.Advance(livePeriods.Retry)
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
	r.clock.Advance(5 * time.Second)
	testwait.Receive(t, "the second tail request held back", held.Held())
	live, control, prefix := r.subjects()
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
	seq := r.store(1)
	r.view(s, "the copy's live frame in the buffer", func(v nativeclient.ContextView) bool { return slices.Equal(v.Live, []uint64{seq}) })
	if v, _ := s.View(testwait.Context(t)); v.Held != "" {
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
	for _, want := range []string{live, control, prefix + ".>"} {
		if !slices.Contains(r.subscriptions(name), want) {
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
	storage := r.cluster.Connect(t, 1, r.cluster.Storage)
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
// the unavailable one and its retry's result, then closes; a suspension of another session sends
// no retirement. The stand-in answers the retirement, which the real service answers unavailable
// alone. Catches: an end that hides the unavailable answer, never closes, or a suspension that
// retires.
func TestEndSessionRetiresTheContextAndReportsEachAnswer(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	r.position()
	retire, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbRetire), liveSession, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	standIn := r.cluster.Connect(t, 0, r.cluster.Answerer)
	requests := &recorded[listenerwire.CatchupRetireRequest]{}
	if _, err := standIn.Subscribe(retire, func(msg *nats.Msg) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRetireRequest](msg.Data)
		if err != nil {
			return
		}
		answer := listenerwire.CatchupRetireAnswer{RequestID: req.RequestID, Result: &listenerwire.CatchupRecordResult{RecordSeq: 7}}
		if len(requests.all()) == 0 {
			retry := uint64(listenerwire.CatchupUnavailableRetryAfterMs)
			answer = listenerwire.CatchupRetireAnswer{RequestID: req.RequestID, Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &retry}}
		}
		requests.add(req)
		data, _ := listenerwire.EncodeCatchup(answer)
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
	type ended struct {
		report nativeclient.EndReport
		err    error
	}
	done := make(chan ended, 1)
	go func() {
		report, err := s.EndSession(testwait.Context(t))
		done <- ended{report, err}
	}()
	testwait.Until(t, "the retirement asked again", func() (int, bool) {
		n := len(requests.all())
		if n < 2 {
			r.clock.Advance(livePeriods.Retry)
		}
		return n, n >= 2
	})
	got := testwait.Receive(t, "the session's end", done)
	if got.err != nil {
		t.Fatalf("EndSession: %v", got.err)
	}
	reports := got.report.Retirements
	if len(reports) != 2 || reports[0].Answer.Refusal == nil || reports[0].Answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || reports[1].Answer.Result == nil || reports[1].SentAt.Before(reports[0].AnsweredAt) {
		t.Fatalf("the end reported %+v, want the unavailable answer, then the retry's result", reports)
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
	storage := r.cluster.Connect(t, 0, r.cluster.Storage)
	for _, frame := range []message{wrongStream, withTTL} {
		if err := storage.PublishMsg(&nats.Msg{Subject: live, Header: nats.Header(frame.header), Data: frame.data}); err != nil {
			t.Fatalf("publish a frame: %v", err)
		}
	}
	if c := r.countOf(nativeclient.CountReplyUnmatched, 1); !strings.HasPrefix(c.Detail, prefix+".") {
		t.Fatalf("the unmatched reply names %q", c.Detail)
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

// catchupStandIn answers the catch-up requests of the session's contexts in place of the real
// service, which this build answers unavailable for a registration and a retirement: each request
// is recorded, and answered at once as answer says, or held (answer nil) for the test to answer.
type catchupStandIn struct {
	requests *recorded[standInRequest]
}

// standInRequest is one catch-up request the stand-in took: its verb, its context, its request id
// and the message, whose reply the test answers when the stand-in held it.
type standInRequest struct {
	verb, ctx, id string
	msg           *nats.Msg
}

// standIn starts a stand-in of the catch-up service as its answering user, the real service not
// running, and returns once every member holds its interest.
func (r *liveRig) standIn(answer func(standInRequest) []byte) *catchupStandIn {
	r.t.Helper()
	conn := r.cluster.Connect(r.t, 0, r.cluster.Answerer)
	s := &catchupStandIn{requests: &recorded[standInRequest]{}}
	if _, err := conn.Subscribe(native.CatchupPrefix+"*.session."+liveSession+".*", func(msg *nats.Msg) {
		tokens := strings.Split(msg.Subject, ".")
		var body struct {
			RequestID string `json:"request_id"`
		}
		_ = json.Unmarshal(msg.Data, &body)
		req := standInRequest{verb: tokens[3], ctx: tokens[6], id: body.RequestID, msg: msg}
		s.requests.add(req)
		if data := answer(req); data != nil {
			_ = msg.Respond(data)
		}
	}); err != nil {
		r.t.Fatalf("subscribe the stand-in: %v", err)
	}
	r.cluster.AwaitAccountInterest(r.t, testnats.CatchupStoreAccount, native.CatchupPrefix+"interest.session."+liveSession+".interest")
	return s
}

// of is every request the stand-in took of verb, for context ctx when ctx is not "".
func (s *catchupStandIn) of(verb listenerwire.CatchupVerb, ctx string) []standInRequest {
	var out []standInRequest
	for _, req := range s.requests.all() {
		if req.verb == string(verb) && (ctx == "" || req.ctx == ctx) {
			out = append(out, req)
		}
	}
	return out
}

// await waits until the stand-in has taken n requests of verb for ctx ("" for any), and returns them.
func (s *catchupStandIn) await(t *testing.T, verb listenerwire.CatchupVerb, ctx string, n int) []standInRequest {
	t.Helper()
	return awaitRecorded(t, fmt.Sprintf("%d %s requests of context %q at the stand-in", n, verb, ctx), s.requests, func([]standInRequest) ([]standInRequest, bool) {
		got := s.of(verb, ctx)
		return got, len(got) >= n
	})
}

// retired is a retirement's answer: a result, or refusal code when it is not "".
func retired(t *testing.T, id string, code listenerwire.CatchupRefusalCode) []byte {
	t.Helper()
	answer := listenerwire.CatchupRetireAnswer{RequestID: id, Result: &listenerwire.CatchupRecordResult{RecordSeq: 7}}
	if code != "" {
		answer = listenerwire.CatchupRetireAnswer{RequestID: id, Refusal: &listenerwire.CatchupRefusal{Code: code}}
	}
	data, err := listenerwire.EncodeCatchup(answer)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// tailRefused is a tail request's refusal of code, retired naming the retirement record at 5.
func tailRefused(t *testing.T, id string, code listenerwire.CatchupRefusalCode) []byte {
	t.Helper()
	refusal := &listenerwire.CatchupRefusal{Code: code}
	if code == listenerwire.CatchupRefusalRetired {
		seq := uint64(5)
		refusal.RetirementSeq = &seq
	}
	data, err := listenerwire.EncodeCatchup(listenerwire.CatchupTailAnswer{RequestID: id, Refusal: refusal})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// moveTo moves session s to the context of a person's scope of projects, and returns its id.
func (r *liveRig) moveTo(s *nativeclient.Session, projects ...string) string {
	r.t.Helper()
	ctx, err := s.ChangeScope(testwait.Context(r.t), native.TokenAnswer{Scope: "person", Projects: projects}, []string{"notifications.agent.INFRA." + liveSession})
	if err != nil {
		r.t.Fatalf("change the session's scope to %q: %v", projects, err)
	}
	return ctx
}

// endOf ends session s on a goroutine of its own, and returns where its report comes.
func endOf(t *testing.T, s *nativeclient.Session) <-chan nativeclient.EndReport {
	reports := make(chan nativeclient.EndReport, 1)
	go func() {
		report, err := s.EndSession(testwait.Context(t))
		if err != nil {
			t.Errorf("EndSession: %v", err)
		}
		reports <- report
	}()
	return reports
}

// libs-v-send-dial, the session of three contexts: the session moves from its context to two more
// (each new registration held, so no old context retires), and its end sends the three
// retirements before any answer comes, which the stand-in gives only once all three have come;
// the end reports each answer with its send and answer time, sends no registration, and closes.
// Catches: an end that skips a context's retirement, or retires the contexts one after another.
func TestLibsVSendDialTheEndRetiresThreeContextsAtOnce(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	r.position()
	var mu sync.Mutex
	var held []standInRequest
	standIn := r.standIn(func(req standInRequest) []byte {
		if req.verb != string(listenerwire.CatchupVerbRetire) {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		if held = append(held, req); len(held) < 3 {
			return nil
		}
		for _, earlier := range held[:2] {
			_ = earlier.msg.Respond(retired(t, earlier.id, ""))
		}
		return retired(t, req.id, "")
	})
	s := r.start(r.cluster.URLs(), "nativeclient-"+t.Name())
	contexts := []string{r.ctx, r.moveTo(s, "DOCS", "INFRA"), r.moveTo(s, "DOCS")}
	standIn.await(t, listenerwire.CatchupVerbRegister, contexts[2], 1)
	registrations := len(standIn.of(listenerwire.CatchupVerbRegister, ""))
	report := testwait.Receive(t, "the session's end", endOf(t, s))
	var reported []string
	var firstAnswer time.Time
	for _, rt := range report.Retirements {
		reported = append(reported, rt.Context)
		if rt.Answer.Result == nil {
			t.Fatalf("context %s's retirement answered %+v, want its result", rt.Context, rt.Answer)
		}
		if firstAnswer.IsZero() || rt.AnsweredAt.Before(firstAnswer) {
			firstAnswer = rt.AnsweredAt
		}
	}
	if !slices.Equal(slices.Sorted(slices.Values(reported)), slices.Sorted(slices.Values(contexts))) {
		t.Fatalf("the end reported the retirements of %q, want each of %q once", reported, contexts)
	}
	for _, rt := range report.Retirements {
		if rt.SentAt.After(firstAnswer) {
			t.Fatalf("context %s's retirement went at %v, after the first answer at %v", rt.Context, rt.SentAt, firstAnswer)
		}
	}
	if n := len(standIn.of(listenerwire.CatchupVerbRegister, "")); n != registrations {
		t.Fatalf("the session sent %d registrations during its end", n-registrations)
	}
	if _, err := s.View(testwait.Context(t)); err == nil {
		t.Fatal("the ended session still answers View")
	}
}

// libs-v-send-dial, a failed retirement: of the session's two contexts, one retirement is refused
// with an answer no retry changes and the other succeeds; the end reports both and closes, and the
// refused context is counted. Catches: an end that hangs on a failed retirement or hides it.
func TestLibsVSendDialAFailedRetirementIsReportedAndTheEndCloses(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	r.position()
	r.standIn(func(req standInRequest) []byte {
		switch {
		case req.verb != string(listenerwire.CatchupVerbRetire):
			return nil
		case req.ctx == r.ctx:
			return retired(t, req.id, listenerwire.CatchupRefusalBadRequest)
		}
		return retired(t, req.id, "")
	})
	s := r.start(r.cluster.URLs(), "nativeclient-"+t.Name())
	moved := r.moveTo(s, "DOCS")
	report := testwait.Receive(t, "the session's end", endOf(t, s))
	answers := map[string]listenerwire.CatchupRetireAnswer{}
	for _, rt := range report.Retirements {
		answers[rt.Context] = rt.Answer
	}
	if len(report.Retirements) != 2 || answers[r.ctx].Refusal == nil || answers[r.ctx].Refusal.Code != listenerwire.CatchupRefusalBadRequest || answers[moved].Result == nil {
		t.Fatalf("the end reported %+v, want the old context's refusal and the new one's result", report.Retirements)
	}
	if c := r.countOf(nativeclient.CountRefusal, 1); c.Context != r.ctx || c.Detail != string(listenerwire.CatchupRefusalBadRequest) {
		t.Fatalf("the refusal was counted as %+v", c)
	}
}

// libs-v-send-dial, the end's recoveries stop: the session holds two contexts whose tail requests
// the stand-in holds; the end begins, the new context's retirement completes and the old one's is
// held, and only then do the tail answers come, retired for the old context and unknown for the
// new one. The session sends no registration during or after its end, and closes once the held
// retirement is answered; a running session given the same retired answer registers again.
// Catches: an end that keeps the re-registration after a retired or unknown tail answer.
func TestLibsVSendDialNoRegistrationDuringTheEndAfterRetiredAndUnknownTailAnswers(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	r.position()
	standIn := r.standIn(func(req standInRequest) []byte {
		if req.verb == string(listenerwire.CatchupVerbRetire) && req.ctx != r.ctx {
			return retired(t, req.id, "")
		}
		return nil
	})
	s := r.start(r.cluster.URLs(), "nativeclient-"+t.Name())
	moved := r.moveTo(s, "DOCS")
	oldTail := standIn.await(t, listenerwire.CatchupVerbTail, r.ctx, 1)[0]
	newTail := standIn.await(t, listenerwire.CatchupVerbTail, moved, 1)[0]
	standIn.await(t, listenerwire.CatchupVerbRegister, moved, 1)
	registrations := len(standIn.of(listenerwire.CatchupVerbRegister, ""))
	reports := endOf(t, s)
	oldRetire := standIn.await(t, listenerwire.CatchupVerbRetire, r.ctx, 1)[0]
	standIn.await(t, listenerwire.CatchupVerbRetire, moved, 1)
	_ = oldTail.msg.Respond(tailRefused(t, oldTail.id, listenerwire.CatchupRefusalRetired))
	_ = newTail.msg.Respond(tailRefused(t, newTail.id, listenerwire.CatchupRefusalUnknown))
	testwait.Until(t, "the old context's retired tail answer taken", func() (map[string]nativeclient.ContextView, bool) {
		views, err := s.Views(testwait.Context(t))
		if err != nil {
			t.Fatalf("the session's views: %v", err)
		}
		return views, !views[r.ctx].Registered
	})
	_ = oldRetire.msg.Respond(retired(t, oldRetire.id, ""))
	report := testwait.Receive(t, "the session's end", reports)
	if len(report.Retirements) != 2 {
		t.Fatalf("the end reported %+v, want both contexts' answers", report.Retirements)
	}
	if n := len(standIn.of(listenerwire.CatchupVerbRegister, "")); n != registrations {
		t.Fatalf("the session sent %d registrations during its end", n-registrations)
	}

	running := r.start(r.cluster.URLs(), "nativeclient-running-"+t.Name())
	tails := standIn.await(t, listenerwire.CatchupVerbTail, r.ctx, 2)
	_ = tails[1].msg.Respond(tailRefused(t, tails[1].id, listenerwire.CatchupRefusalRetired))
	standIn.await(t, listenerwire.CatchupVerbRegister, r.ctx, 1)
	_ = running
}
