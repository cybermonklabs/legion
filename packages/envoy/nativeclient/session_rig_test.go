package nativeclient_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/positions"
	"github.com/sjawhar/envoy/publish"
)

// The session rig starts a Session of session s1's context of scope "scope-o" (the machine rig's
// ctx) on a fake connection (fakeLink) and a fake clock that moves only when the test moves it,
// with a host that records each call (fakeHost). The test plays the catch-up service: it reads
// each request the session publishes and answers it on the request's reply subject, as the service
// does, and puts frames on the context's live subject.

// sessionPeriods are the machine's periods of the rig and of the live tests: a heartbeat no test
// reaches unless it moves the clock that far, a catch-up answer wait (R) and a role answer wait
// none reaches either, and the machine's Retry.
var sessionPeriods = nativeclient.Periods{Heartbeat: time.Hour, CatchupAnswer: 10 * time.Minute, Retry: time.Second, RoleAnswer: 10 * time.Second}

const (
	rigReconnect = 5 * time.Second
	rigPresence  = 30 * time.Minute
)

// recorded holds what a source adds, in order, and tells a wait of each addition.
type recorded[T any] struct {
	mu      sync.Mutex
	items   []T
	changed chan struct{}
}

func (r *recorded[T]) add(item T) {
	r.mu.Lock()
	r.items = append(r.items, item)
	changed := r.changed
	r.changed = nil
	r.mu.Unlock()
	if changed != nil {
		close(changed)
	}
}

func (r *recorded[T]) read() ([]T, <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.changed == nil {
		r.changed = make(chan struct{})
	}
	return slices.Clone(r.items), r.changed
}

func (r *recorded[T]) all() []T {
	items, _ := r.read()
	return items
}

// awaitRecorded waits until match finds what it looks for among the items of r, and returns it.
func awaitRecorded[T, V any](t *testing.T, what string, r *recorded[T], match func([]T) (V, bool)) V {
	t.Helper()
	return testwait.UntilChanged(t, what, func() (V, bool, <-chan struct{}) {
		items, changed := r.read()
		found, ok := match(items)
		return found, ok, changed
	})
}

// fakeBucket is the positions bucket the rig's connections share: the context's key, its value
// and revision, how many stores it took, and each read and write the session sent it, in order.
type fakeBucket struct {
	mu       sync.Mutex
	value    []byte
	revision uint64
	stores   int
	// ops is each read ("read") and each write ("write at <revision>") in the order they came.
	ops []string
	// loseAnswer makes the next store an outage of a store that took: the value is stored, and the
	// answer the writer gets is lost.
	loseAnswer bool
	staleReads []nativeclient.PositionRead
	writes     []native.NativePosition
}

// put stores p as another writer would, whatever revision the key holds, and returns the new one.
func (b *fakeBucket) put(t *testing.T, p native.NativePosition) uint64 {
	t.Helper()
	value, err := native.EncodeNativePosition(p)
	if err != nil {
		t.Fatalf("encode a position: %v", err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revision++
	b.value = value
	return b.revision
}

// held is the position the key holds, its revision and the stores it took.
func (b *fakeBucket) held(t *testing.T) (native.NativePosition, uint64, int) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	p, err := native.DecodeNativePosition(b.value)
	if err != nil {
		t.Fatalf("the bucket holds no position: %v", err)
	}
	return p, b.revision, b.stores
}

// taken is each read and write the bucket took so far, in order (fakeBucket.ops).
func (b *fakeBucket) taken() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.ops)
}

func (b *fakeBucket) read() nativeclient.PositionRead {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ops = append(b.ops, "read")
	if len(b.staleReads) > 0 {
		read := b.staleReads[0]
		b.staleReads = b.staleReads[1:]
		return read
	}
	if b.value == nil {
		return nativeclient.PositionRead{Revision: b.revision}
	}
	p, err := native.DecodeNativePosition(b.value)
	if err != nil {
		panic(err)
	}
	return nativeclient.PositionRead{Position: &p, Value: slices.Clone(b.value), Revision: b.revision}
}

