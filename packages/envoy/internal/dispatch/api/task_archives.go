package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *server) verifyTaskArchives(ctx context.Context, submitted []workflowstore.TaskArchive) (map[string]workflowstore.TaskArchive, error) {
	verified := make(map[string]workflowstore.TaskArchive, len(submitted))
	for _, archive := range submitted {
		_, duplicate := verified[archive.Task]
		owner, repo, validRepo := strings.Cut(archive.Repository, "/")
		if duplicate || archive.Task == "" || archive.Tag == "" || strings.HasPrefix(archive.Tag, "refs/") ||
			!validRepo || owner == "" || repo == "" || strings.Contains(repo, "/") || !commitid.Valid(archive.Commit) {
			return nil, errorf(apicode.PlanInput, "task %s needs one archive with an exact repository, tag and revision", archive.Task)
		}
		client := s.deps.GitHub
		token, _, err := client.RepositoryContentsToken(ctx, owner, repo)
		if err != nil {
			return nil, errorf(apicode.PlanInput, "cannot read the remote archive for task %s", archive.Task)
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
			return nil, errorf(apicode.PlanInput, "the remote tag %s for task %s could not be verified", archive.Tag, archive.Task)
		}
		tip := named.Object.SHA
		if named.Object.Type != "commit" {
			tip, err = client.Ref(ctx, token, owner, repo, ref)
			if err != nil {
				return nil, errorf(apicode.PlanInput, "the remote tag %s for task %s has no confirmed commit", archive.Tag, archive.Task)
			}
		}
		if tip != archive.Commit {
			body, status, _, err := client.Read(ctx, token, root+"/compare/"+archive.Commit+"..."+tip+"?per_page=1")
			var comparison struct {
				MergeBase struct {
					SHA string `json:"sha"`
				} `json:"merge_base_commit"`
			}
			if err != nil || status != http.StatusOK || json.Unmarshal(body, &comparison) != nil || comparison.MergeBase.SHA != archive.Commit {
				return nil, errorf(apicode.PlanInput, "the remote tag %s does not reach task %s's retained revision %s", archive.Tag, archive.Task, archive.Commit)
			}
		}
		verified[archive.Task] = archive
	}
	return verified, nil
}

func (s *server) guardRemovedTasks(ctx context.Context, tx pgx.Tx, issue string, previous, selected *workflowstore.Plan,
	reasons map[string]string, verified map[string]workflowstore.TaskArchive,
) error {
	if !previous.TaskForm() {
		if len(verified) != 0 {
			return errorf(apicode.PlanInput, "task archives require an existing plan of tasks")
		}
		return nil
	}
	kept := make(map[string]bool, len(selected.Tasks))
	for _, task := range selected.Tasks {
		kept[task.TaskKey()] = true
	}
	removed := make(map[string]string)
	for _, task := range previous.Tasks {
		if !kept[task.TaskKey()] {
			removed[task.TaskKey()] = task.ID
		}
	}
	for key := range verified {
		if _, dropping := removed[key]; !dropping {
			return errorf(apicode.PlanInput, "archive for %s does not name a task this plan removes", key)
		}
	}
	if len(removed) == 0 {
		return nil
	}
	return s.guardTaskArchives(ctx, tx, issue, removed, reasons, verified)
}

func (s *server) guardTaskArchives(ctx context.Context, tx pgx.Tx, issue string, removed, reasons map[string]string, verified map[string]workflowstore.TaskArchive) error {
	workflow, err := workflowstore.ReadTaskWorkflowAs(ctx, tx, store.OwnerReadsTaskWorkflow, issue)
	if err != nil {
		return err
	}
	for _, slot := range workflow.Tasks {
		id, dropping := removed[slot.Key]
		if !dropping || slot.Cancelled {
			continue
		}
		var reported *workflowstore.TaskAttempt
		for i := len(workflow.Attempts) - 1; i >= 0; i-- {
			a := &workflow.Attempts[i]
			if a.TaskKey == slot.Key && workflowstore.PlanTask(a.Definition).ProducesWork() && a.Report != nil && a.Report.Commit != "" {
				reported = a
				break
			}
		}
		archive, ok := verified[slot.Key]
		if reported != nil && !reported.Delivered {
			if reasons[id] == "" {
				return s.unmergedTaskWorkRefusal(ctx, tx, issue, id, reported, " and needs an explicit disposition: transfer it or cancel it with its verified remote archive")
			}
			var repository string
			for _, launch := range reported.Launches {
				if uint64(launch.Number) == reported.Report.Launch && launch.Placement != nil {
					repository = launch.Placement.Repository
					break
				}
			}
			if !ok || !strings.EqualFold(archive.Repository, repository) || archive.Commit != reported.Report.Commit {
				return s.unmergedTaskWorkRefusal(ctx, tx, issue, id, reported, " and needs its verified remote archive")
			}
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
				return errorf(apicode.PlanInput, "task %s needs a cancellation disposition to record its verified remote archive", id)
			}
			if !strings.EqualFold(archive.Repository, launch.Placement.Repository) {
				return errorf(apicode.PlanInput, "task %s's archive does not match the confirmed launch repository", id)
			}
		case reported == nil:
			return errorf(apicode.PlanInput, "task %s has no confirmed producing launch for its archive", id)
		case reported.Delivered:
			continue
		}
		if _, err := tx.Exec(ctx, `update workflow_task_slots set archive = $3 where issue_key = $1 and task_key = $2`, issue, slot.Key, archive); err != nil {
			return err
		}
	}
	return nil
}

func (s *server) unmergedTaskWorkRefusal(ctx context.Context, tx pgx.Tx, issue, task string, attempt *workflowstore.TaskAttempt, suffix string) error {
	answer, err := s.cutTaskWriteAnswer(ctx, tx, issueWriter{}, issue, attempt.ID, *attempt.Report)
	if err != nil {
		return err
	}
	revision := ""
	if commit := answer.(report.Receipt).Commit; commit != "" {
		revision = " at " + commit
	}
	return errorf(apicode.PlanInput, "task %s still holds unmerged work%s%s", task, revision, suffix)
}
