//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7347,dispatch://INFRA-7349
//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7347,dispatch://INFRA-7349
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	documentTopicPrefix = dispatchTopicPrefix + "document."
	mentionPendingDelay = 2 * time.Second
	// recordTimeout bounds the write of a batch's or a fallback pass's outcome (recordBatch,
	// recordFallbackCopies), which a stopping process still makes after its context has ended: one
	// statement, and before a batch's the read of the roles its mention receipts' sessions claimed
	// (sessionsInARole), each of which a healthy database answers in milliseconds, so a write that
	// takes longer is left undone, and the batch, or the row, is read again.
	recordTimeout = 5 * time.Second
	// claimTimeout bounds the fallback pass's claim (claimFallbackCopies), which runs outside the
	// pass's own context so that one ending mid-statement cannot leave its rows claimed for the
	// claim it took. It is one statement too, so it is given the bound its pass's write is given.
	claimTimeout = recordTimeout
)

type Publisher interface {
	WindowUntil(deadline func() time.Time) bus.Sender
	Connected() bool
	ConnectionChanged() <-chan struct{}
}

type Deps struct {
	// Store is what the outbox reads and records events through, and its pool is the one the
	// publisher hold is taken and renewed on. cmd/dispatch gives it a store on a pool of its own
	// (store.Pool.Outbox), so the requests queued on the shared pool never hold a publish or a
	// renewal back.
	Store     *store.Store
	Publisher Publisher
	// Broker wakes the outbox for every event this process commits.
	Broker *events.Broker
	// Listen dials the outbox's LISTEN connection (pglisten.Listener.Dial): cmd/dispatch passes
	// store.Pool.Listener.
	Listen func(ctx context.Context) (*pgx.Conn, error)
	// StoodBy runs each time a standby tries to take the publisher hold and finds it
	// held by another process. Nil calls nothing.
	StoodBy func()
	// RoleClaims and Sessions are where a role route's holder is resolved (roles.ResolveHolder,
	// resolveRoleHolders): role claims read from the role bucket and holders read from the
	// session bucket, neither of which the resolution writes to. cmd/dispatch passes one
	// roles.Buckets for both, reading on Publisher's connection.
	RoleClaims roles.ClaimStore
	Sessions   roles.SessionLookup
	// KeptLanes is where the handover behind a keep reads the role's kept lane and its drain
	// cursor, to tell whether the copy just kept is the one that lane's drain would hand over
	// next (handOverKept), and where the expiry pass reads the listeners' expiry notices, the
	// copies they name and the stream's identity (passKeptExpiries). cmd/dispatch passes the same
	// bus.Client it publishes through, whose grant covers those reads. A nil reader makes no
	// handover at all, as a nil role reader is errNoRoleReaders: the kept copy then waits for the
	// listener's next handover of the lane - the role's next claim, a keep, the registration that
	// makes a session holding the role live again or the claim route's refresh that does, or the
	// sweep (handOverKept) - which is what this package's tests that publish through a stand-in
	// with no stream behind it leave it to. A nil reader reads no notice either. New bounds each
	// of its calls at probeTimeout (boundedKeptLanes).
	KeptLanes KeptLaneReader
	// PostIssueMessage posts message, written by actor, a system actor, on the issue
	// message.IssueKey names, under the id message.ID, and answers the id of the message it
	// stored: the message that tells the issue's people which events a role did not take within
	// an hour's window, once each had ended undelivered (postUndeliveredNotes). A post made again
	// under one id writes no second message. cmd/dispatch passes the API server's own writer of an
	// issue message (api.Background.PostSystemMessage). A nil one posts nothing, and the windows
	// wait.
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
	// alerts on publish failures; a mention's fallback copy held so counts as a failure, reason
	// "holder".
	PublishFailures  *metrics.Counter
	RoleForwardsHeld *metrics.Counter
	// Metrics is the registry New registers the gauges of the fallback copies held behind an
	// earlier event on (heldCopies.register); nil registers none, as this package's tests run it.
	Metrics *metrics.Registry
	// Clock is the clock of these timers of the outbox (Outbox.clock): the retry timer its holder
	// arms to the earliest back-off of an unpublished event or of a held fallback copy
	// (Outbox.nextRetry), the one the intent pass beside it arms to the moment it is next due -
	// the earliest back-off of a delivery intent it can take, or the claim's lapse of an attempt
	// an older build left (Outbox.nextIntentPass) - the NATS-loss grace (natsLossGrace), the
	// standby's wait for the current hold to lapse, and the kept lanes' probes: the bound of each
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
	// held is the fallback copies this process's passes found waiting behind an earlier event of
	// their owner, which the gauges read and which logs one WARN for a copy held past
	// model.MentionCopyHeldWarnAfter. New makes it; a pass run with none - one by itself, as
	// this package's tests run it - counts and reports nothing.
	held *heldCopies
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

func (d Deps) intentStore() *store.Store {
	if d.IntentStore != nil {
		return d.IntentStore
	}
	return d.Store
}

func (d Deps) now() time.Time {
	if d.clock != nil {
		return d.clock()
	}
	return time.Now()
}

func (d Deps) log() *slog.Logger {
	if d.Logger == nil {
		return slog.Default()
	}
	return d.Logger
}

func (d Deps) countPublishFailure(reason string) {
	if d.PublishFailures == nil {
		return
	}
	d.PublishFailures.Inc([2]string{"reason", reason})
}

func (d Deps) countRoleForwardHeld(holderState string) {
	if d.RoleForwardsHeld == nil {
		return
	}
	d.RoleForwardsHeld.Inc([2]string{"holder_state", holderState})
}

type fence interface {
	Deadline() time.Time
}

func failedAnswer(err error) <-chan error {
	answer := make(chan error, 1)
	answer <- err
	return answer
}

func lostToContextEnd(ctx context.Context, err error) bool {
	return ctx.Err() != nil && errors.Is(err, ctx.Err())
}

// scanBatch reads a batch (readBatch) and publishes it (publishBatch): it resolves its events'
// destinations with the batch's followers, authors, recipients and mention deliveries read
// in the statements loadLookups makes and its role routes' holders read once per role
// (resolveRoleHolders), and sends it through one window (Publisher.WindowUntil) as
// chains: the sends of one owner's events to one destination key go one at a time, in id order,
// each once the one before it reached its destination or was refused for good, and each send of
// the owner to a key other than its topic family once the owner's earlier topic sends reached that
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
// counted, to be sent again on the reconnect's wake. A send NATS denied (bus.ErrPublishDenied), did
// not acknowledge on a connection still current (bus.ErrNotAcknowledged: no acknowledgement in
// time, no responders, no acknowledgement of a role forward's stored copy), a role route whose
// holder could not be resolved or is stale (roleForward), or a send that failed some other way
// backs its event off with the attempt counted and the error recorded. A batch with a send that
// failed for the connection either way then looks at the connection: a client that has
// reconnected since the batch began (its connection changed and it is connected again) releases
// the not-acknowledged events too and keeps the hold, since the resend follows on the
// reconnect's wake; otherwise a batch a keep of which answered that its handover's probe of the
// window's connection failed (errHandoverProbeFailed, handOverKept) takes that probe's answer and
// makes no second one, and every other batch probes its window's connection. A probe that fails -
// a silent cut on a connection still the window's, or a client not connected - reports NATS
// lost, which gives the publisher hold up (Outbox), and releases the not-acknowledged events
// rather than backing them off.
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
	pending, stopped, excluded, err := readBatch(ctx, deps)
	if err != nil {
		return batchResult{}, err
	}
	result, err := publishBatch(ctx, deps, hold, holder, pending, stopped)
	result.excluded = excluded
	return result, err
}

