package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/roleframe"
)

// errHandoverProbeFailed is in the answer of a keep whose handover failed and whose probe of the
// keep's connection then failed too (handOverKept), beside the probe's own error, which wraps
// bus.ErrUnavailable. It says that the connection was probed already, and found not answering: a
// batch a send of which answered it gives the hold up for NATS lost without a second probe of the
// same connection (publishBatch).
var errHandoverProbeFailed = errors.New("the probe after the failed handover found its NATS connection not answering")

var errHandoverCut = errors.New("cut short")

// handOverKept hands the copy just kept on role's kept lane to the session holding the role now,
// when one claimed it while the keep was in flight and that copy is the one the role's drain
// would hand over next.
//
// The batch resolves a role's holder as it opens (resolveRoleHolders) and publishes the keep at
// its end (sendChains), and a claim that lands between the two leaves the copy on a lane with a
// live holder and nothing draining it: that claim's own drain read the lane before the copy was
// on it and ended (cmd/listener/role_keep.go, drainKeptRole), and nothing walks it again until
// the listener's sweep, up to its interval later (startKeptRoleSweep), while the issue's next
// event resolves that holder live and is forwarded straight to it. The holder
// would be handed event N + 1 minutes before event N. The listener closes the same race at its
// own keep, by starting a handover after every one of them (keepForNextHolder); the outbox is
// that lane's second writer and has no drain of its own, so it reads the claim and that lane
// again - it holds the role readers already - and forwards the copy itself, under the id the
// drain's forward of it would carry (bus.ForwardMsgID of the key contracts.RoleForwardDedupeKey
// names for that holder and the holder's agent subject, which is what roleForward.msgID in
// cmd/listener/role_lane.go makes of a Dispatch envelope). Whichever of the two copies arrives
// second is collapsed by the stream's duplicate window and by the holder's own
// dedupe key, so the holder takes exactly one, in order, without waiting for the sweep. It needs
// no NATS grant the outbox does not hold, no change to the lane's cursor and no second publisher.
//
// The reads are deps.KeptLanes, on the outbox's reply path in cmd/dispatch: a Deps with none makes no
// handover at all, and its kept copy waits for the listener's next handover of the lane - the
// role's next claim, a keep, the registration that makes a session holding the role live again
// or the claim route's refresh that does (subscribeHandler, roleSetHandler, cmd/listener/api.go),
// or the sweep - as a Deps with no role reader resolves no holder (errNoRoleReaders).
//
// The resolution is made first and is the route's own (resolveRole, forwardOf), so a holder that
// is the event's actor, one that has stopped heartbeating, a claim that lapsed again and a role
// still unclaimed are each read here as they are read there, and none of them is forwarded to:
// the copy waits on the lane for the listener's next handover of it, as it did before the
// handover, nothing is logged for it, and nothing is recorded as handed over, so the batch's next
// copy of that role finds this one in front of it and declines, as it should. A copy is kept only
// for a role no live holder can take, so most keeps end on that one claim read, and a claim whose
// holder is gone is released here as the route's own resolution releases it.
//
// The copy stays on the lane as it is and no cursor is written for it: the cursor and the drain
// stay the authority for a holder that claims later, which is why what this batch's own handovers
// delivered, and to which holder, is recorded (handed, keptHandovers, whose doc holds why).
//
// The handover is made before the keep's answer rather than beside it, so that the holder's later
// events - which the batch after this one forwards to it, once this owner is
// settled and given back (publishBatch, lanes) - follow it, which a handover of its own would
// race. What it costs every acknowledged keep is the role's claim read; a session read, the
// lane's reads and a forward follow only for a keep whose role a session claimed meanwhile.
// A keep is keyed on the old form of its role topic, no holder being known when the batch planned
// its chains (destination.key), so an event of the same owner that this batch sends to that session
// on a key of its own - an author or follower route among them - races the handover as any two keys of one
// owner do; before it, the kept copy waited for the sweep and lost to every such event.
//
// A read that failed - the lane, its cursor, the claim or the holder's session - ends the
// handover, and so does a forward that failed; a read this process's own stop cancelled is not one
// of them (lostToContextEnd), the batch saying that itself, and neither is a slice of the walk to
// the copy that crossed a message within keptHandoverBound. Each read is bounded at 2 s - the lane's
// cursor and each slice at probeTimeout (boundedKeptLanes, which New puts in front of
// Deps.KeptLanes), the claim and the session at readTimeout in internal/roles - and the forward at
// its acknowledgement window, roleForwardAckTimeout. Such a failure, while
// the batch's ctx stands, is followed by a probe of sender's connection (bus.Sender.Probe,
// probeTimeout), because a silence fails the read at its bound and sends no connection event: the
// keep would answer reached, and the chain would send its next send - another keep of the role -
// into the silence, waiting out that send's acknowledgement before the batch probes and gives the
// hold up, past the take-over (TestAnOutboxThatLosesNATSInAKeepsHandoverGivesThePublisherToTheOther).
// A probe that fails is logged at Error and answers the keep with an error wrapping
// errHandoverProbeFailed and the probe's own error, and so bus.ErrUnavailable: the batch settles
// the send lost and makes no further send, and gives the hold up for NATS lost with no second
// probe of that connection, unless its client has reconnected since it began (sendChains,
// publishBatch), counting the send failed (countPublishFailure), which it is to everyone reading
// the outage. The copy is on the lane all the same, as the stream acknowledged it, and the
// released event is sent again by the next scan: kept again under the same message id, which the
// stream holds once, or forwarded to a holder that claimed the role meanwhile under the id every
// forward of that copy to that holder carries, which the stream and the holder each take once. A
// keep of the expiry pass answered so is a send that found NATS unavailable (judgeSend): its row
// is released after retry.BaseDelay and kept again under the same id.
//
// A handover that ctx's end cut, at a read, at its forward or while its probe ran, answers that end,
// and one whose forward the window refused, past the hold's deadline or behind a shut reply path,
// answers that refusal (bus.ErrWindowDeadline, bus.ErrReplyPathShut). The batch settles such a keep
// lost and releases its event, which the next scan sends again before the owner's next one, as it
// does after a probe that failed. The error never wraps bus.ErrUnsent: the keep itself was stored.
//
// A probe that answers is logged at Warn, and nothing follows it: the route was reached when the
// stream acknowledged the keep, so the event is published and nothing retries the handover, and it
// is not counted among the destinations a publish did not reach (countPublishFailure), which are
// the ones the outbox then sends again. What it costs is this issue's order at that holder: the
// copy reaches it only at the listener's next handover of the lane - the role's next claim, a keep,
// the registration that makes the holder live again or the claim route's refresh that does, or the
// sweep, up to its interval later - behind every event the holder takes meanwhile.
//
// The forward carries the time of the keep itself (contracts.Envelope.KeptAt), as the drain's
// forward of a copy carries the time its message was first kept (the copy's store time, or a
// takeover's copy's first keep, bus.Keep.Since), so a holder can judge the message's
// age however it was reached. It is the copy the holder sees: every holder is reached through the
// stream, which collapses the two forwards into whichever arrives first, and that is this one
// unless a drain that read the cursor before this handover reaches the holder ahead of it.
// A keep the outbox retried stamps the retry's own time, the stream having kept the copy the
// first publish stored.
func handOverKept(ctx context.Context, deps Deps, sender bus.Sender, kept *roleForward, item contracts.Envelope, keptAt time.Time, handed *keptHandovers) (busAnswer <-chan error, err error) {
	role := kept.keptFor
	busAnswer, err = handOverKeptCopy(ctx, deps, sender, kept, item, keptAt, handed)
	if err == nil {
		return busAnswer, nil
	}
	const cut = "hand role %s's kept copy of %s over, %w: %w (%v)"
	for _, refusal := range []error{bus.ErrWindowDeadline, bus.ErrReplyPathShut} {
		if errors.Is(err, refusal) {
			return nil, fmt.Errorf(cut, role, item.EventID, errHandoverCut, refusal, err)
		}
	}
	if ctx.Err() == nil {
		if probeErr := sender.Probe(probeTimeout); probeErr != nil {
			slog.Error("dispatch outbox: the copy kept for a role was not handed to the holder that claimed it, and the outbox's NATS connection does not answer",
				"role", role, "event_id", item.EventID, "error", err, "probe_error", probeErr)
			return nil, fmt.Errorf("hand role %s's kept copy of %s over: %w: %w", role, item.EventID, errHandoverProbeFailed, probeErr)
		}
	}
	if ended := ctx.Err(); ended != nil {
		return nil, fmt.Errorf(cut, role, item.EventID, errHandoverCut, ended, err)
	}
	slog.Warn("dispatch outbox: the copy kept for a role was not handed to the holder that claimed it",
		"role", role, "event_id", item.EventID, "error", err)
	return nil, nil
}

