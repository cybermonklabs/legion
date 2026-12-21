package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/commitid"
)

// ActionsJob is one job of a GitHub Actions run as GitHub records it: the run and the attempt it
// ran in, its name, which is its check run's, and the commit its check run was made for.
type ActionsJob struct {
	RunID      int64
	RunAttempt int64
	Name       string
	HeadSHA    string
}

// CheckRunNotTheJobsError is GitHub's answer for the job ActionsJobOfCheckRun addressed by the id
// of check run CheckRun, whose check_run_url, URL, names another check run or none: the job read is
// not that check run's job.
type CheckRunNotTheJobsError struct {
	CheckRun int64
	URL      string
}

func (e *CheckRunNotTheJobsError) Error() string {
	return fmt.Sprintf("GitHub's job %d names the check run %q in its check_run_url, not check run %d: a job's id is not that check run's id here, so the job read is not the check run's",
		e.CheckRun, e.URL, e.CheckRun)
}

// These errors describe decoded GitHub answers that cannot identify the job or attempt.
// Transport and decoding errors do not carry these markers.
var (
	ErrActionsIdentityMismatch      = errors.New("GitHub returned a different or incomplete Actions identity")
	ErrActionsEventMismatch         = errors.New("GitHub returned a different Actions event")
	ErrActionsWorkflowMismatch      = errors.New("GitHub returned a different Actions workflow")
	ErrActionsHeadRepositoryMissing = errors.New("GitHub returned no Actions head repository identity")
)

// ActionsJobOfCheckRun reads the job of owner/repo whose check run is checkRun
// (`GET /repos/{owner}/{repo}/actions/jobs/{job_id}`, with an installation token that reads
// Actions), and answers the run, the attempt, the name and the commit GitHub records for it.
//
// It addresses the job by its check run's id, relying on an equality of job id and check-run id
// that GitHub does not document. Before it accepts an answer, it checks that the answer's
// check_run_url ends in exactly checkRun's id: an answer that does not is a
// *CheckRunNotTheJobsError and never a job, and the read has no fallback.
//
// A 403 or 404 is ErrRepositoryUnreadable, as every repository read's is (CheckRepositoryResponse).
// An answer that is not the job asked for, or that names no run, no attempt, no name or no whole
// commit, is an error and never a job.
func (c *Client) ActionsJobOfCheckRun(ctx context.Context, token, owner, repo string, checkRun int64) (ActionsJob, error) {
	if c == nil {
		return ActionsJob{}, ErrNoAppKey
	}
	repoFull := owner + "/" + repo
	body, _, err := c.readRepositoryJSON(ctx, token, RepoPath(owner, repo)+"/actions/jobs/"+strconv.FormatInt(checkRun, 10), repoFull)
	if err != nil {
		return ActionsJob{}, err
	}
	var answer struct {
		ID          int64  `json:"id"`
		RunID       int64  `json:"run_id"`
		RunAttempt  int64  `json:"run_attempt"`
		Name        string `json:"name"`
		HeadSHA     string `json:"head_sha"`
		CheckRunURL string `json:"check_run_url"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return ActionsJob{}, fmt.Errorf("decode the job of check run %d of %s: %w", checkRun, repoFull, err)
	}
	if !namesCheckRun(answer.CheckRunURL, checkRun) {
		return ActionsJob{}, &CheckRunNotTheJobsError{CheckRun: checkRun, URL: answer.CheckRunURL}
	}
	if answer.ID != checkRun || answer.RunID <= 0 || answer.RunAttempt <= 0 || answer.Name == "" || !commitid.Valid(answer.HeadSHA) {
		return ActionsJob{}, fmt.Errorf("%w: the job of check run %d of %s was job %d of run %d attempt %d named %q at %q",
			ErrActionsIdentityMismatch, checkRun, repoFull, answer.ID, answer.RunID, answer.RunAttempt, answer.Name, answer.HeadSHA)
	}
	return ActionsJob{RunID: answer.RunID, RunAttempt: answer.RunAttempt, Name: answer.Name, HeadSHA: answer.HeadSHA}, nil
}

// namesCheckRun reports whether url, a job's check_run_url (`…/check-runs/<id>`), ends in exactly
// check run id.
func namesCheckRun(url string, id int64) bool {
	rest, found := strings.CutSuffix(url, "/check-runs/"+strconv.FormatInt(id, 10))
	return found && rest != ""
}

type ActionsPullRequestHead struct {
	Commit       string
	RepositoryID int64
}

// ActionsRunPullRequestHead reads the head of an attempt of the expected workflow, including forks.
func (c *Client) ActionsRunPullRequestHead(ctx context.Context, token, owner, repo, expectedWorkflow string, run, attempt int64) (ActionsPullRequestHead, error) {
	if c == nil {
		return ActionsPullRequestHead{}, ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/actions/runs/" + strconv.FormatInt(run, 10) + "/attempts/" + strconv.FormatInt(attempt, 10)
	body, _, err := c.readRepositoryJSON(ctx, token, path, owner+"/"+repo)
	if err != nil {
		return ActionsPullRequestHead{}, err
	}
	var answer struct {
		ID         int64  `json:"id"`
		RunAttempt int64  `json:"run_attempt"`
		Event      string `json:"event"`
		Path       string `json:"path"`
		HeadSHA    string `json:"head_sha"`
		HeadRepo   struct {
			ID int64 `json:"id"`
		} `json:"head_repository"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return ActionsPullRequestHead{}, fmt.Errorf("decode Actions run %d attempt %d: %w", run, attempt, err)
	}
	workflow, _, _ := strings.Cut(answer.Path, "@")
	switch {
	case answer.ID != run || answer.RunAttempt != attempt:
		return ActionsPullRequestHead{}, fmt.Errorf("%w: asked for run %d attempt %d, received run %d attempt %d",
			ErrActionsIdentityMismatch, run, attempt, answer.ID, answer.RunAttempt)
	case answer.Event != "pull_request":
		return ActionsPullRequestHead{}, fmt.Errorf("%w: run %d attempt %d has event %q, want pull_request",
			ErrActionsEventMismatch, run, attempt, answer.Event)
	case workflow != expectedWorkflow:
		return ActionsPullRequestHead{}, fmt.Errorf("%w: run %d attempt %d has workflow %q, want %q",
			ErrActionsWorkflowMismatch, run, attempt, workflow, expectedWorkflow)
	case !commitid.Valid(answer.HeadSHA):
		return ActionsPullRequestHead{}, fmt.Errorf("%w: run %d attempt %d has invalid head %q; want "+commitid.Words,
			ErrActionsIdentityMismatch, run, attempt, answer.HeadSHA)
	case answer.HeadRepo.ID <= 0:
		return ActionsPullRequestHead{}, fmt.Errorf("%w: run %d attempt %d has repository id %d",
			ErrActionsHeadRepositoryMissing, run, attempt, answer.HeadRepo.ID)
	}
	return ActionsPullRequestHead{Commit: answer.HeadSHA, RepositoryID: answer.HeadRepo.ID}, nil
}