func publishBatch(ctx context.Context, deps Deps, hold fence, holder uuid.UUID, pending []pendingEvent, stopped bool) (batchResult, error) {
	result := batchResult{}
	events := make([]*batchEvent, len(pending))
	for index := range pending {
		delivered := publishedDestinationSet(pending[index].destinations)
		for subject := range pending[index].refused {
			delivered[subject] = struct{}{}
		}
		events[index] = &batchEvent{pendingEvent: pending[index], delivered: delivered}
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
	resolvedRoles, err := resolveDestinations(ctx, deps, events)
	if err != nil {
		return batchResult{}, err
	}
	resolveRoleHolders(ctx, deps, events, resolvedRoles)
	chains := planChains(events)

	changed := deps.Publisher.ConnectionChanged()
	window := deps.Publisher.WindowUntil(hold.Deadline)
	result.started = time.Now()
	settled := map[string]struct{}{}
	var recordErr error
	lostHold := false
	releasedEarly := false
	settleAndRecord := func(owned []*batchEvent, releaseUnacknowledged bool) (settlement, error) {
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
			event.outcome = deps.settleEvent(event, releaseUnacknowledged)
			event.outcome.owed, event.outcome.owedKnown, event.outcome.owedSeq = owedKeys(event, event.outcome.reached, event.outcome.refused), true, event.ownerSeq
			outcomes = append(outcomes, event.outcome)
			settled = append(settled, event)
			switch event.outcome.state {
			case published:
				done.published++
			case released:
				done.released = true
			}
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
		record, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		defer cancel()
		inARole, err := sessionsInARole(record, deps, settled)
		if err != nil {
			return done, fmt.Errorf("record the batch's outcome: %w", err)
		}
		reached := deliveredGraph(settled, inARole, time.Now())
		holds, err := recordBatch(record, deps, outcomes, holder, reached)
		done.holds = holds
		return done, err
	}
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
				return
			}
			delete(lanesHeld, owner)
			deps.lanes.releaseEarly(owner)
		}
	}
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

	connectionFailed := false
	var probeFailed error
	for _, event := range events {
		sent := false
		for _, send := range event.sends {
			switch {
			case send.fenced:
				result.fenced = true
			case send.connection:
				connectionFailed = true
				if probeFailed == nil && errors.Is(send.err, errHandoverProbeFailed) {
					probeFailed = send.err
				}
			}
			if send.sent() {
				sent = true
			}
		}
		if sent {
			if result.sent == 0 || event.event.ID < result.firstID {
				result.firstID = event.event.ID
			}
			result.lastID = max(result.lastID, event.event.ID)
			result.sent++
		}
	}
	releaseUnacknowledged := false
	if connectionFailed && !result.fenced && ctx.Err() == nil {
		switch {
		case connectionReplaced(changed) && deps.Publisher.Connected():
			slog.Info("dispatch outbox: the batch's connection was replaced, so the sends it failed are released for the resend on the new one")
			releaseUnacknowledged = true
		case probeFailed != nil:
			slog.Error("dispatch outbox: the batch's sends failed and its connection does not answer the probe a keep's handover made of it",
				"error", probeFailed)
			result.natsLost = true
			releaseUnacknowledged = true
		default:
			if err := window.Probe(probeTimeout); err != nil {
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

func connectionReplaced(changed <-chan struct{}) bool {
	select {
	case <-changed:
		return true
	default:
		return false
	}
}

type batchResult struct {
	sendable, sent, published int
	firstID, lastID           int64
	started                   time.Time
	blocked, fenced           bool
	natsLost                  bool
	excluded                  bool
}

type settlement struct {
	published       int
	released, holds bool
}

type outcomeState string

const (
	published outcomeState = "published"
	backedOff outcomeState = "backed_off"
	// blocked: the event reached what it could, and a destination of it waits on an earlier event
	// of its owner that has not reached it, or a copy of it was held back for a mention still
	// being sent - a mentioned session's own (destinations.leftToMention), or a role route's,
	// which waits for the mention its own key comes from (resolveRoleHolders) - or both. It
	// falls due when the earliest of its blockers does, and mentionPendingDelay after the record
	// at the latest when a copy waits on a mention, with no attempt counted, and its sends then
	// follow its blockers'. Nothing failed, and an attempt counts live for no longer than
	// model.DeliveryClaimLapse after its comment committed, whoever holds it - past that lease a
	// session's copy becomes a fallback row and the event publishes (publishFallbackCopies), and
	// the role's copy is kept or forwarded - so waiting on a mention cannot run the event to its
	// dead-letter count.
	blocked outcomeState = "blocked"
	// released: the event was not tried to the end, because NATS was unreachable, the
	// connection was replaced or the process is stopping, so it is due again at once, with no
	// attempt counted.
	released outcomeState = "released"
	// owedAgain: the event was not due, and the batch read its destinations only to hold its
	// owner's later events back (planChains); the record writes what it owes now (owed_keys) and
	// the owner's last_seq the batch read (owed_seq), and nothing of its schedule or its attempts.
	// A write since its last record - a route that moved, a follower added - already holds a
	// mention's copy, by moving the owner's last_seq past that record's owed_seq
	// (model.MentionCopyHolderSQL); this record ends that hold, naming the destination the event
	// gained, which then holds the copy as it holds the owner's later events.
	owedAgain outcomeState = "owed_again"
)

type outcome struct {
	id    int64
	state outcomeState
	// reached is every destination the batch reached, in the order of the event's destinations,
	// and refused every one NATS refused for good, with its error (sendState refused).
	reached []string
	refused []refusedDestination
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
}

func owedKeys(event *batchEvent, reached []string, refused []refusedDestination) []string {
	owed := []string{}
	if event.failure != nil {
		return owed
	}
	if event.incomplete {
		owed = append(owed, model.OwedAnySession)
	}
	for _, dest := range event.destinationsOf {
		if _, ok := event.delivered[dest.subject]; ok || slices.Contains(reached, dest.subject) {
			continue
		}
		if slices.ContainsFunc(refused, func(r refusedDestination) bool { return r.subject == dest.subject }) {
			continue
		}
		if dest.heldAsARow || (dest.forward != nil && dest.forward.skip != "") || event.skippedSubject(dest.subject) {
			continue
		}
		key := dest.key()
		switch {
		case dest.intent != nil:
			if role := intentRole(*dest.intent); role != "" {
				key = contracts.RoleTopicPrefix + role
			}
		case dest.role != "":
			key = dest.subject
		case key == ownerTopicKey:
			key = model.OwedTopicFamily
		}
		if !slices.Contains(owed, key) {
			owed = append(owed, key)
		}
	}
	return owed
}

type refusedDestination struct {
	subject string
	err     string
}

func (d Deps) settleEvent(event *batchEvent, releaseUnacknowledged bool) outcome {
	result := outcome{id: event.event.ID}
	if event.failure != nil {
		return d.backOff(result, event.pendingEvent, event.failureLog, event.failure)
	}
	for subject := range event.directRefusals {
		if event.refused[subject] != invalidDirectSubject {
			result.refused = append(result.refused, refusedDestination{subject: subject, err: invalidDirectSubject})
		}
	}
	var failures []error
	var holds []*roleForward
	if event.resolveErr != nil {
		failures = append(failures, event.resolveErr)
	}
	release := event.resolveLost
	waits := false
	blockers := slices.Clone(event.held)
	for _, send := range event.sends {
		switch send.state {
		case reached:
			result.reached = append(result.reached, send.dest.subject)
		case refused:
			result.refused = append(result.refused, refusedDestination{subject: send.dest.subject, err: send.err.Error()})
		case failed:
			if releaseUnacknowledged && send.connection {
				release = true
				continue
			}
			if hold := send.heldByHolder(); hold != nil {
				holds = append(holds, hold)
			}
			failures = append(failures, fmt.Errorf("%s %q: %w", send.dest.label, send.dest.id, send.err))
		case held:
			blockers = append(blockers, blocker{event: send.heldBy})
		case skipped:
		case waiting:
			waits = true
		default:
			release = true
		}
	}
	switch {
	case release:
		d.log().Info("dispatch outbox: event released", "event_id", event.event.ID, "error", errors.Join(failures...))
		result.state = released
		return result
	case len(failures) > 0:
		if len(holds) == len(failures) {
			return d.waitForHolders(result, event.pendingEvent, holds, errors.Join(failures...))
		}
		return d.backOff(result, event.pendingEvent, "dispatch outbox: publish event", errors.Join(failures...))
	case len(blockers) > 0 || event.mentionPending || waits:
		if len(blockers) > 0 {
			result = holdBack(result, blockers)
		} else {
			d.log().Debug("dispatch outbox: event waits on a mention's delivery", "event_id", event.event.ID)
			result.state = blocked
		}
		if (event.mentionPending || waits) && result.state == blocked && (result.delay == nil || mentionPendingDelay < *result.delay) {
			result.delay = new(mentionPendingDelay)
		}
		return result
	}
	result.state = published
	return result
}

func (d Deps) backOff(result outcome, item pendingEvent, what string, cause error) outcome {
	d.log().Error(what, "event_id", item.event.ID, "error", cause)
	return d.backOffAttempt(result, item, cause)
}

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

func (d Deps) backOffAttempt(result outcome, item pendingEvent, cause error) outcome {
	result.state = backedOff
	result.attempts = item.attempts + 1
	if result.attempts == retry.DeadLetterAttempts {
		d.log().Error("dispatch outbox: event reached dead-letter threshold", "event_id", item.event.ID, "attempts", result.attempts)
	}
	result.delay = new(retry.Delay(result.attempts))
	result.failure = cause.Error()
	return result
}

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
	owedSeqs := make([]int32, 0, len(outcomes))
	var reachedIDs []int64
	var reachedTopics []string
	var owedIDs []int64
	var owed []string
	var refusedIDs []int64
	var refusedSubjects, refusedErrors []string
	for _, result := range outcomes {
		ids = append(ids, result.id)
		states = append(states, string(result.state))
		var attempt *int32
		var failure *string
		if result.state == backedOff {
			attempt, failure = new(int32(result.attempts)), new(result.failure)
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
			reachedIDs = append(reachedIDs, result.id)
			reachedTopics = append(reachedTopics, topic)
		}
		owedKnown = append(owedKnown, result.owedKnown)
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
	}
	args := []any{publisherHold, holder, ids, states, attempts, delays, until, failures, reachedIDs, reachedTopics,
		owedKnown, owedIDs, owed, owedSeqs, refusedIDs, refusedSubjects, refusedErrors, invalidDirectSubject}
	arms, stored, err := graphstore.WriteArms(len(args)+1, reached.nodes, reached.tuples, reached.claims)
	if err != nil {
		return false, fmt.Errorf("record the batch's outcome: %w", err)
	}
	if arms != "" {
		arms = ",\n" + arms
	}
	args = append(args, stored...)
	var holds bool
	var recordedWarnings []int64
	if err := deps.lanes.statement(func() error {
		return deps.Store.Pool.QueryRow(ctx, `
		with event_record_hold as (
			select exists (
				select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now()
			) as mine
		), outcome as (
			select * from unnest($3::bigint[], $4::text[], $5::int[], $6::float8[], $7::timestamptz[], $8::text[], $11::bool[], $14::int[])
				as o(id, state, attempts, delay, until, failure, owed_known, owed_seq)
		), reached as (
			select id, array_agg(topic order by position) as topics
			from unnest($9::bigint[], $10::text[]) with ordinality as r(id, topic, position)
			group by id
		), owed as (
			select id, array_agg(key order by position) as keys
			from unnest($12::bigint[], $13::text[]) with ordinality as w(id, key, position)
			group by id
		), refused as (
			select id, jsonb_object_agg(subject, reason) as subjects, bool_or(reason = $18) as direct
			from unnest($15::bigint[], $16::text[], $17::text[]) as f(id, subject, reason)
			group by id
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
				published_at = case when o.state = 'published' then now() end,
				publish_error = case
					when o.state = 'published' then null
					when o.state = 'backed_off' and h.mine then o.failure
					else e.publish_error
				end,
				attempt_count = case when o.state = 'backed_off' and h.mine then o.attempts else e.attempt_count end,
				next_attempt_at = case
					when o.state = 'published' then null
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
			  and (o.state = 'published' or h.mine or r.id is not null or f.id is not null)
			  and (o.state <> 'owed_again' or e.owed_keys is distinct from coalesce(w.keys, '{}') or e.owed_seq is distinct from o.owed_seq)
			returning d.id as warning_id
		)`+arms+`
		select mine, (select array_agg(warning_id) from recorded where warning_id is not null) from event_record_hold
	`, args...).Scan(&holds, &recordedWarnings)
	}); err != nil {
		return false, fmt.Errorf("record the batch's outcome: %w", err)
	}
	for _, id := range recordedWarnings {
		deps.log().Warn("dispatch outbox: invalid direct session destination", "event_id", id)
	}
	return holds, nil
}

func resolveDestinations(ctx context.Context, deps Deps, events []*batchEvent) (map[string]roleResolution, error) {
	var resolvable []*batchEvent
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
		_, _ = eventDestinations(ctx, deps, event, want)
	}
	var found *lookups
	if err := deps.lanes.statement(func() error {
		var err error
		found, err = loadLookups(ctx, deps.Store.Pool, want)
		return err
	}); err != nil {
		return nil, err
	}
	resolved := resolveUnpinnedRoleMentions(ctx, deps, found.readings()...)
	for _, event := range resolvable {
		to, err := eventDestinations(ctx, deps, event, found)
		event.destinationsOf, event.mentionPending, event.resolveErr = to.list, to.mentionPending, err
		event.directRefusals = to.directRefusals
		event.resolveLost = lostToContextEnd(ctx, event.resolveErr)
		var unanswered *unansweredRecipients
		event.incomplete = errors.As(event.resolveErr, &unanswered)
	}
	return resolved, nil
}

type destinations struct {
	list           []destination
	seen           map[string]struct{}
	actions        []mentionAction
	delivered      map[string]struct{}
	mentions       mentionDeliveries
	mentionPending bool
	directRefusals map[string]struct{}
	// hasIntents is true when this event has delivery_intents rows committed for it (D4):
	// no mentionPending wait, no comment_fallback_copies row, no unnamedForwardBound wait;
	// non-intent copies of the comment go on their chain behind the intent and decide
	// skip/dedupeKey in sendChains. intentTargets are the targets of those intents - the
	// mentions this event carries - which that decision reads the attempts of, and no other
	// mention of the comment (decidePostIntentCopy). commentID is the id of the event's comment,
	// for a comment event that names a mention.
	hasIntents    bool
	intentTargets []string
	commentID     string
}

func (d *destinations) markPostIntentCopy(dest *destination) {
	if d.hasIntents && d.commentID != "" {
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
	if _, ok := d.mentions.held[dest.subject]; ok {
		return
	}
	d.seen[dest.subject] = struct{}{}
	d.list = append(d.list, dest)
}

func (d *destinations) addSession(sessionID, label, id string) {
	d.addDirectSession(sessionID, label, id, false)
}

func (d *destinations) addWorkingSession(sessionID, label, id string) {
	d.addDirectSession(sessionID, label, id, true)
}

const invalidDirectSubject = "session ID is not one literal NATS subject token"

func (d *destinations) addDirectSession(sessionID, label, id string, waitForLiveUnnamedMention bool) {
	if !native.ValidSubjectToken(sessionID) {
		if d.directRefusals == nil {
			d.directRefusals = make(map[string]struct{})
		}
		d.directRefusals[contracts.LegacyAgentSubject(sessionID)] = struct{}{}
		return
	}
	dest := destination{subject: contracts.LegacyAgentSubject(sessionID), label: label, id: id}
	if d.hasIntents && d.commentID != "" {
		d.markPostIntentCopy(&dest)
		d.addDestination(dest)
		return
	}
	hold := d.leftTo(d.mentions.holds(), sessionID, dest.subject, waitForLiveUnnamedMention)
	if hold == copyLeftToTheMention {
		return
	}
	dest.dedupeKey = d.mentions.fallbackKeys[sessionID]
	dest.waiting = hold == copyWaitsForAnUnnamedMention
	d.addDestination(dest)
}

func (d *destinations) mentionDecidesCopy(sessionID string) bool {
	if d.hasIntents {
		return slices.Contains(d.intentTargets, "session:"+sessionID)
	}
	return d.mentions.decidesCopyFor(sessionID)
}
func (d *destinations) addSessions(sessionIDs []string, label string) {
	for _, sessionID := range sessionIDs {
		d.addSession(sessionID, label, sessionID)
	}
}

func eventDestinations(ctx context.Context, deps Deps, item *batchEvent, look lookup) (*destinations, error) {
	var failed []mentionAction
	var failures []error
	for {
		selected, err := selectEventDestinations(item, look)
		performed := false
		comment := mentionComment{ctx: ctx, deps: deps, event: item.event, id: payloadString(item.event.Payload, "id")}
		for _, action := range selected.actions {
			repeated := false
			for _, prior := range failed {
				repeated = repeated || action.same(prior)
			}
			if repeated {
				continue
			}
			performed = true
			if action.state == mentionAbandoned {
				settled, settleErr := comment.settleAbandoned(action.outcomes.kind, action.key)
				if settleErr != nil {
					action.outcomes.states[action.key] = mentionSending
					failures, failed = append(failures, settleErr), append(failed, action)
					continue
				}
				action.outcomes.states[action.key] = settled
			} else {
				if holdErr := comment.holdFallbackCopy(action.outcomes.kind, action.key, action.destination); holdErr != nil {
					failures, failed = append(failures, holdErr), append(failed, action)
					continue
				}
				selected.mentions.held[action.destination] = struct{}{}
			}
		}
		if !performed {
			if len(failures) == 0 {
				return selected, err
			}
			return selected, errors.Join(err, errors.Join(failures...))
		}
	}
}

func selectEventDestinations(item *batchEvent, look lookup) (*destinations, error) {
	event := item.event
	d := &destinations{seen: map[string]struct{}{}, delivered: item.delivered}
	var err error
	targeted := (event.Type == "message.created" || event.Type == "message.answered") &&
		payloadString(event.Payload, "target") != ""
	var eventIntents []eventIntent
	if targeted || ((event.Type == "comment.created" || event.Type == "comment.edited") && payloadHasMentions(event.Payload)) {
		eventIntents = look.intentsOfEvent(event.ID)
	}
	d.hasIntents = len(eventIntents) > 0
	for _, ei := range eventIntents {
		if !slices.Contains(d.intentTargets, ei.intent.Target) {
			d.intentTargets = append(d.intentTargets, ei.intent.Target)
		}
	}
	if (event.Type == "comment.created" || (event.Type == "comment.edited" && d.hasIntents)) && payloadHasMentions(event.Payload) {
		commentID := payloadString(event.Payload, "id")
		d.commentID = commentID
		if !d.hasIntents {
			if d.mentions, err = look.mentionDeliveries(commentID); err != nil {
				return d, err
			}
		}
	}
	if _, collecting := look.(*wanted); !collecting {
		for _, subject := range ownerSubjects(event, item.item) {
			d.add(subject, "publish owner topic", subject)
		}
	}
	routing := item.routing
	for _, ei := range eventIntents {
		if ei.intent.Attempt != 1 || ei.intent.State != model.IntentPending || ei.waitingOnNewer {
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
	if event.Notify && !targeted {
		if d.hasIntents || !suppressesCurrentRoute(event.Payload, routing.route, d) {
			if err := addRoute(d, routing.route); err != nil {
				return d, err
			}
		}
		addClaimantRoute(event, routing.claimant, d)
		if err := addPrimaryDocumentAuthors(event, routing, look, d); err != nil {
			return d, err
		}
		if err := addAuthorRoutes(event, routing, look, d); err != nil {
			return d, err
		}
	}
	if err := addFollowerRoutes(event, look, d); err != nil {
		return d, err
	}
	addAnswerParties(event, d)
	addPreviousClaimant(event, d)
	return d, nil
}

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
		d.addRole(parsed.ID, "publish route", *route)
	case "session":
		d.addWorkingSession(parsed.ID, "publish route", *route)
	default:
		return fmt.Errorf("unsupported route %q", *route)
	}
	return nil
}

func (d *destinations) addRole(role, label, id string) {
	dest := destination{
		subject: contracts.RoleTopicPrefix + role, label: label, id: id,
		role: role, mentionKeys: d.mentions.fallbackKeys, settledKeys: d.mentions.settledKeys,
		mentionStates: d.mentions.holds(), liveMention: d.mentions.anyLive(),
	}
	d.markPostIntentCopy(&dest)
	d.addDestination(dest)
}

func addClaimantRoute(event model.Event, claimant string, d *destinations) {
	if !takesClaimantRoute(event, claimant) {
		return
	}
	d.addWorkingSession(claimant, "publish claimant route to", claimant)
}

func addPreviousClaimant(event model.Event, d *destinations) {
	if event.Type != "issue.claimed" && event.Type != "issue.released" {
		return
	}
	sessionID := payloadPreviousClaimSession(event.Payload)
	if sessionID == "" || event.Actor.SameAs(model.Actor{Kind: "session", ID: sessionID}) {
		return
	}
	d.addSessions([]string{sessionID}, "publish claim change to")
}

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
	d.addSessions(sessionIDs, "publish follower route to")
	return nil
}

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
			d.addSessions([]string{route.ID}, "publish answer party route to")
		case "role":
			d.addRole(route.ID, "publish answer party route to", target)
		}
	}
}

