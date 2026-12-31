package outbox

import (
	"context"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

func judgedCopy(item *batchEvent, dest destination) (access.SessionCopy, bool) {
	if !item.somebodyMisses {
		return access.SessionCopy{}, false
	}
	session, ok := subjectnames.AgentSession(dest.subject)
	return access.SessionCopy{Session: session, Project: item.project()}, ok
}

func addJudgedCopies(asked map[access.SessionCopy]struct{}, item *batchEvent, list []destination) {
	for _, dest := range list {
		if judged, ok := judgedCopy(item, dest); ok {
			asked[judged] = struct{}{}
		}
	}
}

func withoutCopies(item *batchEvent, list []destination, leftOut func(access.SessionCopy) bool) []destination {
	return slices.DeleteFunc(list, func(dest destination) bool {
		judged, ok := judgedCopy(item, dest)
		return ok && leftOut(judged)
	})
}

func leaveOutUnseenCopies(ctx context.Context, deps Deps, events []*batchEvent) {
	asked := map[access.SessionCopy]struct{}{}
	for _, event := range events {
		addJudgedCopies(asked, event, event.destinationsOf)
	}
	if len(asked) == 0 {
		return
	}
	var outOfSight map[access.SessionCopy]bool
	err := deps.lanes.statement(func() error {
		var err error
		outOfSight, err = access.CopiesOutOfSight(ctx, deps.Store.Pool, slices.Collect(maps.Keys(asked)))
		return err
	})
	for _, event := range events {
		whole := len(event.destinationsOf)
		event.destinationsOf = withoutCopies(event, event.destinationsOf, func(judged access.SessionCopy) bool {
			return err != nil || outOfSight[judged]
		})
		if err != nil && len(event.destinationsOf) < whole {
			event.endResolve(ctx, &unansweredRecipients{err: err})
		}
	}
}
