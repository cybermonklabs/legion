package api

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *server) prepareRunLaunch(write *runReportWrite) error {
	if err := s.prepareTaskLaunchHead(write); err != nil {
		return err
	}
	if s.deps.ConflictWorker == nil || s.deps.GitHub == nil {
		return nil
	}
	write.reviewComparisonSupported = true
	request := write.request
	input := v2Body[report.Binding](request)
	if input.TeamRun == "" {
		return nil
	}
	team, err := runReportUUID("team_run", input.TeamRun)
	if err != nil {
		return err
	}
	if _, err := runReportUUID("binding_id", input.BindingID); err != nil {
		return err
	}
	number, err := runReportLaunchNumber(request)
	if err != nil {
		return err
	}
	ctx := taskDependencyContext(request.Context(), write.writer.callerProject)
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	var comparison *report.ReviewComparison
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var role, roleType, project string
		err := tx.QueryRow(ctx, `select coalesce(task->>'role', ''), coalesce(task->>'type', ''), team_project
			from workflow_task_attempts where issue_key = $1 and id = $2 and team_run = $3`, write.issue, write.run, team).
			Scan(&role, &roleType, &project)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !report.IsReviewTaskRole(role, roleType) || !write.writer.provesProjectDaemon(project) {
			return nil
		}
		if err := taskSourceScope(ctx, tx, write.writer, write.issue); err != nil {
			return err
		}
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, write.issue)
		if err != nil {
			return err
		}
		a := workflow.Attempt(write.run)
		if a == nil || a.TeamRun != team || !workflow.LaunchAllowed(a) {
			return nil
		}
		if latest := a.LatestLaunch(); latest != nil && (!latest.Retired || number <= latest.Number) {
			return nil
		}
		slot := workflow.Slot(a.TaskKey)
		if slot == nil || slot.ReadinessRevision != input.ReadinessRevision {
			return nil
		}
		if err := requireCurrentTaskLaunchTeam(ctx, tx, workflow, a); err != nil {
			return err
		}
		if err := requireTaskLaunchSourceApproval(ctx, tx, workflow, slot, a); err != nil {
			return err
		}
		placement, err := taskLaunchPlacement(ctx, tx, workflow, a, input, number, taskLaunchOpeningPull(workflow, a), write.defaultHead)
		if err != nil {
			return err
		}
		if !workflow.CheckInputRevisionMatches(a, placement) {
			return nil
		}
		comparison = workflow.ReviewComparisonSubject(a, placement)
		return nil
	})
	if err != nil {
		return err
	}
	if comparison != nil {
		write.reviewComparisonSupported = comparison.Base == "" || s.proveReviewComparison(ctx, comparison)
		write.reviewComparison = comparison
	}
	return nil
}

// A comparison must leave time for the daemon's ten-second confirmation and the binding transaction.
func (s *server) proveReviewComparison(ctx context.Context, comparison *report.ReviewComparison) (supported bool) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	owner, repo, err := refs.SplitGitHubRepo(comparison.Repository)
	if err != nil {
		return true
	}
	client := s.deps.GitHub
	token, repositoryID, err := client.RepositoryContentsAccess(ctx, owner, repo)
	if err != nil || client.ProveReviewPull(ctx, owner, repo, repositoryID, comparison.PullRequest, comparison.Base, comparison.Head) != nil {
		return true
	}
	comparison.RepositoryID = repositoryID
	answer, err := s.deps.ConflictWorker.ReviewComparison(ctx, conflicts.ReviewRequest{
		ReviewSubject: conflicts.ReviewSubject{Repo: comparison.Repository, RepositoryID: repositoryID,
			Base: comparison.Base, Head: comparison.Head, Previous: comparison.Previous},
		FetchToken: token,
	})
	if err != nil {
		return !errors.Is(err, conflicts.ErrReviewComparisonUnsupported)
	}
	if answer.Ambiguous {
		comparison.State = report.ReviewComparisonAmbiguous
	} else if answer.MergeBase != "" {
		comparison.State = report.ReviewComparisonProved
		comparison.MergeBase, comparison.PreviousAncestor = answer.MergeBase, answer.PreviousAncestor
	}
	return true
}
