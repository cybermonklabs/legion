package codegraphsched

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/codegraphbases"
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

// TickOwned is the role's pass at its start and at each wake (DueChannel): it reconciles work,
// reads the committed due chains and starts their runs, using the watched lease context and
// checking the exact owner before external writes. The role reads due chains only here: a push, a
// gap or the role's own events wake it, and no timer reads them (ruling 213).
func (s *Scheduler) TickOwned(ctx context.Context, checkOwner func(context.Context) error) error {
	return s.pass(ctx, checkOwner, true)
}

// ReconcileOwned is the role's timed pass between wakes: it observes open attempts, retries and
// maintenance, and reads no due chain.
func (s *Scheduler) ReconcileOwned(ctx context.Context, checkOwner func(context.Context) error) error {
	return s.pass(ctx, checkOwner, false)
}

func (s *Scheduler) pass(ctx context.Context, checkOwner func(context.Context) error, due bool) error {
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
	return errors.Join(s.tick(ctx, ownsLease, due), s.sweepSourceBundles(ctx, s.now().UTC()), s.refreshFailures(ctx))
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

func (s *Scheduler) tick(ctx context.Context, ownsLease func() error, due bool) error {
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
	if due {
		errs = append(errs, s.startDue(ctx, now))
	}
	errs = append(errs, s.scheduleMaintenance(ctx, now, ownsLease))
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
		if chain.lastError == sequenceHistoryLost {
			continue
		}
		head, err := s.ports.Head(ctx, chain.Source)
		if err != nil || !commitPattern.MatchString(head) {
			errs = append(errs, invalidHead(chain.Source, head, err))
			continue
		}
		state, readErr := s.ports.ReadState(ctx, chain.Chain)
		if err := s.checkIndexState(ctx, chain.Chain, &state, &readErr); err != nil {
			errs = append(errs, err, readErr)
			continue
		}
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
				and s.enabled and not s.authorization_only and s.default_branch = $5 and s.repo = $6 and e.state in ('preparing', 'active')
				and c.last_error <> $8
				and not exists (select 1 from codegraph_runs r where `+eligibleOpenBuild+` and r.request->>'Target' = $7)`,
				chain.Source.Test, chain.ID, chain.dueVersion, chain.lastSequence, chain.Source.DefaultBranch, chain.Source.Repo, head, sequenceHistoryLost)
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
const sequenceHistoryLost = "sequence-history-lost"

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

func establishedIndexError(chainID string, state [2]BucketState, readErr error) error {
	if missing := missingIndexRegions(state); len(missing) > 0 {
		return errors.Join(fmt.Errorf("chain %s: UNKNOWN: initialized regional index missing in %v", chainID, missing), readErr)
	}
	if !state[0].Readable && !state[1].Readable {
		return indexInventoryError(chainID, state, readErr)
	}
	return nil
}

func (s *Scheduler) requireInitializerIndexReadback(ctx context.Context, chain Chain, request JobRequest) error {
	chain.InitializerReadback = &request
	_, err := s.readInitializerIndexes(ctx, chain)
	return err
}

func (s *Scheduler) readInitializerIndexes(ctx context.Context, chain Chain) ([2]BucketState, error) {
	state, err := s.ports.ReadState(ctx, chain)
	historyErr := s.checkIndexState(ctx, chain, &state, &err)
	err = errors.Join(historyErr, indexInventoryError(chain.ID, state, err))
	if missing := missingIndexRegions(state); len(missing) > 0 {
		err = errors.Join(err, fmt.Errorf("chain %s: UNKNOWN: awaiting initializer index readback in %v", chain.ID, missing))
	}
	return state, err
}

func (s *Scheduler) readInitializerInventory(ctx context.Context, chain Chain, request JobRequest, freshReceipt bool) ([2]BucketState, SeedReceipts, error) {
	chain.InitializerReadback = &request
	chain.InitializerReceiptReadback = freshReceipt
	receipts, seedErr := s.readSeedReceipts(ctx, chain)
	state, readErr := s.readInitializerIndexes(ctx, chain)
	if err := errors.Join(seedErr, readErr); err != nil {
		return state, receipts, err
	}
	return state, receipts, checkSeedReceiptJoins(receipts, state)
}

func verifyInitializerReceipt(chainID string, state [2]BucketState, receipt attemptResult, freshReceipt bool) error {
	if receipt.Result == nil {
		return fmt.Errorf("chain %s: UNKNOWN: initializer result missing", chainID)
	}
	digests := receipt.InitializerIndexDigests
	if freshReceipt {
		var err error
		digests, err = initializerReceiptDigests(receipt.Result)
		if err != nil {
			return fmt.Errorf("chain %s: %w", chainID, err)
		}
		if len(digests) != len(indexRegions) {
			return fmt.Errorf("chain %s: UNKNOWN: initializer receipts did not verify both regional indexes", chainID)
		}
	}
	for i, region := range indexRegions {
		current, err := initializerIndexDigest(state[i].Index)
		if err != nil {
			return fmt.Errorf("chain %s: UNKNOWN: %s initializer readback: %w", chainID, region, err)
		}
		if prior := digests[region]; prior != "" && prior != current {
			return fmt.Errorf("chain %s: UNKNOWN: %s initializer index changed after receipt verification", chainID, region)
		}
	}
	return nil
}

func initializerReceiptDigests(result *Result) (map[string]string, error) {
	digests := make(map[string]string, len(indexRegions))
	for _, region := range indexRegions {
		bucket := result.Buckets[region]
		if bucket.Result != "ok" {
			continue
		}
		digest, err := initializerIndexDigest(bucket.ObservedIndex)
		if err != nil {
			return nil, fmt.Errorf("UNKNOWN: %s initializer receipt: %w", region, err)
		}
		digests[region] = digest
	}
	return digests, nil
}

func initializerIndexDigest(index *IndexObservation) (string, error) {
	if index == nil || index.Bucket == "" || index.ConflictingSequences {
		return "", errors.New("missing or conflicting index observation")
	}
	history := struct {
		Bucket               string
		Entries              []codegraphbases.Entry        `json:",omitempty"`
		Retired              []codegraphbases.RetiredEntry `json:",omitempty"`
		ConflictingSequences bool
	}{index.Bucket, index.Entries, index.Retired, index.ConflictingSequences}
	data, err := json.Marshal(history)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

func historicalInitializerReadbacks(ctx context.Context, db queries, chain Chain) ([]JobRequest, error) {
	rows, err := db.Query(ctx, `select a.job_name, a.request
		from codegraph_runs r join codegraph_attempts a using (run_id)
		where r.test = $1 and r.chain_id = $2 and r.kind = 'initialize-index'
		  and a.request->'Source'->>'repo' = $3 and a.request->'Source'->'repositoryId' = to_jsonb($4::bigint)
		  and a.finished_at is not null and a.outcome = $5 and a.result is not null`,
		chain.Source.Test, chain.ID, chain.Source.Repo, chain.Source.RepositoryID, initializerReadbackPending)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (JobRequest, error) {
		var name string
		var request JobRequest
		if err := row.Scan(&name, &request); err != nil {
			return JobRequest{}, err
		}
		if request.Name != name {
			return JobRequest{}, fmt.Errorf("UNKNOWN: historical initializer row %s names another Job", name)
		}
		return request, nil
	})
}

func bucketSequence(bucket BucketState) int64 {
	if bucket.IndexMissing {
		return 0
	}
	if bucket.Readable && bucket.Newest != nil {
		return max(bucket.HighestRunSequence, bucket.Newest.RunSequence)
	}
	return bucket.HighestRunSequence
}

func nextRunSequence(lastSequence int64) (int64, error) {
	if lastSequence == math.MaxInt64 {
		return 0, errors.New("UNKNOWN: CodeGraph run sequence exhausted")
	}
	return lastSequence + 1, nil
}

func (s *Scheduler) readSeedReceipts(ctx context.Context, chain Chain) (SeedReceipts, error) {
	receipts, err := s.ports.ReadSeedReceipts(ctx, chain)
	if err != nil {
		return receipts, fmt.Errorf("chain %s: UNKNOWN: read seed receipts: %w", chain.ID, err)
	}
	if receipts[0] == nil || receipts[1] == nil {
		return receipts, fmt.Errorf("chain %s: UNKNOWN: seed receipt inventory incomplete", chain.ID)
	}
	return receipts, nil
}

func (s *Scheduler) readSeedIndexInventory(ctx context.Context, chain Chain, before [2]BucketState) ([2]BucketState, SeedReceipts, error) {
	receipts, err := s.readSeedReceipts(ctx, chain)
	if err != nil {
		return before, receipts, err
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

func recordIndexBootstrap(ctx context.Context, tx pgx.Tx, chain chainState, state [2]BucketState, now time.Time) error {
	floor := chain.lastSequence
	if chain.needsIndexBootstrap {
		for i, region := range indexRegions {
			sequence := bucketSequence(state[i])
			if err := saveIndexWatermark(ctx, tx, chain.Chain, region, state[i].Index, sequence); err != nil {
				return fmt.Errorf("save %s bootstrap watermark: %w", region, err)
			}
			floor = max(floor, sequence)
		}
	}
	_, err := tx.Exec(ctx, `update codegraph_chains
		set indexes_initialized_at = coalesce(indexes_initialized_at, $3), last_run_sequence = $4
		where test = $1 and chain_id = $2`, chain.Source.Test, chain.ID, now, floor)
	return err
}

func (s *Scheduler) prepareChainIndexes(ctx context.Context, snapshot chainState, state [2]BucketState, readErr error, now time.Time) (bool, error) {
	if err := indexInventoryError(snapshot.ID, state, readErr); err != nil {
		return false, err
	}
	missing := missingIndexRegions(state)
	if len(missing) > 0 && snapshot.indexesInitializedAt != nil {
		return false, fmt.Errorf("chain %s: UNKNOWN: initialized regional index missing in %v", snapshot.ID, missing)
	}
	state, receipts, err := s.readSeedIndexInventory(ctx, snapshot.Chain, state)
	if err != nil {
		return false, err
	}
	missing = missingIndexRegions(state)
	unjoined := checkSeedReceiptJoins(receipts, state)
	if len(missing) > 0 && unjoined != nil {
		return false, errors.Join(fmt.Errorf("chain %s: UNKNOWN: regional index missing in %v", snapshot.ID, missing), unjoined)
	}
	var ready bool
	err = duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, snapshot.Source.Test); err != nil {
			return err
		}
		chain, err := readChain(tx.QueryRow(ctx, selectChains+` where c.test = $1 and c.chain_id = $2 and `+noOpenBuild+` and `+noCurrentIndexInitializer,
			snapshot.Source.Test, snapshot.ID))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || !chain.accepts(snapshot.request(KindInitializeIndex)) || chain.coveredVersion >= snapshot.dueVersion ||
			!chain.needsIndexBootstrap || chain.lastError == sequenceHistoryLost {
			return err
		}
		if len(missing) == 0 && unjoined == nil {
			err := recordIndexBootstrap(ctx, tx, chain, state, now)
			ready = err == nil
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
		if chain.indexesInitializedAt != nil {
			return fmt.Errorf("chain %s: UNKNOWN: initialized regional index missing in %v", chain.ID, missing)
		}
		awaitingReadback, err := historicalInitializerReadbacks(ctx, tx, chain.Chain)
		if err != nil {
			return err
		}
		if len(awaitingReadback) != 0 {
			return fmt.Errorf("chain %s: UNKNOWN: awaiting initializer index readback in %v", chain.ID, missing)
		}
		if held, err := jobHeld(ctx, tx, chain.Source.Test, chain.ID, KindInitializeIndex, s.now()); err != nil || held {
			return err
		}
		_, err = enqueueAuxiliary(ctx, tx, chain.request(KindInitializeIndex), "initialize-index:"+chain.ID, now)
		return err
	})
	return ready && err == nil, errors.Join(unjoined, err)
}

// startDue starts a run for each due chain with no open build run. A due mark neither supersedes
// nor restarts an open run (ruling 213 item 1): the chain stays due, the open run builds its own
// target to its end, and its close wakes the role (endRun), so the next run fetches the tip again.
func (s *Scheduler) startDue(ctx context.Context, now time.Time) error {
	chains, err := readChains(ctx, s.db, `where s.enabled and not s.authorization_only and e.state in ('preparing', 'active') and (not $1 or c.test)
		and c.due_version > c.covered_version and `+noOpenBuild+` and `+noCurrentIndexInitializer, s.testOnly)
	if err != nil {
		return err
	}
	var errs []error
	for _, snapshot := range chains {
		if snapshot.lastError == sequenceHistoryLost {
			continue
		}
		state, readErr := s.ports.ReadState(ctx, snapshot.Chain)
		if snapshot.needsIndexBootstrap {
			initialized, err := s.prepareChainIndexes(ctx, snapshot, state, readErr, now)
			errs = append(errs, err)
			if !initialized {
				continue
			}
			state, readErr = s.ports.ReadState(ctx, snapshot.Chain)
		}
		historyErr := s.checkIndexState(ctx, snapshot.Chain, &state, &readErr)
		indexErr := establishedIndexError(snapshot.ID, state, readErr)
		if indexErr == nil {
			errs = append(errs, readErr)
		}
		if err := errors.Join(historyErr, indexErr); err != nil {
			errs = append(errs, err)
			continue
		}
		kind, predecessor := KindFull, ""
		if entry := bestPredecessor(state); entry != nil {
			kind, predecessor = KindUpdate, entry.Generation
		}
		// A run's target is the tip its first attempt's fetch finds (ruling 213), so the run starts
		// with no target.
		err := duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
			if err := lockTenant(ctx, tx, snapshot.Source.Test); err != nil {
				return err
			}
			chain, err := readChain(tx.QueryRow(ctx, selectChains+` where c.test = $1 and c.chain_id = $2 and `+noOpenBuild+` and `+noCurrentIndexInitializer,
				snapshot.Source.Test, snapshot.ID))
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil || !chain.accepts(snapshot.request(kind)) || chain.coveredVersion >= snapshot.dueVersion ||
				chain.lastError == sequenceHistoryLost || chain.needsIndexBootstrap {
				return err
			}
			if held, err := jobHeld(ctx, tx, chain.Source.Test, chain.ID, kind, s.now()); err != nil || held {
				return err
			}
			sequence, err := nextRunSequence(chain.lastSequence)
			if err != nil {
				return err
			}
			request := chain.request(kind)
			request.Predecessor = predecessor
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
				set covered_version = $3, last_run_sequence = $4,
				    state = case when last_error in ($5, $6) then 'ready' else state end,
				    last_error = case when last_error in ($5, $6) then '' else last_error end
				where test = $1 and chain_id = $2`,
				request.Test, request.ChainID, snapshot.dueVersion, request.RunSequence, seedReceiptUnjoined, indexInitializationFailed)
			return err
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("start chain %s: %w", snapshot.ID, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Scheduler) reconcile(ctx context.Context, attempt attemptRow, listed bool, now time.Time, ownsLease func() error) error {
	initializer := attempt.request.Kind == KindInitializeIndex
	trackTerminal := terminalMaintenanceKind(attempt.request.Kind)
	if attempt.request.JobMismatch != nil && !attempt.terminalVerified {
		return s.resolveJobMismatch(ctx, attempt, listed, now, ownsLease)
	}
	if attempt.request.HasUnboundSourceBundle() {
		return s.settleBundleFailure(ctx, attempt, ErrSourceBundleInvalid, now, ownsLease)
	}
	if trackTerminal && attempt.terminalVerified {
		return s.settleTerminalJob(ctx, attempt, now, ownsLease)
	}
	if !trackTerminal && attempt.pendingResult != nil {
		return s.settle(ctx, attempt, attempt.pendingResult.Result, "", now, ownsLease)
	}
	job, observeErr := s.ports.AdoptJob(ctx, attempt.request, ownsLease)
	var mismatch *JobSpecMismatch
	if errors.As(observeErr, &mismatch) {
		return s.recordJobMismatch(ctx, attempt, mismatch, listed, errors.Is(observeErr, ErrBuildJobReplaced), now, ownsLease)
	}
	exists := !errors.Is(observeErr, ErrJobMissing)
	if listed && !exists {
		// Reconcile on the next tick when both reads agree that the Job is gone.
		return nil
	}
	canSubmit := !exists && attempt.jobCreated == nil && attempt.request.JobUID == "" && now.Before(attempt.created.Add(uncreatedLimit))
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
		if trackTerminal && attempt.possiblyIssued() {
			if initializer && len(attempt.request.JobManifest) != 0 {
				chain, err := readChain(s.db.QueryRow(ctx, selectChains+` where c.test = $1 and c.chain_id = $2`, attempt.request.Test, attempt.request.ChainID))
				if err != nil {
					return err
				}
				if chain.Engine.State != Active && chain.Engine.State != Preparing {
					return unconfirmedJob(attempt.request)
				}
				return s.settleReceipt(ctx, attempt, now, ownsLease)
			}
			return unconfirmedJob(attempt.request)
		}
		if buildKind(attempt.request.Kind) {
			return s.settleReceipt(ctx, attempt, now, ownsLease)
		}
		return s.settle(ctx, attempt, nil, "no result", now, ownsLease)
	}
	if observeErr != nil {
		return s.submissionError(ctx, attempt, observeErr, now, ownsLease)
	}
	return s.observeJob(ctx, attempt, job, now, ownsLease)
}

