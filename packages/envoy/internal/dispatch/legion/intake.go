package legion

// intake.go is Dispatch's intake of each Legion daemon's state events. A daemon publishes one
// message per transaction it committed that moved what
// Dispatch observes, on notifications.legion.<token>.state: the project, the daemon's run, the
// first and the last state sequence of the transaction, its commit time and its events (a change
// of an issue's fields, the admission block, a boot). The intake takes them from one held durable
// (bus.DispatchLegionStateDurable, delivery.HeldDurable), so of every envoy-dispatch process one
// applies them, and writes legion_observations from them as a whole read would have written them.
//
// Each project's messages run one at a time on that project's runner (messageKey), and so does
// every whole read of the project (readWhole): a take-over's and a settings change's are queued on
// the same runner (delivery.HeldDurable.Queue), so a read never interleaves with a message the
// project applies, and its snapshot is never older than a message already applied. A whole read
// asks the daemon for a snapshot over the bus and waits for its parts, which the same durable
// delivers on the daemon's state lane and the intake keys apart from the project's runner
// (snapshotKey, snapshot.go), or reads the project's address over HTTP where no daemon accepts the
// request (fetchWhole). A message that arrives while a read is in flight waits on the runner
// behind it, for the accept bound and then the transfer bound (or RequestTimeout of the address
// read), 70 s, at the most, and is judged against the cursor that read leaves. A message of a
// store the project's cursor drops runs on the runner too, and applies nothing (cursor.drops). A
// project keeps at most stateMaxWaiting messages waiting on its runner: a message past that runs
// on a key of its own beside the runner and makes no read (judgeCrowded). The fill a message past
// the cap queues, or the one its redelivery makes, takes it in order (Intake.fill). Moving reads
// fill retained messages first, bootstrapping an absent stream position by store and run. Failed
// stream requests are retried; good snapshots authorize replay across holes before observations
// are recorded, never merging later retained transitions. A read made where no sequence gap
// stands keeps the cursor where it stands, and is cut short and owed again once stateKeepWaiting
// of its project's messages are keyed to
// its runner and unfinished, the message that made the read among them (cutCrowded), and its answer
// is taken and recorded once it comes (awaitLate), so its messages run in their order meanwhile. A
// project has at most one whole read in flight, since its reads run on its runner, and at most one
// owed (cursor.readReasons), and the intake has at most stateMaxReads in flight, every project's
// together. One rule decides whether a call for a read makes it now or owes it, and which message
// holds an owed read (cursor.readFor), and a project's whole reads start ReadRetryAfter apart at
// the least, whatever their reasons, the starting read included. legion_event_cursors says how far
// the project's observations have followed its daemon (cursor), and legion_event_parts holds the
// messages of a transaction the daemon split over several until the last one arrives (part).
//
// This file holds the intake's lifecycle and wiring: the durable and its policy, the intake's run,
// its take-over and its starting points, each message's key and delivery and what an attempt at it
// comes to (outcome), the retry of a database step, the log lines and the hourly prune of
// legion_reads. Each message's apply path is in apply.go, and the fill from the stream in fill.go.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// intakeConnectionName is the name StartIntake asks connect for, so the NATS server's connection
// listings tell the intake's connection from the delivery intakes' and from Dispatch's publisher.
const intakeConnectionName = "dispatch-legion-intake"

// stateSubject is the durable's one filter subject: every Legion deployment's state lane, from
// the generated contract the daemon's publish names too (contracts.LegionStateSubject).
const stateSubject = contracts.LegionNoticeTopicPrefix + "*" + contracts.LegionStateSuffix

