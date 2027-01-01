package sessionanswers

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var outOfSightQuery = `select ` + access.HiddenSessionClause("$1::text", "$2")

// OutOfSight reports whether session works in a private project that viewer does not see
// (access.HiddenSessionClause). Such a session lists nothing to viewer, as one Dispatch holds nothing
// for.
func OutOfSight(ctx context.Context, q queryRower, viewer model.Viewer, session string) (bool, error) {
	return judgeSession(ctx, q, outOfSightQuery, viewer, session)
}

var unfoundQuery = `select ` + access.UnfoundSessionClause("$1::text", "$2")

// Unfound reports whether session is one that OutOfSight reports, or one that Dispatch has no record of
// (access.UnfoundSessionClause).
func Unfound(ctx context.Context, q queryRower, viewer model.Viewer, session string) (bool, error) {
	return judgeSession(ctx, q, unfoundQuery, viewer, session)
}

func judgeSession(ctx context.Context, q queryRower, query string, viewer model.Viewer, session string) (bool, error) {
	if access.SeesEveryRow(viewer) {
		return false, nil
	}
	defer access.Span(ctx)()
	var passes bool
	if err := q.QueryRow(asof.WithoutCut(ctx), query, session, access.VisibilityArgument(viewer)).Scan(&passes); err != nil {
		return false, fmt.Errorf("read whether the reader finds the session: %w", err)
	}
	return passes, nil
}