func (s *Scheduler) observeJob(ctx context.Context, attempt attemptRow, job Job, now time.Time, ownsLease func() error) error {
	if err := verifyJobUID(attempt.request, job.UID); err != nil {
		return s.submissionError(ctx, attempt, err, now, ownsLease)
	}
	trackTerminal := terminalMaintenanceKind(attempt.request.Kind)
	if trackTerminal && len(attempt.request.JobManifest) == 0 {
		return unconfirmedJob(attempt.request)
	}
	if !job.Finished && attempt.jobCreated != nil && attempt.request.JobUID != "" {
		return nil
	}
	marked, err := s.recordJobObservation(ctx, attempt.request, job, now, false, ownsLease)
	if err != nil || !marked || !job.Finished || len(attempt.request.JobManifest) == 0 {
		return err
	}
	attempt.request.JobUID = job.UID
	attempt.terminalVerified = trackTerminal
	return s.settleTerminalJob(ctx, attempt, now, ownsLease)
}

func (s *Scheduler) settleTerminalJob(ctx context.Context, attempt attemptRow, now time.Time, ownsLease func() error) error {
	if attempt.request.Kind == KindInitializeIndex && attempt.pendingResult != nil {
		return s.settle(ctx, attempt, attempt.pendingResult.Result, initializerReadbackPending, now, ownsLease)
	}
	return s.settleReceipt(ctx, attempt, now, ownsLease)
}

