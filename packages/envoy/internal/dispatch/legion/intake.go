package legion

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// intakeConnectionName is the name StartIntake asks connect for, so the NATS server's connection
// listings tell the intake's connection from the delivery intake's and from Dispatch's publisher.
const intakeConnectionName = "dispatch-legion-intake"

// stateSubject is the durable's one filter subject: every Legion deployment's state lane, from
// the generated contract the daemon's publish names too (contracts.LegionStateSubject).
var stateSubject = contracts.LegionStateSubject("*")

// The durable's flow control. A message is applied in one short transaction, and a message whose
// apply waits on the database says so every applyLastRetry at the most (InProgress), so
// stateAckWait only redelivers a message the runner never reached in two minutes.
// stateMaxAckPending is how many messages may wait for an acknowledgement at once. One project's
// messages run one at a time, and INFRA's measured rate is about 53,000 messages a day, so 256
// messages are about seven minutes of INFRA's traffic. A database that refuses a project's writes
// holds its messages that long and fills the window, and NATS then delivers no message of any
// project until those writes go through again. The messages wait in the stream meanwhile: none is
// lost. A whole read holds its project's runner for one read at the most, since a message that
// calls for a read inside ReadRetryAfter of the last one makes none (cursor.readFor). Meanwhile the
// project keeps at most stateMaxWaiting messages waiting on its runner, and judges each message
// past that beside the runner (judgeCrowded). So a burst of messages, forged or from a bug, or a
// read the daemon does not answer, holds the part of the window that stateMaxWaiting states, and a
// message that holds its project's owed read holds one message of the window for as long as
// stateMaxHolds states.
const (
	stateAckWait       = 2 * time.Minute
	stateMaxAckPending = 256
)

// consumerConfig is the policy a take-over creates the durable with: one push consumer over every
// state lane, acknowledged by hand, delivering new messages at its first creation, since a whole
// read of each configured project is the starting point and a message older than the durable says
// nothing that read does not. A take-over of a durable that exists delivers again what a stopped
// process left unacknowledged (delivery's takeOverStart): it creates the durable again at its ack
// floor, or keeps it, updated to delivery's keptConfig on a fresh deliver subject with its
// acknowledgement state as it was.
//
// Three settings hold the rule of an owed read (cursor.readFor), by which the message that holds
// the read goes back to the stream unacknowledged (delivery.HeldMessage.HandBackAfter) until the
// read is due, and its redelivery makes the read.
//   - MaxDeliver is unset, which the server takes as -1, no limit: a redelivery never counts toward
//     a drop, so the server never drops the message that holds the read, which would leave the
//     cursor naming a holder that never comes back. The intake lets the message go itself, after
//     stateMaxHolds hand-backs, and clears the cursor's holder as it does.
//   - The delay is ReadRetryAfter at the most, a minute, below AckWait (stateAckWait, two minutes):
//     the delay and not the ack wait says when the message comes back, and a hand-back that does
//     not reach the server still brings the message back within one ack wait.
//   - MaxAckPending (stateMaxAckPending) counts the held message while it waits to come back, so
//     each project that owes a read holds one message of the window, and every other project's
//     messages go on being delivered.
//
// While the message waits, the durable's ack floor stays below it. A take-over that keeps the
// durable (delivery's takeOverStart and keptConfig) delivers again only the messages still
// unacknowledged, the held one among them. A take-over that creates the durable again at that floor
// delivers the message again and replays every message of every project after it, for as long as
// stateMaxHolds bounds the hold.
func consumerConfig() natsgo.ConsumerConfig {
	return natsgo.ConsumerConfig{
		Durable:        bus.DispatchLegionStateDurable,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubject:  stateSubject,
		DeliverPolicy:  natsgo.DeliverNewPolicy,
		AckPolicy:      natsgo.AckExplicitPolicy,
		AckWait:        stateAckWait,
		MaxAckPending:  stateMaxAckPending,
	}
}

