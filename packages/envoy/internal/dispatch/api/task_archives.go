package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type verifiedTaskArchive struct {
	workflowstore.TaskArchive
	repositoryID int64
	boundHeads   map[string]bool
}

func (archive verifiedTaskArchive) matchesRepository(name string, id int64) bool {
	if id > 0 {
		return archive.repositoryID == id
	}
	return strings.EqualFold(archive.Repository, name)
}

type taskArchivePull struct {
	repository       string
	number           int
	repositoryID, id int64
}

func readTaskArchivePulls(ctx context.Context, q core.Queryer, issue string, task workflowstore.PlanTask) ([]taskArchivePull, error) {
	rows, err := q.Query(ctx, `
		select repo, number, coalesce(original_repository_id, 0), coalesce(original_pull_request_id, 0)
		from workflow_task_pull_requests where issue_key = $1 and task_key = $2 order by repo, number`,
		issue, task.TaskKey())
	if err != nil {
		return nil, err
	}
	pulls, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (taskArchivePull, error) {
		var pull taskArchivePull
		err := row.Scan(&pull.repository, &pull.number, &pull.repositoryID, &pull.id)
		return pull, err
	})
	if err != nil || len(pulls) == 0 || task.ProducesWork() {
		return pulls, err
	}

	// Plan edits may change the role without releasing a pull the same slot owned as a producer.
	history, err := workflowstore.IssuesPlans(ctx, q, []string{issue})
	if err != nil {
		return nil, err
	}
	versions := history[issue].Versions
	pulls = slices.DeleteFunc(pulls, func(pull taskArchivePull) bool {
		return !slices.ContainsFunc(versions, func(version workflowstore.MadePlan) bool {
			prior := version.Plan.TaskByKey(task.TaskKey())
			return prior != nil && prior.ProducesWork() && prior.PullRequest == pull.number &&
				strings.EqualFold(prior.Repository, pull.repository)
		})
	})
	return pulls, nil
}

func (s *server) verifyTaskArchives(ctx context.Context, issue string, selected *workflowstore.Plan, submitted []workflowstore.TaskArchive) (map[string]verifiedTaskArchive, error) {
	verified := make(map[string]verifiedTaskArchive, len(submitted))
	for _, archive := range submitted {
		_, duplicate := verified[archive.Task]
		owner, repo, validRepo := strings.Cut(archive.Repository, "/")
		if duplicate || archive.Task == "" || archive.Tag == "" || strings.HasPrefix(archive.Tag, "refs/") ||
			!validRepo || owner == "" || repo == "" || strings.Contains(repo, "/") || !commitid.Valid(archive.Commit) {
			return nil, core.Errorf(apicode.PlanInput, "task %s needs one archive with an exact repository, tag and revision", archive.Task)
		}
		client := s.Deps.GitHub
		token, repositoryID, err := client.RepositoryContentsAccess(ctx, owner, repo)
		if err != nil {
			return nil, core.Errorf(apicode.PlanInput, "cannot read the remote archive for task %s", archive.Task)
		}
		root := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
		ref := "refs/tags/" + archive.Tag
		body, status, _, err := client.Read(ctx, token, root+"/git/ref/tags/"+url.PathEscape(archive.Tag))
		var named struct {
			Ref    string `json:"ref"`
			Object struct {
				SHA  string `json:"sha"`
				Type string `json:"type"`
			} `json:"object"`
		}
		if err != nil || status != http.StatusOK || json.Unmarshal(body, &named) != nil || named.Ref != ref || !commitid.Valid(named.Object.SHA) {
			return nil, core.Errorf(apicode.PlanInput, "the remote tag %s for task %s could not be verified", archive.Tag, archive.Task)
		}
		tip := named.Object.SHA
		if named.Object.Type != "commit" {
			tip, err = client.Ref(ctx, token, owner, repo, ref)
			if err != nil {
				return nil, core.Errorf(apicode.PlanInput, "the remote tag %s for task %s has no confirmed commit", archive.Tag, archive.Task)
			}
		}
		reaches := func(revision string) bool {
			if revision == tip {
				return true
			}
			body, status, _, err := client.Read(ctx, token, root+"/compare/"+revision+"..."+tip+"?per_page=1")
			var comparison struct {
				MergeBase struct {
					SHA string `json:"sha"`
				} `json:"merge_base_commit"`
			}
			return err == nil && status == http.StatusOK && json.Unmarshal(body, &comparison) == nil && comparison.MergeBase.SHA == revision
		}
		if !reaches(archive.Commit) {
			return nil, core.Errorf(apicode.PlanInput, "the remote tag %s does not reach task %s's retained revision %s", archive.Tag, archive.Task, archive.Commit)
		}
		verifiedArchive := verifiedTaskArchive{TaskArchive: archive, repositoryID: repositoryID}
		if task := selected.TaskByKey(archive.Task); task != nil {
			pulls, err := readTaskArchivePulls(ctx, s.Deps.Store.Pool, issue, *task)
			if err != nil {
				return nil, err
			}
			for _, pull := range pulls {
				if !verifiedArchive.matchesRepository(pull.repository, pull.repositoryID) {
					continue
				}
				head, err := pull.readHead(ctx, s.Deps.Store.Pool)
				if err != nil {
					return nil, err
				}
				if head.Head != archive.Commit && archivePullHeadKnown(head, issue) && reaches(head.Head) {
					if verifiedArchive.boundHeads == nil {
						verifiedArchive.boundHeads = make(map[string]bool)
					}
					verifiedArchive.boundHeads[head.Head] = true
				}
			}
		}
		verified[archive.Task] = verifiedArchive
	}
	return verified, nil
}

