//go:build natslive

package fanouttest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// OwnerActor is the actor UID the owner stand-in names in each mark and end.
const OwnerActor = "actor-1"

// ErrNoAnswer is the owner stand-in's suspend of an N it is set never to ask again for, which drew
// no answer within its wait.
var ErrNoAnswer = errors.New("fanouttest: fan-out answered no mark of an N the owner never asks again for")

// AgentState is what the owner stand-in holds its agent in.
type AgentState int

const (
	// AgentAwake is an agent that runs: never frozen, left awake by a refusal, or resumed.
	AgentAwake AgentState = iota
	// AgentFrozen is an agent the owner froze once fan-out's answer showed every copy handled.
	AgentFrozen
)

func (s AgentState) String() string {
	if s == AgentFrozen {
		return "frozen"
	}
	return "awake"
}

// OwnerOptions are how the owner stand-in acts; the zero value is the defaults each field names.
type OwnerOptions struct {
	// AnswerWait is how long a mark waits for fan-out's answer before the owner asks again with the
	// same N; 0 for 10 seconds.
	AnswerWait time.Duration
	// NeverRetry are the Ns the owner never asks again for where no answer comes.
	NeverRetry []uint64
	// NeverResume keeps every agent the owner froze frozen, an end (m) answer notwithstanding.
	NeverResume bool
	// OldestBackup is the age of the oldest backup a restore admits: at a restore wake the owner
	// puts its last intent again for each session whose mark it ended within it; 0 for 72 hours,
	// the most a repair of envoy_session_marks alone admits.
	OldestBackup time.Duration
	// EndRetry is how long the owner waits before it puts again an end key a full
	// envoy_session_ends refused; 0 for one second.
	EndRetry time.Duration
	// Now is the owner's clock, which times each end; nil for time.Now.
	Now func() time.Time
	// Token is the owner the stand-in acts as, one of the rig's owners (RigConfig.Owners); "" for
	// nativeaccounts.RigOwner.
	Token string
}

// LaneRefusal is a message on the owner's lane that the owner took and acted on in no way: its
// sequence in ENVOY_NOTIFICATIONS, its Nats-Msg-Id and why.
type LaneRefusal struct {
	Seq    uint64
	MsgID  string
	Reason string
}

// EndPut is an end key the owner stored: its sequence in envoy_session_ends, and how many of its
// puts a full bucket refused first.
type EndPut struct {
	Seq         uint64
	RefusedFull int
}

// intent is the last thing the owner asked of a session: a mark at N, or, with end set, an end of
// that case at N.
type intent struct {
	end     string
	n       uint64
	binding uint64
}

// ownedSession is what the owner keeps of one session.
type ownedSession struct {
	agent   AgentState
	last    intent
	endedAt time.Time
	answers []native.MarkAnswer
	full    int
	wakes   int
}

// Owner stands in for an owner of the rig (INFRA-9380), nativeaccounts.RigOwner or one of
// RigConfig.Owners, in contract row 2's suspend order, in that owner's account
// (nativeaccounts.OwnerAccountOf): it publishes each mark on its mark subject under a fresh
// 32-hex publication id, the mark's one header, and puts each end of case (a) or (b) on its end key
// under a fresh one; and it reads its lane by pull through its own durable on ENVOY_NOTIFICATIONS
// (OwnerLaneConsumer), never a core subscription, refusing a message whose decoded headers carry a
// header of a direct get's answer, or whose Nats-Msg-Id is neither fan-out's lane message id
// (native.ParseLaneMsgID) nor the role service's envoy-roles:<kind>:<part>, as INFRA-9380's lane
// reader does on stock nats.go, whose pull gives no raw block.
type Owner struct {
	conn    *natsgo.Conn
	js      jetstream.JetStream
	options OwnerOptions
	token   string
	stop    context.Context
	halt    func()

	mu       sync.Mutex
	changed  chan struct{}
	sessions map[string]*ownedSession
	read     uint64
	refused  []LaneRefusal
	roles    []uint64
	received map[uint64]time.Time
}