// The log lines of a state message the intake acknowledges and does not apply, and of a starting
// point it does not take, each at INFO, once per line and project per dropLogEvery (reportEvery). A
// message that goes back to the stream logs none of them (heldLine).
const (
	// droppedLine is a message for a project with no Legion setting.
	droppedLine = "legion intake: a state message for a project with no Legion setting is dropped"
	// noStoreLine is a message of a project whose cursor holds no store: every whole read since
	// the setting was written failed, or the starting read is owed and not due yet, so no read has
	// said which store its daemon counts in.
	noStoreLine = "legion intake: a state message is dropped while no good whole read has given its project a store"
	// otherStoreLine is a message whose stateId is not the cursor's, after the read it called
	// for or inside ReadRetryAfter of the last read, and a message of a store the cursor marks as
	// no daemon of the project (cursor.marks), which is finished as outcomeForgotten.
	otherStoreLine = "legion intake: a state message of another store than the starting point's is dropped"
	// forgottenLine is a message of the store the project followed before a write of its Legion
	// setting named another daemon, or before a delete of the setting, while the cursor holds no
	// store or another store (cursor.drops): R3 applies no message of the daemon the setting
	// named before.
	forgottenLine = "legion intake: a state message of the daemon the project's Legion setting named before is dropped"
	// unfollowedLine is a message that does not follow the cursor (a gap, a boot that does not
	// follow, a part that does not continue the held parts) while the read it calls for is owed:
	// the read holds its events.
	unfollowedLine = "legion intake: a state message that does not follow the cursor is dropped while a whole read is owed"
	// beyondLine is a message whose first sequence is still past the next one after a good whole
	// read it called for: the read holds every event the daemon published before it.
	beyondLine = "legion intake: a state message past the sequence of the whole read it called for is dropped"
	// crowdedLine is a message that arrived while its project's runner had stateMaxWaiting messages
	// waiting, and that joined the whole read it owes (judgeCrowded): the read holds its events.
	crowdedLine = "legion intake: a state message is dropped while its project's runner has the most messages waiting and a whole read is owed"
)

// refusedLine is the log line of a message the database refused for good, at WARN, on the delivery
// that acknowledges it. A delivery that sends the message back to the stream, because it holds its
// project's owed read, logs heldLine instead, and the message's next delivery is refused again.
const refusedLine = "legion intake: the database refuses a state message for good, so it is finished"

// heldLine is the log line of a message that goes back to the stream unacknowledged because it
// holds its project's owed whole read (cursor.readFor), at INFO, once each time it goes back: once
// a ReadRetryAfter for each project that owes a read, and more often only where the message comes
// back before the read is due. It names the read the message calls for (reason, "" for none), how
// many times this durable has delivered the message (delivery, which a take-over that creates the
// durable again starts again at 1), and which of the hold's hand-backs this is as the cursor counts
// them (handBack, which every take-over keeps; stateMaxHolds). It is logged only for a hand-back
// HandBackAfter admits (delivery.HeldMessage.HandBackAfter), once that hand-back is made, so the
// message's next delivery can log its own line first. Such a delivery logs no line of reportEvery
// and no refusedLine; a whole read it made logs its own line before it (finishWhole).
const heldLine = "legion intake: a state message goes back to the stream until its project's owed whole read is due"

// writeReleasedLine is the log line of a message whose hold of its project's owed whole read a
// write or a delete of the project's Legion setting ended (cursor.releasedHolders), at INFO, on the
// one delivery after the write that acknowledges it unapplied, naming its stream sequence and its
// store.
const writeReleasedLine = "legion intake: a write or a delete of the project's Legion setting ended a state message's hold of the owed whole read, so it is acknowledged unapplied"

// releasedLine is the log line of a delivery that stops its message's hold of the project's owed
// whole read after stateMaxHolds hand-backs with the read still owed (readAnswer.release), at
// WARN, as it acknowledges the message, naming the hand-backs the cursor counted (handBacks) and
// how many times this durable has delivered the message (delivery). The cursor names no holder
// from then on, and the read stays owed for the project's next message, boot, settings change or
// take-over. What that delivery reads is stateMaxHolds' rule; a good read that leaves nothing owed
// clears the holder with no such line (cursor.afterRead).
const releasedLine = "legion intake: a state message went back to the stream the most times allowed for its project's owed whole read, so it is acknowledged and the read stays owed"

// dropLogEvery bounds how often one line of reportEvery is logged for one project, and pruneEvery
// how often one process prunes legion_reads (PruneReads).
const (
	dropLogEvery = time.Hour
	pruneEvery   = time.Hour
)

// A database step that fails is tried again in place, after applyFirstRetry and twice as long
// after each failure after it, up to applyLastRetry (Intake.applyBackoff), for as long as the
// handling lasts, unless the database refused it for good (refusedForGood). NewIntake gives each
// intake these two as its firstRetry and lastRetry, which a test shrinks on its own intake.
// applyFirstRetry, the base, is how soon a step whose failure was brief is tried again, so such a
// failure holds its project's runner about a second. applyLastRetry, the cap, bounds what a
// database that keeps refusing costs, one try and one InProgress every 30 s for each project held,
// and keeps the InProgress that each wait sends well inside stateAckWait, so NATS does not
// redeliver a message still in hand.
const (
	applyFirstRetry = time.Second
	applyLastRetry  = 30 * time.Second
)

