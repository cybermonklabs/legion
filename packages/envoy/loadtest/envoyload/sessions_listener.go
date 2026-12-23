package envoyload

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

// ListenerSessions is the session driver on the listener (README.md, "The session driver"): each
// simulated session has its own NATS connection and its assigned listener. It subscribes its relay
// subject (bus.DeliverSubject) before it registers, as the pi plugin does, registers through
// loadtest/listenerclient with consumer delivery and its resume point, and registers again once
// its interval passed with no registration. It reads each relay frame with
// listenerclient.ReadRelayFrame, answers it with the word its policy draws from the run's seed
// (listenerclient.Reply), and records the frame, its answer and its gap notice (GapTracker). A
// session stops as a client's stop does: it hands back each role it holds, then deletes its
// session, each naming its client instance, and records each answer (StopTranscript). Every
// listener route it calls is listenerclient's.
type ListenerSessions struct {
	cfg    ListenerSessionsConfig
	now    func() time.Time
	base   context.Context
	cancel context.CancelFunc
	// A metric cut must wait until completed requests are in the ledger and keep later requests
	// outside its read window.
	registrationGate sync.RWMutex

	mu       sync.Mutex
	closed   bool
	sessions map[string]*listenerSession
	// starting holds the ids of the sessions StartSession is opening, not yet running.
	starting      map[string]bool
	frames        []FrameTranscript
	registrations []RegistrationTranscript
	stops         []StopTranscript
	// endedNotices is the gap notices of the sessions that stopped, by id, since the record period
	// began (ResetRecords).
	endedNotices map[string]int
	// gapBaseline is the gap notices each running session had read when the record period began,
	// by id: GapNotices counts a running session's notices from it.
	gapBaseline map[string]int
	// admit is the frame admission filter (SetFrameAdmission), nil for none, and rejected is the
	// frames it rejected since it was set (RejectedFrames).
	admit    atomic.Pointer[func(FrameIdentity) bool]
	rejected []RejectedFrame
	// arrivals is each relay frame a session's subscription received since the driver was made,
	// where the config asks for them (RecordArrivals); ResetRecords keeps them.
	arrivals []RelayFrameArrival
	// ledger is the driver's registration and role ledger, where the config asks for it
	// (observed); ResetRecords keeps it.
	ledger *sessionLedger
	// connectionGaps is each gap the sessions' connections reported (ConnectionGap), and relays each
	// relay subscription the driver opened, in order, where the config asks for them (observed);
	// ResetRecords keeps both.
	connectionGaps []ConnectionGap
	relays         []sessionRelay
}

// sessionRelay is one relay subscription the driver opened, and its session.
type sessionRelay struct {
	sessionID string
	sub       *nats.Subscription
}

// FrameIdentity is the stored identity of one relay frame as the driver reads it
// (listenerclient.ReadRelayFrame): the session it reached, its stored message's stream and stream
// sequence, how many times the consumer has delivered it, and its reply subject.
type FrameIdentity struct {
	SessionID string `json:"session_id"`
	StreamID  string `json:"stream_id"`
	StreamSeq uint64 `json:"stream_seq"`
	Delivered int    `json:"delivered"`
	Reply     string `json:"reply_subject"`
}

// RejectedFrame is one relay frame the admission filter rejected: its identity, the subject and
// storage time its Envoy-Subject and Envoy-Stored-At headers carry (listenerclient.ReadRelayFrame),
// and when the driver rejected it. A frame that lacks either header, or carries it in a form it
// cannot be read in, keeps no value for it: an empty subject and no stored_at.
type RejectedFrame struct {
	FrameIdentity
	Subject  string    `json:"subject"`
	StoredAt time.Time `json:"stored_at,omitzero"`
	At       time.Time `json:"at"`
}

// RelayFrameArrival is one relay frame as a session's own subscription on its relay subject
// received it, before the session's answer policy, the admission filter or an absent session's
// drop applied: the session, when it arrived, and the frame's Envoy-* headers
// (listenerclient.ReadRelayFrame).
type RelayFrameArrival struct {
	SessionID string
	ArrivedAt time.Time
	Subject   string
	StreamID  string
	StreamSeq uint64
	Delivered int
	StoredAt  time.Time
	Gap       bool
}

// ListenerSessionsConfig is what ListenerSessions needs: how a session connects to NATS, with its
// own credentials; the listeners a session can be assigned to, by instance; the run's seed, from
// which each session draws its answers on a stream of its own; the clock its transcripts read,
// nil for time.Now; whether it keeps each relay frame's arrival (Arrivals); and whether it keeps
// the records only a run whose observers read the record so far needs (observed): its
// registration and role ledger (driverLedger) and its connections' gaps (connectionGapRecords).
type ListenerSessionsConfig struct {
	Connect        func(sessionID string) (*nats.Conn, error)
	Listeners      map[string]*listenerclient.Client
	Seed           int64
	Now            func() time.Time
	RecordArrivals bool
	observed       bool
}

var _ Sessions = (*ListenerSessions)(nil)

// listenerSession is one running simulated session.
type listenerSession struct {
	id       string
	listener string
	client   *listenerclient.Client
	epoch    string
	// instance is the session's client instance id, the process its registrations, role claims,
	// role hand-backs and session delete name. It is minted at the session's start, as a client
	// mints its own at its start, and a move keeps it: the same process registers elsewhere.
	instance string
	conn     *nats.Conn
	// Keep the offered identity on the session so heartbeats and moved connections send it.
	plugin        string
	pluginVersion string
	// cancel ends the session's run: its registrations and a slow answer's wait, which ended
	// reports. done is closed when its registration loop has returned.
	cancel context.CancelFunc
	ended  <-chan struct{}
	done   chan struct{}
	// wake has the registration loop wait anew, once SetRegistrationInterval changed interval.
	wake chan struct{}
	// turn holds one token while a registration after the session's start runs: its keep-alive,
	// or a topic change with its registration (takeTurn). The plugin makes one registration at a
	// time, so the two never overlap: the listener takes them in the order the session made them,
	// and a keep-alive names the topics of the session's last registration.
	turn chan struct{}

	mu sync.Mutex
	// interval is how long the session goes with no registration before it registers on its own.
	interval time.Duration
	// lastRegistered is when the session's last registration got an answer, by any path: its
	// start, FollowTopics, a move, or its own.
	lastRegistered time.Time
	rng            *rand.Rand
	policy         AnswerPolicy
	topics         []string
	// roles is each role the session claimed (BindRole), in the order it claimed them, which its
	// stop hands back.
	roles []string
	// streamID and written are the session's resume point: the stream, and the last sequence it
	// answered done or its consumer's floor.
	streamID   string
	written    uint64
	lastAnswer time.Time
	gaps       GapTracker
	// disconnected retains the resume state between a connection's close and
	// its replacement. The serial event driver owns connection transitions.
	disconnected bool
	frameReads   sync.WaitGroup
}

