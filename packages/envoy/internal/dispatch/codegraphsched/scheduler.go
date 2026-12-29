package codegraphsched

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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

// TickOwned reconciles work using the watched lease context and checks the exact owner before external writes.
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
	chains, err := readChains(ctx, s.db, `where s.enabled and not s.authorization_only and e.state in ('preparing', 'active') and (not $1 or c.test)`, s.testOnly)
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
		needsRepair := behind(state, head)
		if chain.indexesInitializedAt == nil && chain.lastSequence == 0 {
			indexesPresent := readErr == nil && state[0].Readable && state[1].Readable && len(missingIndexRegions(state)) == 0
			needsRepair = indexesPresent || (needsRepair && chain.lastError != indexInitializationFailed)
		}
		if !needsRepair || chain.dueVersion != chain.coveredVersion {
			continue
		}
		err = writeTenant(ctx, s.db, chain.Source.Test, func(tx pgx.Tx) error {
			if held, err := jobHeld(ctx, tx, chain.Source.Test, chain.ID, KindUpdate, s.now()); err != nil || held {
				return err
			}
			_, err := tx.Exec(ctx, `
				update codegraph_chains c set due_version = c.due_version + 1
				from codegraph_sources s, codegraph_engines e
				where (c.test, c.repository_id) = (s.test, s.repository_id) and (c.test, c.engine_hash) = (e.test, e.hash)
				and c.test = $1 and c.chain_id = $2 and c.due_version = $3 and c.last_run_sequence = $4
				and s.enabled and not s.authorization_only and s.default_branch = $5 and s.repo = $8 and e.state in ('preparing', 'active')
				and not exists (select 1 from codegraph_runs r where r.test = $1 and r.work_key = $6
				                and r.state = 'open' and r.request->>'Target' = $7)`,
				chain.Source.Test, chain.ID, chain.dueVersion, chain.lastSequence, chain.Source.DefaultBranch, buildKey(chain.ID), head, chain.Source.Repo)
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

const seedReceiptUnjoined = "seed-receipt-unjoined"

var indexRegions = [...]string{"us-west1", "us-central1"}

func checkSeedReceiptJoins(receipts SeedReceipts, state [2]BucketState) error {
	var errs []error
	for i, region := range indexRegions {
		for receipt, generation := range receipts[i] {
			own, other := state[i].RunSequences[generation], state[1-i].RunSequences[generation]
			switch {
			case own == 0:
				errs = append(errs, fmt.Errorf("%s: %s names generation %s with no listed or retired index entry in %s", seedReceiptUnjoined, receipt, generation, region))
			case other > 0 && own != other:
				errs = append(errs, fmt.Errorf("%s: %s names generation %s with conflicting index sequences %d in %s and %d in the other region", seedReceiptUnjoined, receipt, generation, own, region, other))
			}
		}
	}
	return errors.Join(errs...)
}

func missingIndexRegions(state [2]BucketState) []string {
	var missing []string
	for i, region := range indexRegions {
		if state[i].IndexMissing {
			missing = append(missing, region)
		}
	}
	return missing
}

func indexInventoryError(chainID string, state [2]BucketState, readErr error) error {
	for i, region := range indexRegions {
		if !state[i].Readable {
			readErr = errors.Join(readErr, fmt.Errorf("%s: index unreadable", region))
		}
	}
	if readErr == nil {
		return nil
	}
	return fmt.Errorf("chain %s: UNKNOWN: regional index inventory incomplete: %w", chainID, readErr)
}

func regionalSequenceFloor(state [2]BucketState) int64 {
	var floor int64
	for _, bucket := range state {
		floor = max(floor, bucket.HighestRunSequence)
		if bucket.Newest != nil {
			floor = max(floor, bucket.Newest.RunSequence)
		}
	}
	return floor
}

func nextRunSequence(lastSequence, sequenceFloor int64) (int64, error) {
	current := max(lastSequence, sequenceFloor)
	if current == math.MaxInt64 {
		return 0, errors.New("UNKNOWN: CodeGraph run sequence exhausted")
	}
	return current + 1, nil
}

func (s *Scheduler) readSeedIndexInventory(ctx context.Context, chain Chain, before [2]BucketState) ([2]BucketState, SeedReceipts, error) {
	receipts, err := s.ports.ReadSeedReceipts(ctx, chain)
	if err != nil {
		return before, receipts, fmt.Errorf("chain %s: UNKNOWN: read seed receipts: %w", chain.ID, err)
	}
	if receipts[0] == nil || receipts[1] == nil {
		return before, receipts, fmt.Errorf("chain %s: UNKNOWN: seed receipt inventory incomplete", chain.ID)
	}
	state, err := s.ports.ReadState(ctx, chain)
	for i, region := range indexRegions {
		if !state[i].Readable || (state[i].IndexMissing && !before[i].IndexMissing) {
			err = errors.Join(err, fmt.Errorf("%s: index became unreadable or missing", region))
		}
	}
	if err != nil {
		return state, receipts, fmt.Errorf("chain %s: UNKNOWN: recheck regional indexes after seed receipt scan: %w", chain.ID, err)
	}
	return state, receipts, nil
}

func (s *Scheduler) prepareChainIndexes(ctx context.Context, snapshot chainState, state [2]BucketState, readErr error, now time.Time) ([2]BucketState, bool, error) {
	if err := indexInventoryError(snapshot.ID, state, readErr); err != nil {
		return state, false, err
	}
	missing := missingIndexRegions(state)
	if len(missing) > 0 && (snapshot.indexesInitializedAt != nil || snapshot.lastSequence > 0) {
		return state, false, fmt.Errorf("chain %s: UNKNOWN: initialized regional index missing in %v", snapshot.ID, missing)
	}
	state, receipts, err := s.readSeedIndexInventory(ctx, snapshot.Chain, state)
	if err != nil {
		return state, false, err
	}
	missing = missingIndexRegions(state)
	unjoined := checkSeedReceiptJoins(receipts, state)
	if snapshot.indexesInitializedAt != nil && snapshot.lastSequence > 0 && unjoined != nil {
		return state, false, fmt.Errorf("chain %s: UNKNOWN: %w", snapshot.ID, unjoined)
	}
	if len(missing) > 0 && unjoined != nil {
		return state, false, errors.Join(fmt.Errorf("chain %s: UNKNOWN: regional index missing in %v", snapshot.ID, missing), unjoined)
	}
	if len(missing) == 0 && unjoined == nil {
		return state, true, nil
	}
	err = duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, snapshot.Source.Test); err != nil {
			return err
		}
		chain, err := readChain(tx.QueryRow(ctx, selectChains+` where c.test = $1 and c.chain_id = $2 and `+noCurrentBuild+` and `+noCurrentIndexInitializer,
			snapshot.Source.Test, snapshot.ID))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || !chain.accepts(snapshot.request(KindInitializeIndex)) || chain.coveredVersion >= snapshot.dueVersion {
			return err
		}
		if chain.lastError == indexInitializationFailed {
			if unjoined != nil {
				return nil
			}
			return fmt.Errorf("chain %s: UNKNOWN: initializer exhausted with regional index missing in %v", chain.ID, missing)
		}
		if unjoined != nil {
			_, err := tx.Exec(ctx, `update codegraph_chains set last_error = $3, state = 'failing' where test = $1 and chain_id = $2`,
				chain.Source.Test, chain.ID, seedReceiptUnjoined)
			return err
		}
		if chain.indexesInitializedAt != nil || chain.lastSequence > 0 {
			return fmt.Errorf("chain %s: UNKNOWN: initialized regional index missing in %v", chain.ID, missing)
		}
		var awaitingReadback bool
		if err := tx.QueryRow(ctx, `select exists (
			select 1 from codegraph_runs r join codegraph_attempts a using (run_id)
			where r.test = $1 and r.chain_id = $2 and r.kind = 'initialize-index'
			  and r.request->'Source'->>'repo' = $3 and a.outcome = $4 and a.result is not null
		)`, chain.Source.Test, chain.ID, chain.Source.Repo, initializerReadbackPending).Scan(&awaitingReadback); err != nil {
			return err
		}
		if awaitingReadback {
			return fmt.Errorf("chain %s: UNKNOWN: awaiting initializer index readback in %v", chain.ID, missing)
		}
		if held, err := jobHeld(ctx, tx, chain.Source.Test, chain.ID, KindInitializeIndex, s.now()); err != nil || held {
			return err
		}
		_, err = enqueueAuxiliary(ctx, tx, chain.request(KindInitializeIndex), "initialize-index:"+chain.ID, now)
		return err
	})
	return state, false, errors.Join(unjoined, err)
}

