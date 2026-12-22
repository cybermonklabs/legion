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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const receiptNeed = "11"

// An uncommitted copy can still arrive after its receipt. Keep the receipt only when the copy's
// own projection has no final claim; the repair pass checks the exact copy on the broker.
func applyReceipt(ctx context.Context, tx pgx.Tx, msg Message) error {
	r := msg.Receipt
	// A workflow job ID already names one job within one attempt.
	attempt := int32(0)
	switch r.Kind {
	case contracts.GithubCheckRun, contracts.GithubCheckSuite, contracts.GithubStatusKind:
		if r.Attempt != 0 {
			return nil
		}
	case contracts.GithubWorkflowJob:
	case contracts.GithubWorkflowRun:
		if r.Attempt == 0 || r.Attempt > math.MaxInt32 {
			return nil
		}
		attempt = int32(r.Attempt)
	default:
		return nil
	}
	if r.ObjectID > math.MaxInt64 || r.Repository.ID > math.MaxInt64 || r.Attempt > math.MaxInt32 || msg.StreamSeq > math.MaxInt64 {
		return nil
	}
	tag, err := tx.Exec(ctx, `insert into ci_receipt_debts
		(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq,
			received_at, claimed_through, answered_through)
		select $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, held.claimed, held.answered
		from (
			select coalesce(max(claimed_through), 0) as claimed, coalesce(max(answered_through), 0) as answered
			from ci_receipt_debts where repo = $1 and head_sha = $3 and kind = $4 and object_id = $5
				and context = $6 and attempt = $7 and stream_epoch = $9
		) held
		where not exists (
			select 1 from applied_deliveries a where a.delivery_id = $8 and a.effect = 'ci_' || $4
				and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect))
		on conflict do nothing`,
		strings.ToLower(r.Repository.FullName), int64(r.Repository.ID), r.HeadSHA, r.Kind, int64(r.ObjectID),
		r.Context, attempt, r.DeliveryGUID, msg.StreamEpoch, int64(r.RawSequence), msg.PublishedAt)
	if err == nil && tag.RowsAffected() > 0 {
		err = oweHead(ctx, tx, r.Repository.FullName, r.HeadSHA)
	}
	return err
}

type receiptDebt struct {
	object   lanerepair.Object
	epoch    int64
	rawSeq   int64
	delivery string
}

// A gap for a receipt without a name cannot say which required check it may change. A context whose
// every uncovered receipt is a commit status's holds only that status (Gap.FromStatus), which the
// check selection leaves out (Head.Checks).
func (h *Head) readReceiptGaps(ctx context.Context, q store.Queryer, repo, sha string) error {
	gaps, err := collect(ctx, q, `select context, bool_and(kind = $3) from ci_receipt_uncovered
		where repo = lower($1) and head_sha = $2 group by context order by context`,
		func(g *Gap) []any { return []any{&g.Name, &g.FromStatus} }, repo, sha, contracts.GithubStatusKind)
	if err != nil {
		return err
	}
	for _, gap := range gaps {
		gap.Reason = GapCICopyNotApplied
		h.Missing = append(h.Missing, gap)
		if gap.Name != "" {
			h.Statuses = slices.DeleteFunc(h.Statuses, func(st cievidence.Status) bool { return st.Context == gap.Name })
		}
	}
	return nil
}

