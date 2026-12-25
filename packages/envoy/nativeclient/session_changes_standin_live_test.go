//go:build natslive

package nativeclient_test

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
)

// The catch-up runtime on this branch decides a context from its records in ENVOY_NOTIFICATIONS
// and reads no accepted head, so it cannot answer from a head that carries a loss mark. The
// responder below answers the session's catch-up verbs on the store account's side of the real
// session export, from canonical heads (listenerwire.CatchupContextHead, round-tripped through
// the codec), as the accepted-head rule decides: a head that carries lost, or none, is unknown; a
// retirement without lost is retired; a registration's commit writes a head without lost. It
// answers no read with frames, since these cases hold no mail.
type headResponder struct {
	t       *testing.T
	r       *liveRig
	mu      sync.Mutex
	heads   map[string]listenerwire.CatchupContextHead
	seq     uint64
	retired uint64
	// bindings is the binding of each context's challenge while its head stays as it is.
	bindings map[string]native.ContextBinding
	// first, where a test sets it, takes each request before the responder, and says whether it
	// answered it.
	first func(*nats.Msg) bool
}

// newHeadResponder answers the session's verbs, with the rig's context accepted under the
// registration the rig's position names, following topics.
func newHeadResponder(t *testing.T, r *liveRig, topics []string) *headResponder {
	t.Helper()
	return newHeadResponderWith(t, r, topics, nil)
}

// newHeadResponderWith is newHeadResponder with first (headResponder.first).
func newHeadResponderWith(t *testing.T, r *liveRig, topics []string, first func(*nats.Msg) bool) *headResponder {
	t.Helper()
	h := &headResponder{t: t, r: r, heads: map[string]listenerwire.CatchupContextHead{}, bindings: map[string]native.ContextBinding{}, seq: r.registration - 1, first: first}
	h.heads[r.ctx] = h.registration(id.New(), topics, liveToken)
	conn := r.cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser)
	if _, err := conn.Subscribe(native.CatchupPrefix+"*.session."+liveSession+".*", h.serve); err != nil {
		t.Fatalf("subscribe the head responder: %v", err)
	}
	for _, cid := range []string{r.ctx, contextOf(t, "DOCS")} {
		r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, serviceSubject(t, listenerwire.CatchupVerbTail, cid))
	}
	return h
}

// digestsOf is the canonical digest of each of topics.
func (h *headResponder) digestsOf(topics []string) []string {
	out := make([]string, len(topics))
	for i, topic := range topics {
		digest, err := native.TopicDigest(topic)
		if err != nil {
			h.t.Errorf("the digest of %q: %v", topic, err)
		}
		out[i] = digest
	}
	return slices.Sorted(slices.Values(out))
}

// canonical is head as the codec takes it back.
func (h *headResponder) canonical(head listenerwire.CatchupContextHead) listenerwire.CatchupContextHead {
	raw, err := listenerwire.EncodeCatchup(head)
	if err == nil {
		head, err = listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](raw)
	}
	if err != nil {
		h.t.Errorf("the head %+v is no canonical head: %v", head, err)
	}
	return head
}

// registration is the head a registration of change commits, accepting topics, with no loss mark.
func (h *headResponder) registration(change string, topics []string, token native.TokenAnswer) listenerwire.CatchupContextHead {
	parts, err := listenerwire.EncodeCatchupAuthorityParts(liveSession, token.Scope, token.ReadOnly, token.Projects)
	if err != nil {
		h.t.Errorf("encode the context's authority parts: %v", err)
	}
	h.seq++
	seq := h.seq
	digests := h.digestsOf(topics)
	touched := make([]listenerwire.CatchupHeadTouch, len(digests))
	for i, digest := range digests {
		touched[i] = listenerwire.CatchupHeadTouch{ContextManifestTopic: native.ContextManifestTopic{Digest: digest, Follows: true}}
	}
	identity := listenerwire.CatchupHeadIdentity{Origin: h.r.writer.ContextRecordsIdentity()}
	return h.canonical(listenerwire.CatchupContextHead{
		Status:       listenerwire.CatchupStatusRegistered,
		StatusBefore: listenerwire.CatchupStatusUnknown,
		Registration: listenerwire.CatchupHeadRegistration{
			ContextRetirementPair: &native.ContextRetirementPair{Seq: seq, Stream: h.r.writer.RegistrationStream()}, ID: change, Identity: identity, Accepted: digests,
			Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: h.r.writer.MailboxIdentity(), ContextWatermark: native.ContextWatermark{Seq: h.r.writer.MailboxTail(), At: time.Now()}},
		},
		Follows: digests,
		Change:  listenerwire.CatchupHeadChange{ID: change, Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: touched},
		Parts:   uint64(len(parts)),
	})
}

