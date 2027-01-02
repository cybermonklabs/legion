package cievents

import (
	"cmp"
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
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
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

func rawStreamOf(msg Message) string { return cmp.Or(msg.Receipt.RawStream, bus.Stream) }

func (k receiptKey) lock(rawStream string) string {
	return receiptLockKey(rawStream, k.streamEpoch, lanerepair.Object{Kind: k.kind, Repo: k.repo, HeadSHA: k.headSHA, ID: k.objectID,
		Attempt: int(k.attempt), Name: k.context})
}

func lockPartedReceipts(ctx context.Context, tx pgx.Tx, batch []decoded) error {
	var locks []string
	last, parted := -1, false
	for at, d := range batch {
		if d.err != nil || d.msg.Receipt == nil {
			continue
		}
		parted = parted || last >= 0 && last != at-1
		last = at
		if key, counts := receiptKeyOf(d.msg); counts {
			locks = append(locks, key.lock(rawStreamOf(d.msg)))
		}
	}
	if !parted || len(locks) == 0 {
		return nil
	}
	if _, err := advisorystore.LockCILosses(locks).Exec(ctx, tx); err != nil {
		return fmt.Errorf("cievents: lock the objects of the batch's receipts: %w", err)
	}
	return nil
}

const storeReceipts = `insert into ci_receipt_debts
	(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq,
		received_at, claimed_through, answered_through, receipt_seq, raw_stream, claimed_at, lease_through, answer_after)
	select r.repo, r.repository_id, r.head_sha, r.kind, r.object_id, r.context, r.attempt, r.delivery_guid, r.stream_epoch, r.raw_seq,
		r.received_at, coalesce(claim.claimed_through, 0), held.answered, r.receipt_seq, r.raw_stream, claim.claimed_at,
		claim.lease_through, claim.answer_after
	from unnest($1::text[], $2::bigint[], $3::text[], $4::text[], $5::bigint[], $6::text[], $7::integer[], $8::text[], $9::bigint[],
		$10::bigint[], $11::timestamptz[], $12::bigint[], $13::text[]) as r (repo, repository_id, head_sha, kind, object_id, context,
		attempt, delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream)
	cross join lateral (
		select coalesce(max(d.answered_through), 0) as answered,
			exists (select 1 from applied_deliveries a where a.delivery_id = r.delivery_guid and a.effect = 'ci_' || r.kind
				and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect)) as applied
		from ci_receipt_debts d where d.repo = r.repo and d.head_sha = r.head_sha and d.kind = r.kind and d.object_id = r.object_id
			and d.context = r.context and d.attempt = r.attempt and d.stream_epoch = r.stream_epoch and d.raw_stream = r.raw_stream
	) held
	left join lateral (
		select d.claimed_through, d.claimed_at, d.lease_through, d.answer_after
		from ci_receipt_debts d where d.repo = r.repo and d.head_sha = r.head_sha and d.kind = r.kind and d.object_id = r.object_id
			and d.context = r.context and d.attempt = r.attempt and d.stream_epoch = r.stream_epoch and d.raw_stream = r.raw_stream
		order by d.claimed_through desc, d.claimed_at asc nulls first
		limit 1
	) claim on true
	where not held.applied
	on conflict do nothing
	returning repo, head_sha, kind, object_id, context, attempt, stream_epoch, delivery_guid`

func applyReceipts(ctx context.Context, tx pgx.Tx, msgs []Message) ([]Applied, error) {
	applied := make([]Applied, len(msgs))
	first := map[receiptKey]int{}
	var repos, heads, kinds, names, deliveries, rawStreams, locks []string
	var repositories, objects, epochs, rawSeqs, receiptSeqs []int64
	var attempts []int32
	var received []time.Time
	for i, msg := range msgs {
		key, counts := receiptKeyOf(msg)
		if _, copied := first[key]; !counts || copied {
			continue
		}
		first[key] = i
		r, rawStream := msg.Receipt, rawStreamOf(msg)
		repos, heads, kinds, names = append(repos, key.repo), append(heads, key.headSHA), append(kinds, key.kind), append(names, key.context)
		deliveries, rawStreams = append(deliveries, key.delivery), append(rawStreams, rawStream)
		repositories, objects = append(repositories, int64(r.Repository.ID)), append(objects, key.objectID)
		epochs, rawSeqs = append(epochs, key.streamEpoch), append(rawSeqs, int64(r.RawSequence))
		receiptSeqs, attempts = append(receiptSeqs, int64(msg.StreamSeq)), append(attempts, key.attempt)
		received = append(received, msg.PublishedAt)
		locks = append(locks, key.lock(rawStream))
	}
	if len(first) == 0 {
		return applied, nil
	}
	if _, err := advisorystore.LockCILosses(locks).Exec(ctx, tx); err != nil {
		return applied, err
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
				(raw_stream = $11 and $12 and exists (select 1 from ci_event_positions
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

func (s *RepairStep) readExpiredReceipt(ctx context.Context, r *installationReads, d receiptDebt) (bool, error) {
	o := d.object
	var claimedTo int64
	answer, sent, err := s.Publisher.ReadInEpoch(ctx, o, RepairCaller, d.epoch, func(boundary uint64) (bool, error) {
		if boundary < uint64(d.rawSeq) || boundary > math.MaxInt64 {
			return false, fmt.Errorf("CI receipt repair cannot prove the read's boundary")
		}
		claimed, err := s.claimExpiredReceipt(ctx, d, int64(boundary))
		if claimed {
			claimedTo = int64(boundary)
		}
		return claimed, err
	})
	_, limited := githubapp.AsRateLimit(err)
	if limited {
		r.stopped.Store(true)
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
			err = s.storeAndPublish(ctx, r, d.epoch, claimedTo, answers, nil)
		}
	} else if err = s.streamRoom(ctx, &r.pass.lostStop); err == nil {
		var acks []bus.StoredAck
		acks, err = s.Publisher.PublishRead(ctx, answer, fields)
		r.counts.lostBytes.Add(bytesOf(acks))
	}
	if a.Status != http.StatusOK || a.TooLarge {
		return true, errors.Join(err, fmt.Errorf("%s: GitHub object HTTP %d", unreadReceiptResult(a.Status, nil), a.Status))
	}
	return true, err
}

func bytesOf(acks []bus.StoredAck) (bytes int64) {
	for _, ack := range acks {
		bytes += int64(ack.Bytes)
	}
	return bytes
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

const lapsedClaims = `select repo, head_sha, kind, object_id, context, attempt, stream_epoch, claimed_through
	from ci_receipt_debts
	where raw_stream = $1 and claimed_through > 0 and claimed_through > answered_through
	group by repo, head_sha, kind, object_id, context, attempt, stream_epoch, claimed_through
	having bool_or(lease_through = claimed_through and claimed_at < clock_timestamp() - $2::bigint * interval '1 microsecond')
	order by min(claimed_at) filter (where lease_through = claimed_through), repo, head_sha, kind, object_id, context, attempt,
		stream_epoch, claimed_through`

const freeLapsedClaims = `update ci_receipt_debts d set claimed_through = 0, claimed_at = null, lease_through = null, answer_after = null
	from unnest($1::text[], $2::text[], $3::text[], $4::bigint[], $5::text[], $6::int[], $7::bigint[])
		as a(repo, head_sha, kind, object_id, context, attempt, through)
	where d.repo = a.repo and d.head_sha = a.head_sha and d.kind = a.kind and d.object_id = a.object_id and d.context = a.context
		and d.attempt = a.attempt and d.stream_epoch = $8 and d.raw_stream = $9 and d.claimed_through = a.through
		and d.claimed_through > d.answered_through
		and (d.lease_through is distinct from d.claimed_through or d.claimed_at is null
			or d.claimed_at < clock_timestamp() - $10::bigint * interval '1 microsecond')
	returning d.raw_seq, coalesce(d.receipt_seq, 0), d.delivery_guid`

const claimsPerRelease = 100

const partsOfAPass = 4

type lapsedClaim struct {
	object  lanerepair.Object
	epoch   int64
	through int64
}

func (s *RepairStep) releaseLapsedClaims(ctx context.Context) error {
	var until time.Time
	if deadline, ok := ctx.Deadline(); ok {
		now := time.Now()
		until = now.Add(deadline.Sub(now) / partsOfAPass)
	}
	stream := s.Publisher.CopyStream()
	if _, err := s.Pool.Exec(ctx, timeOlderClaims, stream); err != nil {
		return err
	}
	claims, err := collect(ctx, s.Pool, lapsedClaims, func(c *lapsedClaim) []any {
		return []any{&c.object.Repo, &c.object.HeadSHA, &c.object.Kind, &c.object.ID, &c.object.Name, &c.object.Attempt,
			&c.epoch, &c.through}
	}, stream, CIRepairClaimLease.Microseconds())
	if err != nil || len(claims) == 0 {
		return err
	}
	released := 0
	for len(claims) != 0 && (until.IsZero() || time.Now().Before(until)) {
		n := 1
		for n < min(len(claims), claimsPerRelease) && claims[n].epoch == claims[0].epoch {
			n++
		}
		if err := s.freeClaims(ctx, claims[:n]); err != nil {
			s.log().Warn("dispatch ci loss recovery: lapsed claims stay for the next pass", "claims", n, "error", err)
		} else {
			released += n
		}
		claims = claims[n:]
	}
	s.log().Info("dispatch ci loss recovery: released lapsed claims", "claims", released, "waiting", len(claims))
	return nil
}

func (s *RepairStep) freeClaims(ctx context.Context, claims []lapsedClaim) error {
	epoch, objects, through := claims[0].epoch, make([]lanerepair.Object, len(claims)), make([]int64, len(claims))
	for i, c := range claims {
		objects[i], through[i] = c.object, c.through
	}
	write, cancel := context.WithTimeout(ctx, receiptReleaseTimeout)
	defer cancel()
	return pgx.BeginFunc(write, s.Pool, func(tx pgx.Tx) error {
		if err := s.lockReceiptObjects(write, tx, epoch, objects); err != nil {
			return err
		}
		released, err := collect(write, tx, freeLapsedClaims, func(p *lossPosition) []any { return []any{&p.raw, &p.receipt, &p.guid} },
			append(objectColumns(objects), through, epoch, s.Publisher.CopyStream(), CIRepairClaimLease.Microseconds())...)
		if err != nil {
			return err
		}
		return rewindLossCursors(write, tx, epoch, released)
	})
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

func (s *RepairStep) claimExpiredReceipt(ctx context.Context, d receiptDebt, through int64) (bool, error) {
	claimed := false
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := s.lockReceiptObjects(ctx, tx, d.epoch, []lanerepair.Object{d.object}); err != nil {
			return err
		}
		places, err := s.claimReceiptsIn(ctx, tx, []receiptDebt{d}, through, 0)
		claimed = len(places) != 0
		return err
	})
	if err != nil {
		return false, &receiptDatabaseError{cause: err}
	}
	return claimed, nil
}

func (s *RepairStep) claimPage(ctx context.Context, debts []receiptDebt, through int64) (claimed, busy []int, err error) {
	epoch, stream := debts[0].epoch, s.Publisher.CopyStream()
	keys := make([]string, len(debts))
	for i, d := range debts {
		keys[i] = receiptLockKey(stream, epoch, d.object)
	}
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		rows, err := advisorystore.TryCILosses(keys).Query(ctx, tx)
		if err != nil {
			return err
		}
		granted, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		var free []receiptDebt
		var places []int
		for i, key := range keys {
			if slices.Contains(granted, key) {
				free, places = append(free, debts[i]), append(places, i)
			} else {
				busy = append(busy, i)
			}
		}
		if len(free) == 0 {
			return nil
		}
		taken, err := s.claimReceiptsIn(ctx, tx, free, through, CIRepairClaimLease)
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

func (s *RepairStep) claimReceiptsIn(ctx context.Context, tx pgx.Tx, debts []receiptDebt, through int64, leaseGone time.Duration) ([]int, error) {
	objects := make([]lanerepair.Object, len(debts))
	raws, deliveries := make([]int64, len(debts)), make([]string, len(debts))
	for i, d := range debts {
		objects[i], raws[i], deliveries[i] = d.object, d.rawSeq, d.delivery
	}
	stream := s.Publisher.CopyStream()
	places, err := collect(ctx, tx, `with claim_time as materialized (select clock_timestamp() as stamp)
		update ci_receipt_debts d set claimed_through = $10, claimed_at = claim_time.stamp - $13::bigint * interval '1 microsecond',
			lease_through = $10, answer_after = claim_time.stamp
		from claim_time, unnest($1::text[], $2::text[], $3::text[], $4::bigint[], $5::text[], $6::int[], $7::bigint[], $8::text[])
			with ordinality as a(repo, head_sha, kind, object_id, context, attempt, raw_seq, delivery, n)
		where d.repo = a.repo and d.head_sha = a.head_sha and d.kind = a.kind and d.object_id = a.object_id
			and d.context = a.context and d.attempt = a.attempt and d.stream_epoch = $9 and d.claimed_through < d.raw_seq and d.raw_seq <= $10
			and d.raw_stream = $12
			and exists (select 1 from ci_event_positions p where p.durable = $11 and p.worker = 0 and p.stream_epoch = $9)
			and exists (select 1 from ci_loss_recovery l where l.stream_epoch = $9 and l.phase = 'ready'
				and a.raw_seq between l.first_seq and l.last_seq)
			and not exists (select 1 from ci_receipt_debts prior where prior.repo = a.repo
				and (prior.kind <> 'status' or prior.head_sha = a.head_sha) and prior.kind = a.kind and prior.object_id = a.object_id
				and prior.context = a.context and prior.attempt = a.attempt and prior.stream_epoch = $9
				and prior.raw_stream = $12
				and prior.claimed_through > 0 and prior.claimed_through >= a.raw_seq)
			and not exists (select 1 from ci_event_parked p where p.delivery = a.delivery and p.kind = a.kind and p.reason in ('no_handler', 'lock_conflict'))
			and exists (select 1 from ci_receipt_uncovered u where
				(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch) =
				(a.repo, a.head_sha, a.kind, a.object_id, a.context, a.attempt, $9)
				and u.raw_seq = a.raw_seq and u.delivery_guid = a.delivery and u.claimed_through < u.raw_seq
				and u.raw_stream = $12)
		returning a.n::int - 1`, func(place *int) []any { return []any{place} },
		append(objectColumns(objects), raws, deliveries, debts[0].epoch, through, copyPositionKey(stream), stream, leaseGone.Microseconds())...)
	slices.Sort(places)
	return slices.Compact(places), err
}

func (s *RepairStep) lockReceiptObjects(ctx context.Context, tx pgx.Tx, epoch int64, objects []lanerepair.Object) error {
	keys := make([]string, len(objects))
	for i, o := range objects {
		keys[i] = receiptLockKey(s.Publisher.CopyStream(), epoch, o)
	}
	_, err := advisorystore.LockCILosses(keys).Exec(ctx, tx)
	return err
}

const receiptReleaseTimeout = 10 * time.Second

func receiptLockKey(stream string, epoch int64, o lanerepair.Object) string {
	return fmt.Sprintf("%s:%d:%v", stream, epoch, receiptObjectKey(o))
}
