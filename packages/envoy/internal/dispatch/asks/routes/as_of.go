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
		apiform.RefuseFormAtCut(ctx, query.Kind != "", "kind", openThen),
		apiform.RefuseFormAtCut(ctx, query.From != nil, "from", openThen),
		apiform.RefuseFormAtCut(ctx, query.To != nil, "to", openThen),
		apiform.RefuseFormAtCut(ctx, query.Source != "", "source", "the question map of a document is read at the present only"),
		apiform.RefuseFormAtCut(ctx, query.IDs != nil, "ids", openThen),
	)
	scopes := len(query.Project)
	if query.Agent != "" {
		scopes++
	}
	switch {
	case refused != nil:
		return refused
	case scopes != 1 || slices.Contains(query.Project, ""):
		return apicode.Refuse(apicode.AsOfNotServed, "project, agent: a list at a past time is of one project, of one agent, of one issue or about one document; send one project, an agent, an issue or an artifact")
	}
	return refuseOrderAtCut(ctx, query.Sort)
}

func refuseOrderAtCut(ctx context.Context, sort routing.QuerySort) error {
	return apiform.RefuseFormAtCut(ctx, sort != routing.QuerySort{Field: "created_at"}, "sort",
		"a list at a past time is in the order of created_at, the oldest first, which is the default")
}

// LeftOutV2 is UnmarkedLeftOutV2 for a read that answers include=mark at a past time.
func LeftOutV2(place string) []asof.AbsentField {
	return append(UnmarkedLeftOutV2(place), asof.AbsentField{Pointer: place + "/mark/snoozed_until", Reason: asof.ReasonNoEvent})
}

// UnmarkedLeftOutV2 are the members of the ask at place that an answer on /api/v2 can leave out at a
// past time.
func UnmarkedLeftOutV2(place string) []asof.AbsentField {
	thread := place + "/thread"
	return slices.Concat(
		asof.StillRequiring(asof.SharedWithInboxRow, asof.AskFields(place), place+"/approval/documents", place+"/anchor/block_id"),
		asof.StillRequiring(asof.SharedWithInboxRow, asof.RouteReachFields(thread), thread+"/route_status", thread+"/route_holder", thread+"/route_status_reason"),
		asof.ReplyFields(asof.SharedWithInboxRow, thread+"/replies/*"),
	)
}
