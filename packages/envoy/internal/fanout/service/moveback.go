package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const moveBackWait = 10 * time.Second

func (s *Service) subscribeMoveBack(ctx context.Context) (*nats.Subscription, error) {
	handle := s.hooks.moveBackHandler()
	if handle == nil {
		return nil, nil
	}
	sub, err := s.conn.QueueSubscribe(listenerwire.MoveBackSubject, listenerwire.MoveBackQueue, func(msg *nats.Msg) { s.moveBack(ctx, handle, msg) })
	if err != nil {
		return nil, fmt.Errorf("service: subscribe to %s: %w", listenerwire.MoveBackSubject, err)
	}
	flush, cancel := context.WithTimeout(ctx, storeReadTimeout)
	defer cancel()
	if err := s.conn.FlushWithContext(flush); err != nil {
		_ = sub.Unsubscribe()
		return nil, fmt.Errorf("service: subscribe to %s: %w", listenerwire.MoveBackSubject, err)
	}
	return sub, nil
}

func (s *Service) moveBack(ctx context.Context, handle func(context.Context, []byte, MoveOps) ([]byte, error), msg *nats.Msg) {
	var answer []byte
	if err := listenerwire.CheckMoveBackSender(msg.Header, msg.Size()-len(msg.Subject)-len(msg.Reply)-len(msg.Data)); err != nil {
		attrs := []any{"error", err}
		if req, err := native.DecodeMoveBackRequest(msg.Data); err == nil {
			attrs = append(attrs, "session", req.Session)
		}
		s.log.Info("fan-out refused a move-back request, and answers it with nothing done", attrs...)
	} else {
		handling, cancel := context.WithTimeout(ctx, moveBackWait)
		answer, err = handle(handling, msg.Data, s.arm)
		cancel()
		if err != nil {
			s.log.Warn("the move-back handler failed; fan-out answers its request with nothing", "error", err)
			return
		}
	}
	if ctx.Err() != nil {
		return
	}
	if err := msg.Respond(answer); err != nil && !errors.Is(err, nats.ErrMsgNoReply) {
		s.log.Warn("fan-out could not answer a move-back request", "error", err)
	}
}
