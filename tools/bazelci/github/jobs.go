package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// Job is one executed workflow job, including the attempt and checkout identity GitHub reports.
type Job struct {
	ID          int64     `json:"id"`
	RunID       int64     `json:"run_id"`
	RunAttempt  int       `json:"run_attempt"`
	HeadSHA     string    `json:"head_sha"`
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Conclusion  string    `json:"conclusion"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
	// RunnerName is the runner that ran the job, and Labels the labels the job asked for.
	RunnerName string   `json:"runner_name"`
	Labels     []string `json:"labels"`
	Steps      []Step   `json:"steps,omitempty"`
}

// Step is one step of a job, as GitHub's API lists it.
type Step struct {
	Number     int    `json:"number"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// Jobs lists all jobs belonging to exactly one run attempt, not the latest jobs of the run.
func (c *Client) Jobs(ctx context.Context, run int64, attempt int) ([]Job, error) {
	return c.jobs(ctx, fmt.Sprintf("/actions/runs/%d/attempts/%d/jobs?per_page=100", run, attempt))
}

// AllJobs lists the jobs of every attempt of the run (filter=all), each with its RunAttempt.
func (c *Client) AllJobs(ctx context.Context, run int64) ([]Job, error) {
	return c.jobs(ctx, fmt.Sprintf("/actions/runs/%d/jobs?filter=all&per_page=100", run))
}

func (c *Client) jobs(ctx context.Context, path string) ([]Job, error) {
	var all []Job
	for page := 1; ; page++ {
		var list struct {
			TotalCount int   `json:"total_count"`
			Jobs       []Job `json:"jobs"`
		}
		if err := c.getJSON(ctx, fmt.Sprintf("%s&page=%d", path, page), &list); err != nil {
			return nil, err
		}
		all = append(all, list.Jobs...)
		if len(list.Jobs) == 0 || len(all) >= list.TotalCount {
			return all, nil
		}
	}
}

// DownloadJobLog writes the named job's uncompressed log, requiring the declared exact length.
func (c *Client) DownloadJobLog(ctx context.Context, job int64, dst string, size int64) error {
	if size < 1 {
		return fmt.Errorf("job %d: expected log length must be positive", job)
	}
	path := fmt.Sprintf("/actions/jobs/%d/logs", job)
	resp, err := c.get(ctx, path)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return errors.Join(err, resp.Body.Close())
	}
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, size+1))
	if copyErr != nil {
		copyErr = fmt.Errorf("GET /repos/%s%s: %w", c.repo, path, unwrapURL(copyErr))
	} else if n != size {
		copyErr = fmt.Errorf("job %d: expected %d log bytes, read %d", job, size, n)
	}
	return errors.Join(copyErr, f.Close(), resp.Body.Close())
}
