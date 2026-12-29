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
type SourceBundles interface {
	BundleBucket(JobRequest) string
	StageBundle(context.Context, JobRequest) error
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

func (s *Scheduler) sweepSourceBundles(ctx context.Context, now time.Time) error {
	if s.bundles == nil || ctx.Err() != nil || !s.sweptAt.IsZero() && now.Sub(s.sweptAt) < gcInterval {
		return nil
	}
	s.sweptAt = now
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
	return errors.Join(errs...)
}