// keptHandoverBound is short because a batch stays open for its handovers, and once an event of
// another batch is blocked, no owner's events are read until every open batch has ended. A copy that
// it leaves waits for the listener's walk of the lane.
const keptHandoverBound = 5 * time.Second

const _ = uint64(bus.KeptCopyMargin - batchSize*(dispatchenvoy.CallWindow+bus.KeptCopyStoreWait+roleForwardAckTimeout+probeTimeout) - keptHandoverBound - 2*recordTimeout)

// handOverKeptCopy is the handover's reads and its forward, whose failure handOverKept judges:
// one judgement for all of them, since what each costs the copy is the same and the batch's own
// stop quiets them alike (lostToContextEnd). Nothing to hand over is no failure: a role no live
// holder can take, a lane another copy leads, a Deps with no lane reader and a role with no reading
// time left in this batch each come back nil with nothing sent. The last is logged at Warn, once for
// each role of the batch.
//
// The holder is resolved before the lane is read, because what this batch has already handed over
// counts only for the holder it reached (keptHandovers.handedTo), and because a keep is made for
// a role no live holder can take: the resolution that still finds none ends the handover on one
// claim read rather than on the lane's.
func handOverKeptCopy(ctx context.Context, deps Deps, sender bus.Sender, kept *roleForward, item contracts.Envelope, keptAt time.Time, handed *keptHandovers) (busAnswer <-chan error, err error) {
	role := kept.keptFor
	if deps.KeptLanes == nil {
		return nil, nil
	}
	left, searched := handed.left(role)
	if left <= 0 {
		if handed.firstLate(role) {
			slog.Warn("dispatch outbox: the batch's time to read this role's kept lane is used up, so its copies are left to the listener's sweep",
				"role", role, "event_id", item.EventID, "bound", keptHandoverBound)
		}
		return nil, nil
	}
	reads, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	began := time.Now()
	handover, seq, searched, err := leadingKeptCopy(reads, deps, kept.project, role, item, handed, searched)
	handed.read(role, time.Since(began), searched)
	if err != nil || handover == nil {
		return nil, err
	}
	suppressed, err := routineRoleCopyToController(reads, deps, handover.holder, item)
	if err != nil || suppressed {
		return nil, err
	}
	stamped := keptAt.UnixMilli()
	item.KeptAt = &stamped
	if err := <-handover.forwardWithin(reads, deps, sender, item); err != nil {
		return nil, fmt.Errorf("forward role %s's kept copy of %s to %s: %w", role, item.EventID, handover.holder, err)
	}
	handed.handed(role, handover.holder, seq, isKeptDeliberate(item))
	return handover.busAnswer, nil
}

