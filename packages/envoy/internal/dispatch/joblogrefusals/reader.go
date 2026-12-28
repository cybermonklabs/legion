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

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/metrics"
)

// RefusalMsg is the message of the line Reader writes for each refusal a job's log holds, one line
// a refusal, with the fields repo, job_id, run_id, run_attempt, class and credential. A log-based
// metric counts these lines.
const RefusalMsg = "github_job_log_refusal"

// UnreadMsg is the message of the line Reader writes for an owed log it could not read whole, or
// whose job lost marks of its refusals (ResultMarksLost), with the fields repo, job_id, run_id,
// run_attempt, result and error: the refusals of that job are unknown, or known only as far as the
// read went. A census of refusals reads such a job as unknown, never as clean.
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

// QuotaFloor is the share of an installation's REST budget used at which the reader reads no log
// of that installation's repositories until the budget's window resets. Each budget's busiest hour
// is held under 70% of it, Dispatch's own calls spend most of that, and the reads of a backlog,
// after a hold or a deploy, would otherwise spend the rest as fast as GitHub answers.
const QuotaFloor = 0.6

// The results Reader counts each owed log under (envoy_dispatch_job_log_reads_total{result}).
const (
	ResultRefused  = "refused"
	ResultClean    = "clean"
	ResultGone     = "gone"
	ResultTooLarge = "too_large"
	ResultUnread   = "unread"
	// ResultMarksLost is a log read whole whose job lost marks its scripts wrote (ErrMarksLost):
	// the refusals its log names are written, and the job's are known only as far as those.
	ResultMarksLost = "marks_lost"
)

// DB is what Reader asks of Dispatch's database.
type DB interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// GitHub is what Reader asks of GitHub (githubapp.Client).
type GitHub interface {
	RepositoryToken(ctx context.Context, owner, repo string) (string, error)
	TokenScope(token string) string
	JobLog(ctx context.Context, token, owner, repo string, jobID, limit int64, visit func(io.Reader) error) ([]byte, int, http.Header, error)
}

// Quota answers the windows of each installation's budgets this process last saw
// (githubrate.QuotaObserver).
type Quota interface {
	Snapshot() githubrate.QuotaSnapshot
}

// Reader reads the logs ci_job_logs_owed owes, one row at a time, oldest first. A row is marked read
// in the statement that takes it, before its log is asked for, so a read a stop cuts short is not
// made again: each log is read at most once, by one process. A row a rate limit, or its
// installation's budget at QuotaFloor (read from Quota where it is set), kept from being read is
// given back unread (Pass).
type Reader struct {
	DB     DB
	GitHub GitHub
	Log    *slog.Logger
	Reads  *metrics.Counter
	Quota  Quota
	// Now is the reader's clock (red skeleton: unused).
	Now func() time.Time
}

// Red skeleton: the names the round 9 tests use, with no behavior yet.
const (
	HourlyCap       = 1000
	Lease           = 10 * time.Minute
	ResultNoReceipt = "no_receipt"
	QueueMsg        = "github_job_log_queue"
)

// ReadsCounter is the count of owed logs by their result, on registry, each result's series declared
// at zero, so a reader of the series tells a reader that read no log from one that runs no reader.
func ReadsCounter(registry *metrics.Registry) *metrics.Counter {
	counter := registry.NewCounter("envoy_dispatch_job_log_reads_total",
		"Workflow job logs Dispatch read for GitHub rate refusals, by result: refused, clean, gone, too_large, unread or marks_lost.")
	for _, result := range []string{ResultRefused, ResultClean, ResultGone, ResultTooLarge, ResultUnread, ResultMarksLost} {
		counter.Declare([2]string{"result", result})
	}
	return counter
}

type owed struct {
	jobID, runID, attempt int64
	repo                  string
}

// Pass deletes the rows read and owed more than Keep ago, then reads the unread rows' logs one at a
// time, oldest first. A read that a GitHub rate limit stops, that a limit Dispatch holds keeps from
// being sent, or whose installation's REST budget is at QuotaFloor, gives its row back unread, and
// the pass reads no other row of that repository's owner; it returns the earliest time one of
// those owners' rows can be read again (the limit's end, or the budget's reset), when the loop runs
// again. It returns the zero time where no owner waits once no row is left: only a new owed row,
// which notifies cievents.JobLogOwedChannel, then needs another pass.
func (r *Reader) Pass(ctx context.Context) time.Time {
	if _, err := r.DB.Exec(ctx, `delete from ci_job_logs_owed where read_at is not null and owed_at < now() - make_interval(secs => $1)`,
		Keep.Seconds()); err != nil {
		r.log().Error("dispatch job logs: delete the rows past their keep", "error", err)
	}
	held := map[string]time.Time{}
	for ctx.Err() == nil {
		owners := make([]string, 0, len(held))
		for owner := range held {
			owners = append(owners, owner)
		}
		job, found, err := r.claim(ctx, owners)
		if err != nil {
			r.log().Error("dispatch job logs: take an owed row", "error", err)
			break
		}
		if !found {
			break
		}
		until, wait := r.read(ctx, job)
		if !wait {
			continue
		}
		if _, err := r.DB.Exec(context.WithoutCancel(ctx), `update ci_job_logs_owed set read_at = null where job_id = $1`, job.jobID); err != nil {
			r.log().Error("dispatch job logs: give back a row kept unread", "job_id", job.jobID, "error", err)
		}
		owner, _, _ := strings.Cut(job.repo, "/")
		held[owner] = until
	}
	var next time.Time
	for _, until := range held {
		if next.IsZero() || until.Before(next) {
			next = until
		}
	}
	return next
}