// The durable's flow control. A message is applied in one short transaction, and a message whose
// apply waits on the database says so every applyLastRetry at the most (InProgress), so
// stateAckWait only redelivers a message the runner never reached in two minutes.
// stateMaxAckPending is how many messages may wait for an acknowledgement at once, the parts of
// the snapshots whole reads wait for among them. One project's messages run one at a time, and
// INFRA's measured rate is about 53,000 messages a day, so 256 messages are about seven minutes of
// INFRA's traffic. A database that refuses a project's writes holds its messages that long and
// fills the window, and NATS then delivers no message of any project until those writes go through
// again. The messages wait in the stream meanwhile: none is lost. A whole read holds its project's
// runner for one read at the most, since a message that calls for a read inside ReadRetryAfter of
// the last one makes none (cursor.readFor). Meanwhile the project keeps at most stateMaxWaiting
// messages waiting on its runner, and judges each message past that beside the runner
// (judgeCrowded). So a burst of messages, forged or from a bug, or a read the daemon does not
// answer, holds the part of the window that stateMaxWaiting states, and a message that holds its
// project's owed read holds one message of the window for as long as stateMaxHolds states. A read
// waits for its snapshot's parts through this same window, so at most stateMaxReads reads are in
// flight at once, whatever the number of projects: they hold 136 messages of the window at the
// most, and stateMaxReads says what else can hold the rest while their parts wait.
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
	// noProjectLine is a message for a key that is no Dispatch project, which no legion table may
	// hold a row of, since each references projects(key): it is dropped before any insert.
	noProjectLine = "legion intake: a state message for a key that is no Dispatch project is dropped"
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
	// store or another store (cursor.drops): no message of the daemon the setting named before is
	// applied once the setting names another.
	forgottenLine = "legion intake: a state message of the daemon the project's Legion setting named before is dropped"
	// unfollowedLine is a message that does not follow the cursor (a gap, a boot that does not
	// follow, a part that does not continue the held parts) while the read it calls for is owed:
	// the read holds its events.
	unfollowedLine = "legion intake: a state message that does not follow the cursor is dropped while a whole read is owed"
	// beyondLine is a message whose first sequence is still past the next one after a good whole
	// read it called for: the read holds every event the daemon published before it.
	beyondLine = "legion intake: a state message past the sequence of the whole read it called for is dropped"
	// crowdedLine is a message that arrived while its project's runner had stateMaxWaiting messages
	// waiting, and that joined the whole read it owes (judgeCrowded): the fill it queued takes its
	// events from the stream in their order (Intake.fill), and the read holds them only where the
	// stream does not.
	crowdedLine = "legion intake: a state message past its project's waiting cap is acknowledged beside the runner, and the fill takes it from the stream"
	// earlierBuildLine is a starting point not taken while a Dispatch process of an earlier build
	// is in the fleet, and a message of such a project, which is dropped.
	earlierBuildLine = "legion intake: a Dispatch process of an earlier build is in the fleet, so no starting point is taken"
)

// refusedLine is the log line of a message the database refused for good, at WARN, on the delivery
// that acknowledges it. A delivery that sends the message back to the stream, because it holds its
// project's owed read, logs heldLine instead, and the message's next delivery is refused again.
const refusedLine = "legion intake: the database refuses a state message for good, so it is finished and the project is read whole"

// heldLine is the log line of a message that goes back to the stream unacknowledged because it
// holds its project's owed whole read (cursor.readFor), at INFO, once each time it goes back: once
// a ReadRetryAfter for each project that owes a read, and more often only where the message comes
// back before the read is due. It names the read the message calls for (reason, "" for none), how
// many times this durable has delivered the message (delivery, which a take-over starts again at
// 1), and which of the hold's hand-backs this is as the cursor counts them (handBack, which a
// take-over keeps; stateMaxHolds). It is logged only for a hand-back HandBackAfter admits
// (delivery.HeldMessage.HandBackAfter), and such a delivery logs no line of reportEvery and no
// refusedLine; a whole read it made logs its own line before it (finishWhole).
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
// snapshot key (snapshotKey), or by its subject, and none of them is empty.
const settingsKey = ""

