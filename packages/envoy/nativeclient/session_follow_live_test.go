//go:build natslive

package nativeclient_test

import (
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// The refusal-word cases of libs-v-protocol-go and the session's Follow and Unfollow, on the real
// catch-up service of the live rig: the service stores and answers each follow, unfollow,
// registration, retirement and tail check. A context's registration in force is ended as the
// service reads its head (endRegistration): a retirement committed on the head answers retired,
// and a head key deleted, as collection deletes it, answers unknown. The proxy holds a request back
// on its way to the service, or the service's answer on its way back, where a case needs it in
// flight; the wire tap reads what the session sent. A head marked lost is
// session_changes_standin_live_test.go's.

// liveFollowTopic is a topic the session may follow and does not follow at its start.
var liveFollowTopic = contracts.DispatchIssueTopicPrefix + "INFRA-1"

// topicDone waits for the change of done to return, moving the session's clock to each retry it
// arms meanwhile (moveRetries), and returns its error.
func (r *liveRig) topicDone(what string, done <-chan error) error {
	r.t.Helper()
	var err error
	r.until(what, func() bool {
		select {
		case err = <-done:
			return true
		default:
			return false
		}
	})
	return err
}

// headInForce is the head in force of the session's context ctx at the service: the value its head
// key holds, read at the leader of envoy_context_records.
func (r *liveRig) headInForce(ctx string) listenerwire.CatchupContextHead {
	r.t.Helper()
	head := r.writer.Head(liveSession, ctx)
	if head.Value == nil {
		r.t.Fatalf("the head key of context %s holds %+v, no head", ctx, head)
	}
	return *head.Value
}

// headFollows is topics as a head holds them in its follows: each topic's digest, sorted, each once.
func headFollows(t *testing.T, topics ...string) []string {
	t.Helper()
	digests := make([]string, 0, len(topics))
	for _, topic := range topics {
		digest, err := native.TopicDigest(topic)
		if err != nil {
			t.Fatalf("the digest of %s: %v", topic, err)
		}
		digests = append(digests, digest)
	}
	return slices.Compact(slices.Sorted(slices.Values(digests)))
}

// contextGaps is each context_retired or context_unknown gap the host was shown, in order.
func (r *liveRig) contextGaps() []nativeclient.Gap {
	var gaps []nativeclient.Gap
	for _, c := range r.host.calls.all() {
		if c.gap != nil && (c.gap.Kind == nativeclient.GapContextRetired || c.gap.Kind == nativeclient.GapContextUnknown) {
			gaps = append(gaps, *c.gap)
		}
	}
	return gaps
}

// sentAs is each message the session sent on subject, decoded as T, in the order it sent them.
func sentAs[T listenerwire.CatchupWireType](t *testing.T, tap *wireTap, subject string) []T {
	t.Helper()
	var out []T
	for _, m := range sentOn(tap.carried.all(), subject) {
		v, err := listenerwire.DecodeCatchup[T](m.body)
		if err != nil {
			t.Fatalf("the session sent %q on %s: %v", m.body, subject, err)
		}
		out = append(out, v)
	}
	return out
}

// attempts is the change id and the request id of each attempt of a change the session sent.
type attempts struct {
	changes, requests []string
}

// followAttempts and retireAttempts are the attempts of follows and retirements reqs.
func followAttempts(reqs []listenerwire.CatchupFollowRequest) attempts {
	var a attempts
	for _, req := range reqs {
		a.changes, a.requests = append(a.changes, req.Change), append(a.requests, req.RequestID)
	}
	return a
}

func retireAttempts(reqs []listenerwire.CatchupRetireRequest) attempts {
	var a attempts
	for _, req := range reqs {
		a.changes, a.requests = append(a.changes, req.Change), append(a.requests, req.RequestID)
	}
	return a
}

// sameChange fails t unless a holds at least least attempts, which carry one change id under
// request ids each its own. An unavailable answer adds an attempt, so a count above least is the
// service's, not the session's.
func sameChange(t *testing.T, what string, a attempts, least int) {
	t.Helper()
	if len(a.changes) < least {
		t.Fatalf("the session sent %d attempts of its %s, want at least %d", len(a.changes), what, least)
	}
	for i := range a.changes {
		if a.changes[i] != a.changes[0] || slices.Index(a.requests, a.requests[i]) != i {
			t.Fatalf("the %s's attempts went as changes %q under request ids %q, want one change id under request ids each its own", what, a.changes, a.requests)
		}
	}
}

// registrations is each registration the session sent of ctx, one for each change id however
// many attempts it took, in the order of their first attempts: the last attempt's request.
func registrations(t *testing.T, tap *wireTap, ctx string) []listenerwire.CatchupRegisterRequest {
	t.Helper()
	var out []listenerwire.CatchupRegisterRequest
	for _, req := range sentAs[listenerwire.CatchupRegisterRequest](t, tap, serviceSubject(t, listenerwire.CatchupVerbRegister, ctx)) {
		if i := slices.IndexFunc(out, func(o listenerwire.CatchupRegisterRequest) bool { return o.Change == req.Change }); i >= 0 {
			out[i] = req
			continue
		}
		out = append(out, req)
	}
	return out
}

// heldBack waits until w holds a message back, moving the session's clock to each retry it arms
// meanwhile (moveRetries).
func (r *liveRig) heldBack(what string, w *testnats.Withheld) {
	r.t.Helper()
	r.until(what, func() bool {
		select {
		case <-w.Held():
			return true
		default:
			return false
		}
	})
}

// tailBeforeRegistration fails t unless, on the session's wire, a tail check of ctx went after
// the first message on after and before the first registration of ctx after that message.
func tailBeforeRegistration(t *testing.T, tap *wireTap, ctx, after string) {
	t.Helper()
	tail, register := serviceSubject(t, listenerwire.CatchupVerbTail, ctx), serviceSubject(t, listenerwire.CatchupVerbRegister, ctx)
	seen, tailed := false, false
	for _, m := range messagesOf(tap.carried.all(), true) {
		switch {
		case m.subject == after:
			seen = true
		case seen && m.subject == tail:
			tailed = true
		case seen && m.subject == register:
			if !tailed {
				t.Fatalf("the session registered context %s again before a tail check sent after its refused %s", ctx, after)
			}
			return
		}
	}
	t.Fatalf("the session never registered context %s again after its refused %s", ctx, after)
}

// registerElsewhere registers the session's context ctx at the service as another instance of the
// session does, on a connection of its own and under a change id of its own, with the session's
// topic, asking again after an unavailable answer. A challenge it takes as that instance's library
// does once its host has reported the gap: it registers again acknowledging the binding, under a
// new change id.
func (r *liveRig) registerElsewhere(ctx string) {
	r.t.Helper()
	conn := r.cluster.Connect(r.t, 2, r.cluster.Session(r.t, liveSession, ctx))
	request := listenerwire.CatchupRegisterRequest{Change: id.New(), Scope: liveToken.Scope, ReadOnly: liveToken.ReadOnly, Projects: liveToken.Projects, Topics: []string{liveSendSubject}}
	testwait.Until(r.t, "another instance's registration of context "+ctx, func() (struct{}, bool) {
		request.RequestID = id.New()
		body, err := listenerwire.EncodeCatchup(request)
		if err != nil {
			r.t.Fatal(err)
		}
		reply, err := conn.RequestWithContext(testnats.Context(r.t), serviceSubject(r.t, listenerwire.CatchupVerbRegister, ctx), body)
		if err != nil {
			r.t.Fatalf("register context %s elsewhere: %v", ctx, err)
		}
		if refusal, err := native.DecodeContextRefusal(reply.Data); err == nil {
			if refusal.Change != request.Change || refusal.Refused != native.ContextRefusalUnavailable {
				r.t.Fatalf("the registration elsewhere was refused %+v", refusal)
			}
			return struct{}{}, false
		}
		if challenge, err := native.DecodeContextChallenge(reply.Data); err == nil {
			if challenge.Change != request.Change {
				r.t.Fatalf("the registration elsewhere %+v was answered with the challenge %+v", request, challenge)
			}
			request.Change, request.Acknowledges = id.New(), &challenge.Challenge
			return struct{}{}, false
		}
		answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterResult](reply.Data)
		if err != nil || answer.Commit.Change != request.Change {
			r.t.Fatalf("the answer of the registration elsewhere: %+v: %v", answer, err)
		}
		return struct{}{}, true
	})
}

