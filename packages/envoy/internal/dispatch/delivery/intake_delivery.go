package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/githubauthorityevents"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type intakeDelivery struct {
	nats      *bus.Client
	sub       *natsgo.Subscription
	keys      *keyedRunner[intakeMessage]
	key       func(*natsgo.Msg) (string, *contracts.Envelope, bool)
	hold      *duty.Hold
	holdClock clock.Clock
	subject   string
	handling  context.Context
	abandon   context.CancelFunc
	clock     intakeClock
	stopping  atomic.Bool
	stopped   sync.Once

	mu              sync.Mutex
	held            []*natsgo.Msg
	released        bool
	handBackAllowed bool
	handBacks       duty.Work
	everHandedBack  bool
	sealedSignal    chan struct{}
	settled         *atomic.Bool

	deliveryHooks
	tuning      *intakeTuning
	missed      func(missed, after, at uint64)
	lastStream  uint64
	lastPending uint64
	durable     string
}

type intakeMessage struct {
	msg      *natsgo.Msg
	envelope *contracts.Envelope
	key      string
	work     func(context.Context)
}

func (d *heldDurable) subscribeWith(handling context.Context, abandon context.CancelFunc, deliverSubject string) (*natsgo.Subscription, error) {
	delivery := &intakeDelivery{
		nats: d.nats, key: d.key, hold: d.hold, holdClock: d.holdClock, settled: d.settled, subject: deliverSubject,
		handling: handling, abandon: abandon, clock: d.clock, sealedSignal: make(chan struct{}), tuning: d.tuning, missed: d.missed,
		durable: d.name,
	}
	delivery.keys = newKeyedRunner(func(message intakeMessage) {
		if message.work != nil {
			message.work(delivery.handling)
			return
		}
		d.handle(delivery, message)
	})
	wanted := d.config(d.tuning)
	if d.subscribing != nil {
		d.subscribing()
	}
	sub, err := subscribeDurable(d.nats, wanted, deliverSubject, delivery.receive)
	if err != nil {
		abandon()
		d.nats.ReleaseFailed(wanted.FilterSubject)
		return nil, err
	}
	delivery.sub = sub
	d.mu.Lock()
	d.delivering = delivery
	d.mu.Unlock()
	if delivery.hold != nil {
		d.lossWatchers.Add(1)
		go d.watchLoss(delivery, delivery.hold)
	}
	return sub, nil
}

func (d *intakeDelivery) markSettled() {
	if d == nil || d.settled == nil {
		return
	}
	d.settled.Store(true)
}

func (d *intakeDelivery) settledBeforeRelease() bool {
	return d.settled != nil && d.settled.Load()
}

func subscribeDurable(client *bus.Client, wanted natsgo.ConsumerConfig, deliverSubject string, deliver natsgo.MsgHandler) (*natsgo.Subscription, error) {
	return client.Subscribe(bus.PushConsumer{
		Stream: bus.Stream, Name: wanted.Durable, FilterSubject: wanted.FilterSubject, DeliverSubject: deliverSubject,
	}, deliver)
}

const intakeStopBudget = 15 * time.Second

func (d *heldDurable) StopDelivering(ctx context.Context) {
	d.mu.Lock()
	delivery := d.delivering
	d.mu.Unlock()
	if delivery != nil {
		delivery.stop(ctx)
	}
}

func (d *intakeDelivery) stop(ctx context.Context) {
	d.stopping.Store(true)
	for _, waiting := range d.keys.stop() {
		if waiting.msg != nil {
			d.giveBack(waiting.msg)
		}
	}
	giveUp := context.AfterFunc(ctx, d.abandon)
	defer giveUp()
	d.tuning.runAfterStopArmed()
	d.stopped.Do(func() {
		draining, answered := callNATS(d.tuning, "drain the intake's subscription", func() (*natsgo.Subscription, error) {
			return d.nats.DrainSubscription(d.sub)
		})
		d.mu.Lock()
		if answered && draining != nil {
			d.handBackAllowed = true
		}
		d.mu.Unlock()
		d.keys.wait()
		d.mu.Lock()
		d.released = true
		held := d.held
		d.held = nil
		d.mu.Unlock()
		for _, msg := range held {
			d.handBack(msg)
		}
		if draining != nil {
			d.awaitDrain(draining)
		}
		d.seal()
		d.abandon()
	})
}

