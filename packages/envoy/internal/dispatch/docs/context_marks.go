package docs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ownerVerifiedContextKey struct{}

type ownerVerifiedToken struct{ _ byte }

func withOwnerVerified(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerVerifiedContextKey{}, &ownerVerifiedToken{})
}

func isOwnerVerified(ctx context.Context) bool {
	_, ok := ctx.Value(ownerVerifiedContextKey{}).(*ownerVerifiedToken)
	return ok
}

type commentMarksContextKey struct{}

func WithCommentMarks(ctx context.Context) context.Context {
	return context.WithValue(ctx, commentMarksContextKey{}, true)
}

func commentMarkOperation(ctx context.Context) context.Context {
	if commentMarks(ctx) {
		return withOwnerVerified(ctx)
	}
	return ctx
}

func commentMarks(ctx context.Context) bool {
	marked, _ := ctx.Value(commentMarksContextKey{}).(bool)
	return marked
}

func commentMarkAnchor(ctx context.Context) bool {
	return commentMarks(ctx) && isOwnerVerified(ctx)
}

func (s *Service) closedIssueCommentAnchor(ctx context.Context, q store.Queryer, artifactID string) (bool, error) {
	if !commentMarkAnchor(ctx) {
		return false, nil
	}
	open, err := s.issueOpen(ctx, q, artifactID)
	if err != nil {
		return false, err
	}
	return !open, nil
}

type shutdownLoadContextKey struct{}

func withShutdownLoad(ctx context.Context) context.Context {
	return context.WithValue(ctx, shutdownLoadContextKey{}, true)
}

func isShutdownLoad(ctx context.Context) bool {
	load, _ := ctx.Value(shutdownLoadContextKey{}).(bool)
	return load
}

type roomCloseContextKey struct{}

func withRoomClose(ctx context.Context) context.Context {
	return context.WithValue(ctx, roomCloseContextKey{}, true)
}

func isRoomClose(ctx context.Context) bool {
	closes, _ := ctx.Value(roomCloseContextKey{}).(bool)
	return closes
}

type settlementLoadContextKey struct{}

func withSettlementLoad(ctx context.Context) context.Context {
	return context.WithValue(ctx, settlementLoadContextKey{}, true)
}

func isSettlementLoad(ctx context.Context) bool {
	load, _ := ctx.Value(settlementLoadContextKey{}).(bool)
	return load
}
