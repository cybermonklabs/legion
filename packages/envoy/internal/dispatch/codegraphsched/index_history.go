package codegraphsched

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

var errIndexHistoryMismatch = errors.New(sequenceHistoryLost)

type regionalIndexHistory [2][]*IndexObservation

func (history regionalIndexHistory) empty() bool {
	for _, region := range history {
		for _, index := range region {
			if len(index.Entries)+len(index.Retired) != 0 {
				return false
			}
		}
	}
	return true
}

func (s *Scheduler) checkIndexState(ctx context.Context, chain Chain, state *[2]BucketState, readErr *error) error {
	var observations regionalIndexHistory
	for i, bucket := range state {
		observations[i] = bucket.ObservedIndexes
		if len(observations[i]) == 0 && bucket.Index != nil {
			observations[i] = []*IndexObservation{bucket.Index}
		}
		if len(observations[i]) == 0 && bucketSequence(bucket) > 0 {
			state[i].Readable = false
			*readErr = errors.Join(*readErr, fmt.Errorf("%s: UNKNOWN: regional sequence has no physical index observation", indexRegions[i]))
		}
	}
	unavailable, err := s.checkSequenceHistory(ctx, chain, observations)
	for i, problem := range unavailable {
		if problem != nil {
			state[i].Readable = false
			*readErr = errors.Join(*readErr, problem)
		}
	}
	return err
}

func saveIndexWatermark(ctx context.Context, tx pgx.Tx, chain Chain, region string, index *IndexObservation, sequence int64) error {
	if index == nil {
		return errors.New("UNKNOWN: regional sequence has no physical index observation")
	}
	_, err := tx.Exec(ctx, `insert into codegraph_index_watermarks (test, chain_id, repo, region, bucket, verified_sequence)
		values ($1, $2, $3, $4, $5, $6)
		on conflict (test, chain_id, repo, region, bucket) do update set verified_sequence = excluded.verified_sequence
		where codegraph_index_watermarks.verified_sequence < excluded.verified_sequence`,
		chain.Source.Test, chain.ID, chain.Source.Repo, region, index.Bucket, sequence)
	return err
}

type legacySeedEvidence struct {
	generations map[string]struct{}
	err         error
}

func readLegacySeedEvidence(ctx context.Context, index *IndexObservation) legacySeedEvidence {
	receipts, err := index.ReadSeedReceipts(ctx)
	if err != nil {
		return legacySeedEvidence{err: err}
	}
	if receipts == nil {
		return legacySeedEvidence{err: errors.New("legacy seed receipt inventory is incomplete")}
	}
	generations := make(map[string]struct{}, len(receipts))
	for _, generation := range receipts {
		generations[generation] = struct{}{}
	}
	return legacySeedEvidence{generations: generations}
}

type indexVerification struct {
	sequence   int64
	mismatch   bool
	needsSeeds bool
	unverified error
	// untargeted lists issued runs whose entries name a commit while the run records no target.
	untargeted []string
}

// Only a successful publication links the generation to the publishing run.
func recordedRegionalPublication(ctx context.Context, tx pgx.Tx, runID, region, generation string) (bool, error) {
	var found bool
	err := tx.QueryRow(ctx, `select exists (
		select 1 from codegraph_attempts a
		cross join lateral (select a.result->'buckets'->$2::text as bucket) observed
		where a.run_id = $1 and a.finished_at is not null
		  and observed.bucket->>'result' = 'ok' and observed.bucket->>'entry' = $3
		  and jsonb_typeof(a.result->'receipts'->(observed.bucket->>'receipt')) = 'number'
		  and a.result->'receipts'->(observed.bucket->>'receipt') > '0'::jsonb
	)`, runID, region, generation).Scan(&found)
	return found, err
}