func (d *intakeDelivery) awaitDrain(draining *natsgo.Subscription) {
	waitedFrom := d.clock.Now()
	drained := draining.StatusChanged(natsgo.SubscriptionClosed)
	bound := d.clock.NewTimer(time.Duration(d.tuning.drainWait.Load()))
	defer bound.Stop()
	expired := false
	for {
		if !draining.IsValid() {
			return
		}
		changed, answered := callNATS(d.tuning, "take the intake's next connection event while the drain ends", func() (<-chan struct{}, error) {
			return d.nats.ConnectionChanged(), nil
		})
		lost := !answered || !d.natsConnected()
		if lost || expired || d.handling.Err() != nil {
			d.tuning.log.Error("dispatch delivery: the intake's subscription did not finish draining; unsubscribing it", "waited", d.clock.Now().Sub(waitedFrom), "connection_lost", lost)
			callNATS(d.tuning, "unsubscribe the intake's subscription", func() (struct{}, error) {
				return struct{}{}, draining.Unsubscribe()
			})
			return
		}
		check := d.clock.NewTimer(drainCheckEvery)
		select {
		case <-drained:
		case <-changed:
		case <-d.handling.Done():
		case <-bound.C():
			expired = true
		case <-check.C():
		}
		check.Stop()
	}
}

const drainCheckEvery = 10 * time.Millisecond

func callNATS[T any](tuning *intakeTuning, what string, call func() (T, error), attrs ...any) (value T, answered bool) {
	answers := make(chan T, 1)
	go func() {
		v, err := call()
		switch {
		case err == nil:
		case errors.Is(err, natsgo.ErrConnectionClosed):
			tuning.log.Info("dispatch delivery: "+what+": the connection had closed", append(attrs, "error", err)...)
		case errors.Is(err, natsgo.ErrReconnectBufExceeded):
			tuning.log.Info("dispatch delivery: "+what+": the connection is reconnecting, so the message is left with the durable for its ack wait", append(attrs, "error", err)...)
		default:
			tuning.log.Error("dispatch delivery: "+what, append(attrs, "error", err)...)
		}
		answers <- v
	}()
	wait := time.Duration(tuning.callWait.Load())
	timer := tuning.callClock.NewTimer(wait)
	defer timer.Stop()
	select {
	case value = <-answers:
		return value, true
	case <-timer.C():
		tuning.log.Warn(callLeftRunning, append(attrs, "call", what, "waited", wait)...)
		return value, false
	}
}

const callLeftRunning = "dispatch delivery: NATS did not answer a call in time, so it goes on without waiting for it"

func (d *intakeDelivery) giveBack(msg *natsgo.Msg) {
	d.mu.Lock()
	if !d.released {
		d.held = append(d.held, msg)
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()
	d.handBack(msg)
}

func (d *intakeDelivery) handBack(msg *natsgo.Msg) {
	if !d.holdCovers() {
		d.tuning.log.Warn("dispatch delivery: the hold no longer covers this delivery, so the message is left with the durable for the next holder's take-over",
			"subject", msg.Subject)
		return
	}
	if !d.mayHandBack() {
		d.tuning.log.Info("dispatch delivery: the hand-back is withheld, so the message is left with the durable", "subject", msg.Subject)
		return
	}
	d.publishHandBack(msg, 0)
}

func (d *intakeDelivery) handBackOwn(msg *natsgo.Msg, after time.Duration) bool {
	if !d.mayAnswer() {
		d.tuning.log.Warn("dispatch delivery: a stop began or the hold lapsed, so the message is left with the durable for the next holder's take-over",
			"subject", msg.Subject)
		return false
	}
	if !d.mayHandBack() {
		d.tuning.log.Info("dispatch delivery: a stop began, and NATS has not taken the stop's drain on a live link or did not confirm its connection, so the hand-back is withheld and the message is left with the durable",
			"subject", msg.Subject)
		return false
	}
	return d.publishHandBack(msg, after)
}

func (d *intakeDelivery) publishHandBack(msg *natsgo.Msg, after time.Duration) bool {
	d.runBeforeHandBackPublish()
	written, admitted := d.admitHandBack()
	if !admitted {
		d.tuning.log.Info(handBackSealed, "subject", msg.Subject)
		return false
	}
	d.runAfterHandBackAdmitted()
	callNATS(d.tuning, "hand a message back for redelivery", func() (struct{}, error) {
		defer func() {
			written()
			d.handBacks.Done()
		}()
		if err := msg.NakWithDelay(after); err != nil {
			return struct{}{}, err
		}
		metadata, _ := msg.Metadata()
		eventline.NewDurableAck(d.durable, msg.Subject, metadata, eventline.AckNak).Write()
		return struct{}{}, nil
	}, "subject", msg.Subject, "delay", after)
	return true
}

const handBackSealed = "dispatch delivery: the intake has stopped or lost its hold, so the hand-back is withheld and the message is left with the durable for the next holder's take-over"

func (d *intakeDelivery) admitHandBack() (written func(), admitted bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.handBacks.Begin(1) {
		return nil, false
	}
	d.everHandedBack = true
	return d.nats.MarkUnconfirmed(), true
}

func (d *intakeDelivery) seal() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.handBacks.Stopped() {
		return
	}
	d.handBacks.Stop()
	close(d.sealedSignal)
}