// Intake applies every Legion daemon's state events to legion_observations from the durable
// bus.DispatchLegionStateDurable, while this process holds the durable's hold, and reads a
// daemon's state whole where the events cannot carry it (ReadReasonStart and the rest). It runs
// whenever Dispatch has NATS, whether or not the GitHub App is configured.
type Intake struct {
	pool    *store.Pool
	durable *delivery.HeldDurable
	// requests publishes a whole read's snapshot request (fetchSnapshot): the bus client NewIntake
	// delivers the durable on (busRequests). nil in ReadWhole's intake, whose read reads the
	// address alone (fetchWhole).
	requests requestPublisher
	// stored reads the state messages the notification stream holds and its last sequence on the
	// state lanes (Intake.fill, Intake.streamFloor): the bus client NewIntake delivers the durable
	// on. nil in ReadWhole's intake, whose fill answers fillUnavailable and whose reads read no
	// stream sequence.
	stored storedMessages
	// settingsWake is signalled on each write of a Legion setting (SettingsChannel); nil reads the
	// settings only at each take-over.
	settingsWake <-chan struct{}
	// clock is Dispatch's clock: a whole read's rows are stamped by its Now, and an owed read's
	// retry is spaced by it, and the deferred starting point of a wake or a take-over that found the
	// starting read not due runs on its AfterFunc (startLater). The accept and transfer bounds of a
	// snapshot's answer, a fetch's and a late one's, end on its WithTimeout (fetchSnapshot,
	// awaitAnswer). clock.Real, which newIntake sets; a test hands it the module's fake (clocktest),
	// which it moves.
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
	// RequestTimeout. A test gives its own intake's reads a shorter window with WithTimeout (the
	// rig's windowed), rather than replace http.DefaultTransport for every test of the process.
	stateOptions []Option
	// acceptBound is how long a whole read waits, from its snapshot request's publish, for the
	// daemon's answer to begin, before it reads the address in its place, and transferBound how
	// long it then waits for the answer's end (fetchSnapshot), each on the intake's clock:
	// contracts.LegionStateSnapshotAccept and RequestTimeout, which newIntake sets. maxReads is how
	// many whole reads may be in flight at once (takeRead), stateMaxReads. A test sets them on its
	// own intake before its reads begin, as it shortens firstRetry.
	acceptBound, transferBound time.Duration
	maxReads                   int
	// scanBudget is the most bytes of message payloads a scan of the stream holds (Intake.survey):
	// scanPayloadBudget, which newIntake sets. A test lowers it, so a scan reads its messages again
	// where it records them (Intake.full).
	scanBudget int
	// takeOverHook, when set, is handed takenOver's body at each take-over and runs it, at once or
	// later, so a test can hold the body back until the messages its schedule needs are keyed. Nil
	// outside tests: takenOver then runs its body itself.
	takeOverHook func(body func())
	// callQueued, when set, runs each time callRead has queued a project's starting point on the
	// project's runner and the durable took it, with the project, so a test counts the calls
	// queued. Nil outside tests.
	callQueued func(project string)
	// wakeHandled, when set, runs each time Run's wake loop has handled a signal of settingsWake,
	// once SettingsChanged has returned, so each configured project's starting point is queued by
	// then: a test knows from it that a wake it sent has been handled. Nil outside tests.
	wakeHandled func()
	// replayed, when set, runs in readWhole between the replay's commits and the snapshot's record,
	// so a test can stop the intake there, as a stop that comes between the two does. Nil outside
	// tests.
	replayed func()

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
	// snapshots is each read that waits for the answer to its snapshot request, by the request's id
	// (awaitSnapshot, deliverPart), a read cut short whose answer is still taken among them
	// (awaitLate), and readsInFlight how many whole reads are in flight (takeRead).
	snapshots     map[string]*snapshotWait
	readsInFlight int
	// gapAt is, for each project whose last fill stopped at a gap the stream does not hold, the
	// cursor's position where it stopped (fillPosition): a fill finds the gap again with no scan
	// while the cursor stands there (Intake.fill).
	gapAt map[string]fillPosition
	// named is, for each project whose last read deferred with its cursor at no stream position,
	// where the cursor stood and what that read's replay named (namedAt): the read made again names
	// none of it twice while the cursor stands there (Intake.replaySnapshot).
	named map[string]namedAt
}

