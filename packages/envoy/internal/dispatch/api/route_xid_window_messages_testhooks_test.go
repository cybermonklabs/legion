//go:build !race && testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// messageRouteXidWindows is the rows of the route window table (route_xid_window_test.go) for the
// routes that write to people and sessions: an ask's followers and its decline, a mention's retry,
// a broadcast, a direct message, and the Inbox's mark-all and dismissal.
var messageRouteXidWindows = []routeXidWindowCase{
	{
		name: "the ask follow route", route: "PUT /api/v1/asks/{id}/followers/{session_id} (changeAskFollower)",
		ready: readyAskFollow, window: storetest.XidWindowOf(3,
			"the follower row's insert, the batch appending ask.follower_added and the COMMIT ending them"),
	},
	{
		name: "the ask unfollow route", route: "DELETE /api/v1/asks/{id}/followers/{session_id} (changeAskFollower)",
		ready: readyAskUnfollow, window: storetest.XidWindowOf(3,
			"the follower row's delete, the batch appending ask.follower_removed and the COMMIT ending them"),
	},
	// The Retry runs three transactions, the listener call between the last two holding none:
	// the claim, the resolution's record on the attempt it claimed (recordCommentDeliveryResolution)
	// - that update and its COMMIT - and the settle - the attempt's update, the batch appending
	// the delivery's receipt and the COMMIT. One shape judges all three, so its bound is the
	// claim's.
	{
		name: "the mention retry route", route: "POST /api/v1/comments/{id}/deliveries (claimCommentDeliveryAttempt)",
		ready: readyMentionRetry, window: storetest.XidWindowOf(4,
			"the claim's lock of the mention row, its locked read of the pending attempt, the new "+
				"attempt's insert and the COMMIT ending them"),
	},
	// A broadcast writes inline, six statements per recipient, so its window grows with them;
	// this one goes to two.
	{
		name: "the broadcast route", route: "POST /api/v1/broadcasts (writeBroadcast)",
		ready: readyBroadcast, window: storetest.XidWindowOf(16,
			"the broadcast's insert, its keyed request's recovery point, then for each of its two "+
				"recipients the message's node, the message's insert, the read of its block state, the batch writing its "+
				"block index, the batch appending message.created and what the node write stated, and its first attempt's insert, and "+
				"last the keyed request's commit mark and the COMMIT ending them"),
	},
	// The direct message runs three transactions, the listener call holding none: the create -
	// its write phase's one batch, the keyed request's commit mark and its COMMIT - the
	// delivery's claim, and its settle - the attempt's update, the batch appending
	// message.delivery, the commit mark and the COMMIT. One shape judges all three, so its
	// bound is the claim's.
	{
		name: "the direct message route", route: "POST /api/v1/agents/{session_id}/messages (createAgentMessage, createStoredMessage)",
		ready: readyDirectMessage, window: storetest.XidWindowOf(5,
			"the claim's lock of the message row, its read of the pending attempt, the attempt's "+
				"claim, the keyed request's commit mark and the COMMIT ending them"),
	},
	// A decline of a block ask writes the block resolved into the spec, and that document write
	// is queued on the ledger with the ask's own writes: the window is the one batch.
	{
		name: "the ask decline route", route: "POST /api/v1/asks/{id}/decline on a block ask (declineAsk)",
		ready: readyBlockAskDecline, window: storetest.XidBatchedWindow,
	},
	{
		name: "the inbox mark-all route", route: "POST /api/v1/me/inbox/read (markInboxRead)",
		ready: readyInboxMarkAll, window: storetest.XidWindowOf(5,
			"the lock of the caller's thread rows, the marks' update, the lock of the project its "+
				"event names, the batch appending user_thread_state.updated and the COMMIT ending them"),
	},
	{
		name: "the inbox dismiss route", route: "POST /api/v1/me/inbox/dismiss (dismissInbox)",
		ready: readyInboxDismiss, window: storetest.XidWindowOf(5,
			"the lock of the caller's thread rows, the dismissals' update, the lock of the project its "+
				"event names, the batch appending user_thread_state.updated and the COMMIT ending them"),
	},
}
