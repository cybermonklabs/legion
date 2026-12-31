package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const receiptNeed = "11"

type receiptKey struct {
	repo, headSHA, kind string
	objectID            int64
	context             string
	attempt             int32
	streamEpoch         int64
	delivery            string
}

func receiptKeyOf(msg Message) (receiptKey, bool) {
	r := msg.Receipt
	attempt := int32(0)
	switch r.Kind {
	case contracts.GithubCheckRun, contracts.GithubCheckSuite, contracts.GithubStatusKind:
		if r.Attempt != 0 {
			return receiptKey{}, false
		}
	case contracts.GithubWorkflowJob:
	case contracts.GithubWorkflowRun:
		if r.Attempt == 0 || r.Attempt > math.MaxInt32 {
			return receiptKey{}, false
		}
		attempt = int32(r.Attempt)
	default:
		return receiptKey{}, false
	}
	if r.ObjectID > math.MaxInt64 || r.Repository.ID > math.MaxInt64 || r.Attempt > math.MaxInt32 ||
		msg.StreamSeq > math.MaxInt64 || r.RawSequence > math.MaxInt64 {
		return receiptKey{}, false
	}
	return receiptKey{repo: strings.ToLower(r.Repository.FullName), headSHA: r.HeadSHA, kind: r.Kind, objectID: int64(r.ObjectID),
		context: r.Context, attempt: attempt, streamEpoch: r.RawEpoch, delivery: r.DeliveryGUID}, true
}

const storeReceipts = `insert into ci_receipt_debts
	(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq,
		received_at, claimed_through, answered_through, receipt_seq, raw_stream)
	select r.repo, r.repository_id, r.head_sha, r.kind, r.object_id, r.context, r.attempt, r.delivery_guid, r.stream_epoch, r.raw_seq,
		r.received_at, held.claimed, held.answered, r.receipt_seq, r.raw_stream
	from unnest($1::text[], $2::bigint[], $3::text[], $4::text[], $5::bigint[], $6::text[], $7::integer[], $8::text[], $9::bigint[],
		$10::bigint[], $11::timestamptz[], $12::bigint[], $13::text[]) as r (repo, repository_id, head_sha, kind, object_id, context,
		attempt, delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream)
	cross join lateral (
		select coalesce(max(d.claimed_through), 0) as claimed, coalesce(max(d.answered_through), 0) as answered,
			exists (select 1 from applied_deliveries a where a.delivery_id = r.delivery_guid and a.effect = 'ci_' || r.kind
				and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect)) as applied
		from ci_receipt_debts d where d.repo = r.repo and d.head_sha = r.head_sha and d.kind = r.kind and d.object_id = r.object_id
			and d.context = r.context and d.attempt = r.attempt and d.stream_epoch = r.stream_epoch and d.raw_stream = r.raw_stream
	) held
	where not held.applied
	on conflict do nothing
	returning repo, head_sha, kind, object_id, context, attempt, stream_epoch, delivery_guid`

func applyReceipts(ctx context.Context, tx pgx.Tx, msgs []Message) ([]Applied, error) {
	applied := make([]Applied, len(msgs))
	first := map[receiptKey]int{}
	var repos, heads, kinds, names, deliveries, rawStreams []string
	var repositories, objects, epochs, rawSeqs, receiptSeqs []int64
	var attempts []int32
	var received []time.Time
	for i, msg := range msgs {
		key, counts := receiptKeyOf(msg)
		if _, copied := first[key]; !counts || copied {
			continue
		}
		first[key] = i
		r := msg.Receipt
		rawStream := r.RawStream
		if rawStream == "" {
			rawStream = bus.Stream
		}
		repos, heads, kinds, names = append(repos, key.repo), append(heads, key.headSHA), append(kinds, key.kind), append(names, key.context)
		deliveries, rawStreams = append(deliveries, key.delivery), append(rawStreams, rawStream)
		repositories, objects = append(repositories, int64(r.Repository.ID)), append(objects, key.objectID)
		epochs, rawSeqs = append(epochs, key.streamEpoch), append(rawSeqs, int64(r.RawSequence))
		receiptSeqs, attempts = append(receiptSeqs, int64(msg.StreamSeq)), append(attempts, key.attempt)
		received = append(received, msg.PublishedAt)
	}
	if len(first) == 0 {
		return applied, nil
	}
	rows, err := tx.Query(ctx, storeReceipts, repos, repositories, heads, kinds, objects, names, attempts, deliveries, epochs,
		rawSeqs, received, receiptSeqs, rawStreams)
	if err != nil {
		return applied, err
	}
	var key receiptKey
	_, err = pgx.ForEachRow(rows, []any{&key.repo, &key.headSHA, &key.kind, &key.objectID, &key.context, &key.attempt, &key.streamEpoch,
		&key.delivery}, func() error {
		applied[first[key]] = Applied{Repo: key.repo, SHA: key.headSHA, Changed: true}
		return nil
	})
	return applied, err
}

