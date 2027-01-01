package codegraphsched

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

var retryWait = [...]time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}

const jobSpecMismatchOutcome = "job-spec-mismatch"
const indexInitializationFailed = "index-initialization"
const initializerReadbackPending = "initializer-readback"

func attemptOutcome(request JobRequest, result *Result) string {
	if result == nil {
		return "no result"
	}
	switch result.Outcome {
	case "source", "preempted", "invariant", "engine-mismatch", "parent-missing":
		return result.Outcome
	case "":
	default:
		return "invalid result"
	}
	west := result.Buckets["us-west1"].Result
	central := result.Buckets["us-central1"].Result
	if request.Test && buildKind(request.Kind) && west == "held" && central == "held" {
		return "held"
	}
	if request.Kind == KindFetchProbe && (west == "ok" || central == "ok") {
		return "ok"
	}
	if success(west) && success(central) {
		return "ok"
	}
	return "upload"
}

func success(outcome string) bool {
	return outcome == "ok" || outcome == "skipped" || outcome == "superseded"
}

func (s *Scheduler) settle(ctx context.Context, attempt attemptRow, result *Result, outcome string, now time.Time, ownsLease func() error) error {
	var generation int64
	var inspectionErr error
	if attempt.request.Bundle != nil {
		if !s.cancelBundleStage(attempt.request.Name) {
			return nil
		}
	}
	if attempt.request.Bundle != nil && !attempt.request.awaitsSourceFetch() {
		generation, inspectionErr = s.inspectSourceBundle(ctx, attempt.request)
		if errors.Is(inspectionErr, ErrSourceBundleInvalid) {
			if result == nil {
				if outcome == "" {
					outcome = attemptOutcome(attempt.request, nil)
				}
				result = &Result{Reason: inspectionErr.Error()}
			}
		} else if inspectionErr != nil {
			return inspectionErr
		}
	}
	return errors.Join(inspectionErr, s.settleObserved(ctx, attempt, result, outcome, now, generation, ownsLease))
}

func updateFallback(kind JobKind, outcome string) bool {
	return kind == KindUpdate && (outcome == "invariant" || outcome == "parent-missing")
}

func initializerNeedsReadback(result *Result) bool {
	pending := false
	for _, region := range indexRegions {
		bucket := result.Buckets[region]
		if bucket.Result == "ok" {
			continue
		}
		if !bucket.InitializerReportedOK {
			return false
		}
		pending = true
	}
	return pending
}

func indexMaintenanceKind(kind JobKind) bool {
	return kind == KindInitializeIndex || kind == KindRetire || kind == KindBucketGC
}

func sameIndexStorage(chain chainState, request JobRequest) bool {
	return chain.Source.RepositoryID == request.Source.RepositoryID && chain.Source.Repo == request.Source.Repo &&
		chain.Engine.Hash == request.Engine.Hash && chain.Engine.Release == request.Engine.Release &&
		maps.Equal(chain.Engine.Settings, request.Engine.Settings)
}

func terminalMaintenanceKind(kind JobKind) bool {
	return kind == KindInitializeIndex || kind == KindRetire
}

func unconfirmedJob(request JobRequest) error {
	return fmt.Errorf("UNKNOWN: %s Job %s has no confirmed terminal evidence", request.Kind, request.Name)
}

// A seal on an inherited row does not establish that the POST was never issued.
const possibleIssuance = `(a.request ? 'JobManifest' or a.job_create_started_at is not null
	or a.job_created_at is not null or coalesce(a.request->>'JobUID', '') <> '')`

const terminalObservation = `case r.kind
	when 'initialize-index' then a.request->>'InitializerTerminalVerified' = 'true'
	when 'retire' then a.request->>'RetirementTerminalVerified' = 'true'
	end`

func checkTerminalEvidence(ctx context.Context, tx pgx.Tx, attempt attemptRow, allowedWithoutTerminal bool) error {
	request := attempt.request
	if !terminalMaintenanceKind(request.Kind) || allowedWithoutTerminal {
		return nil
	}
	var unconfirmed bool
	if err := tx.QueryRow(ctx, `select exists (
		select 1 from codegraph_attempts a join codegraph_runs r using (run_id)
		where a.job_name = $1 and r.test = $2 and a.finished_at is null
		  and `+possibleIssuance+` and (`+terminalObservation+`) is not true
	)`, request.Name, request.Test).Scan(&unconfirmed); err != nil {
		return err
	}
	if unconfirmed {
		return unconfirmedJob(request)
	}
	return nil
}