// settingsKey is the runner key a take-over queues its settings read on (takenOver). No message
// uses it: messageKey keys a message by its project, by its project's crowded key (crowdedKey) or
// by its subject, and none of them is empty.
const settingsKey = ""

type Intake struct {
	pool         *store.Pool
	durable      *delivery.HeldDurable
	discoveryBus *bus.Client
	readSlots    chan struct{}
	streamEpoch  atomic.Int64
	// settingsWake is signalled on each write of a Legion setting (SettingsChannel); nil reads the
	// settings only at each take-over.
	settingsWake <-chan struct{}
	// clock is Dispatch's clock: a whole read's rows are stamped by its Now, and an owed read's
	// retry is spaced by it, and the deferred starting point of a wake or a take-over that found the
	// starting read not due runs on its AfterFunc (startLater). clock.Real, which newIntake sets; a
	// test hands it the module's fake (clocktest), which it moves.
	clock timeSource
	// handBackAfter hands a message that holds its project's owed read back to the stream, to come
	// round again after a delay (deliver), and reports whether the hand-back was admitted:
	// delivery.HeldMessage.HandBackAfter, which newIntake sets. A test answers it on its own clock.
	handBackAfter func(delivery.HeldMessage, time.Duration) bool
	// firstRetry is how long a database step that failed waits before it is tried again the first
	// time, and lastRetry how long at the most, the wait doubling after each failure between
	// (untilDone): applyFirstRetry and applyLastRetry. A test shrinks both.
	firstRetry, lastRetry time.Duration
	// log is where the intake writes its lines (logger): nil writes each where slog.Default()
	// points as the line is written, as every line of the package went before the intake took a
	// logger, and no program sets it. A test sets it over a handler of its own, so it reads the
	// lines of its own intake alone: that is what lets the read rule's seeds run beside each other.
	log *slog.Logger
	// stateOptions are the options of the Client a whole read calls its daemon with (fetchWhole):
	// none in a program, so every read shares the default transport and its production
	// RequestTimeout.
	stateOptions []Option
	// stateReaders is what a whole read presents to each project's daemon (fetchWhole): the
	// read-only bearers of DISPATCH_LEGION_STATE_TOKEN_DIR, each only to the daemon URL
	// DISPATCH_LEGION_STATE_TOKEN_URLS binds it to; the zero value presents none.
	stateReaders StateReaders
	intakeHooks

	mu sync.Mutex
	// reported is when each line of reportEvery was last logged for each project, for the lines
	// logged in the last dropLogEvery: reportEvery deletes each older entry.
	reported map[reportKey]time.Time
	// pruned is when this process last pruned legion_reads.
	pruned time.Time
	// waiting counts the messages that wait on each project's runner, and marks each project whose
	// call for the owed read waits there (callRead), for the subscription the durable delivers on
	// now (waitingCounts): each subscription starts both again in one assignment (subscribing).
	waiting waitingCounts
	// reading is the whole read in flight on each project's runner (readWhole, readInFlight).
	reading map[string]readInFlight

	discovery *discoverySubscription
}

// reportKey is one line of reportEvery for one project.
type reportKey struct {
	line, project string
}

// NewIntake builds the intake on natsClient, a client opened for it alone (a bus.Client holds one
// JetStream subscription), holding its durable under a hold and a consumer lease it takes on leases
// (ReserveLeases), reading the settings again on each signal of settingsWake: in the server, the
// shared listener's wake on SettingsChannel, and presenting to each project's daemon the read-only
// bearer readers holds for it, only at the URL bound to it (StateReaders). options set the parts of
// its durable's tuning a caller may set (delivery.IntakeOption). Its durable's hold is fenced
// (delivery.NewHeldDurable), so its message batches, whole reads and owed-read writes commit only
// while the subscription's generation still stands. PruneReads deletes by age outside that fence.
func NewIntake(natsClient *bus.Client, pool *store.Pool, leases delivery.DurableLeases, settingsWake <-chan struct{}, readers StateReaders, options ...delivery.IntakeOption) *Intake {
	in := newIntake(pool, settingsWake, readers)
	in.durable = delivery.NewHeldDurable(natsClient, leases, consumerConfig, in.messageKey, in.deliver, in.subscribing, in.takenOver, options...)
	return in
}

