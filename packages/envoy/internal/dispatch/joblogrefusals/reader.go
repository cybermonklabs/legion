package joblogrefusals

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/metrics"
)

// RefusalMsg is the message of the line Reader writes for each refused answer a job's log holds,
// one line a record (Record), with the fields repo, job_id, run_id, run_attempt, record (the
// record's place among the job's records, from 1), class, credential, identity, and, where known,
// request (GitHub's request ID), refused_at (the log time of the record's first print) and
// job_started_at and job_completed_at. A census counts one refusal for each (job_id, record): a
// job whose read is made again after a stop writes the same records again.
const RefusalMsg = "github_job_log_refusal"

// UnreadMsg is the message of the line Reader writes for an owed job whose refusals it does not
// know whole: a log it could not read whole, a job that lost marks of its refusals or whose
// refusal receipt does not show its log whole (ResultMarksLost), or a job owed no download with no
// usable receipt (ResultNoReceipt), with the fields repo, job_id, run_id, run_attempt, result, error
// and, where known, job_started_at and job_completed_at. A census reads the hours of such a job as
// unknown, never as clean.
const UnreadMsg = "github_job_log_unread"

// LogAloneMsg is the message of the line Reader writes for each job it read whole that has no
// refusal receipt step (result refused or log_alone), with the fields repo, job_id, run_id,
// run_attempt, result, records (how many github_job_log_refusal lines the job wrote) and, where
// known, job_started_at and job_completed_at. No receipt confirms what the job's log shows, so a
// census counts these jobs apart and never reads the count of the hours they ran in as complete.
const LogAloneMsg = "github_job_log_alone"

// QueueMsg is the message of the line Reader writes at the end of each pass for each repository
// owner (one App installation) that has owed rows with no result, or whose rows the pass took, with
// the fields owner, depth (its rows with no result) and oldest_unread_hour (the clock hour the
// oldest of those jobs started, null at depth 0). A census reads that owner's hours from
// oldest_unread_hour on as unknown until the rows are read.
const QueueMsg = "github_job_log_queue"

// Caller is the caller kind every GitHub call of the reader counts under.
const Caller = "ci_job_log"

// LogLimit is the most of one job's log Reader reads. A longer log's first LogLimit bytes are
// scanned, and its read is counted too_large.
const LogLimit = 64 << 20

// Keep is how long a finished row stays in ci_job_logs_owed, so a later delivery of the same job's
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

// HourlyCap is the most log downloads of one repository owner's repositories (one App
// installation) the readers of all processes make in one clock hour (ci_job_log_downloads). A row
// past it waits in the queue, oldest first, for the next hour.
const HourlyCap = 1000

// Lease is how long a claimed row with no result belongs to the read that claimed it. A row claimed
// Lease ago or longer with no result (its process stopped, or its finish failed, between the claim
// and the finish) is claimed again at its claim's expiry, the time Pass returns for it, with no
// notice: one more download for each such stop.
const Lease = 10 * time.Minute

// The results Reader counts each owed log under (envoy_dispatch_job_log_reads_total{result}).
const (
	ResultRefused  = "refused"
	ResultClean    = "clean"
	ResultGone     = "gone"
	ResultTooLarge = "too_large"
	ResultUnread   = "unread"
	// ResultMarksLost is a log read whole whose refusals are known only as far as the records it
	// names: the job lost marks its scripts wrote (ErrMarksLost), or its refusal receipt says lost
	// or unknown, is missing, or counts more refusals than the log holds records (receiptGap).
	ResultMarksLost = "marks_lost"
	// ResultNoReceipt is a job owed no download (cievents.RefusalReceiptStep): one cancelled after
	// a step ran with no receipt, or one that did not fail whose receipt is missing. Its log is not
	// downloaded, and its refusals are unknown.
	ResultNoReceipt = "no_receipt"
	// ResultLogAlone is a log read whole, holding no record, of a job with no refusal receipt step
	// (no script of it marks): its zero is its log's alone, which no receipt confirms, so a census
	// counts it apart from ResultClean and never reads it as a complete zero.
	ResultLogAlone = "log_alone"
)

