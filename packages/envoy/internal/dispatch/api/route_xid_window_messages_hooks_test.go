//go:build !race && testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

var messageRouteXidWindows = []routeXidWindowCase{
	{
		name: "the ask follow route", route: "PUT /api/v1/asks/{id}/followers/{session_id} (changeAskFollower)",
		ready: readyAskFollow, window: xidwindowtest.XidWindowOf(3,
			"the follower row's insert, the batch appending ask.follower_added and the COMMIT ending them"),
	},
	{
		name: "the ask unfollow route", route: "DELETE /api/v1/asks/{id}/followers/{session_id} (changeAskFollower)",
		ready: readyAskUnfollow, window: xidwindowtest.XidWindowOf(3,
			"the follower row's delete, the batch appending ask.follower_removed and the COMMIT ending them"),
	},
	{
		name: "the mention retry route", route: "POST /api/v1/comments/{id}/deliveries (claimCommentDeliveryAttempt)",
		ready: readyMentionRetry, window: xidwindowtest.XidWindowOf(4,
			"the claim's lock of the mention row, its locked read of the pending attempt, the new "+
				"attempt's insert and the COMMIT ending them"),
	},
	{
		name: "the broadcast route", route: "POST /api/v1/broadcasts (writeBroadcast)",
		ready: readyBroadcast, window: xidwindowtest.XidWindowOf(16,
			"the broadcast's insert, its keyed request's recovery point, then for each of its two "+
				"recipients the message's node, the message's insert, the read of its block state, the batch writing its "+
				"block index, the batch appending message.created and what the node write stated, and its first attempt's insert, and "+
				"last the keyed request's commit mark and the COMMIT ending them"),
	},
	{
		name: "the direct message route", route: "POST /api/v1/agents/{session_id}/messages (createAgentMessage, createStoredMessage)",
		ready: readyDirectMessage, window: xidwindowtest.XidWindowOf(5,
			"the claim's lock of the message row, its read of the pending attempt, the attempt's "+
				"claim, the keyed request's commit mark and the COMMIT ending them"),
	},
	{
		name: "the ask decline route", route: "POST /api/v1/asks/{id}/decline on a block ask (declineAsk)",
		ready: readyBlockAskDecline, window: xidwindowtest.XidBatchedWindow,
	},
	{
		name: "the inbox mark-all route", route: "POST /api/v1/me/inbox/read (markInboxRead)",
		ready: readyInboxMarkAll, window: xidwindowtest.XidWindowOf(5,
			"the lock of the caller's thread rows, the marks' update, the lock of the project its "+
				"event names, the batch appending user_thread_state.updated and the COMMIT ending them"),
	},
	{
		name: "the inbox dismiss route", route: "POST /api/v1/me/inbox/dismiss (dismissInbox)",
		ready: readyInboxDismiss, window: xidwindowtest.XidWindowOf(5,
			"the lock of the caller's thread rows, the dismissals' update, the lock of the project its "+
				"event names, the batch appending user_thread_state.updated and the COMMIT ending them"),
	},
}
