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

	"github.com/sjawhar/envoy/internal/codegraphbases"
)

// SourceBundlePrefix identifies objects created by scheduler attempts in the source bucket.
const SourceBundlePrefix = "codegraph-source/v1/"

// ErrSourceBundleWriteUnconfirmed keeps the sealed attempt open when staging may have written its object.
var ErrSourceBundleWriteUnconfirmed = errors.New("source bundle write is unconfirmed")

// ErrSourceBundleInvalid means the exact stored object was found but failed verification.
var ErrSourceBundleInvalid = errors.New("stored source bundle is invalid")

// SourceBundle is the immutable storage address sealed in an attempt's request.
type SourceBundle struct {
	Bucket string
	Object string
}

// BundleEvidence identifies the exact verified bytes the builder must open.
type BundleEvidence struct {
	Generation int64
	Size       int64
	CRC32C     uint32
}

// BundleObject describes a generation of a staged bundle for cleanup.
type BundleObject struct {
	SourceBundle
	Generation int64
	Created    time.Time
}

// TargetRecorder records the commit a first attempt's bundle fetch of the default branch found as
// the run's target, and returns the attempt's request sealed with that target and its object.
type TargetRecorder func(context.Context, string) (JobRequest, error)

// SourceBundles provides the source staging and cleanup operations of the real scheduler.
// InspectBundle returns zero evidence for proven absence. PrepareBundle's stage fetches the
// request's Target; a request with no Target awaits its run's first fetch: the stage fetches the
// default branch at depth 1 and calls record with the commit it got before it writes the bundle.
type SourceBundles interface {
	BundleBucket(JobRequest) string
	PrepareBundle(context.Context, JobRequest, TargetRecorder) (func(context.Context) error, error)
	InspectBundle(context.Context, JobRequest) (BundleEvidence, error)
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
	prefix, err := codegraphbases.RepositoryObjectPrefix("", request.Source.Repo, request.Source.RepositoryID)
	if err != nil {
		return ""
	}
	inputs := struct {
		Repo                string
		RepositoryID        int64
		Commit              string
		EngineHash          string
		EngineRelease       string
		EngineArchiveSHA256 string
		EngineSettings      map[string]string
		BundleSpec          string
	}{
		Repo: request.Source.Repo, RepositoryID: request.Source.RepositoryID, Commit: request.Target,
		EngineHash: request.Engine.Hash, EngineRelease: request.Engine.Release,
		EngineArchiveSHA256: request.Engine.ArchiveSHA256, EngineSettings: request.Engine.Settings,
		BundleSpec: "git-shallow-commit-v1",
	}
	encoded, err := json.Marshal(inputs)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("codegraph-source/%s%s/%d/%x.bundle", prefix, request.RunID, request.Attempt, sha256.Sum256(encoded))
}

type sourceBundleAddress struct {
	repo, run    string
	repositoryID int64
	attempt      int
}

func sourceBundleAttempt(name string) (sourceBundleAddress, bool) {
	suffix, hasPrefix := strings.CutPrefix(name, SourceBundlePrefix)
	parts := strings.Split(suffix, "/")
	if !hasPrefix || len(parts) != 8 || parts[3] != "repositories" {
		return sourceBundleAddress{}, false
	}
	repo := strings.Join(parts[:3], "/")
	id, idErr := strconv.ParseInt(parts[4], 10, 64)
	run := parts[5]
	attempt, attemptErr := strconv.ParseInt(parts[6], 10, 32)
	digest, hasSuffix := strings.CutSuffix(parts[7], ".bundle")
	prefix, prefixErr := codegraphbases.RepositoryObjectPrefix("", repo, id)
	ok := idErr == nil && prefixErr == nil && strings.HasPrefix(name, "codegraph-source/"+prefix) &&
		idPattern.MatchString(run) && attemptErr == nil && attempt > 0 && strconv.FormatInt(attempt, 10) == parts[6] &&
		hasSuffix && hashPattern.MatchString(digest)
	return sourceBundleAddress{repo: repo, repositoryID: id, run: run, attempt: int(attempt)}, ok
}

// ValidSourceBundleObject reports whether a key can be managed by this scheduler.
func ValidSourceBundleObject(name string) bool {
	_, ok := sourceBundleAttempt(name)
	return ok
}

// HasUnboundSourceBundle reports whether the object name differs from the sealed inputs.
func (request JobRequest) HasUnboundSourceBundle() bool {
	return request.Bundle != nil && !request.awaitsSourceFetch() &&
		(request.Bundle.Object == "" || request.Bundle.Object != SourceBundleObjectName(request))
}

