package codegraphsched

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

func (s *Scheduler) advanceRetirements(ctx context.Context, now time.Time) error {
	for _, test := range [...]bool{false, true} {
		if s.testOnly && !test {
			continue
		}
		if err := writeTenant(ctx, s.db, test, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `
				update codegraph_engines set state = 'retired'
				where test = $1 and state <> 'retired' and retire_at <= $2`, test, now); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `
				update codegraph_runs r set state = 'superseded', outcome = 'source or engine disabled', finished_at = $2
				from codegraph_chains c join codegraph_sources s using (test, repository_id)
				join codegraph_engines e on (c.test, c.engine_hash) = (e.test, e.hash)
				where (r.test, r.chain_id) = (c.test, c.chain_id) and r.test = $1
				and r.state = 'open' and r.kind in ('update','full','initialize-index')
				and (not s.enabled or s.authorization_only or e.state not in ('preparing','active')
				     or r.request->'Source'->>'defaultBranch' is distinct from s.default_branch
				     or r.request->'Source'->>'repo' is distinct from s.repo
				     or r.request->'Source'->'repositoryId' is distinct from to_jsonb(s.repository_id))
				and not exists (select 1 from codegraph_attempts a where a.run_id = r.run_id and a.finished_at is null)`, test, now)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Scheduler) scheduleMaintenance(ctx context.Context, now time.Time) error {
	chains, err := readChains(ctx, s.db, `where not c.gc_stopped and (not $2 or c.test) and
		((e.state = 'retired' and c.retired_at is null) or (e.state <> 'broken' and c.next_gc_at <= $1))`, now, s.testOnly)
	if err != nil {
		return err
	}
	var errs []error
	for _, candidate := range chains {
		err := writeTenant(ctx, s.db, candidate.Source.Test, func(tx pgx.Tx) error {
			chain, err := readChain(tx.QueryRow(ctx, selectChains+` where c.test = $1 and c.chain_id = $2`, candidate.Source.Test, candidate.ID))
			if err != nil || chain.gcStopped || chain.Engine.State == Broken {
				return err
			}
			if held, err := jobHeld(ctx, tx, chain.Source.Test, chain.ID, KindBucketGC, s.now()); err != nil || held {
				return err
			}
			if chain.Engine.State == Retired && chain.retiredAt == nil {
				return scheduleRetirement(ctx, tx, chain, now)
			}
			if chain.nextGC.After(now) {
				return nil
			}
			request := chain.request(KindBucketGC)
			started, err := enqueueAuxiliary(ctx, tx, request, "bucket-gc:"+chain.ID, now)
			if err != nil || !started {
				return err
			}
			_, err = tx.Exec(ctx, `update codegraph_chains set next_gc_at = $3 where test = $1 and chain_id = $2`, request.Test, request.ChainID, now.Add(gcInterval))
			return err
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("schedule maintenance for chain %s: %w", candidate.ID, err))
		}
	}
	return errors.Join(errors.Join(errs...), s.scheduleWithdrawals(ctx, now))
}

func scheduleRetirement(ctx context.Context, tx pgx.Tx, chain chainState, now time.Time) error {
	var busy bool
	if err := tx.QueryRow(ctx, `select exists (
		select 1 from codegraph_runs r join codegraph_chains c using (test, chain_id)
		where r.state = 'open' and c.test = $1 and c.engine_hash = $2
		  and (r.kind in ('update','full') or (r.kind = 'initialize-index' and r.chain_id = $3))
	)`, chain.Source.Test, chain.Engine.Hash, chain.ID).Scan(&busy); err != nil || busy {
		return err
	}
	_, err := enqueueAuxiliary(ctx, tx, chain.request(KindRetire), "retire:"+chain.ID, now)
	return err
}