// write is a compare-and-set of p on revision, as the stream answers one: a conflict, wrapping
// jetstream.ErrKeyRevisionMismatch as positions.UpdateNative's refusal does, unless revision is
// the key's.
func (b *fakeBucket) write(p native.NativePosition, revision uint64) (uint64, error) {
	value, err := native.EncodeNativePosition(p)
	if err != nil {
		return 0, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ops = append(b.ops, fmt.Sprintf("write at %d", revision))
	b.writes = append(b.writes, p)
	if revision != b.revision {
		return 0, fmt.Errorf("write at revision %d, the key at %d: %w", revision, b.revision, jetstream.ErrKeyRevisionMismatch)
	}
	b.revision++
	b.value = value
	b.stores++
	if b.loseAnswer {
		b.loseAnswer = false
		return 0, &positions.Outage{Op: fmt.Sprintf("write at revision %d", revision), Err: errors.New("the store's answer was lost")}
	}
	return b.revision, nil
}

// fakeLink is one connection the rig's dial made.
type fakeLink struct {
	rig      *sessionRig
	cid      string
	lostFunc func()
	in       chan *nats.Msg
	closed   chan struct{}
	once     sync.Once

	mu       sync.Mutex
	bucket   *fakeBucket
	subjects []string
}

func (l *fakeLink) Subscribe(_ context.Context, subjects []string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.subjects = append(l.subjects, subjects...)
	return nil
}

// subscribed is every subject the link subscribed, in order.
func (l *fakeLink) subscribed() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.subjects)
}

func (l *fakeLink) Forward(deliver func(*nats.Msg) bool) {
	for {
		select {
		case msg := <-l.in:
			if !deliver(msg) {
				return
			}
		case <-l.closed:
			return
		}
	}
}

func (l *fakeLink) DrainBarrier(ctx context.Context, marker *nats.Msg) error {
	select {
	case l.in <- marker:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-l.closed:
		return nats.ErrConnectionClosed
	}
}

func (l *fakeLink) Publish(msg *nats.Msg) error {
	select {
	case <-l.closed:
		l.rig.afterClose.add(published{link: l, msg: msg})
		return nats.ErrConnectionClosed
	default:
	}
	l.rig.published.add(published{link: l, msg: msg})
	return nil
}

// serviceCall is one request the session made through a link's request mux (Link.Request): its
// subject and body, and where the test answers it.
type serviceCall struct {
	subject string
	data    []byte
	answer  chan []byte
}

func (l *fakeLink) Request(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	call := &serviceCall{subject: subject, data: data, answer: make(chan []byte, 1)}
	l.rig.requests.add(call)
	select {
	case answer := <-call.answer:
		return &nats.Msg{Subject: "reply", Data: answer}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-l.closed:
		return nil, nats.ErrConnectionClosed
	}
}

// storeCall is one send the session stored (Link.Store).
type storeCall struct {
	subject, msgID string
	body           []byte
}

// Store records the send and answers as the rig's storeAnswer says, ResultStored at the store's
// count where it is nil.
func (l *fakeLink) Store(_ context.Context, subject, msgID string, body []byte) (publish.Stored, error) {
	call := storeCall{subject: subject, msgID: msgID, body: body}
	l.rig.stores.add(call)
	l.rig.mu.Lock()
	answer := l.rig.storeAnswer
	l.rig.mu.Unlock()
	if answer != nil {
		return answer(call)
	}
	return publish.Stored{Result: publish.ResultStored, Sequence: uint64(len(l.rig.stores.all()))}, nil
}

func (l *fakeLink) MaxPayload() int64 {
	return rigMaxPayload
}