func (d *intakeDelivery) handBacksLanded() <-chan struct{} {
	if d == nil {
		return new(duty.Work).Idle()
	}
	return d.handBacks.Idle()
}

func (d *intakeDelivery) handedBack() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.everHandedBack
}

func (d *intakeDelivery) mayHandBack() bool {
	if !d.stopping.Load() {
		return true
	}
	d.mu.Lock()
	allowed := d.handBackAllowed
	d.mu.Unlock()
	if !allowed {
		return false
	}
	if d.natsConnected() {
		return true
	}
	d.mu.Lock()
	d.handBackAllowed = false
	d.mu.Unlock()
	return false
}

func (d *intakeDelivery) natsConnected() bool {
	return bus.ConnectionUp(d.nats.Connection())
}

func (d *intakeDelivery) acknowledge(msg *natsgo.Msg, outcome eventline.AckOutcome) {
	failed, answered := callNATS(d.tuning, "acknowledge message", func() (bool, error) {
		if err := msg.Ack(); err != nil {
			return true, err
		}
		metadata, _ := msg.Metadata()
		eventline.NewDurableAck(d.durable, msg.Subject, metadata, outcome).Write()
		return false, nil
	}, "subject", msg.Subject)
	if answered && failed {
		d.handBack(msg)
	}
}

func (d *intakeDelivery) receive(msg *natsgo.Msg) {
	d.checkMissed(msg)
	if d.stopping.Load() || !d.holdCovers() {
		d.giveBack(msg)
		return
	}
	key, envelope, wanted := d.key(msg)
	if !wanted {
		d.acknowledge(msg, eventline.AckAck)
		return
	}
	if !d.keys.run(key, intakeMessage{msg: msg, envelope: envelope, key: key}) {
		d.giveBack(msg)
	}
}

func (d *intakeDelivery) checkMissed(msg *natsgo.Msg) {
	if d.missed == nil {
		return
	}
	meta, err := msg.Metadata()
	if err != nil || meta.NumDelivered != 1 || meta.Sequence.Stream <= d.lastStream {
		return
	}
	if d.lastStream != 0 && meta.NumPending+1 < d.lastPending {
		d.missed(d.lastPending-1-meta.NumPending, d.lastStream, meta.Sequence.Stream)
	}
	d.lastStream, d.lastPending = meta.Sequence.Stream, meta.NumPending
}

func (d *intakeDelivery) holdCovers() bool {
	return (d.hold == nil || d.holdClock.Now().Before(d.hold.Deadline())) && !fencedOut(d.handling)
}

func (d *intakeDelivery) mayAnswer() bool {
	return !d.stopping.Load() && d.holdCovers()
}

func intakeKey(msg *natsgo.Msg, windowRepos []string, cancels []cancel.Entry) (key string, envelope *contracts.Envelope, wanted bool) {
	return intakeKeyWithAuthority(msg, windowRepos, cancels, 0)
}