// NewOwner is the owner stand-in on member, reading its lane, which a rig made with Options.Marks
// holds, until the test ends or Stop.
func NewOwner(t testing.TB, rig *Rig, member int, options OwnerOptions) *Owner {
	t.Helper()
	token, user := nativeaccounts.RigOwner, rig.Owner
	if options.Token != "" {
		if token, user = options.Token, rig.Owners[options.Token]; user.Public == "" {
			t.Fatalf("the rig holds no owner %q", options.Token)
		}
	}
	conn := rig.Connect(t, member, user)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open the owner's JetStream: %v", err)
	}
	stop, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	o := &Owner{conn: conn, js: js, options: options, token: token, stop: stop, changed: make(chan struct{}), sessions: map[string]*ownedSession{}, received: map[uint64]time.Time{}}
	lane, err := js.Consumer(testnats.Context(t), bus.Stream, OwnerLaneConsumer(token).Durable)
	if err != nil {
		t.Fatalf("read the owner's lane durable: %v", err)
	}
	consuming, err := lane.Consume(o.take)
	if err != nil {
		t.Fatalf("pull the owner's lane: %v", err)
	}
	var once sync.Once
	o.halt = func() {
		once.Do(func() {
			consuming.Stop()
			cancel()
			conn.Close()
		})
	}
	t.Cleanup(o.halt)
	return o
}

// Stop stops the owner as a stopped process does: it reads its lane no more, acknowledging nothing
// further, so its durable keeps each later message for the next owner (a NewOwner of the same
// token), and closes its connection.
func (o *Owner) Stop() { o.halt() }

// Conn is the owner's connection.
func (o *Owner) Conn() *natsgo.Conn { return o.conn }

func (o *Owner) now() time.Time {
	if o.options.Now != nil {
		return o.options.Now()
	}
	return time.Now()
}

// session is sid's state, made where the owner holds none; o.mu is held.
func (o *Owner) session(sid string) *ownedSession {
	s, ok := o.sessions[sid]
	if !ok {
		s = &ownedSession{}
		o.sessions[sid] = s
	}
	return s
}

// signal wakes every wait on the owner's state; o.mu is held.
func (o *Owner) signal() {
	close(o.changed)
	o.changed = make(chan struct{})
}

// Agent is the state the owner holds sid's agent in.
func (o *Owner) Agent(sid string) AgentState {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.session(sid).agent
}

// Wakes is how many wakes of sid the owner read on its lane.
func (o *Owner) Wakes(sid string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.session(sid).wakes
}

// WakeReceivedAt is when the owner first accepted the wake at seq, its sequence in
// ENVOY_NOTIFICATIONS, from its lane: false where it took no wake there, as for a message it refused,
// one of another kind, or one a stopped owner never read. A wake read again keeps its first receipt.
func (o *Owner) WakeReceivedAt(seq uint64) (time.Time, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	at, ok := o.received[seq]
	return at, ok
}

// EndsRefusedFull is how many puts of sid's end key a full envoy_session_ends refused.
func (o *Owner) EndsRefusedFull(sid string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.session(sid).full
}

// Refused are the lane messages the owner refused, in the order it read them.
func (o *Owner) Refused() []LaneRefusal {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.refused)
}

// RoleMessages are the sequences of the role service's lane messages the owner took.
func (o *Owner) RoleMessages() []uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.roles)
}

// AwaitRead waits until the owner has read and acknowledged its lane up to seq.
func (o *Owner) AwaitRead(t testing.TB, seq uint64) {
	t.Helper()
	testwait.Until(t, "the owner to read its lane to "+strconv.FormatUint(seq, 10), func() (uint64, bool) {
		o.mu.Lock()
		defer o.mu.Unlock()
		return o.read, o.read >= seq
	})
}

// publicationID is a fresh publication id: 128 random bits as 32 lowercase hexadecimal characters.
func publicationID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// Suspend is contract row 2's suspend order of sid's agent with a mark at n of binding: it publishes
// the mark under a fresh publication id and reads fan-out's answer to it, then freezes the agent
// once an applied answer shows each context handled up to its last copy below P, and otherwise asks
// again with the same N under a fresh id: after an applied answer with a copy unhandled, and where
// no answer comes within OwnerOptions.AnswerWait, unless n is one of OwnerOptions.NeverRetry
// (ErrNoAnswer). A refusal, a stale answer or an ended one leaves the agent awake, and Suspend
// returns it.
func (o *Owner) Suspend(ctx context.Context, sid string, binding, n uint64) (native.MarkAnswer, error) {
	o.mu.Lock()
	o.session(sid).last = intent{n: n, binding: binding}
	o.mu.Unlock()
	for {
		id, err := o.publishMark(ctx, sid, binding, n)
		if err != nil {
			return native.MarkAnswer{}, err
		}
		answer, answered, err := o.awaitAnswer(ctx, sid, n, id)
		switch {
		case err != nil:
			return native.MarkAnswer{}, err
		case !answered && slices.Contains(o.options.NeverRetry, n):
			return native.MarkAnswer{}, fmt.Errorf("%w: %s at N %d", ErrNoAnswer, sid, n)
		case !answered:
			continue
		case answer.Applied == nil:
			return answer, nil
		case handledAll(answer.Applied):
			o.mu.Lock()
			o.session(sid).agent = AgentFrozen
			o.signal()
			o.mu.Unlock()
			return answer, nil
		}
	}
}