func (s *Scheduler) settleReceipt(ctx context.Context, attempt attemptRow, now time.Time, ownsLease func() error) error {
	result, err := s.ports.RunResult(ctx, attempt.request)
	if err == nil && result != nil && buildKind(attempt.request.Kind) && attempt.request.Target == "" && result.Target != "" {
		if err := s.recordJobTarget(ctx, &attempt, result.Target, ownsLease); err != nil {
			return err
		}
	}
	if result != nil && attempt.request.ChainID != "" {
		var observations regionalIndexHistory
		for i, region := range indexRegions {
			if index := result.Buckets[region].ObservedIndex; index != nil {
				observations[i] = []*IndexObservation{index}
			}
		}
		if !observations.empty() {
			if ownerErr := ownsLease(); ownerErr != nil {
				return errors.Join(err, ownerErr)
			}
			request := attempt.request
			chain := Chain{ID: request.ChainID, Source: request.Source, Engine: request.Engine}
			unavailable, historyErr := s.checkSequenceHistory(ctx, chain, observations)
			err = errors.Join(err, historyErr)
			for i, problem := range unavailable {
				if problem != nil {
					bucket := result.Buckets[indexRegions[i]]
					bucket.Result, bucket.Entry, bucket.Reason = "unresolved", "", problem.Error()
					result.Buckets[indexRegions[i]] = bucket
				}
			}
		}
	}
	if err != nil {
		return err
	}
	if result != nil && buildKind(attempt.request.Kind) && attempt.request.Target != "" && result.Target != "" && result.Target != attempt.request.Target {
		failure := fmt.Errorf("%w: Job %s reports %s, the run's target is %s", errTargetMismatch, attempt.request.Name, result.Target, attempt.request.Target)
		return errors.Join(failure, s.settle(ctx, attempt, &Result{Reason: failure.Error()}, "refused", now, ownsLease))
	}
	outcome := attemptOutcome(attempt.request, result)
	if attempt.request.Kind == KindInitializeIndex && result != nil && initializerNeedsReadback(result) {
		outcome = initializerReadbackPending
	}
	if terminalMaintenanceKind(attempt.request.Kind) && outcome == "upload" {
		for _, region := range indexRegions {
			status := result.Buckets[region].Result
			if status == "" || status == "unresolved" {
				return fmt.Errorf("UNKNOWN: Job %s has unresolved %s receipt evidence", attempt.request.Name, region)
			}
		}
	}
	if outcome == initializerReadbackPending || updateFallback(attempt.request.Kind, outcome) {
		recorded, err := s.recordPendingResult(ctx, &attempt, result, outcome, ownsLease)
		if err != nil || !recorded {
			return err
		}
	}
	return s.settle(ctx, attempt, result, outcome, now, ownsLease)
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
	if buildKind(request.Kind) && request.Bundle == nil && request.Target == "" && request.Attempt > 1 && len(request.JobManifest) == 0 {
		if err := s.adoptRecordedTarget(ctx, &attempt, ownsLease); err != nil {
			return s.submissionError(ctx, attempt, err, now, ownsLease)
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
	if buildKind(request.Kind) {
		chain := Chain{ID: request.ChainID, Source: request.Source, Engine: request.Engine}
		state, readErr := s.ports.ReadState(ctx, chain)
		if err := ownsLease(); err != nil {
			return err
		}
		historyErr := s.checkIndexState(ctx, chain, &state, &readErr)
		if err := errors.Join(historyErr, establishedIndexError(chain.ID, state, readErr)); err != nil {
			return err
		}
		if request.Target != "" && namesTarget(state, request.Target) {
			return s.settle(ctx, attempt, nil, "skipped", now, ownsLease)
		}
	}
	var retirementReadbacks []string
	if request.Kind == KindRetire {
		chain := Chain{ID: request.ChainID, Source: request.Source, Engine: request.Engine}
		var err error
		retirementReadbacks, err = s.observeRetirementEvidence(ctx, chain, ownsLease)
		if err != nil {
			return err
		}
	}
	job, err := s.ports.CreateJob(ctx, request, s.permitWriter(ctx, request, ownsLease, retirementReadbacks))
	if errors.Is(err, errWriterDeferred) {
		return nil
	}
	if err != nil {
		return s.submissionError(ctx, attempt, err, now, ownsLease)
	}
	if terminalMaintenanceKind(request.Kind) {
		return s.observeJob(ctx, attempt, job, now, ownsLease)
	}
	if err := verifyJobUID(request, job.UID); err != nil {
		return s.submissionError(ctx, attempt, err, now, ownsLease)
	}
	_, err = s.recordJobObservation(ctx, request, job, now, false, ownsLease)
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
		and (not $8 or (c.indexes_initialized_at is null and not `+hasIssuedBuild+`))
		and (not $9 or c.last_error <> $10))`,
		request.Test, request.ChainID, request.Source.DefaultBranch, request.Engine.Version, request.Source.Repo,
		request.Source.RepositoryID, request.Engine.Hash, request.Kind == KindInitializeIndex, buildKind(request.Kind), sequenceHistoryLost).Scan(&allowed)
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
		return s.recordJobMismatch(ctx, attempt, mismatch, true, errors.Is(err, ErrBuildJobReplaced), now, ownsLease)
	}
	if errors.Is(err, ErrJobRefused) && !terminalMaintenanceKind(attempt.request.Kind) {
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
		if terminalMaintenanceKind(request.Kind) {
			if err := lockTenant(ctx, tx, request.Test); err != nil {
				return err
			}
		}
		if request.Kind == KindRetire {
			chain, err := readChain(tx.QueryRow(ctx, selectChains+` where c.test = $1 and c.chain_id = $2`, request.Test, request.ChainID))
			if err != nil {
				return err
			}
			if !sameIndexStorage(chain, request) {
				return pgx.ErrNoRows
			}
		}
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

// recordJobObservation binds the UID and preserves terminal evidence in the same write.
// Historical rows may record termination only for the UID they already carry.
func (s *Scheduler) recordJobObservation(ctx context.Context, request JobRequest, job Job, now time.Time, historical bool, ownsLease func() error) (bool, error) {
	terminal := job.Finished && terminalMaintenanceKind(request.Kind)
	manifest, err := s.jobManifest(request)
	if err != nil {
		return false, err
	}
	if err := ownsLease(); err != nil {
		return false, err
	}
	var marked bool
	err = duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
		if terminalMaintenanceKind(request.Kind) {
			if err := lockTenant(ctx, tx, request.Test); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `
			update codegraph_attempts a
			set job_created_at = case when $5 then a.job_created_at else coalesce(a.job_created_at, $2) end,
			    request = jsonb_set(
			      jsonb_set(a.request || case
			        when not $6 then '{}'::jsonb
			        when r.kind = 'initialize-index' then '{"InitializerTerminalVerified":true}'::jsonb
			        else '{"RetirementTerminalVerified":true}'::jsonb end,
			        '{JobManifest}', coalesce(a.request->'JobManifest', $4::jsonb)),
			      '{JobUID}', to_jsonb($3::text))
			from codegraph_runs r
			where a.job_name = $1 and a.run_id = r.run_id and r.run_id = $7
			  and r.test = $8 and r.kind = $9
			  and (a.request->'JobManifest' is null or a.request->'JobManifest' = $4::jsonb)
			  and (a.request->>'JobUID' = $3 or (not $5 and coalesce(a.request->>'JobUID', '') = ''))
			  and (($5 and a.finished_at is not null) or
			       (not $5 and r.state = 'open' and a.finished_at is null))`,
			request.Name, now, job.UID, manifest, historical, terminal, request.RunID, request.Test, request.Kind)
		marked = tag.RowsAffected() == 1
		return err
	})
	return marked && err == nil, err
}

func (s *Scheduler) recordJobMismatch(ctx context.Context, attempt attemptRow, mismatch *JobSpecMismatch, listed, replacement bool, now time.Time, ownsLease func() error) error {
	request := attempt.request
	if terminalMaintenanceKind(request.Kind) && len(request.JobManifest) == 0 {
		return errors.Join(mismatch, unconfirmedJob(request))
	}
	if err := verifyJobUID(request, mismatch.UID); err != nil && !replacement {
		return s.submissionError(ctx, attempt, err, now, ownsLease)
	}
	manifest, err := s.jobManifest(request)
	if err != nil {
		return errors.Join(mismatch, err)
	}
	if err := ownsLease(); err != nil {
		return errors.Join(mismatch, err)
	}
	jobUID := request.JobUID
	if jobUID == "" {
		jobUID = mismatch.UID
	}
	err = duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
		recorded := *mismatch
		recorded.LeaseGeneration = duty.WatchedLeaseGeneration(ctx)
		return tx.QueryRow(ctx, `
			update codegraph_attempts a
			set request = jsonb_set(jsonb_set(jsonb_set(a.request, '{JobManifest}', coalesce(a.request->'JobManifest', $2::jsonb)),
			                                  '{JobUID}', to_jsonb($4::text)), '{JobMismatch}', $3::jsonb)
			from codegraph_runs r
			where a.job_name = $1 and a.run_id = r.run_id and r.state = 'open' and a.finished_at is null
			  and coalesce(a.request->>'JobUID', '') = $5 and not (a.request ? 'JobMismatch')
			returning a.request`, request.Name, manifest, recorded, jobUID, request.JobUID).Scan(&request)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return mismatch
	}
	if err != nil {
		return errors.Join(mismatch, err)
	}
	attempt.request = request
	return errors.Join(mismatch, s.resolveJobMismatch(ctx, attempt, listed, now, ownsLease))
}

func (s *Scheduler) resolveJobMismatch(ctx context.Context, attempt attemptRow, listed bool, now time.Time, ownsLease func() error) error {
	request := attempt.request
	mismatch := request.JobMismatch
	if !s.cancelBundleStage(request.Name) {
		return nil
	}
	result := &Result{Reason: mismatch.Error()}
	if buildKind(request.Kind) && request.JobUID != "" && mismatch.UID != "" && request.JobUID != mismatch.UID {
		return s.settle(ctx, attempt, result, jobSpecMismatchOutcome, now, ownsLease)
	}
	if err := verifyJobUID(request, mismatch.UID); err != nil {
		return err
	}
	if terminalMaintenanceKind(request.Kind) {
		if request.JobUID == "" || len(request.JobManifest) == 0 {
			return unconfirmedJob(request)
		}
		job, err := s.ports.AdoptJob(ctx, request, ownsLease)
		var current *JobSpecMismatch
		switch {
		case err == nil:
			return s.observeJob(ctx, attempt, job, now, ownsLease)
		case errors.Is(err, ErrJobMissing):
			if listed {
				return nil
			}
			return s.settle(ctx, attempt, result, jobSpecMismatchOutcome, now, ownsLease)
		case errors.As(err, &current):
			if current.UID != mismatch.UID {
				return unconfirmedJob(request)
			}
		default:
			return fmt.Errorf("UNKNOWN: recheck Job %s after spec mismatch: %w", request.Name, err)
		}
	}
	recheck, err := s.ports.DeleteMismatchedJob(ctx, request, ownsLease)
	switch {
	case errors.Is(err, ErrJobMissing):
		if listed {
			return nil
		}
	case err != nil:
		return err
	case recheck.Restored != nil:
		return s.observeJob(ctx, attempt, *recheck.Restored, now, ownsLease)
	case !recheck.Deleted:
		return unconfirmedJob(request)
	}
	return s.settle(ctx, attempt, result, jobSpecMismatchOutcome, now, ownsLease)
}
