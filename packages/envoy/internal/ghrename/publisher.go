package ghrename

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

type Bus interface {
	Publish(contracts.Envelope) error
	PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error
	MaxPayload(ctx context.Context) (int64, bool)
	PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, stream, privateKey string, published func(string, bool, bool, int)) (uint64, error)
	PublishStoredOnceWithin(ctx context.Context, item contracts.Envelope, stream string) (uint64, error)
	PublishCICopyWithin(ctx context.Context, item contracts.Envelope, privateKey string, epoch int64, published func(string, bool, bool, int)) (uint64, error)
	CIStreamInfoWithin(ctx context.Context, stream string) (bus.NotificationStreamState, error)
}

type Publisher struct {
	bus     Bus
	renames Renames
	logger  *logging.Logger
}

func Publishing(bus Bus, renames Renames, logger *logging.Logger) *Publisher {
	return &Publisher{bus: bus, renames: renames, logger: logger}
}

func (p *Publisher) Publish(item contracts.Envelope) error {
	if err := p.bus.Publish(item); err != nil {
		return err
	}
	former, ok := p.formerTopic(item.Topic)
	if !ok {
		return nil
	}
	item.Topic = former
	return p.bus.Publish(item)
}

func (p *Publisher) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	if err := p.bus.PublishEachWithin(ctx, item, published); err != nil {
		return err
	}
	former, ok := p.formerTopic(item.Topic)
	if !ok {
		return nil
	}
	item.Topic = former
	return p.bus.PublishEachWithin(ctx, item, published)
}

// heldBus is a Bus that answers the envelope the stream holds for each publish (bus.Client).
type heldBus interface {
	PublishHeldWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) (contracts.Envelope, error)
}

// PublishHeldWithin publishes item as PublishEachWithin does and answers the envelope the stream
// holds for it under the current name: the one an earlier publish stored where the stream already
// held item's id. A bus that cannot read what the stream holds answers item.
func (p *Publisher) PublishHeldWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) (contracts.Envelope, error) {
	held := item
	if bus, ok := p.bus.(heldBus); ok {
		var err error
		if held, err = bus.PublishHeldWithin(ctx, item, published); err != nil {
			return contracts.Envelope{}, err
		}
	} else if err := p.bus.PublishEachWithin(ctx, item, published); err != nil {
		return contracts.Envelope{}, err
	}
	former, ok := p.formerTopic(item.Topic)
	if !ok {
		return held, nil
	}
	item.Topic = former
	return held, p.bus.PublishEachWithin(ctx, item, published)
}

// holdsBus is a Bus that can tell whether the stream holds an envelope (bus.Client).
type holdsBus interface {
	HoldsWithin(ctx context.Context, item contracts.Envelope, since, until time.Time) (bool, error)
}

var errNoStreamRead = errors.New("ghrename: the bus cannot read what the stream holds")

// HoldsWithin reports whether the stream holds item on its subject, under the current name alone,
// among the messages stored there from since through until. It sends nothing. A bus that cannot
// read what the stream holds answers an error.
func (p *Publisher) HoldsWithin(ctx context.Context, item contracts.Envelope, since, until time.Time) (bool, error) {
	bus, ok := p.bus.(holdsBus)
	if !ok {
		return false, errNoStreamRead
	}
	return bus.HoldsWithin(ctx, item, since, until)
}

func (p *Publisher) MaxPayload(ctx context.Context) (int64, bool) {
	return p.bus.MaxPayload(ctx)
}

func (p *Publisher) CIStreamInfoWithin(ctx context.Context, stream string) (bus.NotificationStreamState, error) {
	return p.bus.CIStreamInfoWithin(ctx, stream)
}

func (p *Publisher) PublishCICopyWithin(ctx context.Context, item contracts.Envelope, privateKey string, epoch int64, published func(string, bool, bool, int)) (uint64, error) {
	return p.bus.PublishCICopyWithin(ctx, item, privateKey, epoch, published)
}

func (p *Publisher) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, stream, privateKey string, published func(string, bool, bool, int)) (uint64, error) {
	sequence, err := p.bus.PublishStoredEachWithin(ctx, item, stream, privateKey, published)
	if err != nil || contracts.IsGitHubCIReceiptSubject(item.Topic) {
		return sequence, err
	}
	if former, ok := p.formerTopic(item.Topic); ok {
		item.Topic = former
		_, err = p.bus.PublishStoredEachWithin(ctx, item, stream, privateKey, published)
	}
	return sequence, err
}

func (p *Publisher) PublishStoredOnceWithin(ctx context.Context, item contracts.Envelope, stream string) (uint64, error) {
	return p.bus.PublishStoredOnceWithin(ctx, item, stream)
}

// formerTopic is the subject under the repository's former name that a copy of topic also goes to.
// A repository's body subject has none: its readers take one body copy for each delivery, on the
// current name alone.
func (p *Publisher) formerTopic(topic string) (string, bool) {
	if contracts.IsGithubBodySubject(topic) {
		return "", false
	}
	former, pair, named := p.renames.rewrite(topic)
	if !named {
		return "", false
	}
	if len(former) > contracts.SubjectMaxBytes {
		p.warnDeclined(topic, former, pair)
		return "", false
	}
	return former, true
}

func (p *Publisher) warnDeclined(subject, former string, pair Rename) {
	p.logger.Warn("github rename copy skipped: the subject under the former name is past the subject limit",
		slog.String("former", pair.Former),
		slog.String("current", pair.Current),
		slog.String("topic", subject),
		slog.Int("subject_bytes", len(subject)),
		slog.Int("copy_bytes", len(former)),
		slog.Int("subject_max_bytes", contracts.SubjectMaxBytes),
	)
}