// ReceiptMissing is the receipt of a job whose receipt step gave none (its name GitHub did not
// expand, or the step did not run), as cievents stores it: the receipt was expected and is absent.
const ReceiptMissing = "missing"

// DB is what Reader asks of Dispatch's database.
type DB interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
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

// Reader reads the logs ci_job_logs_owed owes, one row at a time, oldest first. It claims a row
// (claimed_at) before its log is asked for, writes the row's lines, and then finishes it (result,
// done_at); the first finish wins, so a job's log is read whole at most once, and a row claimed
// Lease ago or longer with no result is claimed again. Before each download it takes one of its
// owner's HourlyCap downloads of the clock hour. A row a rate limit, its installation's budget at
// QuotaFloor (read from Quota where it is set), or the cap kept from being read is given back
// (Pass). A row owed no download is finished ResultNoReceipt with no GitHub call. A log reads
// clean only where the job's receipt is "0 whole" and the log holds no record (receiptGap); a log
// with no record of a job with no receipt step reads ResultLogAlone.
type Reader struct {
	DB     DB
	GitHub GitHub
	Log    *slog.Logger
	Reads  *metrics.Counter
	Quota  Quota
	// Now is the reader's clock, time.Now where nil.
	Now func() time.Time
}

// ReadsCounter is the count of owed logs by their result, on registry, each result's series declared
// at zero, so a reader of the series tells a reader that read no log from one that runs no reader.
func ReadsCounter(registry *metrics.Registry) *metrics.Counter {
	counter := registry.NewCounter("envoy_dispatch_job_log_reads_total",
		"Workflow job logs Dispatch read for GitHub rate refusals, by result: refused, clean, gone, too_large, unread, marks_lost, no_receipt or log_alone.")
	for _, result := range []string{ResultRefused, ResultClean, ResultGone, ResultTooLarge, ResultUnread, ResultMarksLost, ResultNoReceipt, ResultLogAlone} {
		counter.Declare([2]string{"result", result})
	}
	return counter
}

type owed struct {
	jobID, runID, attempt int64
	repo                  string
	download              bool
	// receipt is the job's refusal receipt as cievents stored it, nil for a job with no receipt
	// step.
	receipt            *string
	started, completed *time.Time
}

func (o owed) owner() string {
	owner, _, _ := strings.Cut(o.repo, "/")
	return owner
}

// errNoReceipt is the error of a job owed no download.
var errNoReceipt = errors.New("the job did not fail and carries no usable refusal receipt; its log is not downloaded")

