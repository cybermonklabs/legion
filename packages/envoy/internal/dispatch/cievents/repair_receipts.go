package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const receiptNeed = "11"

func applyReceipt(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
	var applied Applied
	r := msg.Receipt
	attempt := int32(0)
	switch r.Kind {
	case contracts.GithubCheckRun, contracts.GithubCheckSuite, contracts.GithubStatusKind:
		if r.Attempt != 0 {
			return applied, nil
		}
	case contracts.GithubWorkflowJob:
	case contracts.GithubWorkflowRun:
		if r.Attempt == 0 || r.Attempt > math.MaxInt32 {
			return applied, nil
		}
		attempt = int32(r.Attempt)
	default:
		return applied, nil
	}
	if r.ObjectID > math.MaxInt64 || r.Repository.ID > math.MaxInt64 || r.Attempt > math.MaxInt32 ||
		msg.StreamSeq > math.MaxInt64 || r.RawSequence > math.MaxInt64 {
		return applied, nil
	}
	rawStream := r.RawStream
	if rawStream == "" {
		rawStream = bus.Stream // Decode accepts the legacy receipt only on this transport.
	}
	var claimed int64
	err := tx.QueryRow(ctx, `insert into ci_receipt_debts
		(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq,
			received_at, claimed_through, answered_through, receipt_seq, raw_stream, claimed_at, lease_through, answer_after)
		select $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, held.claimed, held.answered, $12, $13, held.claimed_at,
			held.lease_through, held.answer_after
		from (
			select coalesce(max(c.claimed_through), 0) as claimed, max(c.claimed_at) as claimed_at,
				max(c.lease_through) as lease_through, max(c.answer_after) as answer_after,
				coalesce((select max(answered_through) from ci_receipt_debts where repo = $1 and head_sha = $3
					and kind = $4 and object_id = $5 and context = $6 and attempt = $7 and stream_epoch = $9
					and raw_stream = $13), 0) as answered
			from (
				select claimed_through, claimed_at, lease_through, answer_after
				from ci_receipt_debts where repo = $1 and head_sha = $3 and kind = $4 and object_id = $5
					and context = $6 and attempt = $7 and stream_epoch = $9 and raw_stream = $13
				order by claimed_through desc, claimed_at asc nulls first
				limit 1
			) c
		) held
		where not exists (
			select 1 from applied_deliveries a where a.delivery_id = $8 and a.effect = 'ci_' || $4
				and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect))
		on conflict do nothing
		returning claimed_through`,
		strings.ToLower(r.Repository.FullName), int64(r.Repository.ID), r.HeadSHA, r.Kind, int64(r.ObjectID),
		r.Context, attempt, r.DeliveryGUID, r.RawEpoch, int64(r.RawSequence), msg.PublishedAt, int64(msg.StreamSeq), rawStream).Scan(&claimed)
	if errors.Is(err, pgx.ErrNoRows) {
		return applied, nil
	}
	if err != nil {
		return applied, err
	}
	applied = Applied{Repo: strings.ToLower(r.Repository.FullName), SHA: r.HeadSHA, Changed: true}
	if claimed == 0 {
		return applied, nil
	}
	object := lanerepair.Object{Kind: r.Kind, Repo: strings.ToLower(r.Repository.FullName), HeadSHA: r.HeadSHA,
		ID: int64(r.ObjectID), Attempt: int(attempt), Name: r.Context}
	if err := lockReceiptObject(ctx, tx, receiptLockKey(rawStream, r.RawEpoch, object)); err != nil {
		return applied, err
	}
	_, err = tx.Exec(ctx, `update ci_receipt_debts n set (claimed_through, claimed_at, lease_through, answer_after) = (
			select coalesce(max(c.claimed_through), 0), max(c.claimed_at), max(c.lease_through), max(c.answer_after) from (
				select o.claimed_through, o.claimed_at, o.lease_through, o.answer_after
				from ci_receipt_debts o where o.repo = n.repo and o.head_sha = n.head_sha and o.kind = n.kind
					and o.object_id = n.object_id and o.context = n.context and o.attempt = n.attempt
					and o.stream_epoch = n.stream_epoch and o.raw_stream = n.raw_stream
					and (o.delivery_guid, o.raw_seq) <> (n.delivery_guid, n.raw_seq)
				order by o.claimed_through desc, o.claimed_at asc nulls first
				limit 1
			) c)
		where n.repo = $1 and n.head_sha = $2 and n.kind = $3 and n.object_id = $4 and n.context = $5 and n.attempt = $6
			and n.stream_epoch = $7 and n.raw_stream = $8 and n.delivery_guid = $9 and n.raw_seq = $10`,
		object.Repo, r.HeadSHA, r.Kind, int64(r.ObjectID), r.Context, attempt, r.RawEpoch, rawStream, r.DeliveryGUID,
		int64(r.RawSequence))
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
	r := msg.Repair
	if r == nil || !r.IsRead() || r.Status != http.StatusOK || r.Phase == contracts.RepairPhaseToken || r.TooLarge ||
		r.BoundaryEpoch <= 0 || r.Boundary > math.MaxInt64 || len(r.Body) == 0 {
		return nil
	}
	legacy := r.BoundaryEpoch == msg.StreamEpoch && r.Boundary < msg.StreamSeq
	dedicated := r.Need == receiptNeed
	if !legacy && !dedicated {
		return nil
	}
	i := slices.IndexFunc(applied, func(a Applied) bool { return strings.EqualFold(a.Repo, r.Repo) && a.SHA == r.HeadSHA })
	if i < 0 || !receiptAnswerMatches(r.Kind, r.ObjectID, r.Attempt, r.ObjectName, r.HeadSHA, r.Body) {
		return nil
	}
	tag, err := tx.Exec(ctx, `update ci_receipt_debts set answered_through = greatest(answered_through, $8)
		where repo = lower($1) and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
			and stream_epoch = $7 and answered_through < $8 and raw_seq <= $8
			and ((raw_stream = $9 and $10) or
				(raw_stream = $11 and $12 and exists (select 1 from ci_event_positions
					where durable = $13 and worker = 0 and stream_epoch = $7)))`,
		r.Repo, r.HeadSHA, r.Kind, r.ObjectID, r.ObjectName, r.Attempt, r.BoundaryEpoch, int64(r.Boundary),
		bus.Stream, legacy, cievidence.CopiesStream, dedicated, copyPositionKey(cievidence.CopiesStream))
	if err == nil && tag.RowsAffected() > 0 {
		applied[i].Changed = true
	}
	return err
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

var errNotInTheAnswer = errors.New("unreadable: GitHub answer does not contain the receipted object")

type receiptDatabaseError struct {
	cause error
}

func (e *receiptDatabaseError) Error() string {
	return e.cause.Error()
}

func (e *receiptDatabaseError) Unwrap() error {
	return e.cause
}

func (s *RepairStep) readExpiredReceipt(ctx context.Context, stream *streamStop, d receiptDebt, interior bool, stop func()) (bool, error) {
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
	_, limited := githubapp.AsRateLimit(err)
	if limited && stop != nil {
		stop()
	}
	if (!sent || limited) && claimedTo != 0 {
		err = errors.Join(err, s.giveClaimsBack(ctx, d.epoch, claimedTo, []lanerepair.Object{o}))
	}
	if err != nil {
		return sent, fmt.Errorf("%s: %w", unreadReceiptResult(0, err), err)
	}
	if !sent {
		return false, nil
	}
	if answer.BoundaryEpoch != d.epoch || answer.Boundary < uint64(d.rawSeq) || len(answer.Answers) != 1 {
		return true, fmt.Errorf("CI receipt repair cannot prove the read's boundary or object")
	}
	a := answer.Answers[0]
	if a.Status == http.StatusOK && !a.TooLarge && !receiptAnswerMatches(o.Kind, o.ID, o.Attempt, o.Name, o.HeadSHA, a.Body) {
		return true, errNotInTheAnswer
	}
	fields := lanerepair.Fields{Reason: contracts.RepairOverdue, Need: receiptNeed}
	if a.Status < http.StatusInternalServerError {
		var answers []storedAnswer
		if answers, err = s.prepared(answer, fields); err == nil {
			err = s.storeAndPublish(ctx, stream, d.epoch, claimedTo, answers, nil)
		}
	} else if err = s.streamRoom(ctx, stream); err == nil {
		_, err = s.Publisher.PublishRead(ctx, answer, fields)
	}
	if a.Status != http.StatusOK || a.TooLarge {
		return true, errors.Join(err, fmt.Errorf("%s: GitHub object HTTP %d", unreadReceiptResult(a.Status, nil), a.Status))
	}
	return true, err
}

func (s *RepairStep) endClaimLease(ctx context.Context, o lanerepair.Object, epoch, through int64) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.lockReceiptObjects(ctx, tx, epoch, []lanerepair.Object{o}); err != nil {
			return err
		}
		return s.leaseClaimsIn(ctx, tx, epoch, through, []lanerepair.Object{o}, nil)
	})
}

