package publish

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ProgramMessage is one message of a program (package program), with the id under which the stream keeps one
// copy of it. Publish the same ProgramMessage again after an *Outage: a second one made from the same envelope
// has another id, and the stream stores it beside the first.
//
// The id is random and no caller gives it. The stream drops a message under an id that it holds already, on
// whatever subject, so whoever can guess the id of a program's message can make that message vanish.
type ProgramMessage struct {
	topic string
	id    Nonce
	body  []byte
}

// NewProgramMessage is env as a program's message on the topic that env names. It returns a *Refused for a
// topic that no program publishes on (native.ProgramTopicPrefix), for a source other than "program", and for
// an envelope that its readers refuse. Each of them refuses one with a role, and the program would not hear of
// it.
func NewProgramMessage(env listenerwire.Envelope) (ProgramMessage, error) {
	if err := checkProgramTopic(env.Topic); err != nil {
		return ProgramMessage{}, &Refused{Reason: ReasonSubject, Subject: env.Topic, Err: err}
	}
	body, err := programBody(env)
	if err != nil {
		return ProgramMessage{}, &Refused{Reason: ReasonEnvelope, Subject: env.Topic, Err: err}
	}
	return ProgramMessage{topic: env.Topic, id: NewNonce(), body: body}, nil
}

func checkProgramTopic(topic string) error {
	if !strings.HasPrefix(topic, native.ProgramTopicPrefix) {
		return fmt.Errorf("a program publishes only under %s", native.ProgramTopicPrefix)
	}
	if len(topic) > native.SubjectMaxBytes {
		return fmt.Errorf("the topic has %d bytes, more than %d", len(topic), native.SubjectMaxBytes)
	}
	if part, refused := native.RefusedSubjectPart(topic); refused {
		return fmt.Errorf("the topic has the part %q, and a message goes to one topic with no wildcard, space or empty part", part)
	}
	return nil
}

func programBody(env listenerwire.Envelope) ([]byte, error) {
	if env.Role != "" {
		return nil, fmt.Errorf("the envelope names the role %q, and a program's message goes to no role", env.Role)
	}
	if !native.PublisherSourceAllowed(env.Source, env.Topic) {
		return nil, fmt.Errorf("the envelope's source is %q, and a program's message has the source \"program\"", env.Source)
	}
	return envelopeBody(env.Topic, env)
}

// StoredProgram is Stored for a program's message, over the program's own connection. It is refused with
// ReasonOutsideGrant until the program has signed in with a record that names the topic.
func (p *Publisher) StoredProgram(ctx context.Context, m ProgramMessage) (Stored, error) {
	if m.id == "" {
		return Stored{}, &Refused{Reason: ReasonPublicationID, Subject: m.topic, Err: errors.New("NewProgramMessage did not make this message")}
	}
	return p.publish(ctx, m.topic, string(m.id), m.body)
}

// ProgramConsumer opens the consumer name of the stream, and makes it where it is not there. It reads topic
// alone, from the oldest message that the stream holds, and gives a message again until it is acknowledged.
// Its errors are those of Stored.
//
// NATS removes the consumer once nobody has read with it for as long as the stream keeps a message. A program
// may delete no consumer, so one that its record names no more would stay for good.
func (p *Publisher) ProgramConsumer(ctx context.Context, name, topic string) (jetstream.Consumer, error) {
	waited, release := clock.WithShownTimeout(p.clock, ctx, p.wait)
	defer release()
	wait := new(refusalWait)
	wait.ctx, wait.cancel = context.WithCancel(waited)
	defer wait.cancel()
	subject := "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + name + "." + topic
	if err := p.calls.begin(subject, wait); err != nil {
		return nil, failure(subject, err)
	}
	consumer, err := p.js.CreateOrUpdateConsumer(wait.ctx, bus.Stream, jetstream.ConsumerConfig{
		Durable: name, FilterSubject: topic, AckPolicy: jetstream.AckExplicitPolicy, InactiveThreshold: contracts.DeliveryDuplicateWindow,
	})
	if violation := p.calls.end(subject, wait, err); violation != nil {
		return nil, &Refused{Reason: ReasonOutsideGrant, Subject: subject, Err: violation}
	}
	if err != nil {
		return nil, failure(subject, err)
	}
	return consumer, nil
}
