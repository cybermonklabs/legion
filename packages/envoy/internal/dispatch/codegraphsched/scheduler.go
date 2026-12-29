package codegraphsched

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

type Scheduler struct {
	db              DB
	ports           Ports
	now             func() time.Time
	testOnly        bool
	bundles         SourceBundles
	bundleStage     *bundleStage
	completedStages map[string]error
	nextBundleSweep time.Time
}

func New(db DB, ports Ports, now func() time.Time) *Scheduler {
	return &Scheduler{db: db, ports: ports, now: clockOrWall(now)}
}

// NewTestOnly keeps an isolated scheduler from claiming production work in a shared database.
func NewTestOnly(db DB, ports Ports, now func() time.Time) *Scheduler {
	return &Scheduler{db: db, ports: ports, now: clockOrWall(now), testOnly: true}
}

// Tick reconciles durable attempts before starting further work. Its caller holds the role lease.
func (s *Scheduler) Tick(ctx context.Context) error {
	return s.TickOwned(ctx, nil)
}

// TickOwned reconciles work using the watched lease context and checks the exact owner before bundle writes.
func (s *Scheduler) TickOwned(ctx context.Context, checkOwner func(context.Context) error) error {
	ownsLease := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if checkOwner != nil {
			if err := checkOwner(ctx); err != nil {
				return err
			}
		}
		return ctx.Err()
	}
	return errors.Join(s.tick(ctx, ownsLease), s.sweepSourceBundles(ctx, s.now().UTC()), s.refreshFailures(ctx))
}

func (s *Scheduler) refreshFailures(ctx context.Context) error {
	chains, err := readChains(ctx, s.db, `where s.enabled and e.state in ('preparing', 'active', 'broken') and (not $1 or c.test)`, s.testOnly)
	if err != nil {
		return err
	}
	snapshot := make([]ChainFailure, 0, len(chains))
	for _, chain := range chains {
		snapshot = append(snapshot, ChainFailure{Chain: chain.Chain, Reason: chain.lastError})
	}
	s.ports.ObserveFailures(snapshot)
	return nil
}

func (s *Scheduler) tick(ctx context.Context, ownsLease func() error) error {
	now := s.now().UTC()
	if err := s.advanceRetirements(ctx, now); err != nil {
		return err
	}
	attempts, err := s.openAttempts(ctx)
	if err != nil {
		return err
	}
	s.pruneBundleStage(attempts)
	jobs, err := s.ports.ListJobs(ctx)
	if err != nil {
		return fmt.Errorf("list CodeGraph jobs: %w", err)
	}
	var errs []error
	for _, attempt := range attempts {
		_, exists := jobs[attempt.request.Name]
		if err := s.reconcile(ctx, attempt, exists, now, ownsLease); err != nil {
			errs = append(errs, fmt.Errorf("reconcile job %s: %w", attempt.request.Name, err))
		}
	}
	errs = append(errs, s.startDue(ctx, now), s.scheduleMaintenance(ctx, now))
	queued, err := s.queuedAttempts(ctx, now)
	errs = append(errs, err)
	for _, attempt := range queued {
		if err := s.submit(ctx, attempt, now, ownsLease); err != nil {
			errs = append(errs, fmt.Errorf("create job %s: %w", attempt.request.Name, err))
		}
	}
	return errors.Join(errs...)
}