// connected starts a session of the rig's context, registered at its start, through proxy with
// tap on its wire, and returns it once its connect read has ended.
func (r *liveRig) connected(proxy *testnats.Proxy, tap *wireTap) *nativeclient.Session {
	r.t.Helper()
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+r.t.Name(), tap.on)
	r.awaitView(s, "the session's connect read", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	return s
}

// libs-v-protocol-go, the session's Follow and Unfollow on the real service: each returns once the
// service has committed it, the service's head in force then holds the context's follows as the
// session's view shows them, and every attempt the session sent is the service's canonical request.
// Catches: a change sent on another verb or body, which the service refuses or never takes, and a
// session whose follows differ from the service's.
func TestLibsVProtocolFollowAndUnfollowCommitAtTheService(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	tap := newWireTap()
	s := r.connected(testnats.StartProxy(t, r.cluster.Servers[0].URL()), tap)
	if err := r.topicDone("the follow", topicCall(func() error { return s.Follow(testwait.Context(t), r.ctx, []string{liveFollowTopic}) })); err != nil {
		t.Fatalf("Follow: %v", err)
	}
	head := r.headInForce(r.ctx)
	if head.Change.Kind != listenerwire.CatchupChangeFollow || !slices.Equal(head.Follows, headFollows(t, liveFollowTopic, liveSendSubject)) {
		t.Fatalf("after the follow the service holds %+v", head)
	}
	if err := r.topicDone("the unfollow", topicCall(func() error { return s.Unfollow(testwait.Context(t), r.ctx, []string{liveSendSubject}) })); err != nil {
		t.Fatalf("Unfollow: %v", err)
	}
	head = r.headInForce(r.ctx)
	v := r.view(s, "the view", func(nativeclient.ContextView) bool { return true })
	if head.Change.Kind != listenerwire.CatchupChangeUnfollow || !slices.Equal(head.Follows, headFollows(t, liveFollowTopic)) || !slices.Equal(v.Topics, []string{liveFollowTopic}) {
		t.Fatalf("after the unfollow the service holds %+v and the view shows follows %q", head, v.Topics)
	}
	follows := sentAs[listenerwire.CatchupFollowRequest](t, tap, serviceSubject(t, listenerwire.CatchupVerbFollow, r.ctx))
	unfollows := sentAs[listenerwire.CatchupUnfollowRequest](t, tap, serviceSubject(t, listenerwire.CatchupVerbUnfollow, r.ctx))
	if len(follows) == 0 || len(unfollows) == 0 || follows[0].Change == unfollows[0].Change {
		t.Fatalf("the session sent follows %+v and unfollows %+v, want each under its own change id", follows, unfollows)
	}
}