func (s *Scheduler) startDue(ctx context.Context, now time.Time) error {
	chains, err := readChains(ctx, s.db, `where s.enabled and not s.authorization_only and e.state in ('preparing', 'active') and (not $1 or c.test)
		and c.due_version > c.covered_version and `+noCurrentBuild+` and `+noCurrentIndexInitializer, s.testOnly)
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
		state, initialized, err := s.prepareChainIndexes(ctx, snapshot, state, readErr, now)
		if err != nil {
			errs = append(errs, err)
		}
		if !initialized {
			continue
		}
		kind, predecessor := KindFull, ""
		if entry := bestPredecessor(state); entry != nil {
			kind, predecessor = KindUpdate, entry.Generation
		}
		sequenceFloor := regionalSequenceFloor(state)
		err = duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
			if err := lockTenant(ctx, tx, snapshot.Source.Test); err != nil {
				return err
			}
			chain, err := readChain(tx.QueryRow(ctx, selectChains+` where c.test = $1 and c.chain_id = $2 and `+noCurrentBuild+` and `+noCurrentIndexInitializer,
				snapshot.Source.Test, snapshot.ID))
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil || !chain.accepts(snapshot.request(kind)) || chain.coveredVersion >= snapshot.dueVersion {
				return err
			}
			if held, err := jobHeld(ctx, tx, chain.Source.Test, chain.ID, kind, s.now()); err != nil || held {
				return err
			}
			sequence, err := nextRunSequence(chain.lastSequence, sequenceFloor)
			if err != nil {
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
			request.RunSequence = sequence
			if request.Test {
				fault, err := sourceFault(ctx, tx, request.Source.RepositoryID)
				if err != nil {
					return err
				}
				if fault.Kind != "" && (fault.Until == nil || !now.Before(*fault.Until)) {
					if fault.Until == nil {
						request.Fault = fault
					}
					if _, err := tx.Exec(ctx, `update codegraph_sources set fault = null where test and repository_id = $1`, request.Source.RepositoryID); err != nil {
						return err
					}
				}
			}
			if _, err := insertRun(ctx, tx, request, buildKey(chain.ID), now); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `update codegraph_chains
				set covered_version = $3, last_run_sequence = $4, indexes_initialized_at = coalesce(indexes_initialized_at, $5),
				    state = case when last_error in ($6, $7) then 'ready' else state end,
				    last_error = case when last_error in ($6, $7) then '' else last_error end
				where test = $1 and chain_id = $2`,
				request.Test, request.ChainID, snapshot.dueVersion, request.RunSequence, now, seedReceiptUnjoined, indexInitializationFailed)
			return err
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("start chain %s: %w", snapshot.ID, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Scheduler) reconcile(ctx context.Context, attempt attemptRow, listed bool, now time.Time, ownsLease func() error) error {
	if attempt.request.JobMismatch != nil {
		return s.resolveJobMismatch(ctx, attempt, now, ownsLease)
	}
	if attempt.request.HasUnboundSourceBundle() {
		return s.settleBundleFailure(ctx, attempt, ErrSourceBundleInvalid, now, ownsLease)
	}
	if attempt.pendingResult != nil {
		outcome := ""
		if attempt.request.Kind == KindInitializeIndex {
			outcome = initializerReadbackPending
		}
		return s.settle(ctx, attempt, attempt.pendingResult, outcome, now, ownsLease)
	}
	job, observeErr := s.ports.AdoptJob(ctx, attempt.request, ownsLease)
	var mismatch *JobSpecMismatch
	if errors.As(observeErr, &mismatch) {
		return s.recordJobMismatch(ctx, attempt, mismatch, now, ownsLease)
	}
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
	if !exists {
		if canSubmit {
			return s.submit(ctx, attempt, now, ownsLease)
		}
		if attempt.jobCreated == nil && attempt.createStarted != nil && now.Before(attempt.createStarted.Add(uncreatedLimit)) {
			return nil
		}
		if attempt.request.Kind == KindInitializeIndex && attempt.request.JobUID != "" && len(attempt.request.JobManifest) != 0 {
			return s.settleReceipt(ctx, attempt, now, ownsLease)
		}
		return s.settle(ctx, attempt, nil, "no result", now, ownsLease)
	}
	if observeErr != nil {
		return s.submissionError(ctx, attempt, observeErr, now, ownsLease)
	}
	if err := verifyJobUID(attempt.request, job.UID); err != nil {
		return s.submissionError(ctx, attempt, err, now, ownsLease)
	}
	if marked, err := s.markJobCreated(ctx, attempt, job, now, ownsLease); err != nil || !marked || !job.Finished {
		return err
	}
	if len(attempt.request.JobManifest) == 0 {
		return nil
	}
	attempt.request.JobUID = job.UID
	attempt.jobTerminalObserved = true
	return s.settleReceipt(ctx, attempt, now, ownsLease)
}

func (s *Scheduler) settleReceipt(ctx context.Context, attempt attemptRow, now time.Time, ownsLease func() error) error {
	result, err := s.ports.RunResult(ctx, attempt.request)
	if err != nil {
		return err
	}
	if result != nil {
		outcome := attemptOutcome(attempt.request, result)
		if attempt.request.Kind == KindInitializeIndex && initializerNeedsReadback(result) {
			outcome = initializerReadbackPending
		}
		if outcome == initializerReadbackPending || updateFallback(attempt.request.Kind, outcome) {
			recorded, err := s.recordPendingResult(ctx, attempt, result, outcome, ownsLease)
			if err != nil || !recorded {
				return err
			}
		}
		return s.settle(ctx, attempt, result, outcome, now, ownsLease)
	}
	return s.settle(ctx, attempt, nil, "no result", now, ownsLease)
}

func (s *Scheduler) submit(ctx context.Context, attempt attemptRow, now time.Time, ownsLease func() error) error {
	request := attempt.request
	if buildKind(request.Kind) || request.Kind == KindFetchProbe || request.Kind == KindInitializeIndex {
		allowed, err := submissionAllowed(ctx, s.db, request)
		if err != nil {
			return err
		}
		if !allowed {
			if attempt.jobCreated == nil && attempt.createStarted != nil && now.Before(attempt.createStarted.Add(uncreatedLimit)) {
				return nil
			}
			return s.settle(ctx, attempt, nil, "disabled", now, ownsLease)
		}
	}
	if held, err := jobHeld(ctx, s.db, request.Test, request.ChainID, request.Kind, s.now()); err != nil || held {
		return err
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
		ready, err := s.stageBundleIfNeeded(ctx, &attempt, now, ownsLease)
		if err != nil || !ready {
			return err
		}
		request = attempt.request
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
	if len(request.JobManifest) == 0 {
		open, err := s.sealJobManifest(ctx, &attempt, ownsLease)
		if err != nil {
			return s.submissionError(ctx, attempt, err, now, ownsLease)
		}
		if !open {
			return nil
		}
		request = attempt.request
	}
	job, err := s.ports.CreateJob(ctx, request, s.permitWriter(ctx, request, ownsLease))
	if errors.Is(err, errWriterDeferred) {
		return nil
	}
	if err != nil {
		return s.submissionError(ctx, attempt, err, now, ownsLease)
	}
	if err := verifyJobUID(request, job.UID); err != nil {
		return s.submissionError(ctx, attempt, err, now, ownsLease)
	}
	_, err = s.markJobCreated(ctx, attempt, job, now, ownsLease)
	return err
}

func submissionPending(ctx context.Context, db queries, name string) (bool, error) {
	var open bool
	err := db.QueryRow(ctx, `select exists (
		select 1 from codegraph_attempts a join codegraph_runs r using (run_id)
		where a.job_name = $1 and a.finished_at is null and a.job_created_at is null
		and not (a.request ? 'JobMismatch') and r.state = 'open')`, name).Scan(&open)
	return open, err
}

func submissionAllowed(ctx context.Context, db queries, request JobRequest) (bool, error) {
	if request.Kind == KindFetchProbe && !request.Test {
		return false, nil
	}
	var allowed bool
	err := db.QueryRow(ctx, `select exists (
		select 1 from codegraph_chains c join codegraph_sources s using (test, repository_id)
		join codegraph_engines e on (e.test, e.hash) = (c.test, c.engine_hash)
		where c.test = $1 and c.chain_id = $2 and s.default_branch = $3 and e.version = $4 and s.repo = $5
		and s.repository_id = $6 and e.hash = $7 and s.enabled and not s.authorization_only and e.state in ('preparing','active')
		and (not $8 or (c.indexes_initialized_at is null and c.last_run_sequence = 0)))`,
		request.Test, request.ChainID, request.Source.DefaultBranch, request.Engine.Version, request.Source.Repo,
		request.Source.RepositoryID, request.Engine.Hash, request.Kind == KindInitializeIndex).Scan(&allowed)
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
	var mismatch *JobSpecMismatch
	if errors.As(err, &mismatch) {
		return s.recordJobMismatch(ctx, attempt, mismatch, now, ownsLease)
	}
	if errors.Is(err, ErrJobRefused) {
		return errors.Join(err, s.settle(ctx, attempt, &Result{Reason: err.Error()}, "refused", now, ownsLease))
	}
	return err
}

func verifyJobUID(request JobRequest, uid string) error {
	if uid == "" {
		return fmt.Errorf("manager returned Job %s without a UID", request.Name)
	}
	if request.JobUID != "" && request.JobUID != uid {
		return fmt.Errorf("%w: Job %s has UID %q, expected %q", ErrJobRefused, request.Name, uid, request.JobUID)
	}
	return nil
}

func (s *Scheduler) jobManifest(request JobRequest) (json.RawMessage, error) {
	if len(request.JobManifest) > 0 {
		return request.JobManifest, nil
	}
	manifest, err := s.ports.RenderJob(request)
	if err != nil {
		return nil, err
	}
	manifest = bytes.TrimSpace(manifest)
	if len(manifest) == 0 || manifest[0] != '{' || !json.Valid(manifest) {
		return nil, fmt.Errorf("rendered Job %s has an invalid manifest", request.Name)
	}
	return manifest, nil
}

func (s *Scheduler) sealJobManifest(ctx context.Context, attempt *attemptRow, ownsLease func() error) (bool, error) {
	request := attempt.request
	manifest, err := s.jobManifest(request)
	if err != nil {
		return false, err
	}
	seal := struct {
		JobManifest             json.RawMessage
		JobNormalizationVersion int
		BundleEvidence          *BundleEvidence `json:",omitempty"`
	}{
		JobManifest:             manifest,
		JobNormalizationVersion: JobNormalizationVersion,
		BundleEvidence:          request.BundleEvidence,
	}
	if err := ownsLease(); err != nil {
		return false, err
	}
	err = duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			update codegraph_attempts a
			set request = case when a.request ? 'JobManifest' then a.request else a.request || $2::jsonb end
			from codegraph_runs r
			where a.job_name = $1 and a.run_id = r.run_id and r.state = 'open'
			  and a.finished_at is null and a.job_created_at is null and not (a.request ? 'JobMismatch')
			returning a.request`, request.Name, seal).Scan(&request)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	attempt.request = request
	return true, nil
}

func (s *Scheduler) markJobCreated(ctx context.Context, attempt attemptRow, job Job, now time.Time, ownsLease func() error) (bool, error) {
	request := attempt.request
	if attempt.jobCreated != nil && request.JobUID != "" && len(request.JobManifest) > 0 {
		return true, nil
	}
	manifest, err := s.jobManifest(request)
	if err != nil {
		return false, err
	}
	if err := ownsLease(); err != nil {
		return false, err
	}
	marked := false
	err = duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			update codegraph_attempts a set job_created_at = coalesce(a.job_created_at, $2),
				request = jsonb_set(jsonb_set(a.request, '{JobManifest}', coalesce(a.request->'JobManifest', $4::jsonb)),
				                    '{JobUID}', to_jsonb($3::text))
			from codegraph_runs r
			where a.job_name = $1 and a.run_id = r.run_id and r.state = 'open' and a.finished_at is null
			  and (a.request->>'JobUID' is null or a.request->>'JobUID' = $3) and not (a.request ? 'JobMismatch')`,
			request.Name, now, job.UID, manifest)
		marked = tag.RowsAffected() > 0
		return err
	})
	return marked && err == nil, err
}