// Repair marks unsatisfied chains due without overwriting a push or scheduling the same target
// while a run already owns it. Positive evidence from either bucket can require a new run.
func (s *Scheduler) Repair(ctx context.Context) error {
	chains, err := readChains(ctx, s.db, `where s.enabled and e.state in ('preparing', 'active') and (not $1 or c.test)`, s.testOnly)
	if err != nil {
		return err
	}
	var errs []error
	for _, chain := range chains {
		head, err := s.ports.Head(ctx, chain.Source)
		if err != nil || !commitPattern.MatchString(head) {
			errs = append(errs, invalidHead(chain.Source, head, err))
			continue
		}
		state, readErr := s.ports.ReadState(ctx, chain.Chain)
		errs = append(errs, readErr, s.ports.ObserveLag(ctx, chain.Chain, head, state))
		if !behind(state, head) || chain.dueVersion != chain.coveredVersion {
			continue
		}
		err = writeTenant(ctx, s.db, chain.Source.Test, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				update codegraph_chains c set due_version = c.due_version + 1
				from codegraph_sources s, codegraph_engines e
				where (c.test, c.repo) = (s.test, s.repo) and (c.test, c.engine_hash) = (e.test, e.hash)
				and c.test = $1 and c.chain_id = $2 and c.due_version = $3 and c.last_run_sequence = $4
				and s.enabled and s.default_branch = $5 and e.state in ('preparing', 'active')
				and not exists (select 1 from codegraph_runs r where r.test = $1 and r.work_key = $6
				                and r.state = 'open' and r.request->>'Target' = $7)`,
				chain.Source.Test, chain.ID, chain.dueVersion, chain.lastSequence, chain.Source.DefaultBranch, buildKey(chain.ID), head)
			return err
		})
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func invalidHead(source Source, head string, err error) error {
	if err != nil {
		return fmt.Errorf("read head of %s at %s: %w", source.Repo, source.DefaultBranch, err)
	}
	return fmt.Errorf("read head of %s at %s: invalid commit %q", source.Repo, source.DefaultBranch, head)
}

func behind(state [2]BucketState, head string) bool {
	for _, bucket := range state {
		if bucket.Readable && (bucket.Newest == nil || bucket.Newest.Commit != head) {
			return true
		}
	}
	return false
}

func bestPredecessor(state [2]BucketState) *Entry {
	var best *Entry
	for _, bucket := range state {
		if bucket.Readable && bucket.Newest != nil && (best == nil || bucket.Newest.RunSequence > best.RunSequence) {
			best = bucket.Newest
		}
	}
	return best
}

func (s *Scheduler) startDue(ctx context.Context, now time.Time) error {
	chains, err := readChains(ctx, s.db, `where s.enabled and e.state in ('preparing', 'active') and (not $1 or c.test)
		and c.due_version > c.covered_version and `+noCurrentBuild, s.testOnly)
	if err != nil {
		return err
	}
	var errs []error
	for _, snapshot := range chains {
		head, err := s.ports.Head(ctx, snapshot.Source)
		if err != nil || !commitPattern.MatchString(head) {
			errs = append(errs, invalidHead(snapshot.Source, head, err))
			continue
		}
		state, readErr := s.ports.ReadState(ctx, snapshot.Chain)
		errs = append(errs, readErr)
		if !state[0].Readable && !state[1].Readable {
			continue
		}
		kind, predecessor := KindFull, ""
		if entry := bestPredecessor(state); entry != nil {
			kind, predecessor = KindUpdate, entry.Generation
		}
		var sequenceFloor int64
		for _, bucket := range state {
			if bucket.Readable {
				sequenceFloor = max(sequenceFloor, bucket.HighestRunSequence)
				if bucket.Newest != nil {
					sequenceFloor = max(sequenceFloor, bucket.Newest.RunSequence)
				}
			}
		}
		err = writeTenant(ctx, s.db, snapshot.Source.Test, func(tx pgx.Tx) error {
			chain, err := readChain(tx.QueryRow(ctx, selectChains+` where c.test = $1 and c.chain_id = $2 and `+noCurrentBuild, snapshot.Source.Test, snapshot.ID))
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil || !chain.building() || chain.Source.DefaultBranch != snapshot.Source.DefaultBranch || chain.coveredVersion >= snapshot.dueVersion {
				return err
			}
			_, err = tx.Exec(ctx, `
				update codegraph_runs set state = 'superseded', outcome = 'new push', finished_at = $3
				where test = $1 and work_key = $2 and state = 'open'`, chain.Source.Test, buildKey(chain.ID), now)
			if err != nil {
				return err
			}
			request := chain.request(kind)
			request.Target, request.Predecessor = head, predecessor
			request.RunSequence = max(chain.lastSequence, sequenceFloor) + 1
			if request.Test {
				fault, err := sourceFault(ctx, tx, request.Source.Repo)
				if err != nil {
					return err
				}
				if fault.Kind != "" && (fault.Until == nil || !now.Before(*fault.Until)) {
					if fault.Until == nil {
						request.Fault = fault
					}
					if _, err := tx.Exec(ctx, `update codegraph_sources set fault = null where test and repo = $1`, request.Source.Repo); err != nil {
						return err
					}
				}
			}
			if _, err := insertRun(ctx, tx, request, buildKey(chain.ID), now); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `update codegraph_chains set covered_version = $3, last_run_sequence = $4 where test = $1 and chain_id = $2`,
				request.Test, request.ChainID, snapshot.dueVersion, request.RunSequence)
			return err
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("start chain %s: %w", snapshot.ID, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Scheduler) reconcile(ctx context.Context, attempt attemptRow, listed bool, now time.Time, ownsLease func() error) error {
	job, observeErr := s.ports.AdoptJob(ctx, attempt.request, ownsLease)
	exists := !errors.Is(observeErr, ErrJobMissing)
	if listed && !exists {
		// Reconcile on the next tick when both reads agree that the Job is gone.
		return nil
	}
	canSubmit := !exists && attempt.jobCreated == nil && now.Before(attempt.created.Add(uncreatedLimit))
	if !canSubmit && !s.cancelBundleStage(attempt.request.Name) {
		return nil
	}
	if canSubmit && s.bundleStage != nil && s.bundleStage.name == attempt.request.Name && !s.bundleStage.finished() {
		allowed, err := submissionAllowed(ctx, s.db, attempt.request)
		if err != nil || allowed {
			return err
		}
		return s.settle(ctx, attempt, nil, "disabled", now, ownsLease)
	}
	if exists {
		if observeErr != nil {
			return s.submissionError(ctx, attempt, observeErr, now, ownsLease)
		}
		if err := s.markJobCreated(ctx, attempt, now); err != nil || !job.Finished {
			return err
		}
	}
	result, err := s.ports.RunResult(ctx, attempt.request)
	if err != nil {
		return err
	}
	if result != nil {
		return s.settle(ctx, attempt, result, "", now, ownsLease)
	}
	if canSubmit {
		return s.submit(ctx, attempt, now, ownsLease)
	}
	return s.settle(ctx, attempt, nil, "no result", now, ownsLease)
}

func (s *Scheduler) submit(ctx context.Context, attempt attemptRow, now time.Time, ownsLease func() error) error {
	request := attempt.request
	if buildKind(request.Kind) || request.Kind == KindFetchProbe {
		allowed, err := submissionAllowed(ctx, s.db, request)
		if err != nil {
			return err
		}
		if !allowed {
			return s.settle(ctx, attempt, nil, "disabled", now, ownsLease)
		}
	}
	if open, err := submissionPending(ctx, s.db, request.Name); err != nil || !open {
		return err
	}
	if request.Kind == KindFetchProbe && request.Target == "" {
		probe, err := s.ports.PrepareProbe(ctx, request)
		if err != nil {
			return s.submissionError(ctx, attempt, err, now, ownsLease)
		}
		if !commitPattern.MatchString(probe.Target) || probe.ComputeClass == "" || probe.ExpectedCluster == "" {
			err := fmt.Errorf("%w: fetch probe needs a full commit, pinned compute class and expected cluster", ErrJobRefused)
			return s.submissionError(ctx, attempt, err, now, ownsLease)
		}
		open, allowed, err := s.sealProbe(ctx, &attempt, probe)
		if err != nil || !open {
			return err
		}
		if !allowed {
			return s.settle(ctx, attempt, nil, "disabled", now, ownsLease)
		}
		request = attempt.request
	}
	if request.Bundle != nil {
		ready, err := s.stageBundleIfNeeded(ctx, attempt, now, ownsLease)
		if err != nil || !ready {
			return err
		}
		allowed, err := submissionAllowed(ctx, s.db, request)
		if err != nil {
			return err
		}
		if !allowed {
			return s.settle(ctx, attempt, nil, "disabled", now, ownsLease)
		}
		if open, err := submissionPending(ctx, s.db, request.Name); err != nil || !open {
			return err
		}
	}
	if err := s.ports.CreateJob(ctx, request, ownsLease); err != nil {
		return s.submissionError(ctx, attempt, err, now, ownsLease)
	}
	return s.markJobCreated(ctx, attempt, now)
}

func submissionPending(ctx context.Context, db queries, name string) (bool, error) {
	var open bool
	err := db.QueryRow(ctx, `select exists (
		select 1 from codegraph_attempts a join codegraph_runs r using (run_id)
		where a.job_name = $1 and a.finished_at is null and a.job_created_at is null and r.state = 'open')`, name).Scan(&open)
	return open, err
}

func submissionAllowed(ctx context.Context, db queries, request JobRequest) (bool, error) {
	if request.Kind == KindFetchProbe && !request.Test {
		return false, nil
	}
	var allowed bool
	err := db.QueryRow(ctx, `
		select s.enabled and s.default_branch = $3 and e.state in ('preparing','active') and e.version = $4
		from codegraph_chains c join codegraph_sources s using (test, repo)
		join codegraph_engines e on (c.test, c.engine_hash) = (e.test, e.hash)
		where c.test = $1 and c.chain_id = $2 and s.repo = $5`, request.Test, request.ChainID, request.Source.DefaultBranch, request.Engine.Version, request.Source.Repo).Scan(&allowed)
	return allowed, err
}

func (s *Scheduler) sealProbe(ctx context.Context, attempt *attemptRow, probe JobRequest) (open, allowed bool, err error) {
	err = writeTenant(ctx, s.db, true, func(tx pgx.Tx) error {
		var request JobRequest
		err := tx.QueryRow(ctx, `
			select request from codegraph_attempts
			where job_name = $1 and finished_at is null and job_created_at is null
			for update`, attempt.request.Name).Scan(&request)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		open = true
		allowed, err = submissionAllowed(ctx, tx, request)
		if err != nil || !allowed {
			return err
		}
		if request.Target == "" {
			request.Target = probe.Target
			request.ComputeClass = probe.ComputeClass
			request.ExpectedCluster = probe.ExpectedCluster
			if s.bundles != nil {
				if err := request.setSourceBundle(s.bundles.BundleBucket(request)); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `update codegraph_attempts set request = $2 where job_name = $1`, request.Name, request); err != nil {
				return err
			}
		}
		attempt.request = request
		return nil
	})
	return open, allowed, err
}

func (s *Scheduler) submissionError(ctx context.Context, attempt attemptRow, err error, now time.Time, ownsLease func() error) error {
	if errors.Is(err, ErrJobRefused) {
		return errors.Join(err, s.settle(ctx, attempt, &Result{Reason: err.Error()}, "refused", now, ownsLease))
	}
	return err
}

func (s *Scheduler) markJobCreated(ctx context.Context, attempt attemptRow, now time.Time) error {
	if attempt.jobCreated != nil {
		return nil
	}
	return duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update codegraph_attempts set job_created_at = $2 where job_name = $1 and job_created_at is null and finished_at is null`, attempt.request.Name, now)
		return err
	})
}
