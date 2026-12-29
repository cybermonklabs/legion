package workflowstore

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TaskCloseHold pairs a displayed head with the project that can see its executing team.
type TaskCloseHold struct {
	Head        report.TaskCloseWaitHead
	TeamProject string
}

func (w *TaskWorkflow) ReadTaskCloseHolds(ctx context.Context, q store.Queryer) ([]TaskCloseHold, error) {
	if !w.Open || !w.Plan.TaskForm() {
		return nil, nil
	}
	var tasks, runs, receipts, heads, repos []string
	var numbers []int
	var repositoryIDs, pullIDs []int64
	teams := make(map[string]string)
	for i := range w.Tasks {
		slot := &w.Tasks[i]
		definition := w.PlanTask(slot.ID)
		attempt := w.TaskResultAttempt(slot)
		if definition == nil || definition.TaskKey() != slot.Key || !definition.ProducesWork() ||
			attempt == nil || !attempt.PassStands || attempt.Delivered || attempt.Report == nil {
			continue
		}
		pull := ResultPullRequest(attempt)
		identity := w.byAttempt[attempt.ID]
		head := attempt.Report.Commit
		if pull == nil || pull.Number <= 0 || identity.pullRepositoryID <= 0 || identity.pullRequestID <= 0 || !commitid.Valid(head) || commitid.Zero(head) {
			continue
		}
		tasks = append(tasks, slot.ID)
		runs = append(runs, attempt.ID)
		receipts = append(receipts, attempt.Report.ID)
		heads = append(heads, head)
		repos = append(repos, strings.ToLower(pull.Repository))
		numbers = append(numbers, pull.Number)
		repositoryIDs = append(repositoryIDs, identity.pullRepositoryID)
		pullIDs = append(pullIDs, identity.pullRequestID)
		teams[slot.ID] = attempt.TeamProject
	}
	if len(tasks) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, taskCloseHolds, w.Issue, report.Event, tasks, runs, receipts, heads, repos, numbers, repositoryIDs, pullIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var holds []TaskCloseHold
	for rows.Next() {
		var head report.TaskCloseWaitHead
		if err := rows.Scan(&head.Task, &head.Head, &head.Since); err != nil {
			return nil, err
		}
		holds = append(holds, TaskCloseHold{Head: head, TeamProject: teams[head.Task]})
	}
	return holds, rows.Err()
}

const taskCloseHolds = `
	select r.task, h.head_sha, greatest(accepted.at, h.attributed_open_since)
	from unnest($3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::int[], $9::bigint[], $10::bigint[])
		with ordinality as r(task, run, receipt, head, repo, number, repository_id, pull_id, ordinal)
	join pull_request_heads h on h.number = r.number
		and h.pull_repository_id = r.repository_id and h.pull_request_id = r.pull_id
	join lateral (
		select min(e.created_at) as at from events e
		where e.issue_key = $1 and e.type = $2 and e.payload->>'receipt' = r.receipt and e.payload->>'run' = r.run
	) accepted on accepted.at is not null
	where h.issue_key = $1 and h.attribution_complete and h.state = 'open'
		and h.head_sha = r.head and h.attributed_open_since is not null
		and not exists (
			select from pull_request_heads other
			where other.number = h.number and other.repo <> h.repo
				and ((other.pull_repository_id, other.pull_request_id) = (r.repository_id, r.pull_id)
					and (other.state = 'merged' or other.event_at is null or other.event_at >= h.event_at)
					or lower(other.repo) in (r.repo, lower(h.repo))
					and (other.pull_repository_id, other.pull_request_id) is distinct from (r.repository_id, r.pull_id))
		)
	order by r.ordinal`
