package nativeclient

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsdial"
	"github.com/sjawhar/envoy/positions"
)

// A Session drives a session's Machine on a real NATS connection: the library's own session.
//
// One goroutine, the session's loop, owns the machine. Every NATS message, every answer, every
// timer and every answer of the host comes to it as work on one channel, becomes an Input stamped
// with the session clock's moment the loop takes it, and the effects the machine returns run in
// their order. An effect that waits on the network or the host (a request's answer, a position or
// presence write, the host's handling) runs on a goroutine of its own, whose result comes back the
// same way, so the loop never waits and the machine's one-at-a-time rules hold its order. The
// machine's timers, and the session's own presence and reconnect periods, are armed on the
// session's Clock, so a test moves every one of them.
//
// The session connects as its context in the session account, through natsdial, with the
// context's reply prefix as its inbox prefix, and subscribes only to the context's live subject,
// the session's agent-stream control subject and the context's reply prefix, which a flush
// confirms before the machine is told (Subscribed). A lost connection is not dialled again by
// nats.go: the session dials again after its ReconnectPeriod, subscribes again and tells the
// machine, which reads its tail again.
//
// Start and ChangeScope read the context's position by its exact-key direct get and confirm a
// stored record at the stream's leader with a compare-and-set of that value. An absent direct get
// is unconfirmed until the first write succeeds; a conflict takes and reconciles the stored
// position before retrying. Later writes keep their revision-only conflict retry. A write whose
// answer is lost goes again conditional on its first revision, so a landed write takes one revision.

// The defaults of a SessionConfig's own periods.
const (
	// DefaultPresencePeriod is the presence write's period: a presence older than the role
	// service's 300-second horizon reads as gone, and the bucket drops one an hour old.
	DefaultPresencePeriod = time.Minute
	// DefaultReconnectPeriod is the wait after a lost connection, and after a dial pass that
	// failed, before the next pass.
	DefaultReconnectPeriod = 5 * time.Second
	// DefaultStoreAnswer bounds each wait of the session's own on its connection.
	DefaultStoreAnswer = 10 * time.Second
	// DefaultHostAnswer bounds the host's answer to the question over a missing head and to a
	// challenge's report.
	DefaultHostAnswer = time.Minute
)

// The reasons of the Counts a Session adds to its machine's.
const (
	// CountReplyUnmatched: a message under the context's reply prefix that names no request in
	// flight, a request's answer that came after a later send of its kind among them. Detail is
	// its subject.
	CountReplyUnmatched = "reply_unmatched"
	// CountReplyRefused: a message on a request's reply subject that is not the answer the request
	// expects, or names another request; the request still waits for its answer. Detail names the
	// request (a catch-up verb, "receipt" or "lease") and why.
	CountReplyRefused = "reply_refused"
	// CountNoResponders: a request no responder took, as NATS answered it. Detail names the
	// request.
	CountNoResponders = "no_responders"
	// CountRequestUnsent: a request or an answer the session could not send. Detail names it and
	// why.
	CountRequestUnsent = "request_unsent"
	// CountControlRefused: a message on the agent-stream control subject that is no control the
	// session takes. Detail says why.
	CountControlRefused = "control_refused"
	// CountPositionConflict: a position write the bucket refused because the key moved past the
	// revision the session held; the session reads the key again. Detail names that revision.
	CountPositionConflict = "position_conflict"
	// CountPresenceFailed: a presence write that failed; the next period writes again. Detail is
	// the error.
	CountPresenceFailed = "presence_failed"
	// CountReconnectFailed: a dial pass after a lost connection that failed; the next pass follows
	// after ReconnectPeriod. Detail is the error.
	CountReconnectFailed = "reconnect_failed"
	// CountNATSError: an asynchronous error the connection reported, a permissions violation or a
	// slow consumer's drop among them. Detail is the error.
	CountNATSError = "nats_error"
)

// ErrClosed is the error of a call on a session that has closed.
var ErrClosed = errors.New("nativeclient: the session is closed")

// errNotConnected is why a request does not go out while its context has no connection.
var errNotConnected = errors.New("the context has no connection")

var errWritesStopped = errors.New("the run that made the position write has ended")

// Clock is what a session reads and waits on: Now stamps each input, AfterFunc arms each timer of
// the machine and each of the session's own periods, and Sleep and WithTimeout bound each dial
// (natsdial.Clock) and each wait on the connection. A caller implements it with a ClockTimer of
// its own, or leaves SessionConfig.Clock nil for the wall clock.
type Clock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) ClockTimer
	Sleep(ctx context.Context, d time.Duration) error
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

// ClockTimer is a timer armed on a session's Clock (Clock.AfterFunc): Stop stops it, and reports
// whether it stopped it before it fired.
type ClockTimer interface {
	Stop() bool
}

// moduleClock is a clock of the module's clock package, clock.Real or a test's
// clocktest.Fake, as a Clock: its AfterFunc returns the module's own Timer.
type moduleClock struct{ clock.Clock }

func (c moduleClock) AfterFunc(d time.Duration, f func()) ClockTimer {
	return c.Clock.AfterFunc(d, f)
}