// newIntake is an intake on pool, reading the settings again on each signal of settingsWake and
// presenting the read-only bearers readers holds (the zero value for none), with every field
// NewIntake makes but the durable: the wall clock, the hand-back, the retry waits and every map.
// NewIntake completes it with the durable.
func newIntake(pool *store.Pool, settingsWake <-chan struct{}, readers StateReaders) *Intake {
	return &Intake{pool: pool, settingsWake: settingsWake, stateReaders: readers, clock: clock.Real(),
		handBackAfter: delivery.HeldMessage.HandBackAfter, firstRetry: applyFirstRetry, lastRetry: applyLastRetry,
		reported: map[reportKey]time.Time{}, waiting: newWaitingCounts(), reading: map[string]readInFlight{},
		readSlots: make(chan struct{}, 8)}
}

// timeSource is the part of clock.Clock the intake reads (Intake.clock): Now, and AfterFunc for the
// deferred starting point. It is a narrowing of clock.Clock, with Clock's own signatures, so
// clock.Real and the module's fake both fit it.
type timeSource interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) clock.Timer
}

func LeaseCallers() []string {
	return delivery.DurableLeaseCallers(bus.DispatchLegionStateDurable)
}

func Duties() []string {
	return delivery.DurableDuties(bus.DispatchLegionStateDurable)
}

// ReserveLeases reserves the intake's callers of the lease pool: three, as every held durable's
// (delivery.ReserveDurableLeases) - the consumer lease its take-over runs under, its hold's
// statements and its hold's renewal, each of bus.DispatchLegionStateDurable.
// A process running the worker role reserves them even when the intake is idle.
func ReserveLeases(callers *store.LeaseCallers) (delivery.DurableLeases, error) {
	return delivery.ReserveDurableLeases(callers, bus.DispatchLegionStateDurable)
}

// StartIntake runs an Intake until ctx is cancelled, on a bus client of its own that connect opens
// under intakeConnectionName, and returns the error of a connect that fails with nothing started.
// leases is the intake's reservation of the lease pool (ReserveLeases), settingsWake the wake
// NewIntake reads the settings again on, and readers the read-only bearers its whole reads present
// and the URL each is bound to (DISPATCH_LEGION_STATE_TOKEN_DIR, DISPATCH_LEGION_STATE_TOKEN_URLS).
// options go to NewIntake.
//
// The returned stop, called once ctx is cancelled, waits for Run, which returns once the intake has
// stopped delivering under the intakes' stop budget from ctx's end. Then it closes the client and
// waits for each hand-back finalizer Run left behind to release the hold
// (delivery.HeldDurable.Stop). A caller that closes the database pool after stop returns
// closes it under none of the intake's writes. A second call returns once the first has.
func StartIntake(ctx context.Context, connect func(name string) (*bus.Client, error), pool *store.Pool, leases delivery.DurableLeases, settingsWake <-chan struct{}, readers StateReaders, options ...delivery.IntakeOption) (stop func(), err error) {
	client, err := connect(intakeConnectionName)
	if err != nil {
		return nil, fmt.Errorf("connect the Legion state intake: %w", err)
	}
	intake := NewIntake(client, pool, leases, settingsWake, readers, options...)
	if readers.Discover {
		intake.discoveryBus = client
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		intake.Run(ctx)
	}()
	return sync.OnceFunc(func() {
		<-done
		intake.durable.Stop()
	}), nil
}

// Run delivers the state events from the durable while this process holds its hold, and stands by
// for it otherwise, until ctx ends; meanwhile each signal of the settings wake queues every
// configured project's starting point (SettingsChanged). It returns once the durable's delivery
// has stopped and its hold is released (delivery.HeldDurable.Run).
func (in *Intake) Run(ctx context.Context) {
	var wakes sync.WaitGroup
	if in.settingsWake != nil {
		wakes.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case <-in.settingsWake:
					in.SettingsChanged(ctx)
					if in.discoveryBus != nil {
						in.queueCheckedInProjects(ctx)
					}
					in.intakeHooks.afterWakeHandled()
				}
			}
		})
	}
	in.durable.Run(ctx)
	wakes.Wait()
}

// SettingsChanged queues each configured project's starting point on the project's runner
// (startingPoint). A write of a Legion setting wakes it (SettingsChannel), and each take-over
// queues it (takenOver). A message that arrives meanwhile, a message of a store the project's
// cursor drops included, waits on the runner behind that starting point and is judged against the
// cursor it leaves. Whether the starting point reads the daemon whole, and when, is the read
// rule's (startingPoint, cursor.readFor). A settings read that fails queues nothing: a project
// with no starting point is read at its next message all the same, and the listener's wake fires
// again once it listens again. A process that does not hold the durable queues nothing: the
// process that holds it heard the same notification.
func (in *Intake) SettingsChanged(ctx context.Context) {
	settings, err := ListSettings(ctx, in.pool)
	if err != nil {
		if ctx.Err() == nil {
			in.logger().Warn("legion intake: read the Legion settings to check each project's starting point", "error", err)
		}
		return
	}
	for _, setting := range settings {
		project := setting.Project
		in.durable.Queue(project, func(ctx context.Context) { in.startingPoint(ctx, project, true) })
	}
}