// Only a usable answer that the CI projection accepted may cover a receipt. An absent status
// context is a 200, but leaves its gap in place. A normal named-object repair can answer it too.
func finishReceipt(ctx context.Context, tx pgx.Tx, msg Message, applied []Applied) error {
	r := msg.Repair
	if r == nil || !r.IsRead() || r.Status != http.StatusOK || r.Phase == contracts.RepairPhaseToken || r.TooLarge ||
		r.BoundaryEpoch != msg.StreamEpoch || r.Boundary >= msg.StreamSeq || len(r.Body) == 0 ||
		!slices.ContainsFunc(applied, func(a Applied) bool { return strings.EqualFold(a.Repo, r.Repo) && a.SHA == r.HeadSHA }) {
		return nil
	}
	if !receiptAnswerMatches(r.Kind, r.ObjectID, r.Attempt, r.ObjectName, r.HeadSHA, r.Body) {
		return nil
	}
	tag, err := tx.Exec(ctx, `update ci_receipt_debts set answered_through = greatest(answered_through, $8)
		where repo = lower($1) and head_sha = $2 and kind = $3 and object_id = $4 and context = $5 and attempt = $6
			and stream_epoch = $7 and answered_through < $8 and raw_seq <= $8`,
		r.Repo, r.HeadSHA, r.Kind, r.ObjectID, r.ObjectName, r.Attempt, r.BoundaryEpoch, int64(r.Boundary))
	if err == nil && tag.RowsAffected() > 0 {
		err = oweHead(ctx, tx, r.Repo, r.HeadSHA)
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

// Use the same queryable heads as the existing repair. An invalidated stream needs a new
// activation before these sequence references can be trusted again.
const dueReceiptDebts = `select repo, head_sha, kind, object_id, context, attempt, stream_epoch, raw_seq, delivery_guid
	from (select distinct on (repo, head_sha, kind, object_id, context, attempt, stream_epoch) d.*
	from ci_receipt_uncovered d where raw_seq > claimed_through and received_at <= $1
	and not exists (select 1 from ci_event_parked p where p.delivery = d.delivery_guid and p.kind = d.kind and p.reason = 'no_handler')
	and stream_epoch = (select stream_epoch from ci_event_positions where durable = 'dispatch-ci' and worker = 0)
	and (exists (select 1 from pull_request_heads h where lower(h.repo) = d.repo and h.head_sha = d.head_sha
		and (h.state = 'open' or h.state = 'merged' and coalesce(h.merged_at, h.event_at) > now() - interval '30 days'))
		or exists (select 1 from pull_request_former_heads f join pull_request_heads h using (repo, number)
			where lower(f.repo) = d.repo and f.head_sha = d.head_sha and h.state = 'open')
		or exists (select 1 from ci_workflow_runs w where lower(w.repo) = d.repo and w.head_sha = d.head_sha and not w.stub
			and (w.event = 'merge_group' or (w.event = 'push' and w.on_default_branch))
			and w.first_stored_at > now() - interval '30 days'))
	and not exists (select 1 from ci_event_gaps g where g.stream_epoch <> d.stream_epoch
		and g.gap_to >= to_timestamp(d.stream_epoch / 1000000.0)
		and not exists (select 1 from ci_lane_controls l where l.op = 'activate' and l.stream_epoch = d.stream_epoch
			and l.stream_seq < d.raw_seq and l.recorded_at + interval '5 minutes' < d.received_at))
	order by repo, head_sha, kind, object_id, context, attempt, stream_epoch, received_at, raw_seq) named
	order by received_at, raw_seq limit $2`

func (s *RepairStep) expiredReceiptNeeds(ctx context.Context, cutoff, now time.Time) (map[lanerepair.Object]receiptDebt, int64, error) {
	if !cutoff.Equal(now) {
		return nil, 0, nil
	}
	debts, err := collect(ctx, s.Pool, dueReceiptDebts, func(d *receiptDebt) []any {
		return []any{&d.object.Repo, &d.object.HeadSHA, &d.object.Kind, &d.object.ID, &d.object.Name, &d.object.Attempt, &d.epoch, &d.rawSeq, &d.delivery}
	}, cutoff.Add(-contracts.GitHubCICopyTTL), s.readsPerPass())
	if err != nil || len(debts) == 0 {
		return nil, 0, err
	}
	seqs := make([]uint64, 0, len(debts))
	for _, d := range debts {
		if d.epoch == debts[0].epoch {
			seqs = append(seqs, uint64(d.rawSeq))
		}
	}
	missing, through, err := s.Publisher.MissingCopies(ctx, debts[0].epoch, seqs)
	if err != nil {
		return nil, 0, err
	}
	out := make(map[lanerepair.Object]receiptDebt, len(missing))
	for _, d := range debts {
		if d.epoch == debts[0].epoch && missing[uint64(d.rawSeq)] {
			out[owed{object: d.object}.key()] = d
		}
	}
	return out, int64(through), nil
}

func (s *RepairStep) readExpiredReceipt(ctx context.Context, d receiptDebt, through int64) error {
	o := d.object
	var claimedTo int64
	answer, sent, err := s.Publisher.ReadInEpoch(ctx, o, RepairCaller, d.epoch, func(boundary uint64) (bool, error) {
		if boundary < uint64(through) || boundary > math.MaxInt64 {
			return false, fmt.Errorf("CI receipt repair cannot prove the read's boundary")
		}
		claimed, err := s.claimExpiredReceipt(ctx, d, int64(boundary))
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
				and stream_epoch = $7 and claimed_through = $8`,
			o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, d.epoch, claimedTo)
		err = errors.Join(err, releaseErr)
	}
	if err != nil || !sent {
		return err
	}
	if answer.BoundaryEpoch != d.epoch || answer.Boundary < uint64(d.rawSeq) || len(answer.Answers) != 1 {
		return fmt.Errorf("CI receipt repair cannot prove the read's boundary or object")
	}
	a := answer.Answers[0]
	if a.Status == http.StatusOK && !a.TooLarge && !receiptAnswerMatches(o.Kind, o.ID, o.Attempt, o.Name, o.HeadSHA, a.Body) {
		return fmt.Errorf("CI receipt repair GitHub answer does not contain its object")
	}
	_, err = s.Publisher.PublishRead(ctx, answer, lanerepair.Fields{Reason: contracts.RepairOverdue, Need: receiptNeed})
	return err
}

func (s *RepairStep) claimExpiredReceipt(ctx context.Context, d receiptDebt, through int64) (bool, error) {
	o := d.object
	tag, err := s.Pool.Exec(ctx, `update ci_receipt_debts d set claimed_through = $9
		where d.repo = $1 and d.head_sha = $2 and d.kind = $3 and d.object_id = $4 and d.context = $5 and d.attempt = $6
			and d.stream_epoch = $7 and d.claimed_through < d.raw_seq and d.raw_seq <= $9
			and exists (select 1 from ci_receipt_uncovered u where
				(u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch) =
				(d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch)
				and u.raw_seq = $8 and u.delivery_guid = $10 and u.claimed_through < u.raw_seq)`,
		o.Repo, o.HeadSHA, o.Kind, o.ID, o.Name, o.Attempt, d.epoch, d.rawSeq, through, d.delivery)
	return err == nil && tag.RowsAffected() > 0, err
}