const claimedObjects = `unnest($1::text[], $2::text[], $3::text[], $4::bigint[], $5::text[], $6::int[]) with ordinality
	as a(repo, head_sha, kind, object_id, context, attempt, n)
	where d.repo = a.repo and d.head_sha = a.head_sha and d.kind = a.kind and d.object_id = a.object_id and d.context = a.context
		and d.attempt = a.attempt and d.stream_epoch = $7 and d.claimed_through = $8 and d.raw_stream = $9`

func (s *RepairStep) leaseClaimsIn(ctx context.Context, tx pgx.Tx, epoch, through int64, answered, unanswered []lanerepair.Object) error {
	_, err := tx.Exec(ctx, `update ci_receipt_debts d set lease_through = $8,
		claimed_at = case when a.n <= $10 then 'infinity' else clock_timestamp() end
		from `+claimedObjects, append(s.claimsOf(slices.Concat(answered, unanswered), epoch, through), len(answered))...)
	return err
}

func (s *RepairStep) giveClaimsBack(ctx context.Context, epoch, through int64, objects []lanerepair.Object) error {
	release, cancel := context.WithTimeout(context.WithoutCancel(ctx), receiptReleaseTimeout)
	defer cancel()
	if err := pgx.BeginFunc(release, s.Pool, func(tx pgx.Tx) error {
		if err := s.lockReceiptObjects(release, tx, epoch, objects); err != nil {
			return err
		}
		_, err := tx.Exec(release, `update ci_receipt_debts d set claimed_through = 0, claimed_at = null, lease_through = null, answer_after = null
			from `+claimedObjects, s.claimsOf(objects, epoch, through)...)
		return err
	}); err != nil {
		return &receiptDatabaseError{cause: err}
	}
	return nil
}