func (l *fakeLink) positionBucket() *fakeBucket {
	if l.bucket != nil {
		return l.bucket
	}
	if l.cid == l.rig.ctx {
		return l.rig.bucket
	}
	l.rig.mu.Lock()
	defer l.rig.mu.Unlock()
	if l.rig.buckets == nil {
		l.rig.buckets = map[string]*fakeBucket{}
	}
	b := l.rig.buckets[l.cid]
	if b == nil {
		b = &fakeBucket{}
		l.rig.buckets[l.cid] = b
	}
	return b
}

func (l *fakeLink) ReadPosition(context.Context) (nativeclient.PositionRead, error) {
	return l.positionBucket().read(), nil
}

func (l *fakeLink) WritePosition(_ context.Context, p native.NativePosition, revision uint64) (uint64, error) {
	return l.positionBucket().write(p, revision)
}

func (l *fakeLink) WritePresence(_ context.Context, p native.Presence) error {
	l.rig.presence.add(p)
	return nil
}

func (l *fakeLink) Close() {
	l.once.Do(func() { close(l.closed) })
}

// drop closes the connection as a server that went away does, and tells the session.
func (l *fakeLink) drop() {
	l.Close()
	l.lostFunc()
}

// isClosed says the session closed the link.
func (l *fakeLink) isClosed() bool {
	select {
	case <-l.closed:
		return true
	default:
		return false
	}
}

// published is one message the session published, and the link it went on.
type published struct {
	link *fakeLink
	msg  *nats.Msg
}

// hostCall is one call of the host: a copy, a gap or a control.
type hostCall struct {
	copy    *nativeclient.Copy
	gap     *nativeclient.Gap
	control *nativeclient.AgentStreamControl
	newer   *nativeclient.NewerFormatCopy
}

// hostQuestion is one question the host was asked over a missing head, and its answer, or none
// (silent).
type hostQuestion struct {
	session, context string
	seen             *time.Time
	isNew            bool
	silent           bool
}

// hostWithheld is one count of withheld copies the host was told.
type hostWithheld struct {
	session, context string
	count            uint64
}

// fakeHost records each call and answers HostApplied, and a request control with answer. With
// hold set, Handle returns only once hold closes, whatever its context does: a host slow to return,
// which holds the session's teardown. With reportHold set, a report of a challenge, a gap that
// names a record key, returns HostApplied only once reportHold closes, and no answer once its ctx
// ends first: a host slow to answer the report. It answers the question over a missing head by the
// contexts whose registration it began before this session's, as for each context a test gives a
// position (begin): known for one of them, new for any other; the first silent questions it leaves
// unanswered until their ctx ends, and records as no answer.
type fakeHost struct {
	calls      *recorded[hostCall]
	questions  *recorded[hostQuestion]
	withheld   *recorded[hostWithheld]
	answer     []byte
	hold       chan struct{}
	reportHold chan struct{}

	mu             sync.Mutex
	begun          map[string]bool
	silent         int
	handle         func(context.Context, nativeclient.Copy) (nativeclient.HostOutcome, error)
	report         func(context.Context, nativeclient.Gap) (nativeclient.HostOutcome, error)
	question       func(context.Context, string, string, *time.Time) (bool, error)
	lanes          map[string]*fakeHostLane
	violations     []string
	defaultMailbox string
}

func newFakeHost() *fakeHost {
	return &fakeHost{calls: &recorded[hostCall]{}, questions: &recorded[hostQuestion]{}, withheld: &recorded[hostWithheld]{}, begun: map[string]bool{}}
}

type fakeHostLane struct {
	handling   bool
	reporting  bool
	recovering bool
}

func (h *fakeHost) enterLane(mailbox string, report bool) func() {
	h.mu.Lock()
	if mailbox == "" {
		mailbox = h.defaultMailbox
	}
	if h.lanes == nil {
		h.lanes = map[string]*fakeHostLane{}
	}
	lane := h.lanes[mailbox]
	if lane == nil {
		lane = &fakeHostLane{}
		h.lanes[mailbox] = lane
	}
	if lane.reporting || lane.handling && (!report || !lane.recovering) {
		h.violations = append(h.violations, fmt.Sprintf("Handle/ReportGap overlap on %s (report %t, recovery %t)", mailbox, report, lane.recovering))
	}
	if report {
		lane.reporting = true
	} else {
		lane.handling = true
	}
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if report {
			lane.reporting = false
		} else {
			lane.handling = false
		}
	}
}