func guardRemovedTasks(ctx context.Context, tx pgx.Tx, issue string, previous, selected *workflowstore.Plan,
	reasons map[string]string, verified map[string]verifiedTaskArchive,
) error {
	if !previous.TaskForm() {
		if len(verified) != 0 {
			return core.Errorf(apicode.PlanInput, "task archives require an existing plan of tasks")
		}
		return nil
	}
	kept := make(map[string]bool, len(selected.Tasks))
	for _, task := range selected.Tasks {
		kept[task.TaskKey()] = true
	}
	removed := make(map[string]workflowstore.PlanTask)
	for _, task := range previous.Tasks {
		if !kept[task.TaskKey()] {
			removed[task.TaskKey()] = task
		}
	}
	for key := range verified {
		if _, dropping := removed[key]; !dropping {
			return core.Errorf(apicode.PlanInput, "archive for %s does not name a task this plan removes", key)
		}
	}
	if len(removed) == 0 {
		return nil
	}
	return guardTaskArchives(ctx, tx, issue, removed, reasons, verified)
}

func guardTaskArchives(ctx context.Context, tx pgx.Tx, issue string, removed map[string]workflowstore.PlanTask,
	reasons map[string]string, verified map[string]verifiedTaskArchive,
) error {
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, slot := range workflow.Tasks {
		task, dropping := removed[slot.Key]
		if !dropping || slot.Cancelled {
			continue
		}
		id := task.ID
		reported := reportedTaskWork(workflow, slot.Key)
		archive, ok := verified[slot.Key]
		keepsReport := reported != nil && !reported.Delivered
		if keepsReport {
			if reasons[id] == "" {
				return core.Errorf(apicode.PlanInput, "task %s still holds unmerged work at %s and needs an explicit disposition: transfer it or cancel it with its verified remote archive", id, reported.Report.Commit)
			}
			placement := taskArchiveReportPlacement(reported)
			if !ok || placement == nil || !archive.matchesRepository(placement.Repository, placement.RepositoryID) || archive.Commit != reported.Report.Commit {
				return core.Errorf(apicode.PlanInput, "task %s still holds unmerged work at %s and needs its verified remote archive", id, reported.Report.Commit)
			}
		}
		var boundHead string
		keepsBoundHead := false
		pulls, err := readTaskArchivePulls(ctx, tx, issue, task)
		if err != nil {
			return err
		}
		for _, pull := range pulls {
			head, err := verifyBoundTaskPullArchive(ctx, tx, issue, id, pull, archive, reported, reasons[id])
			if err != nil {
				return err
			}
			if head != "" {
				boundHead = head
				keepsBoundHead = keepsBoundHead || archive.Commit == head
			}
		}
		if boundHead != "" && !keepsReport && !keepsBoundHead {
			return core.Errorf(apicode.PlanInput, "task %s's archive must name an exact bound revision, including its unmerged work at %s", id, boundHead)
		}
		if !ok {
			continue
		}
		// A prior report does not account for work a newer attempt has pushed.
		var launch *workflowstore.AttemptLaunch
		if producer := workflow.Attempt(slot.Attempt); producer != nil && producer.TaskKey == slot.Key &&
			workflowstore.PlanTask(producer.Definition).ProducesWork() && producer.Report == nil {
			launch = producer.LatestLaunch()
		}
		switch {
		case launch != nil && launch.Session != "" && launch.Placement != nil:
			if reasons[id] == "" {
				return core.Errorf(apicode.PlanInput, "task %s needs a cancellation disposition to record its verified remote archive", id)
			}
			if !archive.matchesRepository(launch.Placement.Repository, launch.Placement.RepositoryID) {
				return core.Errorf(apicode.PlanInput, "task %s's archive does not match the confirmed launch repository", id)
			}
		case reported == nil && boundHead == "":
			return core.Errorf(apicode.PlanInput, "task %s has no confirmed producing launch for its archive", id)
		case reported != nil && reported.Delivered && boundHead == "":
			continue
		}
		if _, err := tx.Exec(ctx, `update workflow_task_slots set archive = $3 where issue_key = $1 and task_key = $2`, issue, slot.Key, archive.TaskArchive); err != nil {
			return err
		}
	}
	return nil
}

