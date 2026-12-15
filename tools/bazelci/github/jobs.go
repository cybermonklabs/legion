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
}

// Jobs lists all jobs belonging to exactly one run attempt, not the latest jobs of the run. It
// reads pages of 100; where a page of 100 is answered 5xx on every try, as GitHub answers for a
// run of about 130 jobs whose page runs past its own time limit, it reads the list again in pages
// of 30, which GitHub answers.
func (c *Client) Jobs(ctx context.Context, run int64, attempt int) ([]Job, error) {
	all, err := c.jobs(ctx, run, attempt, 100)
	if errors.Is(err, ErrTransient) {
		return c.jobs(ctx, run, attempt, 30)
	}
	return all, err
}

func (c *Client) jobs(ctx context.Context, run int64, attempt, size int) ([]Job, error) {
	var all []Job
	for page := 1; ; page++ {
		var list struct {
			TotalCount int   `json:"total_count"`
			Jobs       []Job `json:"jobs"`
		}
		if err := c.getJSON(ctx, fmt.Sprintf("/actions/runs/%d/attempts/%d/jobs?per_page=%d&page=%d", run, attempt, size, page), &list); err != nil {
			return nil, err
		}
		all = append(all, list.Jobs...)
		if len(list.Jobs) == 0 || len(all) >= list.TotalCount {
			return all, nil
		}
	}
}

// DownloadJobLog writes the named job's uncompressed log, requiring the declared exact length. It
// refuses a dst that exists; a log that ends short is read again, over the same file.
func (c *Client) DownloadJobLog(ctx context.Context, job int64, dst string, size int64) error {
	if size < 1 {
		return fmt.Errorf("job %d: expected log length must be positive", job)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	err = c.read(ctx, fmt.Sprintf("/actions/jobs/%d/logs", job), func(body io.Reader) error {
		if err := f.Truncate(0); err != nil {
			return err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		n, err := io.Copy(f, io.LimitReader(body, size+1))
		switch {
		case err != nil:
			return err
		case n > size:
			return fmt.Errorf("job %d: expected %d log bytes, read %d", job, size, n)
		case n < size:
			return fmt.Errorf("%w: job %d: expected %d log bytes, read %d", errBody, job, size, n)
		}
		return nil
	})
	return errors.Join(err, f.Close())
}