// changed is head after change, of kind, which leaves the context following topics.
func (h *headResponder) changed(head listenerwire.CatchupContextHead, change string, kind listenerwire.CatchupContextChangeKind, topics []string) listenerwire.CatchupContextHead {
	h.seq++
	head.StatusBefore = head.Status
	if kind == listenerwire.CatchupChangeRetirement {
		head.Status = listenerwire.CatchupStatusRetired
		h.retired = h.seq
	}
	head.Follows = h.digestsOf(topics)
	head.Change = listenerwire.CatchupHeadChange{ID: change, Identity: listenerwire.CatchupHeadIdentity{Origin: h.r.writer.ContextRecordsIdentity()}, Kind: kind, Topics: []listenerwire.CatchupHeadTouch{}}
	return h.canonical(head)
}

// lose marks the head of each of cids lost, as a restore of envoy_context_records that cannot
// prove the head unchanged marks it.
func (h *headResponder) lose(cids ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, cid := range cids {
		head, ok := h.heads[cid]
		if !ok {
			h.t.Fatalf("the responder holds no head of context %s", cid)
		}
		head.Lost = listenerwire.CatchupLostKept
		delete(h.bindings, cid)
		h.heads[cid] = h.canonical(head)
	}
}

// retireLost stores a retirement as the head of context cid that a restore then marks lost.
func (h *headResponder) retireLost(cid string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	head := h.changed(h.heads[cid], id.New(), listenerwire.CatchupChangeRetirement, nil)
	head.Lost = listenerwire.CatchupLostStale
	delete(h.bindings, cid)
	h.heads[cid] = h.canonical(head)
}

// held is a copy of every head the responder holds, by context.
func (h *headResponder) held() map[string]listenerwire.CatchupContextHead {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]listenerwire.CatchupContextHead, len(h.heads))
	for cid, head := range h.heads {
		out[cid] = head
	}
	return out
}

// commit is the commit answer of change, whose head is head.
func (h *headResponder) commit(head listenerwire.CatchupContextHead, change string) *native.ContextCommitAnswer {
	return &native.ContextCommitAnswer{
		Change: change, Seq: h.seq, RegistrationSeq: head.Registration.Seq, RegistrationStream: head.Registration.Stream,
		Watermark: native.ContextWatermark{Seq: head.Registration.Watermark.Seq, At: head.Registration.Watermark.At},
	}
}

// followsOf is each of standInTopics whose digest follows names.
func followsOf(follows []string) []string {
	var out []string
	for _, topic := range standInTopics {
		digest, _ := native.TopicDigest(topic)
		if slices.Contains(follows, digest) {
			out = append(out, topic)
		}
	}
	return out
}

// respond answers msg with answer.
func respond[T listenerwire.CatchupWireType](t *testing.T, msg *nats.Msg, answer T) {
	body, err := listenerwire.EncodeCatchup(answer)
	if err == nil {
		err = msg.Respond(body)
	}
	if err != nil {
		t.Errorf("answer %s: %v", msg.Subject, err)
	}
}

// decoded is msg's body as T, failing the test when it is none.
func decoded[T listenerwire.CatchupWireType](t *testing.T, msg *nats.Msg) (T, bool) {
	v, err := listenerwire.DecodeCatchup[T](msg.Data)
	if err != nil {
		t.Errorf("the session sent %q on %s: %v", msg.Data, msg.Subject, err)
	}
	return v, err == nil
}

// standInTopics is every topic these tests follow, by which the responder reads a head's digests
// back.
var standInTopics = []string{liveSendSubject, liveFollowTopic, extraTopic}

