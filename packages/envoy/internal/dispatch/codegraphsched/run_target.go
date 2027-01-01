package codegraphsched

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// A run's target is the branch tip that its first attempt's fetch finds (ruling 213 items 2 and
// 9). The run row holds no target until that fetch: on the bundle route the scheduler's own bundle
// fetch records it before it writes the bundle; on the direct route the builder Job records it in
// its source record, and the scheduler records it in the run from the Job's result or, for a
// later attempt, from that record. Each later attempt of the run builds the recorded commit.

// awaitsSourceFetch reports a bundle-route build attempt whose run has no target yet: its stage
// fetches the default branch, and the object name follows from the commit it gets.
func (request JobRequest) awaitsSourceFetch() bool {
	return buildKind(request.Kind) && request.Target == "" && request.Bundle != nil && request.Bundle.Object == ""
}

// recordTarget records request.Target as the run's target and the open, uncreated attempt's
// target (and its bundle object, on the bundle route). It fails when the run is closed, the run
// names another target, or the attempt is gone or already submitted.
func recordTarget(ctx context.Context, tx pgx.Tx, request JobRequest) error {
	if !commitPattern.MatchString(request.Target) {
		return fmt.Errorf("%w: the source fetch found %q, not a full commit", ErrJobRefused, request.Target)
	}
	run, err := tx.Exec(ctx, `update codegraph_runs set request = jsonb_set(request, '{Target}', to_jsonb($2::text))
		where run_id = $1 and state = 'open' and coalesce(request->>'Target', '') in ('', $2)`, request.RunID, request.Target)
	if err != nil {
		return err
	}
	seal := map[string]any{"Target": request.Target}
	if request.Bundle != nil {
		seal["Bundle"] = request.Bundle
	}
	attempt, err := tx.Exec(ctx, `update codegraph_attempts set request = request || $2::jsonb
		where job_name = $1 and finished_at is null and job_created_at is null and not (request ? 'JobManifest')
		and coalesce(request->>'Target', '') = ''`, request.Name, seal)
	if err != nil {
		return err
	}
	if run.RowsAffected() != 1 || attempt.RowsAffected() != 1 {
		return fmt.Errorf("%w: run %s cannot record target %s for attempt %s", ErrConflict, request.RunID, request.Target, request.Name)
	}
	return nil
}

// targetRecorder is the bundle stage's record step: it seals the attempt with the fetched commit
// and its object name, and records the commit as the run's target, before the bundle is written.
func (s *Scheduler) targetRecorder(request JobRequest) TargetRecorder {
	return func(ctx context.Context, commit string) (JobRequest, error) {
		if !request.awaitsSourceFetch() {
			return JobRequest{}, fmt.Errorf("%w: attempt %s already names its target", ErrConflict, request.Name)
		}
		sealed := request
		sealed.Target = commit
		sealed.Bundle = nil
		if err := sealed.setSourceBundle(request.Bundle.Bucket); err != nil {
			return JobRequest{}, fmt.Errorf("%w: %w", ErrJobRefused, err)
		}
		err := duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
			if err := lockTenant(ctx, tx, request.Test); err != nil {
				return err
			}
			return recordTarget(ctx, tx, sealed)
		})
		if err != nil {
			return JobRequest{}, err
		}
		return sealed, nil
	}
}

// readSourceTarget reads the source record of the request's run. A record of another run,
// repository or branch, or one that names no full commit, fails closed.
func (s *Scheduler) readSourceTarget(ctx context.Context, request JobRequest) (SourceTarget, bool, error) {
	record, found, err := s.ports.ReadSourceTarget(ctx, request)
	if err != nil {
		return SourceTarget{}, false, fmt.Errorf("UNKNOWN: read the source record of run %s: %w", request.RunID, err)
	}
	if !found {
		return SourceTarget{}, false, nil
	}
	if record.Run != request.RunID || record.RepositoryID != request.Source.RepositoryID || record.DefaultBranch != request.Source.DefaultBranch ||
		!commitPattern.MatchString(record.Commit) {
		return SourceTarget{}, false, fmt.Errorf("%w: the source record of run %s names run %s, repository %d, branch %q and commit %q; the run builds repository %d at %q",
			ErrJobRefused, request.RunID, record.Run, record.RepositoryID, record.DefaultBranch, record.Commit, request.Source.RepositoryID, request.Source.DefaultBranch)
	}
	return record, true, nil
}