func (s *Scheduler) recordJobMismatch(ctx context.Context, attempt attemptRow, mismatch *JobSpecMismatch, now time.Time, ownsLease func() error) error {
	request := attempt.request
	if err := verifyJobUID(request, mismatch.UID); err != nil {
		return s.submissionError(ctx, attempt, err, now, ownsLease)
	}
	manifest, err := s.jobManifest(request)
	if err != nil {
		return errors.Join(mismatch, err)
	}
	if err := ownsLease(); err != nil {
		return errors.Join(mismatch, err)
	}
	err = duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			update codegraph_attempts a
			set request = jsonb_set(jsonb_set(jsonb_set(a.request, '{JobManifest}', coalesce(a.request->'JobManifest', $2::jsonb)),
			                                  '{JobUID}', to_jsonb($4::text)), '{JobMismatch}', $3::jsonb)
			from codegraph_runs r
			where a.job_name = $1 and a.run_id = r.run_id and r.state = 'open' and a.finished_at is null
			  and (a.request->>'JobUID' is null or a.request->>'JobUID' = $4) and not (a.request ? 'JobMismatch')
			returning a.request`, request.Name, manifest, mismatch, mismatch.UID).Scan(&request)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return mismatch
	}
	if err != nil {
		return errors.Join(mismatch, err)
	}
	attempt.request = request
	return errors.Join(mismatch, s.resolveJobMismatch(ctx, attempt, now, ownsLease))
}

func (s *Scheduler) resolveJobMismatch(ctx context.Context, attempt attemptRow, now time.Time, ownsLease func() error) error {
	request := attempt.request
	mismatch := request.JobMismatch
	if !s.cancelBundleStage(request.Name) {
		return nil
	}
	if err := verifyJobUID(request, mismatch.UID); err != nil {
		return err
	}
	if err := s.ports.DeleteMismatchedJob(ctx, request, ownsLease); err != nil {
		return err
	}
	return s.settle(ctx, attempt, &Result{Reason: mismatch.Error()}, jobSpecMismatchOutcome, now, ownsLease)
}
