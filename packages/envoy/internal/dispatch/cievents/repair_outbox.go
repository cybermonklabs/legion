package cievents

import (
	"cmp"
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

// CIRepairOutboxBytes is how many bytes of answers ci_repair_outbox holds before a pass reads no more lost
// objects. An answer stays there until the intake applied it, so where the intake stands still nothing else
// bounds the table: the stream's own stops end once its messages are dropped by age.
const CIRepairOutboxBytes = 1 << 30

var errOutboxFull = errors.New("the stored answers take too many bytes for these reads")

const answerApplied = `(exists (select 1 from applied_deliveries a where a.delivery_id = o.message_id)
		and not exists (select 1 from ci_event_held h where h.delivery_id = o.message_id)
	or exists (select 1 from ci_event_parked p where p.delivery = o.message_id))`

const outboxAnswersPerCheck = 50

type storedAnswer struct {
	id, subject string
	object      lanerepair.Object
	input       contracts.RepairInput
	bytes       int
}

type publishAnswers func(ctx context.Context, stop *streamStop, answers []storedAnswer, mayGoOn func() bool) (published []string, err error)

func (s *RepairStep) prepared(answer lanerepair.Read, fields lanerepair.Fields) ([]storedAnswer, error) {
	owner, repo, _ := strings.Cut(answer.Object.Repo, "/")
	subject := contracts.GithubCIRepairSubject(owner, repo)
	inputs, err := s.Publisher.Prepare(answer, fields)
	if err != nil {
		return nil, err
	}
	answers := make([]storedAnswer, len(inputs))
	for i, in := range inputs {
		bytes, err := s.Publisher.StoredBytes(subject, in)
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
	_, err := s.publishStored(ctx, &r.pass.lostStop, s.aroundStored(answers), func() bool { return true })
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
	published, err := s.aroundPublish(s.publishInOrder)(ctx, stop, answers, mayGoOn)
	if len(published) == 0 {
		return 0, err
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptReleaseTimeout)
	defer cancel()
	_, markErr := s.Pool.Exec(write, `update ci_repair_outbox set published_again = published_at is not null, published_at = $2
		where message_id = any($1)`, published, s.now())
	return len(published), errors.Join(err, markErr)
}

func (s *RepairStep) publishInOrder(ctx context.Context, stop *streamStop, answers []storedAnswer, mayGoOn func() bool) ([]string, error) {
	var published []string
	for i, answer := range answers {
		if !mayGoOn() {
			break
		}
		if i%outboxAnswersPerCheck == 0 {
			if err := s.streamRoom(ctx, stop); err != nil {
				return published, err
			}
		}
		s.runBeforeAnswer()
		if _, _, err := s.Publisher.PublishInputs(ctx, answer.subject, []contracts.RepairInput{answer.input}); err != nil {
			return published, err
		}
		published = append(published, answer.id)
	}
	return published, nil
}

func (s *RepairStep) tendOutbox(ctx context.Context, p *repairPass, lostBefore time.Time) error {
	if _, err := s.Pool.Exec(ctx, `delete from ci_repair_outbox o where `+answerApplied); err != nil {
		return fmt.Errorf("delete the applied answers: %w", err)
	}
	if err := s.readLostAnswersAgain(ctx, lostBefore); err != nil {
		return err
	}
	var bytes int64
	if err := s.Pool.QueryRow(ctx, `select coalesce(sum(octet_length(answer)), 0) from ci_repair_outbox`).Scan(&bytes); err != nil {
		return fmt.Errorf("read how many bytes the stored answers take: %w", err)
	}
	if limit := cmp.Or(s.outboxBytes, CIRepairOutboxBytes); bytes >= limit {
		p.outboxStop.held = errOutboxFull
		s.log().Warn("dispatch ci repair: the stored answers take too many bytes, so the pass reads no lost object",
			"answer_bytes", bytes, "limit_bytes", limit)
	}
	return nil
}

func (s *RepairStep) readLostAnswersAgain(ctx context.Context, lostBefore time.Time) error {
	type lostAnswer struct {
		object         lanerepair.Object
		epoch, through int64
	}
	lost, err := collect(ctx, s.Pool, `select distinct repo, head_sha, kind, object_id, context, attempt, stream_epoch, claimed_through
		from ci_repair_outbox where published_again and published_at < $1 and raw_stream = $2
		order by stream_epoch, claimed_through, repo, head_sha, kind, object_id, context, attempt`, func(l *lostAnswer) []any {
		return []any{&l.object.Repo, &l.object.HeadSHA, &l.object.Kind, &l.object.ID, &l.object.Name, &l.object.Attempt, &l.epoch, &l.through}
	}, lostBefore, s.Publisher.CopyStream())
	if err != nil {
		return fmt.Errorf("list the answers that the stream lost twice: %w", err)
	}
	for len(lost) != 0 {
		epoch, through := lost[0].epoch, lost[0].through
		var objects []lanerepair.Object
		for len(lost) != 0 && len(objects) < claimsPerRelease && lost[0].epoch == epoch && lost[0].through == through {
			objects, lost = append(objects, lost[0].object), lost[1:]
		}
		write, cancel := context.WithTimeout(ctx, receiptReleaseTimeout)
		err := pgx.BeginFunc(write, s.Pool, func(tx pgx.Tx) error {
			if err := s.lockReceiptObjects(write, tx, epoch, objects); err != nil {
				return err
			}
			if _, err := tx.Exec(write, `delete from ci_repair_outbox d using `+claimedObjects, s.claimsOf(objects, epoch, through)...); err != nil {
				return err
			}
			_, err := tx.Exec(write, `update ci_receipt_debts d set claimed_at = clock_timestamp() - $10::bigint * interval '1 microsecond'
				from `+claimedObjects+` and d.claimed_at = 'infinity' and d.claimed_through > d.answered_through`,
				append(s.claimsOf(objects, epoch, through), (CIRepairClaimLease+time.Minute).Microseconds())...)
			return err
		})
		cancel()
		if err != nil {
			return fmt.Errorf("give %d objects back whose answers the stream lost twice: %w", len(objects), err)
		}
		for _, o := range objects {
			s.log().Warn("dispatch ci loss recovery: the stream lost an answer twice, so its object is read again", "kind", o.Kind,
				"repo", o.Repo, "head_sha", o.HeadSHA, "object_id", o.ID, "object_name", o.Name, "attempt", o.Attempt)
		}
	}
	return nil
}

func (s *RepairStep) publishOutbox(ctx context.Context, stop *streamStop, lostBefore, until time.Time) error {
	type stored struct {
		id, subject string
		answer      []byte
		at          time.Time
	}
	mayGoOn := func() bool { return time.Now().Before(until) }
	for last := (stored{}); ; {
		rows, err := collect(ctx, s.Pool, `select message_id, subject, answer, stored_at from ci_repair_outbox
			where (published_at is null or not published_again and published_at < $4) and (stored_at, message_id) > ($2, $3)
			order by stored_at, message_id limit $1`,
			func(r *stored) []any { return []any{&r.id, &r.subject, &r.answer, &r.at} }, outboxAnswersPerPortion, last.at, last.id, lostBefore)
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