func routineRoleCopyToController(ctx context.Context, deps Deps, holder string, item contracts.Envelope) (bool, error) {
	if holder == "" || !ordinaryOutboxDelivery(item) {
		return false, nil
	}
	controllers := readControllerRecipients(ctx, deps)
	_, controller := controllers.holders[holder]
	return controller, controllers.unread
}

func leadingKeptCopy(ctx context.Context, deps Deps, project, role string, item contracts.Envelope, handed *keptHandovers, searched bus.KeptSearch) (*roleForward, uint64, bus.KeptSearch, error) {
	for {
		resolution, err := resolveRole(ctx, deps, role)
		if err != nil {
			return nil, 0, searched, fmt.Errorf("resolve the holder of role %s, which a copy was just kept for: %w", role, err)
		}
		handover := forwardOf(project, role, item, resolution, nil, time.Now())
		if handover.keptFor != "" || handover.skip != "" || handover.err != nil {
			return nil, 0, searched, nil
		}
		leads, seq, crossed, err := keptCopyLeadsTheLane(ctx, deps.KeptLanes, role, item, handed.handedTo(role, handover.holder), searched)
		further := crossed.Through != searched.Through
		searched = crossed
		switch {
		case err != nil && further && ctx.Err() == nil:
			continue
		case err != nil || !leads:
			return nil, 0, searched, err
		}
		return handover, seq, searched, nil
	}
}