// adoptSourceTarget records as a run's target the commit its builder Job's source record names,
// for a run that has recorded none, so the run's index entries can be verified before its result
// is read: the Job records the tip it fetched before it builds (ruling 213 item 2). No record
// leaves the run without a target.
func (s *Scheduler) adoptSourceTarget(ctx context.Context, runID string) error {
	var request JobRequest
	if err := s.db.QueryRow(ctx, `select request from codegraph_runs where run_id = $1`, runID).Scan(&request); err != nil {
		return fmt.Errorf("UNKNOWN: read run %s: %w", runID, err)
	}
	request.RunID = runID
	record, found, err := s.readSourceTarget(ctx, request)
	if err != nil || !found {
		return err
	}
	return duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, request.Test); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update codegraph_runs set request = jsonb_set(request, '{Target}', to_jsonb($2::text))
			where run_id = $1 and coalesce(request->>'Target', '') = ''`, runID, record.Commit)
		return err
	})
}

// adoptRecordedTarget gives a direct-route later attempt of a run with no target the commit that
// an earlier Job of the run recorded. No record leaves the attempt a first attempt. A record of
// another run, repository or branch, or an unreadable one, fails closed.
func (s *Scheduler) adoptRecordedTarget(ctx context.Context, attempt *attemptRow, ownsLease func() error) error {
	request := attempt.request
	record, found, err := s.readSourceTarget(ctx, request)
	if err != nil || !found {
		return err
	}
	if err := ownsLease(); err != nil {
		return err
	}
	request.Target = record.Commit
	err = duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, request.Test); err != nil {
			return err
		}
		return recordTarget(ctx, tx, request)
	})
	if err != nil {
		return err
	}
	attempt.request = request
	return nil
}

// recordJobTarget records the commit a direct-route Job's own fetch found, as its result names
// it, as the run's target, before the Job's index entries are checked against the run: later
// attempts build it, and the sequence history compares the entries with it.
func (s *Scheduler) recordJobTarget(ctx context.Context, attempt *attemptRow, target string, ownsLease func() error) error {
	if !commitPattern.MatchString(target) {
		return fmt.Errorf("%w: Job %s reports %q, not a full commit", errTargetMismatch, attempt.request.Name, target)
	}
	if err := ownsLease(); err != nil {
		return err
	}
	err := duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, attempt.request.Test); err != nil {
			return err
		}
		var recorded string
		err := tx.QueryRow(ctx, `update codegraph_runs set request = case when coalesce(request->>'Target', '') = ''
			then jsonb_set(request, '{Target}', to_jsonb($2::text)) else request end
			where run_id = $1 returning request->>'Target'`, attempt.runID, target).Scan(&recorded)
		if err != nil {
			return err
		}
		if recorded != target {
			return fmt.Errorf("%w: Job %s reports %s, the run's target is %s", errTargetMismatch, attempt.request.Name, target, recorded)
		}
		return nil
	})
	if err != nil {
		return err
	}
	attempt.request.Target = target
	return nil
}

// namesTarget reports that the newest usable entry of each regional index already names target.
func namesTarget(state [2]BucketState, target string) bool {
	for _, bucket := range state {
		if !bucket.Readable || bucket.Newest == nil || bucket.Newest.Commit != target {
			return false
		}
	}
	return true
}

// errTargetMismatch means a Job's result names a commit other than its run's recorded target.
var errTargetMismatch = errors.New("the Job's result names another commit than the run's target")

// ValidBranch reports a literal branch name that a fetch of refs/heads/<branch> names exactly.
func ValidBranch(branch string) bool { return literalBranch(branch) }
