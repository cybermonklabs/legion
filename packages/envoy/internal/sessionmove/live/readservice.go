package live

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const readServiceWait = 15 * time.Second

func (n newSide) MoveEnd(ctx context.Context, sessionID string, request native.MoveEndRequest) (native.MoveEndResult, error) {
	subject, err := native.CatchupMoveEndSubject(sessionID)
	if err != nil {
		return native.MoveEndResult{}, err
	}
	body, err := native.EncodeMoveEndRequest(request)
	if err != nil {
		return native.MoveEndResult{}, err
	}
	conn := n.newServers.conn
	reply, err := askedWithin(ctx, readServiceWait, n.newServers, subject, func(ctx context.Context) (*nats.Msg, error) {
		answers, err := conn.SubscribeSync(natsgrant.CatchupSessionMoveInbox + "." + id.New())
		if err != nil {
			return nil, err
		}
		defer func() { _ = answers.Unsubscribe() }()
		if err := conn.PublishRequest(subject, answers.Subject, body); err != nil {
			return nil, err
		}
		return answers.NextMsgWithContext(ctx)
	})
	if err == nil && len(reply.Data) == 0 && reply.Header.Get("Status") == "503" {
		err = nats.ErrNoResponders
	}
	if err != nil {
		return native.MoveEndResult{}, err
	}
	answer, err := native.DecodeMoveEndAnswer(reply.Data)
	switch {
	case err != nil:
		return native.MoveEndResult{}, fmt.Errorf("read the read service's answer: %w", err)
	case answer.RequestID != request.RequestID:
		return native.MoveEndResult{}, errors.New("the read service answered another request")
	case answer.Refusal != nil:
		return native.MoveEndResult{}, &sessionmove.MoveEndRefused{Code: answer.Refusal.Code, Again: time.Duration(answer.Refusal.RetryAfterMs) * time.Millisecond}
	}
	return *answer.Result, nil
}
