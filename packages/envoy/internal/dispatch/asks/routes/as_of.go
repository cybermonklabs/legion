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
