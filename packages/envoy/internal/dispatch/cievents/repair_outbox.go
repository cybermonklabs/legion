package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

type stagedRepairAnswer struct {
	key           repairKey
	gen           int64
	leaseUntil    time.Time
	statusCreated *time.Time
	statusID      *int64
	insufficient  bool
	endReads      bool
}

func (s *RepairStep) stageRepairAnswer(ctx context.Context, d receiptDebt, in contracts.RepairInput,
	insufficient bool) (*stagedRepairAnswer, error) {
	data, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	pending := stagedRepairAnswer{key: claimKey(s.Publisher.CopyStream(), d), gen: in.ClaimGeneration,
		statusCreated: d.statusCreated, statusID: d.statusID, insufficient: insufficient}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	err = pgx.BeginFunc(write, s.Pool, func(tx pgx.Tx) error {
		args := append(pending.key.args(), pending.gen, int64(in.Boundary))
		if err := tx.QueryRow(write, `select claim_until from ci_receipt_repairs
			where (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key) = ($1,$2,$3,$4,$5,$6,$7,$8)
				and claim_gen = $9 and claim_through = $10 and claim_until < 'infinity' for update`, args...).Scan(&pending.leaseUntil); err != nil {
			return err
		}
		if insufficient {
			var err error
			pending.endReads, err = s.countUnproved(write, tx, d, pending.gen, int64(in.Boundary))
			if err != nil {
				return err
			}
		}
		if _, err := tx.Exec(write, `insert into ci_repair_outbox (raw_stream, stream_epoch, repo, kind, object_id, context,
			attempt, head_key, claim_gen, lease_until, status_created_at, status_id, insufficient, end_reads, answer)
			values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
			append(pending.key.args(), pending.gen, pending.leaseUntil, pending.statusCreated, pending.statusID,
				pending.insufficient, pending.endReads, data)...); err != nil {
			return err
		}
		_, err := tx.Exec(write, `update ci_receipt_repairs set claim_until = 'infinity', updated_at = clock_timestamp()
			where (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key) = ($1,$2,$3,$4,$5,$6,$7,$8)
				and claim_gen = $9 and claim_through = $10`, args...)
		return err
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &pending, nil
}

func (s *RepairStep) publishStagedAnswer(ctx context.Context, pending stagedRepairAnswer,
	in contracts.RepairInput) (contracts.RepairInput, error) {
	published, err := s.Publisher.PublishPreparedRead(ctx, in, func(bodiless contracts.RepairInput) error {
		data, err := json.Marshal(bodiless)
		if err != nil {
			return err
		}
		write, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		var gen int64
		if err := s.Pool.QueryRow(write, `update ci_repair_outbox set answer = $2 where claim_gen = $1 returning claim_gen`,
			pending.gen, data).Scan(&gen); err != nil {
			return &receiptDatabaseError{cause: err}
		}
		return nil
	})
	if err != nil || s.stopAfterStore != nil && s.stopAfterStore() {
		return published, err
	}
	if err := s.acknowledgeRepairAnswer(ctx, pending, published); err != nil {
		return published, &receiptDatabaseError{cause: err}
	}
	return published, nil
}

func (s *RepairStep) acknowledgeRepairAnswer(ctx context.Context, pending stagedRepairAnswer, in contracts.RepairInput) error {
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	return pgx.BeginFunc(write, s.Pool, func(tx pgx.Tx) error {
		key := pending.key
		if err := lockRepairKeys(write, tx, []repairKey{key}); err != nil {
			return err
		}
		tag, err := tx.Exec(write, `delete from ci_repair_outbox where claim_gen = $1`, pending.gen)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		end := terminalAnswer(in)
		if end != "" {
			if err := endReceipt(write, tx, key, in.HeadSHA, pending.statusCreated, pending.statusID, int64(in.Boundary), end); err != nil {
				return err
			}
		}
		until := &pending.leaseUntil
		if end != "" || pending.endReads {
			until = nil
		}
		covering := in.Status == http.StatusOK && in.Phase != contracts.RepairPhaseToken && !in.TooLarge && !pending.insufficient
		_, err = tx.Exec(write, `update ci_receipt_repairs
			set claim_through = case when $10::timestamptz is null then 0 else claim_through end,
				claim_until = case when $11 then clock_timestamp() + $12::bigint * interval '1 microsecond' else $10 end,
				answer_stored_at = case when $11 then clock_timestamp() end, updated_at = clock_timestamp()
			where (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key) = ($1,$2,$3,$4,$5,$6,$7,$8)
				and claim_gen = $9 and claim_through > 0`,
			append(key.args(), pending.gen, until, covering, CIRepairStoredAnswerLease.Microseconds())...)
		return err
	})
}

func (s *RepairStep) publishOutbox(ctx context.Context) error {
	gens, err := collect(ctx, s.Pool, `select claim_gen from ci_repair_outbox order by stored_at, claim_gen limit $1`,
		func(gen *int64) []any { return []any{gen} }, CIRepairReadsPerPass)
	if err != nil {
		return err
	}
	var failures error
	for _, gen := range gens {
		if ctx.Err() != nil {
			return errors.Join(failures, ctx.Err())
		}
		if err := s.replayRepairAnswer(ctx, gen); err != nil {
			failures = errors.Join(failures, fmt.Errorf("publish the stored answer for claim %d: %w", gen, err))
		}
	}
	return failures
}

func (s *RepairStep) replayRepairAnswer(ctx context.Context, gen int64) error {
	pending := stagedRepairAnswer{gen: gen}
	k := &pending.key
	var data []byte
	err := s.Pool.QueryRow(ctx, `select raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key,
		lease_until, status_created_at, status_id, insufficient, end_reads, answer from ci_repair_outbox where claim_gen = $1`, gen).
		Scan(&k.stream, &k.epoch, &k.repo, &k.kind, &k.id, &k.context, &k.attempt, &k.head,
			&pending.leaseUntil, &pending.statusCreated, &pending.statusID, &pending.insufficient, &pending.endReads, &data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var in contracts.RepairInput
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}
	if in.ClaimGeneration != gen {
		return fmt.Errorf("stored answer names claim %d", in.ClaimGeneration)
	}
	if _, err := s.publishStagedAnswer(ctx, pending, in); err != nil {
		return err
	}
	s.log().Info("dispatch ci loss recovery: published a stored answer", "message_id", contracts.RepairMessageID(in),
		"kind", in.Kind, "repo", in.Repo, "object_id", in.ObjectID, "claim_generation", gen)
	return nil
}