// libs-v-protocol-go, the refusal words: the context's registration in force at the service is
// ended, retired by a retirement committed on its head or unknown by its head key's deletion
// (endRegistration), and a Follow is refused with that word. The session checks the tail, which
// answers the same; reports one gap, context_retired from the retirement's position or
// context_unknown, which the host holds, and while it holds it the session's wire carries no
// registration acknowledging a binding; once the host answers, the session registers the context
// again with the follows it held before the change, acknowledging the challenge's binding under a
// new change id, and sends the follow again under its change id, which the service commits.
// Catches: a library that takes either word as a final error (Follow fails), one that registers
// before the tail check or before its host's report succeeds, one that registers with the pending
// follow, and one that reports the gap twice.
func TestLibsVProtocolARefusedFollowRegistersAgainReportsOneGapAndIsApplied(t *testing.T) {
	t.Parallel()
	for _, code := range []listenerwire.CatchupRefusalCode{listenerwire.CatchupRefusalRetired, listenerwire.CatchupRefusalUnknown} {
		t.Run(string(code), func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.position()
			r.host.reportHold = make(chan struct{})
			tap := newWireTap()
			s := r.connected(testnats.StartProxy(t, r.cluster.Servers[0].URL()), tap)
			retirement := r.endRegistration(code)
			done := topicCall(func() error { return s.Follow(testwait.Context(t), r.ctx, []string{liveFollowTopic}) })
			r.unregisteredWhileTheReportIsHeld(s, tap, r.ctx, func() bool { return len(done) > 0 })
			if err := r.topicDone("the follow", done); err != nil {
				t.Fatalf("Follow after a %s refusal: %v", code, err)
			}
			follow := serviceSubject(t, listenerwire.CatchupVerbFollow, r.ctx)
			sameChange(t, "follow", followAttempts(sentAs[listenerwire.CatchupFollowRequest](t, tap, follow)), 2)
			tailBeforeRegistration(t, tap, r.ctx, follow)
			regs := registrations(t, tap, r.ctx)
			if len(regs) != 1 || !slices.Equal(regs[0].Topics, []string{liveSendSubject}) {
				t.Fatalf("the session registered again as %+v, want once with the follows it held before the follow", regs)
			}
			acknowledgedAnew(t, tap, r.ctx)
			want := nativeclient.Gap{Kind: nativeclient.GapContextUnknown}
			if code == listenerwire.CatchupRefusalRetired {
				want = nativeclient.Gap{Kind: nativeclient.GapContextRetired, RetirementSeq: retirement}
			}
			if gaps := r.contextGaps(); len(gaps) != 1 || gaps[0].Kind != want.Kind || gaps[0].RetirementSeq != want.RetirementSeq {
				t.Fatalf("the host was shown context gaps %+v, want one %+v", gaps, want)
			}
			if head := r.headInForce(r.ctx); head.Change.Kind != listenerwire.CatchupChangeFollow || !slices.Equal(head.Follows, headFollows(t, liveFollowTopic, liveSendSubject)) {
				t.Fatalf("the service holds %+v, want the follow applied on the registration again", head)
			}
		})
	}
}

