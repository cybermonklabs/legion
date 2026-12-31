package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
)

func newCommentLists(memory int64) *core.CommentListCache {
	return newCommentListCache(memorybudget.Share(memory, commentListCacheBytes, memorybudget.Ceiling))
}