func verifyRegionalIndex(ctx context.Context, tx pgx.Tx, chain chainState, region string, index *IndexObservation, legacy *legacySeedEvidence) (indexVerification, error) {
	if len(index.Entries)+len(index.Retired) == 0 {
		return indexVerification{}, nil
	}
	var watermark int64
	err := tx.QueryRow(ctx, `select verified_sequence from codegraph_index_watermarks
		where test = $1 and chain_id = $2 and repo = $3 and region = $4 and bucket = $5`,
		chain.Source.Test, chain.ID, chain.Source.Repo, region, index.Bucket).Scan(&watermark)
	missingWatermark := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !missingWatermark {
		return indexVerification{}, err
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
		return indexVerification{}, nil
	}
	if highest > chain.lastSequence {
		return indexVerification{sequence: highest, mismatch: true}, nil
	}
	rows, err := tx.Query(ctx, `select run_sequence, run_id::text, coalesce(request->>'Target', '') from codegraph_runs
		where test = $1 and chain_id = $2 and request->'Source'->>'repo' = $3 and run_sequence = any($4::bigint[])`,
		chain.Source.Test, chain.ID, chain.Source.Repo, sequences)
	if err != nil {
		return indexVerification{}, err
	}
	type issuedRun struct{ id, target string }
	var sequence int64
	var run issuedRun
	issued := make(map[int64]issuedRun, len(sequences))
	if _, err := pgx.ForEachRow(rows, []any{&sequence, &run.id, &run.target}, func() error {
		issued[sequence] = run
		return nil
	}); err != nil {
		return indexVerification{}, err
	}
	var firstIssued int64
	if missingWatermark && len(issued) < len(sequences) && index.ReadSeedReceipts != nil {
		if err := tx.QueryRow(ctx, `select coalesce(min(run_sequence), 0) from codegraph_runs
			where test = $1 and chain_id = $2`, chain.Source.Test, chain.ID).Scan(&firstIssued); err != nil {
			return indexVerification{}, err
		}
	}
	var needsSeeds bool
	allowsLegacySeed := func(generation string, sequence int64) bool {
		if sequence >= firstIssued {
			return false
		}
		if legacy == nil || legacy.err != nil {
			needsSeeds = true
			return true
		}
		_, ok := legacy.generations[generation]
		return ok
	}
	var unverifiedEntries error
	var untargeted []string
	for _, entry := range index.Entries {
		if entry.RunSequence <= watermark {
			continue
		}
		run, ok := issued[entry.RunSequence]
		if ok && run.id == entry.Run && run.target != "" && run.target == entry.Commit {
			continue
		}
		if ok && run.id == entry.Run && run.target == "" {
			// A direct-route run learns its target from its Job's source record; until the
			// scheduler has read it, the run's entries are unverified, not a mismatch.
			untargeted = append(untargeted, run.id)
			unverifiedEntries = errors.Join(unverifiedEntries, fmt.Errorf("%s: UNKNOWN: run %s has recorded no target for its entry at sequence %d",
				region, run.id, entry.RunSequence))
			continue
		}
		if !ok && entry.Run == "fixture-"+entry.Generation && allowsLegacySeed(entry.Generation, entry.RunSequence) {
			continue
		}
		return indexVerification{sequence: entry.RunSequence, mismatch: true}, nil
	}
	unverified := unverifiedEntries
	for _, entry := range index.Retired {
		if entry.RunSequence <= watermark {
			continue
		}
		run, ok := issued[entry.RunSequence]
		if ok && run.id == entry.Run && run.target != "" && run.target == entry.Commit {
			continue
		}
		if ok && run.id == entry.Run && run.target == "" && entry.Commit != "" {
			untargeted = append(untargeted, run.id)
			unverified = errors.Join(unverified, fmt.Errorf("%s: UNKNOWN: run %s has recorded no target for its retired entry at sequence %d",
				region, run.id, entry.RunSequence))
			continue
		}
		legacyRetirement := entry.Run == "" && entry.Commit == ""
		if ok && run.target != "" && legacyRetirement {
			proved, err := recordedRegionalPublication(ctx, tx, run.id, region, entry.Generation)
			if err != nil {
				return indexVerification{}, err
			}
			if !proved {
				unverified = errors.Join(unverified, fmt.Errorf("%s: UNKNOWN: retired generation %s at sequence %d lacks a verified publication receipt",
					region, entry.Generation, entry.RunSequence))
			}
			continue
		}
		seedIdentity := legacyRetirement || entry.Run == "fixture-"+entry.Generation
		if !ok && seedIdentity && allowsLegacySeed(entry.Generation, entry.RunSequence) {
			continue
		}
		return indexVerification{sequence: entry.RunSequence, mismatch: true}, nil
	}
	if needsSeeds || unverified != nil || index.ConflictingSequences {
		return indexVerification{needsSeeds: needsSeeds, unverified: unverified, untargeted: untargeted}, nil
	}
	return indexVerification{sequence: highest}, nil
}

func verifyInitializerEntries(ctx context.Context, tx pgx.Tx, chain chainState, state [2]BucketState, receipts SeedReceipts) error {
	for i, region := range indexRegions {
		index := state[i].Index
		if index == nil || index.Bucket == "" || index.ConflictingSequences {
			return fmt.Errorf("chain %s: UNKNOWN: %s initializer index observation missing or conflicting", chain.ID, region)
		}
		seeded := make(map[string]bool, len(receipts[i]))
		for _, generation := range receipts[i] {
			seeded[generation] = true
		}
		issued := IndexObservation{Bucket: index.Bucket}
		for _, entry := range index.Entries {
			if !seeded[entry.Generation] || entry.Run != "fixture-"+entry.Generation {
				issued.Entries = append(issued.Entries, entry)
			}
		}
		for _, entry := range index.Retired {
			legacySeed := entry.Run == "" && entry.Commit == ""
			if !seeded[entry.Generation] || (!legacySeed && entry.Run != "fixture-"+entry.Generation) {
				issued.Retired = append(issued.Retired, entry)
			}
		}
		proof, err := verifyRegionalIndex(ctx, tx, chain, region, &issued, nil)
		if err := errors.Join(err, proof.unverified); err != nil {
			return fmt.Errorf("chain %s: verify %s initializer history: %w", chain.ID, region, err)
		}
		if proof.mismatch {
			return fmt.Errorf("chain %s: UNKNOWN: %w: %s initializer index entry at sequence %d has no matching issued run or seed receipt",
				chain.ID, errIndexHistoryMismatch, region, proof.sequence)
		}
	}
	return nil
}