// libs-v-protocol-go, a forced order: the context is ended at the service and a Follow is refused;
// the proxy holds back the session's tail check while another instance of the session registers the
// context again, then lets it go. The tail answers that the context is registered, and the session
// sends the follow again under its change id against that registration, registers nothing and
// reports no gap. Catches: a library that reports a gap on a registered recheck, one that registers
// before its tail check, and one that takes the refusal as final.
func TestLibsVProtocolARegistrationElsewhereBeforeTheTailCheckRetriesWithNoGap(t *testing.T) {
	t.Parallel()
	for _, code := range []listenerwire.CatchupRefusalCode{listenerwire.CatchupRefusalRetired, listenerwire.CatchupRefusalUnknown} {
		t.Run(string(code), func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.position()
			proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
			tap := newWireTap()
			s := r.connected(proxy, tap)
			r.endRegistration(code)
			tail := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx), "")
			done := topicCall(func() error { return s.Follow(testwait.Context(t), r.ctx, []string{liveFollowTopic}) })
			r.heldBack("the tail check after the refusal held back", tail)
			r.registerElsewhere(r.ctx)
			tail.Release()
			if err := r.topicDone("the follow", done); err != nil {
				t.Fatalf("Follow: %v", err)
			}
			sameChange(t, "follow", followAttempts(sentAs[listenerwire.CatchupFollowRequest](t, tap, serviceSubject(t, listenerwire.CatchupVerbFollow, r.ctx))), 2)
			if n := len(sentOn(tap.carried.all(), serviceSubject(t, listenerwire.CatchupVerbRegister, r.ctx))); n != 0 {
				t.Fatalf("the session registered the context %d times, want none: another instance did", n)
			}
			if gaps := r.contextGaps(); len(gaps) != 0 {
				t.Fatalf("the host was shown context gaps %+v, want none", gaps)
			}
			if head := r.headInForce(r.ctx); head.Change.Kind != listenerwire.CatchupChangeFollow || !slices.Contains(head.Follows, headFollows(t, liveFollowTopic)[0]) {
				t.Fatalf("the service holds %+v, want the follow applied on the other instance's registration", head)
			}
		})
	}
}

