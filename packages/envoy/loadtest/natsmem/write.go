package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// publisher publishes asynchronously, with at most Config.PublishWindow publishes waiting for
// their acknowledgement at once, and keeps the first publish its stream refused or did not
// acknowledge within ackWait.
type publisher struct {
	js      jetstream.JetStream
	pending chan jetstream.PubAckFuture
	done    chan struct{}
	// err is drain's until done is closed.
	err error
}

// newPublisher opens a publisher on a JetStream context of its own, whose pending
// acknowledgements no other writer shares.
func (r *rig) newPublisher() (*publisher, error) {
	js, err := jetstream.New(r.nc,
		jetstream.WithPublishAsyncMaxPending(2*r.cfg.PublishWindow+2),
		jetstream.WithPublishAsyncTimeout(ackWait))
	if err != nil {
		return nil, fmt.Errorf("open JetStream for a writer: %w", err)
	}
	p := &publisher{js: js, pending: make(chan jetstream.PubAckFuture, r.cfg.PublishWindow), done: make(chan struct{})}
	go p.drain()
	return p, nil
}

// drain waits for each publish's acknowledgement in turn. A message that carries a Nats-Msg-Id
// header is idempotent under JetStream's duplicate window, so a transient ack timeout or leader
// change during a large fill is retried synchronously rather than aborting the fill; expectStored
// still verifies the exact stored message count afterward.
func (p *publisher) drain() {
	defer close(p.done)
	for future := range p.pending {
		select {
		case <-future.Ok():
		case err := <-future.Err():
			if msg := future.Msg(); msg != nil && msg.Header.Get(jetstream.MsgIDHeader) != "" && transientPublishErr(err) {
				if retryErr := p.retryIdempotent(msg); retryErr == nil {
					continue
				} else {
					err = retryErr
				}
			}
			if p.err == nil {
				p.err = fmt.Errorf("publish on %s: %w", future.Msg().Subject, err)
			}
		}
	}
}

func transientPublishErr(err error) bool {
	return errors.Is(err, nats.ErrTimeout) || errors.Is(err, jetstream.ErrNoStreamResponse) || strings.Contains(err.Error(), "timeout waiting for ack")
}

func (p *publisher) retryIdempotent(msg *nats.Msg) error {
	var err error
	for attempt := range 5 {
		if attempt > 0 {
			time.Sleep(time.Second)
		}
		ctx, cancel := context.WithTimeout(context.Background(), ackWait)
		_, err = p.js.PublishMsg(ctx, msg)
		cancel()
		if err == nil {
			return nil
		}
	}
	return err
}

// publish sends msg, waiting while the window is full, until ctx ends.
func (p *publisher) publish(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) error {
	future, err := p.js.PublishMsgAsync(msg, opts...)
	if err != nil {
		return fmt.Errorf("publish on %s: %w", msg.Subject, err)
	}
	select {
	case p.pending <- future:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// close waits for every publish's acknowledgement and returns the first refusal.
func (p *publisher) close() error {
	close(p.pending)
	<-p.done
	p.js.CleanupPublisher()
	return p.err
}

// SubjectShape is a form of subject that a subject-index fill writes.
type SubjectShape string

const (
	// IntakeDelivery is intake's delivery subject: a 32-character hex token and an attempt part,
	// which a longer length pads with zeros before its 1.
	IntakeDelivery SubjectShape = "envoy.intake.deliveries.github.<token>.<attempt>"
	// NotificationAgent is an agent's notification topic, whose id is 16 hex characters that a
	// longer length pads with zeros after them.
	NotificationAgent SubjectShape = "notifications.agent.<id>"
)

const (
	intakeDeliveryPrefix    = "envoy.intake.deliveries.github."
	notificationAgentPrefix = "notifications.agent."
)

// shapes are the shapes by the names the -subject-shape flag takes.
var shapes = map[string]SubjectShape{
	"intake-delivery":    IntakeDelivery,
	"notification-agent": NotificationAgent,
}

// known reports whether s is a shape the rig writes.
func (s SubjectShape) known() bool {
	return s == IntakeDelivery || s == NotificationAgent
}

// shortest is the length of s's subjects with no padding.
func (s SubjectShape) shortest() int {
	switch s {
	case IntakeDelivery:
		return len(intakeDeliveryPrefix) + 32 + len(".1")
	case NotificationAgent:
		return len(notificationAgentPrefix) + 16
	}
	return 0
}

// filter is the subject filter of a stream that holds every subject of s.
func (s SubjectShape) filter() string {
	switch s {
	case IntakeDelivery:
		return intakeDeliveryPrefix + "*.*"
	case NotificationAgent:
		return notificationAgentPrefix + "*"
	}
	return ""
}

// subject is s's i'th subject, padded to length where that is longer than s's shortest. Its
// token or id is i scrambled (mix), so the subjects share no more of their prefix than random
// tokens do, and two indexes never give one subject.
func (s SubjectShape) subject(i, length int) string {
	scrambled := mix(uint64(i))
	padding := strings.Repeat("0", max(length-s.shortest(), 0))
	switch s {
	case IntakeDelivery:
		return fmt.Sprintf("%s%016x%016x.%s1", intakeDeliveryPrefix, scrambled, mix(scrambled), padding)
	case NotificationAgent:
		return fmt.Sprintf("%s%016x%s", notificationAgentPrefix, scrambled, padding)
	}
	return ""
}

// mix is SplitMix64's finalizer: a bijection of the 64-bit integers, so distinct indexes give
// distinct tokens.
func mix(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

// payloadBytes makes distinct deterministic bytes for each message. Async publishing retains the
// message for retries, so a writer must not overwrite a shared zero-filled buffer between sends.
func payloadBytes(size, sequence int) []byte {
	payload := make([]byte, size)
	x := mix(uint64(sequence))
	for i := range payload {
		if i%8 == 0 {
			x = mix(x)
		}
		payload[i] = byte(x >> (8 * (i % 8)))
	}
	return payload
}

// messageID is the i'th Nats-Msg-Id of a per-id fill: i in decimal, zero-padded to length.
func messageID(i, length int) string {
	return fmt.Sprintf("%0*d", length, i)
}
