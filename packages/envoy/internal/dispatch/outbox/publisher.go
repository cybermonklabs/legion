package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/roleresolution"
)

const (
	batchSize = 100
	// dispatchTopicPrefix is the prefix of every owner's topic family: an issue's, a document's
	// and a project's events are published under it. bus.DispatchTopicPrefix says who may publish
	// there.
	dispatchTopicPrefix = bus.DispatchTopicPrefix
	// mentionPendingDelay is how long an event waits when a copy of it was held back for a
	// mention still being sent to that session (sendState waiting): long enough for the relay that
	// holds the send to settle it, short enough that the copy follows a failed send promptly.
	mentionPendingDelay = 2 * time.Second
	// recordTimeout bounds the write of a batch's or a pass's outcome (recordBatch,
	// recordExpiredCopies), which a stopping process still makes after its context has ended: one
	// statement, and before a batch's the read of the roles its mention receipts' sessions claimed
	// (sessionsInARole), each of which a healthy database answers in milliseconds, so a write that
	// takes longer is left undone, and the batch, or the row, is read again. Where the database
	// refuses a batch's statement for its data, the same one bound covers that statement and those
	// that then record its owners one by one (settleAndRecord). It bounds the one read a turn
	// starts with too (readPriorSends): a holder that waits longer sends nothing meanwhile, so it
	// gives the turn up. The ends of a batch's refused copies (endUntakenSends) have it once
	// together, before the batch's record has it.
	recordTimeout = 5 * time.Second
	// claimTimeout bounds the expiry pass's claim (claimExpiredCopies), which runs outside the
	// pass's own context so that one ending mid-statement cannot leave its rows claimed for the
	// claim it took. It is one statement too, so it is given the bound its pass's write is given.
	// The statement that opens a batch's role tries (openRoleTries) is given it for the same reasons.
	claimTimeout = recordTimeout
)

type Publisher interface {
	// WindowUntil starts one batch's sends: each is sent without waiting for NATS's answer, all on
	// one connection or not at all, in no order of its own, and none written at or past deadline,
	// which a send past it answers bus.ErrWindowDeadline (bus.Client.WindowUntil); sendChains keeps
	// the order per owner and destination, and sends a chain's run of plain publishes as one fast
	// batch of the window, which the stream stores in order and never past a missing message. A
	// nil deadline is none.
	WindowUntil(deadline func() time.Time) bus.Sender
	// Connected is the fence: whether the outbox's reply path is confirmed in a connection life
	// still current (bus.ReplyPath.Connected). A standby takes the publisher hold only while it
	// is, and a holder whose fence has stayed shut for natsLossGrace releases the hold.
	Connected() bool
	// ConnectionChanged returns a channel closed at the reply path's next change of status
	// (bus.ReplyPath.ConnectionChanged).
	ConnectionChanged() <-chan struct{}
}

type Deps struct {
	// Store is what the outbox reads and records events through, and its pool is the one the
	// publisher hold is taken and renewed on. cmd/dispatch gives it a store on a pool of its own
	// (store.Pool.Outbox), so the requests queued on the shared pool never hold a publish or a
	// renewal back.
	Store       *store.Store
	UnsentReads *store.Pool
	// Instance is the identity that the process's database sessions carry (store.WithIdentity), which
	// the publisher hold's row then names, so that a process that replaces it can find them.
	Instance        uuid.UUID
	Publisher       Publisher
	SessionCopyForm subjectnames.SessionCopyForm
	// Broker appends the outbox's own events. Without Events it also wakes the outbox for every event
	// this process commits.
	Broker *events.Broker
	// Events wakes the outbox after every commit of an event, whichever process made it, and after
	// each commit that returns an architect copy (ArchitectReturnsPayload): cmd/dispatch passes its
	// listener hub's wake on events.EventsChannel. With nil, Broker alone wakes it, and no event and
	// no architect return that another process commits does.
	Events <-chan struct{}
	// Listen dials the outbox's LISTEN connection (pglisten.Listener.Dial). cmd/dispatch uses
	// store.Pool.Dedicated with store.OutboxListenerApplicationName.
	Listen             func(ctx context.Context) (*pgx.Conn, error)
	RunRankOrders      func(context.Context, <-chan struct{})
	TaskPlanDependents func(context.Context, store.Queryer, []string) (map[string][]string, error)
	// RoleClaims and Sessions are where a role route's holder is resolved (roleresolution.ResolveHolder,
	// resolveRoleHolders): role claims read from the role bucket and holders read from the
	// session bucket, neither of which the resolution writes to. cmd/dispatch passes one
	// roleresolution.Buckets for both, reading on the connection the outbox publishes through (Publisher),
	// so the publisher hold's test of that connection covers these reads too.
	RoleClaims roleresolution.ClaimStore
	Sessions   roleresolution.SessionLookup
	// WatchControllerClaims calls wake with a project whose controller role a session claims,
	// until ctx ends or the watch does, so that project's pending controller feeds are sent at
	// the claim rather than at their next timed retry (startControllerWakes). It only wakes the
	// outbox and decides no send, so cmd/dispatch runs it on the shared client
	// (roleresolution.WatchControllerClaims). A watch that ends while its turn as the holder goes on, as one
	// does when that client replaces a closed connection, is called again after
	// controllerWatchRetry, and one that keeps failing, as while the role bucket does not exist, at
	// waits that double up to controllerWatchRetryBound. Nil watches nothing, and each turn as the
	// holder with RoleClaims set then logs that no watch is wired.
	WatchControllerClaims func(ctx context.Context, wake func(project string)) error
	// KeptLanes is where the handover behind a keep reads the role's kept lane and its drain
	// cursor, to tell whether the copy just kept is the one that lane's drain would hand over
	// next (handOverKept), and where the expiry pass reads the listeners' expiry notices, the
	// copies they name and the stream's identity (passKeptExpiries). cmd/dispatch passes the
	// bus.ReplyPath it publishes through (Publisher), whose grant covers those reads, so the
	// publisher hold's test of that connection covers them too. A nil reader makes no handover at
	// all, as a nil role reader is errNoRoleReaders: the kept copy then waits for the listener's
	// next handover of the lane - the role's next claim, a keep, the registration that makes a
	// session holding the role live again or the claim route's refresh that does, or the sweep
	// (handOverKept) - which is what this package's tests that publish through a stand-in with no
	// stream behind it leave it to. A nil reader reads no notice either. New bounds each of its
	// calls at probeTimeout (boundedKeptLanes).
	KeptLanes              KeptLaneReader
	ReadMarkedExpiries     func(context.Context, int) ([]bus.MarkedExpiryDelivery, error)
	ControllerDeliveryGate bool
	// RoleSender sends each event's copy for a role through Envoy's role service, a copy that is kept
	// again among them. Nil leaves them to the forwards and keeps of this package. No copy goes from
	// one way to the other. It is the API server's own (core.Deps.RoleSender).
	RoleSender rolesend.Sender
	// RolesAtService is for a caller that sends nothing and so has no RoleSender (OldestOwed,
	// SelectWriteDestinations): whether the publisher that it answers for sends to roles through the role
	// service. That publisher skips or holds back copies of a comment that one at the listener sends, and the
	// service keeps a copy whose holder does not respond. An outbox that sends says it by its RoleSender.
	RolesAtService     bool
	PrivateCopyRefusal func(ctx context.Context, session, project string) (string, error)
	// Undelivered queues, in tx, the comment about an event's copy or a kept delivery that this
	// outbox ends undelivered in tx, and answers what commits both, or nil where no comment tells of
	// that end. cmd/dispatch passes the API server's own (api.Background.Undelivered). It is set
	// wherever KeptLanes or RoleSender is.
	Undelivered rolesend.UndeliveredWriter
	// PostIssueMessage posts message, written by actor, a system actor, on the issue
	// message.IssueKey names, under the id message.ID, and answers the id of the message it
	// stored: the message about the events that the build before Undelivered noted as
	// undelivered to a role (postUndeliveredNotes). A post made again under one id writes no
	// second message. cmd/dispatch passes the API server's own writer of an issue message
	// (api.Background.PostSystemMessage). A nil one posts nothing, and the notes wait.
	PostIssueMessage func(ctx context.Context, actor model.Actor, message model.SystemMessage) (string, error)
	// Intents is the relay of the delivery intents the API's writers commit (model.RelayFunc), the
	// API server's own (api.Background.RelayIntent): the one function that sends a mention, a
	// direct message or a broadcast's copy and settles its attempt.
	Intents model.RelayFunc
	// IntentStore is the store the intent pass and the claim renewal read and write on: the API's
	// own, where the relay writes its attempt rows (api.Deps.Store), which cmd/dispatch passes.
	// Their statements carry the relay mark (store.OnRelayPool), so they run on that store's relay
	// pool, which the boot opens before it builds the outbox (store.Pool.OpenRelay), and on its
	// shared pool where no relay pool is open, as this package's tests run them.
	// The outbox's own pool holds two connections, the publisher hold's renewal and the scan's
	// one statement at a time (store.outboxPoolSize), and the pass runs beside both, so a third
	// caller there would have a renewal wait behind a batch's statement. Nil reads on Store, as
	// this package's tests do, whose two stores are one pool.
	IntentStore *store.Store
	// PublishFailures counts a destination of a publish attempt that did not reach it, by
	// reason (countPublishFailure), and RoleForwardsHeld a role forward its holder's resolution
	// held pending, an event's or an expired copy's, by that holder's state
	// (countRoleForwardHeld). cmd/dispatch registers both on the process's metrics registry, so a
	// denied or refused destination shows on /metrics rather than only in the log, and an event
	// held for a holder that stopped answering is read as the wait it is rather than paging whoever
	// alerts on publish failures.
	PublishFailures  *metrics.Counter
	RoleForwardsHeld *metrics.Counter
	// LaneWindow is how many of one chain's plain publishes go in one fast batch; 0 is
	// DefaultLaneWindow, and 1 sends each one at a time.
	LaneWindow int
	// Windows counts each run handed to a fast batch by how it went, label outcome: batch,
	// stopped or one_at_a_time.
	Windows         *metrics.Counter
	SendTimes       *SendTimes
	RoundTrips      *RoundTrips
	EventsPublished *metrics.Counter
	// Metrics is the registry New registers the gauges of what the outbox owes on. Nil registers none.
	Metrics *metrics.Registry
	// Clock is the clock of these timers of the outbox (Outbox.clock): the retry timer its holder
	// arms to the earliest back-off of an unpublished event (Outbox.nextRetry), the one the intent
	// pass beside it arms to the moment it is next due - the earliest back-off of a delivery intent
	// it can take, or its next adoption (Outbox.intentPasses) - the NATS-loss grace (natsLossGrace),
	// the standby's wait for the current hold to lapse, and the kept lanes' probes: the bound of each
	// read through KeptLanes and the expiry pass's wait for its probe (probeTimeout both). Nil is
	// the real clock, as cmd/dispatch leaves it; a test outside this package sets a fake here and
	// moves it. The ticker of the expiry pass that runs while nothing wakes the holder
	// (keptExpiryReadEvery) and the bounds of the outbox's database statements (recordTimeout,
	// claimTimeout, through context.WithTimeout) and the renewal of the intents' claims
	// (intentClaimRenewEvery) run on the wall clock, and the publisher hold's
	// deadline and the role forward's fence are read on clocks of their own (Outbox.holdClock,
	// clock below).
	Clock clock.Clock
	// Logger is where the outbox writes each line of settling an event a batch sent (settleEvent):
	// the ERROR line of an event it backs off (backOff), for a publish that failed or a row it could
	// not read or decode; the INFO line of one it backs off to wait for its role's holder
	// (waitForHolders); the ERROR line of a back-off that reaches the dead-letter threshold
	// (backOffAttempt); the INFO line of one it releases; and the DEBUG line of one that waits on a
	// mention's delivery. Nil means each line goes to the handler slog.Default() has when the line
	// is written, as cmd/dispatch runs it; every other line of the outbox goes there whatever Logger
	// is. A test that reads those lines passes one of its own, so it runs beside the others.
	Logger *slog.Logger

	batches *batchCapability
	prior   *priorSends
	late    *lateCopies
	take    uuid.UUID
	// clock is the role-forward clock: it judges a resolution's fence and the
	// stream's acknowledgement (roleForward.forward), and sets the timestamp
	// on a kept copy (roleForward.keep). Nil uses time.Now. A test can move it
	// past the forward's fence or acknowledgement window while the forward waits.
	clock func() time.Time
	depsHooks
	// holdDeadline is the publisher hold's deadline, for a send that waits before it leaves
	// (rolesend.Request.Deadline, model.Fence.Deadline). Whoever runs a batch, a lane or the expiry
	// pass under a hold sets it in its own copy of Deps.
	holdDeadline   func() time.Time
	automaticOrder *subjectTurns
	// triesOpenedAt is when the batch opened its tries for roles (openRoleTries), which is how it tells them from those
	// of any other. It is nil where the batch opened none.
	triesOpenedAt *time.Time
	// lanes is what the batches of one scan share: the owners they hold in flight, the outbox
	// pool's one statement at a time, and the wake a released owner gives the scan (Outbox.scan).
	// A batch run with none - one by itself, as this package's tests run it - holds no owner,
	// leaves none out of its read and takes no lock.
	lanes *lanes
	// relaying is the set of the delivery intents a relay of this outbox runs for now
	// (relayingIntents), which the outbox's batches and its intent pass share, so neither
	// relays an intent the other relays. New makes it; a batch run with none - one by itself,
	// as this package's tests run it - guards nothing.
	relaying *relayingIntents
	relayed  func(at time.Time)
	// wakeIntents wakes the holder's intent pass (Outbox.signalIntents): a batch calls it once
	// it has recorded, whatever it recorded (publishBatch, whose doc holds what such a record
	// frees for the pass). A batch run with none - one by itself, as this package's tests run
	// it - wakes nothing.
	wakeIntents func()

	snapshot        store.Queryer
	mentionAttempts mentionAttempts
	roleHolder      func(ctx context.Context, role string) (roleresolution.Resolution, error)
	counting        bool
}

// intentStore is the store the intent pass and the claim renewal run on: IntentStore, or Store
// where no caller set one (Deps.IntentStore).
func (d Deps) intentStore() *store.Store {
	if d.IntentStore != nil {
		return d.IntentStore
	}
	return d.Store
}

func (d Deps) queryer() store.Queryer {
	if d.snapshot != nil {
		return d.snapshot
	}
	return d.Store.Pool
}

// now reads the role-forward clock, or time.Now unless a test set one.
func (d Deps) now() time.Time {
	if d.clock != nil {
		return d.clock()
	}
	return time.Now()
}

// log is the logger a line of the outbox written through Logger goes to: Logger, or the default
// logger as it is now when that is nil. Nothing keeps its answer, so a nil Logger writes where the
// default points at each line.
func (d Deps) log() *slog.Logger {
	if d.Logger == nil {
		return slog.Default()
	}
	return d.Logger
}

// countPublishFailure counts one destination of a publish attempt that did not reach it, under
// reason: "denied" for a send the server refused under this connection's own publish permissions,
// "refused" for one NATS refuses however often it is retried, "unanswered" for a forward NATS
// took whose stored copy the stream did not acknowledge (roleForward.forward), "role_service" for a
// send that the role service did not take, and "failed" for every other failure (sendChains). A
// batch's role forward held pending, and an expired copy's, are counted by countRoleForwardHeld and
// under none of these. Every increment goes through here: a Deps built without a counter - the
// package's own tests - then counts nothing instead of dereferencing nil.
func (d Deps) countPublishFailure(reason string) {
	if d.PublishFailures == nil {
		return
	}
	d.PublishFailures.Inc([2]string{"reason", reason})
}

// countRoleForwardHeld counts one role forward its holder's resolution held pending with nothing
// sent, under the holder's state it was held on: session.Unresponsive, or heldStateUndated or
// heldStateUnresolved where the resolution reached no state of the holder's (forwardOf). It is no
// publish failure: nothing left this process, so nothing of the bus failed, and the event waits
// for the session to answer (sendChains, waitForHolders). A Deps built without the counter counts
// nothing, as countPublishFailure does.
func (d Deps) countRoleForwardHeld(holderState string) {
	if d.RoleForwardsHeld == nil {
		return
	}
	d.RoleForwardsHeld.Inc([2]string{"holder_state", holderState})
}

