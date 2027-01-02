package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/metrics"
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
	// Events wakes the outbox after every commit of an event, whichever process made it: cmd/dispatch
	// passes its listener hub's wake on events.EventsChannel. With nil, Broker alone wakes it, and no
	// event that another process commits does.
	Events <-chan struct{}
	// Listen dials the outbox's LISTEN connection (pglisten.Listener.Dial). cmd/dispatch uses
	// store.Pool.Dedicated with store.OutboxListenerApplicationName.
	Listen             func(ctx context.Context) (*pgx.Conn, error)
	RunRankOrders      func(context.Context, <-chan struct{})
	TaskPlanDependents func(context.Context, store.Queryer, []string) (map[string][]string, error)
	// RoleClaims and Sessions are where a role route's holder is resolved (roleresolution.ResolveHolder,
	// resolveRoleHolders), which writes to neither. cmd/dispatch passes one roleresolution.Buckets for
	// both, reading the role and session buckets on the connection the outbox publishes through
	// (Publisher), so the publisher hold's test of that connection covers these reads too. Where
	// Dispatch asks the role service who holds a role, RoleClaims reads on that service's own
	// connection, which the hold's test does not cover.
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
	KeptLanes KeptLaneReader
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

	OwnSubjectEvents func(ctx context.Context, events []model.Event) (map[int64]model.Event, error)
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
	holdDeadline func() time.Time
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

//carry:part outcomes.go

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
	if err := resolveDestinations(ctx, deps, events); err != nil {
		return batchResult{}, err
	}
	resolveRoleHolders(ctx, deps, events)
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

	changed := deps.Publisher.ConnectionChanged()
	window := deps.Publisher.WindowUntil(hold.Deadline)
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
					id: event.event.ID, state: owedAgain, owed: owedKeys(event, nil, nil), owedKnown: true, owedSeq: event.ownerSeq,
				})
				continue
			}
			if !result.fenced {
				endUntakenSends(ends, deps, holder, event)
			}
			event.outcome = deps.settleEvent(event, releaseUnacknowledged)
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
				if result.marks(holds) {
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

//carry:part outcomes.go

//carry:part destinations.go

//carry:part task_wake_targets.go

//carry:part destinations.go

//carry:part author_routes.go

//carry:part payloads.go

//carry:part author_routes.go

//carry:part payloads.go
