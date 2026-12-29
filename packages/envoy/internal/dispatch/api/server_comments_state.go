package api

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/memorybudget"

type serverCommentsState struct {
	settleNotices *settleNotices
	// commentLists keeps each comment list a read built, so the next build reads only the comments
	// written since (comment_list_rows.go).
	commentLists *commentListCache
}

func newCommentLists(memory int64) *commentListCache {
	return newCommentListCache(memorybudget.Share(memory, commentListCacheBytes, memorybudget.Ceiling))
}
