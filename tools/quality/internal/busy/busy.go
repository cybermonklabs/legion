// Package busy reads how long the job that runs the quality report waited for its runner: the
// report sheds its whole-tree tools when that wait says the shared runner pool is full.
package busy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"
)

// Query names one job attempt's run and the runner the job holds.
type Query struct {
	API, Token, Repo, RunID, Attempt, Runner string
}

// FromEnv reads the Query of the running GitHub Actions job: GITHUB_API_URL (api.github.com when
// unset), GH_TOKEN, GITHUB_REPOSITORY, GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT and RUNNER_NAME. It
// reports false when any of the last five is unset, as it is off CI.
func FromEnv(getenv func(string) string) (Query, bool) {
	q := Query{
		API:     getenv("GITHUB_API_URL"),
		Token:   getenv("GH_TOKEN"),
		Repo:    getenv("GITHUB_REPOSITORY"),
		RunID:   getenv("GITHUB_RUN_ID"),
		Attempt: getenv("GITHUB_RUN_ATTEMPT"),
		Runner:  getenv("RUNNER_NAME"),
	}
	if q.API == "" {
		q.API = "https://api.github.com"
	}
	ok := q.Token != "" && q.Repo != "" && q.RunID != "" && q.Attempt != "" && q.Runner != ""
	return q, ok
}

// maxPages bounds the pages of jobs Read reads: a run of ci.yaml has fewer than 300 jobs.
const maxPages = 10

var nextLink = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// Job is when the running job was queued and when a runner took it.
type Job struct {
	Created, Started time.Time
}

// Wait is how long the job waited for its runner.
func (j Job) Wait() time.Duration { return j.Started.Sub(j.Created) }

// Read returns the times of the job of the run attempt whose runner_name is q.Runner, read from
// GET /repos/{repo}/actions/runs/{id}/attempts/{n}/jobs, page by page.
func Read(ctx context.Context, client *http.Client, q Query) (Job, error) {
	url := fmt.Sprintf("%s/repos/%s/actions/runs/%s/attempts/%s/jobs?per_page=100", q.API, q.Repo, q.RunID, q.Attempt)
	for page := 0; url != "" && page < maxPages; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return Job{}, err
		}
		req.Header.Set("Authorization", "Bearer "+q.Token)
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := client.Do(req)
		if err != nil {
			return Job{}, err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		if closeErr := resp.Body.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return Job{}, err
		}
		if resp.StatusCode != http.StatusOK {
			return Job{}, fmt.Errorf("GET %s: %s", url, resp.Status)
		}
		var answer struct {
			Jobs []struct {
				RunnerName string    `json:"runner_name"`
				CreatedAt  time.Time `json:"created_at"`
				StartedAt  time.Time `json:"started_at"`
			} `json:"jobs"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			return Job{}, fmt.Errorf("GET %s: %v", url, err)
		}
		for _, j := range answer.Jobs {
			if j.RunnerName == q.Runner {
				return Job{Created: j.CreatedAt, Started: j.StartedAt}, nil
			}
		}
		url = ""
		if m := nextLink.FindStringSubmatch(resp.Header.Get("Link")); m != nil {
			url = m[1]
		}
	}
	return Job{}, fmt.Errorf("no job of run %s attempt %s ran on runner %q", q.RunID, q.Attempt, q.Runner)
}