func (s *RepairStep) claimsOf(objects []lanerepair.Object, epoch, through int64) []any {
	return append(objectColumns(objects), epoch, through, s.Publisher.CopyStream())
}

func objectColumns(objects []lanerepair.Object) []any {
	repos, shas, kinds, names := make([]string, len(objects)), make([]string, len(objects)), make([]string, len(objects)), make([]string, len(objects))
	ids, attempts := make([]int64, len(objects)), make([]int32, len(objects))
	for i, o := range objects {
		repos[i], shas[i], kinds[i], ids[i], names[i], attempts[i] = o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, int32(o.Attempt)
	}
	return []any{repos, shas, kinds, ids, names, attempts}
}

const timeOlderClaims = `update ci_receipt_debts set claimed_at = clock_timestamp(), lease_through = claimed_through, answer_after = null
	where raw_stream = $1 and claimed_through > 0 and claimed_through > answered_through
		and (claimed_at is null or lease_through is distinct from claimed_through)`

const answerStart = `case when bool_or(answer_after is null or lease_through is distinct from claimed_through) then null
		else min(answer_after) end`

const lapsedClaims = `select repo, head_sha, kind, object_id, context, attempt, stream_epoch, claimed_through, ` + answerStart + `
	from ci_receipt_debts
	where raw_stream = $1 and claimed_through > 0 and claimed_through > answered_through
	group by repo, head_sha, kind, object_id, context, attempt, stream_epoch, claimed_through
	having bool_or(lease_through = claimed_through and claimed_at < clock_timestamp() - $2::bigint * interval '1 microsecond')
	order by min(claimed_at) filter (where lease_through = claimed_through), repo, head_sha, kind, object_id, context, attempt,
		stream_epoch, claimed_through`

