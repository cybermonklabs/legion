package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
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
	if answer.ID != checkRun || answer.RunID <= 0 || answer.RunAttempt <= 0 || answer.Name == "" || !commitSHA.MatchString(answer.HeadSHA) {
		return ActionsJob{}, fmt.Errorf("the job of check run %d of %s: GitHub answered the job %d of run %d attempt %d named %q at %q, not the job asked for with its run, attempt, name and whole commit",
			checkRun, repoFull, answer.ID, answer.RunID, answer.RunAttempt, answer.Name, answer.HeadSHA)
	}
	return ActionsJob{RunID: answer.RunID, RunAttempt: answer.RunAttempt, Name: answer.Name, HeadSHA: answer.HeadSHA}, nil
}

// namesCheckRun reports whether url, a job's check_run_url (`…/check-runs/<id>`), ends in exactly
// check run id.
func namesCheckRun(url string, id int64) bool {
	rest, found := strings.CutSuffix(url, "/check-runs/"+strconv.FormatInt(id, 10))
	return found && rest != ""
}