// fence is what a batch checks before each act it may make only while this process holds the
// publisher hold: the hold's loss deadline (duty.Hold.Deadline), and the id of the take it holds by
// (duty.Hold.TakeID).
type fence interface {
	Deadline() time.Time
	TakeID() uuid.UUID
}

func failedAnswer(err error) <-chan error {
	answer := make(chan error, 1)
	answer <- err
	return answer
}

func probeInBackground(sender bus.Sender) <-chan error {
	answer := make(chan error, 1)
	go func() { answer <- sender.Probe(probeTimeout) }()
	return answer
}

// lostToContextEnd reports whether err is ctx's own end rather than a failure of the work that
// met it: this process stopping, or a window that ran out of time. It is the one test the batch
// makes of a send that came back with nothing of NATS in it (sendChains), that an event's
// destination resolution makes of a read that did not answer (resolveDestinations), and that the
// handover behind a keep makes before it logs a read or a forward that failed (handOverKept),
// since what the stop cut short is the batch's to say and not each of theirs.
func lostToContextEnd(ctx context.Context, err error) bool {
	return ctx.Err() != nil && errors.Is(err, ctx.Err())
}

// lateProbe is a probe that had not answered when the batch that made it ended. replaced reports
// whether the client has another connection by now, so that a failed answer says nothing of NATS.
type lateProbe struct {
	answer   <-chan error
	replaced func() bool
}

// probeFails reports whether any of the probes a scan's batches left unanswered finds NATS lost. The
// probes run side by side, so reading them in turn waits no longer than the last one takes.
func probeFails(ctx context.Context, unanswered []*lateProbe) bool {
	for _, probe := range unanswered {
		select {
		case err := <-probe.answer:
			if err != nil && !probe.replaced() {
				slog.Error("dispatch outbox: the batch's sends failed and its connection does not answer", "error", err)
				return true
			}
		case <-ctx.Done():
			return false
		}
	}
	return false
}

// scanBatch reads a batch (readBatch) and publishes it (publishBatch): it resolves its events'
// destinations with the batch's followers, authors, recipients and mention outcomes read
// in the statements loadLookups makes and its role routes' holders read once per role
// (resolveRoleHolders), and sends it through one window (Publisher.WindowUntil) as
// chains: the sends of one owner's events to one destination key reach it in id order; a run of
// plain publishes is stream-ordered as one fast batch, and other sends wait for the preceding send's
// outcome.
// A send to a key other than its owner's topic family waits until the owner's earlier topic sends reached that
// family or were refused for good, while the chains of different owners and destination keys
// proceed side by side (planChains, sendChains). That is the order a receiver needs and the only
// one the batch keeps: a session takes an owner's events in id order across its own subject and
// the owner's topic family it follows, while the sends to different owners or destination keys
// land in whatever order their answers allow. A send that fails holds back only its own chain,
// save a topic send, which holds back the owner's later sends to every key, and an event that is
// not due holds back its owner's later events only from the destinations it has neither reached
// nor had refused, and from every key while one of them is the topic family. An event whose
// recipient read failed holds them back too, from every session key its list neither names nor it
// already reached or refused, until its retry. What the owners that finished by one time came to is
// written in one statement, and what the owners left at the batch's end came to in one more
// (recordBatch), and a statement the database refused for its data is made again for each of its
// owners alone.
//
// A failure is classified once every answer is in. A send that met a lost or replaced connection
// (bus.ErrUnavailable) is no fault of its event, and its event is released with no attempt
// counted, to be sent again on the reconnect's wake. A send NATS denied
// (bus.ErrPublishDenied), did not acknowledge on a connection still current
// (bus.ErrNotAcknowledged: no acknowledgement in time, no responders, no acknowledgement of a role
// forward's stored copy), a role route whose
// holder could not be resolved or is stale (roleForward), or a send that failed some other way
// backs its event off with the attempt counted and the error recorded. A batch with a send that
// failed for the connection either way then looks at the connection: a client that has
// reconnected since the batch began (its connection changed and it is connected again) releases
// the not-acknowledged events too and keeps the hold, since the resend follows on the
// reconnect's wake; otherwise a batch a keep of which answered that its handover's probe of the
// window's connection failed (errHandoverProbeFailed, handOverKept) takes that probe's answer and
// makes no second one, and every other batch probes its window's connection.
//
// A probe that answers leaves the events of the sends that met bus.ErrUnavailable with no
// reconnect to wait for: a send's wait for a connection can end at a deadline that a renewal of the
// hold has moved on since, and a write can fail with nothing written, each with no change of the
// connection. So the batch reports it (batchResult.noWake), and the holder scans again on a timer.
// A probe that fails says nothing of NATS where the client is connected again by then, which counts
// as a reconnect before it. That covers only a new connection confirmed before the probe fails:
// nats.go fails a flush as it notices the loss, before it redials, and a probe that fails so
// reports NATS lost. So does any other probe that fails - a silent cut on a connection still the
// window's, or a client not connected - which gives the publisher hold up (Outbox), and releases
// the not-acknowledged events rather than backing them off.
//
// A batch writes nothing for its roles' copies before they have gone, except that it is about to try them
// (openRoleTries), which its record takes back or settles.
//
// The batch runs under hold, the publisher hold: its window is the hold's (Publisher.WindowUntil
// with the hold's deadline), which checks the deadline before each send and writes nothing past
// it, answering bus.ErrWindowDeadline. The deadline governs the sends: once one met it the batch
// sends nothing more and is left unrecorded, since what its remaining sends came to is no longer
// its to say, so a process that froze past its deadline neither sends nor records when it
// resumes: it only closes its own role tries that gave nothing (closeMissedRoleTries). A batch
// whose sends all went out under the hold records what they came to however
// long their answers took, the deadline passing while it waited for them included: the hold
// covers the publish window it opened, and an answer that arrives after it is the answer to a
// send the hold itself made. The record's back-offs, hold-backs and releases are written only
// while holder still holds the hold on the database's clock, checked in the statement that
// writes them (recordBatch), so a holder whose hold went to another process while it waited
// schedules nothing beside the process that took it.
func scanBatch(ctx context.Context, deps Deps, hold fence, holder uuid.UUID) (batchResult, error) {
	pending, stopped, excluded, err := readBatch(ctx, deps, holder)
	if errors.Is(err, errNotTheHolder) {
		slog.Error("dispatch outbox: the publisher hold is no longer this turn's, so the batch read nothing", "holder", holder)
		return batchResult{fenced: true}, nil
	}
	if err != nil {
		return batchResult{excluded: excluded}, err
	}
	result, err := publishBatch(ctx, deps, hold, holder, pending, stopped)
	result.excluded = excluded
	return result, err
}

// publishBatch is scanBatch's work after the read: it resolves pending's destinations, sends them,
// settles each event and records what the batch came to, under hold and as holder. stopped is
// readBatch's, a row that failed to scan and ended the read: the batch then defers no event past
// an owner's window (deferPastWindow) and is reported blocked.
//
// Before it settles its events, and so before the owner's lane goes back, the batch notes each event
// of which it handed a send to NATS (priorSends, chainSend.sent), and its record takes back those it
// marks published: any other noted event may be on the stream already, so the next batch that reads
// it sends it alone (chainSend.batchable). An event none of whose sends reached NATS, held back
// behind a failed send or behind a fast batch's unanswered first message, still goes in a run.
//
// An owner is settled, recorded and released once the last chain of its own has finished, in one
// statement with every other owner whose last chain has finished by then (sendChains), or in a
// statement of its own where the database refused that one for its data, so its next events and
// the owners this batch left behind are read while the rest of the batch is still sending: a
// chain waiting for a role forward's acknowledgement then holds back its own owner's later
// events alone. An owner with a send that failed for the connection, one
// with a send the hold's deadline fenced, one with a send the batch's stop left unmade or lost (a
// refused send whose stand-in it left unmade among them), one with an intent's send launched ahead
// whose relay has not answered yet (sendChains reads it before it returns), and every owner of a
// batch whose context has ended wait for the batch's end instead, where the connection check below
// decides what their sends came to: each of those is an owner an early settle would release or
// leave unrecorded, so it is settled once, there. Whichever way an owner settles, every lane the
// read took is given back before the batch returns.
//
// What such a settle came to is the batch's too: its published events are counted, and
// an event it released reports the batch blocked, so the scan stops after it (Outbox.scan,
// batchResult.blocked). A release settled early is no different from one the final settle
// writes - the event is due again at once - so the owner of that event keeps
// its lane to the batch's end, where the lanes of the final settle's owners go back as well,
// rather than giving it back with the wake that the owners settled with it give
// (lanes.releaseEarly).
// A batch that kept such a release to itself, or woke the scan on it, would have that scan read
// the released events again at once, and again, for as long as the release repeats.
func publishBatch(ctx context.Context, deps Deps, hold fence, holder uuid.UUID, pending []pendingEvent, stopped bool) (batchResult, error) {
	result := batchResult{}
	events := make([]*batchEvent, len(pending))
	for index := range pending {
		events[index] = newBatchEvent(pending[index], deps.SessionCopyForm)
		events[index].asksSessions = pending[index].private && deps.PrivateCopyRefusal != nil
		if pending[index].due {
			result.sendable++
		}
	}
	var owners []string
	byOwner := map[string][]*batchEvent{}
	lanesHeld := map[string]struct{}{}
	for _, event := range events {
		if event.owner == "" {
			continue
		}
		if _, ok := byOwner[event.owner]; !ok {
			owners = append(owners, event.owner)
			lanesHeld[event.owner] = struct{}{}
		}
		byOwner[event.owner] = append(byOwner[event.owner], event)
	}
	defer func() {
		for owner := range lanesHeld {
			deps.lanes.release(owner)
		}
	}()
	changed := deps.Publisher.ConnectionChanged()
	window := deps.Publisher.WindowUntil(hold.Deadline)
	if pinner, ok := window.(connectionPinner); ok {
		pinner.PinIfConnected()
	}
	if err := resolveDestinations(ctx, deps, events); err != nil {
		return batchResult{}, err
	}
	observeAcceptedControllerFeeds(ctx, deps, events)
	resolveRoleHolders(ctx, deps, events)
	planMentionCopyOrder(ctx, deps, events)
	chains := planChains(events)
	openedAt, mine, err := openRoleTries(ctx, deps, holder, events)
	if err != nil {
		return batchResult{}, err
	}
	if !mine {
		slog.Error("dispatch outbox: the publisher hold is no longer this turn's, so the batch sent nothing", "holder", holder)
		return batchResult{fenced: true}, nil
	}
	deps.triesOpenedAt = openedAt

	result.started = time.Now()
	settled := map[string]struct{}{}
	var recordErr error
	lostHold := false
	ctx = store.WithBackgroundPass(ctx)
	// releasedEarly is a release an early settle wrote (settleOwners), which blocks the
	// batch as one the batch's final settle wrote does. A batch a send of which met the hold's
	// deadline (result.fenced before the final settle) returns before the blocked flag is set;
	// the scan stops on a fenced batch as it stops on a blocked one (Outbox.scan) and serve then
	// gives the hold up (Outbox.serve), so the events an early settle released are not read
	// again at once either way. A batch that finds the hold another's only at its record
	// (lostHold) reaches the flag, and is blocked as well as fenced.
	releasedEarly := false
	// settleAndRecord settles each due event of owned (settleEvent), defers the due events their
	// owners' windows left unread (deferPastWindow) and writes what they all came to in one
	// statement. Where the database refuses that statement for its data (refusedForItsData), each
	// owner's outcomes, settled already, are written again in a statement of their own, so the
	// owner whose data is refused is left unrecorded alone; any other failure leaves every owner
	// not recorded by then to be sent again. Every event the batch settles goes through here
	// once, so each is logged once: the owners whose chains have finished, together, and at the
	// batch's end every event no early settle took. Nothing of an event is written once a send
	// met the publisher hold's deadline: the batch is then left unrecorded, as the fenced batch it
	// is reported. The deadline passing while the batch waited for the answers to the sends it made
	// under the hold stops nothing here, the hold covering the window it opened; whether those
	// answers may still be scheduled is the record's own check, on the database's clock
	// (recordBatch).
	settleAndRecord := func(owned []*batchEvent, releaseUnacknowledged bool) (settlement, error) {
		deps.prior.note(owned)
		// Written even when ctx has ended: a process stopping mid-batch records what NATS already
		// accepted and releases the rest. The ends of the refused copies wait for their issues, and
		// have one time together, since each keeps the publisher's lane lock while it waits. The
		// record has a time of its own, so that a busy issue never leaves the batch unrecorded.
		written := context.WithoutCancel(ctx)
		ends, endsOver := context.WithTimeout(written, deps.endSendsWithin(recordTimeout))
		defer endsOver()
		done := settlement{released: map[string]struct{}{}, recorded: map[string]struct{}{}}
		var parts []*ownerOutcomes
		partOf := map[string]*ownerOutcomes{}
		var settled []*batchEvent
		var updated []int64
		defer func() { deps.late.keep(settled, !done.lostHold, updated) }()
		for _, event := range owned {
			rowVersion := ""
			if deps.ControllerDeliveryGate && event.event.Notify && event.event.IssueKey != nil {
				rowVersion = event.rowVersion
			}
			part := partOf[event.owner]
			if part == nil {
				part = &ownerOutcomes{owner: event.owner}
				parts = append(parts, part)
				if event.owner != "" {
					partOf[event.owner] = part
				}
			}
			part.events = append(part.events, event)
			if !event.due {
				part.outcomes = append(part.outcomes, outcome{
					id: event.event.ID, rowVersion: rowVersion, state: owedAgain, owed: owedKeys(event, nil, nil), owedKnown: true, owedSeq: event.ownerSeq,
				})
				continue
			}
			if !result.fenced {
				endUntakenSends(ends, deps, holder, event)
			}
			event.outcome = deps.settleEvent(event, releaseUnacknowledged)
			event.outcome.rowVersion = rowVersion
			event.outcome.feed = controllerFeedPlacementOf(event)
			event.outcome.owed, event.outcome.owedKnown, event.outcome.owedSeq = owedKeys(event, event.outcome.reached, event.outcome.refused), true, event.ownerSeq
			event.outcome.accountedIntents = event.accountedIntents
			event.outcome.recipients = deps.recipientsOf(event)
			event.outcome.unmarked = !event.marked
			event.outcome.earlierTrace = event.earlierTrace
			part.outcomes = append(part.outcomes, event.outcome)
			settled = append(settled, event)
			if event.outcome.state == released {
				done.released[event.owner] = struct{}{}
			}
		}
		count := 0
		for _, part := range parts {
			if !stopped {
				part.outcomes = append(part.outcomes, deferPastWindow(part.events)...)
			}
			count += len(part.outcomes)
		}
		if len(done.released) != 0 && !result.fenced && ctx.Err() == nil {
			slog.Error("dispatch outbox: NATS is unreachable, so the batch's released events wait for the next scan")
		}
		record, cancel := context.WithTimeout(written, recordTimeout)
		defer cancel()
		if result.fenced {
			slog.Error("dispatch outbox: a send met the publisher hold's deadline, so the batch is left unrecorded",
				"events", count)
			if err := closeMissedRoleTries(record, deps, settled); err != nil {
				slog.Error("dispatch outbox: close the role tries that the unrecorded batch did not make", "error", err)
			}
			return done, nil
		}
		write := func(together ...*ownerOutcomes) error {
			var outcomes []outcome
			var due []*batchEvent
			for _, part := range together {
				outcomes = append(outcomes, part.outcomes...)
				for _, event := range part.events {
					if event.due {
						due = append(due, event)
					}
				}
			}
			reads, err := readGraphFacts(record, deps, due)
			if err != nil {
				return fmt.Errorf("record the batch's outcome: %w", err)
			}
			holds, recorded, err := recordBatch(record, deps, outcomes, holder, deliveredGraph(due, reads, time.Now()))
			if err != nil {
				return err
			}
			updated = append(updated, recorded.updated...)
			deps.observePublished(due, recorded.closed, window)
			for _, result := range outcomes {
				if result.marks(holds) && slices.Contains(recorded.closed.ids, result.id) {
					done.published++
					deps.prior.recorded(result.id)
				}
			}
			if !holds {
				done.lostHold = true
				return nil
			}
			for _, part := range together {
				done.recorded[part.owner] = struct{}{}
			}
			return nil
		}
		err := write(parts...)
		if !refusedForItsData(err) {
			return done, err
		}
		if len(parts) == 1 {
			deps.logRefusedRecord(parts[0], err)
			return done, err
		}
		var failures []error
		for _, part := range parts {
			alone := write(part)
			refused := refusedForItsData(alone)
			if refused {
				deps.logRefusedRecord(part, alone)
			}
			if alone != nil {
				failures = append(failures, alone)
			}
			if done.lostHold || (alone != nil && !refused) {
				break
			}
		}
		if len(failures) == 0 {
			deps.log().Warn("dispatch outbox: the database refused the record of several owners together and none of an owner alone",
				"owners", len(parts), "error", err)
		}
		return done, errors.Join(failures...)
	}
	leftToBatchEnd := func(event *batchEvent) bool {
		return slices.ContainsFunc(event.sends, func(send *chainSend) bool {
			return send.connection || send.fenced || send.state == unsent || send.state == lost || send.launchedAhead
		})
	}
	// settleOwners settles, records and releases, in one statement, the owners whose last chains have
	// finished, leaving to the batch's end every owner whose sends the connection, the hold's
	// deadline or the batch's stop decides (publishBatch), and every owner with an intent's relay
	// launched ahead whose answer is still unread (chainSend.launchedAhead); an owner left so holds
	// none of the others back. One call has at most the batch's owners, so its statement writes no
	// more events than the batch's final one can. An owner that settleAndRecord leaves unrecorded
	// is sent again under the same message ids: it is not counted, its lane goes back at the
	// batch's end, and the failure is the batch's (recordErr), while the owners recorded beside it
	// are counted and give their lanes back here. A chain held behind a send that did not settle
	// stops such a relay before its listener send, but the relay may still be claiming, resolving,
	// preparing or taking back what it wrote: a batch that read the owner once its lane went back
	// could relay the same pending intent beside it, both carrying the intent's own claim, and the
	// stale relay's undo could clear what the new one wrote. sendChains reads every such answer
	// before it returns, and the batch's end settles the owner after it.
	// What it writes is what the batch's final settle writes for the owners left to it, so what it
	// came to reaches the batch's result the same way: its published events are counted, and a
	// release of one of its events blocks the batch (releasedEarly), an event released here having
	// moved no further than one released at the batch's end. The owner of such an event keeps its
	// lane to the batch's end too, where the lanes go back with no wake: the scan stops after a
	// blocked batch, and the wake given with the other lanes would otherwise have it read the
	// released events again at once.
	settleOwners := func(finished []string) {
		if ctx.Err() != nil {
			return
		}
		var group []string
		var owned []*batchEvent
		for _, owner := range finished {
			if slices.ContainsFunc(byOwner[owner], leftToBatchEnd) {
				continue
			}
			settled[owner] = struct{}{}
			group = append(group, owner)
			owned = append(owned, byOwner[owner]...)
		}
		if len(group) == 0 {
			return
		}
		done, err := settleAndRecord(owned, false)
		releasedEarly = releasedEarly || len(done.released) != 0
		if err != nil {
			recordErr = err
		}
		if done.lostHold {
			slog.Error("dispatch outbox: the publisher hold is no longer this process's, so the owners' back-offs and releases were not written",
				"holder", holder, "owners", group)
			lostHold = true
			return
		}
		result.published += done.published
		var givenBack []string
		for _, owner := range group {
			_, recorded := done.recorded[owner]
			_, keeps := done.released[owner]
			if !recorded || keeps {
				continue
			}
			delete(lanesHeld, owner)
			givenBack = append(givenBack, owner)
		}
		deps.lanes.releaseEarly(givenBack)
	}
	// The owners with no chain have no send to wait for, so they settle before the window opens.
	sending := map[string]struct{}{}
	for _, c := range chains {
		sending[c.owner] = struct{}{}
	}
	settleOwners(slices.DeleteFunc(slices.Clone(owners), func(owner string) bool {
		_, sends := sending[owner]
		return sends
	}))
	sendChains(ctx, deps, hold, holder, window, chains, settleOwners)

	connectionFailed, unavailable := false, false
	// probeFailed is the answer of a keep whose handover already probed this window's connection
	// and found it not answering (errHandoverProbeFailed), nil when no send answered so.
	var probeFailed error
	for _, event := range events {
		for _, send := range event.sends {
			switch {
			case send.fenced:
				result.fenced = true
			case send.connection:
				connectionFailed = true
				unavailable = unavailable || errors.Is(send.err, bus.ErrUnavailable)
				if probeFailed == nil && errors.Is(send.err, errHandoverProbeFailed) {
					probeFailed = send.err
				}
			}
		}
	}
	result.sent, result.firstID, result.lastID = sentRange(events)
	releaseUnacknowledged := false
	replaced := func() bool { return connectionReplaced(changed) && deps.Publisher.Connected() }
	if connectionFailed && !result.fenced && ctx.Err() == nil {
		switch {
		case replaced():
			slog.Info("dispatch outbox: the batch's connection was replaced, so the sends it failed are released for the resend on the new one")
			releaseUnacknowledged = true
		case probeFailed != nil:
			slog.Error("dispatch outbox: the batch's sends failed and its connection does not answer the probe a keep's handover made of it",
				"error", probeFailed)
			result.natsLost = true
			releaseUnacknowledged = true
		default:
			var err error
			answer := probeInBackground(window)
			select {
			case <-ctx.Done():
				select {
				case err = <-answer:
				default:
					result.unansweredProbe = &lateProbe{answer: answer, replaced: replaced}
				}
				releaseUnacknowledged = true
			case err = <-answer:
			}
			switch {
			case err == nil:
				result.noWake = unavailable
			case replaced():
				slog.Info("dispatch outbox: the batch's connection was replaced while its probe was out, so the sends it failed are released for the resend on the new one")
				releaseUnacknowledged = true
			default:
				slog.Error("dispatch outbox: the batch's sends failed and its connection does not answer", "error", err)
				result.natsLost = true
				releaseUnacknowledged = true
			}
		}
	}

	var rest []*batchEvent
	for _, event := range events {
		if _, ok := settled[event.owner]; !ok {
			rest = append(rest, event)
		}
	}
	done, err := settleAndRecord(rest, releaseUnacknowledged)
	result.published += done.published
	// The pass is woken by every batch that got as far as its record: the events this one
	// recorded may be intents of its own the batch left to the pass (an event with no owner,
	// whose intents no chain of a batch sends, and one whose chains left its intents pending),
	// and an event it published or whose owed keys it wrote may be the earlier event the copy
	// rule held an intent of a later one behind (relayIntentLane). A batch that wakes it for
	// neither costs it the pass's two reads: the intents due now and the moment it is next due
	// for, both through delivery_intents_pending (loadDuePassIntents, nextIntentPass). The
	// adoption adds its read to one pass in adoptEvery (intentPasses).
	if deps.wakeIntents != nil {
		deps.wakeIntents()
	}
	if err != nil {
		result.blocked = true
		return result, err
	}
	if result.fenced {
		return result, nil
	}
	if done.lostHold {
		slog.Error("dispatch outbox: the publisher hold is no longer this process's, so the batch's back-offs and releases were not written",
			"holder", holder)
		lostHold = true
	}
	result.fenced = result.fenced || lostHold
	result.blocked = stopped || len(done.released) != 0 || releasedEarly
	if recordErr != nil {
		result.blocked = true
		return result, recordErr
	}
	return result, nil
}

