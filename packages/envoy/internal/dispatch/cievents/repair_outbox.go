package cievents

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

// storeAnswers stores inputs, the messages that publish the answer of d's read, in ci_repair_outbox
// and ends the read's lease (claimed_at 'infinity'), in one transaction under the object's lock, and
// answers each message's id. From its commit the answer is published by this read or, if this
// process stops first, by a later pass (publishOutbox), and no pass releases the claim for a second
// read. Where it fails, the claim keeps its lease and is released once the lease lapses.
func (s *RepairStep) storeAnswers(ctx context.Context, d receiptDebt, through int64, subject string,
	inputs []contracts.RepairInput) ([]string, error) {
	o, stream := d.object, s.Publisher.CopyStream()
	ids := make([]string, len(inputs))
	answers := make([][]byte, len(inputs))
	for i, in := range inputs {
		answer, err := json.Marshal(in)
		if err != nil {
			return nil, fmt.Errorf("store the answer of %s %d of %s: %w", o.Kind, o.ID, o.Repo, err)
		}
		ids[i], answers[i] = contracts.RepairMessageID(in), answer
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptReleaseTimeout)
	defer cancel()
	return ids, pgx.BeginFunc(write, s.Pool, func(tx pgx.Tx) error {
		if err := lockReceiptObject(write, tx, receiptLockKey(stream, d.epoch, o)); err != nil {
			return err
		}
		if _, err := tx.Exec(write, `insert into ci_repair_outbox (message_id, subject, answer, repo, head_sha, kind,
				object_id, context, attempt, stream_epoch, raw_stream, claimed_through)
			select t.id, $3, t.answer, $4, $5, $6, $7, $8, $9, $10, $11, $12
			from unnest($1::text[], $2::bytea[]) as t(id, answer)
			on conflict (message_id) do nothing`,
			ids, answers, subject, o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, d.epoch, stream, through); err != nil {
			return err
		}
		_, err := tx.Exec(write, `update ci_receipt_debts set claimed_at = 'infinity'
			where repo = $1 and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
				and stream_epoch = $7 and claimed_through = $8 and raw_stream = $9`,
			o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, d.epoch, through, stream)
		return err
	})
}

// publishStored publishes inputs, stored under ids (storeAnswers), on subject, and deletes their rows
// once the broker has stored every one. A publish that fails leaves the rows for the next pass.
func (s *RepairStep) publishStored(ctx context.Context, subject string, ids []string, inputs []contracts.RepairInput) error {
	if s.publishRefused != nil {
		if err := s.publishRefused(subject); err != nil {
			return err
		}
	}
	if _, _, err := s.Publisher.PublishInputs(ctx, subject, inputs); err != nil {
		return err
	}
	if s.stopAfterStore != nil && s.stopAfterStore() {
		return nil
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptReleaseTimeout)
	defer cancel()
	_, err := s.Pool.Exec(write, `delete from ci_repair_outbox where message_id = any($1)`, ids)
	return err
}

// publishOutbox publishes, oldest first and at most CIRepairMostReadsPerPass of them, the answers
// that reads stored and did not see the broker store, each under the message id it was stored with,
// which the stream's duplicate window keeps to one copy, and deletes each row once the broker has
// stored it. A row whose answer does not decode is logged and kept.
func (s *RepairStep) publishOutbox(ctx context.Context) error {
	type stored struct {
		id, subject string
		answer      []byte
	}
	rows, err := collect(ctx, s.Pool, `select message_id, subject, answer from ci_repair_outbox
		order by stored_at, message_id limit $1`,
		func(r *stored) []any { return []any{&r.id, &r.subject, &r.answer} }, CIRepairMostReadsPerPass)
	if err != nil {
		return err
	}
	for _, r := range rows {
		var in contracts.RepairInput
		if err := json.Unmarshal(r.answer, &in); err != nil {
			s.log().Error("dispatch ci loss recovery: a stored answer does not decode and stays unpublished",
				"message_id", r.id, "error", err)
			continue
		}
		if err := s.publishStored(ctx, r.subject, []string{r.id}, []contracts.RepairInput{in}); err != nil {
			return fmt.Errorf("publish the stored answer %s: %w", r.id, err)
		}
		s.log().Info("dispatch ci loss recovery: published a stored answer", "message_id", r.id,
			"kind", in.Kind, "repo", in.Repo, "object_id", in.ObjectID)
	}
	return nil
}