// subscribing is the durable's callback for each subscription a take-over makes
// (delivery.NewHeldDurable), which runs before the server can deliver that subscription a message.
// It starts the counts of the messages that wait on each runner again at 0, with no project's call
// for the owed read queued (waiting), since the subscription before handed back each message that
// still waited and dropped each call that still waited when it stopped. So each message the new
// subscription delivers is counted under the counts deliver counts it down in (finished), a
// message it delivers before the take-over's callback (takenOver) included. A connection the bus
// client replaces binds the same subscription again with no new subscribe, so no subscribing runs
// for it and the counts and calls go on.
func (in *Intake) subscribing(stream bus.NotificationStreamState) error {
	if in.discoveryBus != nil && (!stream.FromLeader || stream.Epoch <= 0) {
		return errors.New("the leader did not identify the Legion notifications stream before binding")
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	in.waiting = newWaitingCounts()
	if in.discoveryBus != nil {
		in.streamEpoch.Store(stream.Epoch)
		in.discovery = &discoverySubscription{retries: map[string]*discoveryRetry{}}
	}
	return nil
}

// takenOver is the durable's take-over callback (delivery.NewHeldDurable): once a take-over has
// bound the durable, its first creation included, it queues SettingsChanged on settingsKey's
// runner. The callback runs on the durable's run loop, which waits for it, so it only queues the
// settings read and does not make it.
func (in *Intake) takenOver() {
	in.intakeHooks.runAfterTakeOver(func() {
		in.durable.Queue(settingsKey, func(ctx context.Context) {
			in.SettingsChanged(ctx)
			if in.discoveryBus != nil {
				in.queueCheckedInProjects(ctx)
			}
		})
	})
}

// startingPoint reads project's daemon whole where its observations have no starting point
// (ReadReasonStart), or where a read is owed and due and no message holds it, for the reasons it
// is owed for, and reads nothing otherwise (cursor.readFor, called with no message): where a
// message still holds the owed read, the starting read included, the message's redelivery makes it. A
// settings change and a take-over queue it (SettingsChanged), and so does a message of a store the
// project's cursor drops (callRead). It runs on the project's runner; a database step that fails is
// tried again in place until it succeeds or the handling ends.
//
// wake is whether a write's wake or a take-over calls it (SettingsChanged). Such a call that finds
// the starting read due later defers one call on the legacy path. With discovery enabled, an owed
// startup read without a deliverable holder keeps retrying at the project's read interval.
func (in *Intake) startingPoint(ctx context.Context, project string, wake bool) {
	in.readStartingPoint(ctx, project, wake, wake && in.discoveryBus != nil)
}

func (in *Intake) readStartingPoint(ctx context.Context, project string, wake, retry bool) {
	var pending *wholeRead
	in.untilDone(ctx, nil, project, func(ctx context.Context) (outcome, error) {
		setting, current, found, err := in.position(ctx, project)
		if err != nil {
			return outcomeDone, err
		}
		if !found {
			return outcomeDone, nil
		}
		if retry && setting.StateURL == "" && current.readOwed() && current.readHolder != nil {
			released, err := in.releaseSettledDiscoveryHolder(ctx, project, *current.readHolder)
			if err != nil {
				return outcomeDone, err
			}
			if released {
				return outcomeAgain, nil
			}
			in.startLater(ctx, project, ReadRetryAfter)
			return outcomeDone, nil
		}
		reason := ""
		if !current.follows(setting.StateURL) || slices.Contains(current.readReasons, ReadReasonStart) {
			reason = ReadReasonStart
		}
		if reason == "" && in.discoveryBus != nil {
			reason, err = in.checkInReadReason(ctx, project, current)
			if err != nil {
				return outcomeDone, err
			}
		}
		now, err := in.readDecisionTime(ctx, in.pool, current, reason)
		if err != nil {
			return outcomeDone, err
		}
		answer := current.readFor(reason, now, 0, false, nil)
		if !answer.read {
			if retry && answer.later == 0 && (reason != "" || current.readOwed()) && current.readHolder == nil {
				answer.later = current.readDueIn(now)
			}
			if (wake || retry) && answer.later > 0 {
				in.startLater(ctx, project, answer.later)
			}
			return outcomeDone, nil
		}
		recorded, err := in.readWhole(ctx, answer.of(setting), &pending)
		var early *readNotDue
		if errors.As(err, &early) {
			in.startLater(ctx, project, early.after)
			return outcomeDone, nil
		}
		if err != nil {
			return outcomeDone, err
		}
		if recorded == nil {
			return outcomeAgain, nil
		}
		if retry && recorded.failure != nil {
			in.startLater(ctx, project, dueAfter(recorded.started, in.clock.Now()))
		}
		return outcomeDone, nil
	})
}

func (in *Intake) startLater(ctx context.Context, project string, d time.Duration) {
	if in.discoveryBus != nil {
		in.retryDiscoveryLater(ctx, project, d)
		return
	}
	in.clock.AfterFunc(d, func() {
		in.durable.Queue(project, func(ctx context.Context) { in.startingPoint(ctx, project, false) })
	})
}

// messageKey keys a state message by the project its payload names, so one runner applies a
// project's messages one at a time, and counts it among the messages that wait on that runner
// (waiting). A message that arrives while stateMaxWaiting of its project's messages wait is keyed
// by the project's crowded key instead (crowdedKey), and is not counted: it waits on no read of the
// project (judgeCrowded). A message whose envelope or payload does not decode, or that names no
// project, is keyed by its subject, and deliver reports it.
func (in *Intake) messageKey(msg *natsgo.Msg) (string, *contracts.Envelope, bool) {
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		return msg.Subject, nil, true
	}
	var head StateMessageHead
	if err := json.Unmarshal([]byte(envelope.Payload), &head); err != nil || head.Project == "" {
		return msg.Subject, &envelope, true
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.waiting.projects[head.Project] >= stateMaxWaiting {
		return crowdedKey(head.Project), &envelope, true
	}
	in.waiting.projects[head.Project]++
	in.waiting.keyed[msg] = head.Project
	return head.Project, &envelope, true
}

// outcome is what one attempt at a message, or at a project's starting point, came to.
type outcome int

const (
	// outcomeDone is a message taken: its events above the position applied, or held while more of
	// its transaction is to come (holdPart), or none of them above the position. Or work finished.
	outcomeDone outcome = iota
	// outcomeDropped is a message for a project with no Legion setting.
	outcomeDropped
	// outcomeNoStore is a message of a project whose cursor holds no store: its reads since the
	// setting was written failed, or its starting read is owed and not due yet (judge).
	outcomeNoStore
	// outcomeOtherStore is a message whose stateId is not the cursor's (judge).
	outcomeOtherStore
	// outcomeForgotten is a message of a store the project's cursor drops (cursor.drops), which is
	// never applied: drops says what it calls for and when it holds a read.
	outcomeForgotten
	// outcomeReleased is a message whose hold of its project's owed read a write of the setting
	// that named another URL, or a delete of the setting, ended (cursor.releases, endHold): it is
	// finished unapplied at its next delivery and holds no read.
	outcomeReleased
	// outcomeCrowded is a message on its project's crowded key that owes a read and joined it
	// (judgeCrowded).
	outcomeCrowded
	// outcomeUnfollowed is a message that does not follow the position, not applied while the read
	// it calls for is owed (judge).
	outcomeUnfollowed
	// outcomeBeyond is a message still past the next sequence after a good whole read it called
	// for (judge).
	outcomeBeyond
	// outcomeAgain is an attempt to make again at once: a whole read the project's setting moved
	// under, or a message whose whole read was just made (applyMessage).
	outcomeAgain
	outcomeReplayCovered
	outcomeUnattributed
)

// deliver applies one state message on its project's runner and acknowledges it (applyMessage),
// or, where the message holds its project's owed whole read (cursor.readFor), hands it back to the
// stream unacknowledged for the time left until the read is due, so its redelivery makes the read,
// and logs that hand-back (heldLine). A hand-back that handBackAfter (HandBackAfter) does not admit
// is not made, so deliver logs no heldLine for it: HandBackAfter logs its own line, and the next
// holder's take-over delivers the message again. A message that went back stateMaxHolds times is
// acknowledged at its next delivery, which logs releasedLine at WARN only where it ends the hold
// with the read still owed. A message whose hold a write of the setting ended is acknowledged
// unapplied, and logged at INFO (writeReleasedLine). A message on its project's crowded key is
// judged there and applies nothing (judgeCrowded): it is
// acknowledged, or goes back to the stream where it holds the read it owes. A message that does
// not decode is acknowledged and logged: the next one of its project is then a gap, which a whole
// read covers. A message the runner could not apply before the handling ended is handed back
// rather than acknowledged, so the next holder applies it. A message the database refused for
// good is logged at WARN once it is acknowledged (refusedLine), and a message the intake
// acknowledges unapplied is logged once per reason and project per dropLogEvery (reportEvery). As
// it returns, deliver counts the message down among those that wait on its project's runner
// (finished).
func (in *Intake) deliver(m delivery.HeldMessage) {
	defer in.finished(m.Msg)
	message, decodeErr := decodeStateMessage(m.Envelope, m.Msg.Data)
	ctx := m.Context()
	seq, delivered := deliveryOf(m.Msg)
	attempt := messageAttempt{message: message, bytes: len(m.Msg.Data), msg: m.Msg, seq: seq, delivered: delivered}
	apply := in.applyMessage
	if strings.HasPrefix(m.Key, crowdedKeyPrefix) {
		apply = in.judgeCrowded
	}
	step := func(ctx context.Context) (outcome, error) {
		if in.discoveryBus != nil {
			attributed, err := in.ensureStreamEpoch(ctx, m)
			if err != nil || !attributed {
				return outcomeUnattributed, err
			}
		}
		if decodeErr != nil {
			return outcomeDone, nil
		}
		result, err := apply(ctx, &attempt)
		if err != nil || result != outcomeReplayCovered {
			return result, err
		}
		same, err := in.confirmStoredDelivery(ctx, m.Msg)
		if same {
			return outcomeDone, ctx.Err()
		}
		return outcomeUnattributed, err
	}
	result, finished := in.untilDone(ctx, m.Msg, message.Project, step)
	if !finished {
		in.logger().Warn("legion intake: the intake stopped before a state message was applied; handing it back",
			"project", message.Project, "seq", message.Seq)
		m.HandBack()
		return
	}
	if result == outcomeUnattributed || (in.discoveryBus != nil && ctx.Err() != nil) {
		m.HandBack()
		return
	}
	if decodeErr != nil {
		in.logger().Error("legion intake: decode a state message; acknowledging it", "subject", m.Msg.Subject, "error", decodeErr)
		m.Ack()
		return
	}
	sequences := []any{"run", message.Run, "firstSeq", message.FirstSeq, "seq", message.Seq}
	if attempt.back > 0 {
		if in.handBackAfter(m, attempt.back) {
			in.logger().Info(heldLine, append([]any{"project", message.Project, "streamSeq", attempt.seq, "delivery", attempt.delivered,
				"handBack", attempt.holds, "delay", attempt.back, "reason", attempt.reason}, sequences...)...)
		}
		return
	}
	if attempt.released || attempt.lost {
		m.GiveUp()
	} else {
		m.Ack()
	}
	if attempt.released {
		in.logger().Warn(releasedLine, append([]any{"project", message.Project, "streamSeq", attempt.seq, "delivery", attempt.delivered,
			"handBacks", attempt.holds}, sequences...)...)
	}
	if refusal := attempt.refusal; refusal != nil {
		in.logger().Warn(refusedLine, append([]any{"project", message.Project, "sqlstate", refusal.Code, "error", refusal.Message},
			sequences...)...)
	}
	switch result {
	case outcomeDone:
		in.pruneHourly(ctx)
	case outcomeDropped:
		in.reportEvery(droppedLine, message.Project)
	case outcomeNoStore:
		in.reportEvery(noStoreLine, message.Project, append(sequences, "stateId", message.StateID)...)
	case outcomeForgotten:
		if !attempt.cursor.marks(message.StateID) {
			in.reportEvery(forgottenLine, message.Project, append(sequences, "stateId", message.StateID)...)
			break
		}
		// A store the cursor marks as no daemon of the project is another store than the cursor's.
		fallthrough
	case outcomeOtherStore:
		in.reportEvery(otherStoreLine, message.Project, append(sequences,
			"stateId", message.StateID, "cursorStateId", logValue(attempt.cursor.stateID))...)
	case outcomeReleased:
		in.logger().Info(writeReleasedLine, append([]any{"project", message.Project, "streamSeq", attempt.seq, "stateId", message.StateID},
			sequences...)...)
	case outcomeCrowded:
		in.reportEvery(crowdedLine, message.Project, append(sequences, "reason", attempt.reason)...)
	case outcomeUnfollowed:
		in.reportEvery(unfollowedLine, message.Project, append(sequences,
			"lastSeq", logValue(attempt.cursor.lastSeq), "reason", attempt.reason)...)
	case outcomeBeyond:
		in.reportEvery(beyondLine, message.Project, append(sequences, "stateSeq", logValue(attempt.cursor.lastSeq))...)
	}
}

func (in *Intake) confirmStoredDelivery(ctx context.Context, message *natsgo.Msg) (bool, error) {
	metadata, err := message.Metadata()
	if err != nil {
		return false, err
	}
	read, cancel := context.WithTimeout(ctx, 5*time.Second)
	stored, storedErr := in.discoveryBus.StoredMessageAt(read, message.Subject, metadata.Sequence.Stream)
	cancel()
	if _, err := in.stateStream(ctx); err != nil {
		return false, err
	}
	if errors.Is(storedErr, natsgo.ErrMsgNotFound) {
		return false, nil
	}
	if storedErr != nil {
		return false, storedErr
	}
	return stored.Subject == message.Subject && stored.Time.Equal(metadata.Timestamp) && bytes.Equal(stored.Data, message.Data), nil
}

// untilDone runs step until it answers with no error, at once again for outcomeAgain, and after a
// wait for an error: a database step that fails is retried in place, so a runner never moves past
// a message it could not apply. Its waits run on the real clock, doubling from in.firstRetry up to
// in.lastRetry (applyBackoff). While it waits it tells NATS the message is still in hand
// (InProgress), so the ack wait does not redeliver it. It reports false when ctx, the handling,
// ended first.
func (in *Intake) untilDone(ctx context.Context, msg *natsgo.Msg, project string, step func(context.Context) (outcome, error)) (outcome, bool) {
	backoff := in.applyBackoff()
	wait := backoff.Next(0)
	for ctx.Err() == nil {
		result, err := step(ctx)
		if err == nil {
			if result == outcomeAgain {
				continue
			}
			return result, true
		}
		if ctx.Err() != nil {
			break
		}
		in.logger().Warn("legion intake: a database step failed; trying it again", "project", project, "retry_in", wait, "error", err)
		in.inProgress(msg)
		if clock.Real().Sleep(ctx, wait) != nil {
			break
		}
		wait = backoff.Next(wait)
	}
	return outcomeDone, false
}

// applyBackoff is untilDone's schedule of waits between the tries of a database step that failed,
// read by the wait it last used (Next): in.firstRetry doubling up to in.lastRetry.
func (in *Intake) applyBackoff() retry.Backoff {
	return retry.Backoff{Base: in.firstRetry, Cap: in.lastRetry}
}

// inProgress tells NATS a message is still in hand, which restarts its ack wait. nil is work that
// holds no message.
func (in *Intake) inProgress(msg *natsgo.Msg) {
	if msg == nil {
		return
	}
	if err := msg.InProgress(); err != nil {
		in.logger().Warn("legion intake: tell NATS a state message is still in hand", "subject", msg.Subject, "error", err)
	}
}

// reportEvery logs line at INFO for project, with attributes, at most once per dropLogEvery for
// each line and project. Any session may publish on a state subject, so the projects it remembers
// would grow with every name ever published: each entry older than dropLogEvery is deleted when an
// entry is written, and the map holds only the lines and projects logged in the last dropLogEvery.
func (in *Intake) reportEvery(line, project string, attributes ...any) {
	now := in.clock.Now()
	key := reportKey{line: line, project: project}
	in.mu.Lock()
	last, logged := in.reported[key]
	if logged && now.Sub(last) < dropLogEvery {
		in.mu.Unlock()
		return
	}
	maps.DeleteFunc(in.reported, func(_ reportKey, last time.Time) bool { return now.Sub(last) >= dropLogEvery })
	in.reported[key] = now
	in.mu.Unlock()
	in.logger().Info(line, append([]any{"project", project}, attributes...)...)
}

// logger is where the intake writes its lines: log, or slog.Default() as it is when the line is
// written, where log is nil.
func (in *Intake) logger() *slog.Logger {
	if in.log != nil {
		return in.log
	}
	return slog.Default()
}

// logValue is *value as a log line's attribute, or "none" for nil, which a text handler would
// otherwise print as the pointer.
func logValue[T any](value *T) any {
	if value == nil {
		return "none"
	}
	return *value
}

// pruneHourly prunes legion_reads (PruneReads) after a message the intake took, at most once per
// pruneEvery in this process.
func (in *Intake) pruneHourly(ctx context.Context) {
	now := in.clock.Now()
	in.mu.Lock()
	if !in.pruned.IsZero() && now.Sub(in.pruned) < pruneEvery {
		in.mu.Unlock()
		return
	}
	in.pruned = now
	in.mu.Unlock()
	if pruned, err := PruneReads(ctx, in.pool); err != nil {
		in.logger().Warn("legion intake: prune the Legion state reads", "error", err)
	} else if pruned > 0 {
		in.logger().Info("legion intake: pruned Legion state reads", "rows", pruned)
	}
}
