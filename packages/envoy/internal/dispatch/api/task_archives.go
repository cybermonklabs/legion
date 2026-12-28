package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

func guardRemovedTasks(ctx context.Context, tx pgx.Tx, issue string, previous, selected *workflowstore.Plan,
	reasons map[string]string, verified map[string]workflowstore.TaskArchive,
) error {
	if !previous.TaskForm() {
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
	if len(removed) == 0 {
		return nil
	}
	return guardTaskArchives(ctx, tx, issue, removed, reasons, verified)
}

func guardTaskArchives(ctx context.Context, tx pgx.Tx, issue string, removed, reasons map[string]string, verified map[string]workflowstore.TaskArchive) error {
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, slot := range workflow.Tasks {
		id, dropping := removed[slot.Key]
		if !dropping || slot.Cancelled {
			continue
		}
		var attempt *workflowstore.TaskAttempt
		for i := len(workflow.Attempts) - 1; i >= 0; i-- {
			a := &workflow.Attempts[i]
			if a.TaskKey == slot.Key && workflowstore.PlanTask(a.Definition).ProducesWork() && a.Report != nil && a.Report.Commit != "" {
				attempt = a
				break
			}
		}
		if attempt == nil || attempt.Delivered {
			continue
		}
		if reasons[id] == "" {
			return errorf(apicode.PlanInput, "task %s still holds unmerged work at %s and needs an explicit disposition: transfer it or cancel it with its verified remote archive", id, attempt.Report.Commit)
		}
		var repository string
		for _, launch := range attempt.Launches {
			if uint64(launch.Number) == attempt.Report.Launch && launch.Placement != nil {
				repository = launch.Placement.Repository
				break
			}
		}
		archive, ok := verified[slot.Key]
		if !ok || !strings.EqualFold(archive.Repository, repository) || archive.Commit != attempt.Report.Commit {
			return errorf(apicode.PlanInput, "task %s still holds unmerged work at %s and needs its verified remote archive", id, attempt.Report.Commit)
		}
		if _, err := tx.Exec(ctx, `update workflow_task_slots set archive = $3 where issue_key = $1 and task_key = $2`, issue, slot.Key, archive); err != nil {
			return err
		}
	}
	return nil
}
