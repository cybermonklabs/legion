package codegraphsched

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// SourceBundlePrefix identifies objects created by scheduler attempts in the source bucket.
const SourceBundlePrefix = "codegraph-source/attempts/"

// ErrSourceBundleWriteUnconfirmed keeps the sealed attempt open when staging may have written its object.
var ErrSourceBundleWriteUnconfirmed = errors.New("source bundle write is unconfirmed")

// SourceBundle is the immutable storage address sealed in an attempt's request.
type SourceBundle struct {
	Bucket string
	Object string
}

// BundleObject describes a generation of a staged bundle for cleanup.
type BundleObject struct {
	SourceBundle
	Generation int64
	Created    time.Time
}

// SourceBundles provides the source staging and cleanup operations of the real scheduler.
// InspectBundle returns zero for proven absence and a positive generation for an exact, verified object.
type SourceBundles interface {
	BundleBucket(JobRequest) string
	PrepareBundle(context.Context, JobRequest) (func(context.Context) error, error)
	InspectBundle(context.Context, JobRequest) (int64, error)
	ListBundles(context.Context) ([]BundleObject, error)
	DeleteBundle(context.Context, SourceBundle, int64) error
}

// WithSourceBundles attaches the dedicated source bucket to the real scheduler.
func (s *Scheduler) WithSourceBundles(bundles SourceBundles) *Scheduler {
	if !s.testOnly {
		s.bundles = bundles
	}
	return s
}

// SourceBundleObjectName returns the only bundle address an attempt may use.
// An invalid attempt identity has no address.
func SourceBundleObjectName(runID string, attempt int) string {
	if !idPattern.MatchString(runID) || attempt < 1 || attempt > 1<<31-1 {
		return ""
	}
	return SourceBundlePrefix + runID + "/" + strconv.Itoa(attempt) + ".bundle"
}

func sourceBundleAttempt(name string) (string, int, bool) {
	suffix, hasPrefix := strings.CutPrefix(name, SourceBundlePrefix)
	run, file, hasRun := strings.Cut(suffix, "/")
	number, hasSuffix := strings.CutSuffix(file, ".bundle")
	attempt, err := strconv.Atoi(number)
	ok := hasPrefix && hasRun && hasSuffix && err == nil && SourceBundleObjectName(run, attempt) == name
	return run, attempt, ok
}

func (request *JobRequest) setSourceBundle(bucket string) error {
	if bucket == "" {
		return nil
	}
	object := SourceBundleObjectName(request.RunID, request.Attempt)
	if object == "" || !commitPattern.MatchString(request.Target) {
		return errors.New("source bundle requires a durable attempt and full commit id")
	}
	request.Bundle = &SourceBundle{Bucket: bucket, Object: object}
	return nil
}

type bundleStage struct {
	name      string
	cancel    context.CancelFunc
	done      chan struct{}
	cancelled bool
	err       error
}

func (task *bundleStage) finished() bool {
	select {
	case <-task.done:
		return true
	default:
		return false
	}
}

// BundleStageDone reports completion of the task tracked by the scheduler loop.
// The scheduler loop calls it between ticks. It returns nil when there is no task.
func (s *Scheduler) BundleStageDone() <-chan struct{} {
	if s.bundleStage == nil {
		return nil
	}
	return s.bundleStage.done
}

// StopBundleStage cancels and joins the tracked task when the scheduler loop leaves its lease.
func (s *Scheduler) StopBundleStage() {
	if task := s.bundleStage; task != nil {
		task.cancel()
		<-task.done
		s.bundleStage = nil
	}
}

func (s *Scheduler) pruneBundleStage(attempts []attemptRow) {
	if s.bundleStage == nil {
		return
	}
	for _, attempt := range attempts {
		if attempt.request.Name == s.bundleStage.name {
			return
		}
	}
	s.cancelBundleStage(s.bundleStage.name)
}

func (s *Scheduler) cancelBundleStage(name string) bool {
	task := s.bundleStage
	if task == nil || task.name != name {
		return true
	}
	task.cancelled = true
	task.cancel()
	if !task.finished() {
		return false
	}
	s.bundleStage = nil
	return true
}

