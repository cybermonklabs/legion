package codegraphsched

import (
	"context"
	"crypto/sha256"
	"encoding/json"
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

// ErrSourceBundleInvalid means the exact stored object was found but failed verification.
var ErrSourceBundleInvalid = errors.New("stored source bundle is invalid")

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

// SourceBundleObjectName binds the attempt's object key to its pinned inputs.
func SourceBundleObjectName(request JobRequest) string {
	if !idPattern.MatchString(request.RunID) || request.Attempt < 1 || request.Attempt > 1<<31-1 ||
		!repoPattern.MatchString(request.Source.Repo) || !commitPattern.MatchString(request.Target) {
		return ""
	}
	inputs := struct {
		Repo                string
		Commit              string
		EngineHash          string
		EngineRelease       string
		EngineArchiveSHA256 string
		EngineSettings      map[string]string
		BundleSpec          string
	}{
		Repo: request.Source.Repo, Commit: request.Target,
		EngineHash: request.Engine.Hash, EngineRelease: request.Engine.Release,
		EngineArchiveSHA256: request.Engine.ArchiveSHA256, EngineSettings: request.Engine.Settings,
		BundleSpec: "git-shallow-commit-v1",
	}
	encoded, err := json.Marshal(inputs)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%s%s/%d/%x.bundle", SourceBundlePrefix, request.RunID, request.Attempt, sha256.Sum256(encoded))
}

func sourceBundleAttempt(name string) (string, int, bool) {
	suffix, hasPrefix := strings.CutPrefix(name, SourceBundlePrefix)
	run, file, hasRun := strings.Cut(suffix, "/")
	stem, hasSuffix := strings.CutSuffix(file, ".bundle")
	number, digest, hasDigest := strings.Cut(stem, "/")
	attempt, err := strconv.ParseInt(number, 10, 32)
	ok := hasPrefix && hasRun && hasSuffix && idPattern.MatchString(run) && err == nil &&
		attempt > 0 && strconv.FormatInt(attempt, 10) == number && (!hasDigest || hashPattern.MatchString(digest))
	return run, int(attempt), ok
}

// HasLegacySourceBundle identifies an attempt recorded before bundle keys bound their inputs.
func (request JobRequest) HasLegacySourceBundle() bool {
	if request.Bundle == nil {
		return false
	}
	run, attempt, ok := sourceBundleAttempt(request.Bundle.Object)
	return ok && run == request.RunID && attempt == request.Attempt &&
		request.Bundle.Object == fmt.Sprintf("%s%s/%d.bundle", SourceBundlePrefix, run, attempt)
}

func (request *JobRequest) setSourceBundle(bucket string) error {
	if bucket == "" {
		return nil
	}
	object := SourceBundleObjectName(*request)
	if object == "" {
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

func (s *Scheduler) collectBundleStage() {
	task := s.bundleStage
	if task == nil || !task.finished() {
		return
	}
	s.bundleStage = nil
	if !task.cancelled {
		if s.completedStages == nil {
			s.completedStages = make(map[string]error)
		}
		s.completedStages[task.name] = task.err
	}
}

func (s *Scheduler) pruneBundleStage(attempts []attemptRow) {
	s.collectBundleStage()
	if s.bundleStage == nil && len(s.completedStages) == 0 {
		return
	}
	open := make(map[string]bool, len(attempts))
	for _, attempt := range attempts {
		open[attempt.request.Name] = true
	}
	if task := s.bundleStage; task != nil && !open[task.name] {
		s.cancelBundleStage(task.name)
	}
	for name := range s.completedStages {
		if !open[name] {
			delete(s.completedStages, name)
		}
	}
}

func (s *Scheduler) cancelBundleStage(name string) bool {
	delete(s.completedStages, name)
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
	if object := SourceBundleObjectName(request); !request.HasLegacySourceBundle() && (object == "" || object != request.Bundle.Object) {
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
	s.collectBundleStage()
	if task := s.bundleStage; task != nil && task.name == request.Name {
		return false, nil
	}
	generation, err := s.inspectSourceBundle(ctx, request)
	if errors.Is(err, ErrSourceBundleInvalid) {
		return false, s.settleBundleFailure(ctx, attempt, err, now, ownsLease)
	}
	if err != nil {
		return false, err
	}
	if request.HasLegacySourceBundle() {
		failure := errors.New("staging requires a source bundle key tied to the pinned inputs")
		return false, s.settleBundleFailure(ctx, attempt, failure, now, ownsLease)
	}
	if generation > 0 {
		s.cancelBundleStage(request.Name)
		return true, nil
	}
	if failure, completed := s.completedStages[request.Name]; completed {
		if errors.Is(failure, ErrSourceBundleWriteUnconfirmed) {
			delete(s.completedStages, request.Name)
			return false, failure
		}
		if failure == nil {
			failure = errors.New("sealed source bundle is absent after staging")
		}
		return false, s.settleBundleFailure(ctx, attempt, failure, now, ownsLease)
	}
	if s.bundleStage != nil {
		return false, nil
	}
	if err := ownsLease(); err != nil {
		return false, err
	}
	stage, err := s.bundles.PrepareBundle(ctx, request)
	if err != nil {
		return false, s.settleBundleFailure(ctx, attempt, err, now, ownsLease)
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
	return false, nil
}

func (s *Scheduler) settleBundleFailure(ctx context.Context, attempt attemptRow, failure error, now time.Time, ownsLease func() error) error {
	outcome := "source"
	if errors.Is(failure, ErrJobRefused) {
		outcome = "refused"
	}
	err := s.settleObserved(ctx, attempt, &Result{Reason: failure.Error()}, outcome, now, 0, ownsLease)
	if err == nil {
		delete(s.completedStages, attempt.request.Name)
	}
	return errors.Join(failure, err)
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
