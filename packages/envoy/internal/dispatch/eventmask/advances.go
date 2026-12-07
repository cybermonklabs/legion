package eventmask

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
)

// NeedsAdvancesWalk reports whether an inherited entry can cross a hidden issue.
func (read IssuePayload) NeedsAdvancesWalk(hidden Hidden) bool {
	return read.hasInherited && !hidden.Priorities &&
		(hidden.issue(read.parent) || slices.ContainsFunc(read.ancestors, hidden.issueKey))
}

// AdvancesAtEventsSQL reads each event's inherited priorities at its stored created_at.
// ids is a bigint[] parameter. visibleIssue is a trusted predicate on issues i.
// API readers use row security. Bus readers pass the intersection of their present sight.
// The walk starts at the event's own issue whatever visibleIssue answers: every reader of the event
// sees it, while a bus session's sight lists only the projects of the issues the payload names. Each
// issue above it must pass visibleIssue: the walk reads no priority of the first that fails, nor above.
// Each lateral query reuses the issue read's shadows and advances terms at its own cut.
func AdvancesAtEventsSQL(ids, visibleIssue string, depthCap int) string {
	return `select cut.id, reached.inherited
	from public.events cut
	cross join lateral (
		with recursive issues as not materialized (
			select i.* from (` + asof.ShadowAt("issues", "cut.created_at") + `) i
			where i.key = cut.issue_key or (` + visibleIssue + `)
		), priority_tuples as not materialized (
			select t.* from (` + asof.ShadowAt("priority_tuples", "cut.created_at") + `) t
			where t.from_kind <> '` + prioritystore.KindIssue + `'
				or exists (select 1 from issues i where i.key = t.from_id)
		), subjects as (select cut.issue_key as key), ` + prioritystore.PrioritiesLiveAtCut + `,
		` + prioritystore.AdvancesTermsJoining(prioritystore.AdvancesWalk(depthCap), prioritystore.AdvancesLiveAtCut) + `
		select inherited from advances where issue_key = cut.issue_key
	) reached
	where cut.id = any(` + ids + `::bigint[])`
}

// ReadAdvancesAtEvents sends one statement for all event cuts that need a walk.
// An empty result for an event is a non-nil slice, distinct from an event not read.
func ReadAdvancesAtEvents(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, statement string, args ...any) (map[int64][]string, error) {
	rows, err := q.Query(asof.WithoutCut(ctx), statement, args...)
	if err != nil {
		return nil, fmt.Errorf("read event-time advances: %w", err)
	}
	defer rows.Close()
	walks := map[int64][]string{}
	for rows.Next() {
		var id int64
		var inherited []string
		if err := rows.Scan(&id, &inherited); err != nil {
			return nil, err
		}
		if inherited == nil {
			inherited = []string{}
		}
		walks[id] = inherited
	}
	return walks, rows.Err()
}
