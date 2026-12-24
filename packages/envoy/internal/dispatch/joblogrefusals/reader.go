package joblogrefusals

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/metrics"
)

// RefusalMsg is the message of the line Reader writes for each class of refusal a job's log holds:
// one line a refused job and class, with the fields repo, job_id, run_id, run_attempt, class,
// credential and lines. A log-based metric counts these lines.
const RefusalMsg = "github_job_log_refusal"

// UnreadMsg is the message of the line Reader writes for an owed log it could not read whole, with
// the fields repo, job_id, run_id, run_attempt, result and error: the refusals of that job are
// unknown, or known only as far as the read went.
const UnreadMsg = "github_job_log_unread"

// Caller is the caller kind every GitHub call of the reader counts under.
const Caller = "ci_job_log"

// LogLimit is the most of one job's log Reader reads. A longer log's first LogLimit bytes are
// scanned, and its read is counted too_large.
const LogLimit = 64 << 20

// Keep is how long a read row stays in ci_job_logs_owed, so a later delivery of the same job's
// completion owes no second read.
const Keep = 7 * 24 * time.Hour

// PassGap is the least time between the starts of two passes: the rows owed while one waits are
// read in one pass.
const PassGap = 10 * time.Second

// LimitRetry is the least wait after a rate limit stopped a read, for a limit that names none.
const LimitRetry = time.Minute

// The results Reader counts each owed log under (envoy_dispatch_job_log_reads_total{result}).
const (
	ResultRefused  = "refused"
	ResultClean    = "clean"
	ResultGone     = "gone"
	ResultTooLarge = "too_large"
	ResultUnread   = "unread"
)

// DB is what Reader asks of Dispatch's database.
type DB interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// GitHub is what Reader asks of GitHub (githubapp.Client).
type GitHub interface {
	RepositoryToken(ctx context.Context, owner, repo string) (string, error)
	JobLog(ctx context.Context, token, owner, repo string, jobID, limit int64, visit func(io.Reader) error) ([]byte, int, http.Header, error)
}

// Reader reads the logs ci_job_logs_owed owes, one row at a time, oldest first. A row is marked read
// in the statement that takes it, before its log is asked for, so a read a stop cuts short is not
// made again: each log is read at most once, by one process. A row a rate limit kept from being
// read is given back unread (Pass).
type Reader struct {
	DB     DB
	GitHub GitHub
	Log    *slog.Logger
	Reads  *metrics.Counter
}

// ReadsCounter is the count of owed logs by their result, on registry, each result's series declared
// at zero, so a reader of the series tells a reader that read no log from one that runs no reader.
func ReadsCounter(registry *metrics.Registry) *metrics.Counter {
	counter := registry.NewCounter("envoy_dispatch_job_log_reads_total",
		"Workflow job logs Dispatch read for GitHub rate refusals, by result: refused, clean, gone, too_large or unread.")
	for _, result := range []string{ResultRefused, ResultClean, ResultGone, ResultTooLarge, ResultUnread} {
		counter.Declare([2]string{"result", result})
	}
	return counter
}

type owed struct {
	jobID, runID, attempt int64
	repo                  string
}

// Pass deletes the rows read and owed more than Keep ago, then reads the unread rows' logs one at a
// time, oldest first. A read that a GitHub rate limit stops, or that a limit Dispatch holds keeps
// from being sent, gives its row back unread and ends the pass; Pass then returns the limit's end,
// when the loop runs again. It returns the zero time once no row is left: only a new owed row, which
// notifies cievents.JobLogOwedChannel, then needs another pass.
func (r *Reader) Pass(ctx context.Context) time.Time {
	if _, err := r.DB.Exec(ctx, `delete from ci_job_logs_owed where read_at is not null and owed_at < now() - make_interval(secs => $1)`,
		Keep.Seconds()); err != nil {
		r.log().Error("dispatch job logs: delete the rows past their keep", "error", err)
	}
	for ctx.Err() == nil {
		job, found, err := r.claim(ctx)
		if err != nil {
			r.log().Error("dispatch job logs: take an owed row", "error", err)
			return time.Time{}
		}
		if !found {
			return time.Time{}
		}
		wait, limited := r.read(ctx, job)
		if !limited {
			continue
		}
		if _, err := r.DB.Exec(context.WithoutCancel(ctx), `update ci_job_logs_owed set read_at = null where job_id = $1`, job.jobID); err != nil {
			r.log().Error("dispatch job logs: give back a row a rate limit kept unread", "job_id", job.jobID, "error", err)
		}
		return time.Now().Add(max(wait, LimitRetry))
	}
	return time.Time{}
}

func (r *Reader) claim(ctx context.Context) (owed, bool, error) {
	var o owed
	err := r.DB.QueryRow(ctx, `update ci_job_logs_owed set read_at = now()
		where job_id = (select job_id from ci_job_logs_owed where read_at is null
			order by owed_at, job_id limit 1 for update skip locked)
		returning job_id, repo, run_id, run_attempt`).Scan(&o.jobID, &o.repo, &o.runID, &o.attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return owed{}, false, nil
	}
	return o, err == nil, err
}

func (r *Reader) read(ctx context.Context, job owed) (time.Duration, bool) {
	findings, result, err := r.scan(ctx, job)
	if limited, ok := githubapp.AsRateLimit(err); ok {
		return limited.Wait, true
	}
	fields := []any{"repo", job.repo, "job_id", job.jobID, "run_id", job.runID, "run_attempt", job.attempt}
	for _, f := range findings {
		r.log().Warn(RefusalMsg, append(fields, "class", f.Class, "credential", f.Credential, "lines", f.Lines)...)
	}
	if err != nil {
		r.log().Warn(UnreadMsg, append(fields, "result", result, "error", err.Error())...)
	}
	if r.Reads != nil {
		r.Reads.Inc([2]string{"result", result})
	}
	return 0, false
}

func (r *Reader) scan(ctx context.Context, job owed) ([]Finding, string, error) {
	owner, repo, ok := strings.Cut(job.repo, "/")
	if !ok {
		return nil, ResultUnread, fmt.Errorf("the repository %q names no owner", job.repo)
	}
	token, err := r.GitHub.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return nil, ResultUnread, fmt.Errorf("mint a token for %s: %w", job.repo, err)
	}
	var findings []Finding
	var scanErr error
	body, status, header, err := r.GitHub.JobLog(ctx, token, owner, repo, job.jobID, LogLimit, func(log io.Reader) error {
		findings, scanErr = Scan(log)
		return scanErr
	})
	var tooLarge *githubapp.ResponseTooLargeError
	switch {
	case errors.As(err, &tooLarge):
		return findings, ResultTooLarge, err
	case err != nil:
		return findings, ResultUnread, err
	case status == http.StatusNotFound || status == http.StatusGone:
		return nil, ResultGone, fmt.Errorf("GitHub answered %s", githubapp.StatusText(status, body))
	case status != http.StatusOK:
		if checked := githubapp.CheckResponse(status, header, body); checked != nil {
			return nil, ResultUnread, checked
		}
		return nil, ResultUnread, fmt.Errorf("GitHub answered %s", githubapp.StatusText(status, body))
	}
	if len(findings) > 0 {
		return findings, ResultRefused, nil
	}
	return nil, ResultClean, nil
}

func (r *Reader) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}