// Host is the session's host: the agent host whose durable record holds each message and gap it
// was shown. Each method is called on a goroutine of its own. At most one Handle or ReportGap runs
// at a time for a context or each role mailbox, except that ReportGap may run during the Handle
// whose UnfollowInEachContext needs that context's recovery, and only when that call runs on
// Handle's ctx or a context derived from it: on any other context the recovery waits for the
// Handle to return, which waits for the unfollow. No other Handle or ReportGap overlaps.
// Each call must return once ctx ends, which it does when the session closes.
type Host interface {
	// Handle shows the host one copy, keyed by the receiving session and c.PublicationDigest.
	// HostApplied only once the host's durable record holds the message, HostAlreadyApplied when
	// it already held it, and HostWait or an error while it cannot answer: nothing advances then,
	// and the same copy comes again after Periods.Retry. HostUnopened ends the wait for a message
	// the agent never opened, which the library never does itself: the copy is then finished as a
	// gap, neither handled nor refused, once its dead letter of the reason unopened is stored, or
	// a role copy's refusal receipt of that reason is durable. c.StoredAt is the time the host
	// counts the wait from. A replay's copy (c.Replay) moves no position, whatever the answer.
	Handle(ctx context.Context, c Copy) (HostOutcome, error)
	// SavedSourcePlace tells the host the start's saved source, or nil when none was saved.
	// It is called once per context start, not on reconnect or a restarted view, and must return.
	// Every first Handle of that start, including role mail, waits for this call to return.
	// ctx ends when the session closes; the call must return then. There is no answer or retry.
	SavedSourcePlace(ctx context.Context, session, context string, source *SourcePlace)
	// ReportGap shows the host one gap, as a gap and never as a handled message, keyed by the
	// receiving session and, for a role mailbox's gap, g.RoleGap.Digest, and for a challenge's
	// report or a context_unknown marker's, each of which names its context in g.Context,
	// g.RecordKey. HostApplied once its record holds the gap, HostAlreadyApplied for a gap it
	// already recorded. A report with a record key whose answer does not come within
	// SessionConfig.HostAnswer has its ctx ended, and is given again after Periods.Retry, as after
	// HostWait or an error; no registration replaces the challenged state before HostApplied or
	// HostAlreadyApplied.
	ReportGap(ctx context.Context, g Gap) (HostOutcome, error)
	// ContextIsNew answers whether context of session is new, over a challenge's missing head:
	// generationSeen is the challenge's generation_seen, nil where it carries none. The host
	// answers by its own record of the session ids it minted and of the contexts whose
	// registration it began. true sends the registration with nothing shown; false reports the
	// context_unknown gap. An error, or no answer within SessionConfig.HostAnswer, takes neither
	// answer: the question is asked again after Periods.Retry.
	ContextIsNew(ctx context.Context, session, context string, generationSeen *time.Time) (bool, error)
	// WithheldCopies tells the host that one catch-up request of context withheld count copies
	// its token no longer sees. An error changes nothing and is not retried.
	WithheldCopies(ctx context.Context, session, context string, count uint64) error
	// WaitsForNewerReader reports a copy that blocks later work until a newer reader reads it.
	// It is called once per Session for each mailbox stream identity, subject and sequence,
	// including across reconnects. An error changes no position and is not retried.
	WaitsForNewerReader(ctx context.Context, c NewerFormatCopy) error
	// AgentStream takes one control of the session's live agent stream, and for a request
	// (ControlReplay, ControlHistory, ControlInterrupt) returns the answer the session sends to
	// the request's reply subject. An error sends no answer.
	AgentStream(ctx context.Context, c AgentStreamControl) ([]byte, error)
}

// SessionConfig is what Start starts a session with.
type SessionConfig struct {
	// Session is the session id (native.ValidNativeSessionID).
	Session string
	// Token is the session's token answer: the context is Token.ContextID(Session), and its
	// admission profile is the host's to read (Session.Token). The session selects no transport.
	Token native.TokenAnswer
	// Topics are the follows the host holds, which a registration of the context sends.
	Topics []string
	// Roles are the role leases the context holds, each the role its claim request named and the
	// granted claim's answer, whose holder must be this session at Presence.ClientInstanceID.
	Roles []HeldRole

	// Servers are the NATS server URLs, which the session dials through natsdial under Plan, with
	// Resolver and Dialer (each nil for the real one).
	Servers  []string
	Plan     natsdial.Plan
	Resolver natsdial.Resolver
	Dialer   natsdial.Dialer
	// NATS are the caller's options for each connection, its credential among them. The session
	// adds the context's reply prefix as the inbox prefix and, after the name the options give
	// (nats.Name), a space and the binary's build (buildversion.ConnectionBuild) where it names
	// one, and sets closed and error handlers of its own, which then call the ones the caller's
	// options set.
	NATS []nats.Option

	// Clock is the clock every period and bound runs on. nil is the wall clock (clock.Real).
	Clock Clock
	// Host is the session's host.
	Host Host
	// Presence is the presence record the session writes, of Session; an empty SessionID is
	// Session's.
	Presence native.Presence

	// Periods are the machine's waits.
	Periods Periods
	// PresencePeriod is the period of the presence write. Zero is DefaultPresencePeriod.
	PresencePeriod time.Duration
	// ReconnectPeriod is the wait after a lost connection, and after a dial pass that failed,
	// before the next pass. Zero is DefaultReconnectPeriod.
	ReconnectPeriod time.Duration
	// StoreAnswer bounds each wait of the session's own on its connection: the flush that confirms
	// its subscriptions, each position read and write, each presence write, and each send's charge
	// and publish acknowledgement. Zero is DefaultStoreAnswer.
	StoreAnswer time.Duration
	// HostAnswer bounds the host's answer to the question over a missing head (Host.ContextIsNew)
	// and to a report with a record key: a call that has not returned by then has its ctx ended,
	// and is taken as no answer. Zero is DefaultHostAnswer.
	HostAnswer time.Duration

	// SourceLimit is the source admission limit, the max_msg_size of ENVOY_NOTIFICATIONS. A send
	// whose message, its headers included, is past it, or past the largest message the server takes
	// from the connection, is refused before anything is sent (Send). Zero is a stream that sets no
	// limit.
	SourceLimit int64
	// Random is the source of each send's publication id (NewPublicationID) and of each context
	// change's change id (Config.NewChangeID), which the session reads one id at a time under a
	// lock of its own. nil is crypto/rand.
	Random io.Reader

	// Retention, BufferFrames, BufferBytes and RoleBuffer are the machine's (Config).
	Retention    RetentionRule
	BufferFrames int
	BufferBytes  int
	RoleBuffer   RoleBuffer

	// OnCount, when not nil, is told each Count the machine or the session makes: every message
	// dropped, and every answer not taken, with its reason. It is called one count at a time, on
	// Start's goroutine during the start and on the session's loop after it, and must not block.
	OnCount func(Count)
	// Logger takes terminal dead-letter ERRORs and one unexpected-answer ERROR per stored
	// copy in each context run. Every other observation is a Count. nil is slog.Default().
	Logger *slog.Logger

	stepMachine func(*Machine, Input) []Effect
}

