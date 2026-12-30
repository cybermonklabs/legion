//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7486
//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7180
package outbox

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/rolefence"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	batchSize = 100
	// dispatchTopicPrefix is the prefix of every owner's topic family: an issue's, a document's
	// and a project's events are published under it. It is Dispatch's lane, which only Dispatch's
	// own NATS user may publish on directly. A session on a host user it shares with the host's
	// listener can still have a message stored there by a stream update, until the host's
	// sessions connect through the auth service (dispatch://INFRA-840; bus.DispatchTopicPrefix).
	dispatchTopicPrefix = bus.DispatchTopicPrefix
	// mentionPendingDelay is how long an event waits when a copy of it was held back for a
	// mention still being sent to that session (sendState waiting): long enough for the relay that
	// holds the send to settle it, short enough that the copy follows a failed send promptly.
	mentionPendingDelay = 2 * time.Second
	// recordTimeout bounds the write of a batch's or a pass's outcome (recordBatch,
	// recordExpiredCopies), which a stopping process still makes after its context has ended: one
	// statement, and before a batch's the read of the roles its mention receipts' sessions claimed
	// (sessionsInARole), each of which a healthy database answers in milliseconds, so a write that
	// takes longer is left undone, and the batch, or the row, is read again. It bounds the one read
	// a turn starts with too (readPriorSends): a holder that waits longer sends nothing meanwhile,
	// so it gives the turn up.
	recordTimeout = 5 * time.Second
	// claimTimeout bounds the expiry pass's claim (claimExpiredCopies), which runs outside the
	// pass's own context so that one ending mid-statement cannot leave its rows claimed for the
	// claim it took. It is one statement too, so it is given the bound its pass's write is given.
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
	Store           *store.Store
	UnsentReads     *store.Pool
	Publisher       Publisher
	SessionCopyForm subjectnames.SessionCopyForm
	// Broker wakes the outbox for every event this process commits.
	Broker *events.Broker
	// Listen dials the outbox's LISTEN connection (pglisten.Listener.Dial). cmd/dispatch uses
	// store.Pool.Dedicated with store.OutboxListenerApplicationName.
	Listen             func(ctx context.Context) (*pgx.Conn, error)
	RunRankOrders      func(context.Context, <-chan struct{})
	TaskPlanDependents func(ctx context.Context, q store.Queryer, source string) ([]string, error)
	// StoodBy runs each time a standby tries to take the publisher hold and finds it
	// held by another process. Nil calls nothing.
	StoodBy func()
	// RoleClaims and Sessions are where a role route's holder is resolved (roles.ResolveHolder,
	// resolveRoleHolders): role claims read from the role bucket and holders read from the
	// session bucket, neither of which the resolution writes to. cmd/dispatch passes one
	// roles.Buckets for both, reading on the connection the outbox publishes through (Publisher),
	// so the publisher hold's test of that connection covers these reads too. RoleHolders, where it is
	// set, is asked in their place: cmd/dispatch sets it wherever Envoy's role service says who holds a role.
	RoleClaims  roles.ClaimStore
	Sessions    roles.SessionLookup
	RoleHolders dispatchenvoy.RoleHolders
	// WatchControllerClaims calls wake with a project whose controller role a session claims,
	// until ctx ends or the watch does, so that project's pending controller feeds are sent at
	// the claim rather than at their next timed retry (startControllerWakes). It only wakes the
	// outbox and decides no send, so cmd/dispatch runs it on the shared client
	// (roles.WatchControllerClaims). A watch that ends while its turn as the holder goes on, as one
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
	KeptLanes KeptLaneReader
	// RoleSender sends each event's copy for a role through Envoy's role service, a copy that is kept
	// again among them. Nil leaves them to the forwards and keeps of this package. No copy goes from
	// one way to the other. It is the API server's own (core.Deps.RoleSender).
	RoleSender rolesend.Sender
	// QueueUndelivered queues, in tx, the comment about an event's copy or a kept delivery that this
	// outbox ends undelivered in tx, and answers what commits both, or nil where no comment tells of
	// that end. cmd/dispatch passes the API server's own (api.Background.QueueUndelivered). It is set
	// wherever KeptLanes or RoleSender is.
	QueueUndelivered func(ctx context.Context, tx pgx.Tx, end rolesend.End) (model.CommitComment, error)
	// PostIssueMessage posts message, written by actor, a system actor, on the issue
	// message.IssueKey names, under the id message.ID, and answers the id of the message it
	// stored: the message about the events that the build before QueueUndelivered noted as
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
	EventsPublished *metrics.Counter
	// Metrics is the registry New registers the oldest-unsent gauge on. Nil registers none.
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
	take    uuid.UUID
	// clock is the role-forward clock: it judges a resolution's fence and the
	// stream's acknowledgement (roleForward.forward), and sets the timestamp
	// on a kept copy (roleForward.keep). Nil uses time.Now. A test can move it
	// past the forward's fence or acknowledgement window while the forward waits.
	clock func() time.Time
	// holdRead, when set, runs inside a holder transaction right after its first, unlocked read of
	// the publisher hold found the hold this process's (inHolderTransaction), before the
	// transaction writes anything. A test takes the hold over there, so the transaction's final
	// lock (lockPublisherHold) must see the takeover and roll back; it is unexported, and nil in
	// cmd/dispatch.
	holdRead func()
	// holdLocked, when set, runs inside a holder transaction right after its final lock of the
	// publisher hold's row found the hold this process's (lockPublisherHold, inHolderTransaction),
	// and holds the transaction there, before its commit, until it returns. A test opens a
	// takeover of the hold while a transaction holds that lock, which no test could time
	// otherwise; it is unexported, and nil in cmd/dispatch.
	holdLocked func()
	// holdDeadline is the publisher hold's deadline, for a send that waits before it leaves
	// (rolesend.Request.Deadline, model.Fence.Deadline). Whoever runs a batch, a lane or the expiry
	// pass under a hold sets it in its own copy of Deps.
	holdDeadline func() time.Time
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
	// afterIntentSend and afterIntentSettle mirror Outbox's kill seams into the batch's Deps copy.
	afterIntentSend   func(model.DeliveryIntent)
	afterIntentSettle func(model.DeliveryIntent)
	// wakeIntents wakes the holder's intent pass (Outbox.signalIntents): a batch calls it once
	// it has recorded, whatever it recorded (publishBatch, whose doc holds what such a record
	// frees for the pass). A batch run with none - one by itself, as this package's tests run
	// it - wakes nothing.
	wakeIntents func()
}