// libs-v-protocol-go, a retry of a change whose record aged out: the service commits a Follow whose
// answer the proxy loses; another registration then comes into force, or a retirement, and every
// record of the context's head subject before it leaves the stream, as the stream's limits take
// the oldest first, the follow's record among them. The session's retry after R carries the same
// change id and is decided on the state in force: against the registration the service applies it
// as the host's intent now, with no gap; against the retirement it is refused retired and takes the
// tail check and one context_retired gap, which the host holds with no registration acknowledging a
// binding on the session's wire meanwhile, then the registration again under a new change id and
// the resend, which the service commits. Catches: a retry under a new change id, a library that
// takes the aged-out retry's retired refusal as final, and one that registers before its host's
// report succeeds.
func TestLibsVProtocolAnAgedOutFollowIsDecidedOnTheStateInForce(t *testing.T) {
	t.Parallel()
	for _, inForce := range []string{"registered", "retired"} {
		t.Run(inForce, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.position()
			if inForce == "retired" {
				r.host.reportHold = make(chan struct{})
			}
			proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
			tap := newWireTap()
			s := r.connected(proxy, tap)
			follow := serviceSubject(t, listenerwire.CatchupVerbFollow, r.ctx)
			first := proxy.Withhold(follow, "")
			done := topicCall(func() error { return s.Follow(testwait.Context(t), r.ctx, []string{liveFollowTopic}) })
			r.heldBack("the follow held back", first)
			_, body := first.Request()
			request, err := listenerwire.DecodeCatchup[listenerwire.CatchupFollowRequest](body)
			if err != nil {
				t.Fatalf("the held follow %q: %v", body, err)
			}
			lost := proxy.WithholdServerMessage("", request.Change)
			first.Release()
			r.heldBack("the follow's commit answer held back", lost)
			if head := r.headInForce(r.ctx); head.Change.Kind != listenerwire.CatchupChangeFollow || head.Change.ID != request.Change {
				t.Fatalf("the service holds %+v, want the follow's head", head)
			}
			var later, retirement uint64
			if inForce == "registered" {
				later = r.recordRegistration(r.ctx, liveToken)
			} else {
				retirement = r.endRegistration(listenerwire.CatchupRefusalRetired)
				later = retirement
			}
			r.purgeRecords(r.ctx, jetstream.WithPurgeSequence(later))
			retry := proxy.Withhold(follow, "")
			r.clock.Advance(sessionPeriods.CatchupAnswer)
			r.heldBack("the follow's retry held back", retry)
			lost.Release()
			retry.Release()
			if inForce == "retired" {
				r.unregisteredWhileTheReportIsHeld(s, tap, r.ctx, func() bool { return len(done) > 0 })
			}
			if err := r.topicDone("the follow", done); err != nil {
				t.Fatalf("Follow: %v", err)
			}
			least := 2
			if inForce == "retired" {
				least = 3
			}
			sameChange(t, "follow", followAttempts(sentAs[listenerwire.CatchupFollowRequest](t, tap, follow)), least)
			if head := r.headInForce(r.ctx); head.Change.Kind != listenerwire.CatchupChangeFollow || head.Change.ID != request.Change || !slices.Equal(head.Follows, headFollows(t, liveFollowTopic, liveSendSubject)) {
				t.Fatalf("the service holds %+v, want the follow applied again as the host's intent now", head)
			}
			gaps := r.contextGaps()
			if inForce == "registered" {
				if len(gaps) != 0 {
					t.Fatalf("the host was shown context gaps %+v, want none", gaps)
				}
				return
			}
			if len(gaps) != 1 || gaps[0].Kind != nativeclient.GapContextRetired || gaps[0].RetirementSeq != retirement {
				t.Fatalf("the host was shown context gaps %+v, want one context_retired from %d", gaps, retirement)
			}
			tailBeforeRegistration(t, tap, r.ctx, follow)
			acknowledgedAnew(t, tap, r.ctx)
		})
	}
}