// challengeOf is the binding of the challenge that answers a tail check or a registration of
// context cid over head (ok false for none): over no head a key with no value, over a lost head an
// unknown state, over a retired one the retirement's pair. It is kept until the head changes, so
// every challenge of one state carries one binding.
func (h *headResponder) challengeOf(cid string, head listenerwire.CatchupContextHead, ok bool) native.ContextBinding {
	if b, held := h.bindings[cid]; held {
		return b
	}
	var b native.ContextBinding
	switch {
	case !ok:
		b = liveBinding(h.t, h.r, cid, native.ContextChallengeUnknown, emptyState, native.ContextRetirementPair{}, time.Now())
	case head.Lost != "":
		b = liveBinding(h.t, h.r, cid, native.ContextChallengeUnknown, stateOf("a lost head of "+cid), native.ContextRetirementPair{}, time.Now())
	default:
		b = liveBinding(h.t, h.r, cid, native.ContextChallengeRetired, stateOf("a retired head of "+cid),
			native.ContextRetirementPair{Seq: h.retired, Stream: h.r.writer.RegistrationStream()}, time.Now())
	}
	h.bindings[cid] = b
	return b
}

func (h *headResponder) serve(msg *nats.Msg) {
	if h.first != nil && h.first(msg) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	tokens := strings.Split(msg.Subject, ".")
	verb, cid := listenerwire.CatchupVerb(tokens[3]), tokens[len(tokens)-1]
	head, exists := h.heads[cid]
	gone := !exists || head.Lost != "" || head.Status == listenerwire.CatchupStatusRetired
	// A change or a read of a gone head is refused retired or unknown; a tail check or a
	// registration is answered with the challenge of its state.
	var refusal *listenerwire.CatchupRefusal
	switch {
	case !exists || head.Lost != "":
		refusal = &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnknown}
	case head.Status == listenerwire.CatchupStatusRetired && verb != listenerwire.CatchupVerbRetire:
		retired := h.retired
		refusal = &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalRetired, RetirementSeq: &retired}
	}
	tail, at := h.r.writer.MailboxTail(), time.Now()
	switch verb {
	case listenerwire.CatchupVerbTail:
		if req, ok := decoded[listenerwire.CatchupTailRequest](h.t, msg); ok {
			ans := listenerwire.CatchupTailAnswer{RequestID: req.RequestID}
			if gone {
				ans.Challenge = &listenerwire.CatchupTailChallenge{ContextChallenge: native.ContextChallenge{Change: req.RequestID, Challenge: h.challengeOf(cid, head, exists)}}
			} else {
				reg := head.Registration
				selected, err := tailMailbox(testwait.Context(h.t), &bus.Client{Conn: h.r.operator.Conn()}, cid, h.r.writer.MailboxIdentity(), *reg.ContextRetirementPair, tail)
				if err != nil {
					h.t.Errorf("read the selected mailbox tail: %v", err)
					return
				}
				ans.Result = &listenerwire.CatchupTailResult{MailboxStreamID: h.r.writer.MailboxIdentity(), TailSeq: selected, TailAt: at, Registration: listenerwire.CatchupTailRegistration{
					Change: reg.ID, ContextRetirementPair: *reg.ContextRetirementPair, Watermark: reg.Watermark, AccountedSeq: reg.Watermark.Seq, AccountedAt: reg.Watermark.At,
				}}
			}
			respond(h.t, msg, ans)
		}
	case listenerwire.CatchupVerbCatchup:
		if req, ok := decoded[listenerwire.CatchupCatchupRequest](h.t, msg); ok {
			ans := listenerwire.CatchupCatchupAnswer{RequestID: req.RequestID, Refusal: refusal}
			if refusal == nil {
				cursor := req.MailboxSeq
				if cursor == nil {
					cursor = req.ReadSeq
				}
				selected, err := mailboxTail(testwait.Context(h.t), &bus.Client{Conn: h.r.operator.Conn()}, cid, req.MailboxSeq != nil, tail)
				if err != nil {
					h.t.Errorf("read the selected mailbox tail: %v", err)
					return
				}
				ans.Result = &listenerwire.CatchupFramesResult{MailboxStreamID: h.r.writer.MailboxIdentity(), TailSeq: max(selected, *cursor), TailAt: at, LastFrameSeq: *cursor}
			}
			respond(h.t, msg, ans)
		}
	case listenerwire.CatchupVerbRegister:
		if req, ok := decoded[listenerwire.CatchupRegisterRequest](h.t, msg); ok {
			if gone && req.Acknowledges == nil {
				body, err := native.EncodeContextChallenge(native.ContextChallenge{Change: req.Change, Challenge: h.challengeOf(cid, head, exists)})
				if err == nil {
					err = msg.Respond(body)
				}
				if err != nil {
					h.t.Errorf("answer %s: %v", msg.Subject, err)
				}
				return
			}
			if gone || head.Registration.ID != req.Change {
				head = h.registration(req.Change, req.Topics, native.TokenAnswer{Scope: req.Scope, ReadOnly: req.ReadOnly, Projects: req.Projects})
				h.heads[cid] = head
				delete(h.bindings, cid)
			}
			respond(h.t, msg, listenerwire.CatchupRegisterResult{
				Commit: *h.commit(head, req.Change), MailboxStreamID: h.r.writer.MailboxIdentity(),
				AccountedSeq: head.Registration.Watermark.Seq, AccountedAt: head.Registration.Watermark.At,
			})
		}
	case listenerwire.CatchupVerbFollow:
		if req, ok := decoded[listenerwire.CatchupFollowRequest](h.t, msg); ok {
			var commit *native.ContextCommitAnswer
			if refusal == nil {
				topics := followsOf(head.Follows)
				for _, topic := range req.Topics {
					if !slices.Contains(topics, topic) {
						topics = append(topics, topic)
					}
				}
				head = h.changed(head, req.Change, listenerwire.CatchupChangeFollow, topics)
				h.heads[cid] = head
				commit = h.commit(head, req.Change)
			}
			respondContext(h.t, msg, req.Change, commit, refusal)
		}
	case listenerwire.CatchupVerbRetire:
		if req, ok := decoded[listenerwire.CatchupRetireRequest](h.t, msg); ok {
			var commit *native.ContextCommitAnswer
			if refusal == nil {
				if head.Status != listenerwire.CatchupStatusRetired {
					head = h.changed(head, req.Change, listenerwire.CatchupChangeRetirement, followsOf(head.Follows))
					delete(h.bindings, cid)
					h.heads[cid] = head
				}
				commit = h.commit(head, req.Change)
			}
			respondContext(h.t, msg, req.Change, commit, refusal)
		}
	default:
		h.t.Errorf("the session sent %s, which no case here answers", msg.Subject)
	}
}