// keptHandovers is what one batch's own handovers have taken off the kept lanes it writes: per
// role, the holder this batch last forwarded a copy of that role to with a handover of its own,
// and that copy's stream sequence (handOverKept). A handover writes no cursor and leaves its
// copy on the lane, so without this record that copy still leads the lane and the batch's next
// copy of the same role - the second event of one issue, sent in turn on the chain keyed on the old
// form of the role topic - would find it in front of itself and decline, and wait for the listener's
// sweep behind a copy this batch had already delivered to that holder (keptCopyLeadsTheLane).
//
// The holder is part of the record because the record stands for "this holder already has
// everything up to here", which is false for any other: a role whose claim changed hands between
// two of this batch's keeps resolves a holder that was handed none of those copies, and reading
// the lane from past them would hand it the later copy while the earlier ones are still on the
// lane for its own drain to send - the holder would take the issue's later event first. Only the
// record of the holder a handover resolves now is read (handedTo); for any other it is the drain
// cursor alone that says what leads the lane, which is what the lane said before this record
// existed.
//
// It is made in sendChains for a batch, and in the expiry pass for its own keeps, and dropped with
// the batch or pass that made it, because what it records is what this batch delivered with no
// cursor behind it: the batch after this one resolves the role's holder live and forwards to it
// with no keep at all, and a drain's cursor is the authority again for whatever is left on the
// lane.
//
// It also holds how long this batch's reads of a role's lane took and how far they got: all of a
// role's handovers in one batch share keptHandoverBound, and each goes on where the one before
// stopped. Each role has that time for itself, so that one role's slow reads leave no other role's
// copy behind, and only reads count, so that a forward that waits for its acknowledgement leaves the
// role's next copy its time. A keep past that bound is left to the listener. The keeps before it can
// have used the time up with no failure, so the first such keep of a role says so (firstLate).
//
// In a batch the keeps of one role sit on one chain and are sent in turn. The expiry pass starts its
// own side by side. The handover behind each keep runs on a goroutine of its own (roleForward.keep),
// so every read and write of the map takes the mutex.
type keptHandovers struct {
	mu    sync.Mutex
	after map[string]keptHandover
}

type keptHandover struct {
	holder     string
	sequence   uint64
	deliberate uint64
	reading    time.Duration
	searched   bus.KeptSearch
	late       bool
}

func newKeptHandovers() *keptHandovers {
	return &keptHandovers{after: map[string]keptHandover{}}
}

func (h *keptHandovers) left(role string) (time.Duration, bus.KeptSearch) {
	h.mu.Lock()
	defer h.mu.Unlock()
	record := h.after[role]
	return keptHandoverBound - record.reading, record.searched
}

func (h *keptHandovers) read(role string, took time.Duration, searched bus.KeptSearch) {
	h.mu.Lock()
	defer h.mu.Unlock()
	record := h.after[role]
	record.reading += took
	record.searched = searched
	h.after[role] = record
}

func (h *keptHandovers) firstLate(role string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	record := h.after[role]
	first := !record.late
	record.late = true
	h.after[role] = record
	return first
}

// handedTo is the lane sequences of the last copies of role this batch handed to holder itself, a
// deliberate copy's apart, zero while it has handed that holder none, which is where
// keptCopyLeadsTheLane reads the lane from when the role's drain cursor stands no further on. A
// record of another holder answers zero: the copies it covers are ones this holder has not been
// sent, and they lead the lane for it.
func (h *keptHandovers) handedTo(role, holder string) keptHandover {
	h.mu.Lock()
	defer h.mu.Unlock()
	if record := h.after[role]; record.holder == holder {
		return record
	}
	return keptHandover{}
}