func (s *Scheduler) recordPendingResult(ctx context.Context, attempt *attemptRow, result *Result, outcome string, ownsLease func() error) (bool, error) {
	request := attempt.request
	if err := ownsLease(); err != nil {
		return false, err
	}
	stored := attemptResult{Result: result}
	if outcome == initializerReadbackPending {
		digests, err := initializerReceiptDigests(result)
		if err != nil {
			return false, err
		}
		stored.InitializerIndexDigests = digests
	}
	var recorded bool
	err := duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, request.Test); err != nil {
			return err
		}
		if err := checkTerminalEvidence(ctx, tx, *attempt, false); err != nil {
			return err
		}
		updated, err := tx.Exec(ctx, `update codegraph_attempts a set outcome = $2, result = $3
			from codegraph_runs r where a.run_id = r.run_id and r.test = $4 and r.state = 'open'
			  and a.job_name = $1 and a.finished_at is null and coalesce(a.request->>'JobUID', '') = $5`,
			request.Name, outcome, stored, request.Test, request.JobUID)
		recorded = updated.RowsAffected() == 1
		return err
	})
	if err == nil && recorded {
		attempt.pendingResult = &stored
	}
	return recorded, err
}

func (s *Scheduler) settleObserved(ctx context.Context, attempt attemptRow, result *Result, outcome string, now time.Time, generation int64, ownsLease func() error) error {
	request := attempt.request
	if outcome == "" {
		outcome = attemptOutcome(request, result)
	}
	var state [2]BucketState
	var readErr error
	var fallbackReadErr error
	var initializerReadErr error
	var initializerReceiptErr error
	var seedReceipts SeedReceipts
	var savedIndexDigests map[string]string
	savedReadback := result
	readingSaved := outcome == initializerReadbackPending
	initializing := request.Kind == KindInitializeIndex && (readingSaved || outcome == "ok")
	if initializing {
		sealed := Chain{ID: request.ChainID, Source: request.Source, Engine: request.Engine}
		if readingSaved {
			if attempt.pendingResult != nil {
				savedIndexDigests = attempt.pendingResult.InitializerIndexDigests
			}
			state, seedReceipts, initializerReadErr = s.readInitializerInventory(ctx, sealed, request, false)
		} else {
			current, err := readChain(s.db.QueryRow(ctx, selectChains+` where c.test = $1 and c.chain_id = $2`, request.Test, request.ChainID))
			if err != nil {
				return err
			}
			if sameIndexStorage(current, request) {
				state, seedReceipts, initializerReadErr = s.readInitializerInventory(ctx, sealed, request, true)
			} else {
				// Reconcile again if this address returns before the closure transaction.
				initializerReadErr = errors.New("UNKNOWN: initializer index address changed during settlement")
			}
		}
		if initializerReadErr == nil {
			receipt := attemptResult{Result: result, InitializerIndexDigests: savedIndexDigests}
			initializerReceiptErr = verifyInitializerReceipt(sealed.ID, state, receipt, !readingSaved)
		}
		if readingSaved && initializerReadErr == nil && initializerReceiptErr == nil {
			verified := *result
			verified.Outcome = ""
			verified.Buckets = maps.Clone(result.Buckets)
			for _, region := range indexRegions {
				bucket := verified.Buckets[region]
				bucket.Result, bucket.Reason = "ok", ""
				verified.Buckets[region] = bucket
			}
			result, outcome = &verified, "ok"
		}
	}
	var buildReadErr error
	fallback := updateFallback(request.Kind, outcome)
	if buildKind(request.Kind) && (result != nil || fallback) {
		chain := Chain{ID: request.ChainID, Source: request.Source, Engine: request.Engine}
		indexes, err := s.ports.ReadState(ctx, chain)
		if err := ownsLease(); err != nil {
			return err
		}
		if historyErr := s.checkIndexState(ctx, chain, &indexes, &err); historyErr != nil {
			return errors.Join(historyErr, err)
		}
		buildReadErr = err
		if fallback {
			fallbackReadErr = establishedIndexError(request.ChainID, indexes, err)
		}
	}
	if result != nil && (request.Kind == KindWithdraw || request.Kind == KindBucketGC) {
		chain := Chain{ID: request.ChainID, Source: request.Source, Engine: request.Engine}
		state, readErr = s.ports.ReadState(ctx, chain)
		if err := ownsLease(); err != nil {
			return err
		}
		historyErr := s.checkIndexState(ctx, chain, &state, &readErr)
		if historyErr != nil && (request.Kind != KindWithdraw || !errors.Is(historyErr, errIndexHistoryMismatch)) {
			return historyErr
		}
		readErr = errors.Join(readErr, historyErr)
		joined := *result
		joined.Buckets = make(map[string]BucketResult, len(result.Buckets))
		for i, region := range [...]string{"us-west1", "us-central1"} {
			bucket := result.Buckets[region]
			if success(bucket.Result) {
				switch {
				case request.Kind == KindBucketGC && state[i].IndexMissing:
					bucket.Result, bucket.Reason = "unresolved", "UNKNOWN: regional index missing"
				case !state[i].Readable:
					bucket.Result, bucket.Reason = "unresolved", "regional index or generation inventory unreadable"
				case request.Kind == KindWithdraw && !slices.Contains(state[i].Withdrawn, request.Generation):
					bucket.Result, bucket.Reason = "unresolved", "regional index lacks the withdrawal mark"
				}
			}
			joined.Buckets[region] = bucket
		}
		result = &joined
		if outcome == "ok" && attemptOutcome(request, result) != "ok" {
			outcome = "upload"
			if request.Kind == KindWithdraw {
				outcome = "withdrawal pending"
			}
		}
	}
	if err := ownsLease(); err != nil {
		return err
	}
	var failed *Chain
	var historyIncident error
	closed := false
	err := duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, request.Test); err != nil {
			return err
		}
		var chain chainState
		if buildKind(request.Kind) || indexMaintenanceKind(request.Kind) {
			var err error
			chain, err = readChain(tx.QueryRow(ctx, selectChains+` where c.test = $1 and c.chain_id = $2`, request.Test, request.ChainID))
			if err != nil {
				return err
			}
		}
		sameStorage := sameIndexStorage(chain, request)
		activeInitializer := request.Kind == KindInitializeIndex && (chain.Engine.State == Preparing || chain.Engine.State == Active)
		verifiedReceipt := activeInitializer && sameStorage && !readingSaved && outcome == "ok" &&
			result != nil && result.Buckets[indexRegions[0]].Result == "ok" && result.Buckets[indexRegions[1]].Result == "ok"
		activeMismatchRetry := activeInitializer && outcome == jobSpecMismatchOutcome
		if err := checkTerminalEvidence(ctx, tx, attempt, verifiedReceipt || activeMismatchRetry); err != nil {
			return err
		}
		if fallbackReadErr != nil && chain.lastError != sequenceHistoryLost && chain.accepts(request) {
			return fallbackReadErr
		}
		haltedInitializer := initializing && sameStorage && chain.lastError == sequenceHistoryLost
		if activeInitializer && haltedInitializer {
			return nil
		}
		if initializing && sameStorage && !haltedInitializer {
			if initializerReadErr != nil {
				return initializerReadErr
			}
			if err := verifyInitializerEntries(ctx, tx, chain, state, seedReceipts); err != nil {
				if !errors.Is(err, errIndexHistoryMismatch) {
					return err
				}
				if haltErr := haltSequenceHistory(ctx, tx, chain.Chain); haltErr != nil {
					return haltErr
				}
				failed, historyIncident = &chain.Chain, err
				return nil
			}
			if initializerReceiptErr != nil {
				return initializerReceiptErr
			}
		}
		if readingSaved && (!sameStorage || haltedInitializer) {
			result, outcome = savedReadback, initializerReadbackPending
			verifiedReceipt = false
		}
		storedResult := any(result)
		if len(savedIndexDigests) != 0 {
			storedResult = attemptResult{Result: result, InitializerIndexDigests: savedIndexDigests}
		}
		updated, err := tx.Exec(ctx, `
			update codegraph_attempts set finished_at = $2,
				outcome = case when $3 = 'job-spec-mismatch' and outcome = 'initializer-readback' then outcome else $3 end,
				result = case when $3 = 'job-spec-mismatch' and outcome = 'initializer-readback' then result else $4 end,
				request = case when $5 then jsonb_set(request, '{InitializerTerminalVerified}', 'true') else request end
			where job_name = $1 and finished_at is null`, request.Name, now, outcome, storedResult, verifiedReceipt)
		if err != nil || updated.RowsAffected() == 0 {
			return err
		}
		closed = true
		if !buildKind(request.Kind) {
			return finishAuxiliary(ctx, tx, chain, attempt, outcome, state, now)
		}
		failure, err := finishBuild(ctx, tx, chain, attempt, outcome, now)
		if failure {
			failed = &chain.Chain
		}
		return err
	})
	if err == nil && failed != nil {
		if historyIncident != nil {
			s.ports.ObserveFailure(*failed, sequenceHistoryLost)
			return errors.Join(historyIncident, readErr, buildReadErr)
		}
		s.ports.ObserveFailure(*failed, outcome)
	}
	if err == nil && closed && generation > 0 {
		if deleteErr := s.bundles.DeleteBundle(ctx, *request.Bundle, generation); deleteErr != nil {
			err = fmt.Errorf("delete closed attempt's source bundle: %w", deleteErr)
		}
	}
	if !errors.Is(err, buildReadErr) {
		err = errors.Join(err, buildReadErr)
	}
	return errors.Join(err, readErr)
}

