package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

type publisher struct {
	js      jetstream.JetStream
	pending chan jetstream.PubAckFuture
	done    chan struct{}
	err     error
}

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

func (p *publisher) close() error {
	close(p.pending)
	<-p.done
	p.js.CleanupPublisher()
	return p.err
}

// The request goes through bus.RequestConfirmedOnConn, so a reply the connection's loss dropped
// fails at that loss (bus.ErrRequestLostWithConnection) rather than at apiTimeout.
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
	answer, err := bus.RequestConfirmedOnConn(askCtx, nc, "$JS.API.STREAM.SNAPSHOT."+stream, request)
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

var shapes = map[string]SubjectShape{
	"intake-delivery":    IntakeDelivery,
	"notification-agent": NotificationAgent,
}

func (s SubjectShape) known() bool {
	return s == IntakeDelivery || s == NotificationAgent
}

func (s SubjectShape) shortest() int {
	switch s {
	case IntakeDelivery:
		return len(intakeDeliveryPrefix) + 32 + len(".1")
	case NotificationAgent:
		return len(notificationAgentPrefix) + 16
	}
	return 0
}

func (s SubjectShape) filter() string {
	switch s {
	case IntakeDelivery:
		return intakeDeliveryPrefix + "*.*"
	case NotificationAgent:
		return notificationAgentPrefix + "*"
	}
	return ""
}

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

func mix(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

func messageID(i, length int) string {
	return fmt.Sprintf("%0*d", length, i)
}