// NewListenerSessions returns a driver with no session running. It refuses a config with no
// connect function, no listener or a zero seed.
func NewListenerSessions(cfg ListenerSessionsConfig) (*ListenerSessions, error) {
	switch {
	case cfg.Connect == nil:
		return nil, errors.New("sessions: no way to connect a session to NATS")
	case len(cfg.Listeners) == 0:
		return nil, errors.New("sessions: no listener to assign a session to")
	case cfg.Seed == 0:
		return nil, errors.New("sessions: the seed must not be zero")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	base, cancel := context.WithCancel(context.Background())
	s := &ListenerSessions{cfg: cfg, now: now, base: base, cancel: cancel, sessions: make(map[string]*listenerSession),
		starting: make(map[string]bool), endedNotices: make(map[string]int), gapBaseline: make(map[string]int)}
	if cfg.observed {
		s.ledger = &sessionLedger{sessions: map[string]*LedgerSession{}, held: map[string]int{}}
	}
	return s, nil
}

// StartSession starts spec's session: it connects, subscribes its relay subject, registers, and
// registers again whenever its interval passes with no registration, until it stops. A
// registration the listener refuses fails the start, and the session is not left running.
func (s *ListenerSessions) StartSession(ctx context.Context, spec SessionSpec) error {
	if _, ok := bus.SessionConsumerName(spec.ID); !ok {
		return fmt.Errorf("sessions: %q is no id a session's consumer can be named after", spec.ID)
	}
	s.mu.Lock()
	client := s.cfg.Listeners[spec.Listener]
	s.mu.Unlock()
	if client == nil {
		return fmt.Errorf("sessions: %s is assigned to %q, which is no listener of the run", spec.ID, spec.Listener)
	}
	if err := spec.Policy.Validate(); err != nil {
		return fmt.Errorf("sessions: %s: %w", spec.ID, err)
	}
	if spec.RegistrationInterval < 0 {
		return fmt.Errorf("sessions: %s: the registration interval must not be negative", spec.ID)
	}
	runCtx, cancel := context.WithCancel(s.base)
	// The epoch is minted at each start, so it also serves as the start's client instance id.
	epoch := spec.ID + "-" + strconv.FormatInt(s.now().UnixNano(), 36)
	sess := &listenerSession{
		id:       spec.ID,
		listener: spec.Listener,
		client:   client,
		epoch:    epoch,
		instance: epoch,
		interval: cmp.Or(spec.RegistrationInterval, DefaultRegistrationInterval),
		cancel:   cancel,
		ended:    runCtx.Done(),
		done:     make(chan struct{}),
		wake:     make(chan struct{}, 1),
		turn:     make(chan struct{}, 1),
		rng:      profileRNG(s.cfg.Seed, "answers/"+spec.ID),
		policy:   spec.Policy,
		topics:   slices.Clone(spec.Topics),
	}
	sess.plugin, sess.pluginVersion = spec.Plugin, spec.PluginVersion
	s.mu.Lock()
	switch {
	case s.closed:
		s.mu.Unlock()
		cancel()
		return errors.New("sessions: the driver is closed")
	case s.sessions[spec.ID] != nil || s.starting[spec.ID]:
		s.mu.Unlock()
		cancel()
		return fmt.Errorf("sessions: %s is already running", spec.ID)
	}
	s.starting[spec.ID] = true
	s.mu.Unlock()

	err := s.open(ctx, sess)
	s.mu.Lock()
	delete(s.starting, spec.ID)
	if err == nil && s.closed {
		err = errors.New("sessions: the driver closed while the session started")
	}
	if err == nil {
		s.sessions[spec.ID] = sess
	}
	s.mu.Unlock()
	if err != nil {
		cancel()
		if sess.conn != nil {
			sess.conn.Close()
		}
		return err
	}
	go s.registerEvery(runCtx, sess)
	return nil
}

// open connects sess, subscribes its relay subject and sends its first registration.
func (s *ListenerSessions) open(ctx context.Context, sess *listenerSession) error {
	conn, err := s.cfg.Connect(sess.id)
	if err != nil {
		return fmt.Errorf("sessions: connect %s: %w", sess.id, err)
	}
	sess.conn = conn
	if s.cfg.observed {
		s.watchConnection(sess.id, conn)
	}
	relay := bus.DeliverSubject(sess.id)
	sub, err := conn.Subscribe(relay, s.frameHandler(sess))
	if err != nil {
		return fmt.Errorf("sessions: %s subscribe %s: %w", sess.id, relay, err)
	}
	if s.cfg.observed {
		s.mu.Lock()
		s.relays = append(s.relays, sessionRelay{sessionID: sess.id, sub: sub})
		s.mu.Unlock()
	}
	if err := conn.Flush(); err != nil {
		return fmt.Errorf("sessions: %s subscribe %s: %w", sess.id, relay, err)
	}
	if err := s.register(ctx, sess); err != nil {
		return fmt.Errorf("sessions: register %s with %s: %w", sess.id, sess.listener, err)
	}
	return nil
}

// The kinds of a ConnectionGap.
const (
	GapSlowConsumer = "slow_consumer"
	GapDisconnect   = "disconnect"
	GapReconnect    = "reconnect"
)

// ConnectionGap is one gap of a simulated session's NATS connection as that connection's own
// nats.go handlers reported it (DriverRecord.ConnectionGaps): the session; its kind, a slow
// consumer, a disconnect or a reconnect; when the handler ran; the subject of a slow consumer's
// subscription; and a disconnect's error, "" for none, which is a close of the connection, the
// driver's own among them. nats.go reports a subscription's slow consumer once until it catches
// up, so its dropped messages are counted apart (SubscriptionDrop).
type ConnectionGap struct {
	SessionID string    `json:"session_id"`
	Kind      string    `json:"kind"`
	At        time.Time `json:"at"`
	Subject   string    `json:"subject,omitempty"`
	Error     string    `json:"error,omitempty"`
}

// SubscriptionDrop is one relay subscription the driver opened for a session, with the messages
// its client dropped as a slow consumer (nats.Subscription.Dropped), read when the record is read.
type SubscriptionDrop struct {
	SessionID string `json:"session_id"`
	Subject   string `json:"subject"`
	Dropped   int    `json:"dropped"`
}

// watchConnection records each slow-consumer error, disconnect and reconnect conn, session id's
// connection, reports to its own handlers, through wrappers that then call each handler conn had.
func (s *ListenerSessions) watchConnection(id string, conn *nats.Conn) {
	gap := func(g ConnectionGap) {
		s.mu.Lock()
		s.connectionGaps = append(s.connectionGaps, g)
		s.mu.Unlock()
	}
	onError := conn.ErrorHandler()
	conn.SetErrorHandler(func(c *nats.Conn, sub *nats.Subscription, err error) {
		if errors.Is(err, nats.ErrSlowConsumer) {
			g := ConnectionGap{SessionID: id, Kind: GapSlowConsumer, At: s.now()}
			if sub != nil {
				g.Subject = sub.Subject
			}
			gap(g)
		}
		if onError != nil {
			onError(c, sub, err)
		}
	})
	onDisconnect := conn.DisconnectErrHandler()
	conn.SetDisconnectErrHandler(func(c *nats.Conn, err error) {
		g := ConnectionGap{SessionID: id, Kind: GapDisconnect, At: s.now()}
		if err != nil {
			g.Error = err.Error()
		}
		gap(g)
		if onDisconnect != nil {
			onDisconnect(c, err)
		}
	})
	onReconnect := conn.ReconnectHandler()
	conn.SetReconnectHandler(func(c *nats.Conn) {
		gap(ConnectionGap{SessionID: id, Kind: GapReconnect, At: s.now()})
		if onReconnect != nil {
			onReconnect(c)
		}
	})
}

// connectionGapRecords is each gap the sessions' connections reported, in order, and each relay
// subscription's dropped messages, read now; a subscription already closed, whose count its client
// no longer reads, is left out. Both are empty where the config asks for none (observed).
func (s *ListenerSessions) connectionGapRecords() ([]ConnectionGap, []SubscriptionDrop) {
	s.mu.Lock()
	gaps, relays := append([]ConnectionGap{}, s.connectionGaps...), slices.Clone(s.relays)
	s.mu.Unlock()
	drops := []SubscriptionDrop{}
	for _, relay := range relays {
		if dropped, err := relay.sub.Dropped(); err == nil {
			drops = append(drops, SubscriptionDrop{SessionID: relay.sessionID, Subject: relay.sub.Subject, Dropped: dropped})
		}
	}
	return gaps, drops
}

// registerEvery keeps sess registered until ctx ends. When its timer fires, it takes sess's
// registration turn, so a topic change in flight ends first, and then waits again until sess's
// interval has passed since its last registration by any path (its start, FollowTopics, a move,
// or its own), and registers only once it has, so a session whose schedule registers it often
// enough sends none of its own. It reads the interval at each wait, and a wake from
// SetRegistrationInterval has it wait anew, so a shorter interval takes effect at once. After its
// own registration it waits a whole interval, an answered one or not, so a listener that does not
// answer is not asked again at once. Each of its own registrations is recorded as a keep-alive,
// with how long after it came due it was sent: when its wait ended, or at the wake whose shorter
// interval made it due already.
func (s *ListenerSessions) registerEvery(ctx context.Context, sess *listenerSession) {
	defer close(sess.done)
	sess.mu.Lock()
	timer := time.NewTimer(sess.interval)
	sess.mu.Unlock()
	defer timer.Stop()
	// again is a whole interval after the loop's own last registration, which dates the next
	// keep-alive when that one got no answer and so moved no lastRegistered.
	var again time.Time
	for {
		var woke time.Time
		select {
		case <-ctx.Done():
			return
		case <-sess.wake:
			woke, again = time.Now(), time.Time{}
		case <-timer.C:
		}
		if sess.takeTurn(ctx) != nil {
			return
		}
		sess.mu.Lock()
		interval, due := sess.interval, sess.lastRegistered.Add(sess.interval)
		sess.mu.Unlock()
		if again.After(due) {
			due = again
		}
		if wait := time.Until(due); wait > 0 {
			<-sess.turn
			timer.Reset(wait)
			continue
		}
		if woke.After(due) {
			due = woke
		}
		// The transcript holds a failed registration; the session runs on, as the plugin does.
		_ = s.sendRegistration(ctx, sess, due)
		<-sess.turn
		again = time.Now().Add(interval)
		timer.Reset(interval)
	}
}

// takeTurn waits until it holds sess's registration turn (listenerSession.turn) or ctx ends; the
// holder gives the turn back with <-sess.turn.
func (sess *listenerSession) takeTurn(ctx context.Context) error {
	select {
	case sess.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// register sends sess's registration with its topics, plugin, consumer delivery, its connection's
// epoch and its resume point once it has one, takes the answer's delivery into its resume point
// and its gap tracker, and records it with what its request named. An answer, an accepting or a
// refusing one, is sess's last registration. A call ctx cut short is recorded as one with no
// answer, since the listener may have counted and admitted it before the cut.
func (s *ListenerSessions) register(ctx context.Context, sess *listenerSession) error {
	return s.sendRegistration(ctx, sess, time.Time{})
}

// sendRegistration is register, and sess's keep-alive (registerEvery) where keepAliveDue, when the
// keep-alive came due, is not zero: its transcript then marks it a keep-alive, with how long after
// keepAliveDue its request was sent, a registration pause or a topic change it waited out included.
func (s *ListenerSessions) sendRegistration(ctx context.Context, sess *listenerSession, keepAliveDue time.Time) error {
	s.registrationGate.RLock()
	defer s.registrationGate.RUnlock()
	sess.mu.Lock()
	rec := RegistrationTranscript{SessionID: sess.id, ListenerInstance: sess.listener, ListenerAddr: sess.client.URL,
		Topics: append([]string{}, sess.topics...)}
	delivery := &listenerwire.SubscribeDelivery{Consumer: true, Epoch: sess.epoch}
	if sess.streamID != "" && sess.written > 0 {
		seq := sess.written
		delivery.Resume = &listenerwire.SubscribeResume{StreamID: sess.streamID, Seq: &seq}
		rec.ResumeSeq, rec.ResumeStreamID = seq, sess.streamID
	}
	sess.mu.Unlock()

	request := listenerwire.SubscribeRequest{
		SessionID:        sess.id,
		Dir:              "/work/" + sess.id,
		Title:            "load " + sess.id,
		Topics:           rec.Topics,
		SelfSubscribed:   true,
		Capabilities:     []string{},
		Plugin:           sess.plugin,
		PluginVersion:    sess.pluginVersion,
		Delivery:         delivery,
		ClientInstanceID: sess.instance,
	}
	rec.RequestRecorded, rec.Plugin, rec.PluginVersion, rec.ClientInstanceID = true, request.Plugin, request.PluginVersion, request.ClientInstanceID
	rec.ResumePresent = request.Delivery != nil && request.Delivery.Resume != nil
	if !keepAliveDue.IsZero() {
		rec.KeepAlive, rec.KeepAliveLagMS = true, float64(time.Since(keepAliveDue))/float64(time.Millisecond)
	}
	rec.SentAt = s.now()
	answer, err := sess.client.Subscribe(ctx, request)
	sess.mu.Lock()
	rec.At = s.now()
	rec.Status, rec.Err = listenerAnswer(err)
	switch {
	case err == nil:
		if answer != nil && answer.Delivery != nil {
			d := answer.Delivery
			rec.GapAnswer = d.Gap != nil && *d.Gap
			rec.ConsumerStart = d.ConsumerStart
			if d.StreamID != "" && d.StreamID != sess.streamID {
				sess.streamID, sess.written = d.StreamID, 0
			}
			if d.ConsumerStart > 0 && d.ConsumerStart-1 > sess.written {
				sess.written = d.ConsumerStart - 1
			}
		}
		sess.gaps.RecordRegistrationGap(rec.GapAnswer)
		sess.lastRegistered = time.Now()
	case rec.Status != 0:
		// A refusal, the one error with a status, is an answer as well.
		sess.lastRegistered = time.Now()
	}
	sess.mu.Unlock()
	s.mu.Lock()
	s.registrations = append(s.registrations, rec)
	s.ledger.registered(rec)
	s.mu.Unlock()
	return err
}

// frameHandler takes sess's relay messages one at a time. A connection probe is answered done and
// is no frame. Every frame's arrival is kept first, where the config asks for it (Arrivals). An
// absent session reads nothing. A stored message's frame the admission filter rejects
// (SetFrameAdmission) gets no answer and no transcript, and goes to RejectedFrames. Every other
// frame is recorded with its headers and its gap notice, and answered with the word the session's
// policy draws, a slow session's no sooner than its interval after its last answer; a silent
// session answers nothing.
func (s *ListenerSessions) frameHandler(sess *listenerSession) nats.MsgHandler {
	return func(m *nats.Msg) {
		if listenerclient.IsConnectionProbe(m) {
			_ = listenerclient.Reply(m, bus.RelayReplyDone)
			return
		}
		frame := listenerclient.ReadRelayFrame(m)
		if s.cfg.RecordArrivals {
			arrival := RelayFrameArrival{SessionID: sess.id, ArrivedAt: s.now(), Subject: frame.Subject, StreamID: frame.StreamID,
				StreamSeq: frame.StreamSeq, Delivered: frame.Delivered, StoredAt: frame.StoredAt, Gap: frame.Gap}
			s.mu.Lock()
			s.arrivals = append(s.arrivals, arrival)
			s.mu.Unlock()
		}
		admit := s.admit.Load()
		sess.mu.Lock()
		if sess.disconnected {
			sess.mu.Unlock()
			return
		}
		sess.frameReads.Add(1)
		defer sess.frameReads.Done()
		policy := sess.policy
		if policy.Absent {
			sess.mu.Unlock()
			return
		}
		// A frame with no stream sequence is no stored message's, and the filter does not see it.
		if admit != nil && frame.StreamSeq != 0 {
			identity := FrameIdentity{SessionID: sess.id, StreamID: frame.StreamID, StreamSeq: frame.StreamSeq, Delivered: frame.Delivered, Reply: frame.Reply}
			if !(*admit)(identity) {
				sess.mu.Unlock()
				rejected := RejectedFrame{FrameIdentity: identity, Subject: frame.Subject, StoredAt: frame.StoredAt, At: s.now()}
				s.mu.Lock()
				s.rejected = append(s.rejected, rejected)
				s.mu.Unlock()
				return
			}
		}
		rec := FrameTranscript{
			SessionID:        sess.id,
			ListenerInstance: sess.listener,
			ReplyInbox:       replyInbox(frame.Reply),
			ReplySubject:     frame.Reply,
			Subject:          frame.Subject,
			StreamSeq:        frame.StreamSeq,
			StreamID:         frame.StreamID,
			Delivered:        frame.Delivered,
			StoredAt:         frame.StoredAt,
			ReceivedAt:       s.now(),
			GapHeader:        frame.Gap,
		}
		sess.gaps.RecordFrameGap(frame.Gap)
		var wait time.Duration
		if !policy.Silent {
			rec.AnswerWord = policy.draw(sess.rng)
			if policy.SlowInterval > 0 && !sess.lastAnswer.IsZero() {
				wait = sess.lastAnswer.Add(policy.SlowInterval).Sub(rec.ReceivedAt)
			}
		}
		sess.mu.Unlock()
		if rec.AnswerWord != "" {
			if wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-timer.C:
				case <-sess.ended:
					timer.Stop()
				}
			}
			err := listenerclient.Reply(m, rec.AnswerWord)
			rec.AnsweredAt = s.now()
			if err != nil {
				rec.AnswerErr = err.Error()
			}
			sess.mu.Lock()
			sess.lastAnswer = rec.AnsweredAt
			if err == nil && rec.AnswerWord == bus.RelayReplyDone {
				sess.wrote(frame.StreamID, frame.StreamSeq)
			}
			sess.mu.Unlock()
		}
		s.mu.Lock()
		s.frames = append(s.frames, rec)
		s.mu.Unlock()
	}
}

// wrote moves sess's resume point past seq of stream, once it answered the frame done. Under mu.
func (sess *listenerSession) wrote(stream string, seq uint64) {
	if stream != "" && stream != sess.streamID {
		sess.streamID, sess.written = stream, 0
	}
	sess.written = max(sess.written, seq)
}

// replyInbox is reply without its last token: the inbox of the connection that asked for it.
func replyInbox(reply string) string {
	i := strings.LastIndexByte(reply, '.')
	if i < 0 {
		return ""
	}
	return reply[:i]
}

// RegisterListener makes a new process generation available for session moves.
// It inherits the previous generation's HTTP client and authorization.
func (s *ListenerSessions) RegisterListener(instanceID, address, previousInstanceID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if instanceID == "" || address == "" || s.closed || s.cfg.Listeners[instanceID] != nil {
		return fmt.Errorf("sessions: invalid or duplicate listener %q", instanceID)
	}
	previous := s.cfg.Listeners[previousInstanceID]
	if previous == nil {
		return fmt.Errorf("sessions: no listener configuration for %q", previousInstanceID)
	}
	s.cfg.Listeners[instanceID] = &listenerclient.Client{URL: address, Token: previous.Token, HTTP: previous.HTTP}
	return nil
}

// DisconnectSession closes only the connection. The old listener can be dead;
// no unsubscribe is sent, and the durable's resume point remains intact.
func (s *ListenerSessions) DisconnectSession(ctx context.Context, sessionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sess, err := s.running(sessionID)
	if err != nil {
		return err
	}
	sess.mu.Lock()
	if sess.disconnected {
		sess.mu.Unlock()
		return nil
	}
	sess.disconnected = true
	sess.mu.Unlock()
	sess.cancel()
	<-sess.done
	sess.conn.Close()
	sess.frameReads.Wait()
	return nil
}

// Disconnected reports whether running session sessionID's connection is closed by
// DisconnectSession and not yet replaced: the driver's own state of the session, which a planted
// fault records at its act.
func (s *ListenerSessions) Disconnected(sessionID string) (bool, error) {
	sess, err := s.running(sessionID)
	if err != nil {
		return false, err
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.disconnected, nil
}

func (s *ListenerSessions) ReconnectSession(ctx context.Context, sessionID string) error {
	sess, err := s.running(sessionID)
	if err != nil {
		return err
	}
	return s.MoveSession(ctx, sessionID, sess.listener)
}

// MoveSession registers a replacement connection with the same epoch, client instance, roles and
// resume point, without asking the previous process to deregister the durable. The replacement
// keeps the session's interval and its last registration, so its own registrations keep their
// pace.
func (s *ListenerSessions) MoveSession(ctx context.Context, sessionID, listener string) error {
	s.mu.Lock()
	client := s.cfg.Listeners[listener]
	s.mu.Unlock()
	if client == nil {
		return fmt.Errorf("sessions: unknown listener %q", listener)
	}
	if err := s.DisconnectSession(ctx, sessionID); err != nil {
		return err
	}
	old, err := s.running(sessionID)
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(s.base)
	old.mu.Lock()
	next := &listenerSession{
		id: old.id, listener: listener, client: client, epoch: old.epoch, instance: old.instance,
		plugin: old.plugin, pluginVersion: old.pluginVersion,
		cancel: cancel, ended: runCtx.Done(), done: make(chan struct{}), wake: make(chan struct{}, 1), turn: make(chan struct{}, 1),
		interval: old.interval, lastRegistered: old.lastRegistered,
		rng: old.rng, policy: old.policy, topics: slices.Clone(old.topics), roles: slices.Clone(old.roles),
		streamID: old.streamID, written: old.written, lastAnswer: old.lastAnswer, gaps: old.gaps,
	}
	old.mu.Unlock()
	if err := s.open(ctx, next); err != nil {
		cancel()
		if next.conn != nil {
			next.conn.Close()
		}
		return err
	}
	s.mu.Lock()
	if s.closed || s.sessions[sessionID] != old {
		s.mu.Unlock()
		cancel()
		next.conn.Close()
		return errors.New("sessions: driver or session closed during move")
	}
	s.sessions[sessionID] = next
	s.mu.Unlock()
	go s.registerEvery(runCtx, next)
	return nil
}

// BindRole claims role for a running session through its listener (POST /v1/roles/set), naming
// the session's client instance as the claim's process, and records the role among those the
// session's stop hands back, and its claim in the ledger.
func (s *ListenerSessions) BindRole(ctx context.Context, sessionID, role string) error {
	sess, err := s.running(sessionID)
	if err != nil {
		return err
	}
	if err := sess.client.SetRole(ctx, sess.id, role, sess.instance); err != nil {
		return fmt.Errorf("sessions: %s claim role %s: %w", sess.id, role, err)
	}
	at := s.now()
	sess.mu.Lock()
	if !slices.Contains(sess.roles, role) {
		sess.roles = append(sess.roles, role)
	}
	sess.mu.Unlock()
	s.mu.Lock()
	s.ledger.claimed(role, sess.id, at)
	s.mu.Unlock()
	return nil
}

// StopTranscript is one session's stop and the listener's answer to each of its calls: the role
// hand-backs, one for each role the session held, in the order it claimed them, then the session's
// delete. ClientInstanceID is the instance each call named. Deleted is the delete's named outcome:
// nil for unknown, false for a registration the listener kept, and true for one it removed.
type StopTranscript struct {
	SessionID        string         `json:"session_id"`
	ListenerInstance string         `json:"listener_instance"`
	ClientInstanceID string         `json:"client_instance_id"`
	StartedAt        time.Time      `json:"started_at"`
	RoleHandBacks    []RoleHandBack `json:"role_hand_backs"`
	Delete           StopAnswer     `json:"delete"`
	Deleted          *bool          `json:"deleted"`
}

// RoleHandBack is one role a stop handed back, an unsubscribe of the role's one topic, and its
// answer.
type RoleHandBack struct {
	Role string `json:"role"`
	StopAnswer
}

// StopAnswer is the answer to one call of a stop. Status is 200 for an answer the listener took,
// the status of a refusal, and 0 for a call that got no answer; AnsweredAt is when the session
// took the answer, or the call failed; TookMS is the call's time; Err is the failure, "" for none.
type StopAnswer struct {
	Status     int       `json:"status"`
	AnsweredAt time.Time `json:"answered_at"`
	TookMS     float64   `json:"took_ms"`
	Err        string    `json:"error"`
}

// StopSession stops a running session as a client's stop does: it ends its registrations, hands
// back each role it holds, deletes its session, and closes its connection (stop).
func (s *ListenerSessions) StopSession(ctx context.Context, sessionID string) error {
	s.mu.Lock()
	sess := s.sessions[sessionID]
	delete(s.sessions, sessionID)
	s.mu.Unlock()
	if sess == nil {
		return fmt.Errorf("sessions: %s is not running", sessionID)
	}
	return s.stop(ctx, sess)
}

// stop ends sess, which no longer stands in the running sessions: it ends its run, hands back each
// role it holds (POST /v1/interests/unsubscribe naming the role's one topic), then deletes its
// session (DELETE /v1/sessions/<id>), each naming its client instance, closes its connection,
// keeps its gap notices, and records each answer in its StopTranscript. A hand-back or a delete
// that failed is the stop's error and stays in the transcript; the calls after it are still made,
// and the connection still closes.
func (s *ListenerSessions) stop(ctx context.Context, sess *listenerSession) error {
	sess.cancel()
	<-sess.done
	sess.mu.Lock()
	roles := slices.Clone(sess.roles)
	sess.mu.Unlock()
	rec := StopTranscript{SessionID: sess.id, ListenerInstance: sess.listener, ClientInstanceID: sess.instance,
		StartedAt: s.now(), RoleHandBacks: make([]RoleHandBack, 0, len(roles))}
	var errs []error
	for _, role := range roles {
		began := time.Now()
		_, err := sess.client.Unsubscribe(ctx, listenerwire.UnsubscribeRequest{SessionID: sess.id,
			Topics: []string{contracts.RoleTopicPrefix + role}, ClientInstanceID: sess.instance})
		rec.RoleHandBacks = append(rec.RoleHandBacks, RoleHandBack{Role: role, StopAnswer: s.stopAnswer(began, err)})
		if err != nil {
			errs = append(errs, fmt.Errorf("sessions: %s hand back role %s: %w", sess.id, role, err))
		}
	}
	began := time.Now()
	answer, err := sess.client.DeleteSession(ctx, sess.id, sess.instance)
	rec.Delete = s.stopAnswer(began, err)
	if answer != nil {
		rec.Deleted = answer.Deleted
	}
	if err != nil {
		errs = append(errs, fmt.Errorf("sessions: delete %s: %w", sess.id, err))
	}
	sess.conn.Close()
	s.keepNotices(sess)
	s.mu.Lock()
	s.stops = append(s.stops, rec)
	s.ledger.stopped(rec)
	s.mu.Unlock()
	return errors.Join(errs...)
}

// stopAnswer is the answer of a stop's call that began at began and ended with err.
func (s *ListenerSessions) stopAnswer(began time.Time, err error) StopAnswer {
	answer := StopAnswer{AnsweredAt: s.now(), TookMS: float64(time.Since(began)) / float64(time.Millisecond)}
	answer.Status, answer.Err = listenerAnswer(err)
	return answer
}

// listenerAnswer is the status and the error text of a listener call that ended with err: a
// refusal's status and its text, no status and the text of any other error, and 200 for none.
func listenerAnswer(err error) (status int, text string) {
	var refusal *listenerclient.Refusal
	switch {
	case errors.As(err, &refusal):
		return refusal.Status, err.Error()
	case err != nil:
		return 0, err.Error()
	default:
		return http.StatusOK, ""
	}
}

// DriverLedger is the session driver's registration and role ledger over the whole run
// (DriverRecord.Ledger), which no step resets: each session the driver registered, by session id,
// each span in which a session of the run held a role, in the order of the claims, and every
// registration and stop, including those between one step's end snapshot and the next step's
// record-period start.
type DriverLedger struct {
	Sessions      []LedgerSession
	Roles         []LedgerRole
	Registrations []RegistrationTranscript
	Stops         []StopTranscript
}

// LedgerSession is one simulated session as the session driver registered it: its id; the plugin
// and plugin version its registrations name (listenerwire.SubscribeRequest.Plugin and
// PluginVersion, trimmed as the listener reads them, "" where they name none); and each span in
// which a listener generation held its latest accepted registration (status 200), in order, from
// that answer until its next accepted one at another generation, its stop's delete naming
// Deleted true, or To nil.
type LedgerSession struct {
	SessionID     string
	Plugin        string
	PluginVersion string
	Listeners     []LedgerSpan
}

// LedgerSpan is one span of a LedgerSession: the listener generation and when the span began and
// ended, nil while it lasts.
type LedgerSpan struct {
	Instance string
	From     time.Time
	To       *time.Time
}

// LedgerRole is one span in which a session of the run held a role: from its accepted claim
// (BindRole) until its release (its stop's accepted hand-back of the role), its holder's stop's
// delete naming Deleted true, another session's accepted claim, or To nil.
type LedgerRole struct {
	Role      string
	SessionID string
	From      time.Time
	To        *time.Time
}

// sessionLedger is the driver's DriverLedger as the driver acts. The driver's mu guards it; each
// method is nothing on a nil ledger, a driver whose config asks for none.
type sessionLedger struct {
	sessions      map[string]*LedgerSession
	roles         []LedgerRole
	held          map[string]int
	registrations []RegistrationTranscript
	stops         []StopTranscript
}

// registered keeps registration and, for an accepted one, its session's span at its listener.
func (l *sessionLedger) registered(registration RegistrationTranscript) {
	if l == nil {
		return
	}
	l.registrations = append(l.registrations, registration)
	if registration.Status != http.StatusOK {
		return
	}
	id, instance, at := registration.SessionID, registration.ListenerInstance, registration.At
	sess := l.sessions[id]
	if sess == nil {
		sess = &LedgerSession{SessionID: id, Listeners: []LedgerSpan{}}
		l.sessions[id] = sess
	}
	sess.Plugin, sess.PluginVersion = strings.TrimSpace(registration.Plugin), strings.TrimSpace(registration.PluginVersion)
	if n := len(sess.Listeners); n > 0 && sess.Listeners[n-1].To == nil {
		if sess.Listeners[n-1].Instance == instance {
			return
		}
		sess.Listeners[n-1].To = &at
	}
	sess.Listeners = append(sess.Listeners, LedgerSpan{Instance: instance, From: at})
}

// claimed takes session id's accepted claim of role at at, which ends another session's span of it.
func (l *sessionLedger) claimed(role, id string, at time.Time) {
	if l == nil {
		return
	}
	if i, ok := l.held[role]; ok {
		if l.roles[i].SessionID == id {
			return
		}
		l.roles[i].To = &at
	}
	l.held[role] = len(l.roles)
	l.roles = append(l.roles, LedgerRole{Role: role, SessionID: id, From: at})
}

// stopped keeps stop and releases each role whose hand-back got an accepted answer. Only a delete
// that names Deleted true ends the session's span and each role it still holds.
func (l *sessionLedger) stopped(stop StopTranscript) {
	if l == nil {
		return
	}
	l.stops = append(l.stops, stop)
	for _, back := range stop.RoleHandBacks {
		if back.Status == http.StatusOK {
			l.released(back.Role, stop.SessionID, back.AnsweredAt)
		}
	}
	if stop.Delete.Status != http.StatusOK || stop.Deleted == nil || !*stop.Deleted {
		return
	}
	at := stop.Delete.AnsweredAt
	if sess := l.sessions[stop.SessionID]; sess != nil {
		if n := len(sess.Listeners); n > 0 && sess.Listeners[n-1].To == nil {
			sess.Listeners[n-1].To = &at
		}
	}
	for role := range l.held {
		l.released(role, stop.SessionID, at)
	}
}

// released ends role's open span at at where session holds it.
func (l *sessionLedger) released(role, session string, at time.Time) {
	if i, ok := l.held[role]; ok && l.roles[i].SessionID == session {
		l.roles[i].To = &at
		delete(l.held, role)
	}
}

// driverLedger is a snapshot of the driver's whole-run ledger; a new record period cannot drop
// requests that fall between adjacent steps' snapshots.
func (s *ListenerSessions) driverLedger() DriverLedger {
	ledger := DriverLedger{Sessions: []LedgerSession{}, Roles: []LedgerRole{},
		Registrations: []RegistrationTranscript{}, Stops: []StopTranscript{}}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ledger == nil {
		return ledger
	}
	ledger.Registrations = append(ledger.Registrations, s.ledger.registrations...)
	ledger.Stops = append(ledger.Stops, s.ledger.stops...)
	for _, id := range slices.Sorted(maps.Keys(s.ledger.sessions)) {
		sess := *s.ledger.sessions[id]
		sess.Listeners = slices.Clone(sess.Listeners)
		for i, span := range sess.Listeners {
			if span.To != nil {
				sess.Listeners[i].To = new(*span.To)
			}
		}
		ledger.Sessions = append(ledger.Sessions, sess)
	}
	for _, role := range s.ledger.roles {
		if role.To != nil {
			role.To = new(*role.To)
		}
		ledger.Roles = append(ledger.Roles, role)
	}
	return ledger
}

// keepNotices adds the gap notices sess read in the record period to those of the stopped
// sessions. sess no longer stands in the running sessions, so a later start of its id counts its
// notices from none.
func (s *ListenerSessions) keepNotices(sess *listenerSession) {
	sess.mu.Lock()
	notices := sess.gaps.Notices()
	sess.mu.Unlock()
	s.mu.Lock()
	s.endedNotices[sess.id] += notices - s.gapBaseline[sess.id]
	delete(s.gapBaseline, sess.id)
	s.mu.Unlock()
}

// FollowTopics has a session follow topics in place of its earlier ones, and registers them. It
// holds the session's registration turn from the change through the answer, so a keep-alive goes
// wholly before it or after it.
func (s *ListenerSessions) FollowTopics(ctx context.Context, sessionID string, topics []string) error {
	sess, err := s.running(sessionID)
	if err != nil {
		return err
	}
	if err := sess.takeTurn(ctx); err != nil {
		return err
	}
	defer func() { <-sess.turn }()
	sess.mu.Lock()
	sess.topics = slices.Clone(topics)
	sess.mu.Unlock()
	return s.register(ctx, sess)
}

// SendDirect sends text from from to to through from's listener (POST /v1/messages/send).
func (s *ListenerSessions) SendDirect(ctx context.Context, from, to, text string) error {
	sess, err := s.running(from)
	if err != nil {
		return err
	}
	return sess.client.Send(ctx, listenerwire.SendRequest{MessageBody: agentMessage(from, text), TargetSession: to})
}

// SendRole publishes text from from on role's topic through from's listener, which forwards it to
// the role's holder or keeps it.
func (s *ListenerSessions) SendRole(ctx context.Context, from, role, text string) error {
	return s.PublishTopic(ctx, from, contracts.RoleTopicPrefix+role, text)
}

// PublishTopic publishes text from from on topic through from's listener.
func (s *ListenerSessions) PublishTopic(ctx context.Context, from, topic, text string) error {
	sess, err := s.running(from)
	if err != nil {
		return err
	}
	return sess.client.Publish(ctx, listenerwire.PublishRequest{MessageBody: agentMessage(from, text), Topic: topic})
}

// agentMessage is text as session from sends it.
func agentMessage(from, text string) listenerwire.MessageBody {
	return listenerwire.MessageBody{Source: "agent", SourceSession: from, Message: text}
}

// SetAnswerPolicy changes how a running session answers from its next frame on.
func (s *ListenerSessions) SetAnswerPolicy(sessionID string, policy AnswerPolicy) error {
	if err := policy.Validate(); err != nil {
		return fmt.Errorf("sessions: %s: %w", sessionID, err)
	}
	sess, err := s.running(sessionID)
	if err != nil {
		return err
	}
	sess.mu.Lock()
	sess.policy = policy
	sess.mu.Unlock()
	return nil
}

// SetRegistrationInterval changes how long a running session goes with no registration before it
// registers on its own. Its registration loop takes the new interval at once: it waits again from
// the session's last registration.
func (s *ListenerSessions) SetRegistrationInterval(sessionID string, d time.Duration) error {
	if d <= 0 {
		return fmt.Errorf("sessions: %s: the registration interval must be above 0", sessionID)
	}
	sess, err := s.running(sessionID)
	if err != nil {
		return err
	}
	sess.mu.Lock()
	sess.interval = d
	sess.mu.Unlock()
	select {
	case sess.wake <- struct{}{}:
	default:
		// A wake is already pending, and the loop reads the new interval when it takes it.
	}
	return nil
}

// running is the running session sessionID.
func (s *ListenerSessions) running(sessionID string) (*listenerSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess := s.sessions[sessionID]; sess != nil {
		return sess, nil
	}
	return nil, fmt.Errorf("sessions: %s is not running", sessionID)
}

// Transcripts is every frame the sessions read in the record period, in the order they recorded
// them.
func (s *ListenerSessions) Transcripts() []FrameTranscript {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.frames)
}

// SetFrameAdmission sets the filter every session's relay frames pass before the session records
// or answers them, nil to clear it: a stored message's frame for which admit answers false gets no
// answer and no transcript, and is kept in RejectedFrames. It is the driver's, so it holds for the
// sessions started, restarted or moved after it was set as well. Setting a filter starts a new
// RejectedFrames; clearing it keeps the frames rejected so far.
func (s *ListenerSessions) SetFrameAdmission(admit func(FrameIdentity) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if admit != nil {
		s.rejected = nil
		s.admit.Store(&admit)
	} else {
		s.admit.Store(nil)
	}
}

// RejectedFrames is every frame the admission filter rejected since it was set, in the order the
// driver rejected them, each retry of a message again.
func (s *ListenerSessions) RejectedFrames() []RejectedFrame {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.rejected)
}