// Session is a running native session (Start). Its methods are safe for concurrent use.
type Session struct {
	// sid is the session id, and cid the context Start connected.
	sid, cid string
	// mu guards current, the context the session moved to last, which writes the presence and takes
	// the agent-stream controls, token, its token answer, and each change of contexts: Context, Token
	// and ChangeScope read them on any goroutine, and only the loop writes them once Start has
	// returned.
	mu       sync.Mutex
	current  string
	token    native.TokenAnswer
	host     Host
	clock    Clock
	presence native.Presence
	onCount  func(Count)
	logger   *slog.Logger
	// presencePeriod, reconnectPeriod, storeAnswer and hostAnswer are the config's, with their
	// defaults, and sourceLimit and random its own.
	presencePeriod  time.Duration
	reconnectPeriod time.Duration
	storeAnswer     time.Duration
	hostAnswer      time.Duration
	sourceLimit     int64
	// randomMu guards random, which NewPublicationID reads on any goroutine and the loop reads for
	// each change id.
	randomMu sync.Mutex
	random   io.Reader
	dial     dialFunc
	// controlSubject is the session's agent-stream control subject.
	controlSubject string

	// ctx ends when the session closes: every host call, write and dial runs under it.
	ctx    context.Context
	cancel context.CancelFunc
	// work is the loop's one channel; done closes once the loop takes no more work, and finished
	// once everything the session started has stopped.
	work     chan func()
	done     chan struct{}
	finished chan struct{}
	tasks    sync.WaitGroup

	// The loop's own state.
	m             *Machine
	stepMachine   func(*Machine, Input) []Effect
	queue         []Input
	stepping      bool
	contexts      map[string]*contextLink
	timers        map[Timer]*armedTimer
	armed         uint64
	presenceTimer ClockTimer
	presenceBusy  bool
	ending        bool
	stopped       bool
	// report is the session end's report, which EndSession returns once the session has closed.
	report *EndReport
	// topicWaits is where each Follow or Unfollow in progress takes its end, by its ticket, and
	// topicTicket the last ticket given.
	topicWaits  map[uint64]chan<- error
	topicTicket uint64
	// controls holds the reply subjects of the control requests the session took (control).
	controls controlReplies
}

// contextLink is one context's connection and what rides on it.
type contextLink struct {
	// id is the context, live its live subject, and replyStem its reply prefix with the dot that
	// each reply subject under it begins with.
	id, live, replyStem string
	// link is the connection, nil while there is none, of generation gen; lost is the newest
	// generation whose loss its link reported, dialing says a dial pass is under way, and
	// reconnect is the timer of the next.
	link           link
	gen            uint64
	lost           uint64
	dialing        bool
	reconnect      ClockTimer
	controlBarrier *nats.Msg
	controlEpoch   uint64
	// revision is the revision of the context's position key the session holds, and unconfirmed
	// says the start read no record there, which the first write's conflict then finds.
	revision    uint64
	unconfirmed bool
	sourceReady chan struct{}
	sourceTold  bool
	run         uint64
	resuming    bool
	stopWrites  *atomic.Bool
	// pending is each request in flight by its reply token, and slots the token of each slot's.
	pending map[string]*pendingRequest
	slots   map[slot]string
}

// armedTimer is one timer the machine armed, armed on the clock under its arm number.
type armedTimer struct {
	timer ClockTimer
	arm   uint64
}

// Start starts a session: it dials the context's connection, reads and confirms the context's
// position, subscribes, and hands the confirmed subscription to the machine, whose effects the
// session then carries out until EndSession, Suspend or Close. ctx bounds the start alone.
func Start(ctx context.Context, cfg SessionConfig) (*Session, error) {
	clk := cmp.Or[Clock](cfg.Clock, moduleClock{clock.Real()})
	return start(ctx, cfg, clk, dialNATS(&cfg, clk))
}

// start is Start with the dial of each connection dial.
func start(ctx context.Context, cfg SessionConfig, clk Clock, dial dialFunc) (*Session, error) {
	s, err := newSession(cfg, clk, dial)
	if err != nil {
		return nil, err
	}
	c := s.contexts[s.cid]
	c.gen = 1
	l, err := dial(ctx, s.cid, s.linkEvents(c, c.gen))
	if err != nil {
		s.abandon()
		return nil, err
	}
	read, err := s.confirmPosition(ctx, c, l, false, c.stopWrites)
	if err != nil {
		l.Close()
		s.abandon()
		return nil, err
	}
	c.revision = read.Revision
	c.unconfirmed = read.Position == nil
	s.m, err = NewMachine(Config{
		Session: s.sid,
		Contexts: []ContextConfig{{
			ID:       s.cid,
			Scope:    cfg.Token.Scope,
			ReadOnly: cfg.Token.ReadOnly,
			Projects: cfg.Token.Projects,
			Topics:   cfg.Topics,
			Position: read.Position,
			Roles:    cfg.Roles,
		}},
		Periods:      cfg.Periods,
		Retention:    cfg.Retention,
		BufferFrames: cfg.BufferFrames,
		BufferBytes:  cfg.BufferBytes,
		RoleBuffer:   cfg.RoleBuffer,
		NewRequestID: id.New,
		NewChangeID:  s.newChangeID,
	})
	if err == nil {
		s.controls.begin(c)
		err = s.subscribe(ctx, c, l)
	}
	if err != nil {
		l.Close()
		s.abandon()
		return nil, err
	}
	go s.run()
	s.post(func() {
		if !c.unconfirmed {
			s.savedSourcePlace(c, read.Position)
		}
		s.linkUp(c, c.gen, l)
		s.armPresence()
	})
	return s, nil
}

// newSession is the session cfg describes, not yet connected, or why cfg describes none.
func newSession(cfg SessionConfig, clk Clock, dial dialFunc) (*Session, error) {
	if !native.ValidNativeSessionID(cfg.Session) {
		return nil, fmt.Errorf("nativeclient: %q is not a session id of the native path", cfg.Session)
	}
	if cfg.Host == nil {
		return nil, errors.New("nativeclient: SessionConfig.Host is nil")
	}
	for _, h := range cfg.Roles {
		if err := holderIs(cfg.Session, cfg.Presence.ClientInstanceID, h); err != nil {
			return nil, err
		}
	}
	if cfg.PresencePeriod < 0 || cfg.ReconnectPeriod < 0 || cfg.StoreAnswer < 0 || cfg.HostAnswer < 0 {
		return nil, errors.New("nativeclient: a period is negative")
	}
	if cfg.SourceLimit < 0 {
		return nil, fmt.Errorf("nativeclient: the source limit is %d bytes; it must not be negative", cfg.SourceLimit)
	}
	cfg.Random = cmp.Or[io.Reader](cfg.Random, rand.Reader)
	switch cfg.Presence.SessionID {
	case "":
		cfg.Presence.SessionID = cfg.Session
	case cfg.Session:
	default:
		return nil, fmt.Errorf("nativeclient: the presence record is session %q's, not %q's", cfg.Presence.SessionID, cfg.Session)
	}
	cid, err := cfg.Token.ContextID(cfg.Session)
	if err != nil {
		return nil, fmt.Errorf("nativeclient: the token answer names no context: %w", err)
	}
	c, err := newContextLink(cfg.Session, cid)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	stepMachine := cfg.stepMachine
	if stepMachine == nil {
		stepMachine = (*Machine).Step
	}
	s := &Session{
		sid:             cfg.Session,
		cid:             cid,
		current:         cid,
		token:           cfg.Token,
		host:            cfg.Host,
		clock:           clk,
		presence:        cfg.Presence,
		onCount:         cfg.OnCount,
		logger:          cmp.Or(cfg.Logger, slog.Default()),
		presencePeriod:  cmp.Or(cfg.PresencePeriod, DefaultPresencePeriod),
		reconnectPeriod: cmp.Or(cfg.ReconnectPeriod, DefaultReconnectPeriod),
		storeAnswer:     cmp.Or(cfg.StoreAnswer, DefaultStoreAnswer),
		hostAnswer:      cmp.Or(cfg.HostAnswer, DefaultHostAnswer),
		sourceLimit:     cfg.SourceLimit,
		random:          cfg.Random,
		dial:            dial,
		controlSubject:  contracts.AgentStreamControlSubject(cfg.Session),
		ctx:             ctx,
		cancel:          cancel,
		work:            make(chan func(), messageBuffer),
		done:            make(chan struct{}),
		finished:        make(chan struct{}),
		contexts:        map[string]*contextLink{},
		timers:          map[Timer]*armedTimer{},
		topicWaits:      map[uint64]chan<- error{},
		stepMachine:     stepMachine,
	}
	s.contexts[cid] = c
	return s, nil
}

