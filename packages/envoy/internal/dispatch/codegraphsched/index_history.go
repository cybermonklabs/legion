package codegraphsched

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

func indexObservations(state [2]BucketState) [2]*IndexObservation {
	return [2]*IndexObservation{state[0].Index, state[1].Index}
}

func saveIndexWatermark(ctx context.Context, tx pgx.Tx, chain Chain, region string, index *IndexObservation, sequence int64) error {
	if index == nil || sequence == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `insert into codegraph_index_watermarks (test, chain_id, repo, region, bucket, verified_sequence)
		values ($1, $2, $3, $4, $5, $6)
		on conflict (test, chain_id, repo, region, bucket) do update set verified_sequence = excluded.verified_sequence
		where codegraph_index_watermarks.verified_sequence < excluded.verified_sequence`,
		chain.Source.Test, chain.ID, chain.Source.Repo, region, index.Bucket, sequence)
	return err
}

func verifyRegionalIndex(ctx context.Context, tx pgx.Tx, chain chainState, region string, index *IndexObservation) (int64, bool, error) {
	if index == nil || len(index.Entries)+len(index.Retired) == 0 {
		return 0, true, nil
	}
	var watermark int64
	err := tx.QueryRow(ctx, `select verified_sequence from codegraph_index_watermarks
		where test = $1 and chain_id = $2 and repo = $3 and region = $4 and bucket = $5`,
		chain.Source.Test, chain.ID, chain.Source.Repo, region, index.Bucket).Scan(&watermark)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, err
	}
	var sequences []int64
	var highest int64
	for _, entry := range index.Entries {
		if entry.RunSequence > watermark {
			sequences = append(sequences, entry.RunSequence)
			highest = max(highest, entry.RunSequence)
		}
	}
	for _, entry := range index.Retired {
		if entry.RunSequence > watermark {
			sequences = append(sequences, entry.RunSequence)
			highest = max(highest, entry.RunSequence)
		}
	}
	if highest == 0 {
		return 0, true, nil
	}
	if highest > chain.lastSequence {
		return highest, false, nil
	}
	rows, err := tx.Query(ctx, `select run_sequence, run_id::text, coalesce(request->>'Target', '') from codegraph_runs
		where test = $1 and chain_id = $2 and request->'Source'->>'repo' = $3 and run_sequence = any($4::bigint[])`,
		chain.Source.Test, chain.ID, chain.Source.Repo, sequences)
	if err != nil {
		return 0, false, err
	}
	type issuedRun struct{ id, target string }
	var sequence int64
	var run issuedRun
	issued := make(map[int64]issuedRun, len(sequences))
	if _, err := pgx.ForEachRow(rows, []any{&sequence, &run.id, &run.target}, func() error {
		issued[sequence] = run
		return nil
	}); err != nil {
		return 0, false, err
	}
	for _, entry := range index.Entries {
		if entry.RunSequence <= watermark {
			continue
		}
		run, ok := issued[entry.RunSequence]
		if !ok || run.id != entry.Run || run.target == "" || run.target != entry.Commit {
			return entry.RunSequence, false, nil
		}
	}
	for _, entry := range index.Retired {
		if _, ok := issued[entry.RunSequence]; entry.RunSequence > watermark && !ok {
			return entry.RunSequence, false, nil
		}
	}
	return highest, true, nil
}

func (s *Scheduler) checkSequenceHistory(ctx context.Context, address Chain, observations [2]*IndexObservation) error {
	if observations[0] == nil && observations[1] == nil {
		return nil
	}
	var incident error
	var chain chainState
	err := duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
		if err := lockTenant(ctx, tx, address.Source.Test); err != nil {
			return err
		}
		var err error
		chain, err = readChain(tx.QueryRow(ctx, selectChains+` where c.test = $1 and c.chain_id = $2`, address.Source.Test, address.ID))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || chain.lastSequence == 0 || chain.lastError == sequenceHistoryLost ||
			!sameIndexStorage(chain, JobRequest{Source: address.Source, Engine: address.Engine}) {
			return err
		}
		var verified [2]int64
		for i, region := range indexRegions {
			sequence, matched, err := verifyRegionalIndex(ctx, tx, chain, region, observations[i])
			if err != nil {
				return fmt.Errorf("verify %s index history for chain %s: %w", region, chain.ID, err)
			}
			if !matched {
				if err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{}, func(premature pgx.Tx) error {
					return saveIndexWatermark(ctx, premature, chain.Chain, region, observations[i], sequence)
				}); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `update codegraph_chains set state = 'failing', last_error = $3 where test = $1 and chain_id = $2`,
					address.Source.Test, address.ID, sequenceHistoryLost); err != nil {
					return err
				}
				incident = fmt.Errorf("chain %s: UNKNOWN: %s: %s index entry at sequence %d does not match an issued run (last issued %d)",
					chain.ID, sequenceHistoryLost, region, sequence, chain.lastSequence)
				return nil
			}
			verified[i] = sequence
		}
		for i, region := range indexRegions {
			if err := saveIndexWatermark(ctx, tx, chain.Chain, region, observations[i], verified[i]); err != nil {
				return fmt.Errorf("save %s index watermark for chain %s: %w", region, chain.ID, err)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if incident != nil {
		s.ports.ObserveFailure(chain.Chain, sequenceHistoryLost)
	}
	return incident
}
