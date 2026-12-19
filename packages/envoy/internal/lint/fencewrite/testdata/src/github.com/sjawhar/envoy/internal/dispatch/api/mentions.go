package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

type mentionSend struct{}

// mentionSender sends on a context of its own, through the functions its constructor is handed.
type mentionSender struct {
	ctx     context.Context
	send    func(ctx context.Context, item mentionSend) bool
	release func(ctx context.Context, item mentionSend) error
	work    duty.Work
}

// startMentionSender runs at startup, which no route reaches.
func (s *server) startMentionSender() *mentionSender {
	return newMentionSender(s.lifetime, s.sendCommentMention, s.releaseMentionClaims)
}

func newMentionSender(lifetime context.Context, send func(ctx context.Context, item mentionSend) bool, release func(ctx context.Context, item mentionSend) error) *mentionSender {
	return newMentionSenderOn(lifetime, send, release)
}

func newMentionSenderOn(lifetime context.Context, send func(ctx context.Context, item mentionSend) bool, release func(ctx context.Context, item mentionSend) error) *mentionSender {
	ctx, cancel := context.WithCancel(context.WithoutCancel(lifetime))
	_ = cancel
	return &mentionSender{ctx: ctx, send: send, release: release}
}

func (m *mentionSender) enqueue(ctx context.Context, item mentionSend) {
	if !m.work.Go(func() { m.serve(item) }) {
		_ = m.release(ctx, item)
	}
}

// serve sends on the lane's context, which fencewrite.Allowed names it for.
func (m *mentionSender) serve(item mentionSend) {
	m.send(m.ctx, item)
}

// sendCommentMention is reached only through the field its constructor's parameter fills.
func (s *server) sendCommentMention(ctx context.Context, item mentionSend) bool {
	_ = s.pool.Exec(ctx, "update mention_attempts set sent = true")
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false
	}
	_ = tx.Commit(ctx)
	return true
}

// releaseMentionClaims gives back a refused send's claim, which fencewrite.Allowed names.
func (s *server) releaseMentionClaims(ctx context.Context, item mentionSend) error {
	return s.pool.Exec(ctx, "update mention_attempts set claimed_at = null")
}
