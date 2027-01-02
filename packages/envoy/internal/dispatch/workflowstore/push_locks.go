package workflowstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PushLock is a branch that a running CI fix holds. Until the fix reports, only the agent of the
// fix's open launch may push to the branch: Session is that agent's session, or "" while the fix has
// no open launch, and then no agent may push to it.
type PushLock struct {
	Repository string
	Ref        string
	Issue      string
	Task       string
	Attempt    string
	Check      string
	Source     string
	Session    string
}

const pushLockBranchStatement = `
	select h.head_ref from pull_request_heads h
	where lower(h.repo) = lower($1) and h.head_ref <> ''
	  and (h.number = $2 or $2 = 0 and h.head_sha = $3 and h.issue_key = $4 and h.state = 'open')
	  and pull_request_head_in_repo(h.repo, h.number)
	order by h.event_at desc nulls last, h.checked_at desc nulls last, h.repo collate "C"
	limit 1`

// PushLocks answers the branches of repository that the running CI fixes of the workflow hold. A CI
// fix holds the head branch of the pull request of the implementation whose check failed, from when
// Dispatch starts the fix until the fix reports or stops being the task's current attempt.
func (w *TaskWorkflow) PushLocks(ctx context.Context, q store.Queryer, repository string) ([]PushLock, error) {
	if !w.Open {
		return nil, nil
	}
	var locks []PushLock
	for _, failure := range w.CIFailures {
		if failure.Fix == "" || !strings.EqualFold(failure.Repository, repository) ||
			slices.ContainsFunc(locks, func(lock PushLock) bool { return lock.Attempt == failure.Fix }) {
			continue
		}
		fix, source := w.Attempt(failure.Fix), w.Attempt(failure.Source)
		if fix == nil || source == nil || !fix.Current || fix.FixCheck == "" || fix.Report != nil {
			continue
		}
		number := 0
		if pull := ResultPullRequest(source); pull != nil && strings.EqualFold(pull.Repository, failure.Repository) {
			number = pull.Number
		}
		var branch string
		err := q.QueryRow(ctx, pushLockBranchStatement, failure.Repository, number, failure.Head, w.Issue).Scan(&branch)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read the branch that the CI fix %s of %s holds: %w", fix.ID, w.Issue, err)
		}
		session := ""
		if launch := fix.LatestLaunch(); launch != nil && !launch.Retired && launch.EndedAt == nil {
			session = launch.Session
		}
		locks = append(locks, PushLock{Repository: strings.ToLower(failure.Repository), Ref: "refs/heads/" + branch, Issue: w.Issue,
			Task: fix.Task, Attempt: fix.ID, Check: fix.FixCheck, Source: source.ID, Session: session})
	}
	return locks, nil
}