func (h *fakeHost) withUnfollowRecovery(mailbox string, call func() error) error {
	h.mu.Lock()
	lane := h.lanes[mailbox]
	if lane == nil || !lane.handling {
		h.mu.Unlock()
		return errors.New("unfollow recovery outside Handle")
	}
	lane.recovering = true
	h.mu.Unlock()
	defer func() { h.mu.Lock(); lane.recovering = false; h.mu.Unlock() }()
	return call()
}

// begin records that the host began the registration of context ctx.
func (h *fakeHost) begin(ctx string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.begun[ctx] = true
}

// isBegun says whether the host began the registration of context ctx.
func (h *fakeHost) isBegun(ctx string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.begun[ctx]
}

func (h *fakeHost) Handle(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, error) {
	defer h.enterLane(c.MailboxSubject, false)()
	h.calls.add(hostCall{copy: &c})
	if h.handle != nil {
		return h.handle(ctx, c)
	}
	if h.hold != nil {
		<-h.hold
	}
	return nativeclient.HostApplied, nil
}

func (h *fakeHost) ReportGap(ctx context.Context, g nativeclient.Gap) (nativeclient.HostOutcome, error) {
	mailbox := g.MailboxSubject
	if g.Context != "" {
		mailbox, _ = native.SessionMailboxSubject(session, g.Context)
	}
	defer h.enterLane(mailbox, true)()
	h.calls.add(hostCall{gap: &g})
	if h.report != nil {
		return h.report(ctx, g)
	}
	if h.reportHold != nil && g.RecordKey != "" {
		select {
		case <-h.reportHold:
		case <-ctx.Done():
			return nativeclient.HostWait, ctx.Err()
		}
	}
	return nativeclient.HostApplied, nil
}

func (h *fakeHost) ContextIsNew(ctx context.Context, session, cid string, seen *time.Time) (bool, error) {
	if h.question != nil {
		return h.question(ctx, session, cid, seen)
	}
	h.mu.Lock()
	if h.silent > 0 {
		h.silent--
		h.mu.Unlock()
		h.questions.add(hostQuestion{session: session, context: cid, seen: seen, silent: true})
		<-ctx.Done()
		return false, ctx.Err()
	}
	isNew := !h.begun[cid]
	h.mu.Unlock()
	h.questions.add(hostQuestion{session: session, context: cid, seen: seen, isNew: isNew})
	return isNew, nil
}

func (h *fakeHost) WithheldCopies(_ context.Context, session, ctx string, count uint64) error {
	h.withheld.add(hostWithheld{session: session, context: ctx, count: count})
	return nil
}

func (h *fakeHost) WaitsForNewerReader(_ context.Context, c nativeclient.NewerFormatCopy) error {
	h.calls.add(hostCall{newer: &c})
	return nil
}

func (h *fakeHost) AgentStream(_ context.Context, c nativeclient.AgentStreamControl) ([]byte, error) {
	h.calls.add(hostCall{control: &c})
	return h.answer, nil
}

// rigMaxPayload is the largest message the rig's server takes from a connection.
const rigMaxPayload = 4096

// sessionRig is one session on fake connections.
type sessionRig struct {
	t         *testing.T
	clock     *clocktest.Fake
	bucket    *fakeBucket
	host      *fakeHost
	counts    *recorded[nativeclient.Count]
	published *recorded[published]
	// afterClose holds each message the session asked a closed link to publish, which the link
	// refused.
	afterClose *recorded[published]
	presence   *recorded[native.Presence]
	links      *recorded[*fakeLink]
	requests   *recorded[*serviceCall]
	stores     *recorded[storeCall]
	s          *nativeclient.Session

	// mu guards storeAnswer, how each store is answered, ResultStored where it is nil.
	mu          sync.Mutex
	buckets     map[string]*fakeBucket
	storeAnswer func(storeCall) (publish.Stored, error)

	ctx, mailbox, live, replyPrefix string
}