func (r *Reader) claim(ctx context.Context, held []string) (owed, bool, error) {
	var o owed
	err := r.DB.QueryRow(ctx, `update ci_job_logs_owed set read_at = now()
		where job_id = (select job_id from ci_job_logs_owed where read_at is null and split_part(repo, '/', 1) <> all($1::text[])
			order by owed_at, job_id limit 1 for update skip locked)
		returning job_id, repo, run_id, run_attempt`, held).Scan(&o.jobID, &o.repo, &o.runID, &o.attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return owed{}, false, nil
	}
	return o, err == nil, err
}

// read reads job's log once and writes what it found. Where a rate limit, or the installation's
// budget at QuotaFloor, kept the log from being read, it answers the time until which its owner's
// rows wait, and writes nothing.
func (r *Reader) read(ctx context.Context, job owed) (time.Time, bool) {
	owner, repo, ok := strings.Cut(job.repo, "/")
	if !ok {
		r.write(job, nil, ResultUnread, fmt.Errorf("the repository %q names no owner", job.repo))
		return time.Time{}, false
	}
	token, err := r.GitHub.RepositoryToken(ctx, owner, repo)
	if until, limited := limitEnd(err); limited {
		return until, true
	}
	if err != nil {
		r.write(job, nil, ResultUnread, fmt.Errorf("mint a token for %s: %w", job.repo, err))
		return time.Time{}, false
	}
	if reset, full := r.atFloor(token); full {
		return reset, true
	}
	findings, result, err := r.scan(ctx, token, owner, repo, job.jobID)
	if until, limited := limitEnd(err); limited {
		return until, true
	}
	r.write(job, findings, result, err)
	return time.Time{}, false
}

func limitEnd(err error) (time.Time, bool) {
	if limited, ok := githubapp.AsRateLimit(err); ok {
		return time.Now().Add(max(limited.Wait, LimitRetry)), true
	}
	return time.Time{}, false
}

// atFloor answers the reset of the REST budget of token's installation where the window of it that
// resets last, of those the process saw, has QuotaFloor of it used.
func (r *Reader) atFloor(token string) (time.Time, bool) {
	if r.Quota == nil {
		return time.Time{}, false
	}
	installation, ok := githubapp.InstallationOfScope(r.GitHub.TokenScope(token))
	if !ok {
		return time.Time{}, false
	}
	var current githubrate.QuotaWindow
	for _, window := range r.Quota.Snapshot().Windows {
		if window.Installation == installation && window.Resource == githubrate.Core && window.Reset.After(current.Reset) {
			current = window
		}
	}
	if current.Utilization < QuotaFloor || !current.Reset.After(time.Now()) {
		return time.Time{}, false
	}
	return current.Reset, true
}

func (r *Reader) write(job owed, findings []Finding, result string, err error) {
	fields := []any{"repo", job.repo, "job_id", job.jobID, "run_id", job.runID, "run_attempt", job.attempt}
	for _, f := range findings {
		for range f.Lines {
			r.log().Warn(RefusalMsg, append(fields, "class", f.Class, "credential", f.Credential)...)
		}
	}
	if err != nil {
		r.log().Warn(UnreadMsg, append(fields, "result", result, "error", err.Error())...)
	}
	if r.Reads != nil {
		r.Reads.Inc([2]string{"result", result})
	}
}

func (r *Reader) scan(ctx context.Context, token, owner, repo string, jobID int64) ([]Finding, string, error) {
	var findings []Finding
	var lost error
	body, status, header, err := r.GitHub.JobLog(ctx, token, owner, repo, jobID, LogLimit, func(log io.Reader) error {
		var scanErr error
		findings, scanErr = scanFindings(log)
		if errors.Is(scanErr, ErrMarksLost) {
			lost, scanErr = scanErr, nil
		}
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
	if lost != nil {
		return findings, ResultMarksLost, lost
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
