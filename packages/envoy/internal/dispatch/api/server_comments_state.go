package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
)

type serverCommentsState struct {
	beforeDeliveryCommit func(ctx context.Context, tx pgx.Tx, write deliveryWrite) error
	afterDeliveryCommit  func(ctx context.Context, write deliveryWrite)
	settleNotices        *settleNotices
	// commentLists keeps each comment list a read built, so the next build reads only the comments
	// written since (comment_list_rows.go).
	commentLists *commentListCache
}

type deliveryWrite struct {
	PostKind  string
	PostID    string
	IntentIDs []string
}

func newCommentLists(memory int64) *commentListCache {
	return newCommentListCache(memorybudget.Share(memory, commentListCacheBytes, memorybudget.Ceiling))
}
