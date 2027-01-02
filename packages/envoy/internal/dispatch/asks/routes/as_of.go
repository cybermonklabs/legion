package routes

import (
	"cmp"
	"context"
	"slices"

	askops "github.com/sjawhar/envoy/dispatchops/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func refuseListAtCut(ctx context.Context, in *askops.ListInput) error {
	if _, past := asof.CutFrom(ctx); !past {
		return nil
	}
	openThen := "a list at a past time holds the asks that were open then, whoever they waited on and whenever they were opened"
	state, scopes := cmp.Or(in.State, asks.StateOpen), len(in.Project)
	named := namesAsks(in)
	if named {
		openThen = "the asks of an issue or a document, and those that ids names, are at a past time as they were then, whoever they waited on and whenever they were opened"
		scopes++
	}
	refused := cmp.Or(
		apiform.RefuseFormAtCut(ctx, !named && state != asks.StateOpen, "state="+state, openThen),
		apiform.RefuseFormAtCut(ctx, in.WaitingOn.Set, "waiting_on", openThen),
		apiform.RefuseFormAtCut(ctx, in.From.Set, "from", openThen),
		apiform.RefuseFormAtCut(ctx, in.To.Set, "to", openThen),
		apiform.RefuseFormAtCut(ctx, in.Source != "", "source", "the question map of a document is read at the present only"),
	)
	if in.AuthorSession != "" {
		scopes++
	}
	switch {
	case refused != nil:
		return refused
	case scopes != 1 || slices.Contains(in.Project, ""):
		return apicode.Refuse(apicode.AsOfNotServed, "project, author_session, issue, artifact, ids: a list at a past time is of one project, of one session, of one issue, of one document or of the asks that ids names; send one of them alone")
	case named && byActivity(in):
		return apicode.Refuse(apicode.AsOfNotServed, "sort: the last activity in a thread is read at the present only, and a list at a past time is in the order of created_at; send sort=created_at")
	case !named && in.Sort != "created_at":
		return apicode.Refuse(apicode.AsOfNotServed, "sort: a list at a past time is in the order of created_at, the oldest first, and the default is sort=priority; send sort=created_at")
	}
	return nil
}