func sentRange(events []*batchEvent) (sent int, firstID, lastID int64) {
	for _, event := range events {
		if !slices.ContainsFunc(event.sends, (*chainSend).sent) {
			continue
		}
		if sent == 0 || event.event.ID < firstID {
			firstID = event.event.ID
		}
		lastID = max(lastID, event.event.ID)
		sent++
	}
	return sent, firstID, lastID
}

// connectionReplaced reports whether changed, the client's connection-change channel taken before
// the work it guards (Publisher.ConnectionChanged) - a batch's window and sends, or the expiry pass
// (Outbox.passKeptExpiriesWhileNATSAnswers) - has closed: the connection that work started on was
// lost or replaced since.
func connectionReplaced(changed <-chan struct{}) bool {
	select {
	case <-changed:
		return true
	default:
		return false
	}
}

type connectionPinner interface {
	PinIfConnected()
}

// batchResult is what one batch (scanBatch) came to. sendable is how many of its events were due,
// sent how many of them it sent at least one envelope of, from firstID to lastID, the first send no
// earlier than started, and published how many it marked published. blocked is a batch after which
// the scan stops: a row it could not read, an event any settle of it released - an early one as
// owners' chains finish, or the batch's final one - or its record failed. fenced is a send of it
// meeting the publisher hold's deadline, or its record finding the hold another's, and natsLost
// a probe of its connection failing after its sends failed for the connection. noWake is that it
// released the event of a send that met bus.ErrUnavailable, and its probe found the connection
// unchanged: no wake need follow, so the holder scans again within retry.BaseDelay
// (Outbox.nextRetry). excluded is a read that left the owners the batches beside it held out
// (lanes.reserve): it may have read past their events, so the scan reads again once every batch has
// given its owners back.
type batchResult struct {
	sendable, sent, published int
	firstID, lastID           int64
	started                   time.Time
	blocked, fenced           bool
	natsLost, noWake          bool
	excluded                  bool
	unansweredProbe           *lateProbe
}

// settlement is what one settle-and-record (publishBatch's settleAndRecord) came to: how many of
// its events it marked published, the owners of those it released - any one of which blocks the batch
// whichever settle it came from (batchResult.blocked) - the owners it recorded, and whether a
// statement of it found the hold another's. It records no owner of a fenced batch
// (result.fenced): a batch a send of which met the publisher hold's deadline is left unrecorded.
type settlement struct {
	published int
	released  map[string]struct{}
	recorded  map[string]struct{}
	lostHold  bool
}

type ownerOutcomes struct {
	owner    string
	events   []*batchEvent
	outcomes []outcome
}

func (d Deps) logRefusedRecord(part *ownerOutcomes, err error) {
	ids := make([]int64, len(part.events))
	for index, event := range part.events {
		ids[index] = event.event.ID
	}
	d.log().Error("dispatch outbox: the database refused the record of an owner's events for its data, so they are sent again",
		"owner", part.owner, "event_ids", ids, "error", err)
}

func refusedForItsData(err error) bool {
	state := store.ReadSQLState(err)
	return state.CardinalityViolation() || state.DataException() || state.IntegrityConstraintViolation() ||
		state.ProgramLimitExceeded() || state.Is(pgerrcode.RaiseException)
}

type outcomeState string

const (
	// published: every destination of the event is reached, or refused for good (sendState
	// refused), so no retry is left to make.
	published outcomeState = "published"
	backedOff outcomeState = "backed_off"
	// blocked: the event reached what it could, and a destination of it waits on an earlier event
	// of its owner that has not reached it, or a copy of it waits on a mention still being sent
	// (sendState waiting), or both. It falls due when the earliest of its blockers does, and
	// mentionPendingDelay after the record at the latest when a copy waits on a mention, with no
	// attempt counted, and its sends then follow its blockers'. Nothing failed, so waiting on a
	// mention cannot run the event to its dead-letter count.
	blocked outcomeState = "blocked"
	// released: the event was not tried to the end, because NATS was unreachable, the
	// connection was replaced or the process is stopping, so it is due again at once. It counts an
	// attempt only where the role service's answer was lost.
	released outcomeState = "released"
	// owedAgain: the event was not due, and the batch read its destinations only to hold its
	// owner's later events back (planChains); the record writes what it owes now (owed_keys) and
	// the owner's last_seq the batch read (owed_seq), and nothing of its schedule or its attempts.
	// A write since its last record already holds a mention's copy, by moving the owner's last_seq
	// past that record's owed_seq (model.MentionCopyHolderSQL); this record ends that hold. An
	// event with no mark can gain a destination by such a write, a route that moved or a follower
	// added, and the record then names it, so that it holds the copy as it holds the owner's later
	// events.
	owedAgain outcomeState = "owed_again"
)

type outcome struct {
	id         int64
	state      outcomeState
	rowVersion string
	// reached is every destination the batch reached, in the order of the event's destinations,
	// and refused every one NATS refused for good, with its error (sendState refused).
<<<<<<< HEAD
	reached []string
	refused []refusedDestination
	feed    *controllerFeedPlacement
	// unrecorded are those of reached that the record leaves out of published_destinations
	// (unrecordedCopies).
	unrecorded []unrecordedCopy
	batched    []string
=======
	reached   []string
	refused   []refusedDestination
	whileHeld []string
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
	// attempts and failure are the backed-off event's attempt count and why it failed.
	attempts int
	failure  string
	// delay is how long after the record a backed-off event falls due, or a blocked one whose
	// blocker was backed off by the same batch or whose mention is still being sent; until is when
	// a blocked one whose blocker was not due falls due, on the database's clock. A blocked event
	// falls due at the earlier of the two.
	delay            *time.Duration
	until            *time.Time
	owed             []string
	owedKnown        bool
	owedSeq          int
	accountedIntents []string

	recipients []eventRecipient
	// unmarked is that the batch read the event with no mark. Another holder can have settled the
	// event's recipients since, and the record then leaves it open for them (recordBatch).
	unmarked bool

	earlierTrace bool
}

func owedKeys(event *batchEvent, reached []string, refused []refusedDestination) []string {
	owed := []string{}
	if event.failure != nil {
		return owed
	}
	if event.incomplete {
		owed = append(owed, model.OwedAnySession)
	}
	if event.awaitingArchitect != architectAvailable {
		owed = append(owed, model.OwedIssueArchitect)
	}
	for _, dest := range event.destinationsOf {
		if !event.owes(dest, reached, refused) {
			continue
		}
		key := dest.owedKey()
		if dest.intent == nil && key != model.OwedTopicFamily {
			prefix, _ := model.OwedDestinationParts(dest.orderKey(event))
			key = prefix + key
		}
		if !slices.Contains(owed, key) {
			owed = append(owed, key)
		}
	}
	if event.architectOnly && len(owed) != 0 {
		return []string{model.OwedIssueArchitect}
	}
	return owed
}

func (e *batchEvent) owes(dest destination, reached []string, refused []refusedDestination) bool {
	if e.delivered.has(dest.subject) || slices.Contains(reached, dest.subject) {
		return false
	}
	if slices.ContainsFunc(refused, func(r refusedDestination) bool { return r.subject == dest.subject }) {
		return false
	}
	return (dest.forward == nil || dest.forward.skip == "") && !e.skippedSubject(dest.subject)
}

func (d destination) owedKey() string {
	key := d.key()
	switch {
	case d.intent != nil:
		return intentKey(*d.intent, "")
	case d.role != "":
		return subjectnames.OldForm(d.subject)
	case key == ownerTopicKey:
		return model.OwedTopicFamily
	default:
		return key
	}
}

func (o outcome) marks(holds bool) bool {
	return o.state == published && (holds || len(o.whileHeld) == 0)
}

type refusedDestination struct {
	subject string
	err     string
}