const claimAnswerStart = `select ` + answerStart + ` from ci_receipt_debts
	where repo = $1 and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
		and stream_epoch = $7 and raw_stream = $8 and claimed_through = $9 and claimed_through > answered_through`

const releaseLapsedClaim = `update ci_receipt_debts set claimed_through = 0, claimed_at = null, lease_through = null, answer_after = null
	where repo = $1 and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
		and stream_epoch = $7 and raw_stream = $8 and claimed_through = $9 and claimed_through > answered_through
		and (lease_through is distinct from claimed_through or claimed_at is null
			or claimed_at < clock_timestamp() - $10::bigint * interval '1 microsecond')
	returning raw_seq, coalesce(receipt_seq, 0), delivery_guid`

const receiptAnswerSearchReads = 1000

const receiptAnswerSearchWait = 10 * time.Second

const receiptAnswerSearchShare = 4

const receiptAnswerClockSkew = 5 * time.Minute

func (s *RepairStep) claimLease() time.Duration {
	if s.ClaimLease > 0 {
		return s.ClaimLease
	}
	return CIRepairClaimLease
}

func (s *RepairStep) answerClockSkew() time.Duration {
	if s.AnswerClockSkew > 0 {
		return s.AnswerClockSkew
	}
	return receiptAnswerClockSkew
}

type answerSearch struct {
	next, end uint64
	start     time.Time
}

type answerSearchKey struct {
	object  lanerepair.Object
	epoch   int64
	through int64
}