// reportKey is one line of reportEvery for one project.
type reportKey struct {
	line, project string
}

// NewIntake builds the intake on natsClient, a client opened for it alone (a bus.Client holds one
// JetStream subscription), holding its durable under a hold and a consumer lease it takes on leases
// (ReserveLeases), publishing each whole read's snapshot request on it, reading back on it the
// state messages the stream holds past a cursor (Intake.fill), and reading the settings again on
// each signal of settingsWake: in the server, the shared listener's wake on SettingsChannel.
func NewIntake(natsClient *bus.Client, pool *store.Pool, leases delivery.DurableLeases, settingsWake <-chan struct{}) *Intake {
	in := newIntake(pool, settingsWake)
	in.requests = busRequests{client: natsClient}
	in.stored = busStoredMessages{client: natsClient}
	in.durable = delivery.NewHeldDurable(natsClient, leases, consumerConfig, in.messageKey, in.deliver, in.subscribing, in.takenOver)
	return in
}

// busRequests is the intake's requestPublisher in a program: its bus client, whose stored publish
// (bus.Client.PublishStoredAck) answers once the stream has stored the request, and whose
// bus.ErrUnacknowledged, a publish that went out with no acknowledgement, it answers as
// errRequestUnacknowledged.
type busRequests struct {
	client *bus.Client
}

func (b busRequests) publish(ctx context.Context, topic string, envelope contracts.Envelope, id string) error {
	_, err := b.client.PublishStoredAck(ctx, topic, envelope, id)
	if errors.Is(err, bus.ErrUnacknowledged) {
		return fmt.Errorf("%w: %w", errRequestUnacknowledged, err)
	}
	return err
}

// busStoredMessages is the intake's storedMessages in a program: its bus client, whose stored
// messages it answers as the package's own storedMessage.
type busStoredMessages struct {
	client *bus.Client
}

func (b busStoredMessages) NextStoredMessage(ctx context.Context, subject string, seq uint64) (storedMessage, error) {
	stored, err := b.client.NextStoredMessage(ctx, subject, seq)
	return storedMessage{Sequence: stored.Sequence, Subject: stored.Subject, Data: stored.Data}, err
}

func (b busStoredMessages) LastStoredSequence(ctx context.Context, subject string) (uint64, error) {
	return b.client.LastStoredSequence(ctx, subject)
}

// storedMessages reads the messages the notification stream stores: the first one at or after a
// stream sequence on a subject (wildcards allowed), nats.ErrMsgNotFound past the last, and the
// newest stream sequence on a subject, 0 for none. bus.Client's NextStoredMessage and
// LastStoredSequence are it, through busStoredMessages, each a request Dispatch's NATS user holds
// the grant of, and neither takes a message of the durable's window. NewIntake gives the intake
// its bus client so (Intake.stored).
type storedMessages interface {
	NextStoredMessage(ctx context.Context, subject string, seq uint64) (storedMessage, error)
	LastStoredSequence(ctx context.Context, subject string) (uint64, error)
}

// storedMessage is a message the notification stream stores, as storedMessages reads it back: its
// stream sequence, the subject it was published on, and its body.
type storedMessage struct {
	Sequence uint64
	Subject  string
	Data     []byte
}

// newIntake is an intake on pool, reading the settings again on each signal of settingsWake, with
// every field NewIntake makes but the durable and its bus client: the wall clock, the hand-back,
// the retry waits, the snapshot's bounds and every map. NewIntake completes it with the durable and
// the client, and ReadWhole uses it as it is: its read runs on no runner of a durable, reads the
// address alone, and reads no stream sequence.
func newIntake(pool *store.Pool, settingsWake <-chan struct{}) *Intake {
	return &Intake{pool: pool, settingsWake: settingsWake, clock: clock.Real(),
		handBackAfter: delivery.HeldMessage.HandBackAfter, firstRetry: applyFirstRetry, lastRetry: applyLastRetry,
		acceptBound: contracts.LegionStateSnapshotAccept, transferBound: RequestTimeout, maxReads: stateMaxReads, scanBudget: scanPayloadBudget,
		reported: map[reportKey]time.Time{}, waiting: newWaitingCounts(), reading: map[string]readInFlight{},
		snapshots: map[string]*snapshotWait{}, gapAt: map[string]fillPosition{}, named: map[string]namedAt{}}
}