// settleEvent returns what event, sent by its batch, came to. An event that could not be read is
// backed off. One with a send that met a lost connection or the process stopping is released, and
// so is one whose destinations could not all be resolved because the process is stopping
// (batchEvent.resolveLost); releaseUnacknowledged releases one whose sends NATS did not acknowledge
// too. One with a send that met the hold's deadline settles as released as well, but its batch is
// left unrecorded, not released (scanBatch): that outcome is never written. One whose destinations
// could not all be resolved otherwise, or a send of which NATS answered with a failure, is backed
// off - below ERROR when every failure behind it is a role forward its holder's resolution held
// pending (waitForHolders), since such an event is waiting for a session, not failing. Otherwise
// one with a destination held back, or a copy held back for a mention still being sent (sendState
// waiting), is blocked: on its blockers (holdBack), and for mentionPendingDelay at most when a copy
// of it waits on a mention; and one with neither is published. A destination NATS refused for good
// (sendState refused) is neither a failure nor a hold: the outcome carries it, with its error, for
// refused_destinations, so an event whose sends all reached their destinations or were refused is
// published and never sent again. A copy the batch made no send to at all is neither of the two
// either: one D4 skipped, the comment its mention's intent having delivered it (sendState skipped),
// is recorded nowhere and the event is published with that subject in neither list; one waiting for
// a mention still being sent blocks the event with no attempt counted and nothing logged as a
// failure. A held-back copy so blocks the event only when no send of it failed or was lost: a
// denied or failed send backs the event off with its attempt counted, and a lost one releases it,
// as they would without the mention.
func (d Deps) settleEvent(event *batchEvent, releaseUnacknowledged bool) (result outcome) {
	result = outcome{id: event.event.ID}
	if event.failure != nil {
		return d.backOff(result, event.pendingEvent, event.failureLog, event.failure)
	}
	defer func() { writeRoleSends(event, result.state) }()
	for subject := range event.directRefusals {
		if event.refused[subject] != invalidDirectSubject {
			result.refused = append(result.refused, refusedDestination{subject: subject, err: invalidDirectSubject})
		}
	}
	var failures []error
	// holds are the forwards behind those failures that are a holder's hold and nothing else: an
	// event all of whose failures are holds is a wait rather than a failure.
	var holds []*roleForward
	if event.resolveErr != nil {
		failures = append(failures, event.resolveErr)
	}
	release := event.resolveLost
	awaitService, awaitWindow := 0, 0
	// waits is a copy of this event that waits for a mention of its comment still being sent, or for a
	// running controller (sendState waiting): it blocks the event and costs it no attempt.
	waits, waitsOn := false, "a mention's delivery"
	blockers := slices.Clone(event.held)
	answerLost := false
	for _, send := range event.sends {
		answerLost = answerLost || send.dest.forward.answerLost()
		switch send.state {
		case reached:
			result.reached = append(result.reached, send.dest.subject)
			if send.dest.coalescedSubject != "" {
				result.reached = append(result.reached, send.dest.coalescedSubject)
			}
			if send.batched || send.dest.forward.storedByRoleService() {
<<<<<<< HEAD
				result.batched = append(result.batched, send.dest.subject)
				if send.dest.coalescedSubject != "" {
					result.batched = append(result.batched, send.dest.coalescedSubject)
				}
=======
				result.whileHeld = append(result.whileHeld, send.dest.subject)
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
			}
		case refused:
			result.refused = append(result.refused, refusedDestination{subject: send.dest.subject, err: send.err.Error()})
		case failed:
			if releaseUnacknowledged && send.connection {
				release = true
				continue
			}
			if hold := send.heldByHolder(); hold != nil {
				holds = append(holds, hold)
			} else if send.awaitsRoleService() {
				awaitService++
			} else if errors.As(send.err, new(sendWindowWait)) {
				awaitWindow++
			}
			failures = append(failures, fmt.Errorf("%s %q: %w", send.dest.label, send.dest.id, send.err))
		case held:
			// A copy held behind another copy of this event is settled by that one, which failed
			// or waits: this event's outcome, still unwritten, would read as a release (holdBack).
			if send.heldBy != event {
				blockers = append(blockers, blocker{event: send.heldBy})
			}
		case skipped:
			// Sent to nobody and recorded nowhere: the mention's own intent delivered this comment
			// to that session (D4, decidePostIntentCopy). The subject goes into neither
			// published_destinations nor refused_destinations - that record is what says the
			// session was sent the event (deliveryaudit, deliveredGraph) - and the
			// event is published all the same, this copy being nothing it still owes (owedKeys).
		case waiting:
			// Sent to nobody yet: a mention of this comment is still being sent to that session,
			// so the copy behind it is decided again on the next try (decidePostIntentCopy). It
			// is no failure of the bus and no destination reached, so the event is blocked on it
			// and the subject stays owed (owedKeys).
			waits = true
			if errors.Is(send.err, errNoRunningController) {
				waitsOn = "a running controller"
			}
		default:
			release = true
		}
	}
	if release {
		d.log().Info("dispatch outbox: event released", "event_id", event.event.ID, "error", errors.Join(failures...))
		result.state = released
		if answerLost {
			result.attempts = d.countAttempt(event.pendingEvent)
		}
		return result
	}
	switch {
	case len(failures) > 0:
		switch cause := errors.Join(failures...); {
		case len(holds) == len(failures):
			return d.waitForHolders(result, event.pendingEvent, holds, cause)
		case len(holds)+awaitWindow == len(failures):
			d.log().Info(eventAwaitsSendWindow, "event_id", event.event.ID, "error", cause)
			return d.backOffAttempt(result, event.pendingEvent, cause)
		case len(holds)+awaitService+awaitWindow == len(failures):
			d.log().Info(eventAwaitsRoleService, "event_id", event.event.ID, "error", cause)
			return d.backOffAttempt(result, event.pendingEvent, cause)
		}
		return d.backOff(result, event.pendingEvent, "dispatch outbox: publish event", errors.Join(failures...))
	case len(blockers) > 0 || waits:
		if len(blockers) > 0 {
			result = holdBack(result, blockers)
		} else {
			d.log().Debug("dispatch outbox: event waits on "+waitsOn, "event_id", event.event.ID)
			result.state = blocked
		}
		if waits && result.state == blocked && (result.delay == nil || mentionPendingDelay < *result.delay) {
			result.delay = new(mentionPendingDelay)
		}
		return result
	case event.awaitingArchitect != architectAvailable:
		result.state = blocked
		if event.awaitingArchitect == architectScopePending || event.awaitingArchitect == architectControllerPending {
			result.delay = new(retry.BaseDelay)
		}
		return result
	}
	result.state = published
	return result
}

// backOff logs the event's failure at ERROR under what, to the outbox's logger (Deps.Logger), and
// backs it off (backOffAttempt).
func (d Deps) backOff(result outcome, item pendingEvent, what string, cause error) outcome {
	d.log().Error(what, "event_id", item.event.ID, "error", cause)
	return d.backOffAttempt(result, item, cause)
}

// waitForHolders reports an event every failure of which is a role forward its holder's
// resolution held pending, and backs it off exactly as backOff does. Nothing was sent and nothing
// failed: the event is waiting for each holder to answer, so the line is below ERROR and names
// the holders and the states they were held on, and an operator who greps ERROR or alerts on the
// publish-failure counter is not paged for an agent that stopped typing (dispatch://INFRA-392).
// An event with one hold and one real failure is a failure and goes through backOff.
func (d Deps) waitForHolders(result outcome, item pendingEvent, holds []*roleForward, cause error) outcome {
	holders := make([]string, 0, len(holds))
	states := make([]string, 0, len(holds))
	for _, hold := range holds {
		holders = append(holders, hold.holder)
		states = append(states, hold.heldState)
	}
	d.log().Info("dispatch outbox: event waits for its role's holder", "event_id", item.event.ID,
		"holder", strings.Join(holders, ","), "holder_state", strings.Join(states, ","), "error", cause)
	return d.backOffAttempt(result, item, cause)
}

func (d Deps) countAttempt(item pendingEvent) int {
	attempts := item.attempts + 1
	if attempts == retry.DeadLetterAttempts {
		d.log().Error("dispatch outbox: event reached dead-letter threshold", "event_id", item.event.ID, "attempts", attempts)
	}
	return attempts
}

// backOffAttempt returns result backed off by retry.Delay of the attempt it now counts, which the
// record adds to the database's clock.
func (d Deps) backOffAttempt(result outcome, item pendingEvent, cause error) outcome {
	result.state = backedOff
	result.attempts = d.countAttempt(item)
	result.delay = new(retry.Delay(result.attempts))
	result.failure = cause.Error()
	return result
}

// holdBack returns result blocked on blockers: due when the earliest of them is, so that it is read
// again beside its blocker and sent after it, rather than read at every wake while the blocker
// waits out a back-off. A blocker of the same batch that was released releases it too. Every
// blocker that carries an event is an earlier event of the same owner, settled before this one
// in the owner's own id order (publishBatch), and never the held event itself (planChains), so
// the outcome read of it is one the batch has written: an event's own unwritten outcome would
// read released here, on its zero state.
func holdBack(result outcome, blockers []blocker) outcome {
	result.state = blocked
	earlierDelay := func(delay *time.Duration) {
		if delay != nil && (result.delay == nil || *delay < *result.delay) {
			result.delay = delay
		}
	}
	earlierUntil := func(until *time.Time) {
		if until != nil && (result.until == nil || until.Before(*result.until)) {
			result.until = until
		}
	}
	for _, by := range blockers {
		if by.event == nil {
			earlierUntil(by.until)
			continue
		}
		switch by.event.outcome.state {
		case backedOff, blocked:
			earlierDelay(by.event.outcome.delay)
			earlierUntil(by.event.outcome.until)
		default:
			result.state, result.delay, result.until = released, nil, nil
			return result
		}
	}
	if result.delay == nil && result.until == nil {
		result.state = released
	}
	return result
}

// deferPastWindow returns the outcomes of the due events a batch chose but did not read: those of
// an owner with more than batchSize unpublished events whose first batchSize, every one read, are
// none of them due. Such an event waits on the earliest back-off of that window, the first moment
// the owner's window can move, rather than leave its owner chosen at every wake with nothing to
// send. An owner whose window the batch's cap cut short is left alone: the rest of its window is
// the next batch's.
func deferPastWindow(events []*batchEvent) []outcome {
	type window struct {
		read       map[int64]struct{}
		size       int
		due        bool
		earliest   *time.Time
		candidates []int64
	}
	windows := map[string]*window{}
	var owners []string
	for _, event := range events {
		if event.owner == "" {
			continue
		}
		w := windows[event.owner]
		if w == nil {
			w = &window{read: map[int64]struct{}{}, size: event.windowSize, candidates: event.candidates}
			windows[event.owner] = w
			owners = append(owners, event.owner)
		}
		w.read[event.event.ID] = struct{}{}
		if event.due {
			w.due = true
		} else if event.nextAttempt != nil && (w.earliest == nil || event.nextAttempt.Before(*w.earliest)) {
			w.earliest = event.nextAttempt
		}
	}
	var past []outcome
	for _, owner := range owners {
		w := windows[owner]
		if w.due || w.earliest == nil || len(w.read) < w.size {
			continue
		}
		for _, id := range w.candidates {
			if _, ok := w.read[id]; !ok {
				past = append(past, outcome{id: id, state: blocked, until: w.earliest})
			}
		}
	}
	return past
}

type closedEvents struct {
	ids               []int64
	unaccountedIntent []int64
}

type recordedEvents struct {
	closed  closedEvents
	updated []int64
}

// recordBatch's row of a role also takes the end of the try that the batch opened (openRoleTries), which $34 names by
// its time. Another time there is a later holder's open try, and stays. A copy that the batch did not try has its first
// try taken back. Where the write fails, the batch's tries stay open, and count as doubts.
func recordBatch(ctx context.Context, deps Deps, outcomes []outcome, holder uuid.UUID, reached graphWrite) (holds bool, events recordedEvents, err error) {
	if len(outcomes) == 0 {
		return true, recordedEvents{}, nil
	}
	ids := make([]int64, 0, len(outcomes))
	states := make([]string, 0, len(outcomes))
	attempts := make([]*int32, 0, len(outcomes))
	delays := make([]*float64, 0, len(outcomes))
	until := make([]*time.Time, 0, len(outcomes))
	failures := make([]*string, 0, len(outcomes))
	owedKnown := make([]bool, 0, len(outcomes))
	batched := make([]bool, 0, len(outcomes))
	owedSeqs := make([]int32, 0, len(outcomes))
	rowVersions := make([]string, 0, len(outcomes))
	var reachedIDs []int64
	var reachedTopics []string
	var reachedBatched []bool
	var owedIDs []int64
	var owed []string
	var refusedIDs []int64
	var refusedSubjects, refusedErrors []string
	var feedIDs []int64
	var feedHolders []string
	var feedSentSince []time.Time
	accounted := []string{}
	var recipientIDs, recipientPlaces []int64
	var recipientKinds, recipientAddressees, recipientReasons []string
	var recipientFollows, recipientBatched []bool
	var closing []int64
	var recipientTries []*float64
	var recipientTryReasons []string
	var recipientTryUnknown []bool
	for _, result := range outcomes {
		ids = append(ids, result.id)
		if result.unmarked && result.state == published {
			closing = append(closing, result.id)
		}
		states = append(states, string(result.state))
		rowVersions = append(rowVersions, result.rowVersion)
		var attempt *int32
		var failure *string
		if result.attempts > 0 {
			attempt = new(int32(result.attempts))
		}
		if result.state == backedOff {
			failure = new(result.failure)
		}
		attempts = append(attempts, attempt)
		failures = append(failures, failure)
		var delay *float64
		if result.delay != nil {
			delay = new(result.delay.Seconds())
		}
		delays = append(delays, delay)
		until = append(until, result.until)
		if result.feed != nil {
			feedIDs = append(feedIDs, result.id)
			feedHolders = append(feedHolders, result.feed.holder)
			feedSentSince = append(feedSentSince, result.feed.at)
		}
		for _, topic := range result.reached {
			reachedIDs = append(reachedIDs, result.id)
			reachedTopics = append(reachedTopics, topic)
			reachedBatched = append(reachedBatched, slices.Contains(result.whileHeld, topic))
		}
		owedKnown = append(owedKnown, result.owedKnown)
		batched = append(batched, len(result.whileHeld) != 0)
		owedSeqs = append(owedSeqs, int32(result.owedSeq))
		for _, key := range result.owed {
			owedIDs = append(owedIDs, result.id)
			owed = append(owed, key)
		}
		for _, destination := range result.refused {
			refusedIDs = append(refusedIDs, result.id)
			refusedSubjects = append(refusedSubjects, destination.subject)
			refusedErrors = append(refusedErrors, destination.err)
		}
		accounted = append(accounted, result.accountedIntents...)
		for _, row := range result.recipients {
			recipientIDs = append(recipientIDs, result.id)
			recipientKinds = append(recipientKinds, row.Kind)
			recipientAddressees = append(recipientAddressees, row.Addressee)
			recipientReasons = append(recipientReasons, row.Reason)
			recipientPlaces = append(recipientPlaces, int64(row.Place))
			recipientFollows = append(recipientFollows, row.Follows)
			recipientBatched = append(recipientBatched, row.WhileHeld)
			recipientTryUnknown = append(recipientTryUnknown, result.earlierTrace)
			var ago *float64
			reason := ""
			if row.try != nil {
				ago, reason = new(row.try.ago.Seconds()), row.try.reason
			}
			recipientTries = append(recipientTries, ago)
			recipientTryReasons = append(recipientTryReasons, reason)
		}
	}
	args := []any{publisherHold, holder, ids, states, attempts, delays, until, failures, reachedIDs, reachedTopics,
		owedKnown, owedIDs, owed, owedSeqs, refusedIDs, refusedSubjects, refusedErrors, invalidDirectSubject, batched, reachedBatched, deps.take,
		recipientIDs, recipientKinds, recipientAddressees, recipientReasons, recipientPlaces, recipientFollows, recipientBatched, closing,
		recipientTries, recipientTryReasons, rolesend.MaybeStored, recipientTryUnknown, deps.triesOpenedAt, accounted, rowVersions, feedIDs, feedHolders, feedSentSince}
	arms, stored, err := graphstore.WriteArmsWhere(len(args)+1, reached.nodes, reached.tuples, reached.claims,
		graphstore.ConditionalTuples{Where: `(select mine from event_record_hold)`, Tuples: reached.batched})
	if err != nil {
		return false, recordedEvents{}, fmt.Errorf("record the batch's outcome: %w", err)
	}
	if arms != "" {
		arms = ",\n" + arms
	}
	args = append(args, stored...)
	var recordedWarnings, leftOpen []int64
	batch := &pgx.Batch{}
	batch.Queue(`select from events where id = any($1::bigint[]) order by id for no key update`, ids)
	batch.Queue(`
		with event_record_hold as (
			select exists (
				select 1 from duty_holds where name = $1 and holder = $2 and token_write = $21 and expires_at > now()
			) as mine
		), outcome as (
			select o.id, settled.state, o.attempts, o.delay, o.until, o.failure, o.owed_known, o.owed_seq, o.row_version,
			       settled.state = 'published' and (h.mine or not o.batched) as marked
			from unnest($3::bigint[], $4::text[], $5::int[], $6::float8[], $7::timestamptz[], $8::text[], $11::bool[], $14::int[], $19::bool[], $36::text[])
				as o(id, state, attempts, delay, until, failure, owed_known, owed_seq, batched, row_version)
			cross join event_record_hold h
			cross join lateral (select case
				when o.id = any($29::bigint[]) and exists (select from event_recipients_written w where w.event_id = o.id) then 'released'
				else o.state end as state) settled
		), reached as (
			select id, array_agg(topic order by position) as topics
			from unnest($9::bigint[], $10::text[], $20::bool[]) with ordinality as r(id, topic, batched, position)
			cross join event_record_hold h
			where h.mine or not batched
			group by id
		), owed as (
			select id, array_agg(key order by position) as keys
			from unnest($12::bigint[], $13::text[]) with ordinality as w(id, key, position)
			group by id
		), refused as (
			select id, jsonb_object_agg(subject, reason) as subjects
			from unnest($15::bigint[], $16::text[], $17::text[]) as f(id, subject, reason)
			group by id
		), recipient as (
			select r.*
			from unnest($22::bigint[], $23::text[], $24::text[], $25::text[], $26::bigint[], $27::boolean[], $28::boolean[],
				$30::float8[], $31::text[], $33::boolean[])
				as r(id, kind, addressee, reason, place, follows_thread, batched, tried_ago, try_reason, first_try_unknown)
			cross join event_record_hold h
			where h.mine or not r.batched
		), ordered as materialized (
			select o.*, h.mine, r.topics, w.keys, f.subjects
			from outcome o
			cross join event_record_hold h
			left join reached r on r.id = o.id
			left join owed w on w.id = o.id
			left join refused f on f.id = o.id
			where o.row_version = '' or exists (select from event_delivery_state s where s.id = o.id and s.xmin::text = o.row_version)
			order by o.id offset 0
		), recorded as materialized (
			select o.id as event_id, s.closed, case when s.warning then o.id end as warning_id
			from ordered o
			cross join lateral event_delivery_record(o.id, o.state, o.attempts, o.delay, o.until, o.failure,
				o.topics, o.subjects, o.owed_known, o.keys, o.owed_seq, o.marked, o.mine,
				o.id in (select id from recipient), $18) s
			where s.recorded
		), recipients as (
			insert into event_recipients as held (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at, follows_thread,
				first_tried_at, last_try_reason, first_try_unknown)
			select e.id, r.kind, r.addressee, r.reason, r.place,
			       `+model.PersonWordsSQL("e")+`, false, e.created_at, r.follows_thread,
			       now() - make_interval(secs => r.tried_ago), nullif(r.try_reason, ''), r.first_try_unknown
			from recipient r
			join events e on e.id = r.id
			where r.tried_ago is not null or r.id in (select event_id from recorded)
			order by r.id, r.kind, r.addressee
			on conflict (event_id, addressee_kind, md5(addressee)) do update set
				first_tried_at = case
					when excluded.first_tried_at is null then nullif(held.first_tried_at, $34)
					else coalesce(held.first_tried_at, excluded.first_tried_at)
				end,
				last_try_reason = case
					when excluded.first_tried_at is null or held.last_try_reason = $32 then held.last_try_reason
					else excluded.last_try_reason
				end,
				open_try_at = nullif(held.open_try_at, $34)
			where excluded.first_tried_at is not null or held.open_try_at = $34
		), controller_feeds as (
			insert into outbox_controller_feeds (event_id, project_key, holder_session, sent_since)
			select r.event_id, e.project_key, f.holder, f.sent_since
			from recorded r
			join events e on e.id = r.event_id
			join unnest($37::bigint[], $38::text[], $39::timestamptz[]) as f(id, holder, sent_since) on f.id = r.event_id
			where r.closed
			on conflict (event_id) do nothing
		)`+arms+`
		select mine, (select array_agg(event_id) from recorded where closed),
			(select array_agg(recorded.event_id) from recorded where recorded.closed and exists (
				select 1 from delivery_intents i where i.event_id = recorded.event_id and i.id <> all($35::text[]::uuid[])
			)),
			(select array_agg(warning_id) from recorded where warning_id is not null),
			(select array_agg(id) from outcome where id = any($29::bigint[]) and state = 'released'),
			(select array_agg(event_id) from recorded)
		from event_record_hold
	`, args...).QueryRow(func(row pgx.Row) error {
		return row.Scan(&holds, &events.closed.ids, &events.closed.unaccountedIntent, &recordedWarnings, &leftOpen, &events.updated)
	})
	if err := deps.lanes.statement(func() error {
		if deadline, ok := ctx.Deadline(); ok {
			left := store.AtLeastMilliseconds(max(time.Until(deadline), time.Millisecond))
			batch.QueuedQueries = slices.Insert(batch.QueuedQueries, 0, &pgx.QueuedQuery{
				SQL: `select set_config('transaction_timeout', $1, true)`, Arguments: []any{strconv.FormatInt(left, 10)},
			})
		}
		return deps.Store.Pool.SendBatch(ctx, batch).Close()
	}); err != nil {
		return false, recordedEvents{}, fmt.Errorf("record the batch's outcome: %w", err)
	}
	deps.EventsPublished.Add(int64(len(events.closed.ids)))
	for index := range outcomes {
		if slices.Contains(leftOpen, outcomes[index].id) {
			outcomes[index].state = released
		}
	}
	for _, id := range recordedWarnings {
		deps.log().Warn("dispatch outbox: invalid direct session destination", "event_id", id)
	}
	return holds, events, nil
}