// libs-v-protocol-go, a running session's retirement of the old context of a scope change, refused
// unknown: the proxy holds back the old context's retirement until the service holds no head of
// it, its head key deleted as collection deletes it. The old context checks its tail on its own
// connection, registers again with its follows, reports one context_unknown gap, and sends the same
// retirement again, which the service commits, and the session holds the old context no more. An
// ending session given the same refusal reports it and registers nothing. Catches: a running
// session that takes the refusal as final, which leaves the old context registered for ever, one
// that registers before the tail check, and an end that recovers.
func TestLibsVProtocolARunningRetirementRefusedUnknownRecoversButTheEndDoesNot(t *testing.T) {
	t.Parallel()
	for _, ending := range []bool{false, true} {
		name := "running"
		if ending {
			name = "ending"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, true)
			r.position()
			proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
			retire := serviceSubject(t, listenerwire.CatchupVerbRetire, r.ctx)
			held := proxy.Withhold(retire, "")
			tap := newWireTap()
			s := r.connected(proxy, tap)
			moved := r.moveTo(s, "DOCS")
			r.heldBack("the old context's retirement held back", held)
			var reports <-chan endResult
			if ending {
				reports = endOf(t, s)
			}
			r.forgetHead(r.ctx)
			held.Release()
			register := serviceSubject(t, listenerwire.CatchupVerbRegister, r.ctx)
			if ending {
				report := endedWell(t, testwait.Receive(t, "the session's end", reports))
				for _, rt := range report.Retirements {
					if rt.Context == r.ctx && (rt.Refusal == nil || rt.Refusal.Refused != native.ContextRefusalUnknown) {
						t.Fatalf("the end reported the old context's retirement as %+v, want its unknown refusal", rt)
					}
				}
				if n := len(sentOn(tap.carried.all(), register)); n != 0 {
					t.Fatalf("the ending session registered the old context %d times", n)
				}
				return
			}
			r.until("the old context retired", func() bool {
				_, still := r.views(s)[r.ctx]
				return !still
			})
			tries := retireAttempts(sentAs[listenerwire.CatchupRetireRequest](t, tap, retire))
			sameChange(t, "retirement", tries, 2)
			tailBeforeRegistration(t, tap, r.ctx, retire)
			regs := registrations(t, tap, r.ctx)
			if len(regs) != 1 || !slices.Equal(regs[0].Topics, []string{liveSendSubject}) {
				t.Fatalf("the old context registered again as %+v, want once with its follows", regs)
			}
			if gaps := r.contextGaps(); len(gaps) != 1 || gaps[0].Kind != nativeclient.GapContextUnknown {
				t.Fatalf("the host was shown context gaps %+v, want one context_unknown", gaps)
			}
			if head := r.headInForce(r.ctx); head.Change.Kind != listenerwire.CatchupChangeRetirement || head.Change.ID != tries.changes[0] {
				t.Fatalf("the service holds %+v for the old context, want its retirement of change %s", head, tries.changes[0])
			}
			if v := r.views(s)[moved]; !v.Registered {
				t.Fatalf("the new context stands as %+v, want it registered", v)
			}
		})
	}
}