func respondContext(t *testing.T, msg *nats.Msg, change string, commit *native.ContextCommitAnswer, refusal *listenerwire.CatchupRefusal) {
	var body []byte
	var err error
	if refusal != nil {
		body, err = native.EncodeContextRefusal(*nativeRefusal(change, refusal))
	} else {
		body, err = native.EncodeContextCommitAnswer(*commit)
	}
	if err == nil {
		err = msg.Respond(body)
	}
	if err != nil {
		t.Errorf("answer %s: %v", msg.Subject, err)
	}
}

// libs-v-protocol-go, a whole-store recovery from accepted heads: the session holds two contexts,
// a scope change's old context, whose retirement the proxy holds back, and the new one, whose
// committed follow adds a topic. A restore marks both accepted heads lost, so every tail check is
// answered unknown. Each context reports exactly one context_unknown gap and registers again with
// the follows it holds: the new one at once, the old one once its held retirement is refused
// unknown, which it then sends again. Catches: a recovery that loses a held or committed follow,
// one that reports a context's gap twice, and an old context left with a lost head.
func TestLibsVProtocolEveryLostAcceptedHeadRegistersAgainWithItsHeldFollows(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	r.position()
	start := []string{liveSendSubject, liveFollowTopic}
	h := newHeadResponder(t, r, start)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	held := proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbRetire, r.ctx), "")
	tap := newWireTap()
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Topics = start
	})
	r.awaitView(s, "the first context's connect read", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	moved := r.moveTo(s, "DOCS")
	r.heldBack("the old context's retirement held back", held)
	r.until("the new context's registration and read", func() bool {
		v := r.views(s)[moved]
		return v.Registered && v.Held != "" && !v.Reading
	})
	if err := r.topicDone("the new context's follow", topicCall(func() error { return s.Follow(testwait.Context(t), moved, []string{extraTopic}) })); err != nil {
		t.Fatalf("Follow: %v", err)
	}
	h.lose(r.ctx, moved)
	r.clock.Advance(sessionPeriods.Heartbeat)
	// The old context, leaving with its retirement held, reports its gap once that retirement is
	// refused unknown and its tail check challenged; the new one reports at its heartbeat's
	// challenge.
	r.until("the new context's unknown tail answer taken", func() bool { return len(r.contextGaps()) >= 1 })
	held.Release()
	r.until("the old context retired and the new one registered again", func() bool {
		v := r.views(s)
		_, old := v[r.ctx]
		return !old && v[moved].Registered
	})
	if gaps := r.contextGaps(); len(gaps) != 2 || gaps[0].Kind != nativeclient.GapContextUnknown || gaps[1].Kind != nativeclient.GapContextUnknown {
		t.Fatalf("the host was shown context gaps %+v, want exactly one context_unknown for each context", gaps)
	}
	for cid, want := range map[string][]string{r.ctx: start, moved: {liveSendSubject, extraTopic}} {
		regs := registrations(t, tap, cid)
		// The new context's first registration meets its missing head's challenge, and the one that
		// acknowledges it registers the context; the registration again follows.
		if cid == moved && len(regs) > 1 {
			regs = regs[2:]
		}
		if len(regs) != 1 || !slices.Equal(sorted(regs[0].Topics...), sorted(want...)) {
			t.Fatalf("context %s registered again as %+v, want once with %q", cid, regs, want)
		}
	}
	for cid, head := range h.held() {
		if head.Lost != "" {
			t.Fatalf("context %s's head still carries lost: %+v", cid, head)
		}
	}
}