type receiptDebt struct {
	object     lanerepair.Object
	epoch      int64
	rawSeq     int64
	receiptSeq int64
	delivery   string
}

func applyReceiptGaps(records []headRecord) {
	for i := range records {
		record := &records[i]
		for j, name := range record.lane.receiptContexts {
			record.Missing = append(record.Missing, Gap{
				Name:       name,
				Reason:     GapCICopyNotApplied,
				FromStatus: record.lane.receiptFromStatus[j],
			})
			if name != "" {
				record.Statuses = slices.DeleteFunc(record.Statuses, func(st cievidence.Status) bool { return st.Context == name })
			}
		}
	}
}

func finishReceipt(ctx context.Context, tx pgx.Tx, msg Message, applied []Applied) error {
	i, answer := receiptAnswer(msg, applied)
	if answer == nil {
		return nil
	}
	tag, err := tx.Exec(ctx, answer.sql, answer.args...)
	if err == nil && tag.RowsAffected() > 0 {
		applied[i].Changed = true
	}
	return err
}

func receiptAnswer(msg Message, applied []Applied) (int, *write) {
	r := msg.Repair
	if r == nil || !r.IsRead() || r.Status != http.StatusOK || r.Phase == contracts.RepairPhaseToken || r.TooLarge ||
		r.BoundaryEpoch <= 0 || r.Boundary > math.MaxInt64 || len(r.Body) == 0 {
		return 0, nil
	}
	legacy := r.BoundaryEpoch == msg.StreamEpoch && r.Boundary < msg.StreamSeq
	dedicated := r.Need == receiptNeed
	if !legacy && !dedicated {
		return 0, nil
	}
	i := slices.IndexFunc(applied, func(a Applied) bool { return strings.EqualFold(a.Repo, r.Repo) && a.SHA == r.HeadSHA })
	if i < 0 || !receiptAnswerMatches(r.Kind, r.ObjectID, r.Attempt, r.ObjectName, r.HeadSHA, r.Body) {
		return 0, nil
	}
	return i, &write{sql: `update ci_receipt_debts set answered_through = greatest(answered_through, $8)
		where repo = lower($1) and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
			and stream_epoch = $7 and answered_through < $8 and raw_seq <= $8
			and ((raw_stream = $9 and $10) or
				(raw_stream = $11 and $12 and claimed_through = $8 and exists (select 1 from ci_event_positions
					where durable = $13 and worker = 0 and stream_epoch = $7)))`, args: []any{
		r.Repo, r.HeadSHA, r.Kind, r.ObjectID, r.ObjectName, r.Attempt, r.BoundaryEpoch, int64(r.Boundary),
		bus.Stream, legacy, cievidence.CopiesStream, dedicated, copyPositionKey(cievidence.CopiesStream)}}
}

func receiptAnswerMatches(kind string, id int64, attempt int, name, sha string, body json.RawMessage) bool {
	if kind == contracts.GithubStatusKind {
		a, err := contracts.DecodeStatusListAnswer(body)
		return err == nil && slices.ContainsFunc(a.Statuses, func(s contracts.StatusObservation) bool { return s.Context == name })
	}
	var answer struct {
		ID      int64  `json:"id"`
		Attempt int    `json:"run_attempt"`
		HeadSHA string `json:"head_sha"`
		Status  string `json:"status"`
	}
	return json.Unmarshal(body, &answer) == nil && answer.ID == id && answer.HeadSHA == sha && answer.Status != "" &&
		(attempt == 0 || answer.Attempt == attempt)
}

type receiptDatabaseError struct {
	cause error
}

func (e *receiptDatabaseError) Error() string {
	return e.cause.Error()
}

func (e *receiptDatabaseError) Unwrap() error {
	return e.cause
}

