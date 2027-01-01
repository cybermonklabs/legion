package cievents

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/lanerepair"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

const stuckAfter = 2 * time.Minute

// CIRepairNeedsReadLimit is the statement_timeout of each of the three statements of a pass that read
// ci_repair_needs, and of the one before them that ends gaps. The view's cost grows with the record,
// and after each of these statements the pass has lost objects to read, so at the limit it goes on
// without the answer.
const CIRepairNeedsReadLimit = 20 * time.Second

const needsReadOverrun = 5 * time.Second

const (
	readOfGapEnds  = "gap_ends"
	readOfDue      = "due"
	readOfGapReads = "gap_reads"
	readOfGaveUp   = "gave_up"
)

var errNeedsReadLimit = errors.New("a read of the needs reached its limit")

type needsReads struct {
	timeouts *metrics.Counter
	limits   map[string]time.Duration
}

func (s *RepairStep) registerNeedsReads(registry *metrics.Registry) {
	s.needsReads.timeouts = registry.NewCounter("envoy_dispatch_ci_repair_needs_read_timeouts_total",
		"Statements on the owed CI objects and on the gaps that a pass of the CI repair went on without, as they reached their limit, by read")
	for _, read := range []string{readOfGapEnds, readOfDue, readOfGapReads, readOfGaveUp} {
		s.needsReads.timeouts.Declare([2]string{"read", read})
	}
}

func (s *RepairStep) underNeedsLimit(ctx context.Context, read string, options pgx.TxOptions, run func(context.Context, pgx.Tx) error) error {
	limit := cmp.Or(s.needsReads.limits[read], CIRepairNeedsReadLimit)
	bounded, cancel := context.WithTimeout(ctx, limit+needsReadOverrun)
	defer cancel()
	err := func() error {
		tx, err := s.Pool.BeginSet(bounded, options, store.StatementTimeoutSetting(limit))
		if err != nil {
			return err
		}
		defer tx.Rollback(bounded)
		if err := run(bounded, tx); err != nil {
			return err
		}
		return tx.Commit(bounded)
	}()
	if err == nil || ctx.Err() != nil || bounded.Err() == nil && store.ReadCancellation(ctx, err) != store.TimedOut {
		return err
	}
	s.needsReads.timeouts.Inc([2]string{"read", read})
	s.log().Warn("dispatch ci repair: a read of the owed objects ran out of time, so the pass goes on without it",
		"read", read, "limit_seconds", limit.Seconds(), "error", err)
	return errNeedsReadLimit
}

var reasons = map[int]string{3: contracts.RepairSuiteShort, 4: contracts.RepairUnresolved, 5: contracts.RepairBodyOmitted}

func (s *RepairStep) listNeeds(ctx context.Context) ([]owed, error) {
	now := s.now()
	cutoff, ok, err := s.cutoff(ctx, now)
	if err != nil {
		return nil, fmt.Errorf("read the intake's position: %w", err)
	}
	if !ok {
		s.log().Warn("dispatch ci repair: the intake is stuck or holds no position; no owed object is read this pass")
		return nil, nil
	}
	pending, applied, err := s.Publisher.AnswersPending(ctx)
	if err != nil {
		return nil, err
	}
	answersThrough := now
	if !applied {
		if answersThrough, _, err = s.appliedThrough(ctx, lanerepair.AnswersDurable, pending, now); err != nil {
			return nil, fmt.Errorf("read the position of the repair's answers: %w", err)
		}
	}
	var due []owed
	if err := s.underNeedsLimit(ctx, readOfDue, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		due, err = s.dueNeeds(ctx, tx, cutoff, answersThrough, now)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the needs: %w", err)
	}
	if err := s.noteGapReads(ctx, answersThrough, now); err != nil {
		due = slices.DeleteFunc(due, func(n owed) bool { return n.need == statusBeforeGap })
		return due, fmt.Errorf("note the reads after a gap: %w", err)
	}
	return due, nil
}

func (s *RepairStep) readDue(sc *accountScan, at int) (read bool) {
	n := sc.due[at]
	sc.due = slices.Delete(sc.due, at, at+1)
	err := s.readNeed(sc.reads, n)
	if err != nil && !sc.reads.deferred(err) {
		o := n.object
		s.log().Warn("dispatch ci repair: an owed object remains unread", "kind", o.Kind, "repo", o.Repo, "head_sha", o.HeadSHA,
			"object_id", o.ID, "object_name", o.Name, "attempt", o.Attempt, "need", n.need, "error", err)
	}
	return err == nil
}