// resolveDestinations gives every event of a batch that has an owner and can be read its envelope
// and destinations (eventDestinations), reading the followers, authors, recipients and failed
// mentions all of them need at once (loadLookups), a not-due event's as a due one's: its
// destinations are what it holds its owner's later events back from (planChains). An event whose
// envelope cannot be built has no destination, and the error backs it off. A lookup that failed
// because ctx ended - a recipient read the process's stop cancelled (loadLookups) - marks its event
// resolveLost, which releases it as a send the stop cut off does (settleEvent). An event whose list
// ends at a recipient read that failed is incomplete (unansweredRecipients, batchEvent.incomplete).
// At the end a session's copy goes from the list where the session's person may not see the event's
// project now, and keeps the error that its send then fails with where that could not be read
// (leaveOutUnseenCopies).
func resolveDestinations(ctx context.Context, deps Deps, events []*batchEvent) error {
	var resolvable []*batchEvent
	dependencySources := make(map[string]struct{})
	ownSources := make(map[string]struct{})
	var finalized []int64
	var sourceEvents []taskSourceEvent
	want := newWanted()
	var notices placedNotices
	for _, event := range events {
		if event.failure != nil || event.owner == "" {
			continue
		}
		build := envelope
		if deps.counting && !event.fullCountPayload {
			build = countEnvelope
		}
		item, err := build(event.event, event.slug, event.record)
		if err == nil {
			if err = item.Validate(); err != nil {
				err = fmt.Errorf("validate envelope: %w", err)
			}
		}
		if err != nil {
			event.resolveErr = err
			continue
		}
		event.item = item
		if deps.snapshot == nil {
			if err := notices.add(event); err != nil {
				event.resolveErr = err
				continue
			}
		}
		resolvable = append(resolvable, event)
		if source, wakes, own := taskDependencySource(event.event, event.record); wakes {
			dependencySources[source] = struct{}{}
			if own {
				ownSources[source] = struct{}{}
			}
			if event.event.Type == "pull_request.finalized" {
				finalized = append(finalized, event.event.ID)
			}
		}
		if source, wakes := taskHolderSource(event.event, event.record); wakes {
			sourceEvents = append(sourceEvents, taskSourceEvent{id: event.event.ID, source: source})
		}
		_, _ = eventDestinations(event, want)
	}
	// The lookups' statements run one after another, and the gate is held from the first to the
	// last (lanes.statement), so no other batch's statement is run between two of them.
	var found *lookups
	var dependentIssues map[string][]taskDependentIssue
	var grantTargets, joinedTargets map[int64][]taskDependentIssue
	var dependencyErr error
	db := deps.queryer()
	if err := deps.lanes.statement(func() error {
		var err error
		found, err = loadLookups(ctx, db, deps.relaying, want)
		if err != nil {
			return err
		}
		if len(dependencySources) != 0 {
			dependentIssues, dependencyErr = readTaskDependentIssues(ctx, db, slices.Sorted(maps.Keys(dependencySources)),
				slices.Sorted(maps.Keys(ownSources)), deps.TaskPlanDependents)
		}
		if dependencyErr == nil && len(sourceEvents) != 0 {
			grantTargets, dependencyErr = readTaskGrantWakeTargets(ctx, db, sourceEvents)
		}
		if dependencyErr == nil && len(finalized) != 0 {
			joinedTargets, dependencyErr = readTaskJoinedWakeTargets(ctx, db, finalized)
		}
		notices.hideOrigins(ctx, deps)
		return nil
	}); err != nil {
		return err
	}
	found.checkChildArchitectScopes(ctx, deps.readArchitectScope, want.childArchitects)
	resolved := prepareRecipientRoles(ctx, deps, want, found)
	_, canReadControllerClaims := deps.RoleClaims.(controllerHolderReader)
	for _, event := range resolvable {
		to, err := eventDestinations(event, found)
		source, wakes := taskHolderSource(event.event, event.record)
		if wakes {
			if dependencyErr != nil {
				err = errors.Join(err, dependencyErr)
			} else {
				targets := slices.Clone(grantTargets[event.event.ID])
				if _, dependents, own := taskDependencySource(event.event, event.record); dependents {
					for _, target := range dependentIssues[source] {
						if target.issue != source || own {
							targets = append(targets, target)
						}
					}
				}
				targets = append(targets, joinedTargets[event.event.ID]...)
				for _, target := range targets {
					dest, buildErr := taskDependentDestination(event.item, event.event.ID, target)
					if buildErr != nil {
						err = errors.Join(err, buildErr)
						continue
					}
					to.addDestination(dest)
				}
			}
		}
		if canReadControllerClaims {
			to.addLateControllerReplies()
		}
		event.destinationsOf, event.resolveErr = to.list, err
		for index := range event.destinationsOf {
			dest := &event.destinationsOf[index]
			if result, ok := resolved[dest.role]; ok && !event.delivered.has(dest.subject) {
				dest.forward = eventRoleForward(deps, event, dest.role, result)
			}
		}
		event.awaitingArchitect = to.awaitingArchitect
		event.directRefusals, event.accountedIntents = to.directRefusals, to.accountedIntents
		event.resolveLost = lostToContextEnd(ctx, event.resolveErr)
		var unanswered *unansweredRecipients
		event.incomplete = errors.As(event.resolveErr, &unanswered)
		event.unread = event.incomplete || wakes && dependencyErr != nil
		event.intents = found.intentsOfEvent(event.event.ID)
	}
	leaveOutUnseenCopies(ctx, deps, resolvable)
	return nil
}

// A plan record has no issue owner, so its issue also needs a canonical dependency wake.
func taskDependencySource(event model.Event, record *recordIssue) (source string, wakes, own bool) {
	if event.ArtifactID != nil {
		return "", false, false
	}
	if event.IssueKey == nil {
		if record != nil && event.Type == model.PlanRecordedEventType {
			return record.key, true, true
		}
		return "", false, false
	}
	switch event.Type {
	case report.TaskChangedEvent, report.TaskGitHubReadinessChangedEvent, report.Event, model.PlanRecordedEventType, "issue.closed", "issue.pull_request_attribution_changed", "pull_request.finalized":
		return *event.IssueKey, true, false
	case "issue.updated":
		if _, undecoded := event.Payload.(model.UndecodedEventPayload); undecoded {
			return *event.IssueKey, true, false
		}
		update, _ := issueOf(event)
		if !slices.Contains(update.Changed, "status") && !slices.Contains(update.Changed, "blocked_by") {
			return "", false, false
		}
		return *event.IssueKey, true, false
	default:
		return "", false, false
	}
}

// taskHolderSource names the issue whose tasks an event changes: for each event that wakes the issue's
// dependents, and for each other one at which the daemon of a task's holder reads the issue again.
func taskHolderSource(event model.Event, record *recordIssue) (source string, wakes bool) {
	if source, wakes, _ := taskDependencySource(event, record); wakes {
		return source, true
	}
	if event.IssueKey == nil || event.ArtifactID != nil {
		return "", false
	}
	update, _ := issueOf(event)
	return *event.IssueKey, report.ChangesIssueTasks(event.Type, report.IssueUpdate{Changed: update.Changed, Status: update.Status,
		StatusRights: update.StatusRights, LegionLabelChange: update.LegionLabelChange})
}

type taskDependentIssue struct {
	project string
	issue   string
}

// taskSourceEvent is an event of the issue source that changes its tasks (taskHolderSource). A plan
// record has no issue of its own, so the source stands beside its id.
type taskSourceEvent struct {
	id     int64
	source string
}

// readTaskGrantWakeTargets answers the issues whose teams hold or held a task of an event's source. A
// team can hold a task without depending on it.
//
// The daemon of a team in the source's own project reads the source's events itself, and is asked only
// to reread the open grant of a changed task. The daemon of another project hears of the source by
// these wakes alone: every event of the source wakes the holder, also of a closed or cancelled task,
// and a change of a task wakes each open issue that has held it, since a release takes the holder out
// of the slot before the event is sent. A private source wakes them too: the wake names the team's
// issue and no other.
//
// The slot is read when the event is sent. A holder that another plan took out of it in the seconds
// before is not found, and its daemon learns of the event at its next hourly read of the source.
//
// The lateral with offset 0 takes the team's issue out of the attempt before the join. Under the row
// rules Postgres gives an index no condition that holds the operator ->>, which is not leakproof, and
// would read every issue of the team's project for each attempt.
func readTaskGrantWakeTargets(ctx context.Context, db store.Queryer, events []taskSourceEvent) (map[int64][]taskDependentIssue, error) {
	ids, sources := make([]int64, len(events)), make([]string, len(events))
	for i, event := range events {
		ids[i], sources[i] = event.id, event.source
	}
	rows, err := db.Query(ctx, `
		select distinct e.id, team.project_key, team.key
		from unnest($1::bigint[], $2::text[]) as changed(id, source)
		join events e on e.id = changed.id
		join issues source on source.key = changed.source
		join workflow_task_slots s on s.issue_key = source.key
		cross join lateral (
			select e.type = $3 and coalesce(e.payload->>'task' in (s.task_key, s.task_id), false) as task
		) changes
		cross join lateral (
			select a.id, a.task->>'team_issue' as team_issue, a.team_project
			from workflow_task_attempts a
			where a.issue_key = s.issue_key and a.task_key = s.task_key and (a.id = s.attempt or changes.task)
			offset 0
		) a
		join issues team on team.key = a.team_issue and team.project_key = a.team_project
		where team.key <> source.key and case when team.project_key = source.project_key
			then changes.task and a.id = s.attempt and s.closed_at is null and not s.cancelled
			else a.id = s.attempt or team.closed_at is null end
		order by e.id, team.project_key, team.key
	`, ids, sources, report.TaskChangedEvent)
	if err != nil {
		return nil, fmt.Errorf("read task grant wake destinations: %w", err)
	}
	return readWakeTargets(rows)
}

func readWakeTargets(rows pgx.Rows) (map[int64][]taskDependentIssue, error) {
	defer rows.Close()
	targets := make(map[int64][]taskDependentIssue)
	for rows.Next() {
		var id int64
		var target taskDependentIssue
		if err := rows.Scan(&id, &target.project, &target.issue); err != nil {
			return nil, err
		}
		targets[id] = append(targets[id], target)
	}
	return targets, rows.Err()
}

func readTaskJoinedWakeTargets(ctx context.Context, db store.Queryer, eventIDs []int64) (map[int64][]taskDependentIssue, error) {
	rows, err := db.Query(ctx, `
		select distinct e.id, source.project_key, source.key
		from events e
		`+store.AttributedPullRequestMergeSourcesJoin("e.payload->>'repository'", "(e.payload->>'number')::int")+`
		`+store.AttributedPullRequestMergeTargetJoin+`
		join issues source on source.key = h.issue_key
		where e.id = any($1::bigint[]) and e.payload->>'state' = 'merged' and h.base_ref = e.payload->>'base'
		  and landed.issue_key = e.issue_key and landed.issue_key <> source.key
		  and lower(landed.repo) = lower(e.payload->>'repository')
		  and landed.number::text = e.payload->>'number'
		  and landed.head_sha = e.payload->>'head' and landed.merge_commit_sha = e.payload->>'merge'
		order by e.id, source.project_key, source.key`, eventIDs)
	if err != nil {
		return nil, fmt.Errorf("read joined delivery wake destinations: %w", err)
	}
	return readWakeTargets(rows)
}