func (s *RepairStep) releaseLapsedClaims(ctx context.Context) error {
	stream, lease := s.Publisher.CopyStream(), s.claimLease().Microseconds()
	if _, err := s.Pool.Exec(ctx, timeOlderClaims, stream); err != nil {
		return err
	}
	type lapsed struct {
		object  lanerepair.Object
		epoch   int64
		through int64
		start   *time.Time
	}
	claims, err := collect(ctx, s.Pool, lapsedClaims, func(c *lapsed) []any {
		return []any{&c.object.Repo, &c.object.HeadSHA, &c.object.Kind, &c.object.ID, &c.object.Name, &c.object.Attempt,
			&c.epoch, &c.through, &c.start}
	}, stream, lease)
	if err != nil {
		return err
	}
	lapsedNow := make(map[answerSearchKey]bool, len(claims))
	for _, c := range claims {
		lapsedNow[answerSearchKey{c.object, c.epoch, c.through}] = true
	}
	s.mu.Lock()
	maps.DeleteFunc(s.searches, func(key answerSearchKey, _ answerSearch) bool { return !lapsedNow[key] })
	s.mu.Unlock()
	var until time.Time
	if deadline, ok := ctx.Deadline(); ok {
		now := time.Now()
		until = now.Add(deadline.Sub(now) / receiptAnswerSearchShare)
	}
	for i, c := range claims {
		o, start := c.object, answerStartOf(c.start)
		bound := time.Now().Add(receiptAnswerSearchWait)
		if !until.IsZero() {
			if !time.Now().Before(until) {
				s.log().Info("dispatch ci loss recovery: lapsed claims wait for the next pass", "claims", len(claims)-i)
				break
			}
			bound = earliest(bound, until)
		}
		search, cancel := context.WithDeadline(ctx, bound)
		stored, over, err := s.searchStoredAnswer(search, o, c.epoch, c.through, start)
		bounded := search.Err() != nil
		cancel()
		switch {
		case err != nil && !bounded:
			s.log().Warn("dispatch ci loss recovery: a lapsed claim stays until its answer can be looked for",
				"kind", o.Kind, "repo", o.Repo, "object_id", o.ID, "error", err)
			continue
		case !over:
			s.log().Info("dispatch ci loss recovery: a lapsed claim's answer is looked for again in the next pass",
				"kind", o.Kind, "repo", o.Repo, "object_id", o.ID)
			continue
		}
		write, cancel := context.WithTimeout(ctx, receiptReleaseTimeout)
		var moved bool
		if stored {
			err = s.endClaimLease(write, o, c.epoch, c.through)
		} else {
			err = pgx.BeginFunc(write, s.Pool, func(tx pgx.Tx) error {
				if err := lockReceiptObject(write, tx, receiptLockKey(stream, c.epoch, o)); err != nil {
					return err
				}
				var now *time.Time
				if err := tx.QueryRow(write, claimAnswerStart, o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, c.epoch,
					stream, c.through).Scan(&now); err != nil {
					return err
				}
				if moved = earlierStart(answerStartOf(now), start); moved {
					return nil
				}
				released, err := collect(write, tx, releaseLapsedClaim, func(p *lossPosition) []any {
					return []any{&p.raw, &p.receipt, &p.guid}
				}, o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, c.epoch, stream, c.through, lease)
				if err != nil {
					return err
				}
				return rewindLossCursors(write, tx, c.epoch, released)
			})
		}
		cancel()
		switch {
		case err != nil:
			s.log().Warn("dispatch ci loss recovery: a lapsed claim stays for the next pass", "kind", o.Kind,
				"repo", o.Repo, "object_id", o.ID, "error", err)
		case stored:
			s.log().Info("dispatch ci loss recovery: a lapsed claim's answer is stored, so the claim stays", "kind", o.Kind,
				"repo", o.Repo, "sha", o.HeadSHA, "object_id", o.ID, "attempt", o.Attempt, "context", o.Name)
		case moved:
			s.log().Info("dispatch ci loss recovery: a lapsed claim's answer is looked for again in the next pass, from an earlier start",
				"kind", o.Kind, "repo", o.Repo, "object_id", o.ID)
		default:
			s.log().Info("dispatch ci loss recovery: released a lapsed claim", "kind", o.Kind, "repo", o.Repo,
				"sha", o.HeadSHA, "object_id", o.ID, "attempt", o.Attempt, "context", o.Name)
		}
	}
	return nil
}

