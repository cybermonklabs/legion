package routes

import (
	"cmp"
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func refuseListAtCut(ctx context.Context, query AskListV2Query) error {
	if _, past := asof.CutFrom(ctx); !past {
		return nil
	}
	const openThen = "a list at a past time holds the asks that were open then, whoever they waited on and whenever they were opened"
	state := cmp.Or(query.State, asks.StateOpen)
	refused := cmp.Or(
		apiform.RefuseFormAtCut(ctx, state != asks.StateOpen, "state="+state, openThen),
		apiform.RefuseFormAtCut(ctx, query.WaitingOn.Set, "waiting_on", openThen),
		apiform.RefuseFormAtCut(ctx, query.From != nil, "from", openThen),
		apiform.RefuseFormAtCut(ctx, query.To != nil, "to", openThen),
		apiform.RefuseFormAtCut(ctx, query.Source != "", "source", "the question map of a document is read at the present only"),
	)
	scopes := len(query.Project)
	if query.AuthorSession != "" {
		scopes++
	}
	switch {
	case refused != nil:
		return refused
	case scopes != 1 || slices.Contains(query.Project, ""):
		return apicode.Refuse(apicode.AsOfNotServed, "project, author_session: a list at a past time is of one project or of one session; send one project or an author_session")
	case query.Sort != routing.QuerySort{Field: "created_at"}:
		return apicode.Refuse(apicode.AsOfNotServed, "sort: a list at a past time is in the order of created_at, the oldest first, and the default is sort=priority; send sort=created_at")
	}
	return nil
}

// LeftOutV2 is UnmarkedLeftOutV2 for a read that answers include=mark at a past time.
func LeftOutV2(place string) []asof.AbsentField {
	return append(UnmarkedLeftOutV2(place), asof.AbsentField{Pointer: place + "/mark/snoozed_until", Reason: asof.ReasonNoEvent})
}

// UnmarkedLeftOutV2 are the members of the ask at place that an answer on /api/v2 can leave out at a
// past time.
func UnmarkedLeftOutV2(place string) []asof.AbsentField {
	thread := place + "/thread"
	reply := thread + "/replies/*"
	return slices.Concat(
		asof.StillRequiring(asof.SharedWithInboxRow, asof.AskFields(place), place+"/approval/documents", place+"/anchor/block_id"),
		asof.StillRequiring(asof.SharedWithInboxRow, asof.RouteReachFields(thread), thread+"/route_status", thread+"/route_holder", thread+"/route_status_reason"),
		asof.StillRequiring(asof.SharedWithInboxRow, asof.CommentFields(reply),
			reply+"/body", reply+"/reply_block/text", reply+"/reply_block/removed", reply+"/anchor/orphaned", reply+"/anchor/block_id",
			reply+"/deliveries/*/state", reply+"/deliveries/*/reply_id", reply+"/deliveries/*/envelope_id", reply+"/deliveries/*/resolve_error",
			reply+"/deliveries/*/created_at", reply+"/deliveries/*/delivery", reply+"/deliveries/*/session_id"),
	)
}
