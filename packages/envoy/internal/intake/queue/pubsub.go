package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
	"unicode/utf8"

	pubsub "cloud.google.com/go/pubsub/v2/apiv1"
	"cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"github.com/googleapis/gax-go/v2"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/intake/backlog"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const (
	maxPubSubData       = 9_500_000
	maxPubSubRequest    = 10_000_000
	maxPubSubAttributes = 100
)

type pubSubQueue struct {
	topic      string
	sub        string
	publisher  *pubsub.TopicAdminClient
	subscriber *pubsub.SubscriptionAdminClient
	puller     *pubsub.SubscriptionAdminClient
}

type pubSubLoggerKey struct{}

// WithPubSubLogger routes Pub/Sub operation diagnostics to logger.
func WithPubSubLogger(ctx context.Context, logger *slog.Logger) context.Context {
	return context.WithValue(ctx, pubSubLoggerKey{}, logger)
}

func pubSubLogger(ctx context.Context) *slog.Logger {
	if logger, ok := ctx.Value(pubSubLoggerKey{}).(*slog.Logger); ok && logger != nil {
		return logger
	}
	return slog.Default()
}

func logPubSub(ctx context.Context, logger *slog.Logger, message string, attrs ...slog.Attr) {
	if !logger.Enabled(ctx, slog.LevelInfo) {
		return
	}
	record := slog.NewRecord(time.Now(), slog.LevelInfo, message, 0)
	record.AddAttrs(attrs...)
	eventline.Hand(logger.Handler(), record)
}

// OpenPubSub opens a Pub/Sub resource using the provided client options.
func OpenPubSub(ctx context.Context, project, resource string, opts ...option.ClientOption) (Queue, error) {
	publisher, err := pubsub.NewTopicAdminClient(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("open Pub/Sub publisher: %w", err)
	}
	subscriber, err := pubsub.NewSubscriptionAdminClient(ctx, opts...)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open Pub/Sub subscriber: %w", err), publisher.Close())
	}
	puller, err := pubsub.NewSubscriptionAdminClient(ctx, opts...)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open Pub/Sub pull client: %w", err), subscriber.Close(), publisher.Close())
	}
	return &pubSubQueue{
		topic:      "projects/" + project + "/topics/" + resource,
		sub:        "projects/" + project + "/subscriptions/" + resource,
		publisher:  publisher,
		subscriber: subscriber,
		puller:     puller,
	}, nil
}

func (q *pubSubQueue) Close() error {
	return errors.Join(q.publisher.Close(), q.subscriber.Close(), q.puller.Close())
}

// WorkPublishFailure describes an unconfirmed publish or a failed count correction.
type WorkPublishFailure struct {
	StartedAt  time.Time
	PublishErr error
	CountErr   error
	GRPCStatus string
}

// PutWork publishes a work delivery and counts the attempt when it uses Pub/Sub.
func PutWork(ctx context.Context, q Queue, m delivery.Message, lane delivery.Lane, counts backlog.Report, observe func(WorkPublishFailure)) error {
	if publisher, ok := q.(*pubSubQueue); ok {
		return publisher.put(ctx, m, lane, counts, observe)
	}
	return q.Put(ctx, m)
}

func (q *pubSubQueue) Put(ctx context.Context, m delivery.Message) error {
	return q.put(ctx, m, "", nil, nil)
}