func enqueueAuxiliary(ctx context.Context, tx pgx.Tx, request JobRequest, key string, now time.Time) (bool, error) {
	var exists bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from codegraph_runs where test = $1 and work_key = $2 and state = 'open')`, request.Test, key).Scan(&exists); err != nil || exists {
		return false, err
	}
	_, err := insertRun(ctx, tx, request, key, now)
	return err == nil, err
}

type withdrawal struct {
	test       bool
	generation string
	chainID    string
}

func (s *Scheduler) scheduleWithdrawals(ctx context.Context, now time.Time) error {
	rows, err := s.db.Query(ctx, `select test, generation::text, coalesce(chain_id::text, '')
		from codegraph_withdrawals where finished_at is null and (not $1 or test) order by requested_at, generation`, s.testOnly)
	if err != nil {
		return err
	}
	pending, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (withdrawal, error) {
		var w withdrawal
		err := row.Scan(&w.test, &w.generation, &w.chainID)
		return w, err
	})
	if err != nil {
		return err
	}
	var errs []error
	for _, request := range pending {
		if err := s.scheduleWithdrawal(ctx, request, now); err != nil {
			errs = append(errs, fmt.Errorf("schedule withdrawal of %s: %w", request.generation, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Scheduler) scheduleWithdrawal(ctx context.Context, request withdrawal, now time.Time) error {
	key := "withdraw:" + request.generation
	var open bool
	if err := s.db.QueryRow(ctx, `select exists (select 1 from codegraph_runs where test = $1 and work_key = $2 and state = 'open')`, request.test, key).Scan(&open); err != nil || open {
		return err
	}
	chainID := request.chainID
	if chainID == "" {
		err := s.db.QueryRow(ctx, `select r.chain_id::text from codegraph_runs r join codegraph_attempts a using (run_id)
			where r.test = $1 and r.kind in ('full','update') and (
				a.result->'pods' @> jsonb_build_array($2::text) or exists (
					select 1 from jsonb_each(coalesce(nullif(a.result->'buckets', 'null'::jsonb), '{}'::jsonb)) b
					where b.value->>'entry' = $2))
			order by a.created_at limit 1`, request.test, request.generation).Scan(&chainID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	chains, err := readChains(ctx, s.db, `where c.test = $1 and (nullif($2, '') is null or c.chain_id::text = $2)`, request.test, chainID)
	if err != nil {
		return err
	}
	var errs []error
	for _, chain := range chains {
		state, err := s.ports.ReadState(ctx, chain.Chain)
		errs = append(errs, err)
		if chainID == "" && !generationKnown(state, request.generation) {
			continue
		}
		return errors.Join(errors.Join(errs...), writeTenant(ctx, s.db, request.test, func(tx pgx.Tx) error {
			updated, err := tx.Exec(ctx, `update codegraph_withdrawals set chain_id = $3 where test = $1 and generation = $2
				and finished_at is null and (chain_id is null or chain_id = $3)`, request.test, request.generation, chain.ID)
			if err != nil || updated.RowsAffected() == 0 {
				return err
			}
			if bothMarked(state, request.generation) {
				_, err := tx.Exec(ctx, `update codegraph_withdrawals set finished_at = $3 where test = $1 and generation = $2`, request.test, request.generation, now)
				return err
			}
			job := chain.request(KindWithdraw)
			job.Generation = request.generation
			_, err = enqueueAuxiliary(ctx, tx, job, key, now)
			return err
		}))
	}
	return errors.Join(errs...)
}

func bothMarked(state [2]BucketState, generation string) bool {
	return state[0].Readable && state[1].Readable &&
		slices.Contains(state[0].Withdrawn, generation) && slices.Contains(state[1].Withdrawn, generation)
}

func generationKnown(state [2]BucketState, generation string) bool {
	for _, bucket := range state {
		if bucket.Readable && (slices.Contains(bucket.Withdrawn, generation) || bucket.RunSequences[generation] > 0 ||
			bucket.Newest != nil && bucket.Newest.Generation == generation) {
			return true
		}
	}
	return false
}