func intakeKeyWithAuthority(msg *natsgo.Msg, windowRepos []string, cancels []cancel.Entry, authorityFrom uint64) (key string, envelope *contracts.Envelope, wanted bool) {
	tokens := strings.Split(msg.Subject, ".")
	if len(tokens) < 5 || tokens[0] != "notifications" || tokens[1] != "github" {
		return "", nil, false
	}
	window := slices.ContainsFunc(windowRepos, func(repo string) bool { return subjectNamesRepo(tokens, repo) })
	pullRequest := tokens[4] == "pr" && (len(tokens) == 6 || len(tokens) == 7 && (tokens[6] == "checks" || window && tokens[6] == "review"))
	mergeGroup := tokens[4] == "merge_group" && len(tokens) == 5 &&
		(window || slices.ContainsFunc(cancels, func(entry cancel.Entry) bool { return subjectNamesRepo(tokens, entry.Repo) }))
	workflow := tokens[4] == "workflow" && len(tokens) == 7
	branchPush := tokens[4] == "push" && len(tokens) == 7 && tokens[5] == "branch"
	authority := len(tokens) == 5 && githubauthorityevents.IsKind(tokens[4])
	if authority && authorityFrom != 0 {
		if meta, err := msg.Metadata(); err == nil && meta.Stream == bus.Stream && meta.Sequence.Stream >= authorityFrom {
			return "", nil, false
		}
	}
	mergeConflict := window && tokens[4] == "stream" && len(tokens) == 7 && tokens[6] == "merge_conflict"
	readiness := len(tokens) == 5 && tokens[4] == contracts.GithubReadinessKind &&
		(window || tokens[3] == contracts.GithubOrganizationSegment && slices.ContainsFunc(windowRepos, func(repo string) bool {
			owner, _, err := refs.SplitGitHubRepo(repo)
			return err == nil && strings.EqualFold(contracts.SanitizeSubjectSegment(owner), tokens[2])
		}))
	if !pullRequest && !mergeGroup && !workflow && !branchPush && !authority && !mergeConflict && !readiness {
		return "", nil, false
	}
	decoded, err := decodeEnvelope(msg.Data)
	if err != nil {
		return subjectKey(msg.Subject, tokens), nil, true
	}
	if authority {
		decoded.Topic = msg.Subject
	}
	var event struct {
		Kind  string `json:"kind"`
		Repo  string `json:"repo"`
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal([]byte(decoded.Payload), &event); err != nil {
		return subjectKey(msg.Subject, tokens), &decoded, true
	}
	if !subjectNamesRepo(tokens, event.Repo) {
		return "", nil, false
	}
	// While the listener copies CI events, it sends one of these for each check run and commit status,
	// well over a thousand a minute for one repository. Applied one after another under that
	// repository's key, they fill every place of the durable, and its pull requests wait behind them.
	if readiness && readinessOfACheck(event.Kind) {
		return "", nil, false
	}
	if workflow {
		return "workflow " + event.Repo + "#" + event.RunID, &decoded, true
	}
	return subjectKey(msg.Subject, tokens), &decoded, true
}

func subjectKey(subject string, tokens []string) string {
	switch tokens[4] {
	case "pr", "stream":
		return "pr " + tokens[2] + "/" + tokens[3] + "#" + tokens[5]
	case "push":
		return "push " + tokens[2] + "/" + tokens[3]
	case "merge_group":
		return "merge_group " + tokens[2] + "/" + tokens[3]
	case contracts.GithubReadinessKind:
		return "readiness " + tokens[2] + "/" + tokens[3]
	case githubauthorityevents.KindRepository, githubauthorityevents.KindInstallation,
		githubauthorityevents.KindInstallationRepositories, githubauthorityevents.KindAuthorization:
		return "github_authority " + tokens[2] + "/" + tokens[3]
	}
	return "workflow " + subject
}

func (t *intakeTuning) admitsRepository(subject string) bool {
	if t.repository == "" {
		return true
	}
	tokens := strings.SplitN(subject, ".", 5)
	return len(tokens) == 5 && subjectNamesRepo(tokens, t.repository)
}

func (t *intakeTuning) repositorySubjectPrefix() string {
	owner, name, err := refs.SplitGitHubRepo(t.repository)
	if err != nil {
		return ""
	}
	return "notifications.github." + strings.ToLower(contracts.SanitizeSubjectSegment(owner)+"."+contracts.SanitizeSubjectSegment(name)) + "."
}

func subjectNamesRepo(tokens []string, repo string) bool {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return true
	}
	return strings.EqualFold(contracts.SanitizeSubjectSegment(owner), tokens[2]) &&
		strings.EqualFold(contracts.SanitizeSubjectSegment(name), tokens[3])
}

var decodeEnvelope = func(data []byte) (contracts.Envelope, error) {
	var envelope contracts.Envelope
	err := json.Unmarshal(data, &envelope)
	return envelope, err
}