// intentStore is the store the intent pass and the claim renewal run on: IntentStore, or Store
// where no caller set one (Deps.IntentStore).
func (d Deps) intentStore() *store.Store {
	if d.IntentStore != nil {
		return d.IntentStore
	}
	return d.Store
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
// destinations with the batch's followers, authors, recipients and failed mentions read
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
// already reached or refused, until its retry. What an owner came to is written in one statement,
// and what the owners left at the batch's end came to in one more (recordBatch).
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
// The batch runs under hold, the publisher hold: its window is the hold's (Publisher.WindowUntil
// with the hold's deadline), which checks the deadline before each send and writes nothing past
// it, answering bus.ErrWindowDeadline. The deadline governs the sends: once one met it the batch
// sends nothing more and is left unrecorded, since what its remaining sends came to is no longer
// its to say, so a process that froze past its deadline neither sends nor writes when it
// resumes. A batch whose sends all went out under the hold records what they came to however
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
// An owner is settled, recorded and released as soon as the last chain of its own has finished
// (sendChains), so its next events and the owners this batch left behind are read while the rest
// of the batch is still sending: a chain waiting for a role forward's acknowledgement then holds
// back its own owner's later events alone. An owner with a send that failed for the connection, one
// with a send the hold's deadline fenced, one with a send the batch's stop left unmade or lost (a
// refused send whose stand-in it left unmade among them), one with an intent's send launched ahead
// whose relay has not answered yet (sendChains reads it before it returns), and every owner of a
// batch whose context has ended wait for the batch's end instead, where the connection check below
// decides what their sends came to: each of those is an owner an early settle would release or
// leave unrecorded, so it is settled once, there. Whichever way an owner settles, every lane the
// read took is given back before the batch returns.
//
// What an owner's own settle came to is the batch's too: its published events are counted, and
// an event it released reports the batch blocked, so the scan stops after it (Outbox.scan,
// batchResult.blocked). A release settled early is no different from one the final settle
// writes - the event moved nowhere and is due again at once - so the owner it released keeps
// its lane to the batch's end, where the lanes of the final settle's owners go back as well,
// rather than giving it back with the wake an owner settled early gives (lanes.releaseEarly).
// A batch that kept such a release to itself, or woke the scan on it, would have that scan read
// the released events again at once, and again, for as long as the release repeats.
func publishBatch(ctx context.Context, deps Deps, hold fence, holder uuid.UUID, pending []pendingEvent, stopped bool) (batchResult, error) {
	result := batchResult{}
	events := make([]*batchEvent, len(pending))
	for index := range pending {
		// What the event sends nothing to again: each subject it reached, and each NATS refused
		// for good, so a retry of an event that also has a failed destination sends neither.
		delivered := recordedSetOf(pending[index].destinations)
		for subject := range pending[index].refused {
			delivered.add(subject)
		}
		events[index] = &batchEvent{pendingEvent: pending[index], delivered: delivered, copyForm: deps.SessionCopyForm}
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
	if err := resolveDestinations(ctx, deps, events); err != nil {
		return batchResult{}, err
	}
	resolveRoleHolders(ctx, deps, events)
	chains := planChains(events)

	changed := deps.Publisher.ConnectionChanged()
	window := deps.Publisher.WindowUntil(hold.Deadline)
	result.started = time.Now()
	settled := map[string]struct{}{}
	var recordErr error
	lostHold := false
	// releasedEarly is a release an owner's own settle wrote (settleOwner), which blocks the
	// batch as one the batch's final settle wrote does. A batch a send of which met the hold's
	// deadline (result.fenced before the final settle) returns before the blocked flag is set;
	// the scan stops on a fenced batch as it stops on a blocked one (Outbox.scan) and serve then
	// gives the hold up (Outbox.serve), so the events an early settle released are not read
	// again at once either way. A batch that finds the hold another's only at its record
	// (lostHold) reaches the flag, and is blocked as well as fenced.
	releasedEarly := false
	// settleAndRecord settles each due event of owned (settleEvent), defers the due events their
	// owners' windows left unread (deferPastWindow) and writes what they all came to in one
	// statement. Every event the batch settles goes through here once, so each is logged once:
	// an owner settled as its own chains finish, and at the batch's end every event no owner's
	// settle recorded. Nothing is written once a send met the publisher hold's deadline: the
	// batch is then left unrecorded, as the fenced batch it is reported. The deadline passing
	// while the batch waited for the answers to the sends it made under the hold stops nothing
	// here, the hold covering the window it opened; whether those answers may still be
	// scheduled is the record's own check, on the database's clock (recordBatch).
	settleAndRecord := func(owned []*batchEvent, releaseUnacknowledged bool) (settlement, error) {
		deps.prior.note(owned)
		// Written even when ctx has ended: a process stopping mid-batch records what NATS already
		// accepted and releases the rest.
		record, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		defer cancel()
		var outcomes []outcome
		var settled []*batchEvent
		var done settlement
		for _, event := range owned {
			if !event.due {
				outcomes = append(outcomes, outcome{
					id: event.event.ID, state: owedAgain, owed: owedKeys(event, nil, nil), owedKnown: true, owedSeq: event.ownerSeq,
				})
				continue
			}
			if !result.fenced {
				endUntakenSends(record, deps, holder, event)
			}
			event.outcome = deps.settleEvent(event, releaseUnacknowledged)
			event.outcome.owed, event.outcome.owedKnown, event.outcome.owedSeq = owedKeys(event, event.outcome.reached, event.outcome.refused), true, event.ownerSeq
			event.outcome.recipients = deps.recipientsOf(event)
			event.outcome.unrecorded = unrecordedRoles(event)
			event.outcome.unmarked = !event.marked
			event.outcome.earlierTrace = event.earlierTrace
			outcomes = append(outcomes, event.outcome)
			settled = append(settled, event)
			done.released = done.released || event.outcome.state == released
		}
		if !stopped {
			outcomes = append(outcomes, deferPastWindow(owned)...)
		}
		if done.released && !result.fenced && ctx.Err() == nil {
			slog.Error("dispatch outbox: NATS is unreachable, so the batch's released events wait for the next scan")
		}
		if result.fenced {
			slog.Error("dispatch outbox: a send met the publisher hold's deadline, so the batch is left unrecorded",
				"events", len(outcomes))
			return done, nil
		}
		reads, err := readGraphFacts(record, deps, settled)
		if err != nil {
			return done, fmt.Errorf("record the batch's outcome: %w", err)
		}
		reached := deliveredGraph(settled, reads, time.Now())
		holds, err := recordBatch(record, deps, outcomes, holder, reached)
		done.holds = holds
		if err == nil {
			for _, result := range outcomes {
				if result.marks(holds) {
					done.published++
					deps.prior.recorded(result.id)
				}
			}
		}
		return done, err
	}
	// settleOwner settles, records and releases owner as soon as the last chain of its own has
	// finished, leaving to the batch's end every owner whose sends the connection, the hold's
	// deadline or the batch's stop decides (publishBatch), and every owner with an intent's relay
	// launched ahead whose answer is still unread (chainSend.launchedAhead). A chain held behind a
	// send that did not settle stops such a relay before its listener send, but the relay may still
	// be claiming, resolving, preparing or taking back what it wrote: a batch that read the owner
	// once its lane went back could relay the same pending intent beside it, both carrying the
	// intent's own claim, and the stale relay's undo could clear what the new one wrote. sendChains
	// reads every such answer before it returns, and the batch's end settles the owner after it.
	// What it writes is what the batch's final settle writes for the owners left to it, so what it
	// came to reaches the batch's result the same way: its published events are counted, and a
	// release of one of its events blocks the batch (releasedEarly), an event released here having
	// moved no further than one released at the batch's end. Such an owner keeps its lane to the
	// batch's end too, where the lanes go back with no wake: the scan stops after a blocked batch,
	// and the wake an owner settled early gives would have it read the released events again at
	// once.
	settleOwner := func(owner string) {
		if ctx.Err() != nil {
			return
		}
		for _, event := range byOwner[owner] {
			for _, send := range event.sends {
				if send.connection || send.fenced || send.state == unsent || send.state == lost || send.launchedAhead {
					return
				}
			}
		}
		done, err := settleAndRecord(byOwner[owner], false)
		settled[owner] = struct{}{}
		releasedEarly = releasedEarly || done.released
		switch {
		case err != nil:
			recordErr = err
		case !done.holds:
			slog.Error("dispatch outbox: the publisher hold is no longer this process's, so the owner's back-offs and releases were not written",
				"holder", holder, "owner", owner)
			lostHold = true
		default:
			result.published += done.published
			if done.released {
				// The batch is blocked, and the scan stops after it: this lane goes back at the
				// batch's end with no wake, as every lane of the batch's final settle does
				// (lanes.release), a wake here having the scan read at once what this settle
				// just released.
				return
			}
			delete(lanesHeld, owner)
			deps.lanes.releaseEarly(owner)
		}
	}
	// An owner with no chain has no send to wait for, so it settles before the window opens.
	sending := map[string]struct{}{}
	for _, c := range chains {
		sending[c.owner] = struct{}{}
	}
	for _, owner := range owners {
		if _, ok := sending[owner]; !ok {
			settleOwner(owner)
		}
	}
	sendChains(ctx, deps, hold, holder, window, chains, settleOwner)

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
	if !done.holds {
		slog.Error("dispatch outbox: the publisher hold is no longer this process's, so the batch's back-offs and releases were not written",
			"holder", holder)
		lostHold = true
	}
	result.fenced = result.fenced || lostHold
	result.blocked = stopped || done.released || releasedEarly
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
// the work it guards (Publisher.ConnectionChanged) - a batch's first send, or the expiry pass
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

// batchResult is what one batch (scanBatch) came to. sendable is how many of its events were due,
// sent how many of them it sent at least one envelope of, from firstID to lastID, the first send no
// earlier than started, and published how many it marked published. blocked is a batch after which
// the scan stops: a row it could not read, an event any settle of it released - an owner's own as
// its chains finish, or the batch's final one - or its record failed. fenced is a send of it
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
// its events it marked published, whether any of them was released - which blocks the batch
// whichever settle it came from (batchResult.blocked) - and, when it wrote them, whether the
// hold was still this process's. It wrote them unless the batch is fenced (result.fenced): a
// batch a send of which met the publisher hold's deadline is left unrecorded.
type settlement struct {
	published       int
	released, holds bool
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
	// connection was replaced or the process is stopping, so it is due again at once, with no
	// attempt counted.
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
	id    int64
	state outcomeState
	// reached is every destination the batch reached, in the order of the event's destinations,
	// and refused every one NATS refused for good, with its error (sendState refused).
	reached []string
	refused []refusedDestination
	// unrecorded are those of reached that the record leaves out of published_destinations
	// (unrecordedRoles).
	unrecorded []unrecordedRole
	// batched are those of reached that a fast batch's answer covered; recordBatch decides which
	// evidence needs the live take.
	batched []string
	// attempts and failure are the backed-off event's attempt count and why it failed.
	attempts int
	failure  string
	// delay is how long after the record a backed-off event falls due, or a blocked one whose
	// blocker was backed off by the same batch or whose mention is still being sent; until is when
	// a blocked one whose blocker was not due falls due, on the database's clock. A blocked event
	// falls due at the earlier of the two.
	delay *time.Duration
	until *time.Time
	// owed is what the event still owes once the batch settled it (owedKeys), which the record
	// writes to events.owed_keys when owedKnown is set, and owedSeq the owner's last_seq the
	// batch's read saw (pendingEvent.ownerSeq), which the record writes to events.owed_seq beside
	// it, and only beside it. owedKnown is set where the outcome of an event the batch read is
	// built - settled, or read as a blocker, a row that did not scan among them - and is not for
	// an event the batch chose and did not read (deferPastWindow), of which nothing is known: the
	// record leaves that one's owed_keys and owed_seq as they are, null or what an earlier record
	// wrote.
	owed      []string
	owedKnown bool
	owedSeq   int

	recipients []eventRecipient
	// unmarked is that the batch read the event with no mark. Another holder can have settled the
	// event's recipients since, and the record then leaves it open for them (recordBatch).
	unmarked bool

	earlierTrace bool
}

// owedKeys is what event still owes once its batch has settled it, as events.owed_keys records it
// for the road a mention takes outside the chains, the intent pass (model.MentionCopyHolderSQL): the
// key of every destination of its list that neither an earlier batch (batchEvent.delivered) nor
// this one (reached) reached, by destination.key, the owner's topic family spelled
// model.OwedTopicFamily and a session's copy on Dispatch's form spelled as the session's agent
// subject, the key that road asks by. A destination NATS refused for good is not owed either: one
// an earlier batch recorded refused is in batchEvent.delivered, and one this batch refused is in
// refused. The outbox never sends it again, and planChains lets the owner's later events go past
// it. A role route is the exception: it is recorded as its role topic, not as
// the key of the holder it resolved to, because the holder can change before the event's next
// record - a claim taken over, or one that could not be read becoming readable - and planChains
// keys the route on whoever holds it at each batch; the copy's road reads the holder when it asks
// (model.MentionCopyRolesSQL). A copy that waits on a mention is owed, and holds its key as
// planChains holds it. A role route reached with nothing to send (roleForward.skip) and a copy the
// batch made no send to at all (sendState skipped, batchEvent.skippedSubject) are not: nothing of
// the event is left for that destination, so neither holds anything back. An event whose list ends
// at a recipient read that failed owes model.OwedAnySession beside its list, the sessions that read
// would name, as planChains holds the owner's later events from every session key it does not name.
// An event the outbox cannot read or publish - its row did not scan, its list holds a null, or its
// actor does not decode (pendingEvent.failure) - owes nothing, as it holds nothing back.
// Whether the record writes the answer is the outcome's owedKnown, never whether the answer is nil.
func owedKeys(event *batchEvent, reached []string, refused []refusedDestination) []string {
	owed := []string{}
	if event.failure != nil {
		return owed
	}
	if event.incomplete {
		owed = append(owed, model.OwedAnySession)
	}
	for _, dest := range event.destinationsOf {
		if event.delivered.has(dest.subject) || slices.Contains(reached, dest.subject) {
			continue
		}
		if slices.ContainsFunc(refused, func(r refusedDestination) bool { return r.subject == dest.subject }) {
			continue
		}
		if (dest.forward != nil && dest.forward.skip != "") || event.skippedSubject(dest.subject) {
			continue
		}
		key := dest.key()
		switch {
		case dest.intent != nil:
			if role := intentRole(*dest.intent); role != "" {
				key = contracts.RoleTopic(role)
			}
		case dest.role != "":
			key = subjectnames.OldForm(dest.subject)
		case key == ownerTopicKey:
			key = model.OwedTopicFamily
		}
		if !slices.Contains(owed, key) {
			owed = append(owed, key)
		}
	}
	return owed
}

func (o outcome) marks(holds bool) bool {
	return o.state == published && (holds || len(o.batched) == 0)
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
	// waits is a copy of this event that waits for a mention of its comment still being sent, for a
	// running controller or for its next id (sendState waiting): it blocks the event and costs it no
	// attempt. The event is read again after waitsFor, the shortest of those waits.
	waits, waitsOn := false, "a mention's delivery"
	var waitsFor time.Duration
	blockers := slices.Clone(event.held)
	answerLost := false
	for _, send := range event.sends {
		answerLost = answerLost || send.dest.forward.answerLost()
		switch send.state {
		case reached:
			result.reached = append(result.reached, send.dest.subject)
			if send.batched {
				result.batched = append(result.batched, send.dest.subject)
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
			waitFor := cmp.Or(send.newIDWait, mentionPendingDelay)
			if !waits || waitFor < waitsFor {
				waitsFor = waitFor
			}
			waits = true
			switch {
			case errors.Is(send.err, errNoRunningController):
				waitsOn = "a running controller"
			case errors.Is(send.err, errNewIDWaits):
				waitsOn = "the next id of a role's copy"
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
		if waits && result.state == blocked && (result.delay == nil || waitsFor < *result.delay) {
			result.delay = new(waitsFor)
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

// recordBatch writes what each event of a batch came to, in one statement and so all of it or
// none, and reports whether the turn's take (Deps.take) still held the publisher hold when it did.
// The statement compares the take and not only holder, since the database can run a record late,
// after holder has taken the hold again: a turn that has ended schedules nothing for a later one,
// and leaves its events as they were read. What is true whoever holds the hold is written
// regardless: the destinations an event reached by a send of its own are added to its
// published_destinations, except a role's subject too long for that column's index (unrecordedRoles),
// and destinations NATS refused for good are merged into its refused_destinations
// with their errors and kept out of published_destinations, and an event that reached or was
// refused at every destination is marked published, its publish_error cleared, unless its
// recipients were settled since the batch read it (below). A destination a fast batch's answer
// covered (outcome.batched) is added, and an event that holds one marked, only while that take holds
// the hold and it has not lapsed: the next take sends the event again, alone. A
// back-off (next_attempt_at on the database's clock, the attempt count and publish_error), a
// hold-back (next_attempt_at alone, the earlier of its delay out and its until), a release, and what
// the event still owes (owed_keys, from outcome.owed, and beside it owed_seq, the owner's last_seq
// the batch read, from outcome.owedSeq) are written only while that take holds it too,
// checked in the same statement, so a process that lost the hold mid-batch schedules nothing
// beside the holder that took it and leaves the owed keys to that holder's record: a record it
// skipped is one whose owed_seq the owner's next event leaves behind, which holds a mention's copy
// until that holder writes it (model.MentionCopyHolderSQL). Each row is guarded on published_at is
// null. An event the batch read only as a blocker, not due (owedAgain), has its owed_keys and
// owed_seq written alone, and only when either changed, so an owner whose events wait, and that no
// event was written to since, rewrites no row a batch finds as it left it.
//
// Beside the events' own rows it writes what the batch delivered into the node and tuple store
// (deliveredGraph), as further arms of this one statement (graphstore.WriteArms): the nodes of
// the roles and sessions it reached, the pages under them, each role's held_by tuple and the
// delivered_to tuple of every delivery. Those arms are written whoever holds the publisher
// hold, as the reached destinations are: a delivery that happened is no schedule to make. A
// delivery that a fast batch's answer covered (graphWrite.batched) is written only while that take
// holds the hold, as its destination is. They
// take no owner row - this statement runs in its batch's transaction alone, or in one that first raises
// the epochs of roles (raiseEpochs) - and each is repeat-safe under the store's two partial repeat keys,
// which is what a record that is retried needs.
//
// The lookup path's recipient rows of an event, one for each session that the event reached and each
// role that it lists (lookupPathRecipients), are written only where this statement's update recorded that event
// (recorded), and so only while it is unpublished, a guard the update re-checks on the row it
// locks: a former holder's late row for an event another holder published would follow the
// catch-up pass's read of that event, so the session's full read would list it and its after read
// never would. A row follows its destination: one that a fast batch's answer covered
// (eventRecipient.Batched) is written only while the batch's take holds the hold. The update takes
// an event for its other rows whoever holds the hold, as it does for a destination it adds: what a
// former holder reached or tried stays true. The rows are inserted in the
// catch-up pass's (event_id, addressee_kind, addressee) order to avoid opposing recipient-row locks.
//
// An event that the batch read with no mark, and that has one by now, stays open whatever the
// batch came to: another holder has settled its recipients since (batch_read.go,
// eventRecipientsSQL), and publishing it would keep their copies from the recipients that this
// batch did not know. Its outcome becomes released, so that its next sends go in no fast batch
// (priorSends). What the batch reached is recorded all the same. The mark is read in a
// statement after the one that locks the batch's events, because a statement that waits for a row
// lock still reads every other table as it stood when the statement began. Every record locks all of
// its events, in the order of their ids, so that the late record of a former holder and its
// successor's cannot each wait for an event that the other has locked. So a settling must lock its
// events' rows for no key update, in the order of their ids, before it writes a mark. It must read
// in a later statement of that transaction that an event is still unpublished: a record that came
// first has published it, and a settled recipient would then be listed for a copy that nobody sends.
//
// A write that fails leaves the events it covered (one owner's, or the batch end's remainder) as
// they were read, which is what a process that dies between NATS's acknowledgements and this write
// leaves too: they are sent again by the next scan or the next holder. JetStream drops each repeat
// inside its duplicate window by its MsgId, a role forward's included (roleForward.send), and a
// role's holder drops a repeat forward by its dedupe key (internal/contracts/dedupe.go).
func recordBatch(ctx context.Context, deps Deps, outcomes []outcome, holder uuid.UUID, reached graphWrite) (bool, error) {
	if len(outcomes) == 0 {
		return true, nil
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
	var reachedIDs []int64
	var reachedTopics []string
	var reachedBatched []bool
	var owedIDs []int64
	var owed []string
	var refusedIDs []int64
	var refusedSubjects, refusedErrors []string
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
		for _, topic := range result.reached {
			if slices.ContainsFunc(result.unrecorded, func(role unrecordedRole) bool { return role.subject == topic }) {
				continue
			}
			reachedIDs = append(reachedIDs, result.id)
			reachedTopics = append(reachedTopics, topic)
			reachedBatched = append(reachedBatched, slices.Contains(result.batched, topic))
		}
		owedKnown = append(owedKnown, result.owedKnown)
		batched = append(batched, len(result.batched) != 0)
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
		for _, row := range result.recipients {
			recipientIDs = append(recipientIDs, result.id)
			recipientKinds = append(recipientKinds, row.Kind)
			recipientAddressees = append(recipientAddressees, row.Addressee)
			recipientReasons = append(recipientReasons, row.Reason)
			recipientPlaces = append(recipientPlaces, int64(row.Place))
			recipientFollows = append(recipientFollows, row.Follows)
			recipientBatched = append(recipientBatched, row.Batched)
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
	// The store's arms are numbered after this statement's own parameters and bound after
	// them, so the first arm's number is read off the list rather than written out: a column
	// added to or dropped from the record statement would otherwise misnumber every $n the
	// arms bind. A batch that reached no node of the store adds neither text nor parameter.
	args := []any{publisherHold, holder, ids, states, attempts, delays, until, failures, reachedIDs, reachedTopics,
		owedKnown, owedIDs, owed, owedSeqs, refusedIDs, refusedSubjects, refusedErrors, invalidDirectSubject, batched, reachedBatched, deps.take,
		recipientIDs, recipientKinds, recipientAddressees, recipientReasons, recipientPlaces, recipientFollows, recipientBatched, closing,
		recipientTries, recipientTryReasons, rolesend.MaybeStored, recipientTryUnknown}
	var holds bool
	var recordedWarnings, leftOpen []int64
	var closed int64
	record := func(q recordQueryer) error {
		arms, stored, err := graphstore.WriteArmsWhere(len(args)+1, reached.nodes, reached.tuples, reached.claims,
			graphstore.ConditionalTuples{Where: `(select mine from event_record_hold)`, Tuples: reached.batched})
		if err != nil {
			return err
		}
		if arms != "" {
			arms = ",\n" + arms
		}
		batch := &pgx.Batch{}
		batch.Queue(`select from events where id = any($1::bigint[]) order by id for no key update`, ids)
		batch.Queue(`
		with event_record_hold as (
			select exists (
				select 1 from duty_holds where name = $1 and holder = $2 and token_write = $21 and expires_at > now()
			) as mine
		), outcome as (
			select o.id, settled.state, o.attempts, o.delay, o.until, o.failure, o.owed_known, o.owed_seq,
			       settled.state = 'published' and (h.mine or not o.batched) as marked
			from unnest($3::bigint[], $4::text[], $5::int[], $6::float8[], $7::timestamptz[], $8::text[], $11::bool[], $14::int[], $19::bool[])
				as o(id, state, attempts, delay, until, failure, owed_known, owed_seq, batched)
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
			select id, jsonb_object_agg(subject, reason) as subjects, bool_or(reason = $18) as direct
			from unnest($15::bigint[], $16::text[], $17::text[]) as f(id, subject, reason)
			group by id
		), recipient as (
			select r.*
			from unnest($22::bigint[], $23::text[], $24::text[], $25::text[], $26::bigint[], $27::boolean[], $28::boolean[],
				$30::float8[], $31::text[], $33::boolean[])
				as r(id, kind, addressee, reason, place, follows_thread, batched, tried_ago, try_reason, first_try_unknown)
			cross join event_record_hold h
			where h.mine or not r.batched
		), first_direct_refusal as (
			select e.id
			from refused f join events e on e.id = f.id
			where f.direct and e.published_at is null
			  and not exists (
				select 1 from jsonb_each_text(e.refused_destinations) as previous(subject, reason)
				where previous.reason = $18
			  )
			order by e.id
			for no key update of e
		), recorded as (
			update events e set
				published_destinations = e.published_destinations || array(
					select t.topic from unnest(r.topics) with ordinality as t(topic, position)
					where t.topic <> all(e.published_destinations)
					order by t.position
				),
				refused_destinations = case
					when f.id is null then e.refused_destinations
					else coalesce(e.refused_destinations, '{}'::jsonb) || f.subjects
				end,
				published_at = case when o.marked then now() end,
				publish_error = case
					when o.marked then null
					when o.state = 'backed_off' and h.mine then o.failure
					else e.publish_error
				end,
				attempt_count = case when h.mine then coalesce(o.attempts, e.attempt_count) else e.attempt_count end,
				next_attempt_at = case
					when o.marked then null
					when not h.mine then e.next_attempt_at
					when o.state = 'backed_off' then now() + make_interval(secs => o.delay)
					when o.state = 'blocked' then least(now() + make_interval(secs => o.delay), o.until)
					when o.state = 'owed_again' then e.next_attempt_at
					else null
				end,
				owed_keys = case when o.owed_known and h.mine then coalesce(w.keys, '{}') else e.owed_keys end,
				owed_seq = case when o.owed_known and h.mine then o.owed_seq else e.owed_seq end
			from outcome o
			cross join event_record_hold h
			left join reached r on r.id = o.id
			left join owed w on w.id = o.id
			left join refused f on f.id = o.id
			left join first_direct_refusal d on d.id = o.id
			where e.id = o.id and e.published_at is null
			  and (o.marked or h.mine or r.id is not null or f.id is not null or o.id in (select id from recipient))
			  and (o.state <> 'owed_again' or e.owed_keys is distinct from coalesce(w.keys, '{}') or e.owed_seq is distinct from o.owed_seq)
			returning e.id as event_id, o.marked as closed, d.id as warning_id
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
				first_tried_at = coalesce(held.first_tried_at, excluded.first_tried_at),
				last_try_reason = case when held.last_try_reason = $32 then held.last_try_reason else excluded.last_try_reason end
			where excluded.first_tried_at is not null
		)`+arms+`
		select mine, (select count(*) from recorded where closed),
			(select array_agg(warning_id) from recorded where warning_id is not null),
			(select array_agg(id) from outcome where id = any($29::bigint[]) and state = 'released')
		from event_record_hold
	`, append(args, stored...)...).QueryRow(func(row pgx.Row) error { return row.Scan(&holds, &closed, &recordedWarnings, &leftOpen) })
		return q.SendBatch(ctx, batch).Close()
	}
	if err := deps.lanes.statement(func() error { return inRaisedEpochs(ctx, deps.Store, &reached, record) }); err != nil {
		return false, fmt.Errorf("record the batch's outcome: %w", err)
	}
	deps.EventsPublished.Add(closed)
	for index := range outcomes {
		if slices.Contains(leftOpen, outcomes[index].id) {
			outcomes[index].state = released
		}
	}
	for _, id := range recordedWarnings {
		deps.log().Warn("dispatch outbox: invalid direct session destination", "event_id", id)
	}
	for _, result := range outcomes {
		// Logged whatever the event's state: the batch that publishes it may send the role nothing.
		for _, role := range result.unrecorded {
			deps.log().Warn("dispatch outbox: a role's subject is too long for published_destinations, so the event's record leaves it out; the role was sent its copy",
				"event_id", result.id, "reason", role.reason, "bytes", len(role.subject))
		}
	}
	return holds, nil
}

type recordQueryer interface {
	store.Queryer
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
}

func inRaisedEpochs(ctx context.Context, database *store.Store, reached *graphWrite, record func(recordQueryer) error) error {
	if len(reached.epochs) == 0 {
		return record(database.Pool)
	}
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := raiseEpochs(ctx, tx, reached); err != nil {
			return err
		}
		return record(tx)
	})
}

func raiseEpochs(ctx context.Context, tx pgx.Tx, reached *graphWrite) error {
	keys := make(map[string]string, len(reached.epochs))
	for _, held := range reached.epochs {
		claim, err := contracts.RoleClaimOf(held.role)
		if err != nil {
			return err
		}
		keys[held.role] = claim.Key
	}
	slices.SortFunc(reached.epochs, func(a, b roleEpoch) int {
		return cmp.Or(cmp.Compare(keys[a.role], keys[b.role]), cmp.Compare(b.epoch, a.epoch))
	})
	for _, held := range reached.epochs {
		switch err := rolefence.Raise(ctx, tx, held.role, held.epoch); {
		case errors.Is(err, rolefence.ErrSuperseded):
			reached.dropHolder(held.role)
		case err != nil:
			return err
		}
	}
	return nil
}

// resolveDestinations gives every event of a batch that has an owner and can be read its envelope
// and destinations (eventDestinations), reading the followers, authors, recipients and failed
// mentions all of them need at once (loadLookups), a not-due event's as a due one's: its
// destinations are what it holds its owner's later events back from (planChains). An event whose
// envelope cannot be built has no destination, and the error backs it off. A lookup that failed
// because ctx ended - a recipient read the process's stop cancelled (loadLookups) - marks its event
// resolveLost, which releases it as a send the stop cut off does (settleEvent). An event whose list
// ends at a recipient read that failed is incomplete (unansweredRecipients, batchEvent.incomplete).
func resolveDestinations(ctx context.Context, deps Deps, events []*batchEvent) error {
	var resolvable []*batchEvent
	dependencySources := make(map[string]struct{})
	ownSources := make(map[string]struct{})
	var taskChanges, finalized []int64
	want := newWanted()
	for _, event := range events {
		if event.failure != nil || event.owner == "" {
			continue
		}
		item, err := envelope(event.event, event.slug, event.record)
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
		resolvable = append(resolvable, event)
		if source, wakes, own := taskDependencySource(event.event, event.record); wakes {
			dependencySources[source] = struct{}{}
			if own {
				ownSources[source] = struct{}{}
			}
			switch event.event.Type {
			case report.TaskChangedEvent:
				taskChanges = append(taskChanges, event.event.ID)
			case "pull_request.finalized":
				finalized = append(finalized, event.event.ID)
			}
		}
		_, _ = eventDestinations(event, want)
	}
	// The lookups' statements run one after another, and the gate is held from the first to the
	// last (lanes.statement), so no other batch's statement is run between two of them.
	var found *lookups
	var dependentIssues map[string][]taskDependentIssue
	var grantTargets map[int64]taskDependentIssue
	var joinedTargets map[int64][]taskDependentIssue
	var dependencyErr error
	if err := deps.lanes.statement(func() error {
		var err error
		found, err = loadLookups(ctx, deps.Store.Pool, want)
		if err != nil {
			return err
		}
		if len(dependencySources) != 0 {
			dependentIssues, dependencyErr = readTaskDependentIssues(ctx, deps.Store.Pool, slices.Sorted(maps.Keys(dependencySources)),
				slices.Sorted(maps.Keys(ownSources)), deps.TaskPlanDependents)
		}
		if dependencyErr == nil && len(taskChanges) != 0 {
			grantTargets, dependencyErr = readTaskGrantWakeTargets(ctx, deps.Store.Pool, taskChanges)
		}
		if dependencyErr == nil && len(finalized) != 0 {
			joinedTargets, dependencyErr = readTaskJoinedWakeTargets(ctx, deps.Store.Pool, finalized)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, event := range resolvable {
		to, err := eventDestinations(event, found)
		if source, wakes, own := taskDependencySource(event.event, event.record); wakes {
			if dependencyErr != nil {
				err = errors.Join(err, dependencyErr)
			} else {
				for _, target := range dependentIssues[source] {
					// The source's own issue is among its targets only when a record about it is in
					// the batch (readTaskDependentIssues); it is a target of that record alone.
					if target.issue == source && !own {
						continue
					}
					dest, buildErr := taskDependentDestination(event.item, event.event.ID, target)
					if buildErr != nil {
						err = errors.Join(err, buildErr)
						break
					}
					to.addDestination(dest)
				}
				if target, held := grantTargets[event.event.ID]; held {
					dest, buildErr := taskDependentDestination(event.item, event.event.ID, target)
					if buildErr != nil {
						err = errors.Join(err, buildErr)
					} else {
						to.addDestination(dest)
					}
				}
				for _, target := range joinedTargets[event.event.ID] {
					dest, buildErr := taskDependentDestination(event.item, event.event.ID, target)
					if buildErr != nil {
						err = errors.Join(err, buildErr)
						break
					}
					to.addDestination(dest)
				}
			}
		}
		event.destinationsOf, event.resolveErr = to.list, err
		event.directRefusals = to.directRefusals
		event.resolveLost = lostToContextEnd(ctx, event.resolveErr)
		var unanswered *unansweredRecipients
		event.incomplete = errors.As(event.resolveErr, &unanswered)
	}
	return nil
}

// taskDependencySource answers the issue whose dependents event wakes (readTaskDependentIssues,
// taskDependentDestination), whether it wakes them at all, and whether it also wakes that issue
// itself. An issue's own event is about the issue that owns it, and goes out on that issue's own
// subjects, so it never wakes the issue itself here. A plan.recorded that no issue owns - the api
// writes a plan's record so - is a record row (readBatchSQL), about the issue its payload names,
// which record holds: it wakes that issue's dependents as a plan.recorded the issue owns does, and,
// as it goes out on the record family alone (envelope), which the issue's own daemon does not
// follow, it wakes that issue too. Each wake carries the record's own event id. A record of another
// type, and any other event no issue owns, wakes nobody.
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
		changed := payloadStrings(event.Payload, "changed")
		if !slices.Contains(changed, "status") && !slices.Contains(changed, "blocked_by") {
			return "", false, false
		}
		return *event.IssueKey, true, false
	default:
		return "", false, false
	}
}

type taskDependentIssue struct {
	project string
	issue   string
}

// A team can hold a task without depending on it. A delayed event asks the
// currently executing issue to reread its grants.
func readTaskGrantWakeTargets(ctx context.Context, db store.Queryer, eventIDs []int64) (map[int64]taskDependentIssue, error) {
	rows, err := db.Query(ctx, `
		select e.id, team.project_key, team.key
		from events e
		join issues source on source.key = e.issue_key
		join projects project on project.key = source.project_key
		cross join lateral (
			select s.attempt, s.closed_at, s.cancelled from workflow_task_slots s
			where s.issue_key = e.issue_key and (s.task_key = e.payload->>'task' or s.task_id = e.payload->>'task')
			order by (s.task_key = e.payload->>'task') desc, s.task_key limit 1
		) slot
		join workflow_task_attempts a on a.issue_key = e.issue_key and a.id = slot.attempt
		join issues team on team.key = a.task->>'team_issue' and team.project_key = a.team_project
		where e.id = any($1::bigint[]) and slot.closed_at is null and not slot.cancelled
		  and team.key <> source.key and (team.project_key = source.project_key or project.visibility <> 'private')
	`, eventIDs)
	if err != nil {
		return nil, fmt.Errorf("read task grant wake destinations: %w", err)
	}
	defer rows.Close()
	targets := make(map[int64]taskDependentIssue)
	for rows.Next() {
		var id int64
		var target taskDependentIssue
		if err := rows.Scan(&id, &target.project, &target.issue); err != nil {
			return nil, err
		}
		targets[id] = target
	}
	return targets, rows.Err()
}

func readTaskJoinedWakeTargets(ctx context.Context, db store.Queryer, eventIDs []int64) (map[int64][]taskDependentIssue, error) {
	rows, err := db.Query(ctx, `
		select distinct e.id, source.project_key, source.key
		from events e
		join pull_request_heads h on lower(h.repo) = lower(e.payload->>'repository') and h.base_ref = e.payload->>'base'
		`+store.AttributedPullRequestMergeTargetJoin+`
		join issues source on source.key = h.issue_key
		where e.id = any($1::bigint[]) and e.payload->>'state' = 'merged'
		  and landed.issue_key = e.issue_key and landed.issue_key <> source.key
		  and lower(landed.repo) = lower(e.payload->>'repository')
		  and landed.number::text = e.payload->>'number'
		  and landed.head_sha = e.payload->>'head' and landed.merge_commit_sha = e.payload->>'merge'
		order by e.id, source.project_key, source.key`, eventIDs)
	if err != nil {
		return nil, fmt.Errorf("read joined delivery wake destinations: %w", err)
	}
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

// readTaskDependentIssues answers, for each source issue, the issues a change of it wakes: its
// ancestors, the issues blocked by it or by an ancestor, and the issues whose selected plan depends
// on it. A source never wakes itself, except a source in own, whose record no issue owns
// (taskDependencySource): its own issue is one of its targets too.
func readTaskDependentIssues(ctx context.Context, db store.Queryer, sources, own []string,
	selectedPlanDependents func(context.Context, store.Queryer, string) ([]string, error),
) (map[string][]taskDependentIssue, error) {
	var planSources, planIssues []string
	if selectedPlanDependents != nil {
		for _, source := range sources {
			issues, err := selectedPlanDependents(ctx, db, source)
			if err != nil {
				return nil, fmt.Errorf("read selected task plan dependents of %s: %w", source, err)
			}
			for _, issue := range issues {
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
	return destination{subject: item.Topic, label: "publish task dependency wake", id: target.issue, envelope: &item}, nil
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
	// (decidePostIntentCopy).
	intentTargets []string
	commentID     string
	// followers are the sessions the comment's thread reaches because they follow it, whose
	// copies say so (destination.followsThread).
	followers map[string]bool
}

// markPostIntentCopy marks dest, a copy of a comment event that has delivery intents, as one D4
// decides behind that event's mention intents on its session's chain (decidePostIntentCopy), and
// leaves every other copy as it is.
func (d *destinations) markPostIntentCopy(dest *destination) {
	if d.commentID != "" {
		dest.postIntentComment = d.commentID
		dest.postIntentTargets = d.intentTargets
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

func (d *destinations) addDirectSession(sessionID, label, id, reason string) {
	if !native.ValidSubjectToken(sessionID) {
		if d.directRefusals == nil {
			d.directRefusals = make(map[string]struct{})
		}
		d.directRefusals[contracts.LegacyAgentSubject(sessionID)] = struct{}{}
		return
	}
	placed, err := d.copyForm.Place(d.project, sessionID)
	dest := destination{subject: placed.Subject, topic: placed.Topic, unnamed: err, label: label, id: id, reason: reason}
	d.markPostIntentCopy(&dest)
	d.addDestination(dest)
}

// mentionDecidesCopy reports whether a mention this event carries an intent of decides the copy
// bound for sessionID, which the two rules that would otherwise leave a session out ask before they
// drop it (addAuthorRoutes.considerCredit, threadLeave.keeps): the credits of a document on an
// issue a session claims, and a session that left the thread.
//
// A copy kept so is decided behind the intent on the session's chain (decidePostIntentCopy):
// skipped where that mention reached the session, sent under the failed mention's key where it did
// not (D4). Only a session: target is read, and a role: target is not: one role mention no session
// is pinned to yet would otherwise keep every credit of the document.
func (d *destinations) mentionDecidesCopy(sessionID string) bool {
	return slices.Contains(d.intentTargets, "session:"+sessionID)
}

func (d *destinations) addSessions(sessionIDs []string, label, reason string) {
	for _, sessionID := range sessionIDs {
		d.addDirectSession(sessionID, label, sessionID, reason)
	}
}

// eventDestinations lists item's destinations in the order they are recorded: its owner's
// topic (item.item.Topic) and the project-keyed form for an issue, then - for an event that
// notifies and is not a targeted message - its owner's route, its claimant route, its primary
// document's sessions and its author routes, then its follower routes, the agents and roles an
// answer's text names and the previous claimant's notice. For a marked event those recipients are
// the rows recorded for it, in their places, with no lookup of any of them (addRecipients). A
// session a mention of the comment is on its way to, or reached, is listed all the same: its copy is
// decided once its turn comes behind that mention (decidePostIntentCopy). A lookup that fails, or a
// route that does not parse, ends the list there: the destinations before it are returned with the
// error, which backs the event off once they are sent. So a recipient read the batch has no answer
// for (unansweredRecipients) still lets the owner topic, the route and the claimant go first.
func eventDestinations(item *batchEvent, look lookup) (*destinations, error) {
	event := item.event
	d := &destinations{project: item.project(), copyForm: item.copyForm, seen: map[string]struct{}{}}
	// Owner subjects need no recipient lookup. Build them only on the send-planning pass.
	if _, collecting := look.(*wanted); !collecting {
		for _, subject := range ownerSubjects(event, item.item) {
			d.add(subject, "publish owner topic", subject)
		}
	}
	if _, undecoded := event.Payload.(model.UndecodedEventPayload); undecoded && event.Type != model.ControllerFeedEventType {
		return d, nil
	}
	targeted := (event.Type == "message.created" || event.Type == "message.answered") &&
		payloadString(event.Payload, "target") != ""
	var eventIntents []eventIntent
	if targeted || carriesMentionIntents(event) {
		eventIntents = look.intentsOfEvent(event.ID)
	}
	d.intentTargets = intentTargetsOf(eventIntents)
	if len(eventIntents) > 0 && !targeted {
		d.commentID = payloadString(event.Payload, "id")
	}
	// Add one destination per pending attempt-1 delivery intent of this event that this build
	// relays and whose place no later attempt has, BEFORE any other copy of the event so
	// that on any shared session chain the intent goes first and other copies follow behind it (D4).
	for _, ei := range eventIntents {
		if ei.laterRelease || ei.intent.Attempt != 1 || ei.intent.State != model.IntentPending || ei.leftToLater {
			continue
		}
		intentCopy := ei.intent
		d.addDestination(destination{
			subject: intentSubject(intentCopy.ID),
			label:   "relay delivery intent",
			id:      intentCopy.ID,
			intent:  &intentCopy,
		})
	}
	if item.marked {
		d.addRecipients(item.recipients)
		return d, nil
	}
	if event.Type == model.ControllerFeedEventType {
		role := contracts.ControllerRoleToken(strings.ToLower(event.Project))
		d.addRole(role, "controller feed", role, model.RecipientReasonController)
		return d, nil
	}
	routing := item.routing
	if event.Notify && !targeted {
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
	if sessionID := payloadString(event.Payload, "session_id"); item.asksUnfollow && sessionID != "" {
		d.addDirectSession(sessionID, "publish unsubscribe request to", sessionID, model.RecipientReasonAuthor)
	}
	if err := addFollowerRoutes(event, look, d); err != nil {
		return d, err
	}
	addAnswerParties(event, d)
	addPreviousClaimant(event, d)
	return d, nil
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
		d.addRole(parsed.ID, "publish route", *route, model.RecipientReasonRoute)
	case "session":
		d.addDirectSession(parsed.ID, "publish route", *route, model.RecipientReasonRoute)
	default:
		return fmt.Errorf("unsupported route %q", *route)
	}
	return nil
}

func (d *destinations) addRole(role, label, id, reason string) {
	dest := destination{subject: contracts.RoleTopic(role), label: label, id: id, role: role, reason: reason}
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
// reopening are never left to it.
// Only unmarked events use publish-time claims; a marked event keeps the claim its rows were recorded by.
// The claimant's ordinary agent subject shares ordering and deduplication with its other routes.
// Whether the route applies at all - a person's event, on an issue a session claims, of a type a
// claimant is told about - is takesClaimantRoute, the one predicate addAuthorRoutes reads too.
func addClaimantRoute(event model.Event, claimant string, d *destinations) {
	if !takesClaimantRoute(event, claimant) {
		return
	}
	d.addDirectSession(claimant, "publish claimant route to", claimant, model.RecipientReasonClaimant)
}

// addPreviousClaimant tells a session that lost an issue's claim, on its own topic: a takeover
// (another agent claimed an issue this session's claim was on, because the listener no longer
// lists this session as live) and a release somebody else made. Like the follower routes this
// ignores Notify — the losing session must hear it whoever acted, and it would otherwise learn
// only by subscribing to the whole issue.
func addPreviousClaimant(event model.Event, d *destinations) {
	if event.Type != "issue.claimed" && event.Type != "issue.released" {
		return
	}
	sessionID := payloadPreviousClaimSession(event.Payload)
	if sessionID == "" || event.Actor.SameAs(model.Actor{Kind: "session", ID: sessionID}) {
		return
	}
	d.addSessions([]string{sessionID}, "publish claim change to", model.RecipientReasonPreviousClaimant)
}

// payloadPreviousClaimSession reads the session id out of an event payload's previous claim,
// or "" when there was none or a human held it.
func payloadPreviousClaimSession(payload any) string {
	values, ok := payload.(map[string]any)
	if !ok {
		return ""
	}
	claim, ok := values["previous_claim"].(map[string]any)
	if !ok {
		return ""
	}
	actor, ok := claim["actor"].(map[string]any)
	if !ok {
		return ""
	}
	if kind, _ := actor["kind"].(string); kind != "session" {
		return ""
	}
	id, _ := actor["id"].(string)
	return id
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
func addFollowerRoutes(event model.Event, look lookup, d *destinations) error {
	var askID string
	switch event.Type {
	case "ask.edited", "ask.resolved":
		if !payloadBool(event.Payload, "quiet") {
			askID = payloadString(event.Payload, "id")
		}
	case "ask.answered", "ask.handed_back":
		askID = payloadString(event.Payload, "id")
	case "comment.created", "comment.resolved", "comment.reopened", "comment.edited", "comment.deleted":
		askID = payloadString(event.Payload, "ask_id")
	}
	if askID == "" {
		return nil
	}
	followers, err := look.followers(askID)
	if err != nil {
		return err
	}
	var sessionIDs []string
	for _, follower := range followers {
		if event.Actor.SameAs(model.Actor{Kind: "session", ID: follower}) {
			continue
		}
		sessionIDs = append(sessionIDs, follower)
	}
	d.addSessions(sessionIDs, "publish follower route to", model.RecipientReasonFollower)
	return nil
}

// addAnswerParties delivers an answer to each agent and each role its text names, as the answer
// route recorded them on its ask.answered event (model.AskAnsweredEventPayload.NamedTargets): a
// session on its own topic, as a follower is (destinations.addSessions), and a role on its role
// topic, which the batch forwards to the role's holder as it forwards a role route (addRole,
// resolveRoleHolders). Like the follower routes this ignores Notify. A party that is also the
// asker, a follower or the route gets one copy: destinations adds a subject once per event. The
// event's published_destinations record each copy, and a copy that is not sent is sent again
// with the outbox's back-off, as every destination is.
//
// The text is not read again here, so an event that records no party - an answer written before
// the field, an approve-only token's answer, the review route's answer of an approval request, a
// settlement's restored answer and a carried approval - goes where it went before. A route that
// does not parse names nobody, as it would have named nobody in the text: the answer route records
// none such.
func addAnswerParties(event model.Event, d *destinations) {
	if event.Type != "ask.answered" {
		return
	}
	for _, target := range payloadStrings(event.Payload, "named_targets") {
		route, err := model.ParseRoute(target)
		if err != nil {
			continue
		}
		switch route.Kind {
		case "session":
			d.addSessions([]string{route.ID}, "publish answer party route to", model.RecipientReasonAnswerParty)
		case "role":
			d.addRole(route.ID, "publish answer party route to", target, model.RecipientReasonAnswerParty)
		}
	}
}

// addPrimaryDocumentAuthors delivers a person's comment, its edit or its delete, on an issue
// with no route and no session claimant (takesPrimaryAuthors) to every session the issue's
// primary document credits, each on its own topic: a session that writes an issue's spec
// without a claim still hears the comments on it. Which thread the comment is in matters for one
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
	leave, err := readThreadLeave(event, look, d, func() ([]string, error) {
		return failedMentionsOf(event, look)
	})
	if err != nil {
		return err
	}
	filter := newRecipientFilter(event)
	var targets []string
	for _, sessionID := range authors {
		if leave.keeps(sessionID) && filter.keep(sessionID) {
			targets = append(targets, sessionID)
		}
	}
	d.addSessions(targets, "publish primary document author route to", model.RecipientReasonCredit)
	return nil
}

// failedMentionsOf reads the sessions the comment of an edit names and a mention of it did not
// reach (lookup.failedMentionSessions). An edit whose payload names no mention can exempt nobody
// that way, so it asks nothing. Neither does a new comment, whose own intents say which sessions
// its mentions are for (destinations.mentionDecidesCopy), and no other event names a mention. A
// read that failed ends the event's destinations, as every other lookup does.
//
// It is asked once per route that asks it and never per session: the pass that only records the
// ids an event asks for answers no row at all (wanted), so an ask made per session would register
// no id and the resolved pass would find nothing read for it.
func failedMentionsOf(event model.Event, look lookup) ([]string, error) {
	if event.Type != "comment.edited" || !payloadHasMentions(event.Payload) {
		return nil, nil
	}
	return look.failedMentionSessions(payloadString(event.Payload, "id"))
}

// eventThread names the comment thread a comment event belongs to, for the read of who left it
// (readThreadLeave): a reply's reply_to, which the read climbs to the thread's root; and the
// event's own comment where that comment is no reply - an edit, a delete, a resolution or a
// reopening of the comment that heads a thread. A comment in an ask's thread names none, since an
// ask's thread is its followers' (addFollowerRoutes), and so does a new comment that heads a
// thread, which nobody can have left yet.
func eventThread(event model.Event) string {
	return recipients.EventThread(event.Type, recipients.Payload{
		ID:      payloadString(event.Payload, "id"),
		AskID:   payloadString(event.Payload, "ask_id"),
		ReplyTo: payloadString(event.Payload, "reply_to"),
	})
}

type threadLeave struct {
	left           map[string]bool
	failedMentions []string
	// dests is the destination build the leave was read for, whose mention rule says whether a
	// mention of the comment decides a session's copy (destinations.mentionDecidesCopy). It is
	// nil only on the zero value, an event of no thread, which leaves nobody out.
	dests *destinations
}

func (leave threadLeave) keeps(sessionID string) bool {
	if !leave.left[sessionID] {
		return true
	}
	return slices.Contains(leave.failedMentions, sessionID) || leave.dests.mentionDecidesCopy(sessionID)
}

// readThreadLeave reads who left the thread of event (eventThread) through the batch's read of
// the leaves of its threads (loadThreadLeaves), which reads no document credit, so a credit no
// read can take fails no route that does not read it, and the failed mentions that keep such a
// session, through failed, which the caller shares with any other rule of its route that reads
// them, so they are read once per route. Each read is asked whatever the
// answer, as the wanted pass requires; an event of no thread asks nothing.
func readThreadLeave(event model.Event, look lookup, d *destinations, failed func() ([]string, error)) (threadLeave, error) {
	thread := eventThread(event)
	if thread == "" {
		return threadLeave{}, nil
	}
	sessions, err := look.threadLeaves(thread)
	if err != nil {
		return threadLeave{}, err
	}
	failedMentions, err := failed()
	if err != nil {
		return threadLeave{}, err
	}
	leave := threadLeave{left: make(map[string]bool, len(sessions)), failedMentions: failedMentions, dests: d}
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
// credits, read the same way. Ask threads are not walked here: their asker and repliers are the
// ask's followers (addFollowerRoutes). The event's own actor is skipped (recipientFilter), and a
// session whose own mention of the comment delivers it is left to that mention
// (decidePostIntentCopy); an author whose mention failed is added instead.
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
// A session that left the thread (comment_thread_follows, threadLeave) is left out of a reply,
// its edit and its delete, of the edit and the delete of the thread's first comment, and of the
// thread's resolution and reopening, whatever it wrote there or the thread's document credits it
// for, except where a mention of the comment decides its copy, the same exemption the claim's
// left-out credits take: a mention is a delivery of its own, which leaving a thread does not stop.
//
// Kept whatever the claim: a comment on a project document, which names no issue; a comment on an
// issue a person claims, which leaves routing.claimant empty; a comment on an unclaimed issue,
// routed or not; a session that wrote in the thread and did not leave it, which keeps the
// person's later replies; a session a mention of the comment decides the copy for - for an edit,
// one whose mention of the comment failed (failedMentionsOf), and for a comment event with delivery
// intents, one an intent names (destinations.mentionDecidesCopy); and artifact.human_edited, a
// person's edit of the document itself.
func addAuthorRoutes(event model.Event, routing routing, look lookup, d *destinations) error {
	filter := newRecipientFilter(event)
	// claimed is whether the claimant of this event's issue was added above (addClaimantRoute),
	// which is where the credits of a document are left out, and failedMentions the sessions this
	// comment names and no mention of it reached. Both are askTheClaim's to decide, and only the
	// two arms that read credits ask it: no other event type leaves a session out.
	var claimed bool
	var failedMentions []string
	type authorTarget struct{ sessionID, reason string }
	var targets []authorTarget
	consider := func(sessionID, reason string) {
		if filter.keep(sessionID) {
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
	// readFailedMentions reads, once for the event whichever rule asks first, the one thing that
	// keeps a session a rule would otherwise leave out and that is not in the destination build
	// already (failedMentionsOf): the claim's left-out credits ask it (askTheClaim), and so does
	// a session that left the thread (readThreadLeave), which share the one read.
	var mentionsRead bool
	readFailedMentions := func() ([]string, error) {
		if !mentionsRead {
			sessions, err := failedMentionsOf(event, look)
			if err != nil {
				return nil, err
			}
			failedMentions, mentionsRead = sessions, true
		}
		return failedMentions, nil
	}
	// askTheClaim decides, once for the arm that asks it, whether this event leaves the credits
	// of a document out, and, where it does, reads the sessions that exempts
	// (readFailedMentions).
	askTheClaim := func() error {
		claimed = takesClaimantRoute(event, routing.claimant)
		if !claimed {
			return nil
		}
		_, err := readFailedMentions()
		return err
	}
	// mentionDecides reports whether a mention of this comment decides the copy bound for a
	// session a rule here would leave out, which the rule then keeps: one whose mention failed
	// before the batch read it (failedMentions), and one this event carries an intent for
	// (destinations.mentionDecidesCopy).
	mentionDecides := func(sessionID string) bool {
		return slices.Contains(failedMentions, sessionID) || d.mentionDecidesCopy(sessionID)
	}
	// considerCredit adds a session a document credits, unless the claim leaves it out and no
	// mention of the comment decides its copy.
	considerCredit := func(sessionID string) {
		if claimed && !mentionDecides(sessionID) {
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
		switch replyTo := payloadString(event.Payload, "reply_to"); {
		case payloadString(event.Payload, "ask_id") != "":
			// An ask's thread reaches the ask's followers (addFollowerRoutes).
		case replyTo != "":
			recipients, err := look.commentRecipients(replyTo)
			if err != nil {
				return err
			}
			if err := askTheClaim(); err != nil {
				return err
			}
			leave, err := readThreadLeave(event, look, d, readFailedMentions)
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
				leave, err := readThreadLeave(event, look, d, readFailedMentions)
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
		if commentID := payloadString(event.Payload, "id"); commentID != "" {
			leave, err := readThreadLeave(event, look, d, readFailedMentions)
			if err != nil {
				return err
			}
			author, found, err := look.rootCommentAuthor(commentID)
			if err != nil {
				return err
			}
			if found && author.Kind == "session" && leave.keeps(author.ID) {
				consider(author.ID, model.RecipientReasonAuthor)
			}
		}
	case "message.created", "message.answered", "message.edited", "message.deleted":
		if inReplyTo := payloadString(event.Payload, "in_reply_to"); inReplyTo != "" {
			if err := considerLoaded(look.messageAuthor(inReplyTo)); err != nil {
				return err
			}
		}
	case "subscription.removed", "ask.follower_added", "ask.follower_removed",
		"thread.follower_added", "thread.follower_removed":
		// The target is the unsubscribed, added, or removed session itself, carried directly
		// in the payload — there is no thread or ask to walk to find it.
		if sessionID := payloadString(event.Payload, "session_id"); sessionID != "" {
			consider(sessionID, model.RecipientReasonAuthor)
		}
	case "artifact.human_edited":
		if document := payloadString(event.Payload, "artifact_id"); document != "" {
			authors, err := look.documentAuthors(document)
			if err != nil {
				return err
			}
			addEach(authors, func(sessionID string) { consider(sessionID, model.RecipientReasonCredit) })
		}
	default:
		return nil
	}

	for _, chosen := range targets {
		d.addDirectSession(chosen.sessionID, "publish author route to", chosen.sessionID, chosen.reason)
	}
	return nil
}

// commentedDocument names the artifact a top-level comment is on: its anchor's for a comment on a
// passage (of an issue's document or a project artifact), otherwise the event's own artifact for a
// comment on a whole project artifact. The author lookup decides whether that artifact is a document.
func commentedDocument(event model.Event) string {
	document := ""
	if values, ok := event.Payload.(map[string]any); ok {
		document = payloadString(values["anchor"], "artifact_id")
	}
	if document == "" && event.ArtifactID != nil {
		document = *event.ArtifactID
	}
	return document
}

// Envelope is the envelope the outbox publishes event under and each subject it publishes it on
// for whoever follows its owner (ownerSubjects), slug naming the document of a document's event.
// A reader of the bus that must be handed what the outbox sends, the event store's tests
// (internal/dispatch/telemetry), builds both here rather than copy the outbox's rule. event is as
// the bus carries it: a Legion record (a type of model.RecordEventTypes) names the issue its
// payload names and that issue's project, which its row leaves null and readBatchSQL joins, so
// Envelope takes them off as the row holds them. A record that names no issue has no envelope, as
// a row whose issue the join cannot find has none.
// An unsubscribe request, a subscription.remove_requested without pending: true, goes out as
// subscription.removed, the form in which a session's program takes it.
func Envelope(event model.Event, slug string) (contracts.Envelope, []string, error) {
	event, _ = asPublished(event)
	var record *recordIssue
	if slices.Contains(model.RecordEventTypes, event.Type) {
		if event.IssueKey == nil {
			return contracts.Envelope{}, nil, fmt.Errorf("a %s names no issue, which its envelope carries", event.Type)
		}
		record = &recordIssue{key: *event.IssueKey, project: event.Project}
		event.IssueKey, event.Project = nil, ""
	}
	item, err := envelope(event, slug, record)
	if err != nil {
		return contracts.Envelope{}, nil, err
	}
	return item, ownerSubjects(event, item), nil
}

func asPublished(event model.Event) (published model.Event, asksUnfollow bool) {
	if event.Type != "subscription.remove_requested" || payloadBool(event.Payload, "pending") {
		return event, false
	}
	event.Type = "subscription.removed"
	return event, true
}

// ownerSubjects is each subject the outbox publishes event's envelope item on for whoever follows
// its owner, whatever its recipients: the envelope's own topic, and for an issue's event that
// names its project, the project's form of the issue's subject too. A row without a stored
// project still reaches its legacy issue topic.
func ownerSubjects(event model.Event, item contracts.Envelope) []string {
	if event.Type == model.ControllerFeedEventType {
		return nil
	}
	if event.Type == model.RoleUndeliveredEventType &&
		model.StoredPayloadString(event.Payload, "event_type") == model.ControllerFeedEventType {
		return nil
	}
	if event.IssueKey != nil && event.ArtifactID == nil && event.Project != "" {
		return []string{item.Topic, contracts.DispatchIssueSubject(event.Project, *event.IssueKey, event.Type)}
	}
	return []string{item.Topic}
}

var unpublishedFields = append(contracts.StoredOnlyFields(), "thread_logins")

func withoutUnpublished[V any](fields map[string]V) (kept map[string]V, changed bool) {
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
	if fields, object := payload.(map[string]any); object {
		if kept, changed := withoutUnpublished(fields); changed {
			return kept, nil
		}
		return payload, nil
	}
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

// envelope builds the bus envelope of one event. Its payload is the event with one field the
// event log does not hold: `quiet` (events.Quiet), whether the event carries nothing for a
// reader following its owner topic. A reader takes it as the whole answer, where `notify` says
// only whether the event wakes the route, so an agent's comment on an issue reaches the sessions
// that subscribed to that issue's topic.
//
// A Legion record row (record, from readBatchSQL; nil for every other row) goes out on the record
// family alone (contracts.DispatchRecordSubject), and the event it carries states the issue the
// record is about as issue_key and project, which its row leaves null because no issue owns it.
//
// Every destination the event reaches carries the event id and the dedupe key dispatch-<event
// id>, so a host handed one event on several subjects shows it once - except the copy of a new
// comment sent to a session whose mention failed, which carries that mention's dedupe key
// instead, whether that session is a destination of its own or the holder a role route reaches
// (decidePostIntentCopy).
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
	var topic string
	if record != nil {
		if !slices.Contains(model.RecordEventTypes, event.Type) {
			return contracts.Envelope{}, fmt.Errorf("a record row of type %s, which is no record type", event.Type)
		}
		topic = contracts.DispatchRecordSubject(record.project, record.key, event.Type)
	} else if event.ArtifactID != nil {
		if event.Project == "" || slug == "" {
			return contracts.Envelope{}, fmt.Errorf("document event requires project and slug")
		}
		topic = contracts.DispatchDocumentSubject(event.Project, slug, event.Type)
	} else if event.IssueKey != nil {
		topic = contracts.LegacyDispatchIssueSubject(*event.IssueKey, event.Type)
	} else if event.Project != "" {
		topic = contracts.DispatchProjectSubject(event.Project, event.Type)
	} else {
		return contracts.Envelope{}, fmt.Errorf("event requires an owner")
	}
	eventID := events.EnvelopeEventID(event.ID)
	item := contracts.Envelope{
		EventID:        eventID,
		Source:         "dispatch",
		SourceEventID:  fmt.Sprint(event.ID),
		Topic:          topic,
		DedupeKey:      eventID,
		IssuedAt:       event.CreatedAt.UnixMilli(),
		PayloadSummary: summary,
		Payload:        string(payload),
		TraceID:        eventID,
	}
	if event.Actor.Kind == "session" {
		item.SourceSession = event.Actor.ID
	}
	if event.Type == "ask.answered" || event.Type == "ask.resolved" {
		item.InReplyTo = payloadString(event.Payload, "id")
	}
	if event.Type == "comment.created" || event.Type == "comment.answered" {
		if replyTo := payloadString(event.Payload, "reply_to"); replyTo != "" {
			item.InReplyTo = replyTo
		}
		// An ask reply is correlated to the question, not the thread root.
		if askID := payloadString(event.Payload, "ask_id"); askID != "" {
			item.InReplyTo = askID
		}
	}
	if event.Type == "message.created" || event.Type == "message.answered" {
		// A message reply correlates to the original message so the recipient's
		// TOON renders "re: <message ref>" and the payload carries reply_body.
		if inReplyTo := payloadString(event.Payload, "in_reply_to"); inReplyTo != "" {
			item.InReplyTo = inReplyTo
		}
	}
	if strings.HasPrefix(event.Type, "ask.") {
		item.Urgency = payloadString(event.Payload, "urgency")
	}
	// An answered ask and an approved artifact are receipts: the event tells its reader what a
	// person decided, and there is nothing to send back. The envelope leaves the field out all
	// the same, as every other event type does, because a listener built before #2903 reads
	// expects_reply only as a string: the literal false fails its decode, and the frame is
	// acknowledged and dropped, so a Dispatch server rolled ahead of the listeners of its
	// deployment would lose every answered ask and approved artifact. What removes the
	// workaround: every listener of a deployment at or after #2903, after which these two types
	// carry contracts.ExpectsReplyNone again and say "nothing wanted back" out loud.
	return item, nil
}

// deliveryRankCutoverSummary names the one rule in the human-readable summary of each envelope
// the outbox publishes for a delivery-rank cutover event (payloadSummary).
const deliveryRankCutoverSummary = "delivery rank: one board order across projects"

func payloadSummary(event model.Event, slug string) string {
	if event.Type == model.ControllerFeedEventType {
		body := payloadString(event.Payload, "text")
		if payload, ok := event.Payload.(model.ControllerFeedEventPayload); ok {
			body = payload.Text
		}
		first, _, _ := strings.Cut(body, "\n")
		if first == "" {
			return contracts.DispatchPayloadSummary(event.Project, event.Type+":", "")
		}
		return contracts.DispatchPayloadSummary(event.Project, event.Type, first)
	}
	detail := ""
	_, undecoded := event.Payload.(model.UndecodedEventPayload)
	switch {
	case undecoded:
	case event.Type == "ask.answered":
		// The answer, not the question: it is the first thing the asker should read.
		detail = text.HeadRunes(askAnswerText(event.Payload), 120)
	case event.Type == "subscription.removed", event.Type == "ask.follower_added", event.Type == "ask.follower_removed",
		event.Type == "thread.follower_added", event.Type == "thread.follower_removed":
		detail = payloadString(event.Payload, "session_id")
	case event.Type == "issue.claimed", event.Type == "issue.released":
		// "claimed", "takeover", "forced", "released", or "closed": why the holder changed.
		detail = payloadString(event.Payload, "reason")
	case event.Type == "handoff.recorded":
		// The phase and version (a JSON number decodes to float64, which %v prints as 2), never a
		// body: the event carries none.
		values, _ := event.Payload.(map[string]any)
		detail = fmt.Sprintf("%v version %v", values["phase"], values["version"])
	case event.Type == "step.recorded":
		detail = stepSummary(event.Payload)
	case event.Type == "plan.recorded":
		// The run the plan is of and its source, with the owner's version where it has one. A
		// JSON number decodes to float64, which %v prints as 2.
		values, _ := event.Payload.(map[string]any)
		detail = fmt.Sprintf("generation %v %v", values["generation"], values["source"])
		if version, holds := values["version"]; holds && version != nil {
			detail += fmt.Sprintf(" version %v", version)
		}
	case strings.HasPrefix(event.Type, "ask."):
		detail = text.HeadRunes(payloadString(event.Payload, "question"), 120)
	case event.Type == "message.created", event.Type == "message.answered",
		event.Type == "message.edited", event.Type == "message.deleted":
		detail = payloadString(event.Payload, "body")
	case strings.HasPrefix(event.Type, "comment."), strings.HasPrefix(event.Type, "suggestion."):
		detail = payloadString(event.Payload, "body")
	case event.Type == "project.updated" && event.Actor.SameAs(model.DeliveryRankCutoverActor):
		// The delivery-rank cutover's event carries the project row as every project.updated does,
		// so its summary names the rule that changed (api.DeliveryRankCutover).
		detail = deliveryRankCutoverSummary
	}
	owner := ""
	if event.ArtifactID != nil {
		owner = event.Project + "/" + slug
	} else if event.IssueKey != nil {
		owner = *event.IssueKey
	}
	return contracts.DispatchPayloadSummary(owner, event.Type, detail)
}

// stepSummary is what a step.recorded's summary says of the run: its role and place, or its kind
// for a retro or a merge, which no plan places, and what this write moved of it: its start, or its
// result with the step a failed or stopped run returned its task to. A JSON number decodes to
// float64, which %v prints as 2. The names changed carries are workflowstore's attributes, which
// this package may not import; TestAStepSummaryReadsChangedAsTheStoreNamesIt holds them to it.
func stepSummary(payload any) string {
	values, _ := payload.(map[string]any)
	run := fmt.Sprintf("%v step %v", values["role"], values["step"])
	if kind, _ := values["kind"].(string); kind != "step" {
		run = kind
	}
	changed, _ := values["changed"].([]any)
	switch {
	case slices.Contains(changed, any("result")):
		run += fmt.Sprintf(" %v", values["result"])
		if back, holds := values["returned_to"]; holds && back != nil {
			run += fmt.Sprintf(", back to step %v", back)
		}
	case slices.Contains(changed, any("started_at")):
		run += " started"
	}
	return run
}

// payloadHasMentions reports whether a comment payload names a mention at all (mentions[]), as
// the batch decodes the payload from JSON: a comment that names none has no delivery intent and no
// attempt, so none is read for it (eventDestinations, failedMentionsOf).
func payloadHasMentions(payload any) bool {
	values, _ := payload.(map[string]any)
	mentions, _ := values["mentions"].([]any)
	return len(mentions) > 0
}

func carriesMentionIntents(event model.Event) bool {
	return (event.Type == "comment.created" || event.Type == "comment.edited") && payloadHasMentions(event.Payload)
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

func payloadString(payload any, key string) string {
	values, ok := payload.(map[string]any)
	if !ok {
		return ""
	}
	value, _ := values[key].(string)
	return value
}

func payloadBool(payload any, key string) bool {
	values, ok := payload.(map[string]any)
	if !ok {
		return false
	}
	value, _ := values[key].(bool)
	return value
}

func payloadStrings(payload any, key string) []string {
	values, _ := payload.(map[string]any)
	items, _ := values[key].([]any)
	found := make([]string, 0, len(items))
	for _, item := range items {
		if value, ok := item.(string); ok {
			found = append(found, value)
		}
	}
	return found
}

// askAnswerText is the answer an ask.answered event's payload carries, as its one line
// (model.AskAnswer.Line): the labels it selected, then its text. The payload's answer is read
// for those two fields alone, by the readers every payload field goes through (payloadStrings,
// payloadString), so a label that is no string and a text that is none read as absent, as a
// payload written before a field existed reads; Line reads an empty text as none.
func askAnswerText(payload any) string {
	values, _ := payload.(map[string]any)
	answer := values["answer"]
	written := payloadString(answer, "text")
	return model.AskAnswer{Selected: payloadStrings(answer, "selected"), Text: &written}.Line()
}
