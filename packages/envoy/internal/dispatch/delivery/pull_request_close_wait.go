package delivery

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type attributedOpenHead struct {
	issue, head          string
	repositoryID, pullID int64
	since                *time.Time
}

func readAttributedOpenHead(ctx context.Context, tx pgx.Tx, repo string, number int) (attributedOpenHead, error) {
	var head attributedOpenHead
	err := tx.QueryRow(ctx, `select coalesce(issue_key, ''), head_sha, coalesce(pull_repository_id, 0),
		coalesce(pull_request_id, 0), attributed_open_since
		from pull_request_heads where repo = $1 and number = $2`, repo, number).
		Scan(&head.issue, &head.head, &head.repositoryID, &head.pullID, &head.since)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return head, err
}

type taskCloseWaitWake struct {
	event model.Event
	basis attributedOpenHead
}

func taskCloseWaitChanges(repo string, number int, before, after attributedOpenHead) []taskCloseWaitWake {
	if before.since != nil && after.since != nil && before.since.Equal(*after.since) &&
		before.issue == after.issue && before.head == after.head && before.repositoryID == after.repositoryID && before.pullID == after.pullID {
		return nil
	}
	var changes []taskCloseWaitWake
	for _, basis := range []attributedOpenHead{before, after} {
		if basis.since != nil {
			issue := basis.issue
			changes = append(changes, taskCloseWaitWake{basis: basis, event: model.Event{
				IssueKey: &issue,
				Type:     report.TaskGitHubReadinessChangedEvent,
				Actor:    AttributionEventActor,
				Payload:  report.TaskGitHubReadinessWake{Repository: repo, Number: number, Head: after.head},
			}})
		}
	}
	return changes
}

func selectedTaskCloseWaitChanges(ctx context.Context, tx pgx.Tx, candidates []taskCloseWaitWake) ([]model.Event, error) {
	var changes []model.Event
	var notified string
	for _, candidate := range candidates {
		basis := candidate.basis
		if basis.issue == notified {
			continue
		}
		var selected bool
		if err := tx.QueryRow(ctx, `select exists (
			select from workflow_task_slots s join workflow_run_reports r on r.issue_key = s.issue_key
				and r.run_id = coalesce(s.attempt, s.result_attempt)
			where s.issue_key = $1 and not s.cancelled and r.state in ('accepted', 'applied')
				and r.task_decision = 'pass' and r.commit_id = $2 and r.pull_repository_id = $3 and r.pull_request_id = $4
		)`, basis.issue, basis.head, basis.repositoryID, basis.pullID).Scan(&selected); err != nil {
			return nil, err
		}
		if selected {
			changes = append(changes, candidate.event)
			notified = basis.issue
		}
	}
	return changes, nil
}