func earliest(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func answerStartOf(at *time.Time) time.Time {
	if at == nil {
		return time.Time{}
	}
	return *at
}

func earlierStart(a, b time.Time) bool {
	if a.IsZero() || b.IsZero() {
		return a.IsZero() && !b.IsZero()
	}
	return a.Before(b)
}

func (s *RepairStep) searchStoredAnswer(ctx context.Context, o lanerepair.Object, epoch, boundary int64,
	start time.Time) (found, over bool, err error) {
	owner, repo, _ := strings.Cut(o.Repo, "/")
	subject := contracts.GithubCIRepairSubject(owner, repo)
	key := answerSearchKey{o, epoch, boundary}
	s.mu.Lock()
	search, started := s.searches[key]
	s.mu.Unlock()
	if started && earlierStart(start, search.start) {
		search.next, search.start = 0, start
	}
	if !started {
		end, err := s.Publisher.Bus.LastStoredSequence(ctx, subject)
		if err != nil || end == 0 {
			return false, err == nil, err
		}
		search = answerSearch{end: end, start: start}
	}
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if over {
			delete(s.searches, key)
			return
		}
		if s.searches == nil {
			s.searches = map[answerSearchKey]answerSearch{}
		}
		s.searches[key] = search
	}()
	for reads := 0; search.next <= search.end; reads++ {
		if reads == receiptAnswerSearchReads {
			return false, false, nil
		}
		var m bus.StoredMessage
		switch {
		case search.next != 0:
			m, err = s.Publisher.Bus.NextStoredMessage(ctx, subject, search.next)
		case search.start.IsZero():
			m, err = s.Publisher.Bus.NextStoredMessage(ctx, subject, 1)
		default:
			m, err = s.Publisher.Bus.FirstStoredMessageSince(ctx, subject, search.start.Add(-s.answerClockSkew()))
		}
		if errors.Is(err, nats.ErrMsgNotFound) || err == nil && m.Sequence > search.end {
			return false, true, nil
		}
		if err != nil {
			return false, false, err
		}
		search.next = m.Sequence + 1
		if storedAnswerOf(m, o, epoch, boundary) {
			return true, true, nil
		}
	}
	return false, true, nil
}

func storedAnswerOf(m bus.StoredMessage, o lanerepair.Object, epoch, boundary int64) bool {
	var envelope contracts.Envelope
	if json.Unmarshal(m.Data, &envelope) != nil {
		return false
	}
	r, err := contracts.DecodeCIRepair([]byte(envelope.Payload))
	return err == nil && r.IsRead() && r.Need == receiptNeed && r.BoundaryEpoch == epoch && r.Boundary == uint64(boundary) &&
		r.Kind == o.Kind && strings.EqualFold(r.Repo, o.Repo) && r.HeadSHA == o.HeadSHA && r.ObjectName == o.Name &&
		r.Attempt == o.Attempt && (o.Kind == contracts.GithubStatusKind || r.ObjectID == o.ID) &&
		r.Status < http.StatusInternalServerError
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
	claimed := false
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := s.lockReceiptObjects(ctx, tx, d.epoch, []lanerepair.Object{d.object}); err != nil {
			return err
		}
		places, err := s.claimReceiptsIn(ctx, tx, []receiptDebt{d}, through, interior, 0)
		claimed = len(places) != 0
		return err
	})
	if err != nil {
		return false, &receiptDatabaseError{cause: err}
	}
	return claimed, nil
}

func (s *RepairStep) claimPage(ctx context.Context, debts []receiptDebt, through int64, interior bool) (claimed, busy []int, err error) {
	epoch, stream := debts[0].epoch, s.Publisher.CopyStream()
	keys := make([]string, len(debts))
	for i, d := range debts {
		keys[i] = receiptLockKey(stream, epoch, d.object)
	}
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		type lock struct {
			place int
			taken bool
		}
		locks, err := collect(ctx, tx, `select n::int - 1, pg_try_advisory_xact_lock(hashtextextended(k, 0))
			from unnest($1::text[]) with ordinality as t(k, n)`, func(l *lock) []any { return []any{&l.place, &l.taken} }, keys)
		if err != nil {
			return err
		}
		var free []receiptDebt
		var places []int
		for _, l := range locks {
			if l.taken {
				free, places = append(free, debts[l.place]), append(places, l.place)
			} else {
				busy = append(busy, l.place)
			}
		}
		if len(free) == 0 {
			return nil
		}
		taken, err := s.claimReceiptsIn(ctx, tx, free, through, interior, s.claimLease())
		for _, i := range taken {
			claimed = append(claimed, places[i])
		}
		return err
	})
	if err != nil {
		return nil, nil, &receiptDatabaseError{cause: err}
	}
	return claimed, busy, nil
}