// rigToken is the token answer whose context is the machine rig's ctx.
var rigToken = native.TokenAnswer{AdmissionProfile: "native", AdmissionProfileVersion: "1", Scope: "scope-o", Projects: []string{"INFRA"}}

// startSessionRig starts a session whose context's key holds position (none for nil) at
// revision 7, its activation point behind it, with configure's changes to its config.
func startSessionRig(t *testing.T, position *native.NativePosition, configure func(*nativeclient.SessionConfig)) *sessionRig {
	t.Helper()
	return startPreparedSessionRig(t, position, configure, nil)
}

func startPreparedSessionRig(t *testing.T, position *native.NativePosition, configure func(*nativeclient.SessionConfig), prepare func(*sessionRig)) *sessionRig {
	t.Helper()
	r := &sessionRig{
		t:          t,
		clock:      clocktest.New(t0),
		bucket:     &fakeBucket{revision: 6},
		host:       newFakeHost(),
		counts:     &recorded[nativeclient.Count]{},
		published:  &recorded[published]{},
		afterClose: &recorded[published]{},
		presence:   &recorded[native.Presence]{},
		links:      &recorded[*fakeLink]{},
		requests:   &recorded[*serviceCall]{},
		buckets:    map[string]*fakeBucket{},
		stores:     &recorded[storeCall]{},
	}
	if position != nil {
		r.bucket.put(t, *position)
	}
	r.buckets[contextID(t, "scope-o")] = r.bucket
	r.ctx = contextID(t, "scope-o")
	r.mailbox = mailboxOf(t, r.ctx)
	r.host.defaultMailbox = r.mailbox
	if position != nil {
		r.host.begin(r.ctx)
	}
	var err error
	if r.live, err = native.SessionLiveSubject(session, r.ctx); err != nil {
		t.Fatal(err)
	}
	if r.replyPrefix, err = native.SessionReplyPrefix(session, r.ctx); err != nil {
		t.Fatal(err)
	}
	if prepare != nil {
		prepare(r)
	}
	cfg := nativeclient.SessionConfig{
		Session:         session,
		Token:           rigToken,
		Topics:          []string{originTopic},
		Activated:       true,
		Host:            r.host,
		Presence:        native.Presence{ClientInstanceID: "instance-1", Plugin: "rig", PluginVersion: "1"},
		Periods:         sessionPeriods,
		PresencePeriod:  rigPresence,
		ReconnectPeriod: rigReconnect,
		OnCount:         r.counts.add,
	}
	if configure != nil {
		configure(&cfg)
	}
	r.s, err = nativeclient.StartWith(testwait.Context(t), cfg, r.clock, func(_ context.Context, cid string, lost func(), _ func(error)) (nativeclient.Link, error) {
		l := &fakeLink{rig: r, cid: cid, lostFunc: lost, in: make(chan *nats.Msg, 64), closed: make(chan struct{})}
		r.mu.Lock()
		b := r.buckets[cid]
		if b == nil {
			b = &fakeBucket{}
			r.buckets[cid] = b
		}
		l.bucket = b
		r.mu.Unlock()
		r.links.add(l)
		return l, nil
	})
	if err != nil {
		t.Fatalf("start the session: %v", err)
	}
	t.Cleanup(func() {
		_ = r.s.Close()
		r.host.mu.Lock()
		defer r.host.mu.Unlock()
		for _, violation := range r.host.violations {
			t.Error(violation)
		}
	})
	return r
}

// link is the session's newest connection.
func (r *sessionRig) link() *fakeLink {
	r.t.Helper()
	links := r.links.all()
	if len(links) == 0 {
		r.t.Fatal("the session dialled no connection")
	}
	return links[len(links)-1]
}