func (q *pubSubQueue) put(ctx context.Context, m delivery.Message, lane delivery.Lane, counts backlog.Report, observe func(WorkPublishFailure)) (err error) {
	if len(m.Data) > maxPubSubData || len(m.Attributes) > maxPubSubAttributes {
		return ErrTooLarge
	}
	for key, value := range m.Attributes {
		if len(key) > 256 || len(value) > 1024 {
			return ErrTooLarge
		}
		if key == "" || !utf8.ValidString(key) || !utf8.ValidString(value) {
			return fmt.Errorf("%w: invalid Pub/Sub message attribute", errNotStored)
		}
	}
	req := &pubsubpb.PublishRequest{
		Topic: q.topic,
		Messages: []*pubsubpb.PubsubMessage{{
			Data:       m.Data,
			Attributes: m.Attributes,
		}},
	}
	if proto.Size(req) > maxPubSubRequest {
		return ErrTooLarge
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", errNotStored, err)
	}
	var publishErr error
	if counts != nil {
		started := time.Now()
		if err := counts.Record(backlog.StoreStarted, lane, started); err != nil {
			return fmt.Errorf("%w: record Pub/Sub work publish start: %w", errNotStored, err)
		}
		defer func() {
			switch {
			case DefinitelyNotStored(err):
				if countErr := counts.Record(backlog.NotStored, lane, started); countErr != nil {
					if observe != nil {
						observe(WorkPublishFailure{StartedAt: started, CountErr: countErr})
					}
					err = errors.Join(err, fmt.Errorf("record Pub/Sub work publish correction: %w", countErr))
				}
			case err != nil && observe != nil:
				failure := WorkPublishFailure{StartedAt: started, PublishErr: publishErr}
				if publishErr == nil {
					failure.PublishErr = err
				}
				if outcome, ok := status.FromError(publishErr); ok && publishErr != nil {
					failure.GRPCStatus = outcome.Code().String()
				}
				observe(failure)
			}
		}()
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%w: %w", errNotStored, err)
		}
	}
	// Keep retries in the caller so each attempt gets its own start and result.
	resp, err := q.publisher.Publish(ctx, req, gax.WithRetry(nil))
	publishErr = err
	if err != nil {
		switch status.Code(err) {
		case codes.PermissionDenied, codes.Unauthenticated, codes.InvalidArgument, codes.NotFound, codes.FailedPrecondition:
			return fmt.Errorf("%w: publish Pub/Sub message: %w", errNotStored, err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("publish Pub/Sub message: %w", err)
	}
	ids := resp.GetMessageIds()
	if len(ids) != 1 || ids[0] == "" {
		return errors.New("Pub/Sub publish response did not confirm the message")
	}
	logPubSub(ctx, pubSubLogger(ctx), "intake Pub/Sub published", slog.String("topic", q.topic),
		slog.String("message_id", ids[0]), slog.String("delivery_id", delivery.LogID(m.Attributes[delivery.AttrID])))
	return nil
}

func (q *pubSubQueue) Take(ctx context.Context, most int) ([]Taken, error) {
	if most <= 0 {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	poll, cancel := context.WithTimeout(ctx, maxTakeWait)
	defer cancel()
	count := int32(min(most, maxTake))
	resp, err := q.puller.Pull(poll, &pubsubpb.PullRequest{
		Subscription: q.sub,
		MaxMessages:  count,
	}, gax.WithRetry(nil), gax.WithGRPCOptions(grpc.MaxCallRecvMsgSize(maxTake*maxPubSubRequest)))
	if err != nil {
		if cause := ctx.Err(); cause != nil {
			return nil, cause
		}
		cause := fmt.Errorf("pull Pub/Sub messages: %w", err)
		switch status.Code(err) {
		case codes.DeadlineExceeded:
			return nil, errors.Join(ErrUnanswered, cause)
		case codes.Canceled:
			return nil, errors.Join(context.Canceled, cause)
		default:
			return nil, cause
		}
	}
	messages := resp.GetReceivedMessages()
	if len(messages) == 0 {
		return nil, nil
	}
	if len(messages) > int(count) {
		return nil, errors.New("Pub/Sub pull returned too many messages")
	}
	ackIDs := make([]string, 0, len(messages))
	taken := make([]Taken, 0, len(messages))
	logger := pubSubLogger(ctx)
	for _, msg := range messages {
		message := msg.GetMessage()
		messageID := message.GetMessageId()
		logPubSub(ctx, logger, "intake Pub/Sub pulled", slog.String("subscription", q.sub),
			slog.String("message_id", messageID), slog.String("delivery_id", delivery.LogID(message.GetAttributes()[delivery.AttrID])))
		if msg.GetAckId() == "" {
			return nil, errors.New("Pub/Sub pull returned a message without an acknowledgement ID")
		}
		ackIDs = append(ackIDs, msg.GetAckId())
		var enqueuedAt time.Time
		if published := message.GetPublishTime(); published.IsValid() {
			enqueuedAt = published.AsTime()
		}
		taken = append(taken, &pubSubTaken{
			queue:     q,
			ackID:     msg.GetAckId(),
			messageID: messageID,
			message: delivery.Message{
				Data:       message.GetData(),
				Attributes: message.GetAttributes(),
				EnqueuedAt: enqueuedAt,
			},
		})
	}
	if err := q.modifyDeadline(poll, ackIDs, leaseSeconds); err != nil {
		if poll.Err() != nil {
			return nil, poll.Err()
		}
		return nil, fmt.Errorf("establish Pub/Sub message lease: %w", err)
	}
	return taken, nil
}

func (q *pubSubQueue) modifyDeadline(ctx context.Context, ids []string, seconds int32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return q.subscriber.ModifyAckDeadline(ctx, &pubsubpb.ModifyAckDeadlineRequest{
		Subscription:       q.sub,
		AckIds:             ids,
		AckDeadlineSeconds: seconds,
	})
}

type pubSubTaken struct {
	queue     *pubSubQueue
	ackID     string
	messageID string
	message   delivery.Message
}

func (t *pubSubTaken) Message() delivery.Message { return t.message }

func (t *pubSubTaken) Keep(ctx context.Context) error {
	return t.queue.modifyDeadline(ctx, []string{t.ackID}, leaseSeconds)
}

func (t *pubSubTaken) Confirm(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := t.queue.subscriber.Acknowledge(ctx, &pubsubpb.AcknowledgeRequest{
		Subscription: t.queue.sub,
		AckIds:       []string{t.ackID},
	})
	code := status.Code(err)
	logPubSub(ctx, pubSubLogger(ctx), "intake Pub/Sub acknowledgment", slog.String("subscription", t.queue.sub),
		slog.String("message_id", t.messageID), slog.String("delivery_id", delivery.LogID(t.message.Attributes[delivery.AttrID])),
		slog.String("status", code.String()))
	// An exactly-once subscription rejects an expired or superseded ID.
	if code == codes.InvalidArgument {
		return fmt.Errorf("%w: %w", ErrLeaseLost, err)
	}
	return err
}

func (t *pubSubTaken) GiveBack(ctx context.Context, after time.Duration) error {
	return t.queue.modifyDeadline(ctx, []string{t.ackID}, backoffSeconds(after))
}
