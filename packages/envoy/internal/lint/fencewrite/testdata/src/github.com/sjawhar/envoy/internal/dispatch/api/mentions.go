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

// serve sends on the lane's context, made from the server's lifetime.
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

// releaseMentionClaims gives back a refused send's claim with a bare write.
func (s *server) releaseMentionClaims(ctx context.Context, item mentionSend) error {
	return s.pool.Exec(ctx, "update mention_attempts set claimed_at = null")
}

// startStoredMentionSender hands the constructor that fills the field a callback a helper returns,
// held in a variable.
func (s *server) startStoredMentionSender() *mentionSender {
	send := s.storedMentionSendOf()
	return newMentionSenderOn(s.lifetime, send, s.releaseMentionClaims)
}

// startForwardedMentionSender hands such a variable to the constructor that hands it on.
func (s *server) startForwardedMentionSender() *mentionSender {
	send := s.forwardedMentionSendOf()
	return newMentionSender(s.lifetime, send, s.releaseMentionClaims)
}

func (s *server) storedMentionSendOf() func(ctx context.Context, item mentionSend) bool {
	return s.sendStoredMention
}

func (s *server) forwardedMentionSendOf() func(ctx context.Context, item mentionSend) bool {
	return s.sendForwardedMention
}

// sendStoredMention is reached only through the field its constructor's parameter fills.
func (s *server) sendStoredMention(ctx context.Context, item mentionSend) bool {
	_ = s.pool.Exec(ctx, "update mention_attempts set stored = true")
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false
	}
	_ = tx.Commit(ctx)
	return true
}

// sendForwardedMention is reached only through the field the forwarded parameter fills.
func (s *server) sendForwardedMention(ctx context.Context, item mentionSend) bool {
	_ = s.pool.Exec(ctx, "update mention_attempts set forwarded = true")
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false
	}
	_ = tx.Commit(ctx)
	return true
}

// startWrappedMentionSender hands the constructor that hands its parameter on a callback a helper
// returns, held in a variable and passed through a function that returns its parameter.
func (s *server) startWrappedMentionSender() *mentionSender {
	send := s.wrappedMentionSendOf()
	wrapped := wrapMentionSend(send)
	return newMentionSender(s.lifetime, wrapped, s.releaseMentionClaims)
}

func (s *server) wrappedMentionSendOf() func(ctx context.Context, item mentionSend) bool {
	return s.sendWrappedMention
}

func wrapMentionSend(send func(ctx context.Context, item mentionSend) bool) func(ctx context.Context, item mentionSend) bool {
	return send
}

// sendWrappedMention is reached only through the field the wrapped parameter fills.
func (s *server) sendWrappedMention(ctx context.Context, item mentionSend) bool {
	_ = s.pool.Exec(ctx, "update mention_attempts set wrapped = true")
	return true
}

// startCalledMentionSender hands the constructor that hands its parameter on what a call through a
// variable returns, the variable holding what a helper returns.
func (s *server) startCalledMentionSender() *mentionSender {
	of := s.calledMentionSendOfOf()
	send := of()
	return newMentionSender(s.lifetime, send, s.releaseMentionClaims)
}

func (s *server) calledMentionSendOfOf() func() func(ctx context.Context, item mentionSend) bool {
	return s.calledMentionSendOf
}

func (s *server) calledMentionSendOf() func(ctx context.Context, item mentionSend) bool {
	return s.sendCalledMention
}

// sendCalledMention is reached only through the field the called parameter fills.
func (s *server) sendCalledMention(ctx context.Context, item mentionSend) bool {
	_ = s.pool.Exec(ctx, "update mention_attempts set called = true")
	return true
}

// mentionLog holds a callback no route runs.
type mentionLog struct {
	write func(ctx context.Context, item mentionSend) bool
}

func newMentionLog(write func(ctx context.Context, item mentionSend) bool) *mentionLog {
	return &mentionLog{write: write}
}

// startMentionLog hands a helper's callback, held in a variable of the same name, to the
// constructor of a field no route runs.
func (s *server) startMentionLog() *mentionLog {
	send := s.mentionLogOf()
	return newMentionLog(send)
}

func (s *server) mentionLogOf() func(ctx context.Context, item mentionSend) bool {
	return s.logMention
}

func (s *server) logMention(ctx context.Context, item mentionSend) bool {
	_ = s.pool.Exec(ctx, "insert into mention_log (id) values ($1)")
	return true
}

// startExpressedMentionSender hands the constructor that hands its parameter on a callback passed
// through a method that returns its parameter, called as a method expression.
func (s *server) startExpressedMentionSender() *mentionSender {
	expressed := (*server).passMentionSend(s, s.sendExpressedMention)
	return newMentionSender(s.lifetime, expressed, s.releaseMentionClaims)
}

func (s *server) passMentionSend(send func(ctx context.Context, item mentionSend) bool) func(ctx context.Context, item mentionSend) bool {
	return send
}

// sendExpressedMention is reached only through the field the expressed parameter fills.
func (s *server) sendExpressedMention(ctx context.Context, item mentionSend) bool {
	_ = s.pool.Exec(ctx, "update mention_attempts set expressed = true")
	return true
}