// timeSource is the part of clock.Clock the intake reads (Intake.clock): Now; AfterFunc for the
// deferred starting point (startLater); and WithTimeout for the bounds of a snapshot's answer, the
// accept bound of which bounds its request's publish too (fetchSnapshot, awaitAnswer). It is a
// narrowing of clock.Clock, with Clock's own signatures, so clock.Real and the module's fake both
// fit it.
type timeSource interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) clock.Timer
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

// ReserveLeases reserves the intake's callers of the lease pool: three, as every held durable's
// (delivery.ReserveDurableLeases) - the consumer lease its take-over runs under, its hold's
// statements and its hold's renewal, each of bus.DispatchLegionStateDurable. The server reserves
// them while it wires itself, before the lease pool's callers are complete, whether or not it then
// starts the intake, so every configuration reserves the same callers.
func ReserveLeases(callers *store.LeaseCallers) (delivery.DurableLeases, error) {
	return delivery.ReserveDurableLeases(callers, bus.DispatchLegionStateDurable)
}

// StartIntake runs an Intake until ctx is cancelled, on a bus client of its own that connect opens
// under intakeConnectionName, and returns the error of a connect that fails with nothing started.
// leases is the intake's reservation of the lease pool (ReserveLeases), settingsWake the wake
// NewIntake reads the settings again on.
//
// The returned stop, called once ctx is cancelled, waits for Run, which returns once the intake has
// stopped delivering under the intakes' stop budget from ctx's end. Then it closes the client and
// waits for each hand-back finalizer Run left behind to release the hold
// (delivery.HeldDurable.Stop). A caller that closes the database pool after stop returns
// closes it under none of the intake's writes. A second call returns once the first has.
func StartIntake(ctx context.Context, connect func(name string) (*bus.Client, error), pool *store.Pool, leases delivery.DurableLeases, settingsWake <-chan struct{}) (stop func(), err error) {
	client, err := connect(intakeConnectionName)
	if err != nil {
		return nil, fmt.Errorf("connect the Legion state intake: %w", err)
	}
	intake := NewIntake(client, pool, leases, settingsWake)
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
					if in.wakeHandled != nil {
						in.wakeHandled()
					}
				}
			}
		})
	}
	in.durable.Run(ctx)
	wakes.Wait()
}

// SettingsChanged queues the starting point of each project with a read source on the project's
// runner (queueStartingPoints): a write of a Legion setting wakes it (SettingsChannel). A message
// that arrives meanwhile, a message of a store the project's cursor drops included, waits on the
// runner behind that starting point and is judged against the cursor it leaves. Whether the
// starting point reads the daemon whole, and when, is the read rule's (startingPoint,
// cursor.readFor). A process that does not hold the durable queues nothing: the process that holds
// it heard the same notification.
func (in *Intake) SettingsChanged(ctx context.Context) {
	in.queueStartingPoints(ctx, false)
}