func finishBuild(ctx context.Context, tx pgx.Tx, chain chainState, attempt attemptRow, outcome string, now time.Time) (bool, error) {
	request := attempt.request
	if chain.lastError == sequenceHistoryLost {
		return false, endRun(ctx, tx, attempt.runID, "superseded", sequenceHistoryLost, now)
	}
	if !chain.accepts(request) || outcome == "disabled" {
		return false, endRun(ctx, tx, attempt.runID, "superseded", outcome, now)
	}
	if outcome == "engine-mismatch" {
		if _, err := tx.Exec(ctx, `update codegraph_engines set state = 'broken' where test = $1 and hash = $2`, request.Test, request.Engine.Hash); err != nil {
			return false, err
		}
		return true, finishFailedBuild(ctx, tx, attempt, "broken", outcome, now)
	}
	if outcome == "ok" || outcome == "held" || outcome == "skipped" {
		if _, err := tx.Exec(ctx, `update codegraph_chains set last_success_at = case when $4 then $3 else last_success_at end,
			last_error = '', state = 'ready' where test = $1 and chain_id = $2`, request.Test, request.ChainID, now, outcome != "held"); err != nil {
			return false, err
		}
		return false, endRun(ctx, tx, attempt.runID, "done", outcome, now)
	}
	if updateFallback(request.Kind, outcome) {
		sequence, err := nextRunSequence(chain.lastSequence)
		if err != nil {
			return false, err
		}
		// The fallback builds the update run's target, which the run row holds once recorded: an
		// attempt's own request holds it only when the attempt started after the fetch.
		var target string
		if err := tx.QueryRow(ctx, `select coalesce(request->>'Target', '') from codegraph_runs where run_id = $1`, attempt.runID).Scan(&target); err != nil {
			return false, err
		}
		if err := endRun(ctx, tx, attempt.runID, "fallback", outcome, now); err != nil {
			return false, err
		}
		fallback := chain.request(KindFull)
		fallback.Target, fallback.Predecessor = target, request.Predecessor
		fallback.RunSequence = sequence
		if _, err := insertRun(ctx, tx, fallback, buildKey(request.ChainID), now); err != nil {
			return false, err
		}
		_, err = tx.Exec(ctx, `update codegraph_chains set last_run_sequence = $3 where test = $1 and chain_id = $2`, request.Test, request.ChainID, fallback.RunSequence)
		return false, err
	}
	if outcome == "refused" || request.Attempt > len(retryWait) {
		return true, finishFailedBuild(ctx, tx, attempt, "failed", outcome, now)
	}
	return false, deferRun(ctx, tx, attempt, outcome, now)
}