func (s *RepairStep) claimReceiptsIn(ctx context.Context, tx pgx.Tx, debts []receiptDebt, through int64, interior bool,
	leaseGone time.Duration) ([]int, error) {
	objects := make([]lanerepair.Object, len(debts))
	raws, receipts, deliveries := make([]int64, len(debts)), make([]int64, len(debts)), make([]string, len(debts))
	for i, d := range debts {
		objects[i], raws[i], receipts[i], deliveries[i] = d.object, d.rawSeq, d.receiptSeq, d.delivery
	}
	stream := s.Publisher.CopyStream()
	places, err := collect(ctx, tx, `with claim_time as materialized (select clock_timestamp() as stamp)
		update ci_receipt_debts d set claimed_through = $11, claimed_at = claim_time.stamp - $15::bigint * interval '1 microsecond',
			lease_through = $11, answer_after = claim_time.stamp
		from claim_time, unnest($1::text[], $2::text[], $3::text[], $4::bigint[], $5::text[], $6::int[], $7::bigint[], $8::bigint[], $9::text[])
			with ordinality as a(repo, head_sha, kind, object_id, context, attempt, raw_seq, receipt_seq, delivery, n)
		where d.repo = a.repo and d.head_sha = a.head_sha and d.kind = a.kind and d.object_id = a.object_id
			and d.context = a.context and d.attempt = a.attempt and d.stream_epoch = $10 and d.claimed_through < d.raw_seq and d.raw_seq <= $11
			and d.raw_stream = $13
			and exists (select 1 from ci_event_positions p where p.durable = $12 and p.worker = 0 and p.stream_epoch = $10)
			and ($14 or exists (select 1 from ci_loss_recovery l where l.stream_epoch = $10 and l.phase = 'ready'
				and a.raw_seq between l.first_seq and l.last_seq))
			and not exists (select 1 from ci_receipt_debts prior where prior.repo = a.repo
				and (prior.kind <> 'status' or prior.head_sha = a.head_sha) and prior.kind = a.kind and prior.object_id = a.object_id
				and prior.context = a.context and prior.attempt = a.attempt and prior.stream_epoch = $10
				and prior.raw_stream = $13
				and prior.claimed_through > 0 and prior.claimed_through >= a.raw_seq)
			and not exists (select 1 from ci_event_parked p where p.delivery = a.delivery and p.kind = a.kind and p.reason in ('no_handler', 'lock_conflict'))
			and exists (select 1 from ci_receipt_uncovered u where
				(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch) =
				(a.repo, a.head_sha, a.kind, a.object_id, a.context, a.attempt, $10)
				and u.raw_seq = a.raw_seq and u.delivery_guid = a.delivery and u.claimed_through < u.raw_seq
				and u.raw_stream = $13
				and (not $14 or (u.receipt_seq = a.receipt_seq and u.receipt_seq > u.raw_seq)))
		returning a.n::int - 1`, func(place *int) []any { return []any{place} },
		append(objectColumns(objects), raws, receipts, deliveries, debts[0].epoch, through, copyPositionKey(stream), stream, interior,
			leaseGone.Microseconds())...)
	slices.Sort(places)
	return slices.Compact(places), err
}

func (s *RepairStep) lockReceiptObjects(ctx context.Context, tx pgx.Tx, epoch int64, objects []lanerepair.Object) error {
	keys := make([]string, len(objects))
	for i, o := range objects {
		keys[i] = receiptLockKey(s.Publisher.CopyStream(), epoch, o)
	}
	slices.Sort(keys)
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended(k,0)) from unnest($1::text[]) as t(k)`, slices.Compact(keys))
}

func lockReceiptObject(ctx context.Context, tx pgx.Tx, key string) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, key)
}

const receiptReleaseTimeout = 10 * time.Second

func receiptLockKey(stream string, epoch int64, o lanerepair.Object) string {
	return fmt.Sprintf("ci-loss:%s:%d:%v", stream, epoch, receiptObjectKey(o))
}