func reportedTaskWork(workflow *workflowstore.TaskWorkflow, task string) *workflowstore.TaskAttempt {
	for i := len(workflow.Attempts) - 1; i >= 0; i-- {
		attempt := &workflow.Attempts[i]
		if attempt.TaskKey == task && workflowstore.PlanTask(attempt.Definition).ProducesWork() &&
			attempt.Report != nil && attempt.Report.Commit != "" {
			return attempt
		}
	}
	return nil
}

func archivePullHeadKnown(head workflowstore.TaskPullHead, issue string) bool {
	return head.Identified() && !head.Ambiguous && head.Issue == issue && head.InRepository != nil && *head.InRepository &&
		commitid.Valid(head.Head) && !commitid.Zero(head.Head)
}

func (pull taskArchivePull) readHead(ctx context.Context, q store.Queryer) (workflowstore.TaskPullHead, error) {
	return workflowstore.ReadTaskPullHeadByID(ctx, q, pull.number, pull.repositoryID, pull.id)
}

func taskArchiveReportPlacement(reported *workflowstore.TaskAttempt) *report.Placement {
	if reported == nil {
		return nil
	}
	for _, launch := range reported.Launches {
		if uint64(launch.Number) == reported.Report.Launch {
			return launch.Placement
		}
	}
	return nil
}

func (pull taskArchivePull) matchesReport(reported *workflowstore.TaskAttempt) bool {
	placement := taskArchiveReportPlacement(reported)
	if placement == nil {
		return false
	}
	if pull.repositoryID > 0 && pull.id > 0 {
		return placement.RepositoryID == pull.repositoryID && placement.PullID == pull.id
	}
	return placement.PullRequest == pull.number && strings.EqualFold(placement.Repository, pull.repository)
}

func verifyBoundTaskPullArchive(ctx context.Context, tx pgx.Tx, issue, task string, bound taskArchivePull,
	archive verifiedTaskArchive, reported *workflowstore.TaskAttempt, reason string,
) (string, error) {
	head, err := bound.readHead(ctx, tx)
	if err != nil {
		return "", err
	}
	if !archivePullHeadKnown(head, issue) {
		if !head.Ambiguous && bound.matchesReport(reported) && (head.Head == "" || head.Issue == issue && head.Head == reported.Report.Commit) {
			return "", nil
		}
		if head.Issue == issue && head.Head != "" {
			return "", core.Errorf(apicode.PlanInput, "task %s needs the head %s of its bound pull request %s#%d verified before cancellation",
				task, head.Head, bound.repository, bound.number)
		}
		return "", core.Errorf(apicode.PlanInput, "task %s needs a verified head of its bound pull request %s#%d before cancellation",
			task, bound.repository, bound.number)
	}
	if head.State == "merged" {
		delivered, err := boundPullDelivered(ctx, tx, issue, bound.number, head)
		if err != nil || delivered {
			return "", err
		}
	}
	if reason == "" {
		return "", core.Errorf(apicode.PlanInput, "task %s still holds unmerged work at %s and needs an explicit disposition: transfer it or cancel it with its verified remote archive", task, head.Head)
	}
	if !archive.matchesRepository(bound.repository, head.RepositoryID) || archive.Commit != head.Head && !archive.boundHeads[head.Head] {
		return "", core.Errorf(apicode.PlanInput, "task %s still holds unmerged work at %s and needs its verified remote archive", task, head.Head)
	}
	return head.Head, nil
}

func boundPullDelivered(ctx context.Context, q store.Queryer, issue string, number int, head workflowstore.TaskPullHead) (bool, error) {
	var delivered bool
	err := q.QueryRow(ctx, `
		select exists (
			select from pull_request_heads h
			`+store.PullRequestDefaultBranchJoins+`
			where h.issue_key = $1 and h.repo = $2 and h.number = $3 and h.head_sha = $4
			  and h.pull_repository_id = $5 and h.pull_request_id = $6
			  and coalesce(`+store.RepositoryDefaultBranch+` = h.base_ref, false)
			  and h.state = 'merged' and h.merge_commit_sha <> '' and not `+store.PullRequestMergedThroughByIdentity+`
			) or exists (
			select from pull_request_heads h
			`+store.AttributedPullRequestMergeTargetJoin+`
			where h.issue_key = $1 and h.repo = $2 and h.number = $3 and h.head_sha = $4
			  and h.pull_repository_id = $5 and h.pull_request_id = $6
			  and landed.issue_key <> h.issue_key
			  and (select event.payload @> jsonb_build_object('head', landed.head_sha, 'merge', landed.merge_commit_sha,
			           'base', landed.base_ref, 'protected', true)
			       from events event where event.issue_key = landed.issue_key and event.type = 'pull_request.finalized'
			         and lower(event.payload->>'repository') = lower(landed.repo)
			         and event.payload @> jsonb_build_object('number', landed.number, 'state', 'merged')
			       order by event.seq desc limit 1))`,
		issue, head.Repository, number, head.Head, head.RepositoryID, head.PullRequestID).Scan(&delivered)
	return delivered, err
}