func (h *keptHandovers) handed(role, holder string, seq uint64, deliberate bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	record := h.after[role]
	if record.holder != holder {
		record.holder, record.sequence, record.deliberate = holder, 0, 0
	}
	if deliberate {
		record.deliberate = max(record.deliberate, seq)
	} else {
		record.sequence = max(record.sequence, seq)
	}
	h.after[role] = record
}

// KeptLaneReader reads a role's kept lane and its drain cursor, and the stream's identity: the one
// capability beyond publishing that the handover behind a keep needs (handOverKept,
// keptCopyLeadsTheLane), and the expiry pass's reads of the listeners' notices and of the copies
// they name (readKeptExpiries, noticedCopy). The cursor read is the one the listener's own
// pass over a lane makes as well (cmd/listener/role_keep.go, readKeptLaneHead), so the two writers
// of a lane decode one body one way. The handover reads the claimed source and
// walks from the cursor to the first unfinished copy that can hold this send.
// bus.Client answers the lane and cursor reads over the
// stored-message API, and the lane's message count and the identity with a stream info, both of
// which the outbox's own grant covers (natsgrant.Dispatch). cmd/dispatch passes the bus.ReplyPath,
// which answers them so on the outbox's own connection.
type KeptLaneReader interface {
	NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error)
	NextKeptMessage(ctx context.Context, subject string, after uint64, searched bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error)
	// ReadKeptRoleCursor is role's drain cursor as the stream holds it, the zero cursor for a
	// lane no walk has written one for (bus.Client.ReadKeptRoleCursor).
	ReadKeptRoleCursor(ctx context.Context, role string) (bus.StoredKeptRoleCursor, error)
	ReadKeptClaim(ctx context.Context, cursor bus.StoredKeptRoleCursor) (bus.StoredMessage, error)
	ReadKeptPredecessors(ctx context.Context, after uint64, candidate bus.StoredMessage) ([]bus.StoredMessage, error)
	// StreamID is the stream's identity (bus.StreamIDMetadataKey), and bus.ErrNoStreamID for a
	// stream that carries none (bus.Client.StreamID): what tells the expiry notices' cursor to
	// start again in a stream created again since it was written (keptExpiryStart).
	StreamID(ctx context.Context) (string, error)
	StoredMessageAt(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error)
}

// boundedKeptLanes is the outbox's kept-lane reader: New puts it in front of Deps.KeptLanes, so
// every read the outbox makes through that reader - the expiry pass's, and the handover's behind a
// keep, a scan batch's or a pass's (handOverKept) - runs under a deadline of probeTimeout within
// its caller's ctx. The wrapper reads the outbox's clock for each call and shows a deadline to
// nats.go even when the clock's own context has none. With no bus window clock, the stored-message
// flush still waits out its deadline rather than stopping on cancellation (bus confirmFlushed).
// Without a bound on the call, that deadline would default to storedMessageWait (10 s). The
// role and session buckets need no such bound, since each of their reads honours ctx and is
// bounded at readTimeout in internal/roles, and nor does a keep, whose answer a pass reads within
// its ctx (awaitAnswer).
type boundedKeptLanes struct {
	reader KeptLaneReader
	clock  *timerClock
}

func (b boundedKeptLanes) NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
	ctx, cancel := clock.WithShownTimeout(*b.clock, ctx, probeTimeout)
	defer cancel()
	return b.reader.NextStoredMessage(ctx, subject, seq)
}

func (b boundedKeptLanes) NextKeptMessage(ctx context.Context, subject string, after uint64, searched bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error) {
	ctx, cancel := clock.WithShownTimeout(*b.clock, ctx, probeTimeout)
	defer cancel()
	return b.reader.NextKeptMessage(ctx, subject, after, searched)
}

func (b boundedKeptLanes) ReadKeptRoleCursor(ctx context.Context, role string) (bus.StoredKeptRoleCursor, error) {
	ctx, cancel := clock.WithShownTimeout(*b.clock, ctx, probeTimeout)
	defer cancel()
	return b.reader.ReadKeptRoleCursor(ctx, role)
}

