//go:build unix

package intakeprocessor_test

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/pending"
	"github.com/sjawhar/envoy/internal/intake/processor"
)

// stepBound bounds each wait of a step for what the processor does next: a processor that
// disagrees with the model fails the step naming what it did not do, well within the formal-models
// leg's limit.
const stepBound = 30 * time.Second

// The kinds of a held call: a publish of an envelope of the GitHub lane, a try of the CI lane by a
// delivery's handling, and a try of the CI lane by the pending durable's take of a copy.
const (
	publishCall = "publish"
	laneCall    = "lane"
	drainCall   = "drain"
)

// The outcomes a step answers a held call with.
const (
	outcomeStore   = "store"
	outcomeRefuse  = "refuse"
	outcomeFail    = "fail"
	outcomePublish = "publish"
)

// call is one publish the processor makes of a delivery of the model, held until a step answers
// it: its kind, the model's name of its delivery, the topic of an envelope, and where the answer
// comes.
type call struct {
	kind, delivery, topic string
	answer                chan answer
	taken                 bool
}

// answer is a step's answer to a call: what the publish does, where the publisher says what it
// did, and, for an envelope, what lets the processor's publish return.
type answer struct {
	outcome string
	done    chan error
	release chan struct{}
}

func newAnswer(outcome string) answer {
	return answer{outcome: outcome, done: make(chan error, 1), release: make(chan struct{})}
}

// calls is every call the processor holds now.
type calls struct {
	mu   sync.Mutex
	held []*call
}

// hold registers a call and waits for its answer, or for ctx, the processor's, to end.
func (c *calls) hold(ctx context.Context, kind, delivery, topic string) (answer, error) {
	held := &call{kind: kind, delivery: delivery, topic: topic, answer: make(chan answer, 1)}
	c.mu.Lock()
	c.held = append(c.held, held)
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.held = slices.DeleteFunc(c.held, func(other *call) bool { return other == held })
		c.mu.Unlock()
	}()
	select {
	case a := <-held.answer:
		return a, nil
	case <-ctx.Done():
		return answer{}, ctx.Err()
	}
}

// take waits until the processor holds a call of kind of delivery on topic that no step took, and
// takes it.
func (c *calls) take(kind, delivery, topic string) (*call, error) {
	var taken *call
	err := within(fmt.Sprintf("the processor's %s of %s %s", kind, delivery, topic), func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, held := range c.held {
			if !held.taken && held.kind == kind && held.delivery == delivery && held.topic == topic {
				held.taken, taken = true, held
				return true
			}
		}
		return false
	})
	return taken, err
}

// answerCall answers the call of kind of delivery on topic with outcome, and waits until the
// publisher has done what it says.
func (c *calls) answerCall(kind, delivery, topic, outcome string) (answer, error) {
	held, err := c.take(kind, delivery, topic)
	if err != nil {
		return answer{}, err
	}
	a := newAnswer(outcome)
	held.answer <- a
	return a, received(fmt.Sprintf("the processor's %s of %s %s, answered %s", kind, delivery, topic, outcome), a.done)
}

// within waits until holds, polling, for at most stepBound.
func within(what string, holds func() bool) error {
	deadline := time.Now().Add(stepBound)
	for !holds() {
		if time.Now().After(deadline) {
			return fmt.Errorf("gave up after %s waiting for %s", stepBound, what)
		}
		time.Sleep(10 * time.Millisecond)
	}
	return nil
}

// received waits for the error done carries, for at most stepBound.
func received(what string, done <-chan error) error {
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return nil
	case <-time.After(stepBound):
		return fmt.Errorf("gave up after %s waiting for %s", stepBound, what)
	}
}

// heldPublisher is the processor's publisher with each envelope of a delivery of the model held
// until a step answers it, and then held again, once it is stored or refused, until the step that
// lets the handling go on lets the processor's publish return. Any other envelope, such as a
// settlement, goes through at once.
type heldPublisher struct {
	under processor.Publisher
	w     *world
}