// inject puts msg on the session's newest connection, as the server delivers it.
func (r *sessionRig) inject(msg *nats.Msg) {
	r.t.Helper()
	select {
	case r.link().in <- msg:
	default:
		r.t.Fatal("the fake connection's buffer is full")
	}
}

// requestOf waits for the nth (from 1) request the session publishes on verb's subject.
func (r *sessionRig) requestOf(verb listenerwire.CatchupVerb, nth int) published {
	r.t.Helper()
	subject, err := native.SessionServiceSubject(string(verb), session, r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.publishedOn(subject, nth)
}

// publishedOn waits for the nth (from 1) message the session publishes on subject.
func (r *sessionRig) publishedOn(subject string, nth int) published {
	r.t.Helper()
	return awaitRecorded(r.t, fmt.Sprintf("publish %d on %s", nth, subject), r.published, func(all []published) (published, bool) {
		n := 0
		for _, p := range all {
			if p.msg.Subject == subject {
				if n++; n == nth {
					return p, true
				}
			}
		}
		return published{}, false
	})
}

// countOf waits for the nth (from 1) count of reason, and returns it.
func (r *sessionRig) countOf(reason string, nth int) nativeclient.Count {
	r.t.Helper()
	return awaitCount(r.t, r.counts, reason, nth)
}

// awaitCount waits for the nth (from 1) count of reason among counts, and returns it.
func awaitCount(t *testing.T, counts *recorded[nativeclient.Count], reason string, nth int) nativeclient.Count {
	t.Helper()
	return awaitRecorded(t, fmt.Sprintf("count %d of %s", nth, reason), counts, func(all []nativeclient.Count) (nativeclient.Count, bool) {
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

// endResult is what one EndSession returned.
type endResult struct {
	report nativeclient.EndReport
	err    error
}

// endOf ends session s on a goroutine of its own, and returns where its result comes: the
// goroutine reports to no t, so it may outlive a test that fails first.
func endOf(t *testing.T, s *nativeclient.Session) <-chan endResult {
	results := make(chan endResult, 1)
	go func() {
		report, err := s.EndSession(testwait.Context(t))
		results <- endResult{report, err}
	}()
	return results
}

// endedWell is the report of an EndSession that returned got, failing t when it returned an error.
func endedWell(t *testing.T, got endResult) nativeclient.EndReport {
	t.Helper()
	if got.err != nil {
		t.Fatalf("EndSession: %v", got.err)
	}
	return got.report
}

// countsOf is how many counts of reason the session made so far.
func (r *sessionRig) countsOf(reason string) int {
	n := 0
	for _, c := range r.counts.all() {
		if c.Reason == reason {
			n++
		}
	}
	return n
}

// hostCall waits for the host's nth (from 1) call.
func (r *sessionRig) hostCall(nth int) hostCall {
	r.t.Helper()
	return awaitRecorded(r.t, fmt.Sprintf("host call %d", nth), r.host.calls, func(all []hostCall) (hostCall, bool) {
		if len(all) >= nth {
			return all[nth-1], true
		}
		return hostCall{}, false
	})
}

// answerOn puts body, encoded by encode, on the reply subject of request p, on the connection p
// went out on, as the server delivers a reply.
func answerOn[T any](r *sessionRig, p published, body T, encode func(T) ([]byte, error)) {
	r.t.Helper()
	data, err := encode(body)
	if err != nil {
		r.t.Fatalf("encode an answer: %v", err)
	}
	select {
	case p.link.in <- &nats.Msg{Subject: p.msg.Reply, Data: data}:
	default:
		r.t.Fatal("the fake connection's buffer is full")
	}
}

// tailRequest is the request id of tail request p.
func (r *sessionRig) tailRequest(p published) string {
	r.t.Helper()
	req, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailRequest](p.msg.Data)
	if err != nil {
		r.t.Fatalf("the tail request does not decode: %v", err)
	}
	return req.RequestID
}

// catchupRequest is catch-up request p as it decodes.
func (r *sessionRig) catchupRequest(p published) listenerwire.CatchupCatchupRequest {
	r.t.Helper()
	req, err := listenerwire.DecodeCatchup[listenerwire.CatchupCatchupRequest](p.msg.Data)
	if err != nil {
		r.t.Fatalf("the catch-up request does not decode: %v", err)
	}
	return req
}

// answerTail answers tail request p: stream at tail, at the clock's moment.
func (r *sessionRig) answerTail(p published, tail uint64) {
	r.t.Helper()
	answerOn(r, p, listenerwire.CatchupTailAnswer{
		RequestID: r.tailRequest(p),
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: streamA, TailSeq: tail, TailAt: r.clock.Now(), Registration: tailRegistration(streamA, r.clock.Now())},
	}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
}

// frame puts msg on the context's live subject.
func (r *sessionRig) frame(msg message) {
	r.t.Helper()
	r.inject(&nats.Msg{Subject: r.live, Header: nats.Header(msg.header), Data: msg.data})
}

// read answers catch-up request p by sending a frame for each copy of seqs, in the request's
// chain, then the answer, which names tail.
func (r *sessionRig) read(p published, tail uint64, seqs ...uint64) {
	r.t.Helper()
	req := r.catchupRequest(p)
	last := *req.MailboxSeq
	for _, seq := range seqs {
		r.frame(serviceFrame(r.t, copyHeader(r.t, r.mailbox, streamA, seq), r.mailbox, seq, streamA, req.RequestID, last, envelopeBody(r.t, seq)))
		last = seq
	}
	answerOn(r, p, listenerwire.CatchupCatchupAnswer{
		RequestID: req.RequestID,
		Result:    &listenerwire.CatchupFramesResult{MailboxStreamID: streamA, TailSeq: tail, TailAt: r.clock.Now(), LastFrameSeq: last},
	}, listenerwire.EncodeCatchup[listenerwire.CatchupCatchupAnswer])
}

// connect answers the session's first tail request with streamA at tail, and its catch-up read
// with a frame of each copy of seqs; it returns once the host has had each of those copies.
func (r *sessionRig) connect(tail uint64, seqs ...uint64) {
	r.t.Helper()
	r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), tail)
	r.read(r.requestOf(listenerwire.CatchupVerbCatchup, 1), tail, seqs...)
	for i := range seqs {
		r.hostCall(i + 1)
	}
}

// readDone waits until the session holds the stream's identity and reads nothing.
func (r *sessionRig) readDone() {
	r.t.Helper()
	testwait.Until(r.t, "the session to finish its read", func() (nativeclient.ContextView, bool) {
		v, err := r.s.View(testwait.Context(r.t))
		if err != nil {
			r.t.Fatalf("the session's view: %v", err)
		}
		return v, v.Held != "" && !v.Reading
	})
}

// positionAtLeast waits until the bucket holds a position at mailbox_seq seq or above, and returns
// it with its revision and the stores the bucket took.
func (r *sessionRig) positionAtLeast(seq uint64) (native.NativePosition, uint64, int) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("the bucket to hold a position at mailbox_seq %d", seq), func() bool {
		p, _, _ := r.bucket.held(r.t)
		return p.MailboxSeq >= seq
	})
	return r.bucket.held(r.t)
}

// replyToken is the token of reply subject reply, under the context's reply prefix.
func (r *sessionRig) replyToken(reply string) string {
	r.t.Helper()
	token, ok := strings.CutPrefix(reply, r.replyPrefix+".")
	if !ok || len(token) != 32 || strings.Trim(token, "0123456789abcdef") != "" {
		r.t.Fatalf("the reply subject %q is no 32-hex token under the context's reply prefix %s", reply, r.replyPrefix)
	}
	return token
}

// controlSubject is the session's agent-stream control subject.
func controlSubject() string {
	return contracts.AgentStreamControlSubject(session)
}