// PauseRegistrations waits until every registration in flight has its answer recorded, and holds
// each later registration, a keep-alive, a start, a follow or a move alike, before it is built and
// sent, until resume. It cancels nothing, so a held registration is sent after resume, not lost;
// a second pause waits for the first's resume, and resume does nothing the second time. A held
// registration's wait cannot be cancelled, so resume before any call that registers or waits for
// a session's registration loop: StartSession, FollowTopics, MoveSession, ReconnectSession,
// DisconnectSession, StopSession, Close and Abandon.
func (s *ListenerSessions) PauseRegistrations() (resume func()) {
	s.registrationGate.Lock()
	return sync.OnceFunc(s.registrationGate.Unlock)
}

// Arrivals is each relay frame the sessions' subscriptions received since the driver was made, in
// the order they arrived, an absent session's and a rejected frame's among them; it is empty unless
// the config asks for them (RecordArrivals). A session the driver disconnected holds no
// subscription, so a frame sent to it is in none.
func (s *ListenerSessions) Arrivals() []RelayFrameArrival {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.arrivals)
}

// Registrations is every registration the sessions sent in the record period, in the order they
// took the answers.
func (s *ListenerSessions) Registrations() []RegistrationTranscript {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.registrations)
}

// Stops is every stop of a session in the record period, in the order the stops ended, each with
// its answers.
func (s *ListenerSessions) Stops() []StopTranscript {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.stops)
}