func (s *RepairStep) readNeed(r *installationReads, n owed) error {
	ctx := r.ctx
	fields := lanerepair.Fields{Reason: contracts.RepairOverdue, Need: strconv.Itoa(n.need)}
	if reason, ok := reasons[n.need]; ok {
		fields.Reason = reason
	}
	listing := n.object.Kind == lanerepair.SuiteRuns
	var held map[int64]listedRun
	if listing {
		var err error
		if held, err = s.listedRuns(ctx, n.object.ID, n.object.Attempt); err != nil {
			return fmt.Errorf("read the suite's runs before its listing: %w", err)
		}
	}
	read, err := s.Publisher.Read(ctx, n.object, RepairCaller)
	if err != nil {
		return err
	}
	if listing {
		fields.ListingResult = listingResult(read.Answers, held)
	}
	acks, err := s.Publisher.PublishRead(ctx, read, fields)
	r.counts.needBytes.Add(bytesOf(acks))
	if err != nil {
		if listing {
			s.answers.Inc([2]string{"need", fields.Need}, [2]string{"result", contracts.ListingFailed})
		}
		return err
	}
	return nil
}

func (s *RepairStep) cutoff(ctx context.Context, now time.Time) (time.Time, bool, error) {
	pending, exists, err := s.Publisher.Pending(ctx)
	if err != nil || !exists {
		return time.Time{}, false, err
	}
	through, lastCommit, err := s.appliedThrough(ctx, copyPositionKey(s.Publisher.CopyStream()), pending, now)
	if err != nil || pending > 0 && (lastCommit == nil || now.Sub(*lastCommit) > stuckAfter) {
		return time.Time{}, false, err
	}
	return through, !through.IsZero(), nil
}

func (s *RepairStep) appliedThrough(ctx context.Context, position string, pending uint64, now time.Time) (through time.Time,
	lastCommit *time.Time, err error) {
	var oldestOpen, fetched *time.Time
	if err := s.Pool.QueryRow(ctx, `select max(last_commit_at), min(oldest_open_published_at),
			max(fetched_published_at) filter (where worker = 0)
		from ci_event_positions where durable = $1`, position).Scan(&lastCommit, &oldestOpen, &fetched); err != nil {
		return time.Time{}, nil, err
	}
	switch {
	case pending == 0 && oldestOpen == nil:
		through = now
	case oldestOpen != nil && (fetched == nil || oldestOpen.Before(*fetched)):
		through = oldestOpen.UTC()
	case fetched != nil:
		through = fetched.UTC()
	}
	return through, lastCommit, nil
}

type listedRun struct {
	status, conclusion string
	completedAt        *time.Time
	placed             bool
}

func (s *RepairStep) listedRuns(ctx context.Context, suite int64, attempt int) (map[int64]listedRun, error) {
	type row struct {
		id int64
		listedRun
	}
	rows, err := collect(ctx, s.Pool, `select r.check_run_id, r.status, r.conclusion, r.completed_at,
			$2::integer <= 1 or coalesce(coalesce(j.run_attempt, r.listed_attempt) = $2::integer, false)
		from ci_check_runs r left join ci_workflow_jobs j on j.job_id = r.check_run_id
		where r.check_suite_id = $1 and not r.stub`, func(r *row) []any {
		return []any{&r.id, &r.status, &r.conclusion, &r.completedAt, &r.placed}
	}, suite, attempt)
	if err != nil {
		return nil, err
	}
	held := make(map[int64]listedRun, len(rows))
	for _, r := range rows {
		held[r.id] = r.listedRun
	}
	return held, nil
}

func isHeld(answer lanerepair.Answer, held map[int64]listedRun) bool {
	run, ok := held[answer.ID]
	var listed struct {
		Status      string     `json:"status"`
		Conclusion  string     `json:"conclusion"`
		CompletedAt *time.Time `json:"completed_at"`
	}
	if !ok || !run.placed || answer.TooLarge || json.Unmarshal(answer.Body, &listed) != nil {
		return false
	}
	return listed.Status == run.status && listed.Conclusion == run.conclusion && instant(listed.CompletedAt) == instant(run.completedAt)
}

func listingResult(answers []lanerepair.Answer, held map[int64]listedRun) string {
	result := contracts.ListingNothingNew
	for _, answer := range answers {
		if answer.Status != http.StatusOK {
			return contracts.ListingFailed
		}
		if answer.Kind != contracts.GithubCheckSuite && !isHeld(answer, held) {
			result = contracts.ListingChanged
		}
	}
	return result
}