// handledAll reports whether each context of applied is handled up to its last copy below P.
func handledAll(applied *native.MarkApplied) bool {
	for _, c := range applied.Contexts {
		if c.Handled < c.LastBelowP {
			return false
		}
	}
	return true
}

// publishMark publishes sid's mark at n of binding under a fresh publication id, its one header,
// and returns the id once ENVOY_NOTIFICATIONS stored it.
func (o *Owner) publishMark(ctx context.Context, sid string, binding, n uint64) (string, error) {
	id, err := publicationID()
	if err != nil {
		return "", err
	}
	subject, err := native.MarkSubject(o.token, sid)
	if err != nil {
		return "", err
	}
	body, err := native.EncodeMarkSource(native.MarkSource{Owner: o.token, Session: sid, PublicationID: id, Actor: OwnerActor, N: n, BindingGeneration: binding})
	if err != nil {
		return "", err
	}
	ack, err := o.js.PublishMsg(ctx, &natsgo.Msg{Subject: subject, Header: natsgo.Header{jetstream.MsgIDHeader: []string{id}}, Data: body})
	if err != nil {
		return "", fmt.Errorf("publish the mark of %s at N %d: %w", sid, n, err)
	}
	if ack.Stream != bus.Stream || ack.Duplicate {
		return "", fmt.Errorf("the mark of %s at N %d was stored in %s, duplicate %t", sid, n, ack.Stream, ack.Duplicate)
	}
	return id, nil
}

// awaitAnswer waits up to OwnerOptions.AnswerWait for fan-out's answer to sid's mark at n under the
// publication id id, reporting false where none came, and an error where ctx ended first.
func (o *Owner) awaitAnswer(ctx context.Context, sid string, n uint64, id string) (native.MarkAnswer, bool, error) {
	wait := cmpOr(o.options.AnswerWait, 10*time.Second)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		o.mu.Lock()
		for _, a := range o.session(sid).answers {
			if a.Echo.N == n && a.Echo.PublicationID == id {
				o.mu.Unlock()
				return a, true, nil
			}
		}
		changed := o.changed
		o.mu.Unlock()
		select {
		case <-changed:
		case <-timer.C:
			return native.MarkAnswer{}, false, nil
		case <-ctx.Done():
			return native.MarkAnswer{}, false, fmt.Errorf("the answer to the mark of %s at N %d: %w", sid, n, ctx.Err())
		}
	}
}

func cmpOr(d, otherwise time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return otherwise
}

// End ends sid's mark at n of binding with an end of kind, native.MarkEndCaseA or MarkEndCaseB, on
// its end key under a fresh publication id, and puts it again under another, OwnerOptions.EndRetry
// apart, while a full envoy_session_ends refuses it, until the stream stores it or ctx ends.
func (o *Owner) End(ctx context.Context, sid, kind string, binding, n uint64) (EndPut, error) {
	o.mu.Lock()
	s := o.session(sid)
	s.last, s.endedAt = intent{end: kind, n: n, binding: binding}, o.now()
	o.mu.Unlock()
	return o.putEnd(ctx, sid, intent{end: kind, n: n, binding: binding})
}

func (o *Owner) putEnd(ctx context.Context, sid string, end intent) (EndPut, error) {
	value, err := native.EncodeMarkEnd(native.MarkEnd{Kind: end.end, N: end.n, Actor: OwnerActor, BindingGeneration: end.binding})
	if err != nil {
		return EndPut{}, err
	}
	key, err := native.MarkEndKey(o.token, sid, false)
	if err != nil {
		return EndPut{}, err
	}
	var put EndPut
	for {
		id, err := publicationID()
		if err != nil {
			return put, err
		}
		ack, err := o.js.PublishMsg(ctx, &natsgo.Msg{Subject: "$KV." + native.EndsBucket + "." + key, Header: natsgo.Header{jetstream.MsgIDHeader: []string{id}}, Data: value})
		var apiErr *jetstream.APIError
		if !errors.As(err, &apiErr) || apiErr.ErrorCode != fullErrorCode || apiErr.Description != fullDescription {
			if err != nil {
				return put, fmt.Errorf("put the end of %s at N %d: %w", sid, end.n, err)
			}
			put.Seq = ack.Sequence
			return put, nil
		}
		put.RefusedFull++
		o.mu.Lock()
		o.session(sid).full++
		o.signal()
		o.mu.Unlock()
		select {
		case <-ctx.Done():
			return put, fmt.Errorf("put the end of %s at N %d after %d refusals of a full bucket: %w", sid, end.n, put.RefusedFull, ctx.Err())
		case <-time.After(cmpOr(o.options.EndRetry, time.Second)):
		}
	}
}

