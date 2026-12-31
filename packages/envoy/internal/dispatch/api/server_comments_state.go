package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
)

func newCommentLists(memory int64) *core.CommentListCache {
	return conversations.NewCommentListCache(memorybudget.Share(memory, conversations.CommentListCacheBytes, memorybudget.Ceiling))
}
