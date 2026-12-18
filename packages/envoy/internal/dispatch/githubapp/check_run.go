package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/google/go-github/v93/github"
)

// CheckRun is one check run as GitHub names it: its id, name, commit and creating App's id.
// GitHub names the check run of a job after the job's name, the check run of each leg of a matrix
// job after the job's name with the leg's matrix values in parentheses, and the check run of a
// job of a called (reusable) workflow after the calling job's name, " / " and the name the called
// job's own check run would have. A name that ends in parentheses can be a job or a leg, and a
// name that holds " / " a called job, or a job or a leg whose own name or matrix values hold it,
// so the name alone does not say which job ran, whether it is a leg or whether it was called.
type CheckRun struct {
	ID                 int64
	AppID              int64
	Name               string
	HeadSHA            string
	ExternalID         string
	Status, Conclusion string
}

// CheckRun reads one check run of owner/repo by its id (`GET /repos/{owner}/{repo}/check-runs/{id}`,
// with an installation token that reads checks). A 403 or 404 is ErrRepositoryUnreadable, as every
// repository read's is (CheckRepositoryResponse). An answer that is not the run asked for, or that
// names no name or no whole commit, is an error and never a run, since a caller holds a result to
// exactly these facts.
func (c *Client) CheckRun(ctx context.Context, token, owner, repo string, id int64) (CheckRun, error) {
	if c == nil {
		return CheckRun{}, ErrNoAppKey
	}
	repoFull := owner + "/" + repo
	body, _, err := c.readRepositoryJSON(ctx, token, RepoPath(owner, repo)+"/check-runs/"+strconv.FormatInt(id, 10), repoFull)
	if err != nil {
		return CheckRun{}, err
	}
	var answer struct {
		ID      int64  `json:"id"`
		Name    string `json:"name"`
		HeadSHA string `json:"head_sha"`
		App     *struct {
			ID int64 `json:"id"`
		} `json:"app"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return CheckRun{}, fmt.Errorf("decode check run %d of %s: %w", id, repoFull, err)
	}
	if answer.ID != id || answer.Name == "" || !commitSHA.MatchString(answer.HeadSHA) {
		return CheckRun{}, fmt.Errorf("check run %d of %s: GitHub answered the run %d named %q at %q, not the run asked for with a name and a whole commit",
			id, repoFull, answer.ID, answer.Name, answer.HeadSHA)
	}
	var appID int64
	if answer.App != nil {
		appID = answer.App.ID
	}
	return CheckRun{ID: answer.ID, Name: answer.Name, HeadSHA: answer.HeadSHA, AppID: appID}, nil
}

// CheckRunAnnotationMessages reads every annotation page for a job's check run, following each
// next page GitHub's Link names, under the caller's installation read token. An empty page ends
// the listing.
func (c *Client) CheckRunAnnotationMessages(ctx context.Context, token, owner, repo string, id int64) ([]string, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	if id <= 0 {
		return nil, errors.New("check run has no positive id")
	}
	repoFull := owner + "/" + repo
	path := RepoPath(owner, repo) + "/check-runs/" + strconv.FormatInt(id, 10) + "/annotations"
	var messages []string
	var items int
	err := c.walkPages(path, pageWalk{perPage: 100, items: &items}, func(target string, _ int) (*github.Response, bool, error) {
		body, status, _, response, err := c.readListPage(ctx, token, target, restOptions{scope: c.TokenScope(token), limit: PollResponseLimit}, nil)
		if err == nil {
			err = checkRepositoryStatus(status, body, repoFull, target)
		}
		if err != nil {
			return nil, false, err
		}
		var page []struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, false, fmt.Errorf("decode check-run annotations: %w", ShownErr(err))
		}
		items = len(page)
		for _, annotation := range page {
			messages = append(messages, annotation.Message)
		}
		return response, len(page) == 0, nil
	})
	if err != nil {
		return nil, err
	}
	return messages, nil
}

// CheckRunPost is a check run's commit, external identity, output and status. An empty status
// means completed; in_progress omits the conclusion and completion time.
type CheckRunPost struct {
	Name, HeadSHA, Conclusion, Title, Summary, ExternalID string
	Status                                                string
}

// checkRunOutput is a check run's output as GitHub takes it.
type checkRunOutput struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
}

// CreateCheckRun posts run to owner/repo (`POST /repos/{owner}/{repo}/check-runs`) and answers
// its id. Empty status preserves the completed-check default. Anything but GitHub's 201 with
// an id is an error; rate-limit refusals remain *RateLimitError.
func (c *Client) CreateCheckRun(ctx context.Context, token, owner, repo string, run CheckRunPost) (int64, error) {
	if c == nil {
		return 0, ErrNoAppKey
	}
	status := run.Status
	if status == "" {
		status = "completed"
	}
	if status != "completed" && status != "in_progress" {
		return 0, fmt.Errorf("unsupported check-run status %q", status)
	}
	payload := map[string]any{
		"name": run.Name, "head_sha": run.HeadSHA, "status": status, "external_id": run.ExternalID,
		"output": checkRunOutput{Title: run.Title, Summary: run.Summary},
	}
	if status == "completed" {
		payload["conclusion"] = run.Conclusion
		payload["completed_at"] = c.now().UTC().Format(time.RFC3339)
	}
	body, err := c.writeRepositoryJSON(ctx, token, http.MethodPost, RepoPath(owner, repo)+"/check-runs", http.StatusCreated, payload)
	if err != nil {
		return 0, err
	}
	var answer struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || answer.ID == 0 {
		return 0, fmt.Errorf("check run %q of %s/%s at %s: GitHub answered 201 with no run id (%v)", run.Name, owner, repo, run.HeadSHA, err)
	}
	return answer.ID, nil
}

// UpdateCheckRunOutput replaces the output of check run id of owner/repo with title and summary,
// and nothing else of it (`PATCH /repos/{owner}/{repo}/check-runs/{id}`). Anything but GitHub's
// 200 is an error, as CreateCheckRun's are.
func (c *Client) UpdateCheckRunOutput(ctx context.Context, token, owner, repo string, id int64, title, summary string) error {
	if c == nil {
		return ErrNoAppKey
	}
	_, err := c.writeRepositoryJSON(ctx, token, http.MethodPatch, RepoPath(owner, repo)+"/check-runs/"+strconv.FormatInt(id, 10), http.StatusOK,
		map[string]any{"output": checkRunOutput{Title: title, Summary: summary}})
	return err
}

// CompleteCheckRun completes a previously posted check run.
func (c *Client) CompleteCheckRun(ctx context.Context, token, owner, repo string, id int64, conclusion, title, summary string) error {
	if c == nil {
		return ErrNoAppKey
	}
	_, err := c.writeRepositoryJSON(ctx, token, http.MethodPatch, RepoPath(owner, repo)+"/check-runs/"+strconv.FormatInt(id, 10), http.StatusOK,
		map[string]any{"status": "completed", "conclusion": conclusion, "completed_at": c.now().UTC().Format(time.RFC3339),
			"output": checkRunOutput{Title: title, Summary: summary}})
	return err
}

// CheckRunsAt lists check runs with name at the exact commit sha, every page GitHub's Link names,
// and requires a whole listing: one that ends short of the total GitHub counts is an error.
func (c *Client) CheckRunsAt(ctx context.Context, token, owner, repo, sha, name string) ([]CheckRun, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	repoFull := owner + "/" + repo
	path := RepoPath(owner, repo) + "/commits/" + url.PathEscape(sha) + "/check-runs?check_name=" + url.QueryEscape(name) + "&filter=all"
	var runs []CheckRun
	total := 0
	err := c.walkPages(path, pageWalk{perPage: objectsPerPage}, func(target string, _ int) (*github.Response, bool, error) {
		body, status, _, response, err := c.readListPage(ctx, token, target, restOptions{scope: c.TokenScope(token), limit: PollResponseLimit}, nil)
		if err == nil {
			err = checkRepositoryStatus(status, body, repoFull, target)
		}
		if err != nil {
			return nil, false, err
		}
		var answer struct {
			Total int `json:"total_count"`
			Runs  []struct {
				ID         int64  `json:"id"`
				Name       string `json:"name"`
				HeadSHA    string `json:"head_sha"`
				ExternalID string `json:"external_id"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
				App        struct {
					ID int64 `json:"id"`
				} `json:"app"`
			} `json:"check_runs"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			return nil, false, err
		}
		for _, run := range answer.Runs {
			if run.ID <= 0 || run.HeadSHA != sha || run.Name != name {
				return nil, false, fmt.Errorf("check runs at %s: GitHub answered another check or commit", sha)
			}
			runs = append(runs, CheckRun{ID: run.ID, AppID: run.App.ID, Name: run.Name, HeadSHA: run.HeadSHA, ExternalID: run.ExternalID, Status: run.Status, Conclusion: run.Conclusion})
		}
		total = answer.Total
		return response, len(runs) >= total || len(answer.Runs) == 0, nil
	})
	if err != nil {
		return nil, err
	}
	if len(runs) < total {
		return nil, fmt.Errorf("incomplete check-run listing at %s", sha)
	}
	return runs, nil
}

// DispatchWorkflow starts the required CI workflow with its durable merge-bot intent.
func (c *Client) DispatchWorkflow(ctx context.Context, token, owner, repo, ref, migrationBase, intent string) error {
	if c == nil {
		return ErrNoAppKey
	}
	_, err := c.writeRepositoryJSON(ctx, token, http.MethodPost, RepoPath(owner, repo)+"/actions/workflows/ci.yaml/dispatches", http.StatusNoContent,
		map[string]any{"ref": ref, "inputs": map[string]string{"migration-base": migrationBase, "merge-bot-intent": intent}})
	return err
}
func (c *Client) DispatchStagingWorkflow(ctx context.Context, token, owner, repo, ref, migrationBase, intent string) (int64, error) {
	if c == nil {
		return 0, ErrNoAppKey
	}
	body, err := c.writeRepositoryJSON(ctx, token, http.MethodPost, RepoPath(owner, repo)+"/actions/workflows/ci.yaml/dispatches", http.StatusOK,
		map[string]any{"ref": ref, "inputs": map[string]string{"migration-base": migrationBase, "merge-bot-staging": "true", "merge-bot-intent": intent}, "return_run_details": true})
	if err != nil {
		return 0, err
	}
	var result struct {
		RunID int64 `json:"workflow_run_id"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return 0, fmt.Errorf("decode staging workflow dispatch: %w", err)
	}
	if result.RunID <= 0 {
		return 0, errors.New("staging workflow dispatch returned no run ID")
	}
	return result.RunID, nil
}

// CancelWorkflowRun stops an extra run of a durable CI intent. An already-ended run is harmless.
func (c *Client) CancelWorkflowRun(ctx context.Context, token, owner, repo string, run int64) error {
	if c == nil {
		return ErrNoAppKey
	}
	_, err := c.writeRepositoryJSON(ctx, token, http.MethodPost, RepoPath(owner, repo)+"/actions/runs/"+strconv.FormatInt(run, 10)+"/cancel", http.StatusAccepted, nil)
	var status *StatusError
	if errors.As(err, &status) && status.Status == http.StatusConflict {
		return nil
	}
	return err
}