func (b boundedKeptLanes) ReadKeptClaim(ctx context.Context, cursor bus.StoredKeptRoleCursor) (bus.StoredMessage, error) {
	ctx, cancel := clock.WithShownTimeout(*b.clock, ctx, probeTimeout)
	defer cancel()
	return b.reader.ReadKeptClaim(ctx, cursor)
}

func (b boundedKeptLanes) ReadKeptPredecessors(ctx context.Context, after uint64, candidate bus.StoredMessage) ([]bus.StoredMessage, error) {
	ctx, cancel := clock.WithShownTimeout(*b.clock, ctx, probeTimeout)
	defer cancel()
	return b.reader.ReadKeptPredecessors(ctx, after, candidate)
}

func (b boundedKeptLanes) StreamID(ctx context.Context) (string, error) {
	ctx, cancel := clock.WithShownTimeout(*b.clock, ctx, probeTimeout)
	defer cancel()
	return b.reader.StreamID(ctx)
}

func (b boundedKeptLanes) StoredMessageAt(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
	ctx, cancel := clock.WithShownTimeout(*b.clock, ctx, probeTimeout)
	defer cancel()
	return b.reader.StoredMessageAt(ctx, subject, seq)
}

func isKeptDeliberate(item contracts.Envelope) bool {
	return item.Source == "dispatch" && item.ValidateDispatchDeliveryClass() == nil &&
		item.DispatchDeliveryClass() == contracts.ControllerDeliveryDeliberate
}

func keptHandoverEnvelope(data []byte) (contracts.Envelope, bool) {
	frame, err := roleframe.Read(data)
	if err != nil {
		return contracts.Envelope{}, false
	}
	item := frame.Envelope()
	return item, item.ValidateDispatchDeliveryClass() == nil
}

func keptHandoverPassed(cursor bus.KeptRoleCursor, seq uint64) bool {
	return seq <= cursor.Kept && !cursor.Defers(seq)
}

func keptHandoverDebtBlocks(ctx context.Context, reader KeptLaneReader, cursor bus.StoredKeptRoleCursor, subject string, before uint64) (bool, error) {
	for _, owed := range cursor.Cursor.Deferred() {
		if owed.Through >= before {
			break
		}
		if owed.Unconfirmed == 0 {
			continue
		}
		if owed.Expiry.DeferredForOrdinaryHolder {
			continue
		}
		debt := cursor
		debt.Cursor.Claiming = owed.Through
		stored, err := reader.ReadKeptClaim(ctx, debt)
		if err == natsgo.ErrMsgNotFound {
			return true, nil
		}
		if err != nil {
			return true, err
		}
		item, valid := keptHandoverEnvelope(stored.Data)
		if !valid || stored.Subject != subject || !ordinaryOutboxDelivery(item) {
			return true, nil
		}
	}
	return false, nil
}