func (request *JobRequest) setSourceBundle(bucket string) error {
	if bucket == "" {
		return nil
	}
	if buildKind(request.Kind) && request.Target == "" {
		// The run's first fetch names the commit, and with it the object.
		request.Bundle = &SourceBundle{Bucket: bucket}
		return nil
	}
	object := SourceBundleObjectName(*request)
	if object == "" {
		return errors.New("source bundle requires a repository ID, durable attempt and full commit id")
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
	evidence, err := s.sourceBundleEvidence(ctx, request)
	return evidence.Generation, err
}

func (s *Scheduler) sourceBundleEvidence(ctx context.Context, request JobRequest) (BundleEvidence, error) {
	if s.bundles == nil {
		return BundleEvidence{}, fmt.Errorf("source-bundle storage is unavailable for sealed attempt %s", request.Name)
	}
	if request.HasUnboundSourceBundle() {
		return BundleEvidence{}, ErrSourceBundleInvalid
	}
	evidence, err := s.bundles.InspectBundle(ctx, request)
	if err != nil {
		return BundleEvidence{}, fmt.Errorf("inspect sealed source bundle: %w", err)
	}
	if evidence != (BundleEvidence{}) && (evidence.Generation <= 0 || evidence.Size <= 0) {
		return BundleEvidence{}, fmt.Errorf("%w: source bundle observation has invalid generation or size", ErrSourceBundleInvalid)
	}
	if sealed := request.BundleEvidence; sealed != nil && evidence != (BundleEvidence{}) && *sealed != evidence {
		return BundleEvidence{}, fmt.Errorf("%w: staged source differs from the sealed generation, size or checksum", ErrSourceBundleInvalid)
	}
	return evidence, nil
}

func (s *Scheduler) stageBundleIfNeeded(ctx context.Context, attempt *attemptRow, now time.Time, ownsLease func() error) (bool, error) {
	request := attempt.request
	s.collectBundleStage()
	if task := s.bundleStage; task != nil && task.name == request.Name {
		return false, nil
	}
	var evidence BundleEvidence
	var err error
	if !request.awaitsSourceFetch() {
		evidence, err = s.sourceBundleEvidence(ctx, request)
	}
	if errors.Is(err, ErrSourceBundleInvalid) {
		return false, s.settleBundleFailure(ctx, *attempt, err, now, ownsLease)
	}
	if err != nil {
		return false, err
	}
	if evidence.Generation > 0 {
		s.cancelBundleStage(request.Name)
		attempt.request.BundleEvidence = &evidence
		return true, nil
	}
	if request.BundleEvidence != nil {
		err := fmt.Errorf("%w: sealed staged source no longer exists", ErrSourceBundleInvalid)
		return false, s.settleBundleFailure(ctx, *attempt, err, now, ownsLease)
	}
	if failure, completed := s.completedStages[request.Name]; completed {
		if errors.Is(failure, ErrSourceBundleWriteUnconfirmed) {
			delete(s.completedStages, request.Name)
			return false, failure
		}
		if failure == nil {
			failure = errors.New("sealed source bundle is absent after staging")
		}
		return false, s.settleBundleFailure(ctx, *attempt, failure, now, ownsLease)
	}
	if s.bundleStage != nil {
		return false, nil
	}
	if err := ownsLease(); err != nil {
		return false, err
	}
	stage, err := s.bundles.PrepareBundle(ctx, request, s.targetRecorder(request))
	if err != nil {
		return false, s.settleBundleFailure(ctx, *attempt, err, now, ownsLease)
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
		address, ok := sourceBundleAttempt(object.Object)
		if !ok || object.Generation <= 0 {
			continue
		}
		var request JobRequest
		var closed bool
		err := s.db.QueryRow(ctx, `select request, finished_at is not null from codegraph_attempts where run_id = $1 and attempt_number = $2`, address.run, address.attempt).Scan(&request, &closed)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			errs = append(errs, fmt.Errorf("read source bundle attempt %s/%d: %w", address.run, address.attempt, err))
			continue
		case !closed || request.Source.Repo != address.repo || request.Source.RepositoryID != address.repositoryID:
			continue
		}
		named := request.Bundle != nil && *request.Bundle == object.SourceBundle &&
			(request.BundleEvidence == nil || request.BundleEvidence.Generation == object.Generation)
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
