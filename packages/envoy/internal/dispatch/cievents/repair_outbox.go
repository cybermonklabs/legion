package cievents

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

const outboxAnswersPerPass = 1000

const outboxAnswersPerCheck = 50

func (s *RepairStep) storeAndPublish(ctx context.Context, stop *streamStop, d receiptDebt, through int64, answer lanerepair.Read,
	fields lanerepair.Fields) error {
	owner, repo, _ := strings.Cut(d.object.Repo, "/")
	subject := contracts.GithubCIRepairSubject(owner, repo)
	inputs, err := s.Publisher.Prepare(answer, fields)
	if err != nil {
		return err
	}
	ids, err := s.storeAnswers(ctx, d, through, subject, inputs)
	if err != nil || s.stopBeforePublish != nil && s.stopBeforePublish() {
		return err
	}
	if err := s.streamRoom(ctx, stop); err != nil {
		return err
	}
	return s.publishStored(ctx, subject, ids, inputs)
}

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
		return s.endLeaseIn(write, tx, o, d.epoch, through)
	})
}

func (s *RepairStep) publishStored(ctx context.Context, subject string, ids []string, inputs []contracts.RepairInput) error {
	if s.publishRefused != nil {
		if err := s.publishRefused(); err != nil {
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

func (s *RepairStep) publishOutbox(ctx context.Context, stop *streamStop) error {
	type stored struct {
		id, subject string
		answer      []byte
	}
	rows, err := collect(ctx, s.Pool, `select message_id, subject, answer from ci_repair_outbox
		order by stored_at, message_id limit $1`,
		func(r *stored) []any { return []any{&r.id, &r.subject, &r.answer} }, outboxAnswersPerPass)
	if err != nil {
		return err
	}
	for i, r := range rows {
		if i%outboxAnswersPerCheck == 0 && s.streamRoom(ctx, stop) != nil {
			return ctx.Err()
		}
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
