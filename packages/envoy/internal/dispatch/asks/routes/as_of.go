package routes

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

const sharedWithInboxRow = "packages/envoy-client reads each ask of the Inbox as an InboxRow of packages/contracts, which shares the schema of this member and requires it."

// LeftOutV2 are the members of the ask at place that an answer on /api/v2 can leave out at a past time.
func LeftOutV2(place string) []asof.AbsentField {
	thread := place + "/thread"
	reply := thread + "/replies/*"
	return slices.Concat(
		asof.StillRequiring(sharedWithInboxRow, asof.AskFields(place), place+"/approval/documents", place+"/anchor/block_id"),
		asof.StillRequiring(sharedWithInboxRow, asof.RouteReachFields(thread), thread+"/route_status", thread+"/route_holder", thread+"/route_status_reason"),
		asof.StillRequiring(sharedWithInboxRow, asof.CommentFields(reply),
			reply+"/body", reply+"/reply_block/text", reply+"/reply_block/removed", reply+"/anchor/orphaned", reply+"/anchor/block_id",
			reply+"/deliveries/*/state", reply+"/deliveries/*/reply_id", reply+"/deliveries/*/envelope_id", reply+"/deliveries/*/resolve_error",
			reply+"/deliveries/*/created_at", reply+"/deliveries/*/delivery", reply+"/deliveries/*/session_id"),
		[]asof.AbsentField{{Pointer: place + "/mark/snoozed_until", Reason: asof.ReasonNoEvent}},
	)
}