// newContextLink is context cid of session sid, with no connection yet.
func newContextLink(sid, cid string) (*contextLink, error) {
	live, err := native.SessionLiveSubject(sid, cid)
	if err != nil {
		return nil, fmt.Errorf("nativeclient: %w", err)
	}
	prefix, err := native.SessionReplyPrefix(sid, cid)
	if err != nil {
		return nil, fmt.Errorf("nativeclient: %w", err)
	}
	return &contextLink{id: cid, live: live, replyStem: prefix + ".", stopWrites: &atomic.Bool{}, sourceReady: make(chan struct{}), pending: map[string]*pendingRequest{}, slots: map[slot]string{}}, nil
}

// abandon ends a session whose start failed, before its loop ran.
func (s *Session) abandon() {
	s.cancel()
	close(s.done)
	close(s.finished)
}

// A direct get may lag the leader. Rewriting its value conditionally confirms it; an absent read
// cannot be confirmed this way, so its first-write conflict must reconcile the record it finds.
func (s *Session) confirmPosition(ctx context.Context, c *contextLink, l link, running bool, stopped *atomic.Bool) (positionRead, error) {
	for {
		rctx, cancel := clock.WithShownTimeout(s.clock, ctx, s.storeAnswer)
		read, err := l.ReadPosition(rctx)
		if err != nil || read.Position == nil {
			cancel()
			return read, err
		}
		if stopped.Load() {
			cancel()
			return read, errWritesStopped
		}
		stored, err := l.WritePosition(rctx, *read.Position, read.Revision)
		cancel()
		switch {
		case err == nil:
			read.Revision = stored
			return read, nil
		case errors.Is(err, jetstream.ErrKeyRevisionMismatch):
			count := func() { s.count(c.id, CountPositionConflict, fmt.Sprintf("revision %d", read.Revision)) }
			if running {
				s.post(count)
			} else {
				count()
			}
			if ctx.Err() != nil {
				return read, ctx.Err()
			}
		default:
			return read, err
		}
	}
}

// subscribe subscribes context c's connection l to the context's live subject, the session's
// agent-stream control subject and the context's reply prefix, and confirms them with a flush.
func (s *Session) subscribe(ctx context.Context, c *contextLink, l link) error {
	fctx, cancel := clock.WithShownTimeout(s.clock, ctx, s.storeAnswer)
	defer cancel()
	return l.Subscribe(fctx, []string{c.live, s.controlSubject, c.replyStem + "*"})
}

// linkEvents are the events of context c's connection of generation gen, each posted to the loop.
func (s *Session) linkEvents(c *contextLink, gen uint64) linkEvents {
	return linkEvents{
		lost: func() { s.post(func() { s.linkLost(c, gen) }) },
		failed: func(err error) {
			s.post(func() { s.count(c.id, CountNATSError, err.Error()) })
		},
	}
}

// Context is the id of the context the session moved to last (ChangeScope), its token answer's
// ContextID.
func (s *Session) Context() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

// Token is the token answer of the context the session moved to last, whose admission profile the
// host picks a transport by.
func (s *Session) Token() native.TokenAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token
}

// Views is a copy of the state of each context the session holds (Machine.View), by context id.
func (s *Session) Views(ctx context.Context) (map[string]ContextView, error) {
	return onLoop(s, ctx, func() map[string]ContextView {
		views := make(map[string]ContextView, len(s.contexts))
		for id := range s.contexts {
			if v, ok := s.m.View(id); ok {
				views[id] = v
			}
		}
		return views
	})
}

// onLoop runs f on the session's loop and returns what f returns, or ErrClosed once the loop
// takes no more work, or ctx's error first.
func onLoop[T any](s *Session, ctx context.Context, f func() T) (T, error) {
	var none T
	got := make(chan T, 1)
	if !s.post(func() { got <- f() }) {
		return none, ErrClosed
	}
	select {
	case v := <-got:
		return v, nil
	case <-s.done:
		return none, ErrClosed
	case <-ctx.Done():
		return none, ctx.Err()
	}
}

