<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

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

// drain waits for each publish's acknowledgement in turn.
func (p *publisher) drain() {
	defer close(p.done)
	for future := range p.pending {
		select {
		case <-future.Ok():
		case err := <-future.Err():
			if p.err == nil {
				p.err = fmt.Errorf("publish on %s: %w", future.Msg().Subject, err)
			}
		}
	}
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

// snapshot reads stream's snapshot as a backup does, through the JetStream API
// ($JS.API.STREAM.SNAPSHOT, which nats.go does not wrap), acknowledging each chunk and keeping
// none, and returns how many bytes it received. The stream's leader writes the snapshot.
func snapshot(ctx context.Context, nc *nats.Conn, stream string) (int64, error) {
	inbox := nats.NewInbox()
	chunks, err := nc.SubscribeSync(inbox)
	if err != nil {
		return 0, fmt.Errorf("snapshot %s: subscribe: %w", stream, err)
	}
	defer func() { _ = chunks.Unsubscribe() }()
	request, err := json.Marshal(map[string]any{"deliver_subject": inbox, "no_consumers": true})
	if err != nil {
		return 0, fmt.Errorf("snapshot %s: %w", stream, err)
	}
	askCtx, cancel := context.WithTimeout(ctx, apiTimeout)
	answer, err := nc.RequestWithContext(askCtx, "$JS.API.STREAM.SNAPSHOT."+stream, request)
	cancel()
	if err != nil {
		return 0, fmt.Errorf("snapshot %s: %w", stream, err)
	}
	var started struct {
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &started); err != nil {
		return 0, fmt.Errorf("snapshot %s: %w: %s", stream, err, answer.Data)
	}
	if started.Error != nil {
		return 0, fmt.Errorf("snapshot %s: %w", stream, started.Error)
	}
	var received int64
	for {
		chunk, err := chunks.NextMsgWithContext(ctx)
		if err != nil {
			return received, fmt.Errorf("snapshot %s: %w", stream, err)
		}
		if len(chunk.Data) == 0 {
			// The last message is empty, with status 204, or another status where the snapshot
			// failed (nats-server 2.15.3 jetstream_api.go, streamSnapshot).
			if status := chunk.Header.Get("Status"); status != "" && status != "204" {
				return received, fmt.Errorf("snapshot %s: the server ended it with %s %s", stream, status, chunk.Header.Get("Description"))
			}
			return received, nil
		}
		received += int64(len(chunk.Data))
		if chunk.Reply != "" {
			if err := nc.Publish(chunk.Reply, nil); err != nil {
				return received, fmt.Errorf("snapshot %s: acknowledge a chunk: %w", stream, err)
			}
		}
	}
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

// messageID is the i'th Nats-Msg-Id of a per-id fill: i in decimal, zero-padded to length.
func messageID(i, length int) string {
	return fmt.Sprintf("%0*d", length, i)
}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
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
// acknowledgements no other writer shares. ctx bounds its drain and retries, not a pacing window.
func (r *rig) newPublisher(ctx context.Context) (*publisher, error) {
	js, err := jetstream.New(r.nc,
		jetstream.WithPublishAsyncMaxPending(2*r.cfg.PublishWindow+2),
		jetstream.WithPublishAsyncTimeout(ackWait))
	if err != nil {
		return nil, fmt.Errorf("open JetStream for a writer: %w", err)
	}
	p := &publisher{js: js, pending: make(chan jetstream.PubAckFuture, r.cfg.PublishWindow), done: make(chan struct{})}
	go p.drain(ctx)
	return p, nil
}

// drain waits for each publish's acknowledgement in turn. A message that carries a Nats-Msg-Id
// header is idempotent under JetStream's duplicate window, so a transient ack timeout or leader
// change during a large fill is retried synchronously rather than aborting the fill; expectStored
// still verifies the exact stored message count afterward.
func (p *publisher) drain(ctx context.Context) {
	defer func() {
		if p.err == nil {
			p.err = ctx.Err()
		}
		close(p.done)
	}()
	for future := range p.pending {
		select {
		case ack := <-future.Ok():
			if ack == nil || ack.Duplicate {
				if p.err == nil {
					p.err = fmt.Errorf("first-attempt publish received no fresh acknowledgement on %s", future.Msg().Subject)
				}
			}
		case err := <-future.Err():
			if msg := future.Msg(); msg != nil && msg.Header.Get(jetstream.MsgIDHeader) != "" && transientPublishErr(err) {
				if retryErr := p.retryIdempotent(ctx, msg); retryErr == nil {
					continue
				} else {
					err = retryErr
				}
			}
			if p.err == nil {
				p.err = fmt.Errorf("publish on %s: %w", future.Msg().Subject, err)
			}
		case <-ctx.Done():
			return
		}
	}
}

func transientPublishErr(err error) bool {
	return errors.Is(err, nats.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, jetstream.ErrNoStreamResponse) || errors.Is(err, jetstream.ErrAsyncPublishTimeout)
}

func (p *publisher) retryIdempotent(ctx context.Context, msg *nats.Msg) error {
	var err error
	for attempt := range 5 {
		if attempt > 0 {
			if err := wait(ctx, time.Second); err != nil {
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		ackCtx, cancel := context.WithTimeout(ctx, ackWait)
		_, err = p.js.PublishMsg(ackCtx, msg)
		cancel()
		if err == nil || !transientPublishErr(err) {
			return err
		}
	}
	return err
}

// publish sends msg until ctx ends. Once issued, its acknowledgement is queued even if the
// pacing window ends; only cancellation of the publisher's run can abandon it.
func (p *publisher) publish(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	future, err := p.js.PublishMsgAsync(msg, opts...)
	if err != nil {
		return fmt.Errorf("publish on %s: %w", msg.Subject, err)
	}
	select {
	case p.pending <- future:
		return nil
	case <-p.done:
		return p.err
	}
}

// close waits for every publish's acknowledgement or the run's cancellation, and returns its error.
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
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