// readTaskDependentIssues answers, for each source issue, the issues a change of it wakes: its
// ancestors, the issues blocked by it or by an ancestor, and the issues whose selected plan depends
// on it. A source never wakes itself, except a source in own, whose record no issue owns
// (taskDependencySource): its own issue is one of its targets too.
func readTaskDependentIssues(ctx context.Context, db store.Queryer, sources, own []string,
	selectedPlanDependents func(context.Context, store.Queryer, []string) (map[string][]string, error),
) (map[string][]taskDependentIssue, error) {
	var planSources, planIssues []string
	if selectedPlanDependents != nil {
		dependents, err := selectedPlanDependents(ctx, db, sources)
		if err != nil {
			return nil, fmt.Errorf("read selected task plan dependents: %w", err)
		}
		for _, source := range sources {
			for _, issue := range dependents[source] {
				planSources = append(planSources, source)
				planIssues = append(planIssues, issue)
			}
		}
	}
	rows, err := db.Query(ctx, `
		with recursive ancestry(source, issue_key, parent_key) as (
			select i.key, i.key, i.parent_key
			from unnest($1::text[]) as source(key)
			cross join lateral (
				select key, parent_key from issues where key = source.key limit 1
			) i
			union
			select a.source, parent.key, parent.parent_key
			from ancestry a cross join lateral (
				select key, parent_key from issues where key = a.parent_key limit 1
			) parent
		), affected(source, issue_key) as (
			select source, issue_key from ancestry where issue_key <> source
			union
			select a.source, l.issue_key from ancestry a
			cross join lateral (
				select issue_key from issue_links where target_key = a.issue_key and kind = 'blocked_by'
				offset 0
			) l
			union
			select source, issue_key from unnest($2::text[], $3::text[]) as plan(source, issue_key)
			union
			select key, key from unnest($4::text[]) as own(key)
		)
		select a.source, i.project_key, i.key
		from affected a cross join lateral (
			select key, project_key from issues where key = a.issue_key limit 1
		) i
		where a.source <> i.key or a.source = any($4::text[])
		order by a.source, i.key
	`, sources, planSources, planIssues, own)
	if err != nil {
		return nil, fmt.Errorf("read task dependency wake destinations: %w", err)
	}
	defer rows.Close()
	targets := make(map[string][]taskDependentIssue)
	for rows.Next() {
		var source string
		var target taskDependentIssue
		if err := rows.Scan(&source, &target.project, &target.issue); err != nil {
			return nil, fmt.Errorf("read task dependency wake destination: %w", err)
		}
		targets[source] = append(targets[source], target)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read task dependency wake destinations: %w", err)
	}
	return targets, nil
}

func taskDependentDestination(source contracts.Envelope, sourceID int64, target taskDependentIssue) (destination, error) {
	wake := report.NewTaskDependencyWake(sourceID, target.issue, target.project)
	payload, err := json.Marshal(wake)
	if err != nil {
		return destination{}, fmt.Errorf("encode task dependency wake for %s: %w", target.issue, err)
	}
	item := contracts.Envelope{
		EventID:        source.EventID,
		Source:         source.Source,
		SourceEventID:  source.SourceEventID,
		Topic:          contracts.DispatchIssueSubject(target.project, target.issue, wake.Type),
		DedupeKey:      source.DedupeKey + ":dependency:" + target.issue,
		IssuedAt:       source.IssuedAt,
		Payload:        string(payload),
		PayloadSummary: target.issue + " task dependency changed",
		TraceID:        source.TraceID,
	}
	return destination{subject: item.Topic, label: "publish task dependency wake", id: target.issue, envelope: &item, wakes: target.project}, nil
}

func (deps *Deps) readArchitectScope(ctx context.Context, holder string) architectSessionScope {
	if deps.Sessions == nil {
		return architectSessionScope{}
	}
	entry, err := deps.Sessions.Holder(ctx, holder)
	if err != nil {
		return architectSessionScope{}
	}
	return architectSessionScope{
		projects:          entry.Projects,
		registeredService: !entry.BrokerToken && len(entry.Projects) == 0 && entry.CredentialRecorded(),
	}
}

// destinations is what one event is sent to, each subject once.
type destinations struct {
	project        string
	copyForm       subjectnames.SessionCopyForm
	list           []destination
	seen           map[string]struct{}
	directRefusals map[string]struct{}
	// intentTargets are the targets of this event's delivery intents (D4), the mentions it
	// carries, and commentID the id of its comment, for a comment event that has intents. The
	// comment's other copies go on their chains behind those intents, where the attempts of these
	// mentions, and of no other mention of the comment, decide each one's skip or dedupe key
	// (decidePostIntentCopy). lostAnswers are the ids of those whose answer was lost.
	intentTargets     []string
	lostAnswers       []string
	commentID         string
	awaitingArchitect architectWait
	controllerRecipients
	want                  *wanted
	copyErr               error
	messageReplyID        string
	messageReplyRecipient string
	addressedReplies      [2]string
	lateControllerReplies [2]lateControllerReply
	// followers are the sessions the comment's thread reaches because they follow it, whose
	// copies say so (destination.followsThread).
	followers map[string]bool
	// eventID is the event's id, which tells a mention of the comment that was out when an edit was
	// written from one that a later edit made. undecided holds, for each session that is kept only
	// for a mention of an earlier event (keepsForMention), the comment whose attempts decide its copy
	// (destination.undecided).
	eventID   int64
	undecided map[string]string

	accountedIntents []string
}

// markPostIntentCopy marks dest, a copy of a comment event that has delivery intents, as one D4
// decides behind that event's mention intents on its session's chain (decidePostIntentCopy), and
// leaves every other copy as it is.
func (d *destinations) markPostIntentCopy(dest *destination) {
	if d.commentID != "" {
		dest.postIntentComment = d.commentID
		dest.postIntentTargets = d.intentTargets
		dest.postIntentLost = d.lostAnswers
	}
}

func (d *destinations) add(subject, label, id string) {
	d.addDestination(destination{subject: subject, label: label, id: id})
}

func (d *destinations) addDestination(dest destination) {
	if _, ok := d.seen[dest.subject]; ok {
		return
	}
	d.seen[dest.subject] = struct{}{}
	d.list = append(d.list, dest)
}

const invalidDirectSubject = "session ID is not one literal NATS subject token"

func (d *destinations) addDirectSession(sessionID, label, id, reason string, routine bool) *destination {
	if !native.ValidSubjectToken(sessionID) {
		if d.directRefusals == nil {
			d.directRefusals = make(map[string]struct{})
		}
		d.directRefusals[contracts.LegacyAgentSubject(sessionID)] = struct{}{}
		return nil
	}
	placed, err := d.copyForm.Place(d.project, sessionID)
	dest := destination{subject: placed.Subject, topic: placed.Topic, unnamed: err, label: label, id: id, reason: reason}
	if routine {
		dest.routineSession = sessionID
		dest.controllerDelivery = contracts.ControllerDeliveryRoutine
	} else {
		dest.controllerDelivery = contracts.ControllerDeliveryDeliberate
	}
	d.markPostIntentCopy(&dest)
	if comment, ok := d.undecided[sessionID]; ok {
		dest.undecided, dest.postIntentComment = true, comment
	}
	if sessionID == d.messageReplyRecipient {
		dest.messageReplyID = d.messageReplyID
	}
	if _, exists := d.seen[dest.subject]; exists {
		for index := range d.list {
			existing := &d.list[index]
			if existing.subject == dest.subject {
				if !routine {
					existing.routineSession = ""
					existing.controllerDelivery = contracts.ControllerDeliveryDeliberate
				}
				return existing
			}
		}
		return nil
	}
	d.addDestination(dest)
	return &d.list[len(d.list)-1]
}

// mentionDecidesCopy reports whether a mention this event carries an intent of decides the copy
// bound for sessionID, which keepsForMention asks for the two rules that would otherwise leave a
// session out.
//
// A copy kept so is decided behind the intent on the session's chain (decidePostIntentCopy):
// skipped where that mention reached the session, sent under the failed mention's key where it did
// not (D4). Only a session: target is read, and a role: target is not: one role mention no session
// is pinned to yet would otherwise keep every credit of the document.
func (d *destinations) mentionDecidesCopy(sessionID string) bool {
	return slices.Contains(d.intentTargets, "session:"+sessionID)
}

// keepsForMention reports whether a mention of the comment keeps a copy for sessionID, which the two
// rules that would otherwise leave a session out ask before they drop it
// (addAuthorRoutes.considerCredit, threadLeave.keeps): the credits of a document on an issue a
// session claims, and a session that left the thread. One this event carries an intent of keeps it
// (mentionDecidesCopy). One of an earlier event with an attempt that failed or is still being sent
// keeps it undecided: every attempt of that mention, as the copy's turn reads them, decides the copy
// (decideUndecidedCopy). A role's mention keeps none before an attempt names sessionID (mentionOutcomes),
// for the reason that mentionDecidesCopy gives.
func (d *destinations) keepsForMention(mentions mentionOutcomes, sessionID string) bool {
	if d.mentionDecidesCopy(sessionID) {
		return true
	}
	first, missed := mentions.missed[sessionID]
	if !missed || first > d.eventID {
		return false
	}
	if d.undecided == nil {
		d.undecided = map[string]string{}
	}
	d.undecided[sessionID] = mentions.comment
	return true
}

func (d *destinations) addSessions(sessionIDs []string, label, reason string) {
	for _, sessionID := range sessionIDs {
		d.addDirectSession(sessionID, label, sessionID, reason, true)
	}
}

// eventDestinations lists item's destinations in the order they are recorded: its owner's
// topic (item.item.Topic), then - for an event that
// notifies and is not a targeted message - its owner's route, its claimant route, its primary
// document's sessions and its author routes, then its follower routes, the agents and roles an
// answer's text names, the previous claimant's notice and the sessions of a check-in change.
// For a marked event those recipients are the rows recorded for it, in their places, with no
// lookup of any of them (addRecipients), also when this build does not decode its payload; one
// it decodes then goes to the sessions its reply addresses (addControllerReply) and to its
// issue's architect (addIssueArchitect) as an unmarked event does, which its rows cannot decide.
// An unmarked event that it does not decode goes to its owner's topic alone, and one that
// notifies and is of a type it does not declare to its owner's route too. A session a mention
// of the comment is on its way to, or reached, is listed all the same: its copy is decided
// once its turn comes behind that mention (decidePostIntentCopy). A lookup that fails, or a
// route that does not parse, ends the list there: the destinations before it are returned with
// the error, which backs the event off once they are sent. So a recipient read the batch has
// no answer for (unansweredRecipients) still lets the owner topic, the route and the claimant
// go first.
func eventDestinations(item *batchEvent, look lookup) (_ *destinations, routeErr error) {
	event := item.event
	d := &destinations{project: item.project(), copyForm: item.copyForm, seen: map[string]struct{}{}, eventID: event.ID}
	switch l := look.(type) {
	case *wanted:
		d.want = l
	case *lookups:
		d.controllerRecipients = l.controllerRecipients
	}
	defer func() {
		for index := range d.list {
			dest := &d.list[index]
			if dest.routineSession != "" && slices.Contains(d.addressedReplies[:], dest.routineSession) {
				dest.routineSession = ""
				dest.controllerDelivery = contracts.ControllerDeliveryDeliberate
			}
		}
		if d.copyErr != nil {
			routeErr = errors.Join(routeErr, d.copyErr)
		}
	}()
	// Owner subjects need no recipient lookup. Build them only on the send-planning pass.
	if _, collecting := look.(*wanted); !collecting && !item.architectOnly {
		for _, subject := range ownerSubjects(event, item.item) {
			d.add(subject, "publish owner topic", subject)
		}
	}
	if _, undecoded := event.Payload.(model.UndecodedEventPayload); undecoded && !item.marked && event.Type != model.ControllerFeedEventType {
		if event.Notify && !model.DeclaresEventPayload(event.Type) {
			return d, addRoute(d, item.routing.route)
		}
		return d, nil
	}
	message, _ := messageOf(event)
	targeted := (event.Type == "message.created" || event.Type == "message.answered") && textOf(message.Target) != ""
	var eventIntents []eventIntent
	if targeted || mayCarryIntents(event) {
		eventIntents = look.intentsOfEvent(event.ID)
	}
	d.intentTargets, d.commentID = intentTargetsOf(eventIntents), intentCommentOf(eventIntents)
	d.lostAnswers = lostAnswersOf(eventIntents)
	for _, ei := range eventIntents {
		if ei.intent.State != model.IntentPending {
			d.accountedIntents = append(d.accountedIntents, ei.intent.ID)
		}
		if ei.intent.Attempt != 1 || ei.intent.State != model.IntentPending || ei.leftToLater {
			continue
		}
		intentCopy := ei.intent
		d.accountedIntents = append(d.accountedIntents, intentCopy.ID)
		d.addDestination(destination{
			subject: intentSubject(intentCopy.ID),
			label:   "relay delivery intent",
			id:      intentCopy.ID,
			intent:  &intentCopy,
		})
	}
	if item.architectOnly {
		return d, addIssueArchitect(item, look, d)
	}
	if item.marked {
		d.addRecipients(event, item.recipients)
		if _, undecoded := event.Payload.(model.UndecodedEventPayload); undecoded {
			return d, nil
		}
		if err := addControllerReply(event, look, d); err != nil {
			return d, err
		}
		return d, addIssueArchitect(item, look, d)
	}
	if event.Type == model.ControllerFeedEventType {
		role := contracts.ControllerRoleToken(strings.ToLower(event.Project))
		d.addRole(role, "controller feed", role, model.RecipientReasonController)
		return d, nil
	}
	routing := item.routing
	var carriedApproval bool
	var followerErr error
	if ask, _ := model.AskOf(event); newAskAnswer(event) && ask.Kind == "approval" && ask.ID != "" {
		carriedApproval, followerErr = look.carriedApprovalAnswer(event.ID)
	}
	if event.Notify && !targeted && followerErr == nil {
		if err := addRoute(d, routing.route); err != nil {
			return d, err
		}
		addClaimantRoute(event, routing.claimant, d)
		// From here a copy to a follower of the comment's thread says so, whether the spec's
		// credit or the thread added it: leaving the thread stops it either way, where it would
		// stop neither the route's copy nor the claimant's, added above.
		credited := len(d.list)
		if err := addPrimaryDocumentAuthors(event, routing, look, d); err != nil {
			return d, err
		}
		if err := addAuthorRoutes(event, routing, look, d); err != nil {
			return d, err
		}
		for index := credited; index < len(d.list); index++ {
			d.list[index].followsThread = d.followers[d.list[index].id]
		}
	}
	if sessionID := followerSession(event); item.asksUnfollow && sessionID != "" {
		d.addDirectSession(sessionID, "publish unsubscribe request to", sessionID, model.RecipientReasonAuthor, false)
	}
	if err := addControllerReply(event, look, d); err != nil {
		return d, err
	}
	if followerErr == nil {
		followerErr = addFollowerRoutes(event, look, d, carriedApproval)
	}
	addAnswerParties(event, d)
	if event.Type == "ask.answered" && len(d.holders) != 0 {
		d.dedupeControllerAnswer(item)
	}
	if followerErr != nil {
		return d, followerErr
	}
	addPreviousClaimant(event, d)
	addCheckInSessions(event, d)
	return d, addIssueArchitect(item, look, d)
}

// addRoute adds the owner's route: a session route is the session's own subject, and a role route
// its role topic, which the batch forwards to the role's holder (resolveRoleHolders).
func addRoute(d *destinations, route *string) error {
	if route == nil || *route == "" {
		return nil
	}
	parsed, err := model.ParseRoute(*route)
	if err != nil {
		return fmt.Errorf("parse route %q: %w", *route, err)
	}
	switch parsed.Kind {
	case "role":
		d.addRoutineRole(parsed.ID, *route)
	case "session":
		if d.allowsRoutineSession(parsed.ID) {
			d.addDirectSession(parsed.ID, "publish route", *route, model.RecipientReasonRoute, true)
		}
	default:
		return fmt.Errorf("unsupported route %q", *route)
	}
	return nil
}

func (d *destinations) addRole(role, label, id, reason string) {
	dest := destination{subject: subjectnames.RoleTopic(role), label: label, id: id, role: role, reason: reason}
	d.markPostIntentCopy(&dest)
	d.addDestination(dest)
}