func addPrimaryDocumentAuthors(event model.Event, routing routing, look lookup, d *destinations) error {
	if !takesPrimaryAuthors(event, routing) {
		return nil
	}
	authors, err := look.primaryDocumentAuthors(*event.IssueKey)
	if err != nil {
		return err
	}
	leave, err := readThreadLeave(event, look, d, func() (map[string]string, error) {
		return failedMentionsOf(event, look, d)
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
	d.addSessions(targets, "publish primary document author route to")
	return nil
}

func failedMentionsOf(event model.Event, look lookup, d *destinations) (map[string]string, error) {
	switch {
	case event.Type == "comment.created":
		return d.mentions.fallbackKeys, nil
	case event.Type == "comment.edited" && payloadHasMentions(event.Payload):
		return look.mentionFallbackKeys(payloadString(event.Payload, "id"))
	}
	return nil, nil
}

func eventThread(event model.Event) string {
	if payloadString(event.Payload, "ask_id") != "" {
		return ""
	}
	if replyTo := payloadString(event.Payload, "reply_to"); replyTo != "" {
		return replyTo
	}
	switch event.Type {
	case "comment.edited", "comment.deleted", "comment.resolved", "comment.reopened":
		return payloadString(event.Payload, "id")
	}
	return ""
}

type threadLeave struct {
	left           map[string]bool
	failedMentions map[string]string
	// dests is the destination build the leave was read for, whose mention rule says whether a
	// mention of the comment decides a session's copy (destinations.mentionDecidesCopy). It is
	// nil only on the zero value, an event of no thread, which leaves nobody out.
	dests *destinations
}

func (leave threadLeave) keeps(sessionID string) bool {
	if !leave.left[sessionID] {
		return true
	}
	_, failed := leave.failedMentions[sessionID]
	return failed || leave.dests.mentionDecidesCopy(sessionID)
}

func readThreadLeave(event model.Event, look lookup, d *destinations, failed func() (map[string]string, error)) (threadLeave, error) {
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

func addAuthorRoutes(event model.Event, routing routing, look lookup, d *destinations) error {
	filter := newRecipientFilter(event)
	var claimed bool
	var failedMentions map[string]string
	var targets []string
	consider := func(sessionID string) {
		if filter.keep(sessionID) {
			targets = append(targets, sessionID)
		}
	}
	considerLoaded := func(author model.Actor, found bool, err error) error {
		if err != nil {
			return err
		}
		if found && author.Kind == "session" {
			consider(author.ID)
		}
		return nil
	}
	var mentionsRead bool
	readFailedMentions := func() (map[string]string, error) {
		if !mentionsRead {
			keys, err := failedMentionsOf(event, look, d)
			if err != nil {
				return nil, err
			}
			failedMentions, mentionsRead = keys, true
		}
		return failedMentions, nil
	}
	askTheClaim := func() error {
		claimed = takesClaimantRoute(event, routing.claimant)
		if !claimed {
			return nil
		}
		_, err := readFailedMentions()
		return err
	}
	mentionDecides := func(sessionID string) bool {
		_, failed := failedMentions[sessionID]
		return failed || d.mentionDecidesCopy(sessionID)
	}
	considerCredit := func(sessionID string) {
		if claimed && !mentionDecides(sessionID) {
			return
		}
		consider(sessionID)
	}
	addEach := func(sessionIDs []string, add func(string)) {
		for _, sessionID := range sessionIDs {
			add(sessionID)
		}
	}

	switch event.Type {
	case "comment.created", "comment.edited", "comment.deleted":
		switch replyTo := payloadString(event.Payload, "reply_to"); {
		case payloadString(event.Payload, "ask_id") != "":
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
			for _, recipient := range recipients {
				switch {
				case !leave.keeps(recipient.sessionID):
				case recipient.fromThread:
					consider(recipient.sessionID)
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
				consider(author.ID)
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
		if sessionID := payloadString(event.Payload, "session_id"); sessionID != "" {
			consider(sessionID)
		}
	case "artifact.human_edited":
		if document := payloadString(event.Payload, "artifact_id"); document != "" {
			authors, err := look.documentAuthors(document)
			if err != nil {
				return err
			}
			addEach(authors, consider)
		}
	default:
		return nil
	}

	d.addSessions(targets, "publish author route to")
	return nil
}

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

func publishedDestinationSet(subjects []string) map[string]struct{} {
	delivered := make(map[string]struct{}, len(subjects))
	for _, subject := range subjects {
		delivered[subject] = struct{}{}
	}
	return delivered
}

func Envelope(event model.Event, slug string) (contracts.Envelope, []string, error) {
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

func ownerSubjects(event model.Event, item contracts.Envelope) []string {
	if event.IssueKey != nil && event.ArtifactID == nil && event.Project != "" {
		return []string{item.Topic, contracts.DispatchIssueSubject(event.Project, *event.IssueKey, event.Type)}
	}
	return []string{item.Topic}
}

func envelope(event model.Event, slug string, record *recordIssue) (contracts.Envelope, error) {
	carried := event
	if record != nil {
		carried.IssueKey, carried.Project = &record.key, record.project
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
		topic = documentTopicPrefix + event.Project + "." + slug + "." + event.Type
	} else if event.IssueKey != nil {
		topic = contracts.LegacyDispatchIssueSubject(*event.IssueKey, event.Type)
	} else if event.Project != "" {
		topic = dispatchTopicPrefix + "project." + event.Project + "." + event.Type
	} else {
		return contracts.Envelope{}, fmt.Errorf("event requires an owner")
	}
	eventID := fmt.Sprintf("dispatch-%d", event.ID)
	item := contracts.Envelope{
		EventID:        eventID,
		Source:         "dispatch",
		SourceEventID:  fmt.Sprint(event.ID),
		Topic:          topic,
		DedupeKey:      eventID,
		IssuedAt:       event.CreatedAt.UnixMilli(),
		PayloadSummary: payloadSummary(carried, slug),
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
		if askID := payloadString(event.Payload, "ask_id"); askID != "" {
			item.InReplyTo = askID
		}
	}
	if event.Type == "message.created" || event.Type == "message.answered" {
		if inReplyTo := payloadString(event.Payload, "in_reply_to"); inReplyTo != "" {
			item.InReplyTo = inReplyTo
		}
	}
	if strings.HasPrefix(event.Type, "ask.") {
		item.Urgency = payloadString(event.Payload, "urgency")
	}
	return item, nil
}

const deliveryRankCutoverSummary = "delivery rank: one board order across projects"

func payloadSummary(event model.Event, slug string) string {
	detail := ""
	switch {
	case event.Type == "ask.answered":
		detail = text.HeadRunes(askAnswerText(event.Payload), 120)
	case event.Type == "subscription.removed", event.Type == "ask.follower_added", event.Type == "ask.follower_removed",
		event.Type == "thread.follower_added", event.Type == "thread.follower_removed":
		detail = payloadString(event.Payload, "session_id")
	case event.Type == "issue.claimed", event.Type == "issue.released":
		detail = payloadString(event.Payload, "reason")
	case event.Type == "handoff.recorded":
		values, _ := event.Payload.(map[string]any)
		detail = fmt.Sprintf("%v version %v", values["phase"], values["version"])
	case event.Type == "step.recorded":
		detail = stepSummary(event.Payload)
	case event.Type == "plan.recorded":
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

func askAnswerText(payload any) string {
	values, _ := payload.(map[string]any)
	answer := values["answer"]
	written := payloadString(answer, "text")
	return model.AskAnswer{Selected: payloadStrings(answer, "selected"), Text: &written}.Line()
}
