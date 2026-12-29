package codegraphsched

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

var retryWait = [...]time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}

const jobSpecMismatchOutcome = "job-spec-mismatch"
const indexInitializationFailed = "index-initialization"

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

func (s *Scheduler) settleObserved(ctx context.Context, attempt attemptRow, result *Result, outcome string, now time.Time, generation int64, ownsLease func() error) error {
	request := attempt.request
	if outcome == "" {
		outcome = attemptOutcome(request, result)
	}
	var state [2]BucketState
	var readErr error
	var fallbackReadErr error
	if updateFallback(request.Kind, outcome) {
		state, readErr = s.ports.ReadState(ctx, Chain{ID: request.ChainID, Source: request.Source, Engine: request.Engine})
		if missing := missingIndexRegions(state); len(missing) > 0 {
			fallbackReadErr = fmt.Errorf("chain %s: UNKNOWN: initialized regional index missing in %v", request.ChainID, missing)
		} else if !state[0].Readable && !state[1].Readable {
			fallbackReadErr = fmt.Errorf("chain %s: UNKNOWN: neither regional index is readable", request.ChainID)
		}
	}
	if result != nil && (request.Kind == KindWithdraw || request.Kind == KindBucketGC) {
		state, readErr = s.ports.ReadState(ctx, Chain{ID: request.ChainID, Source: request.Source, Engine: request.Engine})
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
	closed := false
	err := duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, request.Test); err != nil {
			return err
		}
		updated, err := tx.Exec(ctx, `
			update codegraph_attempts set finished_at = $2, outcome = $3, result = $4
			where job_name = $1 and finished_at is null`, request.Name, now, outcome, result)
		if err != nil || updated.RowsAffected() == 0 {
			return err
		}
		closed = true
		if !buildKind(request.Kind) {
			return finishAuxiliary(ctx, tx, attempt, outcome, state, now)
		}
		chain, err := readChain(tx.QueryRow(ctx, selectChains+` where c.test = $1 and c.chain_id = $2`, request.Test, request.ChainID))
		if err != nil {
			return err
		}
		if fallbackReadErr != nil && chain.accepts(request) {
			return fallbackReadErr
		}
		failure, err := finishBuild(ctx, tx, chain, attempt, outcome, now)
		if failure {
			failed = &chain.Chain
		}
		return err
	})
	if err == nil && failed != nil {
		s.ports.ObserveFailure(*failed, outcome)
	}
	if err == nil && closed && generation > 0 {
		if deleteErr := s.bundles.DeleteBundle(ctx, *request.Bundle, generation); deleteErr != nil {
			err = fmt.Errorf("delete closed attempt's source bundle: %w", deleteErr)
		}
	}
	return errors.Join(err, readErr)
}

func finishBuild(ctx context.Context, tx pgx.Tx, chain chainState, attempt attemptRow, outcome string, now time.Time) (bool, error) {
	request := attempt.request
	if !chain.accepts(request) || outcome == "disabled" {
		return false, endRun(ctx, tx, attempt.runID, "superseded", outcome, now)
	}
	if outcome == "engine-mismatch" {
		if _, err := tx.Exec(ctx, `update codegraph_engines set state = 'broken' where test = $1 and hash = $2`, request.Test, request.Engine.Hash); err != nil {
			return false, err
		}
		return true, finishFailedBuild(ctx, tx, attempt, "broken", outcome, now)
	}
	if outcome == "ok" || outcome == "held" {
		if _, err := tx.Exec(ctx, `update codegraph_chains set last_success_at = case when $4 then $3 else last_success_at end,
			last_error = '', state = 'ready' where test = $1 and chain_id = $2`, request.Test, request.ChainID, now, outcome == "ok"); err != nil {
			return false, err
		}
		return false, endRun(ctx, tx, attempt.runID, "done", outcome, now)
	}
	if updateFallback(request.Kind, outcome) {
		if err := endRun(ctx, tx, attempt.runID, "fallback", outcome, now); err != nil {
			return false, err
		}
		fallback := chain.request(KindFull)
		fallback.Target, fallback.Predecessor = request.Target, request.Predecessor
		fallback.RunSequence = chain.lastSequence + 1
		if _, err := insertRun(ctx, tx, fallback, buildKey(request.ChainID), now); err != nil {
			return false, err
		}
		_, err := tx.Exec(ctx, `update codegraph_chains set last_run_sequence = $3 where test = $1 and chain_id = $2`, request.Test, request.ChainID, fallback.RunSequence)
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

func finishAuxiliary(ctx context.Context, tx pgx.Tx, attempt attemptRow, outcome string, state [2]BucketState, now time.Time) error {
	request := attempt.request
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
					where test = $1 and chain_id = $2`, request.Test, request.ChainID, indexInitializationFailed); err != nil {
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
	case KindRetire:
		_, err := tx.Exec(ctx, `update codegraph_chains set retired_at = $3, next_gc_at = $4 where test = $1 and chain_id = $2`, request.Test, request.ChainID, now, now.Add(gcInterval))
		return err
	case KindWithdraw:
		_, err := tx.Exec(ctx, `update codegraph_withdrawals set finished_at = $3 where test = $1 and generation = $2`, request.Test, request.Generation, now)
		return err
	case KindBucketGC:
		if request.Engine.State == Retired && state[0].Readable && state[1].Readable && state[0].Empty && state[1].Empty {
			_, err := tx.Exec(ctx, `update codegraph_chains set gc_stopped = true where test = $1 and chain_id = $2 and retired_at is not null`, request.Test, request.ChainID)
			return err
		}
	}
	return nil
}