// addClaimantRoute delivers a person's answer, comment or untargeted message on an issue - and
// the edit or the delete of a post of either kind - to
// claimant, the session that holds the issue's claim, on its own topic. Otherwise it reaches the
// claimant only when the claimant subscribed to the whole issue, or happens to be the route, a
// follower of the ask, or an author the thread or document names, and the session working the
// issue misses what a person told it there. Only a person's event qualifies (Actor.Kind "user"):
// an agent's events reach nobody new through here, even the ones that notify. A new comment the
// claimant's own mention of it delivers is left to that mention (decidePostIntentCopy); a claimant
// whose mention failed gets this copy instead, and the comment's edit, delete, resolution and
// reopening are never left to it. A person's change of the nodes of the issue's tree and their
// question in it that names nobody to answer it reach the claimant too.
// Only unmarked events use publish-time claims; a marked event keeps the claim its rows were recorded by.
// The claimant's ordinary agent subject shares ordering and deduplication with its other routes.
// Whether the route applies at all - a person's event, on an issue a session claims, that a
// claimant is told about - is takesClaimantRoute, the one predicate addAuthorRoutes reads too.
func addClaimantRoute(event model.Event, claimant string, d *destinations) {
	if !takesClaimantRoute(event, claimant) || !d.allowsRoutineSession(claimant) {
		return
	}
	d.addDirectSession(claimant, "publish claimant route to", claimant, model.RecipientReasonClaimant, true)
}

// addPreviousClaimant tells a session that lost an issue's claim, on its own topic: a takeover
// (another agent claimed an issue this session's claim was on, because the listener no longer
// lists this session as live) and a release somebody else made. Like the follower routes this
// ignores Notify — the losing session must hear it whoever acted, and it would otherwise learn
// only by subscribing to the whole issue.
func addPreviousClaimant(event model.Event, d *destinations) {
	change, _ := claimChangeOf(event)
	if change.Previous == nil {
		return
	}
	lost := change.Previous.Actor
	if lost.Kind != "session" || lost.ID == "" || event.Actor.SameAs(lost) || !d.allowsRoutineSession(lost.ID) {
		return
	}
	d.addSessions([]string{lost.ID}, "publish claim change to", model.RecipientReasonPreviousClaimant)
}

func addCheckInSessions(event model.Event, d *destinations) {
	if event.Type != model.CheckInChanged {
		return
	}
	for _, member := range []string{"session_id", "previous_session_id"} {
		if sessionID := model.StoredPayloadString(event.Payload, member); sessionID != "" && d.allowsRoutineSession(sessionID) {
			d.addDirectSession(sessionID, recipientLabels[model.RecipientReasonCheckInChange], sessionID, model.RecipientReasonCheckInChange, true)
		}
	}
}

// addFollowerRoutes delivers an ask's answer, edit, hand-back, resolution, and every reply on it
// to each session following the ask (the asker, every session that replied, and any session a
// human added), on the session's own topic, in the order they followed it. Unlike the route and
// author routes this ignores Notify: an agent's reply on an ask must still reach the other
// followers, who otherwise learn of it only by subscribing to the whole issue. A quiet ask.edited
// (model.AskEditEventPayload.Quiet: a version move of an approval request that an earlier version
// already moved since it was opened or last handed back, or a settlement's move that keeps the
// request waiting on the human because the new version, which a settlement wrote, holds byte for
// byte the text of the version it names, docs.MoveApprovalAsk) reaches no follower, and neither
// does a quiet ask.resolved (model.AskEventPayload.Quiet: on a closed issue, a document's delete or
// restore rewriting the resolution of an ask the close left closed, which was closed before the
// event and stays closed after it). While a release rolls, a process of the build before this one
// does not know that mark: when it publishes such an ask.resolved from the outbox, it marks the
// envelope `quiet: false` (envelope) and sends the event to the ask's followers, and the stored
// `notify` false still wakes no route, claimant or author. The event's own actor is skipped, and a
// follower whose own mention of a new comment delivers it is left to that mention
// (decidePostIntentCopy); a follower whose mention failed gets this copy instead. Only the reply's
// creation is left to the mention; its edit, delete, resolution and reopening reach every follower.
// A topic the route already reaches is not added twice.
func addFollowerRoutes(event model.Event, look lookup, d *destinations, carriedApproval bool) error {
	var askID string
	switch event.Type {
	case "ask.answered", "ask.edited", "ask.handed_back", "ask.resolved":
		if ask, _ := model.AskOf(event); !events.Quiet(event) {
			askID = ask.ID
		}
	case "comment.created", "comment.resolved", "comment.reopened", "comment.edited", "comment.deleted":
		comment, _ := commentOf(event)
		askID = textOf(comment.AskID)
	}
	if askID == "" {
		return nil
	}
	if d.want != nil {
		d.want.copyPolicy = true
	}
	followers, err := look.followers(askID)
	if err != nil {
		return err
	}
	var author, answered string
	switch {
	case event.Type == "comment.created":
		author = look.askAuthor(askID)
		answered, err = answeredCommentSession(event, look)
		if err != nil {
			return err
		}
	case newAskAnswer(event) && !carriedApproval:
		author = look.askAuthor(askID)
	}
	for _, follower := range followers {
		if event.Actor.SameAs(model.Actor{Kind: "session", ID: follower}) {
			continue
		}
		addressed := follower == author || follower == answered
		if addressed || d.allowsRoutineSession(follower) {
			d.addDirectSession(follower, "publish follower route to", follower, model.RecipientReasonFollower, !addressed)
		}
	}
	for index, recipient := range [2]string{author, answered} {
		if recipient == "" || event.Actor.SameAs(model.Actor{Kind: "session", ID: recipient}) {
			continue
		}
		d.addressedReplies[index] = recipient
		if !slices.Contains(followers, recipient) && (recipient == answered || d.addressedController(recipient)) {
			d.addDirectSession(recipient, "publish addressed ask reply to", recipient, model.RecipientReasonAuthor, false)
		}
	}
	return nil
}

func newAskAnswer(event model.Event) bool {
	answered, err := model.AskAnswered.Payload(event)
	return err == nil && !answered.Restored
}

// addAnswerParties delivers an answer to each agent and each role its text names, as the answer
// route recorded them on its ask.answered event (model.AskAnsweredEventPayload.NamedTargets): a
// session on its own topic, as a follower is (destinations.addSessions), and a role on its role
// topic, which the batch forwards to the role's holder as it forwards a role route (addRole,
// resolveRoleHolders). Like the follower routes this ignores Notify. A party that is also the
// asker, a follower or the route gets one copy: destinations adds a subject once per event. The
// event's published_destinations record each copy, and a copy that is not sent is sent again
// with the outbox's back-off, as every destination is.
func addAnswerParties(event model.Event, d *destinations) {
	if !newAskAnswer(event) {
		return
	}
	for _, target := range namedTargets(event) {
		route, err := model.ParseRoute(target)
		if err != nil {
			continue
		}
		switch route.Kind {
		case "session":
			d.addDirectSession(route.ID, "publish answer party route to", route.ID, model.RecipientReasonAnswerParty, false)
		case "role":
			d.noteCopyRole(route.ID)
			d.addRole(route.ID, "publish answer party route to", target, model.RecipientReasonAnswerParty)
		}
	}
}

// addPrimaryDocumentAuthors delivers a person's comment, its edit or its delete, on an issue
// with no route and no session claimant (takesPrimaryAuthors) to every session the issue's
// primary document credits, each on its own topic: a session that writes an issue's spec
// without a claim still hears the comments on it. A person's question to the issue's agents
// reaches them alike, and a change of the issue's requirements and checks whatever the issue's
// routing (recipients.TellsSpecCredits). Which thread the comment is in matters for one
// thing alone: a comment in an ask's thread, or a reply, reaches those sessions too, but not a
// session that left the comment's thread (threadLeave), unless a mention of the comment decides
// that session's copy, since leaving a thread stops what its replies owe the writers of the
// issue's spec as much as what they owe its members. The batch reads them for all such events in
// one query (loadLookups, loadPrimaryDocumentAuthors); when that query failed, its error ends the
// event's destinations here. The actor is skipped (recipientFilter), and a session whose own
// mention of the comment delivers it is left to that mention (decidePostIntentCopy).
func addPrimaryDocumentAuthors(event model.Event, routing routing, look lookup, d *destinations) error {
	if !takesPrimaryAuthors(event, routing) {
		return nil
	}
	authors, err := look.primaryDocumentAuthors(*event.IssueKey)
	if err != nil {
		return err
	}
	leave, err := readThreadLeave(event, look, d, func() (mentionOutcomes, error) {
		return mentionOutcomesOf(event, look)
	})
	if err != nil {
		return err
	}
	filter := newRecipientFilter(event)
	var targets []string
	for _, sessionID := range authors {
		if leave.keeps(sessionID) && filter.keep(sessionID) && d.allowsRoutineSession(sessionID) {
			targets = append(targets, sessionID)
		}
	}
	d.addSessions(targets, "publish primary document author route to", model.RecipientReasonCredit)
	return nil
}

// mentionOutcomesOf reads the sessions the comment of an edit names and an attempt of a mention of it
// did not reach, or can still reach (lookup.mentionOutcomes). An edit whose payload names no mention
// can exempt nobody that way, so it asks nothing. Neither does a new comment, whose own intents say
// which sessions its mentions are for (destinations.mentionDecidesCopy), and no other event names a
// mention. A read that failed ends the event's destinations, as every other lookup does.
//
// It is asked once per route that asks it and never per session: the pass that only records the
// ids an event asks for answers no row at all (wanted), so an ask made per session would register
// no id and the resolved pass would find nothing read for it.
func mentionOutcomesOf(event model.Event, look lookup) (mentionOutcomes, error) {
	comment, _ := commentOf(event)
	if event.Type != "comment.edited" || len(comment.Mentions) == 0 {
		return mentionOutcomes{}, nil
	}
	return look.mentionOutcomes(comment.ID)
}

// eventThread names the comment thread a comment event belongs to, for the read of who left it
// (readThreadLeave): a reply's reply_to, which the read climbs to the thread's root; and the
// event's own comment where that comment is no reply - an edit, a delete, a resolution or a
// reopening of the comment that heads a thread. A comment in an ask's thread names none, since an
// ask's thread is its followers' (addFollowerRoutes), and so does a new comment that heads a
// thread, which nobody can have left yet.
func eventThread(event model.Event) string {
	comment, _ := commentOf(event)
	return recipients.EventThread(event.Type, recipients.Payload{
		ID: comment.ID, AskID: textOf(comment.AskID), ReplyTo: textOf(comment.ReplyTo),
	})
}

type threadLeave struct {
	left     map[string]bool
	mentions mentionOutcomes
	// dests is the destination build the leave was read for, whose mention rule says whether a
	// mention of the comment decides a session's copy (destinations.keepsForMention). It is
	// nil only on the zero value, an event of no thread, which leaves nobody out.
	dests *destinations
}

func (leave threadLeave) keeps(sessionID string) bool {
	if !leave.left[sessionID] {
		return true
	}
	return leave.dests.keepsForMention(leave.mentions, sessionID)
}

// readThreadLeave reads who left the thread of event (eventThread) through the batch's read of
// the leaves of its threads (loadThreadLeaves), which reads no document credit, so a credit no
// read can take fails no route that does not read it, and the outcomes of the mentions that keep
// such a session, through outcomes, which the caller shares with any other rule of its route that
// reads them, so they are read once per route. Each read is asked whatever the
// answer, as the wanted pass requires; an event of no thread asks nothing.
func readThreadLeave(event model.Event, look lookup, d *destinations, outcomes func() (mentionOutcomes, error)) (threadLeave, error) {
	thread := eventThread(event)
	if thread == "" {
		return threadLeave{}, nil
	}
	sessions, err := look.threadLeaves(thread)
	if err != nil {
		return threadLeave{}, err
	}
	mentions, err := outcomes()
	if err != nil {
		return threadLeave{}, err
	}
	leave := threadLeave{left: make(map[string]bool, len(sessions)), mentions: mentions, dests: d}
	for _, sessionID := range sessions {
		leave.left[sessionID] = true
	}
	return leave, nil
}