func (s *RepairStep) readExpiredReceipt(ctx context.Context, d receiptDebt, interior bool) (bool, error) {
	o := d.object
	var claimedTo int64
	answer, sent, err := s.Publisher.ReadInEpoch(ctx, o, RepairCaller, d.epoch, func(boundary uint64) (bool, error) {
		if boundary < uint64(d.rawSeq) || boundary > math.MaxInt64 {
			return false, fmt.Errorf("CI receipt repair cannot prove the read's boundary")
		}
		claimed, err := s.claimExpiredReceipt(ctx, d, int64(boundary), interior)
		if claimed {
			claimedTo = int64(boundary)
		}
		return claimed, err
	})
	if !sent && claimedTo != 0 {
		release, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_, releaseErr := s.Pool.Exec(release, `update ci_receipt_debts set claimed_through = 0
			where repo = $1 and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
				and stream_epoch = $7 and claimed_through = $8 and raw_stream = $9`,
			o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, d.epoch, claimedTo, s.Publisher.CopyStream())
		if releaseErr != nil {
			releaseErr = &receiptDatabaseError{cause: releaseErr}
		}
		err = errors.Join(err, releaseErr)
	}
	if err != nil {
		return sent, fmt.Errorf("%s: %w", unreadReceiptResult(0, err), err)
	}
	if !sent {
		return false, nil
	}
	if answer.BoundaryEpoch != d.epoch || answer.Boundary < uint64(d.rawSeq) || len(answer.Answers) != 1 {
		return sent, fmt.Errorf("CI receipt repair cannot prove the read's boundary or object")
	}
	a := answer.Answers[0]
	if a.Status == http.StatusOK && !a.TooLarge && !receiptAnswerMatches(o.Kind, o.ID, o.Attempt, o.Name, o.HeadSHA, a.Body) {
		return sent, fmt.Errorf("unreadable: GitHub answer does not contain the receipted object")
	}
	_, err = s.Publisher.PublishRead(ctx, answer, lanerepair.Fields{Reason: contracts.RepairOverdue, Need: receiptNeed})
	if a.Status != http.StatusOK || a.TooLarge {
		return sent, errors.Join(err, fmt.Errorf("%s: GitHub object HTTP %d", unreadReceiptResult(a.Status, nil), a.Status))
	}
	return sent, err
}

func unreadReceiptResult(status int, err error) string {
	if _, limited := githubapp.AsRateLimit(err); limited || status == http.StatusTooManyRequests {
		return "rate_limited"
	}
	var refused *githubapp.StatusError
	if errors.As(err, &refused) {
		status = refused.Status
	}
	if errors.Is(err, githubapp.ErrNoInstallation) || status == http.StatusForbidden || status == http.StatusUnauthorized {
		return "denied"
	}
	return "unreadable"
}

func (s *RepairStep) claimExpiredReceipt(ctx context.Context, d receiptDebt, through int64, interior bool) (bool, error) {
	o := d.object
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, &receiptDatabaseError{cause: err}
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := lockReceiptObject(ctx, tx, fmt.Sprintf("ci-loss:%s:%d:%v", s.Publisher.CopyStream(), d.epoch, receiptObjectKey(o))); err != nil {
		return false, &receiptDatabaseError{cause: err}
	}
	tag, err := tx.Exec(ctx, `update ci_receipt_debts d set claimed_through = $9
		where d.repo = $1 and d.head_sha = $2 and d.kind = $3 and d.object_id = $4
			and d.context = $5 and d.attempt = $6 and d.stream_epoch = $7 and d.claimed_through < d.raw_seq and d.raw_seq <= $9
			and d.raw_stream = $14
			and exists (select 1 from ci_event_positions p where p.durable = $13 and p.worker = 0 and p.stream_epoch = $7)
			and ($11 or exists (select 1 from ci_loss_recovery l where l.stream_epoch = $7 and l.phase = 'ready'
				and $8 between l.first_seq and l.last_seq))
			and not exists (select 1 from ci_receipt_debts prior where prior.repo = $1
				and (prior.kind <> 'status' or prior.head_sha = $2) and prior.kind = $3 and prior.object_id = $4
				and prior.context = $5 and prior.attempt = $6 and prior.stream_epoch = $7
				and prior.raw_stream = $14
				and prior.claimed_through > 0 and prior.claimed_through >= $8)
			and not exists (select 1 from ci_event_parked p where p.delivery = $10 and p.kind = $3 and p.reason in ('no_handler', 'lock_conflict'))
			and exists (select 1 from ci_receipt_uncovered u where
				(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch) =
				($1, $2, $3, $4, $5, $6, $7)
				and u.raw_seq = $8 and u.delivery_guid = $10 and u.claimed_through < u.raw_seq
				and u.raw_stream = $14
				and (not $11 or (u.receipt_seq = $12 and u.receipt_seq > u.raw_seq)))`,
		o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, d.epoch, d.rawSeq, through, d.delivery, interior,
		d.receiptSeq, copyPositionKey(s.Publisher.CopyStream()), s.Publisher.CopyStream())
	if err != nil {
		return false, &receiptDatabaseError{cause: err}
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return false, &receiptDatabaseError{cause: err}
	}
	return true, nil
}

func lockReceiptObject(ctx context.Context, tx pgx.Tx, key string) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, key)
}