// libs-v-protocol-go, a retirement refused unknown for a retired head that carries lost: the old
// context of a scope change retires through a head a restore marked lost. While the session runs,
// its tail answers unknown, it reports exactly one context_unknown gap, which the host holds with no
// registration of the old context acknowledging a binding on the session's wire meanwhile, then
// registers again with its follows, acknowledging the challenge's binding under a new change id, and
// sends the same retirement again, which retires it; an ending session reports the refusal and
// registers nothing. Catches: a running session that takes the refusal as final, one that registers
// before its tail check or before its host's report succeeds, and an end that recovers.
func TestLibsVProtocolARetirementOfALostRetiredHeadRecoversOnlyWhileRunning(t *testing.T) {
	t.Parallel()
	for _, ending := range []bool{false, true} {
		t.Run(fmt.Sprintf("ending=%t", ending), func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, false)
			r.position()
			if !ending {
				r.host.reportHold = make(chan struct{})
			}
			h := newHeadResponder(t, r, []string{liveSendSubject})
			proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
			retire := serviceSubject(t, listenerwire.CatchupVerbRetire, r.ctx)
			held := proxy.Withhold(retire, "")
			tap := newWireTap()
			s := r.connected(proxy, tap)
			r.moveTo(s, "DOCS")
			r.heldBack("the old context's retirement held back", held)
			h.retireLost(r.ctx)
			var reports <-chan endResult
			if ending {
				reports = endOf(t, s)
				r.until("the end's retirement of the old context sent", func() bool { return len(sentOn(tap.carried.all(), retire)) >= 2 })
			}
			held.Release()
			if ending {
				report := endedWell(t, testwait.Receive(t, "the session's end", reports))
				var answer *native.ContextRefusal
				for _, rt := range report.Retirements {
					if rt.Context == r.ctx {
						answer = rt.Refusal
					}
				}
				if answer == nil || answer.Refused != native.ContextRefusalUnknown {
					t.Fatalf("the end reported %+v, want the old context's unknown refusal", report.Retirements)
				}
				if regs := registrations(t, tap, r.ctx); len(regs) != 0 {
					t.Fatalf("the ending session registered the old context as %+v", regs)
				}
				if gaps := r.contextGaps(); len(gaps) != 0 {
					t.Fatalf("the ending session showed context gaps %+v", gaps)
				}
				return
			}
			r.unregisteredWhileTheReportIsHeld(s, tap, r.ctx, func() bool {
				_, still := r.views(s)[r.ctx]
				return !still
			})
			r.until("the old context retired", func() bool {
				_, still := r.views(s)[r.ctx]
				return !still
			})
			sameChange(t, "retirement", retireAttempts(sentAs[listenerwire.CatchupRetireRequest](t, tap, retire)), 2)
			tailBeforeRegistration(t, tap, r.ctx, retire)
			if regs := registrations(t, tap, r.ctx); len(regs) != 1 || !slices.Equal(regs[0].Topics, []string{liveSendSubject}) {
				t.Fatalf("the old context registered again as %+v, want once with its follows", regs)
			}
			acknowledgedAnew(t, tap, r.ctx)
			if gaps := r.contextGaps(); len(gaps) != 1 || gaps[0].Kind != nativeclient.GapContextUnknown {
				t.Fatalf("the host was shown context gaps %+v, want exactly one context_unknown", gaps)
			}
			if head := h.held()[r.ctx]; head.Status != listenerwire.CatchupStatusRetired || head.Lost != "" {
				t.Fatalf("the old context's head is %+v, want its retirement after a registration without lost", head)
			}
		})
	}
}