// The refusal of a write for room: nats-server's 10077 with its byte-limit description.
const (
	fullErrorCode   = 10077
	fullDescription = "maximum bytes exceeded"
)

// Restart puts the owner's last intent of each session again, as an owner does at its start: a mark
// at its N under a fresh publication id, or an end on its end key.
func (o *Owner) Restart(ctx context.Context) error {
	return o.putAgain(ctx, func(*ownedSession) bool { return true })
}

// putAgain puts again the last intent of each session that again holds.
func (o *Owner) putAgain(ctx context.Context, again func(*ownedSession) bool) error {
	o.mu.Lock()
	intents := map[string]intent{}
	for sid, s := range o.sessions {
		if again(s) {
			intents[sid] = s.last
		}
	}
	o.mu.Unlock()
	for sid, last := range intents {
		var err error
		if last.end != "" {
			_, err = o.putEnd(ctx, sid, last)
		} else if last.n > 0 {
			_, err = o.publishMark(ctx, sid, last.binding, last.n)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// directGetHeaders are the headers nats-server adds to a direct get's answer, which no lane message
// carries.
var directGetHeaders = []string{"Nats-Stream", "Nats-Subject", "Nats-Sequence", "Nats-Time-Stamp"}

// rolesMsgID is the role service's form of a lane message id, envoy-roles:<kind>:<part>.
var rolesMsgID = regexp.MustCompile(`^envoy-roles:[a-z_]+:[0-9a-f]{64}$`)

// take reads one message of the owner's lane, acts on it unless it refuses it, and acknowledges it.
func (o *Owner) take(msg jetstream.Msg) {
	// The wall clock, not o.now(): a receipt is measured against the server's stored times.
	receivedAt := time.Now()
	meta, err := msg.Metadata()
	if err != nil {
		return
	}
	header := msg.Headers()
	id := header.Get(jetstream.MsgIDHeader)
	refuse := func(reason string) {
		o.refused = append(o.refused, LaneRefusal{Seq: meta.Sequence.Stream, MsgID: id, Reason: reason})
	}
	o.mu.Lock()
	switch {
	case slices.ContainsFunc(directGetHeaders, func(h string) bool { return len(header[h]) > 0 }):
		refuse("a header of a direct get's answer")
	case rolesMsgID.MatchString(id):
		o.roles = append(o.roles, meta.Sequence.Stream)
	case strings.HasPrefix(id, native.FanoutMsgIDPrefix):
		kind, _, err := native.ParseLaneMsgID(id)
		if err != nil {
			refuse(err.Error())
			break
		}
		m, err := native.DecodeLaneMessage(msg.Data())
		if err != nil {
			refuse(err.Error())
			break
		}
		if reason := o.act(kind, m); reason != "" {
			refuse(reason)
		} else if _, ok := o.received[meta.Sequence.Stream]; !ok && m.MarkedMail != nil {
			o.received[meta.Sequence.Stream] = receivedAt
		}
	default:
		refuse("a Nats-Msg-Id of neither fan-out's nor the role service's form")
	}
	o.mu.Unlock()
	if err := msg.DoubleAck(o.stop); err != nil {
		return
	}
	o.mu.Lock()
	o.read = max(o.read, meta.Sequence.Stream)
	o.signal()
	o.mu.Unlock()
}

// act acts on m, a fan-out lane message whose id names kind, and returns why it refuses it, "" for
// none; o.mu is held.
func (o *Owner) act(kind string, m native.LaneMessage) string {
	switch {
	case m.MarkAnswer != nil && kind == native.LaneKindMarkAnswer:
		s := o.session(m.MarkAnswer.Session)
		s.answers = append(s.answers, *m.MarkAnswer)
	case m.EndAnswer != nil && kind == native.LaneKindEndAnswer:
		if m.EndAnswer.Echo.Case == native.MarkEndCaseM && !o.options.NeverResume {
			o.session(m.EndAnswer.Session).agent = AgentAwake
		}
	case m.MarkedMail != nil && kind == native.LaneKindMarkedMail:
		o.session(m.MarkedMail.Session).wakes++
	case m.MarksRestored != nil && kind == native.LaneKindMarksRestored:
		since := o.now().Add(-cmpOr(o.options.OldestBackup, 72*time.Hour))
		go func() {
			_ = o.putAgain(o.stop, func(s *ownedSession) bool { return !s.endedAt.IsZero() && !s.endedAt.Before(since) })
		}()
	default:
		return "a lane message of another kind than its Nats-Msg-Id names"
	}
	return ""
}
