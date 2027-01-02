package queue

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
)

const (
	maxSQSData     = 750_000
	maxSQSMessage  = 1 << 20
	emptySQSBody   = "-"
	sqsTakeTimeout = maxTakeWait + 5*time.Second
)

type sqsQueue struct {
	address string
	client  *sqs.Client
}

// NewSQS constructs a queue using the provided AWS configuration.
func NewSQS(address string, cfg aws.Config) Queue {
	return &sqsQueue{
		address: address,
		client: sqs.NewFromConfig(cfg, func(opts *sqs.Options) {
			opts.Retryer = aws.NopRetryer{}
		}),
	}
}

func (q *sqsQueue) Put(ctx context.Context, m delivery.Message) error {
	if len(m.Data) > maxSQSData {
		return ErrTooLarge
	}
	attrs, size, err := sqsAttributes(m.Attributes)
	if err != nil {
		return err
	}
	bodySize := max(len(emptySQSBody), base64.StdEncoding.EncodedLen(len(m.Data)))
	if bodySize+size > maxSQSMessage {
		return ErrTooLarge
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	body := emptySQSBody
	if len(m.Data) != 0 {
		body = base64.StdEncoding.EncodeToString(m.Data)
	}
	out, err := q.client.SendMessage(ctx, &sqs.SendMessageInput{
		QueueUrl:          &q.address,
		MessageBody:       &body,
		MessageAttributes: attrs,
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var response *smithyhttp.ResponseError
		var apiErr smithy.APIError
		if errors.As(err, &response) && response.HTTPStatusCode() == http.StatusForbidden &&
			errors.As(err, &apiErr) && apiErr.ErrorCode() == "AccessDenied" {
			return fmt.Errorf("%w: send SQS message: %w", errNotStored, err)
		}
		return fmt.Errorf("send SQS message: %w", err)
	}
	if out == nil || aws.ToString(out.MessageId) == "" {
		return errors.New("SQS send response did not confirm the message")
	}
	return nil
}

func (q *sqsQueue) Take(ctx context.Context, most int) ([]Taken, error) {
	if most <= 0 {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	poll, cancel := context.WithTimeout(ctx, sqsTakeTimeout)
	defer cancel()
	count := int32(min(most, maxTake))
	out, err := q.client.ReceiveMessage(poll, &sqs.ReceiveMessageInput{
		QueueUrl:                    &q.address,
		MaxNumberOfMessages:         count,
		MessageAttributeNames:       []string{"All"},
		MessageSystemAttributeNames: []types.MessageSystemAttributeName{types.MessageSystemAttributeNameSentTimestamp},
		VisibilityTimeout:           leaseSeconds,
		WaitTimeSeconds:             int32(maxTakeWait / time.Second),
	})
	if err != nil {
		if cause := poll.Err(); cause != nil && !errors.Is(err, cause) {
			err = errors.Join(err, cause)
		}
		return nil, fmt.Errorf("receive SQS messages: %w", err)
	}
	if len(out.Messages) == 0 {
		return nil, nil
	}
	if len(out.Messages) > int(count) {
		return nil, errors.New("SQS receive returned too many messages")
	}
	taken := make([]Taken, 0, len(out.Messages))
	for _, msg := range out.Messages {
		handle := aws.ToString(msg.ReceiptHandle)
		if handle == "" {
			return nil, errors.New("SQS receive returned a message without a receipt handle")
		}
		body := aws.ToString(msg.Body)
		var data []byte
		if body != emptySQSBody {
			data, err = base64.StdEncoding.DecodeString(body)
			if err != nil {
				data = []byte(body)
			}
		}
		var enqueuedAt time.Time
		if sent, err := strconv.ParseInt(msg.Attributes[string(types.MessageSystemAttributeNameSentTimestamp)], 10, 64); err == nil && sent > 0 {
			enqueuedAt = time.UnixMilli(sent).UTC()
		}
		taken = append(taken, &sqsTaken{
			queue:  q,
			handle: handle,
			message: delivery.Message{
				Data:       data,
				Attributes: readSQSAttributes(msg.MessageAttributes),
				EnqueuedAt: enqueuedAt,
			},
		})
	}
	return taken, nil
}

type sqsTaken struct {
	queue   *sqsQueue
	handle  string
	message delivery.Message
}

func (t *sqsTaken) Message() delivery.Message { return t.message }

func (t *sqsTaken) Keep(ctx context.Context) error {
	return t.changeVisibility(ctx, leaseSeconds)
}

func (t *sqsTaken) Confirm(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := t.queue.client.DeleteMessage(ctx, &sqs.DeleteMessageInput{
		QueueUrl:      &t.queue.address,
		ReceiptHandle: &t.handle,
	})
	return err
}

func (t *sqsTaken) GiveBack(ctx context.Context, after time.Duration) error {
	return t.changeVisibility(ctx, backoffSeconds(after))
}

func (t *sqsTaken) changeVisibility(ctx context.Context, seconds int32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := t.queue.client.ChangeMessageVisibility(ctx, &sqs.ChangeMessageVisibilityInput{
		QueueUrl:          &t.queue.address,
		ReceiptHandle:     &t.handle,
		VisibilityTimeout: seconds,
	})
	return err
}
