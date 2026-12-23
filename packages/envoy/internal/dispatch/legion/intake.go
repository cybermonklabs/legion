//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package legion

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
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

const intakeConnectionName = "dispatch-legion-intake"

const stateSubject = contracts.LegionNoticeTopicPrefix + "*" + contracts.LegionStateSuffix

const (
	stateAckWait       = 2 * time.Minute
	stateMaxAckPending = 256
)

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

const (
	droppedLine      = "legion intake: a state message for a project with no Legion setting is dropped"
	noStoreLine      = "legion intake: a state message is dropped while no good whole read has given its project a store"
	otherStoreLine   = "legion intake: a state message of another store than the starting point's is dropped"
	forgottenLine    = "legion intake: a state message of the daemon the project's Legion setting named before is dropped"
	unfollowedLine   = "legion intake: a state message that does not follow the cursor is dropped while a whole read is owed"
	beyondLine       = "legion intake: a state message past the sequence of the whole read it called for is dropped"
	crowdedLine      = "legion intake: a state message is dropped while its project's runner has the most messages waiting and a whole read is owed"
	earlierBuildLine = "legion intake: a Dispatch process of an earlier build is in the fleet, so no starting point is taken"
)

const refusedLine = "legion intake: the database refuses a state message for good, so it is finished and the project is read whole"

const heldLine = "legion intake: a state message goes back to the stream until its project's owed whole read is due"

const writeReleasedLine = "legion intake: a write or a delete of the project's Legion setting ended a state message's hold of the owed whole read, so it is acknowledged unapplied"

const releasedLine = "legion intake: a state message went back to the stream the most times allowed for its project's owed whole read, so it is acknowledged and the read stays owed"

const (
	dropLogEvery = time.Hour
	pruneEvery   = time.Hour
)

const (
	applyFirstRetry = time.Second
	applyLastRetry  = 30 * time.Second
)

const settingsKey = ""

type Intake struct {
	pool                  *store.Pool
	durable               *delivery.HeldDurable
	settingsWake          <-chan struct{}
	clock                 timeSource
	handBackAfter         func(delivery.HeldMessage, time.Duration) bool
	firstRetry, lastRetry time.Duration
	log                   *slog.Logger
	stateOptions          []Option
	stateReaders          StateReaders
	takeOverHook          func(body func())
	callQueued            func(project string)
	wakeHandled           func()

	mu       sync.Mutex
	reported map[reportKey]time.Time
	pruned   time.Time
	waiting  waitingCounts
	reading  map[string]readInFlight
}

type reportKey struct {
	line, project string
}

func NewIntake(natsClient *bus.Client, pool *store.Pool, leases delivery.DurableLeases, settingsWake <-chan struct{}, readers StateReaders, options ...delivery.IntakeOption) *Intake {
	in := newIntake(pool, settingsWake, readers)
	in.durable = delivery.NewHeldDurable(natsClient, leases, consumerConfig, in.messageKey, in.deliver, in.subscribing, in.takenOver, options...)
	return in
}

func newIntake(pool *store.Pool, settingsWake <-chan struct{}, readers StateReaders) *Intake {
	return &Intake{pool: pool, settingsWake: settingsWake, stateReaders: readers, clock: clock.Real(),
		handBackAfter: delivery.HeldMessage.HandBackAfter, firstRetry: applyFirstRetry, lastRetry: applyLastRetry,
		reported: map[reportKey]time.Time{}, waiting: newWaitingCounts(), reading: map[string]readInFlight{}}
}

type timeSource interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) clock.Timer
}

func ReserveLeases(callers *store.LeaseCallers) (delivery.DurableLeases, error) {
	return delivery.ReserveDurableLeases(callers, bus.DispatchLegionStateDurable)
}

func StartIntake(ctx context.Context, connect func(name string) (*bus.Client, error), pool *store.Pool, leases delivery.DurableLeases, settingsWake <-chan struct{}, readers StateReaders, options ...delivery.IntakeOption) (stop func(), err error) {
	client, err := connect(intakeConnectionName)
	if err != nil {
		return nil, fmt.Errorf("connect the Legion state intake: %w", err)
	}
	intake := NewIntake(client, pool, leases, settingsWake, readers, options...)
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

func (in *Intake) subscribing() {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.waiting = newWaitingCounts()
}

func (in *Intake) takenOver() {
	body := func() { in.durable.Queue(settingsKey, in.SettingsChanged) }
	if in.takeOverHook != nil {
		in.takeOverHook(body)
		return
	}
	body()
}

func (in *Intake) startingPoint(ctx context.Context, project string, wake bool) {
	var pending *wholeRead
	in.untilDone(ctx, nil, project, func(ctx context.Context) (outcome, error) {
		setting, current, found, err := in.position(ctx, project)
		if err != nil || !found {
			return outcomeDone, err
		}
		reason := ""
		if !current.follows(setting.StateURL) {
			reason = ReadReasonStart
		}
		answer := current.readFor(reason, in.clock.Now(), 0, false, nil)
		if !answer.read {
			if wake && answer.later > 0 {
				in.startLater(project, answer.later)
			}
			return outcomeDone, nil
		}
		if blocked, err := in.startBlocked(ctx, answer.reason); err != nil || blocked {
			if blocked {
				in.reportEvery(earlierBuildLine, project)
			}
			return outcomeDone, err
		}
		recorded, err := in.readWhole(ctx, answer.of(setting), &pending)
		if err != nil {
			return outcomeDone, err
		}
		if recorded == nil {
			return outcomeAgain, nil
		}
		return outcomeDone, nil
	})
}

func (in *Intake) startLater(project string, d time.Duration) {
	in.clock.AfterFunc(d, func() {
		in.durable.Queue(project, func(ctx context.Context) { in.startingPoint(ctx, project, false) })
	})
}

func (in *Intake) startBlocked(ctx context.Context, reason string) (bool, error) {
	if reason != ReadReasonStart {
		return false, nil
	}
	return processes.EarlierLegionIntake(ctx, in.pool)
}

func (in *Intake) messageKey(msg *natsgo.Msg) (string, *contracts.Envelope, bool) {
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		return msg.Subject, nil, true
	}
	var head struct {
		Project string `json:"project"`
	}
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

type outcome int

const (
	outcomeDone outcome = iota
	outcomeDropped
	outcomeNoStore
	outcomeOtherStore
	outcomeForgotten
	outcomeReleased
	outcomeCrowded
	outcomeUnfollowed
	outcomeBeyond
	outcomeEarlierBuild
	outcomeAgain
)

func (in *Intake) deliver(m delivery.HeldMessage) {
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
		in.reportEvery(droppedLine, message.Project)
	case outcomeNoStore:
		in.reportEvery(noStoreLine, message.Project, append(sequences, "stateId", message.StateID)...)
	case outcomeForgotten:
		if !attempt.cursor.marks(message.StateID) {
			in.reportEvery(forgottenLine, message.Project, append(sequences, "stateId", message.StateID)...)
			break
		}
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

func (in *Intake) applyBackoff() retry.Backoff {
	return retry.Backoff{Base: in.firstRetry, Cap: in.lastRetry}
}

func (in *Intake) inProgress(msg *natsgo.Msg) {
	if msg == nil {
		return
	}
	if err := msg.InProgress(); err != nil {
		in.logger().Warn("legion intake: tell NATS a state message is still in hand", "subject", msg.Subject, "error", err)
	}
}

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

func (in *Intake) logger() *slog.Logger {
	if in.log != nil {
		return in.log
	}
	return slog.Default()
}

func logValue[T any](value *T) any {
	if value == nil {
		return "none"
	}
	return *value
}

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
