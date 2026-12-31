package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const outboxAnswersPerPortion = 1000

const outboxAnswersPerCheck = 50

type storedAnswer struct {
	id, subject string
	object      lanerepair.Object
	input       contracts.RepairInput
	bytes       int
}

func (s *RepairStep) prepared(answer lanerepair.Read, fields lanerepair.Fields) ([]storedAnswer, error) {
	owner, repo, _ := strings.Cut(answer.Object.Repo, "/")
	subject := contracts.GithubCIRepairSubject(owner, repo)
	inputs, err := s.Publisher.Prepare(answer, fields)
	if err != nil {
		return nil, err
	}
	answers := make([]storedAnswer, len(inputs))
	for i, in := range inputs {
		bytes, err := lanerepair.StoredBytes(subject, in)
		if err != nil {
			return nil, err
		}
		answers[i] = storedAnswer{id: contracts.RepairMessageID(in), subject: subject, object: answer.Object, input: in, bytes: bytes}
	}
	return answers, nil
}

func (s *RepairStep) storeAndPublish(ctx context.Context, r *installationReads, epoch, through int64, answers []storedAnswer,
	unanswered []lanerepair.Object) error {
	if err := s.storeAnswers(ctx, epoch, through, answers, unanswered); err != nil {
		return err
	}
	for _, answer := range answers {
		r.counts.lostBytes.Add(int64(answer.bytes))
	}
	if s.stopBeforePublish != nil && s.stopBeforePublish() {
		return nil
	}
	_, err := s.publishStored(ctx, &r.pass.lostStop, answers, func() bool { return true })
	return err
}

func (s *RepairStep) storeAnswers(ctx context.Context, epoch, through int64, answers []storedAnswer, unanswered []lanerepair.Object) error {
	objects := make([]lanerepair.Object, len(answers))
	ids, subjects, bodies := make([]string, len(answers)), make([]string, len(answers)), make([][]byte, len(answers))
	for i, answer := range answers {
		body, err := json.Marshal(answer.input)
		if err != nil {
			return fmt.Errorf("store the answer of %s %d of %s: %w", answer.object.Kind, answer.object.ID, answer.object.Repo, err)
		}
		objects[i], ids[i], subjects[i], bodies[i] = answer.object, answer.id, answer.subject, body
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptReleaseTimeout)
	defer cancel()
	stored := func() error {
		return pgx.BeginFunc(write, s.Pool, func(tx pgx.Tx) error {
			if err := s.lockReceiptObjects(write, tx, epoch, slices.Concat(objects, unanswered)); err != nil {
				return err
			}
			if _, err := tx.Exec(write, `insert into ci_repair_outbox (repo, head_sha, kind, object_id, context, attempt,
					message_id, subject, answer, stream_epoch, claimed_through, raw_stream)
				select a.*, $10, $11, $12 from unnest($1::text[], $2::text[], $3::text[], $4::bigint[], $5::text[], $6::int[],
					$7::text[], $8::text[], $9::bytea[]) as a
				on conflict (message_id) do nothing`,
				append(objectColumns(objects), ids, subjects, bodies, epoch, through, s.Publisher.CopyStream())...); err != nil {
				return err
			}
			return s.leaseClaimsIn(write, tx, epoch, through, objects, unanswered)
		})
	}
	err := stored()
	if store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
		err = stored()
	}
	return err
}

func (s *RepairStep) publishStored(ctx context.Context, stop *streamStop, answers []storedAnswer, mayGoOn func() bool) (sent int, err error) {
	if len(answers) == 0 {
		return 0, nil
	}
	if s.publishRefused != nil {
		if err := s.publishRefused(); err != nil {
			return 0, err
		}
	}
	var published []string
	for i, answer := range answers {
		if !mayGoOn() {
			break
		}
		if i%outboxAnswersPerCheck == 0 {
			if err = s.streamRoom(ctx, stop); err != nil {
				break
			}
		}
		if s.beforeEachAnswer != nil {
			s.beforeEachAnswer()
		}
		if _, _, err = s.Publisher.PublishInputs(ctx, answer.subject, []contracts.RepairInput{answer.input}); err != nil {
			break
		}
		published = append(published, answer.id)
	}
	if len(published) == 0 || s.stopAfterStore != nil && s.stopAfterStore() {
		return len(published), err
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptReleaseTimeout)
	defer cancel()
	_, deleteErr := s.Pool.Exec(write, `delete from ci_repair_outbox where message_id = any($1)`, published)
	return len(published), errors.Join(err, deleteErr)
}

func (s *RepairStep) publishOutbox(ctx context.Context, stop *streamStop, until time.Time) error {
	type stored struct {
		id, subject string
		answer      []byte
		at          time.Time
	}
	mayGoOn := func() bool { return time.Now().Before(until) }
	for last := (stored{}); ; {
		rows, err := collect(ctx, s.Pool, `select message_id, subject, answer, stored_at from ci_repair_outbox
			where (stored_at, message_id) > ($2, $3) order by stored_at, message_id limit $1`,
			func(r *stored) []any { return []any{&r.id, &r.subject, &r.answer, &r.at} }, outboxAnswersPerPortion, last.at, last.id)
		if err != nil {
			return err
		}
		for page := range slices.Chunk(rows, outboxAnswersPerCheck) {
			var answers []storedAnswer
			for _, r := range page {
				answer := storedAnswer{id: r.id, subject: r.subject}
				if err := json.Unmarshal(r.answer, &answer.input); err != nil {
					s.log().Error("dispatch ci loss recovery: a stored answer does not decode and stays unpublished",
						"message_id", r.id, "error", err)
					continue
				}
				answers = append(answers, answer)
			}
			sent, err := s.publishStored(ctx, stop, answers, mayGoOn)
			for _, answer := range answers[:sent] {
				s.log().Info("dispatch ci loss recovery: published a stored answer", "message_id", answer.id,
					"kind", answer.input.Kind, "repo", answer.input.Repo, "object_id", answer.input.ObjectID)
			}
			if errors.Is(err, errStreamFull) {
				return ctx.Err()
			} else if err != nil {
				return fmt.Errorf("publish %d stored answers from %s on: %w", len(answers), answers[0].id, err)
			}
			if !mayGoOn() {
				return nil
			}
		}
		if len(rows) < outboxAnswersPerPortion {
			return nil
		}
		last = rows[len(rows)-1]
	}
}