// addAuthorRoutes delivers a human comment-thread action, or a person's settled edit of a
// document, directly to the involved sessions' own topics, regardless of the issue's route (which
// may point at an entirely different reviewer) and regardless of whether the event's owner is an
// issue or a project document (which has no route at all). Without this, the sessions in a thread
// never learn of the human's reply, resolution, reopening, edit or delete, and the agent that
// wrote a document never learns of a new comment on it or of a person's edit to it.
//
// A reply (reply_to set), its edit and its delete reach every session that wrote a comment in
// the thread, its root and each reply, or follows it, and has not left it, and, where the claim
// below does not leave them out, every
// session the thread's document credits, which the batch reads for all its replies in one query
// (loadLookups, loadCommentRecipients); when that query failed, its error ends the event's
// destinations here. A new comment on a document (no reply_to and no ask_id), its edit and its
// delete reach every session that document credits under that same claim
// (loadDocumentSessionAuthors, whose failed query ends the event's destinations here too); a new
// comment on an issue's conversation names no document and reaches no author. A message reply
// (in_reply_to set), its edit and its delete reach the session that wrote the message it
// answers. A resolution or a reopening reaches the thread root's author only, and not one that
// left the thread (loadRootCommentAuthors), so the reopening a reply makes tells no new session
// twice.
// artifact.human_edited, which the notice sweep appends once a person's quiet window on a document
// ends (docs.sendEditNotice), reaches every session the document its payload's artifact_id names
// credits, read the same way. A person's node.changed reaches the session that wrote each node it
// names (changedNodeAuthors), which its payload carries. Ask threads are not walked here: their asker and repliers are the
// ask's followers (addFollowerRoutes). The event's own actor is skipped (recipientFilter), and a
// session whose own mention of the comment delivers it is left to that mention
// (decidePostIntentCopy); an author whose earlier mention failed or is still being sent is added for
// that mention's attempts to decide (decideUndecidedCopy).
//
// A session the read names as a credit of a document alone is left out where a person's comment,
// its edit or its delete is on an issue a session claims: the credits of a document are
// not a second reason to deliver what the claimant already hears on its own topic. The conditions
// are exactly those under which that claimant was added: both read the one predicate
// (takesClaimantRoute, where the rule is stated) - the event names an issue, its actor is a
// person, routing holds a session claimant, and the event's type is one a claimant is told about
// - so no comment loses every destination. Those credits are the rows of the thread read the
// thread itself does not name (threadRecipient.fromThread) and the whole of a document's credits
// under a comment at the head of a thread anchored on it. The read is made all the same, so a
// credit read that failed still ends the event's destinations and backs it off.
//
// A session that left the thread (recipients.Leaves, threadLeave) is left out of a reply,
// its edit and its delete, of the edit and the delete of the thread's first comment, and of the
// thread's resolution and reopening, whatever it wrote there or the thread's document credits it
// for, except where a mention of the comment decides its copy, the same exemption the claim's
// left-out credits take: a mention is a delivery of its own, which leaving a thread does not stop.
//
// Kept whatever the claim: a comment on a project document, which names no issue; a comment on an
// issue a person claims, which leaves routing.claimant empty; a comment on an unclaimed issue,
// routed or not; a session that wrote in the thread and did not leave it, which keeps the
// person's later replies; a session a mention of the comment decides the copy for - for an edit,
// one whose mention of the comment failed or is still being sent (mentionOutcomesOf), and for a
// comment event with delivery intents, one an intent names (destinations.mentionDecidesCopy); and artifact.human_edited, a
// person's edit of the document itself.
func addAuthorRoutes(event model.Event, routing routing, look lookup, d *destinations) error {
	filter := newRecipientFilter(event)
	// claimed is whether the claimant of this event's issue was added above (addClaimantRoute),
	// which is where the credits of a document are left out, and mentions the sessions this
	// comment names and no mention of it reached so far. Both are askTheClaim's to decide, and only the
	// two arms that read credits ask it: no other event type leaves a session out.
	var claimed bool
	var mentions mentionOutcomes
	type authorTarget struct{ sessionID, reason string }
	var targets []authorTarget
	consider := func(sessionID, reason string) {
		if filter.keep(sessionID) && d.allowsRoutineSession(sessionID) {
			targets = append(targets, authorTarget{sessionID: sessionID, reason: reason})
		}
	}
	considerLoaded := func(author model.Actor, found bool, err error) error {
		if err != nil {
			return err
		}
		if found && author.Kind == "session" {
			consider(author.ID, model.RecipientReasonAuthor)
		}
		return nil
	}
	// readMentions reads, once for the event whichever rule asks first, the one thing that
	// keeps a session a rule would otherwise leave out and that is not in the destination build
	// already (mentionOutcomesOf): the claim's left-out credits ask it (askTheClaim), and so does
	// a session that left the thread (readThreadLeave), which share the one read.
	var mentionsRead bool
	readMentions := func() (mentionOutcomes, error) {
		if !mentionsRead {
			outcomes, err := mentionOutcomesOf(event, look)
			if err != nil {
				return mentionOutcomes{}, err
			}
			mentions, mentionsRead = outcomes, true
		}
		return mentions, nil
	}
	// askTheClaim decides, once for the arm that asks it, whether this event leaves the credits
	// of a document out, and, where it does, reads the sessions that exempts
	// (readMentions).
	askTheClaim := func() error {
		claimed = takesClaimantRoute(event, routing.claimant)
		if !claimed {
			return nil
		}
		_, err := readMentions()
		return err
	}
	// considerCredit adds a session a document credits, unless the claim leaves it out and no
	// mention of the comment decides its copy (destinations.keepsForMention).
	considerCredit := func(sessionID string) {
		if claimed && !d.keepsForMention(mentions, sessionID) {
			return
		}
		consider(sessionID, model.RecipientReasonCredit)
	}
	// addEach hands every session of a read's answer to add: a document's credits under a comment
	// go to considerCredit, which the claim can leave out, and the same read's answer for a
	// person's edit of the document itself goes to consider, which it cannot.
	addEach := func(sessionIDs []string, add func(string)) {
		for _, sessionID := range sessionIDs {
			add(sessionID)
		}
	}

	switch event.Type {
	case "comment.created", "comment.edited", "comment.deleted":
		comment, _ := commentOf(event)
		switch replyTo := textOf(comment.ReplyTo); {
		case textOf(comment.AskID) != "":
			// An ask's thread reaches the ask's followers (addFollowerRoutes).
		case replyTo != "":
			recipients, err := look.commentRecipients(replyTo)
			if err != nil {
				return err
			}
			if err := askTheClaim(); err != nil {
				return err
			}
			leave, err := readThreadLeave(event, look, d, readMentions)
			if err != nil {
				return err
			}
			// A session that left the thread is reached by a mention of it alone: it is kept
			// only where a mention of this comment decides its copy, which the mention rule then
			// leaves to the mention or sends behind it (threadLeave). A member of the
			// comment's thread keeps the copy whatever the issue's claim is; a session the
			// thread's document credits alone is considerCredit's (loadCommentRecipients,
			// threadRecipient).
			for _, recipient := range recipients {
				switch {
				case !leave.keeps(recipient.sessionID):
				case recipient.fromThread:
					// A session that left the thread is kept here only for a mention of it that
					// failed or is still out, so its copy does not say it follows.
					if !leave.left[recipient.sessionID] {
						if d.followers == nil {
							d.followers = map[string]bool{}
						}
						d.followers[recipient.sessionID] = true
					}
					consider(recipient.sessionID, model.RecipientReasonAuthor)
				default:
					considerCredit(recipient.sessionID)
				}
			}
		default:
			if document := commentedDocument(event); document != "" {
				credited, err := look.documentAuthors(document)
				if err != nil {
					return err
				}
				if err := askTheClaim(); err != nil {
					return err
				}
				// An edit or a delete of a comment that heads a thread is that thread's, so a
				// credit of its document that left the thread is left out of it as of a reply
				// (readThreadLeave); a new comment heads a thread nobody has left.
				leave, err := readThreadLeave(event, look, d, readMentions)
				if err != nil {
					return err
				}
				addEach(credited, func(sessionID string) {
					if leave.keeps(sessionID) {
						considerCredit(sessionID)
					}
				})
			}
		}
	case "comment.resolved", "comment.reopened":
		// New threads persist a reply's reply_to as the thread root. Walking from the comment
		// still finds the root for legacy nested rows. A root author that left the thread hears
		// neither (threadLeave).
		if comment, _ := commentOf(event); comment.ID != "" {
			leave, err := readThreadLeave(event, look, d, readMentions)
			if err != nil {
				return err
			}
			root, err := look.rootComment(comment.ID)
			if err != nil {
				return err
			}
			if root.author != nil {
				author, _, err := decodeAuthor(root.author, "comment", comment.ID)
				if err != nil {
					return err
				}
				if author.Kind == "session" && leave.keeps(author.ID) {
					consider(author.ID, model.RecipientReasonAuthor)
				}
			}
		}
	case "message.created", "message.answered", "message.edited", "message.deleted":
		message, _ := messageOf(event)
		if inReplyTo := textOf(message.InReplyTo); inReplyTo != "" {
			if err := considerLoaded(look.messageAuthor(inReplyTo)); err != nil {
				return err
			}
		}
	case "subscription.removed", "ask.follower_added", "ask.follower_removed",
		"thread.follower_added", "thread.follower_removed":
		// The target is the unsubscribed, added, or removed session itself, carried directly
		// in the payload — there is no thread or ask to walk to find it.
		if sessionID := followerSession(event); sessionID != "" {
			consider(sessionID, model.RecipientReasonAuthor)
		}
	case model.NodeChangedEventType:
		if !event.Notify {
			break
		}
		for _, author := range changedNodeAuthors(event) {
			consider(author, model.RecipientReasonAuthor)
		}
	case "artifact.human_edited":
		if edit, err := model.ArtifactHumanEdited.Payload(event); err == nil && edit.ArtifactID != "" {
			authors, err := look.documentAuthors(edit.ArtifactID)
			if err != nil {
				return err
			}
			addEach(authors, func(sessionID string) { consider(sessionID, model.RecipientReasonCredit) })
		}
	default:
		return nil
	}

	for _, chosen := range targets {
		d.addDirectSession(chosen.sessionID, "publish author route to", chosen.sessionID, chosen.reason, true)
	}
	return nil
}

// commentedDocument names the artifact a top-level comment is on: its anchor's for a comment on a
// passage (of an issue's document or a project artifact), otherwise the event's own artifact for a
// comment on a whole project artifact. The author lookup decides whether that artifact is a document.
func commentedDocument(event model.Event) string {
	document := ""
	if comment, ok := commentOf(event); ok && comment.Anchor != nil {
		document = comment.Anchor.ArtifactID
	}
	if document == "" && event.ArtifactID != nil {
		document = *event.ArtifactID
	}
	return document
}

func asPublished(event model.Event) (published model.Event, asksUnfollow bool) {
	if event.Type != "subscription.remove_requested" {
		return event, false
	}
	if request, err := model.SubscriptionRemoveRequested.Payload(event); err == nil && request.Pending {
		return event, false
	}
	event.Type = "subscription.removed"
	return event, true
}

func ownerSubjects(event model.Event, item contracts.Envelope) []string {
	if event.Type == model.ControllerFeedEventType || event.Type == model.CheckInChanged {
		return nil
	}
	if event.Type == model.RoleUndeliveredEventType && undeliveredEventType(event) == model.ControllerFeedEventType {
		return nil
	}
	return []string{item.Topic}
}

func undeliveredEventType(event model.Event) string {
	switch undelivered := model.DecodedEventPayload(event).(type) {
	case model.RoleUndeliveredEventPayload:
		return undelivered.EventType
	case model.UndecodedEventPayload:
		return model.StoredPayloadString(undelivered, "event_type")
	default:
		return ""
	}
}

// unpublishedFields are the members of a stored event that no copy holds. A strategic priority belongs to no project, so a copy, which
// names its receivers by the event's project, could show one to a limited member. Who wants an issue's priorities reads the issue.
var unpublishedFields = slices.Concat(contracts.StoredOnlyFields(), contracts.StrategicPriorityFields(), []string{"thread_logins"})

func withoutUnpublished(fields map[string]json.RawMessage) (kept map[string]json.RawMessage, changed bool) {
	for _, name := range unpublishedFields {
		if _, held := fields[name]; !held {
			continue
		}
		if !changed {
			kept, changed = maps.Clone(fields), true
		}
		delete(kept, name)
	}
	return kept, changed
}

func topicPayload(payload any) (any, error) {
	raw, encoded := payload.(json.RawMessage)
	if stored, ok := payload.(interface{ StoredJSON() json.RawMessage }); ok {
		raw, encoded = stored.StoredJSON(), true
	}
	if !encoded {
		var err error
		raw, err = json.Marshal(payload)
		if err != nil {
			return nil, err
		}
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return payload, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if kept, changed := withoutUnpublished(fields); changed {
		return kept, nil
	}
	return payload, nil
}

func envelope(event model.Event, slug string, record *recordIssue) (contracts.Envelope, error) {
	carried := event
	if record != nil {
		carried.IssueKey, carried.Project = &record.key, record.project
	}
	summary := payloadSummary(carried, slug)
	var err error
	carried.Payload, err = topicPayload(event.Payload)
	if err != nil {
		return contracts.Envelope{}, fmt.Errorf("encode the topic event payload: %w", err)
	}
	payload, err := json.Marshal(struct {
		model.Event
		Quiet bool `json:"quiet"`
	}{Event: carried, Quiet: events.Quiet(event)})
	if err != nil {
		return contracts.Envelope{}, fmt.Errorf("encode event: %w", err)
	}
	item, err := envelopeMetadata(event, slug, record)
	if err != nil {
		return contracts.Envelope{}, err
	}
	item.PayloadSummary, item.Payload = summary, string(payload)
	return item, nil
}

// deliveryRankCutoverSummary names the one rule in the human-readable summary of each envelope
// the outbox publishes for a delivery-rank cutover event (payloadSummary).
const deliveryRankCutoverSummary = "delivery rank: one board order across projects"

func payloadSummary(event model.Event, slug string) string {
	if event.Type == model.ControllerFeedEventType {
		feed, err := model.ControllerFeed.Payload(event)
		if err != nil {
			return contracts.DispatchPayloadSummary(event.Project, event.Type, "")
		}
		first, _, _ := strings.Cut(feed.Text, "\n")
		if first == "" {
			return contracts.DispatchPayloadSummary(event.Project, event.Type+":", "")
		}
		return contracts.DispatchPayloadSummary(event.Project, event.Type, first)
	}
	detail := ""
	_, undecoded := event.Payload.(model.UndecodedEventPayload)
	switch {
	case event.Type == "project.updated" && event.Actor.SameAs(model.DeliveryRankCutoverActor):
		// The delivery-rank cutover's event carries the project row as every project.updated does,
		// so its summary names the rule that changed.
		detail = deliveryRankCutoverSummary
	case undecoded:
	case event.Type == "ask.answered":
		// The answer, not the question: it is the first thing the asker should read.
		if ask, _ := model.AskOf(event); ask.Answer != nil {
			detail = text.HeadRunes(ask.Answer.Line(), 120)
		}
	case event.Type == "subscription.removed", event.Type == "ask.follower_added", event.Type == "ask.follower_removed",
		event.Type == "thread.follower_added", event.Type == "thread.follower_removed":
		detail = followerSession(event)
	case event.Type == model.CheckInChanged:
		if change, err := model.CheckInChangedEvent.Payload(event); err == nil {
			detail = change.Change
		}
	case event.Type == "issue.claimed", event.Type == "issue.released":
		// "claimed", "takeover", "forced", "released", or "closed": why the holder changed.
		change, _ := claimChangeOf(event)
		detail = change.Reason
	case event.Type == "handoff.recorded":
		// The phase and version, never a body: the event carries none.
		if handoff, err := model.HandoffRecorded.Payload(event); err == nil {
			detail = fmt.Sprintf("%s version %d", handoff.Phase, handoff.Version)
		}
	case event.Type == "step.recorded":
		if step, err := model.StepRecorded.Payload(event); err == nil {
			detail = stepSummary(step)
		}
	case event.Type == "plan.recorded":
		// The run the plan is of and its source, with the owner's version where it has one.
		if plan, err := model.PlanRecorded.Payload(event); err == nil {
			detail = fmt.Sprintf("generation %d %s", plan.Generation, plan.Source)
			if plan.Version != nil {
				detail += fmt.Sprintf(" version %d", *plan.Version)
			}
		}
	case strings.HasPrefix(event.Type, "ask."):
		ask, _ := model.AskOf(event)
		detail = text.HeadRunes(ask.Question, 120)
	case event.Type == "message.created", event.Type == "message.answered",
		event.Type == "message.edited", event.Type == "message.deleted":
		message, _ := messageOf(event)
		detail = message.Body
	case strings.HasPrefix(event.Type, "comment."), strings.HasPrefix(event.Type, "suggestion."):
		comment, _ := commentOf(event)
		detail = comment.Body
	}
	return contracts.DispatchPayloadSummary(envelopeSummaryOwner(event, slug), event.Type, detail)
}

// stepSummary is what a step.recorded's summary says of the run: its role and place, or its kind
// for a retro or a merge, which no plan places, and what this write moved of it: its start, or its
// result with the step a failed or stopped run returned its task to. The names changed carries are
// workflowstore's attributes, which this package may not import;
// TestAStepSummaryReadsChangedAsTheStoreNamesIt holds them to it.
func stepSummary(step model.StepRecordedEventPayload) string {
	run := fmt.Sprintf("%s step %d", step.Role, step.Step)
	if step.Kind != "step" {
		run = step.Kind
	}
	switch {
	case slices.Contains(step.Changed, "result"):
		run += " " + step.Result
		if step.ReturnedTo != nil {
			run += fmt.Sprintf(", back to step %d", *step.ReturnedTo)
		}
	case slices.Contains(step.Changed, "started_at"):
		run += " started"
	}
	return run
}

func carriesMentionIntents(event model.Event) bool {
	comment, _ := commentOf(event)
	return (event.Type == "comment.created" || event.Type == "comment.edited") && len(comment.Mentions) > 0
}

func lostAnswersOf(intents []eventIntent) []string {
	var lost []string
	for _, one := range intents {
		if one.answerLost {
			lost = append(lost, one.intent.ID)
		}
	}
	return lost
}

func mayCarryIntents(event model.Event) bool {
	_, undecoded := event.Payload.(model.UndecodedEventPayload)
	return undecoded || carriesMentionIntents(event)
}

func intentCommentOf(intents []eventIntent) string {
	for _, one := range intents {
		if one.intent.PostKind == model.IntentPostComment {
			return one.intent.PostID
		}
	}
	return ""
}

func intentTargetsOf(intents []eventIntent) []string {
	var targets []string
	for _, one := range intents {
		if !slices.Contains(targets, one.intent.Target) {
			targets = append(targets, one.intent.Target)
		}
	}
	return targets
}

func commentOf(event model.Event) (model.CommentEventPayload, bool) {
	comment, ok := model.DecodedEventPayload(event).(model.CommentEventPayload)
	return comment, ok
}

func messageOf(event model.Event) (model.MessageEventPayload, bool) {
	message, ok := model.DecodedEventPayload(event).(model.MessageEventPayload)
	return message, ok
}

func issueOf(event model.Event) (model.IssueEventPayload, bool) {
	issue, ok := model.DecodedEventPayload(event).(model.IssueEventPayload)
	return issue, ok
}

func claimChangeOf(event model.Event) (model.IssueClaimEventPayload, bool) {
	change, ok := model.DecodedEventPayload(event).(model.IssueClaimEventPayload)
	return change, ok
}

func followerSession(event model.Event) string {
	switch payload := model.DecodedEventPayload(event).(type) {
	case model.AskFollowerEventPayload:
		return payload.SessionID
	case model.SubscriptionRemovedEventPayload:
		return payload.SessionID
	case model.ThreadFollowerEventPayload:
		return payload.SessionID
	default:
		return ""
	}
}

// changedNodeAuthors is the session that wrote each requirement and check a node.changed names,
// each once. The author of a question or a post the write moved hears nothing of the move
// (model.ChangedNode.MovesPost).
func changedNodeAuthors(event model.Event) []string {
	changed, err := model.NodeChanged.Payload(event)
	if err != nil {
		return nil
	}
	var sessions []string
	for _, node := range changed.Nodes {
		if node.MovesPost() {
			continue
		}
		if session := node.Author.ActingSession(); session != "" && !slices.Contains(sessions, session) {
			sessions = append(sessions, session)
		}
	}
	return sessions
}

func namedTargets(event model.Event) []string {
	if event.Type != model.AskAnswered.Type() {
		return nil
	}
	answered, err := model.AskAnswered.Payload(event)
	if err != nil {
		return nil
	}
	return answered.NamedTargets
}

func textOf(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
