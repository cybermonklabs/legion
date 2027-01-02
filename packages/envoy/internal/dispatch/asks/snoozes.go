package asks

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SnoozeTarget is what a change of a snooze must know first: whether the time that it names is still
// to come, the project of the ask, and the issue or the document that the ask stands on. The last two
// are nil where there is no such ask or it was hidden (access.Hide).
type SnoozeTarget struct {
	Future  bool
	Project *string
	Stands  *store.Owner
}

// SnoozeTargetUnchecked reads the target of a snooze of the ask until a time, or of its end where until is
// nil.
func SnoozeTargetUnchecked(ctx context.Context, q store.Queryer, askID string, until *time.Time) (SnoozeTarget, error) {
	var target SnoozeTarget
	var issue, document *string
	if err := q.QueryRow(ctx, `
		select coalesce($2::timestamptz > now(), false), a.project_key, a.issue_key, a.artifact_id::text
		from (select) asked
		left join `+rows.Judged(rows.ID, rows.ProjectKey, rows.IssueKey, rows.ArtifactID)+` a on a.id = $1`, askID, until,
	).Scan(&target.Future, &target.Project, &issue, &document); err != nil {
		return SnoozeTarget{}, err
	}
	target.Stands = store.OwnerOf(issue, document)
	if access.HidesID(ctx, askID) {
		target.Project, target.Stands = nil, nil
	}
	return target, nil
}