func finishFailedBuild(ctx context.Context, tx pgx.Tx, attempt attemptRow, state, outcome string, now time.Time) error {
	_, err := tx.Exec(ctx, `update codegraph_chains set last_error = $3, state = 'failing' where test = $1 and chain_id = $2`, attempt.request.Test, attempt.request.ChainID, outcome)
	if err != nil {
		return err
	}
	return endRun(ctx, tx, attempt.runID, state, outcome, now)
}

func deferRun(ctx context.Context, tx pgx.Tx, attempt attemptRow, outcome string, now time.Time) error {
	pause := retryWait[min(attempt.request.Attempt, len(retryWait))-1]
	_, err := tx.Exec(ctx, `update codegraph_runs set next_attempt_at = $2, outcome = $3 where run_id = $1 and state = 'open'`, attempt.runID, now.Add(pause), outcome)
	return err
}

func finishAuxiliary(ctx context.Context, tx pgx.Tx, chain chainState, attempt attemptRow, outcome string, state [2]BucketState, now time.Time) error {
	request := attempt.request
	if indexMaintenanceKind(request.Kind) && !sameIndexStorage(chain, request) {
		if request.Kind == KindRetire && outcome == "ok" {
			return endRun(ctx, tx, attempt.runID, "done", outcome, now)
		}
		return endRun(ctx, tx, attempt.runID, "superseded", "index storage identity changed", now)
	}
	if request.Kind == KindInitializeIndex && chain.lastError == sequenceHistoryLost {
		return endRun(ctx, tx, attempt.runID, "superseded", sequenceHistoryLost, now)
	}
	if outcome != "ok" {
		switch request.Kind {
		case KindFetchProbe:
			if outcome != jobSpecMismatchOutcome || request.Attempt > len(retryWait) {
				return endRun(ctx, tx, attempt.runID, "failed", outcome, now)
			}
		case KindInitializeIndex:
			if outcome != "disabled" && (outcome == "refused" || request.Attempt > len(retryWait)) {
				if _, err := tx.Exec(ctx, `update codegraph_chains
					set last_error = $3, state = 'failing', covered_version = due_version
					where test = $1 and chain_id = $2 and last_error <> $4`, request.Test, request.ChainID, indexInitializationFailed, sequenceHistoryLost); err != nil {
					return err
				}
				return endRun(ctx, tx, attempt.runID, "failed", outcome, now)
			}
		case KindBucketGC:
			if request.Attempt > len(retryWait) {
				return endRun(ctx, tx, attempt.runID, "failed", outcome, now)
			}
		}
		if outcome == "refused" || outcome == "disabled" {
			return endRun(ctx, tx, attempt.runID, "failed", outcome, now)
		}
		return deferRun(ctx, tx, attempt, outcome, now)
	}
	if err := endRun(ctx, tx, attempt.runID, "done", outcome, now); err != nil {
		return err
	}
	switch request.Kind {
	case KindInitializeIndex:
		return recordIndexBootstrap(ctx, tx, chain, state, now)
	case KindRetire:
		_, err := tx.Exec(ctx, `update codegraph_chains
			set retired_at = $3, next_gc_at = $4, gc_stopped = false, retirement_run_id = $5
			where test = $1 and chain_id = $2`, request.Test, request.ChainID, now, now.Add(gcInterval), attempt.runID)
		return err
	case KindWithdraw:
		_, err := tx.Exec(ctx, `update codegraph_withdrawals set finished_at = $3 where test = $1 and generation = $2`, request.Test, request.Generation, now)
		return err
	case KindBucketGC:
		if request.Engine.State == Retired && request.RetirementRunID != "" &&
			state[0].Readable && state[1].Readable && state[0].Empty && state[1].Empty {
			_, err := tx.Exec(ctx, `update codegraph_chains c set gc_stopped = true
				from codegraph_sources s where (c.test, c.repository_id) = (s.test, s.repository_id)
				and c.test = $1 and c.chain_id = $2 and c.retirement_run_id = $3
				and `+currentRetirementProof, request.Test, request.ChainID, request.RetirementRunID)
			return err
		}
	}
	return nil
}
