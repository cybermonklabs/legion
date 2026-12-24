package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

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
	RunnerName  string    `json:"runner_name"`
	Labels      []string  `json:"labels"`
	Steps       []Step    `json:"steps,omitempty"`
}

type Step struct {
	Number     int    `json:"number"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

func (c *Client) Jobs(ctx context.Context, run int64, attempt int) ([]Job, error) {
	return c.jobs(ctx, fmt.Sprintf("/actions/runs/%d/attempts/%d/jobs?per_page=100", run, attempt))
}

func (c *Client) AllJobs(ctx context.Context, run int64) ([]Job, error) {
	return c.jobs(ctx, fmt.Sprintf("/actions/runs/%d/jobs?filter=all&per_page=100", run))
}

func (c *Client) jobs(ctx context.Context, path string) ([]Job, error) {
	return counted(ctx, c, path, func(list *struct {
		TotalCount int   `json:"total_count"`
		Jobs       []Job `json:"jobs"`
	}) (int, []Job) {
		return list.TotalCount, list.Jobs
	}, func(j Job) int64 { return j.ID })
}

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
