package ghrename

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

type Bus interface {
	Publish(contracts.Envelope) error
	PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error
	MaxPayload(ctx context.Context) (int64, bool)
	PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, stream string, msgID func(subject string) string, published func(string, bool, bool, int)) (uint64, error)
	PublishStoredOnceWithin(ctx context.Context, item contracts.Envelope, stream string) (uint64, error)
	CIStreamInfo(ctx context.Context, stream string) (bus.NotificationStreamState, error)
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

func (p *Publisher) MaxPayload(ctx context.Context) (int64, bool) {
	return p.bus.MaxPayload(ctx)
}

func (p *Publisher) CIStreamInfo(ctx context.Context, stream string) (bus.NotificationStreamState, error) {
	return p.bus.CIStreamInfo(ctx, stream)
}

func (p *Publisher) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, stream string, msgID func(subject string) string, published func(string, bool, bool, int)) (uint64, error) {
	sequence, err := p.bus.PublishStoredEachWithin(ctx, item, stream, msgID, published)
	if err != nil || contracts.IsGitHubCIReceiptSubject(item.Topic) {
		return sequence, err
	}
	if former, ok := p.formerTopic(item.Topic); ok {
		item.Topic = former
		_, err = p.bus.PublishStoredEachWithin(ctx, item, stream, msgID, published)
	}
	return sequence, err
}

func (p *Publisher) PublishStoredOnceWithin(ctx context.Context, item contracts.Envelope, stream string) (uint64, error) {
	return p.bus.PublishStoredOnceWithin(ctx, item, stream)
}

func (p *Publisher) formerTopic(topic string) (string, bool) {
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
