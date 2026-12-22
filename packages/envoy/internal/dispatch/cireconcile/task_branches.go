package cireconcile

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The startup sweep spends part of a pass alongside its pull request work.
const taskBranchIssuesPerPass = 32

type taskBranchRecovery struct {
	listed  bool
	pending []string
}

func (r *Reconciler) recoverTaskBranches(ctx context.Context, writer Writer, c *counts) *stop {
	if r.GitHub == nil {
		return nil
	}
	if !r.taskBranches.listed {
		rows, err := r.Pool.Query(ctx, `select i.key from issues i
			where i.status in ('in_progress', 'testing', 'needs_review') and (
				exists (select 1 from legion_settings s where s.project = i.project_key)
				or exists (select 1 from artifacts a where a.issue_key = i.key and a.kind = 'doc'
					and (a.role = $1 or (a.role is null and a.slug = $2
						and not exists (select 1 from artifact_retirements ar where ar.artifact_id = a.id)))
					and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)))
			order by i.key`, model.ArtifactRoleVerification, model.RoleDocumentSlugs[model.ArtifactRoleVerification])
		if err == nil {
			r.taskBranches.pending, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil {
			r.Logger.Warn("ci reconcile did not list issues for task branch recovery", "error", err)
			return nil
		}
		r.taskBranches.listed = true
	}
	for range min(len(r.taskBranches.pending), taskBranchIssuesPerPass) {
		if r.cutShort(ctx, c) {
			break
		}
		issue := r.taskBranches.pending[0]
		r.taskBranches.pending = r.taskBranches.pending[1:]
		scope, err := r.recoverIssueTaskBranches(ctx, writer, c, issue)
		if err == nil {
			continue
		}
		r.taskBranches.pending = append(r.taskBranches.pending, issue)
		if at := r.stopAt(err, scope); at != nil {
			return at
		}
		if !r.cutShort(ctx, c) {
			githubreads.NoteFailure(ctx, err)
			r.Logger.Warn("ci reconcile did not recover task branch CI", "issue", issue, "error", err)
		}
	}
	return nil
}

func (r *Reconciler) recoverIssueTaskBranches(ctx context.Context, writer Writer, c *counts, issue string) (string, error) {
	resolved, err := refs.IssueRepository(ctx, r.Pool, issue)
	if err != nil || resolved == nil {
		return githubapp.AppScope, err
	}
	owner, name, err := refs.SplitGitHubRepo(*resolved)
	if err != nil {
		return githubapp.AppScope, err
	}
	prior, covered, err := delivery.TaskCIRecovery(ctx, r.Pool, issue, *resolved)
	if err != nil {
		return githubapp.AppScope, err
	}
	token, err := r.GitHub.RepositoryToken(ctx, owner, name)
	if err != nil {
		return githubapp.AppScope, err
	}
	scope := r.GitHub.TokenScope(token)
	before := func() {
		r.pace(ctx, c)
		c.restRequests++
	}
	before()
	heads, err := r.GitHub.BranchesMatching(ctx, token, owner, name, "legion/"+issue)
	if err != nil {
		return scope, err
	}
	for branch, held := range prior {
		if _, found := heads[branch]; !found && held.Head != "" {
			heads[branch] = ""
		}
	}
	var failed error
	for _, branch := range slices.Sorted(maps.Keys(heads)) {
		head, held := heads[branch], prior[branch]
		key, taskBranch := contracts.TaskBranchIssue(branch)
		if !taskBranch || key != issue || covered[branch] || head == held.Head {
			continue
		}
		before()
		activity, err := r.GitHub.LatestBranchActivity(ctx, token, owner, name, branch)
		if err != nil {
			return scope, err
		}
		if !activity.Confirms(branch, head) {
			failed = errors.Join(failed, fmt.Errorf("latest activity for %s on %s did not confirm its current ref", branch, *resolved))
			continue
		}
		if held.At != nil && activity.Timestamp.Before(*held.At) {
			failed = errors.Join(failed, fmt.Errorf("latest activity for %s on %s predates a recorded push", branch, *resolved))
			continue
		}
		if head != "" {
			runs, err := r.GitHub.CommitCheckRuns(ctx, token, owner, name, head, maxPages, before)
			if err != nil {
				return scope, err
			}
			for i := range runs {
				if runs[i].GetHeadSHA() != head {
					return scope, fmt.Errorf("a check run listed for %s on %s named head %s", head, *resolved, runs[i].GetHeadSHA())
				}
			}
			_, ok := r.recordRuns(ctx, writer, pullHead{owner: strings.ToLower(owner), repo: strings.ToLower(name),
				number: contracts.BranchCIRecord, sha: head}, runs)
			if !ok {
				return scope, fmt.Errorf("could not record check runs for %s on %s at %s", branch, *resolved, head)
			}
		}
		if err := delivery.KeepRecoveredTaskCIHead(ctx, r.Pool, issue, *resolved, branch, head, activity.Timestamp, held); err != nil {
			return scope, err
		}
	}
	return scope, failed
}