func haltSequenceHistory(ctx context.Context, tx pgx.Tx, chain Chain) error {
	_, err := tx.Exec(ctx, `update codegraph_chains set state = 'failing', last_error = $3 where test = $1 and chain_id = $2`,
		chain.Source.Test, chain.ID, sequenceHistoryLost)
	return err
}

func (s *Scheduler) checkSequenceHistory(ctx context.Context, address Chain, observations regionalIndexHistory) ([2]error, error) {
	var unavailable [2]error
	if observations.empty() {
		return unavailable, nil
	}
	seedEvidence := make(map[*IndexObservation]*legacySeedEvidence)
	// sourceTargets holds each run whose source record was read, with the read's problem.
	sourceTargets := make(map[string]error)
	for {
		var chain chainState
		var incident error
		var needSeeds []*IndexObservation
		var needTargets []string
		unavailable = [2]error{}
		err := duty.WatchedLeaseTransaction(ctx, s.db, func(tx pgx.Tx) error {
			if err := lockTenant(ctx, tx, address.Source.Test); err != nil {
				return err
			}
			var err error
			chain, err = readChain(tx.QueryRow(ctx, selectChains+` where c.test = $1 and c.chain_id = $2`, address.Source.Test, address.ID))
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil || chain.needsIndexBootstrap || chain.lastError == sequenceHistoryLost ||
				!sameIndexStorage(chain, JobRequest{Source: address.Source, Engine: address.Engine}) {
				return err
			}
			type verifiedIndex struct {
				region   string
				index    *IndexObservation
				sequence int64
			}
			var verified []verifiedIndex
			for i, region := range indexRegions {
				for _, index := range observations[i] {
					legacy := seedEvidence[index]
					result, err := verifyRegionalIndex(ctx, tx, chain, region, index, legacy)
					if err != nil {
						return fmt.Errorf("verify %s index history for chain %s: %w", region, chain.ID, err)
					}
					if result.mismatch {
						if err := haltSequenceHistory(ctx, tx, chain.Chain); err != nil {
							return err
						}
						incident = fmt.Errorf("chain %s: UNKNOWN: %w: %s index entry at sequence %d does not match an issued run (last issued %d)",
							chain.ID, errIndexHistoryMismatch, region, result.sequence, chain.lastSequence)
						return nil
					}
					unavailable[i] = errors.Join(unavailable[i], result.unverified)
					for _, run := range result.untargeted {
						if problem, read := sourceTargets[run]; read {
							unavailable[i] = errors.Join(unavailable[i], problem)
						} else if !slices.Contains(needTargets, run) {
							needTargets = append(needTargets, run)
						}
					}
					if result.needsSeeds {
						if legacy == nil {
							needSeeds = append(needSeeds, index)
						} else {
							unavailable[i] = errors.Join(unavailable[i], fmt.Errorf("%s: UNKNOWN: legacy index seed proof: %w", region, legacy.err))
						}
					} else if result.sequence > 0 {
						verified = append(verified, verifiedIndex{region, index, result.sequence})
					}
				}
			}
			if len(needSeeds) != 0 || len(needTargets) != 0 {
				return nil
			}
			for _, record := range verified {
				if err := saveIndexWatermark(ctx, tx, chain.Chain, record.region, record.index, record.sequence); err != nil {
					return fmt.Errorf("save %s index watermark for chain %s: %w", record.region, chain.ID, err)
				}
			}
			return nil
		})
		if err != nil {
			return unavailable, err
		}
		if incident != nil {
			s.ports.ObserveFailure(chain.Chain, sequenceHistoryLost)
			return unavailable, incident
		}
		if len(needSeeds) == 0 && len(needTargets) == 0 {
			return unavailable, nil
		}
		for _, run := range needTargets {
			sourceTargets[run] = s.adoptSourceTarget(ctx, run)
		}
		for _, index := range needSeeds {
			if seedEvidence[index] == nil {
				proof := readLegacySeedEvidence(ctx, index)
				seedEvidence[index] = &proof
			}
		}
	}
}