func (s *Scheduler) inspectSourceBundle(ctx context.Context, request JobRequest) (int64, error) {
	if s.bundles == nil {
		return 0, fmt.Errorf("source-bundle storage is unavailable for sealed attempt %s", request.Name)
	}
	if object := SourceBundleObjectName(request.RunID, request.Attempt); object == "" || object != request.Bundle.Object {
		return 0, errors.New("attempt has an invalid source bundle address")
	}
	generation, err := s.bundles.InspectBundle(ctx, request)
	if err != nil {
		return 0, fmt.Errorf("inspect sealed source bundle: %w", err)
	}
	if generation < 0 {
		return 0, errors.New("source bundle inspection returned an invalid generation")
	}
	return generation, nil
}

func (s *Scheduler) stageBundleIfNeeded(ctx context.Context, attempt attemptRow, now time.Time, ownsLease func() error) (bool, error) {
	request := attempt.request
	task := s.bundleStage
	ownTask := task != nil && task.name == request.Name
	if ownTask && !task.finished() {
		return false, nil
	}
	generation, err := s.inspectSourceBundle(ctx, request)
	if err != nil {
		return false, err
	}
	if generation > 0 {
		s.cancelBundleStage(request.Name)
		return true, nil
	}
	if ownTask {
		if task.cancelled || errors.Is(task.err, ErrSourceBundleWriteUnconfirmed) {
			s.cancelBundleStage(request.Name)
			return false, task.err
		}
		failure := task.err
		if failure == nil {
			failure = errors.New("sealed source bundle is absent after staging")
		}
		err := s.settleBundleFailure(ctx, attempt, failure, now, ownsLease)
		if err == nil {
			s.cancelBundleStage(request.Name)
		}
		return false, errors.Join(failure, err)
	}
	if task == nil {
		if err := ownsLease(); err != nil {
			return false, err
		}
		stage, err := s.bundles.PrepareBundle(ctx, request)
		if err != nil {
			return false, errors.Join(err, s.settleBundleFailure(ctx, attempt, err, now, ownsLease))
		}
		if err := ownsLease(); err != nil {
			return false, err
		}
		stageCtx, cancel := context.WithCancel(ctx)
		task := &bundleStage{name: request.Name, cancel: cancel, done: make(chan struct{})}
		s.bundleStage = task
		go func() {
			defer close(task.done)
			defer cancel()
			task.err = stage(stageCtx)
			if err := stageCtx.Err(); err != nil {
				task.err = errors.Join(ErrSourceBundleWriteUnconfirmed, task.err, err)
			}
		}()
	}
	return false, nil
}

func (s *Scheduler) settleBundleFailure(ctx context.Context, attempt attemptRow, failure error, now time.Time, ownsLease func() error) error {
	outcome := "source"
	if errors.Is(failure, ErrJobRefused) {
		outcome = "refused"
	}
	return s.settleObserved(ctx, attempt, &Result{Reason: failure.Error()}, outcome, now, 0, ownsLease)
}

func (s *Scheduler) sweepSourceBundles(ctx context.Context, now time.Time) error {
	if s.bundles == nil || ctx.Err() != nil || now.Before(s.nextBundleSweep) {
		return nil
	}
	s.nextBundleSweep = now.Add(RepairInterval)
	objects, err := s.bundles.ListBundles(ctx)
	if err != nil {
		return fmt.Errorf("list staged source bundles: %w", err)
	}
	var errs []error
	for _, object := range objects {
		run, number, ok := sourceBundleAttempt(object.Object)
		if !ok || object.Generation <= 0 {
			continue
		}
		var request JobRequest
		var closed bool
		err := s.db.QueryRow(ctx, `select request, finished_at is not null from codegraph_attempts where run_id = $1 and attempt_number = $2`, run, number).Scan(&request, &closed)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			errs = append(errs, fmt.Errorf("read source bundle attempt %s/%d: %w", run, number, err))
			continue
		case !closed:
			continue
		}
		named := request.Bundle != nil && *request.Bundle == object.SourceBundle
		old := !object.Created.IsZero() && now.Sub(object.Created) > gcInterval
		if named || old {
			if err := s.bundles.DeleteBundle(ctx, object.SourceBundle, object.Generation); err != nil {
				errs = append(errs, fmt.Errorf("sweep source bundle %s: %w", object.Object, err))
			}
		}
	}
	if len(errs) == 0 {
		s.nextBundleSweep = now.Add(gcInterval)
	}
	return errors.Join(errs...)
}