// Pass deletes the finished rows owed more than Keep ago and the download counts of the hours before
// then, then reads the owed rows one at a time, oldest first. A read that a GitHub rate limit stops,
// that a limit Dispatch holds keeps from being sent, or whose installation's REST budget is at
// QuotaFloor, gives its row back, and the pass reads no other row of that repository's owner; a row
// past its owner's HourlyCap of the hour is given back the same way. Pass writes the queue line of
// each owner (QueueMsg) and returns the earliest time a row left with no result can be read again,
// when the loop runs again: the limit's end, the budget's reset, the next hour for an owner at the
// cap, or the expiry of a live claim (claimed_at plus Lease) whose read stopped before its finish,
// in this process or another. It returns the zero time where no owner waits and no claim is live
// once no row is left: only a new owed row, which notifies cievents.JobLogOwedChannel, then needs
// another pass.
func (r *Reader) Pass(ctx context.Context) time.Time {
	kept := r.now().Add(-Keep)
	if _, err := r.DB.Exec(ctx, `delete from ci_job_logs_owed where result is not null and owed_at < $1`, kept); err != nil {
		r.log().Error("dispatch job logs: delete the rows past their keep", "error", err)
	}
	if _, err := r.DB.Exec(ctx, `delete from ci_job_log_downloads where hour < $1`, kept); err != nil {
		r.log().Error("dispatch job logs: delete the download counts past their keep", "error", err)
	}
	held := map[string]time.Time{}
	capped := map[string]time.Time{}
	touched := map[string]bool{}
	for ctx.Err() == nil {
		waiting := make([]string, 0, len(held)+len(capped))
		for owner := range held {
			waiting = append(waiting, owner)
		}
		for owner := range capped {
			waiting = append(waiting, owner)
		}
		job, found, err := r.claim(ctx, waiting)
		if err != nil {
			r.log().Error("dispatch job logs: take an owed row", "error", err)
			break
		}
		if !found {
			break
		}
		owner := job.owner()
		touched[owner] = true
		if !job.download {
			r.finish(ctx, job, nil, ResultNoReceipt, errNoReceipt)
			continue
		}
		hour := r.now().UTC().Truncate(time.Hour)
		taken, err := r.takeDownload(ctx, owner, hour)
		if err != nil {
			r.log().Error("dispatch job logs: count a download", "job_id", job.jobID, "error", err)
			r.giveBack(ctx, job)
			break
		}
		if !taken {
			r.giveBack(ctx, job)
			capped[owner] = hour.Add(time.Hour)
			continue
		}
		until, wait, sent := r.read(ctx, job)
		if !sent {
			r.untakeDownload(ctx, owner, hour)
		}
		if !wait {
			continue
		}
		r.giveBack(ctx, job)
		held[owner] = until
	}
	var next time.Time
	earliest := func(at time.Time) {
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	for _, until := range held {
		earliest(until)
	}
	for owner, depth := range r.writeQueue(ctx, touched) {
		if until, ok := capped[owner]; ok && depth > 0 {
			earliest(until)
		}
	}
	var claimed *time.Time
	if err := r.DB.QueryRow(context.WithoutCancel(ctx), `select min(claimed_at) from ci_job_logs_owed
		where result is null and claimed_at > $1::timestamptz - make_interval(secs => $2)`, r.now(), Lease.Seconds()).Scan(&claimed); err != nil {
		r.log().Error("dispatch job logs: read the live claims", "error", err)
	} else if claimed != nil {
		earliest(claimed.Add(Lease))
	}
	return next
}

func (r *Reader) claim(ctx context.Context, waiting []string) (owed, bool, error) {
	var o owed
	now := r.now()
	err := r.DB.QueryRow(ctx, `update ci_job_logs_owed set claimed_at = $1::timestamptz
		where job_id = (select job_id from ci_job_logs_owed
			where result is null and (claimed_at is null or claimed_at <= $1::timestamptz - make_interval(secs => $2))
				and (not download or split_part(repo, '/', 1) <> all($3::text[]))
			order by owed_at, job_id limit 1 for update skip locked)
		returning job_id, repo, run_id, run_attempt, download, receipt, job_started_at, job_completed_at`,
		now, Lease.Seconds(), waiting).Scan(&o.jobID, &o.repo, &o.runID, &o.attempt, &o.download, &o.receipt, &o.started, &o.completed)
	if errors.Is(err, pgx.ErrNoRows) {
		return owed{}, false, nil
	}
	return o, err == nil, err
}

// takeDownload takes one of owner's HourlyCap downloads of hour, and answers false where none is
// left.
func (r *Reader) takeDownload(ctx context.Context, owner string, hour time.Time) (bool, error) {
	var downloads int
	err := r.DB.QueryRow(ctx, `insert into ci_job_log_downloads as d (owner, hour, downloads) values ($1, $2, 1)
		on conflict (owner, hour) do update set downloads = d.downloads + 1 where d.downloads < $3
		returning downloads`, owner, hour, HourlyCap).Scan(&downloads)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// untakeDownload gives back a download taken for a read that sent no log request.
func (r *Reader) untakeDownload(ctx context.Context, owner string, hour time.Time) {
	if _, err := r.DB.Exec(context.WithoutCancel(ctx), `update ci_job_log_downloads set downloads = downloads - 1
		where owner = $1 and hour = $2 and downloads > 0`, owner, hour); err != nil {
		r.log().Error("dispatch job logs: give back a download not made", "owner", owner, "error", err)
	}
}

func (r *Reader) giveBack(ctx context.Context, job owed) {
	if _, err := r.DB.Exec(context.WithoutCancel(ctx), `update ci_job_logs_owed set claimed_at = null where job_id = $1 and result is null`,
		job.jobID); err != nil {
		r.log().Error("dispatch job logs: give back a row kept unread", "job_id", job.jobID, "error", err)
	}
}

// writeQueue writes the queue line of each owner with rows left with no result or in touched, and
// answers each one's depth.
func (r *Reader) writeQueue(ctx context.Context, touched map[string]bool) map[string]int {
	depths := map[string]int{}
	oldest := map[string]time.Time{}
	rows, err := r.DB.Query(context.WithoutCancel(ctx), `select split_part(repo, '/', 1), count(*),
			min(coalesce(job_started_at, job_completed_at, owed_at))
		from ci_job_logs_owed where result is null group by 1`)
	if err != nil {
		r.log().Error("dispatch job logs: read the queue", "error", err)
		return depths
	}
	for rows.Next() {
		var owner string
		var depth int
		var at time.Time
		if err := rows.Scan(&owner, &depth, &at); err != nil {
			r.log().Error("dispatch job logs: read the queue", "error", err)
			rows.Close()
			return depths
		}
		depths[owner], oldest[owner] = depth, at
	}
	if rows.Close(); rows.Err() != nil {
		r.log().Error("dispatch job logs: read the queue", "error", rows.Err())
	}
	for owner := range touched {
		if _, ok := depths[owner]; !ok {
			depths[owner] = 0
		}
	}
	owners := make([]string, 0, len(depths))
	for owner := range depths {
		owners = append(owners, owner)
	}
	slices.Sort(owners)
	for _, owner := range owners {
		var hour any
		if depths[owner] > 0 {
			hour = oldest[owner].UTC().Truncate(time.Hour).Format(time.RFC3339)
		}
		r.log().Info(QueueMsg, "owner", owner, "depth", depths[owner], "oldest_unread_hour", hour)
	}
	return depths
}

// read reads job's log once, writes what it found and finishes the row. Where a rate limit, or the
// installation's budget at QuotaFloor, kept the log from being read, it answers the time until
// which its owner's rows wait, and writes nothing. sent is whether it sent the log's request.
func (r *Reader) read(ctx context.Context, job owed) (until time.Time, wait, sent bool) {
	owner, repo, ok := strings.Cut(job.repo, "/")
	if !ok {
		r.finish(ctx, job, nil, ResultUnread, fmt.Errorf("the repository %q names no owner", job.repo))
		return time.Time{}, false, false
	}
	token, err := r.GitHub.RepositoryToken(ctx, owner, repo)
	if until, limited := r.limitEnd(err); limited {
		return until, true, false
	}
	if err != nil {
		r.finish(ctx, job, nil, ResultUnread, fmt.Errorf("mint a token for %s: %w", job.repo, err))
		return time.Time{}, false, false
	}
	if reset, full := r.atFloor(token); full {
		return reset, true, false
	}
	records, result, err := r.scan(ctx, token, owner, repo, job.jobID, job.receipt)
	if until, limited := r.limitEnd(err); limited {
		limit, _ := githubapp.AsRateLimit(err)
		return until, true, !limit.Held
	}
	r.finish(ctx, job, records, result, err)
	return time.Time{}, false, true
}

func (r *Reader) limitEnd(err error) (time.Time, bool) {
	if limited, ok := githubapp.AsRateLimit(err); ok {
		return r.now().Add(max(limited.Wait, LimitRetry)), true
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
	if current.Utilization < QuotaFloor || !current.Reset.After(r.now()) {
		return time.Time{}, false
	}
	return current.Reset, true
}

// finish writes job's lines, then gives the row its result; the first finish of a row wins, and only
// it counts in Reads. A stop between the lines and the result leaves the row to be claimed again
// past Lease, and its read writes the same records again, which a census counts once by job and
// record.
func (r *Reader) finish(ctx context.Context, job owed, records []Record, result string, err error) {
	fields := []any{"repo", job.repo, "job_id", job.jobID, "run_id", job.runID, "run_attempt", job.attempt}
	if job.started != nil {
		fields = append(fields, "job_started_at", job.started.UTC().Format(time.RFC3339Nano))
	}
	if job.completed != nil {
		fields = append(fields, "job_completed_at", job.completed.UTC().Format(time.RFC3339Nano))
	}
	for i, record := range records {
		line := append(slices.Clip(fields), "record", i+1, "class", record.Class, "credential", record.Credential, "identity", record.Identity)
		if record.Request != "" {
			line = append(line, "request", record.Request)
		}
		if !record.RefusedAt.IsZero() {
			line = append(line, "refused_at", record.RefusedAt.UTC().Format(time.RFC3339Nano))
		}
		r.log().Warn(RefusalMsg, line...)
	}
	if err != nil {
		r.log().Warn(UnreadMsg, append(slices.Clip(fields), "result", result, "error", err.Error())...)
	} else if job.receipt == nil && result == ResultLogAlone {
		r.log().Info(LogAloneMsg, append(slices.Clip(fields), "result", result, "records", len(records))...)
	}
	tag, dbErr := r.DB.Exec(context.WithoutCancel(ctx), `update ci_job_logs_owed set result = $2, done_at = $3 where job_id = $1 and result is null`,
		job.jobID, result, r.now())
	if dbErr != nil {
		r.log().Error("dispatch job logs: finish a row", "job_id", job.jobID, "error", dbErr)
		return
	}
	if tag.RowsAffected() == 1 && r.Reads != nil {
		r.Reads.Inc([2]string{"result", result})
	}
}

func (r *Reader) scan(ctx context.Context, token, owner, repo string, jobID int64, receipt *string) ([]Record, string, error) {
	var records []Record
	var lost error
	body, status, header, err := r.GitHub.JobLog(ctx, token, owner, repo, jobID, LogLimit, func(log io.Reader) error {
		var scanErr error
		records, scanErr = Scan(log)
		if errors.Is(scanErr, ErrMarksLost) {
			lost, scanErr = scanErr, nil
		}
		return scanErr
	})
	var tooLarge *githubapp.ResponseTooLargeError
	switch {
	case errors.As(err, &tooLarge):
		return records, ResultTooLarge, err
	case err != nil:
		return records, ResultUnread, err
	case status == http.StatusNotFound || status == http.StatusGone:
		return nil, ResultGone, fmt.Errorf("GitHub answered %s", githubapp.StatusText(status, body))
	case status != http.StatusOK:
		if checked := githubapp.CheckResponse(status, header, body); checked != nil {
			return nil, ResultUnread, checked
		}
		return nil, ResultUnread, fmt.Errorf("GitHub answered %s", githubapp.StatusText(status, body))
	}
	if lost != nil {
		return records, ResultMarksLost, lost
	}
	if short := receiptGap(receipt, len(records)); short != nil {
		return records, ResultMarksLost, short
	}
	if len(records) > 0 {
		return records, ResultRefused, nil
	}
	if receipt == nil {
		return nil, ResultLogAlone, nil
	}
	return nil, ResultClean, nil
}

// receiptGap answers why a log read whole with records records does not show the job's refusals
// whole by its receipt, or nil where it does: completeness is the receipt's, never the scan's. A
// receipt of "<n> whole" shows them whole where the log holds n records or more (each mark the
// count step printed is a record; the log may hold refusals no script marked). A receipt of
// "<n> lost" or "unknown", a missing receipt (ReceiptMissing) and a receipt this reader cannot
// read do not. A job with no receipt step (nil) is known by its log alone (ResultLogAlone where the
// log holds no record).
func receiptGap(receipt *string, records int) error {
	if receipt == nil {
		return nil
	}
	switch count, state, _ := strings.Cut(*receipt, " "); {
	case *receipt == ReceiptMissing:
		return errors.New("the job's refusal receipt step gave no receipt")
	case *receipt == "unknown":
		return errors.New("the job's refusal receipt says its refusals were not counted")
	case state == "lost":
		return fmt.Errorf("the job's refusal receipt (%s) says a mark could not be kept", *receipt)
	case state == "whole":
		n, err := strconv.Atoi(count)
		if err != nil || n < 0 {
			return fmt.Errorf("the job's refusal receipt %q is not one this reader reads", *receipt)
		}
		if n > records {
			return fmt.Errorf("the job's refusal receipt counts %d refusals and its log holds %d records", n, records)
		}
		return nil
	default:
		return fmt.Errorf("the job's refusal receipt %q is not one this reader reads", *receipt)
	}
}

func (r *Reader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Reader) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}
