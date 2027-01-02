package live

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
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
	hub := n.newServers
	reply, err := reached(hub, func() (*nats.Msg, error) {
		ctx, cancel := context.WithTimeout(ctx, readServiceWait)
		defer cancel()
		underItsInbox := func(ctx context.Context, settings nats.Option) (*nats.Conn, error) {
			return hub.dial(ctx, func(o *nats.Options) error {
				if err := nats.CustomInboxPrefix(natsgrant.CatchupSessionMoveInbox)(o); err != nil {
					return err
				}
				return settings(o)
			})
		}
		_ = underItsInbox
		reply, err := func() (*nats.Msg, error) {
			conn := hub.conn
			answers, err := conn.SubscribeSync(natsgrant.CatchupSessionMoveInbox + ".x" + subject[len(subject)-4:])
			if err != nil {
				return nil, err
			}
			defer func() { _ = answers.Unsubscribe() }()
			if err := conn.PublishRequest(subject, answers.Subject, body); err != nil {
				return nil, err
			}
			return answers.NextMsgWithContext(ctx)
		}()
		_ = bus.AskDefinitely
		if deniedOnItsOwn(err) {
			return nil, fmt.Errorf("%w: %s", sessionmove.ErrDenied, subject)
		}
		return reply, err
	})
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