// GapNotices is each session's gap notices as its client read them in the record period, its
// stopped runs included.
func (s *ListenerSessions) GapNotices() map[string]int {
	s.mu.Lock()
	notices := maps.Clone(s.endedNotices)
	baseline := maps.Clone(s.gapBaseline)
	running := slices.Collect(maps.Values(s.sessions))
	s.mu.Unlock()
	for _, sess := range running {
		sess.mu.Lock()
		notices[sess.id] += sess.gaps.Notices() - baseline[sess.id]
		sess.mu.Unlock()
	}
	return notices
}

// ResetRecords begins a new record period, for the next step of a run whose sessions carry over
// from step to step: it drops the frames, registrations and stops recorded so far and the gap
// notices of the sessions that stopped, and takes each running session's gap notices as the
// baseline that GapNotices, and the notices the session leaves when it stops, count from. The
// record period begins at the driver's start.
func (s *ListenerSessions) ResetRecords() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frames, s.registrations, s.stops = nil, nil, nil
	clear(s.endedNotices)
	clear(s.gapBaseline)
	for id, sess := range s.sessions {
		sess.mu.Lock()
		s.gapBaseline[id] = sess.gaps.Notices()
		sess.mu.Unlock()
	}
}

// Close stops every running session as StopSession does and refuses any later start.
func (s *ListenerSessions) Close() error {
	var errs []error
	for _, sess := range s.closeRunning() {
		errs = append(errs, s.stop(context.Background(), sess))
	}
	s.cancel()
	return errors.Join(errs...)
}

// Abandon ends the driver as Close does, but stops no session: it refuses any later start, and
// ends each running session's run, closes its connection once its registration loop returned,
// waits for its frame reads in flight, and keeps its gap notices. It hands back no role and deletes
// no session. A run's end uses it: the cluster ends with the run's Job, so a stop would serve
// nothing, and each one costs the listener a write to its session bucket and a consumer's delete.
func (s *ListenerSessions) Abandon() {
	for _, sess := range s.closeRunning() {
		sess.cancel()
		<-sess.done
		// A frame that comes after this reads nothing, so the wait below has no read left to add.
		sess.mu.Lock()
		sess.disconnected = true
		sess.mu.Unlock()
		sess.conn.Close()
		sess.frameReads.Wait()
		s.keepNotices(sess)
	}
	s.cancel()
}

// closeRunning refuses any later start, and takes every running session out of the driver and
// answers them.
func (s *ListenerSessions) closeRunning() []*listenerSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	running := slices.Collect(maps.Values(s.sessions))
	clear(s.sessions)
	return running
}