// queueStartingPoints queues the starting point of each project with a read source on the
// project's runner (startingPoint): each project with an address, typed or retired, and each whose
// cursor follows BusIdentity (readSourceProjects). A write's wake (SettingsChanged) and each
// take-over (takenOver) queue them. address is whether each starting point asks too for the read of
// a typed address (ReadReasonAddress): a take-over passes true, so an address whose daemon took the
// release that answers the snapshot request while no process of this build held the durable
// retires, and a write's wake false. A read of the projects that fails queues nothing: a project
// with no starting point is read at its next message all the same, and the listener's wake fires
// again once it listens again.
func (in *Intake) queueStartingPoints(ctx context.Context, address bool) {
	projects, err := readSourceProjects(ctx, in.pool)
	if err != nil {
		if ctx.Err() == nil {
			in.logger().Warn("legion intake: read the projects of a Legion read source to check each project's starting point", "error", err)
		}
		return
	}
	for _, project := range projects {
		in.durable.Queue(project, func(ctx context.Context) { in.startingPoint(ctx, project, true, address) })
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
func (in *Intake) subscribing() {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.waiting = newWaitingCounts()
}

// takenOver is the durable's take-over callback (delivery.NewHeldDurable): once a take-over has
// bound the durable, its first creation included, it queues the starting points of a take-over
// (queueStartingPoints) on settingsKey's runner. The callback runs on the durable's run loop, which
// waits for it, so it only queues the read of the projects and does not make it. Where a test set
// takeOverHook, takenOver hands it that body to run instead of running it.
func (in *Intake) takenOver() {
	body := func() {
		in.durable.Queue(settingsKey, func(ctx context.Context) { in.queueStartingPoints(ctx, true) })
	}
	if in.takeOverHook != nil {
		in.takeOverHook(body)
		return
	}
	body()
}

// startingPoint reads project's daemon whole where its observations have no starting point
// (ReadReasonStart), where address is set and the project's address is typed, or where the cursor
// owes the read of its address, as a write of the same address leaves it (ReadReasonAddress), or
// where a read is owed and due and no message holds it, for the reasons it is owed for, and
// reads nothing otherwise (cursor.readFor, called with no message): where a message holds the owed
// read, the starting read included, the message's redelivery makes it. A settings change and a
// take-over queue it (queueStartingPoints), and so does a message of a store the project's cursor
// drops (callRead). It takes no starting point while a Dispatch process of an earlier build is in
// the fleet (startBlocked). It runs on the project's runner; a database step that fails is tried
// again in place until it succeeds or the handling ends. A key that is no Dispatch project is
// read nothing.
//
// wake is whether a write's wake or a take-over calls it (queueStartingPoints), and address
// whether the call asks for the read of a typed address, as a take-over's does. Such a call that
// finds the read it asks for, the starting read or the address's, not due, since the project's
// newest whole read began less than ReadRetryAfter ago, and no message holding it, queues the
// starting point once more for when the minute ends (startLater), asking for the same read, so the
// read is made then and not at the project's next message alone: the read rule answers such a call
// the time left until the read is due (readAnswer.later). Where a message holds the read, it
// queues nothing: that message's redelivery makes the read once it is due, and a deferred call
// would only join it. A wake or a take-over makes the read only where no message holds it
// (cursor.readFor). The deferred call and a message's call (callRead) pass wake false: each wake
// and each take-over defers one call at the most, and no timer recurs.
//
// A take-over's call for the read of a typed address that joins a message's hold records the
// address read owed (oweAgain, no holder of its own): a fill that takes every message the stream holds
// can take the gap read the holder held out of what is owed, and the holder's redelivery then makes
// the address read rather than no read at all.
//
// A read that a gap is among the reasons of, a gap read a stop left owed, say, has the cursor
// filled from the stream first (Intake.fill), on the lane the cursor's messages came on
// (cursor.streamSubject), or on every state lane where it names none, and the read rule then decides
// again on the cursor the fill left: where the stream holds every message past the cursor the gap
// is no longer owed, and the read is made only for the reasons left, if any. A later message that
// owes the gap read again makes another fill; a fill that stopped at a gap or was unavailable is
// made only once in the call.
func (in *Intake) startingPoint(ctx context.Context, project string, wake, address bool) {
	var pending fetchedRead
	var fill fillGate
	in.untilDone(ctx, nil, project, func(ctx context.Context) (outcome, error) {
		source, current, found, err := in.position(ctx, project)
		if err != nil || !found {
			return outcomeDone, err
		}
		reason := ""
		switch {
		case !current.follows(source.Identity()):
			reason = ReadReasonStart
		case address && source.typed(), slices.Contains(current.readReasons, ReadReasonAddress):
			reason = ReadReasonAddress
		}
		answer := current.readFor(reason, in.clock.Now(), 0, false, nil)
		if !answer.read {
			if answer.owe == ReadReasonAddress && current.readHolder != nil {
				if err := oweAgain(ctx, in.pool, project, source.Identity(), []string{answer.owe}); err != nil {
					return outcomeDone, err
				}
			}
			if wake && answer.later > 0 {
				in.startLater(project, answer.later, address)
			}
			return outcomeDone, nil
		}
		if blocked, err := in.startBlocked(ctx, answer.reason); err != nil || blocked {
			if blocked {
				in.reportEvery(earlierBuildLine, project)
			}
			return outcomeDone, err
		}
		read := answer.of(source)
		if fill.beforeRead(read) {
			subject := stateSubject
			if current.streamSubject != nil {
				subject = *current.streamSubject
			}
			return in.fillBefore(ctx, &fill, nil, project, subject)
		}
		recorded, _, err := in.readWhole(ctx, read, nil, &pending)
		if err != nil {
			return outcomeDone, err
		}
		if recorded == nil {
			return outcomeAgain, nil
		}
		return outcomeDone, nil
	})
}

// startLater queues project's starting point on the project's runner once more, d from now on
// the intake's clock (Intake.clock's AfterFunc), asking for the read of a typed address where
// address is set: the call of a wake or a take-over that found the read it asks for not due and
// held by no message (startingPoint). The deferred call defers no further call, and makes no read
// where a message holds the read by the time it runs (cursor.readFor). A process that no longer
// delivers from the durable when d ends queues nothing (delivery.HeldDurable.Queue), and the
// process that took the durable over has queued the starting point of its own take-over.
func (in *Intake) startLater(project string, d time.Duration, address bool) {
	in.clock.AfterFunc(d, func() {
		in.durable.Queue(project, func(ctx context.Context) { in.startingPoint(ctx, project, false, address) })
	})
}

// startBlocked reports whether a whole read made for reason is a starting point the intake does
// not take now: ReadReasonStart while a Dispatch process of an earlier build is in the fleet
// (processes.EarlierLegionIntake). Such a build reads every daemon whole each minute and writes
// its rows at its own clock, so a row of it could land after the starting point and after the
// events applied on it. A starting point it blocks reads nothing (startingPoint), and a message
// whose starting read it blocks is acknowledged unapplied (outcomeEarlierBuild): where the cursor
// names that message as the owed read's holder, it names no holder from then on, since the
// message is acknowledged with no read made (applyMessage). The next message, settings change or
// take-over after that process has left the fleet takes the starting point; no timer does.
func (in *Intake) startBlocked(ctx context.Context, reason string) (bool, error) {
	if reason != ReadReasonStart {
		return false, nil
	}
	return processes.EarlierLegionIntake(ctx, in.pool)
}

// messageKey keys a state message by the project its payload names, so one runner applies a
// project's messages one at a time, and counts it among the messages that wait on that runner
// (waiting). A message that arrives while stateMaxWaiting of its project's messages wait is keyed
// by the project's crowded key instead (crowdedKey), and is not counted: it waits on no read of the
// project (judgeCrowded). The fill a message past the cap queues, or the one its redelivery makes,
// takes it from the stream in order (Intake.fill). A message keyed to the runner that brings the
// messages keyed there and unfinished to stateKeepWaiting or more, the message that made the read among them,
// while a whole read made where no sequence gap stands holds the runner, cuts that read short
// (cutCrowded): the read is owed again and the messages behind it run in their order
// (Intake.readWhole). A message of a snapshot answer, one that carries a snapshot, is keyed by its
// project's snapshot key (snapshotKey) and is not counted either: it goes to the read that waits
// for it, which waits on the project's runner (deliverPart). A message whose envelope or payload
// does not decode, or that names no project, is keyed by its subject, and deliver reports it.
// payloadHead tells them apart, as it does for a fill.
func (in *Intake) messageKey(msg *natsgo.Msg) (string, *contracts.Envelope, bool) {
	envelope, project, snapshot := payloadHead(msg.Data)
	switch {
	case project == "":
		return msg.Subject, envelope, true
	case snapshot:
		return snapshotKey(project), envelope, true
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.waiting.projects[project] >= stateMaxWaiting {
		return crowdedKey(project), envelope, true
	}
	in.waiting.projects[project]++
	in.waiting.keyed[msg] = project
	in.cutCrowded(project)
	return project, envelope, true
}

// payloadHead decodes data, a message of a state lane, as far as the intake tells its messages
// apart: its envelope, nil where it does not decode, and the project its payload names, "" where
// the payload does not decode or names none, and whether the payload carries a snapshot, which a
// message of a snapshot answer does and a state message does not (presence). messageKey keys a
// message by it, and a fill skips by it each message of the stream that is no state message of its
// project (Intake.fill).
func payloadHead(data []byte) (envelope *contracts.Envelope, project string, snapshot bool) {
	var decoded contracts.Envelope
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil, "", false
	}
	var head struct {
		Project  string   `json:"project"`
		Snapshot presence `json:"snapshot"`
	}
	if err := json.Unmarshal([]byte(decoded.Payload), &head); err != nil {
		return &decoded, "", false
	}
	return &decoded, head.Project, bool(head.Snapshot)
}

// presence is whether a payload names a key at all, with a value other than null: payloadHead
// reads a message's snapshot by it, to tell an answer's message from a state message whatever the
// value holds, and copies none of it.
type presence bool

func (p *presence) UnmarshalJSON(value []byte) error {
	*p = string(value) != "null"
	return nil
}

// outcome is what one attempt at a message, or at a project's starting point, came to.
type outcome int

const (
	// outcomeDone is a message taken: its events above the position applied, or held while more of
	// its transaction is to come (holdPart), or none of them above the position. Or work finished.
	outcomeDone outcome = iota
	// outcomeDropped is a message for a key that is no Dispatch project (noProjectLine).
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
	// outcomeEarlierBuild is a message of a project with no starting point while a Dispatch
	// process of an earlier build is in the fleet (startBlocked).
	outcomeEarlierBuild
	// outcomeAgain is an attempt to make again at once: a whole read the project's setting moved
	// under, a message whose whole read was just made, or one whose cursor a fill from the stream
	// just filled (applyMessage).
	outcomeAgain
	// outcomeFill is a batch that found its message past the next sequence of the position before
	// the attempt had the cursor filled from the stream (applyBatch): applyMessage fills it
	// (fillFirst) and makes the attempt again. No attempt ends with it.
	outcomeFill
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
// (finished). A message on its project's snapshot key is a message of a snapshot answer, which
// goes to the read that waits for it and is acknowledged (deliverPart).
func (in *Intake) deliver(m delivery.HeldMessage) {
	if strings.HasPrefix(m.Key, snapshotKeyPrefix) {
		in.deliverPart(m)
		return
	}
	defer in.finished(m.Msg)
	message, err := decodeStateMessage(m.Envelope, m.Msg.Data)
	if err != nil {
		in.logger().Error("legion intake: decode a state message; acknowledging it", "subject", m.Msg.Subject, "error", err)
		m.Ack()
		return
	}
	ctx := m.Context()
	seq, delivered := deliveryOf(m.Msg)
	attempt := messageAttempt{message: message, bytes: len(m.Msg.Data), msg: m.Msg, seq: seq, delivered: delivered}
	step := func(ctx context.Context) (outcome, error) { return in.applyMessage(ctx, &attempt) }
	if strings.HasPrefix(m.Key, crowdedKeyPrefix) {
		step = func(ctx context.Context) (outcome, error) { return in.judgeCrowded(ctx, &attempt) }
	}
	result, finished := in.untilDone(ctx, m.Msg, message.Project, step)
	if !finished {
		in.logger().Warn("legion intake: the intake stopped before a state message was applied; handing it back",
			"project", message.Project, "seq", message.Seq)
		m.HandBack()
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
	m.Ack()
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
		in.reportEvery(noProjectLine, message.Project)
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
	case outcomeEarlierBuild:
		in.reportEvery(earlierBuildLine, message.Project, sequences...)
	}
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