// keptCopyLeadsTheLane reports whether the copy of item just kept on role's kept lane is the one
// a drain of that lane would hand over next, and the stream sequence it was found at, which the
// caller records once that copy has reached the holder (handOverKept, keptHandovers.handed).
//
// The lane is read from past both the role's drain cursor and handed, the last copy of this role
// the batch handed to the holder this handover resolved (keptHandovers.handedTo): a handover
// moves no cursor, so the copies this batch has already delivered to that holder are still on
// the lane in front of this one and would otherwise hold it back. The cursor is read first - a
// lane no walk has written one for has none, and its first copy is the first past it
// (bus.Client.ReadKeptRoleCursor) - and then the first copy stored after the further of the two
// is compared with this copy by its envelope's bus.MsgIDKey, so a caller's copy under the same
// raw key cannot stand in for this publisher's copy, regardless of its physical storage ID. A copy no
// read can decode is not this one either - the lane takes the raw role publishes the listener
// kept as well, and this copy was
// decoded to be sent - so it is a lane this copy does not lead rather than a failure, and it is
// the drain that passes such a copy over and logs it, once (walkKeptRole).
//
// A claim outstanding on the cursor is one walk's hold on the lane, judged by the rule the
// listener judges it by (bus.KeptRoleCursor.ClaimOutstanding): that walk may be forwarding the
// copy it claimed, which this handover must not overtake. A claim a killed drain left behind
// therefore declines this handover until it is past bus.KeptRoleClaimWindow, which costs the copy
// its place in this issue's order at the holder until then - bounded, not permanent, since the
// next walk takes a claim that old over and the listener's sweep guarantees a walk.
//
// The reads are a pass's, not a lock: a walk that advances the cursor between them, or right
// after them, leaves the handover forwarding a copy that walk is forwarding too, which the
// stream's duplicate window and the holder's dedupe key collapse as they collapse the two writers'
// copies.
func keptCopyLeadsTheLane(ctx context.Context, reader KeptLaneReader, role string, item contracts.Envelope, handed keptHandover, searched bus.KeptSearch) (leads bool, seq uint64, crossed bus.KeptSearch, err error) {
	cursor, err := reader.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		return false, 0, searched, err
	}
	deliberate := isKeptDeliberate(item)
	subject := bus.KeptRoleSubject(role)
	if cursor.Cursor.ClaimOutstanding(cursor.Written, time.Now) {
		if !deliberate {
			return false, 0, searched, nil
		}
		claim, err := reader.ReadKeptClaim(ctx, cursor)
		switch {
		case err == natsgo.ErrMsgNotFound:
			if cursor.Cursor.DeadLetter != "" {
				return false, 0, searched, nil
			}
		case err != nil:
			return false, 0, searched, fmt.Errorf("read role %s's claimed kept copy: %w", role, err)
		default:
			claimed, valid := keptHandoverEnvelope(claim.Data)
			if !valid || claim.Subject != subject || !ordinaryOutboxDelivery(claimed) {
				return false, 0, searched, nil
			}
		}
	}
	kept := cursor.Cursor.Kept
	if deferred := cursor.Cursor.Deferred(); len(deferred) != 0 {
		kept = min(kept, deferred[0].Through-1)
	}
	after := max(kept, handed.sequence)
	if deliberate {
		after = max(after, handed.deliberate)
	}
	start := after
	crossedRoutine := false
	for {
		next, crossed, err := reader.NextKeptMessage(ctx, subject, after, searched)
		if crossed.Through > searched.Through {
			searched = crossed
		}
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return false, 0, searched, nil
		}
		if err != nil {
			return false, 0, searched, fmt.Errorf("read role %s's kept lane after %d: %w", role, after, err)
		}
		if keptHandoverPassed(cursor.Cursor, next.Sequence) {
			after = next.Sequence
			continue
		}
		head, valid := keptHandoverEnvelope(next.Data)
		if !valid {
			return false, 0, searched, nil
		}
		if deliberate && ordinaryOutboxDelivery(head) {
			crossedRoutine = true
		} else if next.Sequence > handed.deliberate || !isKeptDeliberate(head) {
			if bus.MsgIDKey(head) != bus.MsgIDKey(item) || head.DispatchDeliveryClass() != item.DispatchDeliveryClass() {
				return false, 0, searched, nil
			}
			if deliberate {
				if blocks, err := keptHandoverDebtBlocks(ctx, reader, cursor, subject, next.Sequence); blocks || err != nil {
					return false, 0, searched, err
				}
				if crossedRoutine {
					prior, err := reader.ReadKeptPredecessors(ctx, start, next)
					if err != nil {
						return false, 0, searched, err
					}
					for _, stored := range prior {
						if keptHandoverPassed(cursor.Cursor, stored.Sequence) {
							continue
						}
						item, valid := keptHandoverEnvelope(stored.Data)
						if !valid || !ordinaryOutboxDelivery(item) {
							return false, 0, searched, nil
						}
					}
				}
				if crossedRoutine || cursor.Cursor.Claiming != 0 || len(cursor.Cursor.Deferred()) != 0 {
					current, err := reader.ReadKeptRoleCursor(ctx, role)
					if err != nil || current.Sequence != cursor.Sequence || !current.Written.Equal(cursor.Written) {
						return false, 0, searched, err
					}
				}
			}
			return true, next.Sequence, searched, nil
		}
		after = next.Sequence
	}
}