// ChangeScope moves the session from the context it moved to last to the context token names, in
// the scope change's order (the ChangeScope input): the new context connects on a connection of its
// own, registers with the follows topics and reads its merged view up to its registration marker;
// the old one ends its open calls, its unsaved reports and, for at most two Periods.Heartbeat, its
// owed writes and receipts, retires once the new registration is in force, and its connection
// closes after the retirement's final answer. A message the host answered wait or an error for goes
// to the new context where its access and topics admit it. It returns the new context's id once the
// machine holds it and its connection is subscribed, or ctx's error first, when the move goes on. A
// context the session still holds from an earlier change keeps its connection and starts again on
// it once its earlier run and that run's sent retirement have ended, which ChangeScope does not
// wait for.
func (s *Session) ChangeScope(ctx context.Context, token native.TokenAnswer, topics []string) (string, error) {
	cid, err := token.ContextID(s.sid)
	if err != nil {
		return "", fmt.Errorf("nativeclient: the token answer names no context: %w", err)
	}
	if s.holds(cid) {
		type move struct {
			held bool
			err  error
		}
		back, err := onLoop(s, ctx, func() move {
			if c := s.contexts[cid]; c != nil {
				return move{held: true, err: s.changeScope(c, nil, token, topics, nil)}
			}
			return move{}
		})
		switch {
		case err != nil:
			return "", err
		case back.err != nil:
			return "", back.err
		case back.held:
			return cid, nil
		}
	}
	c, err := newContextLink(s.sid, cid)
	if err != nil {
		return "", err
	}
	c.gen = 1
	l, err := s.dial(ctx, cid, s.linkEvents(c, c.gen))
	if err != nil {
		return "", err
	}
	read, err := s.confirmPosition(ctx, c, l, true, c.stopWrites)
	if err != nil {
		l.Close()
		return "", err
	}
	c.revision = read.Revision
	c.unconfirmed = read.Position == nil
	if _, err := onLoop(s, s.ctx, func() struct{} { s.controls.begin(c); return struct{}{} }); err != nil {
		l.Close()
		return "", err
	}
	if err := s.subscribe(ctx, c, l); err != nil {
		l.Close()
		s.post(func() { s.endControls(c) })
		return "", err
	}
	moved := make(chan error, 1)
	s.adopt(l, func() { moved <- s.changeScope(c, l, token, topics, read.Position) })
	select {
	case err := <-moved:
		if err != nil {
			return "", err
		}
		return cid, nil
	case <-s.done:
		return "", ErrClosed
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (s *Session) holds(cid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.contexts[cid] != nil
}

// changeScope hands the machine the scope change to context c, whose connection l is subscribed,
// and takes c's connection once the machine holds c. l is nil for a context the session holds.
func (s *Session) changeScope(c *contextLink, l link, token native.TokenAnswer, topics []string, position *native.NativePosition) error {
	var why string
	switch {
	case s.ending:
		why = "the session is ending"
	case l != nil && s.contexts[c.id] != nil:
		why = "the session holds context " + c.id + " already"
	}
	if why == "" {
		var pending *contextState
		held := s.m.contexts[c.id]
		if held != nil {
			pending = held.returning
		}
		s.step(ChangeScope{Now: s.now(), From: s.current, To: ContextConfig{
			ID:       c.id,
			Scope:    token.Scope,
			ReadOnly: token.ReadOnly,
			Projects: token.Projects,
			Topics:   topics,
			Position: position,
		}})
		if n := s.m.contexts[c.id]; n == nil || n == held && n.returning == pending {
			why = "the machine took no scope change to it (an invalid_scope_change count says why)"
		}
	}
	if why != "" {
		if l != nil {
			s.endControls(c)
			l.Close()
		}
		return fmt.Errorf("nativeclient: no scope change to context %s: %s", c.id, why)
	}
	s.mu.Lock()
	s.contexts[c.id] = c
	s.current, s.token = c.id, token
	s.mu.Unlock()
	if l != nil {
		if !c.unconfirmed {
			s.savedSourcePlace(c, position)
		}
		s.linkUp(c, c.gen, l)
	} else {
		s.writePresence()
	}
	return nil
}

// View is a copy of the state of the context the session moved to last (Machine.View).
func (s *Session) View(ctx context.Context) (ContextView, error) {
	return onLoop(s, ctx, func() ContextView {
		v, _ := s.m.View(s.current)
		return v
	})
}

// EndSession ends the session itself, which the host calls when the session ends and never at a
// suspension (EndSession, the input): the machine stops the context's registration and its
// recovery, sends the retirement of every context at once, asks again after an unavailable answer,
// and once every retirement has its final answer the session closes. It returns the report of
// every retirement answer, a retried one included, once the session has closed, or ctx's error
// first, when the end goes on without the caller.
func (s *Session) EndSession(ctx context.Context) (EndReport, error) {
	if !s.post(s.end) {
		return EndReport{}, ErrClosed
	}
	select {
	case <-s.finished:
		if s.report == nil {
			return EndReport{}, errors.New("nativeclient: the session closed before its end reported")
		}
		return *s.report, nil
	case <-ctx.Done():
		return EndReport{}, ctx.Err()
	}
}

// Suspend closes the session with every context still registered, for a session that returns
// later under the same id: it retires nothing and starts no other work, and the connection closes
// once every host call already made has returned and every position write already permitted is
// durable, so the resumed session gives its host no handled copy again. A session that is ending
// is not suspended.
func (s *Session) Suspend(ctx context.Context) error {
	taken := make(chan error, 1)
	if !s.post(func() {
		if s.ending {
			taken <- ErrEnding
			return
		}
		taken <- nil
		s.step(Suspend{Now: s.now()})
	}) {
		return ErrClosed
	}
	select {
	case err := <-taken:
		if err != nil {
			return err
		}
	case <-s.done:
		// The loop stopped: the session closes, and Suspend returns once its teardown has ended.
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-s.finished:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close closes the session at once, as it stands: it sends nothing more, ends every host call and
// write in flight, and closes the connection. It returns once everything the session started has
// stopped.
func (s *Session) Close() error {
	s.post(func() { s.stopped = true })
	<-s.finished
	return nil
}

// post hands f to the loop, and reports false once the loop takes no more work.
func (s *Session) post(f func()) bool {
	select {
	case <-s.done:
		return false
	default:
	}
	select {
	case s.work <- f:
		return true
	case <-s.done:
		return false
	}
}

// run is the session's loop: it takes each piece of work in turn until the session stops, then
// ends everything the session started.
func (s *Session) run() {
	for !s.stopped {
		(<-s.work)()
	}
	close(s.done)
	s.cancel()
	for _, a := range s.timers {
		a.timer.Stop()
	}
	if s.presenceTimer != nil {
		s.presenceTimer.Stop()
	}
	for _, c := range s.contexts {
		if c.reconnect != nil {
			c.reconnect.Stop()
		}
		if c.link != nil {
			c.link.Close()
		}
	}
	s.tasks.Wait()
	close(s.finished)
}

// now is the moment the loop takes an input at.
func (s *Session) now() time.Time {
	return s.clock.Now()
}

// count tells OnCount of one count of context cid.
func (s *Session) count(cid, reason, detail string) {
	if s.onCount != nil {
		s.onCount(Count{Context: cid, Reason: reason, Detail: detail})
	}
}

// step hands in to the machine and carries out the effects it returns, in order. An input an
// effect makes (a request that could not go out) waits until the effects before it have run.
func (s *Session) step(in Input) {
	s.queue = append(s.queue, in)
	if s.stepping {
		return
	}
	s.stepping = true
	for len(s.queue) > 0 && !s.stopped {
		next := s.queue[0]
		s.queue = s.queue[1:]
		for _, e := range s.stepMachine(s.m, next) {
			s.apply(e)
		}
		s.settleSavedSources()
	}
	s.queue = nil
	s.stepping = false
}

// apply carries out one effect.
func (s *Session) apply(e Effect) {
	switch e := e.(type) {
	case SendTail:
		s.requestOn(e.Context, e)
	case SendCatchup:
		s.requestOn(e.Context, e)
	case SendInherited:
		s.requestOn(e.Context, e)
	case SendRegistration:
		s.requestOn(e.Context, e)
	case SendDeadLetter:
		s.requestOn(e.Context, e)
	case DeadLetterRefused:
		message := "a refused message has no dead letter: catch-up refused it with an answer that no retry can change"
		if e.Retrying {
			message = "a refused message is held: catch-up returned an unexpected nonfinal dead-letter answer"
		}
		s.logger.Error(message,
			"session", s.sid, "context", e.Context, "mailbox_subject", e.MailboxSubject, "mailbox_seq", e.MailboxSeq, "mailbox_stream_id", e.MailboxStreamID,
			"publication_digest", e.PublicationDigest, "reason", e.Reason, "detail", e.Detail, "refusal", string(e.Code))
	case SendRetirement:
		s.requestOn(e.Context, e)
	case SendFollow:
		s.requestOn(e.Context, e)
	case SendUnfollow:
		s.requestOn(e.Context, e)
	case TopicsChanged:
		if wait := s.topicWaits[e.Ticket]; wait != nil {
			delete(s.topicWaits, e.Ticket)
			wait <- e.Err
		}
	case DropChange:
		if c := s.contexts[e.Context]; c != nil {
			c.dropChange(e)
		}
	case SendReceipt:
		s.requestOn(e.Context, e)
	case ReadLease:
		s.requestOn(e.Context, e)
	case SendRoleCatchup:
		s.requestOn(e.Context, e)
	case Deliver:
		s.deliver(e)
	case ReportGap:
		s.reportGap(e)
	case AskContextIsNew:
		s.askContextIsNew(e)
	case WithheldCopies:
		s.tasks.Go(func() {
			_ = s.host.WithheldCopies(s.ctx, s.sid, e.Context, e.Count)
		})
	case WaitsForNewerReader:
		s.tasks.Go(func() {
			_ = s.host.WaitsForNewerReader(s.ctx, e.Copy)
		})
	case WritePosition:
		s.writePosition(e)
	case StopPositionWrites:
		if c := s.contexts[e.Context]; c != nil {
			c.endWrites()
		}
	case ResumeContext:
		s.resumeContext(e.Context)
	case Arm:
		s.arm(e.Timer, e.At)
	case Disarm:
		if a := s.timers[e.Timer]; a != nil {
			a.timer.Stop()
			delete(s.timers, e.Timer)
		}
	case Count:
		if s.onCount != nil {
			s.onCount(e)
		}
	case EndReport:
		s.report = &e
	case Close:
		s.closeContext(e.Context)
	}
}

// requestOn sends request effect e on context cid's connection.
func (s *Session) requestOn(cid string, e Effect) {
	if c := s.contexts[cid]; c != nil {
		s.request(c, e)
	}
}

// closeContext closes context cid's connection, after a scope change, or every connection and the
// session itself for "".
func (s *Session) closeContext(cid string) {
	if cid == "" {
		s.stopped = true
		return
	}
	c := s.contexts[cid]
	if c == nil {
		return
	}
	if c.reconnect != nil {
		c.reconnect.Stop()
	}
	if c.link != nil {
		c.link.Close()
	}
	s.endControls(c)
	s.mu.Lock()
	delete(s.contexts, cid)
	s.mu.Unlock()
}

type handleCallKey struct{}

type handleCall struct {
	context string
	ticket  uint64
}

// deliver gives the host the copy of e.
func (s *Session) deliver(e Deliver) {
	c := s.contexts[e.Context]
	if c == nil {
		return
	}
	ready := c.sourceReady
	s.tasks.Go(func() {
		select {
		case <-ready:
		case <-s.ctx.Done():
			return
		}
		if s.ctx.Err() != nil {
			return
		}
		ctx := context.WithValue(s.ctx, handleCallKey{}, handleCall{context: e.Context, ticket: e.Ticket})
		outcome, err := s.host.Handle(ctx, e.Copy)
		s.post(func() { s.hostAnswered(e.Context, e.Ticket, outcome, err) })
	})
}

func (s *Session) savedSourcePlace(c *contextLink, p *native.NativePosition) {
	if c.sourceTold {
		return
	}
	c.sourceTold = true
	var source *SourcePlace
	if p != nil && p.SourceStreamID != "" && p.SourceSeq != 0 {
		source = &SourcePlace{StreamID: p.SourceStreamID, Seq: p.SourceSeq}
	}
	ready := c.sourceReady
	s.tasks.Go(func() {
		defer close(ready)
		s.host.SavedSourcePlace(s.ctx, s.sid, c.id, source)
	})
}

func (s *Session) settleSavedSources() {
	for cid, c := range s.contexts {
		if c.sourceTold || !c.unconfirmed && !(c.resuming && s.m.ending) {
			continue
		}
		mc := s.m.contexts[cid]
		if mc == nil {
			continue
		}
		if mc.writing != nil || mc.writeQueued {
			continue
		}
		if s.m.ending || mc.leaving() || (mc.reg != nil && mc.reg.failed != nil) {
			s.savedSourcePlace(c, nil)
		}
	}
}

// reportGap bounds a keyed report's answer. A result after its deadline is no answer even when the
// host stored the gap: its retry uses the same record key and can answer already-applied.
func (s *Session) reportGap(e ReportGap) {
	s.tasks.Go(func() {
		ctx, cancel := s.ctx, context.CancelFunc(func() {})
		if e.Gap.RecordKey != "" {
			ctx, cancel = clock.WithShownTimeout(s.clock, s.ctx, s.hostAnswer)
		}
		outcome, err := s.host.ReportGap(ctx, e.Gap)
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		cancel()
		s.post(func() { s.hostAnswered(e.Context, e.Ticket, outcome, err) })
	})
}

// askContextIsNew takes neither answer after its deadline, even when the host returns no error.
func (s *Session) askContextIsNew(e AskContextIsNew) {
	s.tasks.Go(func() {
		ctx, cancel := clock.WithShownTimeout(s.clock, s.ctx, s.hostAnswer)
		isNew, err := s.host.ContextIsNew(ctx, s.sid, e.Context, e.GenerationSeen)
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		cancel()
		s.post(func() {
			s.step(ContextIsNewAnswer{Now: s.now(), Context: e.Context, Ticket: e.Ticket, New: isNew, Err: err})
		})
	})
}

func (s *Session) hostAnswered(cid string, ticket uint64, outcome HostOutcome, err error) {
	switch {
	case err != nil:
		outcome = HostError
	case outcome == HostApplied, outcome == HostAlreadyApplied, outcome == HostWait, outcome == HostError, outcome == HostUnopened:
	default:
		outcome = HostError
	}
	s.step(HostAnswer{Now: s.now(), Context: cid, Ticket: ticket, Outcome: outcome})
}

// writePosition writes the position of e by a compare-and-set on the revision the session holds.
// Once a scope change stops waiting for the write (StopPositionWrites), or the context starts again
// (ResumeContext), it makes no further attempt and gives the machine no answer.
// A write whose answer is lost (a positions.Outage: no answer within StoreAnswer, or the
// connection gone) may have landed or not. The session then reads the key by its direct get and
// sends the write again conditional on the first attempt's revision, never on the revision it
// read: where the first attempt landed, a replica that has applied it answers its new revision,
// and a write on that revision would store the same position a second time. On the first
// attempt's revision the bucket refuses the second attempt where the first landed and stores it
// where it did not, so the write takes one revision of the key either way. A refusal for a
// revision the key moved past confirms the write when a read finds e's position: the read after
// the loss, or else one made on the refusal, since a replica that had not yet applied the first
// attempt answers the read after the loss with the record before it. Any other refusal is a
// failed write the machine asks again, at the revision read. The conflict of a first write after a
// start that read no record takes the record the key holds as the stream's leader confirms it
// (confirmPosition), never the bytes a read gives (PositionFound).
func (s *Session) writePosition(e WritePosition) {
	c := s.contexts[e.Context]
	if c == nil || c.link == nil {
		s.step(PositionWriteFailed{Now: s.now(), Context: e.Context, Write: e.Write})
		return
	}
	l, revision, unconfirmed, run, stopped := c.link, c.revision, c.unconfirmed, c.run, c.stopWrites
	s.tasks.Go(func() {
		stored, err := s.storePosition(l, e.Position, revision)
		var read positionRead
		var readErr error
		// held says the read after a lost answer found e's position.
		held := false
		if lost := (*positions.Outage)(nil); errors.As(err, &lost) && !stopped.Load() {
			read, readErr = s.loadPosition(l)
			held = readErr == nil && read.holds(e.Position)
			if !stopped.Load() {
				stored, err = s.storePosition(l, e.Position, revision)
			}
		}
		conflict := errors.Is(err, jetstream.ErrKeyRevisionMismatch)
		switch {
		case stopped.Load():
		case conflict && unconfirmed:
			// The record the first write met is the start's, whatever bytes a replica gives for
			// it: a position carries no attempt, so a replica catching up can give a record equal
			// to e's while the leader holds a later one.
			read, readErr = s.confirmPosition(s.ctx, c, l, true, stopped)
		case conflict && !held:
			read, readErr = s.loadPosition(l)
		}
		s.post(func() {
			if s.contexts[e.Context] != c || c.run != run {
				return
			}
			if err == nil {
				c.revision, c.unconfirmed = stored, false
				s.savedSourcePlace(c, nil)
			}
			if stopped.Load() {
				return
			}
			switch {
			case err == nil:
				s.step(PositionWritten{Now: s.now(), Context: e.Context, Write: e.Write})
				return
			case conflict:
				s.count(e.Context, CountPositionConflict, fmt.Sprintf("revision %d", revision))
				if readErr == nil {
					c.revision = read.Revision
					if c.unconfirmed && read.Position != nil {
						c.unconfirmed = false
						s.savedSourcePlace(c, read.Position)
						s.step(PositionFound{Now: s.now(), Context: e.Context, Write: e.Write, Position: *read.Position})
						return
					}
					if read.holds(e.Position) {
						s.step(PositionWritten{Now: s.now(), Context: e.Context, Write: e.Write})
						return
					}
				}
			}
			s.step(PositionWriteFailed{Now: s.now(), Context: e.Context, Write: e.Write})
		})
	})
}

// storePosition writes p on l by a compare-and-set on revision, within one StoreAnswer on the
// session's clock.
func (s *Session) storePosition(l link, p native.NativePosition, revision uint64) (uint64, error) {
	ctx, cancel := clock.WithShownTimeout(s.clock, s.ctx, s.storeAnswer)
	defer cancel()
	return l.WritePosition(ctx, p, revision)
}

// loadPosition reads the context's position on l by its direct get, within one StoreAnswer on the
// session's clock.
func (s *Session) loadPosition(l link) (positionRead, error) {
	ctx, cancel := clock.WithShownTimeout(s.clock, s.ctx, s.storeAnswer)
	defer cancel()
	return l.ReadPosition(ctx)
}

// arm arms timer t for at on the clock, in place of any time it was armed for.
func (s *Session) arm(t Timer, at time.Time) {
	if a := s.timers[t]; a != nil {
		a.timer.Stop()
	}
	s.armed++
	arm := s.armed
	timer := s.clock.AfterFunc(at.Sub(s.clock.Now()), func() {
		s.post(func() { s.fired(t, arm, at) })
	})
	s.timers[t] = &armedTimer{timer: timer, arm: arm}
}

// fired hands the machine timer t, armed under arm for at, unless it was armed again or disarmed
// since. The clock fires a timer at its moment or later, so the input is at least at.
func (s *Session) fired(t Timer, arm uint64, at time.Time) {
	if a := s.timers[t]; a == nil || a.arm != arm {
		return
	}
	delete(s.timers, t)
	now := s.now()
	if now.Before(at) {
		now = at
	}
	s.step(TimerFired{Now: now, Timer: t})
}

// message takes msg, which context c's connection of generation gen took.
func (s *Session) message(c *contextLink, gen uint64, msg *nats.Msg) {
	if s.contexts[c.id] != c || c.gen != gen || c.link == nil {
		return
	}
	if msg == c.controlBarrier {
		s.controls.drained(c, c.controlEpoch)
		c.controlBarrier = nil
		s.drainControls()
		return
	}
	switch {
	case msg.Subject == c.live:
		s.step(LiveMessage{Now: s.now(), Context: c.id, Header: msg.Header, Data: msg.Data})
	case msg.Subject == s.controlSubject:
		if c.id == s.current {
			// The context the session moved to last takes the controls; an old context's
			// connection, which a scope change closes, sees them too until it does.
			s.control(c, msg)
		}
	case strings.HasPrefix(msg.Subject, c.replyStem):
		s.reply(c, msg)
	}
}

// linkUp takes context c's connection l of generation gen, subscribed and confirmed: the machine
// is told, and the connection's messages flow to the loop from here on.
func (s *Session) linkUp(c *contextLink, gen uint64, l link) {
	if s.contexts[c.id] != c || gen != c.gen || c.lost >= gen {
		// Closed, replaced, or lost before the loop took it.
		l.Close()
		if gen == c.gen {
			s.endControls(c)
		}
		if s.contexts[c.id] == c && gen == c.gen {
			s.scheduleReconnect(c)
		}
		return
	}
	c.link = l
	if c.resuming {
		s.resumePosition(c)
	} else {
		s.step(Subscribed{Now: s.now(), Context: c.id})
	}
	s.tasks.Go(func() {
		l.Forward(func(msg *nats.Msg) bool {
			return s.post(func() { s.message(c, gen, msg) })
		})
	})
	s.drainControls()
	if !s.ending {
		s.writePresence()
	}
}

// linkLost takes the loss of context c's connection of generation gen: the machine is told, every
// request in flight on it ends, and a new connection follows after ReconnectPeriod.
func (s *Session) linkLost(c *contextLink, gen uint64) {
	c.lost = max(c.lost, gen)
	if s.contexts[c.id] != c || gen != c.gen || c.link == nil {
		return
	}
	c.link.Close()
	s.endControls(c)
	c.link = nil
	c.endRequests()
	s.step(Disconnected{Now: s.now(), Context: c.id})
	s.scheduleReconnect(c)
}

func (c *contextLink) endWrites() {
	c.stopWrites.Store(true)
	c.stopWrites = &atomic.Bool{}
}

func (s *Session) resumeContext(cid string) {
	c := s.contexts[cid]
	if c == nil {
		return
	}
	c.run++
	c.endWrites()
	c.resuming, c.unconfirmed = true, false
	c.sourceReady, c.sourceTold = make(chan struct{}), false
	for token, p := range c.pending {
		if !p.slot.kind.role() {
			c.endRequest(token, p)
		}
	}
	s.resumePosition(c)
}

func (s *Session) resumePosition(c *contextLink) {
	if c.link == nil {
		return
	}
	if s.ending {
		c.resuming = false
		s.step(Subscribed{Now: s.now(), Context: c.id})
		return
	}
	l, run, stopped := c.link, c.run, c.stopWrites
	s.tasks.Go(func() {
		read, err := s.confirmPosition(s.ctx, c, l, true, stopped)
		s.post(func() {
			if s.contexts[c.id] != c || c.run != run || c.link != l {
				return
			}
			if err != nil {
				s.count(c.id, CountReconnectFailed, err.Error())
				s.linkLost(c, c.gen)
				return
			}
			c.resuming = false
			c.revision, c.unconfirmed = read.Revision, read.Position == nil
			if !c.unconfirmed {
				s.savedSourcePlace(c, read.Position)
			}
			s.step(ContextResumed{Now: s.now(), Context: c.id, Position: read.Position})
			s.step(Subscribed{Now: s.now(), Context: c.id})
		})
	})
}

// scheduleReconnect arms context c's next dial pass for ReconnectPeriod from now.
func (s *Session) scheduleReconnect(c *contextLink) {
	if s.stopped {
		return
	}
	if c.reconnect != nil {
		c.reconnect.Stop()
	}
	c.reconnect = s.clock.AfterFunc(s.reconnectPeriod, func() {
		s.post(func() { s.redial(c) })
	})
}

// redial dials context c's connection again, subscribes it and confirms the subscriptions, on a
// goroutine of its own. A session that is ending dials too: the connection carries the context's
// retirement, though the machine recovers nothing else on it.
func (s *Session) redial(c *contextLink) {
	if s.contexts[c.id] != c || c.link != nil || c.dialing {
		return
	}
	c.dialing = true
	c.gen++
	gen := c.gen
	s.controls.begin(c)
	s.tasks.Go(func() {
		l, err := s.dial(s.ctx, c.id, s.linkEvents(c, gen))
		if err == nil {
			if err = s.subscribe(s.ctx, c, l); err != nil {
				l.Close()
			}
		}
		if err != nil {
			s.post(func() {
				if gen != c.gen {
					return
				}
				c.dialing = false
				s.endControls(c)
				s.count(c.id, CountReconnectFailed, err.Error())
				if s.contexts[c.id] == c {
					s.scheduleReconnect(c)
				}
			})
			return
		}
		s.adopt(l, func() {
			if gen == c.gen {
				c.dialing = false
			}
			s.linkUp(c, gen, l)
		})
	})
}

// adopt hands the loop f, which takes connection l, and closes l should the loop stop before it
// runs f.
func (s *Session) adopt(l link, f func()) {
	taken := make(chan struct{})
	if s.post(func() {
		close(taken)
		f()
	}) {
		select {
		case <-taken:
			return
		case <-s.done:
		}
	}
	l.Close()
}

// armPresence arms the next presence write, PresencePeriod from now.
func (s *Session) armPresence() {
	s.presenceTimer = s.clock.AfterFunc(s.presencePeriod, func() {
		s.post(func() {
			if s.ending {
				return
			}
			s.armPresence()
			s.writePresence()
		})
	})
}

// writePresence writes the session's presence record on the context's connection, unless one is
// in flight or there is no connection; the next period writes again.
func (s *Session) writePresence() {
	c := s.contexts[s.current]
	if c == nil || c.link == nil || s.presenceBusy {
		return
	}
	s.presenceBusy = true
	l, record := c.link, s.presence
	s.tasks.Go(func() {
		ctx, cancel := clock.WithShownTimeout(s.clock, s.ctx, s.storeAnswer)
		err := l.WritePresence(ctx, record)
		cancel()
		s.post(func() {
			s.presenceBusy = false
			if err != nil {
				s.count(c.id, CountPresenceFailed, err.Error())
			}
		})
	})
}

// end begins the session's end: the presence writes stop, and the machine takes EndSession.
func (s *Session) end() {
	if s.ending {
		return
	}
	s.ending = true
	if s.presenceTimer != nil {
		s.presenceTimer.Stop()
	}
	s.step(EndSession{Now: s.now()})
}