func (p heldPublisher) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	d := p.w.deliveryOfKey(item.DedupeKey)
	if d == nil {
		return p.under.PublishEachWithin(ctx, item, published)
	}
	a, err := p.w.calls.hold(ctx, publishCall, d.name, item.Topic)
	if err != nil {
		return err
	}
	result := fmt.Errorf("%w: the model refused the envelope on %s for good", bus.ErrRefused, item.Topic)
	var stored error
	if a.outcome == outcomeStore {
		result = p.under.PublishEachWithin(ctx, item, published)
		stored = result
	}
	a.done <- stored
	select {
	case <-a.release:
		return result
	case <-ctx.Done():
		return ctx.Err()
	}
}

// heldLane is the processor's CI-lane publisher with each publication of a delivery of the model
// held until a step answers it: published, failed as a full ENVOY_CI_EVENTS fails the lane, or
// refused for good as a publication too large is.
type heldLane struct {
	under pending.Publisher
	w     *world
}

func (p heldLane) PublishCIObservation(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error) {
	d := p.w.deliveryOfGUID(item.SourceEventID)
	if d == nil {
		return p.under.PublishCIObservation(ctx, item)
	}
	kind := laneCall
	if fromPendingDurable() {
		kind = drainCall
	}
	a, err := p.w.calls.hold(ctx, kind, d.name, "")
	if err != nil {
		return bus.StoredAck{}, err
	}
	var ack bus.StoredAck
	var published error
	switch a.outcome {
	case outcomePublish:
		ack, err = p.under.PublishCIObservation(ctx, item)
		published = err
	case outcomeFail:
		err = fmt.Errorf("%w: the model failed the lane", bus.ErrCIStreamFull)
	default:
		err = fmt.Errorf("%w: the model refused the publication for good", bus.ErrTooLarge)
	}
	a.done <- published
	return ack, err
}

// fromPendingDurable reports whether the calling goroutine is the pending durable's take of a copy
// (pending.Lane.take) rather than a delivery's handling (pending.Lane.Handle): the lane publishes
// both through the one publisher, and a delivery redelivered while a copy of it waits in the
// pending stream can try both at once.
func fromPendingDurable() bool {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, "/intake/pending.(*Lane).take") {
			return true
		}
		if !more {
			return false
		}
	}
}

// The wire the replay holds: each acknowledgement of a delivery on the GitHub durable, and each
// write of a copy to the pending stream.
const (
	ackPrefix  = "$JS.ACK." + bus.IntakeDeliveriesStream + "." + bus.IntakeGitHubDurable + "."
	copyPrefix = bus.IntakeCIPendingSubjects + ".github."
)

// wire is what the processor sent that the replay's wire proxy dropped: each acknowledgement of a
// delivery and each copy's write, in the order sent. A step sends one again from the rig's own
// connection, with the processor's own reply subject, so the processor reads the server's own
// answer.
type wire struct {
	mu     sync.Mutex
	acks   []*natsgo.Msg
	copies []*natsgo.Msg
}

// before is the proxy's hook: it drops and keeps each acknowledgement and each copy's write.
func (h *wire) before(msg *natsgo.Msg) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case string(msg.Data) == "+ACK" && strings.HasPrefix(msg.Subject, ackPrefix):
		h.acks = append(h.acks, msg)
	case strings.HasPrefix(msg.Subject, copyPrefix):
		h.copies = append(h.copies, msg)
	default:
		return true
	}
	return false
}

// reset forgets what a killed processor sent.
func (h *wire) reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.acks, h.copies = nil, nil
}

// take waits until the processor has sent a message of list that of names d's, and takes it.
func (h *wire) take(what string, list *[]*natsgo.Msg, of func(*natsgo.Msg) bool) (*natsgo.Msg, error) {
	var taken *natsgo.Msg
	err := within(what, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		for i, msg := range *list {
			if of(msg) {
				taken = msg
				*list = slices.Delete(*list, i, i+1)
				return true
			}
		}
		return false
	})
	return taken, err
}

// ackSequence is the delivery stream's sequence of the message an acknowledgement subject names:
// $JS.ACK.<stream>.<durable>.<delivered>.<stream sequence>.<durable sequence>.<time>.<pending>.
func ackSequence(subject string) (string, bool) {
	tokens := strings.Split(subject, ".")
	if len(tokens) != 9 {
		return "", false
	}
	return tokens[5], true
}
